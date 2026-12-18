package digest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/unichronic/whiplash/internal/llm"
	"github.com/unichronic/whiplash/internal/store"
)

func setup(t *testing.T, n int) (*Engine, *llm.Fake) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	var msgs []store.Message
	for i := 0; i < n; i++ {
		msgs = append(msgs, store.Message{Chat: "g@g.us", ID: fmt.Sprint(i), At: time.Unix(int64(1000+i*600), 0),
			Sender: "a@s.whatsapp.net", Name: "Asha Rao", Text: fmt.Sprintf("message number %d", i)})
	}
	if err := s.PutMessages(context.Background(), msgs, map[string]string{"g@g.us": "Team"}); err != nil {
		t.Fatal(err)
	}
	f := &llm.Fake{Reply: echoList}
	return &Engine{Store: s, LLM: f, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, f
}

// echoList answers like a well-behaved model: one bullet per transcript line.
var lineRe = regexp.MustCompile(`\[(\d\d:\d\d)\] (\w+): (.+)`)

func echoList(sys string, _ []llm.Turn) (string, error) {
	var b strings.Builder
	b.WriteString("Sure! Here it is:\n## Team\n")
	for _, m := range lineRe.FindAllStringSubmatch(sys, -1) {
		fmt.Fprintf(&b, "- 01 Jan %s %s: %s\n", m[1], m[2], m[3])
	}
	return b.String(), nil
}

func TestTranscript(t *testing.T) {
	e, _ := setup(t, 3)
	tr, err := e.build(context.Background(), store.Scope{}, 10000)
	if err != nil || tr.count != 3 || len(tr.chunks) != 1 {
		t.Fatalf("%+v %v", tr, err)
	}
	c := tr.chunks[0]
	if !strings.Contains(c, "## Team") || !strings.Contains(c, "] Asha: message number 0") || strings.Contains(c, "Rao") ||
		strings.Count(c, "-- ") != 1 {
		t.Fatalf("transcript:\n%s", c)
	}
}

func TestParseSummary(t *testing.T) {
	now := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
	s := parseSummary(`Here's the summary:
## Needs you
- [Hackathon core] 16 Dec 17:04 Asha: **send the sponsor deck** by Monday
- [Ravi] Fri 02 Jan 18:19 Ravi: confirm dinner Saturday 8 pm

## **Hackathon core**
- 16 Dec 16:04 Asha: Decided on the Auditorium; Ben books it
- 16:24 Ben: will book tomorrow
- Chen shared poster draft v2

## Quiet group
`, now)
	if len(s.Needs) != 2 || s.Needs[0].Chat != "Hackathon core" || s.Needs[0].Text != "send the sponsor deck by Monday" {
		t.Fatalf("needs %+v", s.Needs)
	}
	if got := s.Needs[0].At; got != time.Date(2025, 12, 16, 17, 4, 0, 0, time.UTC) { // December read in January: last year
		t.Fatalf("needs time %v", got)
	}
	if len(s.Chats) != 1 || s.Chats[0].Chat != "Hackathon core" || len(s.Chats[0].Items) != 3 {
		t.Fatalf("chats %+v", s.Chats) // the empty "Quiet group" is dropped
	}
	it := s.Chats[0].Items
	if it[1].Who != "Ben" || it[1].At.Day() != 16 || it[1].At.Hour() != 16 { // date carried from the line above
		t.Fatalf("carried date %+v", it[1])
	}
	if !it[2].At.IsZero() || it[2].Text != "Chen shared poster draft v2" {
		t.Fatalf("untimed item %+v", it[2])
	}
}

