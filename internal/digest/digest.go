// Package digest turns stored messages into summaries, answers and briefs.
package digest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/unichronic/whiplash/internal/llm"
	"github.com/unichronic/whiplash/internal/store"
)

// Bump when a prompt changes: it is part of every cache key.
const promptVersion = "v9"

const system = `You read the user's WhatsApp messages; the user appears as "Me".
Write for someone skimming on a phone: short, concrete, no preamble, no filler.
Never invent messages. If the transcript doesn't say, say so.`

const (
	// listTask produces the structured summary (parsed by parseSummary). The
	// same prompt serves one-chunk and multi-part transcripts, so parts are
	// cached once and shared by summaries, questions and briefs.
	listTask = `Summarize this transcript so I never have to read the messages: a short story per chat, oldest first.
Use exactly this format and nothing else:

## Needs you
- [Chat name] HH:MM Name: what they asked of me or are waiting on me for

## Chat name
- HH:MM Topic: what happened in this stretch of the conversation

Example:
## Needs you
- [Hackathon core] 17:04 Asha: send the sponsor deck to Infosys by Monday
## Hackathon core
- 16:04 Venue: Asha pushed for the Auditorium over the lab and everyone agreed; Ben books it by Friday.
- 17:30 Sponsors: Infosys and Zoho are interested. Asha wants the deck out Monday; Ravi drafts it, you send it.

Rules:
- Each bullet covers one stretch of conversation on one topic, often dozens of messages: what was discussed,
  what was decided or left open, and who drove it. 1-2 sentences, at most 35 words. Say "you" for Me.
- HH:MM is when that stretch started, copied from the transcript. Topic is 1-3 words.
- Bullets in time order; if a topic comes back later, it gets a new bullet then.
- Few bullets: about one per 30-60 messages, never more than 6 per chat. A quiet chat gets one bullet.
- Skip small talk, greetings, jokes and reactions; leave out chats with nothing worth knowing.
- Chat names exactly as in the transcript's "## " headings. "(to Name)" marks a reply; "@Me" mentions me.
- [image: ...], [voice note: "..."] and [link: ...] describe what was shared or said: use them like text
  ("Asha shared the venue floor plan", "Ben's voice note says he booked it"); skip memes unless they matter.
- Needs you is only for things I must act on: @Me mentions, requests to Me by name or reply "(to Me)",
  asks to the whole group that include me (e.g. "everyone send your update"), and in a (1:1 chat) any
  question I haven't answered. Requests between other people are NOT for me; they go in the story.
  Name is who is asking. Omit "## Needs you" if there is nothing.`
	briefTask = `Write my WhatsApp brief for this period. Sections, skipping empty ones:
## Needs you: direct asks, mentions, unanswered questions to me (with chat names).
## Decisions & updates: what changed, one line per chat.
## Coming up: dates, deadlines, events.
## Worth a look: anything else notable.
Use "- " bullets and **bold** for names. Under 250 words.`
	askTask = `Answer from the material only. Say who said what and when if it helps. If it isn't there, say so.
Use "- " bullets and **bold** where it helps; keep it short.`
)

type Engine struct {
	Store         *store.Store
	LLM           llm.Provider
	ContextTokens int // the provider's per-request token limit; 0 means 8000 (Groq free tier)
	Log           *slog.Logger
	// Progress, if set, is called after each part with the summary so far,
	// so a long summary can be read while the rest is still coming.
	Progress func(done, total int, partial Summary)
}

// ---- transcript ----

type transcript struct {
	chunks []string
	times  []map[string][]time.Time // per chunk: "chat|HH:MM" -> exact message times (for dates)
	count  int
	budget int // the size limit the chunks were built for
}

// build streams the scope into chunks of at most budget characters, each
// starting with its chat header, so no chunk ever needs the whole range in memory.
func (e *Engine) build(ctx context.Context, sc store.Scope, budget int) (transcript, error) {
	t := transcript{budget: budget}
	var b strings.Builder
	var chat, header, day, lastSender string
	var lastAt time.Time
	times := map[string][]time.Time{}
	var chatName string
	flush := func() {
		if b.Len() > 0 {
			t.chunks = append(t.chunks, b.String())
			t.times = append(t.times, times)
			b.Reset()
			times = map[string][]time.Time{}
		}
	}
	err := e.Store.Each(ctx, sc, func(m store.Message, name string) error {
		t.count++
		if m.Chat != chat {
			chat, lastSender, chatName = m.Chat, "", name
			if chatName == "" {
				chatName = strings.SplitN(m.Chat, "@", 2)[0]
			}
			header, day = "## "+chatName+"\n", ""
			if !strings.HasSuffix(m.Chat, "@g.us") {
				header += "(1:1 chat)\n"
			}
			b.WriteString("\n" + header)
		}
		// The date is written once per day per chat; lines carry only HH:MM (~15% fewer tokens).
		if d := m.At.Local().Format("Mon 02 Jan"); d != day {
			day = d
			b.WriteString("-- " + d + " --\n")
		}
		text := m.Text
		if len(text) > budget/4 { // one message may not fill a chunk; say so instead of hiding it
			text = text[:budget/4] + " […cut]"
		}
		who := speaker(m)
		var line string
		if who == lastSender && m.At.Sub(lastAt) < 5*time.Minute {
			line = "  " + text + "\n" // same sender, same moment: no repeated prefix
		} else {
			line = fmt.Sprintf("[%s] %s: %s\n", m.At.Local().Format("15:04"), who, text)
		}
		if b.Len()+len(line) > budget {
			flush()
			b.WriteString(header + "-- " + day + " --\n")
		}
		b.WriteString(line)
		k := chatName + "|" + m.At.Local().Format("15:04")
		times[k] = append(times[k], m.At.Local())
		lastSender, lastAt = who, m.At
		return nil
	})
	flush()
	return t, err
}

