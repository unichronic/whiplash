// Package enrich turns photos, voice notes and links into text inside the
// stored messages, so summaries and questions cover them with no change to
// the digest engine. Each item is described once; the media is not kept.
package enrich

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/unichronic/whiplash/internal/llm"
	"github.com/unichronic/whiplash/internal/store"
)

type Transcriber interface {
	Transcribe(ctx context.Context, audio []byte, name string) (string, error)
}

type Enricher struct {
	Store  *store.Store
	Vision llm.Provider // describes images; nil skips them
	Audio  Transcriber  // transcribes voice notes; nil skips them
	// Download fetches a photo or voice note; kind is "image" or "audio".
	Download func(ctx context.Context, kind string, media []byte) ([]byte, error)
	// Online reports whether downloads can work now; when false, Run stops
	// without counting failures.
	Online func() bool
	// Link describes a URL; nil means DescribeLink.
	Link func(ctx context.Context, url string) (string, error)
	Log  *slog.Logger
}

// imagesPerCall: a resized photo is roughly 1-2k tokens, and Groq's free
// tier allows 8k per minute, so three fit with room for the answer.
const imagesPerCall = 3

const visionSystem = "You describe images from a WhatsApp chat so someone can follow the conversation without seeing them."

// Run describes up to limit pending items sent at or after since, newest
// first, in the given chats (nil = all). It returns how many it described.
// It stops early, returning the error, when the provider's quota runs out.
func (e *Enricher) Run(ctx context.Context, chats []string, since time.Time, limit int) (int, error) {
	items, err := e.Store.PendingMedia(ctx, since, chats, limit)
	if err != nil || len(items) == 0 {
		return 0, err
	}
	done := 0
	var images []store.Message
	for _, m := range items {
		if ctx.Err() != nil {
			return done, ctx.Err()
		}
		switch m.Kind {
		case "link":
			done += e.one(ctx, m, func() (string, error) { return e.link(ctx, string(m.Media)) })
		case "audio":
			if e.Audio == nil || !e.online() {
				continue
			}
			var stop error
			done += e.one(ctx, m, func() (string, error) {
				b, err := e.Download(ctx, "audio", m.Media)
				if err != nil {
					return "", err
				}
				t, err := e.Audio.Transcribe(ctx, b, "voice.ogg")
				if errors.Is(err, llm.ErrRateLimited) {
					stop = err
				}
				return t, err
			})
			if stop != nil {
				return done, stop
			}
		case "image":
			if e.Vision != nil {
				images = append(images, m)
			}
		}
	}
	for len(images) > 0 {
		n := min(imagesPerCall, len(images))
		d, err := e.images(ctx, images[:n])
		done += d
		if err != nil {
			return done, err
		}
		images = images[n:]
	}
	return done, nil
}

func (e *Enricher) online() bool { return e.Online == nil || e.Online() }

func (e *Enricher) link(ctx context.Context, u string) (string, error) {
	if e.Link != nil {
		return e.Link(ctx, u)
	}
	return DescribeLink(ctx, u)
}

// one runs describe for a single item and stores the result; a failure
// counts against the item. It returns 1 if the item was described.
func (e *Enricher) one(ctx context.Context, m store.Message, describe func() (string, error)) int {
	desc, err := describe()
	if err != nil || desc == "" {
		if !errors.Is(err, llm.ErrRateLimited) {
			e.Store.MediaFailed(ctx, m.Chat, m.ID)
		}
		e.Log.Warn("enrich", "kind", m.Kind, "err", err)
		return 0
	}
	e.Store.Described(ctx, m.Chat, m.ID, merge(m.Text, m.Kind, desc))
	return 1
}

// images describes a batch of photos in one request; a batch the provider
// finds too large is retried one photo at a time.
func (e *Enricher) images(ctx context.Context, batch []store.Message) (int, error) {
	var urls []string
	var ok []store.Message
	for _, m := range batch {
		if !e.online() {
			return 0, nil
		}
		b, err := e.Download(ctx, "image", m.Media)
		if err == nil {
			b, err = shrink(b, 1024)
		}
		if err != nil {
			e.Store.MediaFailed(ctx, m.Chat, m.ID)
			e.Log.Warn("enrich", "kind", "image", "err", err)
			continue
		}
		urls = append(urls, dataURL(b))
		ok = append(ok, m)
	}
	if len(ok) == 0 {
		return 0, nil
	}
	ask := fmt.Sprintf("There are %d images. For each, in order, write exactly one line \"N. description\": "+
		"what it shows and any readable text (quote it briefly); for a meme or screenshot, its text and its point. "+
		"At most 30 words per line. No other text.", len(ok))
	resp, err := e.Vision.Complete(ctx, visionSystem, []llm.Turn{{Role: "user", Text: ask, Images: urls}})
	if errors.Is(err, llm.ErrContextTooLong) && len(ok) > 1 {
		done := 0
		for _, m := range ok {
			d, err := e.images(ctx, []store.Message{m})
			done += d
			if err != nil {
				return done, err
			}
		}
		return done, nil
	}
	if err != nil {
		if errors.Is(err, llm.ErrRateLimited) {
			return 0, err
		}
		for _, m := range ok {
			e.Store.MediaFailed(ctx, m.Chat, m.ID)
		}
		e.Log.Warn("enrich", "kind", "image", "err", err)
		return 0, nil
	}
	lines := numbered(resp.Text)
	done := 0
	for i, m := range ok {
		if d := lines[i+1]; d != "" {
			e.Store.Described(ctx, m.Chat, m.ID, merge(m.Text, "image", d))
			done++
		} else {
			e.Store.MediaFailed(ctx, m.Chat, m.ID)
		}
	}
	e.Log.Info("enrich.images", "n", len(ok), "described", done, "req_left", resp.RequestsLeft)
	return done, nil
}

var numberedRe = regexp.MustCompile(`(?m)^\s*\**(\d+)[.):]\**\s*(.+?)\s*$`)

// numbered reads "1. text" lines into a map keyed by number.
func numbered(s string) map[int]string {
	out := map[int]string{}
	for _, m := range numberedRe.FindAllStringSubmatch(s, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && out[n] == "" {
			out[n] = m[2]
		}
	}
	return out
}

// merge puts a description into the message's placeholder:
// "[image] caption" -> "[image: a whiteboard...] caption",
// "[voice note]" -> "[voice note: "..."]", text with a URL gets "[link: ...]".
func merge(text, kind, desc string) string {
	desc = strings.Join(strings.Fields(desc), " ")
	switch kind {
	case "image":
		desc = clip(desc, 300)
		if rest, ok := strings.CutPrefix(text, "[image]"); ok {
			return "[image: " + desc + "]" + rest
		}
		return text + " [image: " + desc + "]"
	case "audio":
		desc = clip(desc, 1500)
		if rest, ok := strings.CutPrefix(text, "[voice note]"); ok {
			return "[voice note: \"" + desc + "\"]" + rest
		}
		return text + " [voice note: \"" + desc + "\"]"
	default:
		return text + " [link: " + clip(desc, 250) + "]"
	}
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