func TestBareNeedsAndRealDates(t *testing.T) {
	now := time.Date(2026, 12, 17, 20, 0, 0, 0, time.Local)
	s := parseSummary(`## Needs you
- Hackathon core 17:46 Asha: send sponsor deck to Infosys by Monday
## Hackathon core
- 16 Dec 16:46 Asha: decided auditorium
- 18 Dec 18:16 Chen: posted poster draft v2
- 16:46 Asha: same time, next day`, now)
	if s.Needs[0].Chat != "Hackathon core" || s.Needs[0].Who != "Asha" || s.Needs[0].At.Hour() != 17 {
		t.Fatalf("bare needs line: %+v", s.Needs[0])
	}
	d := func(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, time.Local) }
	s.resolveDates(map[string][]time.Time{
		"Hackathon core|17:46": {d(17, 17, 46)},
		"Hackathon core|16:46": {d(17, 16, 46), d(18, 16, 46)},
		"Hackathon core|18:16": {d(17, 18, 16)},
	})
	it := s.Chats[0].Items
	if !s.Needs[0].At.Equal(d(17, 17, 46)) || !it[0].At.Equal(d(17, 16, 46)) || !it[1].At.Equal(d(17, 18, 16)) || !it[2].At.Equal(d(18, 16, 46)) {
		t.Fatalf("dates not taken from the transcript: needs %v, items %v %v %v", s.Needs[0].At, it[0].At, it[1].At, it[2].At)
	}
}

func TestMergeAndOrder(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 1, 1, h, 0, 0, 0, time.UTC) }
	a := Summary{Needs: []Item{{Chat: "A", Text: "reply to Asha"}}, Chats: []Section{{Chat: "B", Items: []Item{{At: at(9), Text: "b1"}}}}}
	a.merge(Summary{
		Needs: []Item{{Chat: "A", Text: "Reply to Asha"}}, // same ask seen in two parts
		Chats: []Section{{Chat: "A", Items: []Item{{At: at(8), Text: "a1"}}}, {Chat: "B", Items: []Item{{At: at(10), Text: "b2"}}}},
	})
	s := a.sorted()
	if len(s.Needs) != 1 || len(s.Chats) != 2 || s.Chats[0].Chat != "A" || len(s.Chats[1].Items) != 2 {
		t.Fatalf("%+v", s)
	}
	md := s.Markdown(0)
	if !strings.Contains(md, "## Needs you\n- [A] reply to Asha") || strings.Index(md, "## A") > strings.Index(md, "## B") {
		t.Fatalf("markdown:\n%s", md)
	}
	if trimmed := s.Markdown(40); len(trimmed) > len(md) || !strings.Contains(trimmed, "b2") {
		t.Fatalf("trim keeps newest:\n%s", trimmed)
	}
}

func TestSummarizeCachesAndSplits(t *testing.T) {
	ctx := context.Background()
	e, f := setup(t, 40)

	sum, n, err := e.Summarize(ctx, store.Scope{})
	if err != nil || n != 40 || len(f.Calls) != 1 || len(sum.Chats) != 1 || len(sum.Chats[0].Items) != 40 {
		t.Fatalf("%+v %d %v calls=%d", sum, n, err, len(f.Calls))
	}
	e.Summarize(ctx, store.Scope{}) // same messages: served from cache
	if len(f.Calls) != 1 {
		t.Fatalf("cache miss: %d calls", len(f.Calls))
	}

	// Small per-request limit: several parts, merged in code with no extra request.
	e.ContextTokens = 500
	f.Calls = nil
	var progress []int
	e.Progress = func(done, total int, partial Summary) { progress = append(progress, done) }
	sum, _, err = e.Summarize(ctx, store.Scope{})
	if err != nil || len(f.Calls) < 2 || len(progress) != len(f.Calls) {
		t.Fatalf("parts: %v calls=%d progress=%v", err, len(f.Calls), progress)
	}
	items := sum.Chats[0].Items
	if len(sum.Chats) != 1 || len(items) != 40 || items[0].Text != "message number 0" || items[39].Text != "message number 39" {
		t.Fatalf("merged parts out of order or lost: %d chats, %d items", len(sum.Chats), len(items))
	}
}