func speaker(m store.Message) string {
	if m.FromMe {
		return "Me"
	}
	if f := strings.Fields(m.Name); len(f) > 0 {
		return f[0]
	}
	return "+" + strings.SplitN(m.Sender, "@", 2)[0]
}

// ---- LLM calls ----

// budget is the largest transcript (in characters) to put in one request:
// 40% of the token limit is left for prompt and output, at ~3 chars/token
// (measured on WhatsApp text), so 8000 tokens -> 9600 chars. Less if the
// provider has already shown it rejects that much (learned, see withShrink).
func (e *Engine) budget(ctx context.Context) int {
	ct := e.ContextTokens
	if ct <= 0 {
		ct = 8000
	}
	b := ct * 6 / 10 * 2
	if v, ok := e.Store.Result(ctx, learnedBudgetKey); ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n < b {
			b = n
		}
	}
	return b
}

// learnedBudgetKey stores the request size that worked after the provider said
// "too large" (e.g. Groq's free tier caps a request at 8k tokens/minute).
// Cleared when the provider settings change.
const learnedBudgetKey = "meta:budget"

func key(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// call runs one completion, cached by kind + content when cache is true.
func (e *Engine) call(ctx context.Context, kind, sys string, turns []llm.Turn, cache bool) (string, error) {
	var k string
	if cache {
		parts := []string{promptVersion, kind, sys}
		for _, t := range turns {
			parts = append(parts, t.Role, t.Text)
		}
		k = "c:" + kind + ":" + key(parts...) // "c:" keeps cache keys apart from "brief:<date>"
		if text, ok := e.Store.Result(ctx, k); ok {
			e.Log.Info("llm.call", "kind", kind, "cached", true)
			return text, nil
		}
	}
	in := len(sys)
	for _, t := range turns {
		in += len(t.Text)
	}
	start := time.Now()
	r, err := e.LLM.Complete(ctx, sys, turns)
	status := "ok"
	if err != nil {
		status = err.Error()
	}
	e.Log.Info("llm.call", "kind", kind, "in_chars", in, "out_chars", len(r.Text),
		"in_tok", r.InTok, "out_tok", r.OutTok, "req_left", r.RequestsLeft, "ms", time.Since(start).Milliseconds(), "status", status)
	if err != nil {
		return "", err
	}
	if cache {
		if err := e.Store.PutResult(ctx, k, r.Text, time.Now()); err != nil {
			e.Log.Warn("error", "where", "cache", "err", err)
		}
	}
	return r.Text, nil
}

// list turns the transcript into a structured summary: one request per
// chunk (sequential keeps peak memory low and respects per-minute limits),
// merged in code. Cached per chunk, so a repeat only pays for what changed.
//
// A chunk the provider finds too large (or whose answer gets cut off) is split
// in half on a message boundary and retried; chunks already done are kept.
// On any other error it returns what it has so far, with the error.
func (e *Engine) list(ctx context.Context, t transcript) (Summary, error) {
	var sum Summary
	now := time.Now()
	var one func(c string, times map[string][]time.Time, depth int) error
	one = func(c string, times map[string][]time.Time, depth int) error {
		text, err := e.call(ctx, "list", system+"\n\n<transcript>\n"+c+"\n</transcript>", []llm.Turn{{Role: "user", Text: listTask}}, true)
		if errors.Is(err, llm.ErrContextTooLong) && depth < 4 {
			a, b := splitChunk(c)
			if b == "" {
				return err
			}
			if !errors.Is(err, llm.ErrTruncated) { // the input itself was too big: start smaller next time
				e.learnBudget(ctx, len(c)/2)
			}
			if err := one(a, times, depth+1); err != nil {
				return err
			}
			return one(b, times, depth+1)
		}
		if err != nil {
			return err
		}
		part := parseSummary(text, now)
		part.resolveDates(times)
		sum.merge(part)
		return nil
	}
	for i, c := range t.chunks {
		if err := one(c, t.times[i], 0); err != nil {
			return sum.sorted(), err
		}
		if e.Progress != nil && len(t.chunks) > 1 {
			e.Progress(i+1, len(t.chunks), sum.sorted())
		}
	}
	return sum.sorted(), nil
}

// splitChunk cuts a transcript chunk in two at the message line nearest the
// middle; the second half repeats the chat header and day line in effect there.
func splitChunk(c string) (string, string) {
	lines := strings.Split(strings.TrimRight(c, "\n"), "\n")
	mid := len(c) / 2
	pos, cut := 0, -1
	var chat, day string
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "## "):
			chat, day = l, ""
		case strings.HasPrefix(l, "-- "):
			day = l
		case strings.HasPrefix(l, "[") && pos >= mid && i > 0:
			cut = i
		}
		if cut >= 0 {
			head := chat + "\n"
			if day != "" {
				head += day + "\n"
			}
			return strings.Join(lines[:cut], "\n") + "\n", head + strings.Join(lines[cut:], "\n") + "\n"
		}
		pos += len(l) + 1
	}
	return c, ""
}

