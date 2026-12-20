package enrich

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/unichronic/whiplash/internal/llm"
	"github.com/unichronic/whiplash/internal/store"
)

func TestLinkSafety(t *testing.T) {
	ctx := context.Background()
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer srv.Close()
	// A home-network or loopback address is never fetched.
	if _, err := DescribeLink(ctx, srv.URL+"/page"); err == nil || hit {
		t.Fatalf("fetched a loopback address: err=%v hit=%v", err, hit)
	}
	// Links that may act when opened are described by their site only (no request).
	for _, u := range []string{
		"https://accounts.example.com/login?next=/",
		"https://example.com/verify-email?token=abc",
		"https://news.example.com/unsubscribe/123",
		"https://pay.example.com/checkout/9",
	} {
		got, err := DescribeLink(ctx, u)
		if err != nil || strings.Contains(got, "—") || !strings.Contains(got, "example.com") {
			t.Errorf("%s -> %q, %v", u, got, err)
		}
	}
	if got, _ := DescribeLink(ctx, "https://chat.whatsapp.com/AbC123"); !strings.Contains(got, "group invite") {
		t.Errorf("invite: %q", got)
	}
	if _, err := DescribeLink(ctx, "ftp://example.com/x"); err == nil {
		t.Error("non-web scheme accepted")
	}
}

func TestPageInfo(t *testing.T) {
	page := `<html><head><title>Fallback &amp; title</title>
		<meta name="description" content="plain description">
		<meta property="og:title" content="Nemotron Ultra 3 benchmarks">
		<meta content='Scores on &quot;MMLU&quot; and more' property='og:description'>
		</head><body>...</body></html>`
	title, desc := pageInfo(page)
	if title != "Nemotron Ultra 3 benchmarks" || desc != `Scores on "MMLU" and more` {
		t.Fatalf("%q / %q", title, desc)
	}
	title, desc = pageInfo(`<title> Only a  title </title>`)
	if title != "Only a title" || desc != "" {
		t.Fatalf("%q / %q", title, desc)
	}
}

func TestMerge(t *testing.T) {
	cases := []struct{ text, kind, desc, want string }{
		{"[image] our stall", "image", "a booth with  posters", "[image: a booth with posters] our stall"},
		{"[image]", "image", "a cat meme", "[image: a cat meme]"},
		{"[voice note]", "audio", "I booked it", `[voice note: "I booked it"]`},
		{"see https://x.dev/a", "link", "X — docs (x.dev)", "see https://x.dev/a [link: X — docs (x.dev)]"},
	}
	for _, c := range cases {
		if got := merge(c.text, c.kind, c.desc); got != c.want {
			t.Errorf("merge(%q) = %q, want %q", c.text, got, c.want)
		}
	}
	if got := numbered("1. a dog\n**2.** a whiteboard: \"demo Friday\"\nnoise"); got[1] != "a dog" || got[2] != `a whiteboard: "demo Friday"` {
		t.Fatalf("numbered: %v", got)
	}
}

func TestShrink(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3000, 1500))
	img.Set(10, 10, color.White)
	var b bytes.Buffer
	jpeg.Encode(&b, img, nil)
	out, err := shrink(b.Bytes(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil || cfg.Width != 1024 || cfg.Height != 512 {
		t.Fatalf("%v %dx%d", err, cfg.Width, cfg.Height)
	}
	if !strings.HasPrefix(dataURL(out), "data:image/jpeg;base64,") {
		t.Fatal("data url")
	}
}

type fakeAudio struct{ calls int }

func (f *fakeAudio) Transcribe(_ context.Context, b []byte, name string) (string, error) {
	f.calls++
	return "transcript of " + string(b), nil
}

func TestRun(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var jpg bytes.Buffer
	jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil)
	var msgs []store.Message
	for i, k := range []string{"image", "image", "image", "image", "audio", "link"} {
		m := store.Message{Chat: "g@g.us", ID: string(rune('a' + i)), At: now.Add(time.Duration(i) * time.Minute), Sender: "s", Kind: k}
		switch k {
		case "image":
			m.Text, m.Media = "[image]", []byte("img")
		case "audio":
			m.Text, m.Media = "[voice note]", []byte("ogg")
		case "link":
			m.Text, m.Media = "look https://x.dev", []byte("https://x.dev")
		}
		msgs = append(msgs, m)
	}
	if err := st.PutMessages(ctx, msgs, nil); err != nil {
		t.Fatal(err)
	}
	var batches []int
	vision := &llm.Fake{Reply: func(_ string, turns []llm.Turn) (string, error) {
		batches = append(batches, len(turns[0].Images))
		var lines []string
		for i := range turns[0].Images {
			lines = append(lines, string(rune('1'+i))+". picture "+string(rune('1'+i)))
		}
		return strings.Join(lines, "\n"), nil
	}}
	audio := &fakeAudio{}
	online := true
	e := &Enricher{Store: st, Vision: vision, Audio: audio, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Download: func(_ context.Context, kind string, media []byte) ([]byte, error) {
			if kind == "image" {
				return jpg.Bytes(), nil
			}
			return media, nil
		},
		Online: func() bool { return online },
		Link:   func(_ context.Context, u string) (string, error) { return "X docs (x.dev)", nil },
	}
	n, err := e.Run(ctx, nil, now.Add(-time.Hour), 10)
	if err != nil || n != 6 {
		t.Fatalf("described %d, %v", n, err)
	}
	if len(batches) != 2 || batches[0] != 3 || batches[1] != 1 { // 4 photos: 3 + 1
		t.Fatalf("vision batches: %v", batches)
	}
	texts := map[string]string{}
	st.Each(ctx, store.Scope{}, func(m store.Message, _ string) error { texts[m.ID] = m.Text; return nil })
	if texts["e"] != `[voice note: "transcript of ogg"]` || texts["f"] != "look https://x.dev [link: X docs (x.dev)]" ||
		!strings.HasPrefix(texts["a"], "[image: picture ") {
		t.Fatalf("texts: %v", texts)
	}
	if p, _ := st.PendingMedia(ctx, time.Time{}, nil, 10); len(p) != 0 {
		t.Fatalf("still pending: %d", len(p))
	}

	// Offline: nothing downloaded, nothing counted as failed.
	st.PutMessages(ctx, []store.Message{{Chat: "g@g.us", ID: "z", At: now, Sender: "s", Kind: "audio", Text: "[voice note]", Media: []byte("x")}}, nil)
	online = false
	if n, _ := e.Run(ctx, nil, time.Time{}, 10); n != 0 || audio.calls != 1 {
		t.Fatalf("ran offline: %d", n)
	}
	// Quota exhausted: stop and leave the item for later.
	online = true
	e.Audio = quotaOut{}
	if _, err := e.Run(ctx, nil, time.Time{}, 10); !errors.Is(err, llm.ErrRateLimited) {
		t.Fatal(err)
	}
	if p, _ := st.PendingMedia(ctx, time.Time{}, nil, 10); len(p) != 1 {
		t.Fatal("rate-limited item should stay queued")
	}
}

type quotaOut struct{}

func (quotaOut) Transcribe(context.Context, []byte, string) (string, error) {
	return "", llm.ErrRateLimited
}