func TestSplitsOnlyTheFailingPart(t *testing.T) {
	ctx := context.Background()
	e, f := setup(t, 40)
	e.ContextTokens = 1000 // ~1.2k chars per chunk
	tr, _ := e.build(ctx, store.Scope{}, e.budget(ctx))
	n := len(tr.chunks)
	cutoffs := 0
	f.Reply = func(sys string, turns []llm.Turn) (string, error) {
		if strings.Contains(sys, "message number 20\n") && cutoffs == 0 {
			cutoffs++
			return "", llm.ErrTruncated // one part's answer is cut off once
		}
		return echoList(sys, turns)
	}
	sum, _, err := e.Summarize(ctx, store.Scope{})
	if err != nil || len(sum.Chats[0].Items) != 40 {
		t.Fatalf("%v, %d items", err, len(sum.Chats[0].Items))
	}
	// n parts + the one cut-off attempt + one extra for its two halves; nothing else redone.
	if len(f.Calls) != n+2 {
		t.Fatalf("want %d calls (only the failing part split), got %d", n+2, len(f.Calls))
	}
	if _, ok := e.Store.Result(ctx, learnedBudgetKey); ok {
		t.Fatal("a cut-off answer must not shrink future requests")
	}

	// An input-size refusal does teach the budget.
	f.Calls = nil
	e.Store.DeleteResult(ctx, learnedBudgetKey)
	e.Summarize(ctx, store.Scope{From: time.Unix(1, 0)}) // different scope: cache misses
	f.Reply = func(sys string, turns []llm.Turn) (string, error) {
		if len(sys) > 1200 {
			return "", llm.ErrContextTooLong
		}
		return echoList(sys, turns)
	}
	e.ContextTokens = 5000
	if sum, _, err := e.Summarize(ctx, store.Scope{To: time.Unix(1<<40, 0)}); err != nil || len(sum.Chats[0].Items) != 40 {
		t.Fatalf("%v", err)
	}
	if b := e.budget(ctx); b >= 6000 {
		t.Fatalf("learned budget not used: %d", b)
	}
}

func TestPartialOnProviderLimit(t *testing.T) {
	e, f := setup(t, 40)
	e.ContextTokens = 500 // ~600 chars per chunk: several parts
	f.Reply = func(sys string, turns []llm.Turn) (string, error) {
		if len(f.Calls) > 2 {
			return "", llm.ErrRateLimited
		}
		return echoList(sys, turns)
	}
	sum, n, err := e.Summarize(context.Background(), store.Scope{})
	if !errors.Is(err, llm.ErrRateLimited) || n != 40 || len(sum.Chats) != 1 || len(sum.Chats[0].Items) == 0 {
		t.Fatalf("want partial summary + error, got %v %d %+v", err, n, sum)
	}
	f.Reply = func(string, []llm.Turn) (string, error) { return "", llm.ErrRefused }
	if _, _, err := e.Ask(context.Background(), store.Scope{}, "q?", nil); !errors.Is(err, llm.ErrRefused) {
		t.Fatal(err)
	}
}

func TestBriefCoversSinceLast(t *testing.T) {
	ctx := context.Background()
	e, f := setup(t, 0)
	f.Reply = nil // plain "ok"
	now := time.Unix(100000, 0)
	e.Store.PutMessages(ctx, []store.Message{{Chat: "c@s.whatsapp.net", ID: "1", At: now.Add(-time.Hour), Text: "hi"}}, nil)
	if _, err := e.Brief(ctx, now); err != nil || len(f.Calls) != 1 {
		t.Fatalf("%v calls=%d", err, len(f.Calls))
	}
	text, err := e.Brief(ctx, now.Add(time.Hour)) // nothing new since the last brief
	if err != nil || text != "Quiet period: no new messages." || len(f.Calls) != 1 {
		t.Fatalf("%q %v calls=%d", text, err, len(f.Calls))
	}
	if b, _ := e.Store.Briefs(ctx, 5); len(b) != 1 { // same day: overwritten, not duplicated
		t.Fatalf("briefs %+v", b)
	}
}