func (e *Engine) learnBudget(ctx context.Context, chars int) {
	if chars > 0 && chars < e.budget(ctx) {
		e.Store.PutResult(ctx, learnedBudgetKey, strconv.Itoa(chars), time.Now())
		e.Log.Info("llm.budget", "chars", chars)
	}
}

// ---- use cases ----

// Summarize returns the structured summary of a scope and its message count.
// On a provider error part-way (e.g. the daily limit) it returns the parts
// that finished along with the error; those stay cached for the next try.
func (e *Engine) Summarize(ctx context.Context, sc store.Scope) (Summary, int, error) {
	t, err := e.build(ctx, sc, e.budget(ctx))
	if err != nil || t.count == 0 {
		return Summary{}, t.count, err
	}
	sum, err := e.list(ctx, t)
	return sum, t.count, err
}

// material is what a question or brief reads: the transcript when it fits
// in one request, else the structured summary of its parts.
func (e *Engine) material(ctx context.Context, t transcript) (string, error) {
	if len(t.chunks) == 1 {
		return "<transcript>\n" + t.chunks[0] + "\n</transcript>", nil
	}
	sum, err := e.list(ctx, t)
	if err != nil {
		return "", err
	}
	return "<summary>\n" + sum.Markdown(t.budget) + "\n</summary>", nil
}

// withMaterial runs fn on the scope's material, falling back to the
// structured summary if the whole transcript turns out too large.
func (e *Engine) withMaterial(ctx context.Context, sc store.Scope, fn func(material string) error) (int, error) {
	t, err := e.build(ctx, sc, e.budget(ctx))
	if err != nil || t.count == 0 {
		return t.count, err
	}
	m, err := e.material(ctx, t)
	if err == nil {
		err = fn(m)
	}
	if errors.Is(err, llm.ErrContextTooLong) && len(t.chunks) == 1 {
		if a, b := splitChunk(t.chunks[0]); b != "" {
			t.chunks, t.times = []string{a, b}, []map[string][]time.Time{t.times[0], t.times[0]}
			if m, err = e.material(ctx, t); err == nil {
				err = fn(m)
			}
		}
	}
	return t.count, err
}

// Ask answers a question about the scope. history holds earlier Q&A turns.
func (e *Engine) Ask(ctx context.Context, sc store.Scope, question string, history []llm.Turn) (string, int, error) {
	if len(history) > 12 {
		history = history[len(history)-12:]
	}
	var answer string
	n, err := e.withMaterial(ctx, sc, func(material string) (err error) {
		// Stable prefix (system + material) first, so providers with prefix caching reuse it across questions.
		turns := append(append([]llm.Turn{}, history...), llm.Turn{Role: "user", Text: question})
		answer, err = e.call(ctx, "ask", system+"\n"+askTask+"\n\n"+material, turns, false)
		return err
	})
	if err == nil && n == 0 {
		answer = "No messages in that range."
	}
	return answer, n, err
}

// Brief covers everything since the previous brief (or the last 24 h) and stores it.
// One request when the period fits in one chunk; otherwise the per-chunk lists
// (shared with summaries) plus one request to write the brief from them.
func (e *Engine) Brief(ctx context.Context, now time.Time) (string, error) {
	from := now.Add(-24 * time.Hour)
	if prev, err := e.Store.Briefs(ctx, 1); err == nil && len(prev) == 1 && prev[0].At.After(from.Add(-48*time.Hour)) {
		from = prev[0].At
	}
	start := time.Now()
	var text string
	n, err := e.withMaterial(ctx, store.Scope{From: from, To: now}, func(material string) (err error) {
		text, err = e.call(ctx, "brief", system+"\n\n"+material, []llm.Turn{{Role: "user", Text: briefTask}}, true)
		return err
	})
	if err != nil {
		return "", err
	}
	if n == 0 {
		text = "Quiet period: no new messages."
	}
	if err := e.Store.PutResult(ctx, "brief:"+now.Local().Format("2006-01-02"), text, now); err != nil {
		return "", err
	}
	e.Log.Info("brief", "messages", n, "ms", time.Since(start).Milliseconds())
	return text, nil
}
