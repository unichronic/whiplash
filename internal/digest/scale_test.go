package digest

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/unichronic/whiplash/internal/llm"
	"github.com/unichronic/whiplash/internal/store"
)

// TestLiveScale summarizes N synthetic unread messages across 30 chats with
// three asks of "Me" buried inside, against a real provider. Skipped unless
// WPASS_LLM_KEY and WPASS_SCALE (e.g. 1500) are set.
func TestLiveScale(t *testing.T) {
	key, n := os.Getenv("WPASS_LLM_KEY"), 0
	n, _ = strconv.Atoi(os.Getenv("WPASS_SCALE"))
	if key == "" || n == 0 {
		t.Skip("WPASS_LLM_KEY / WPASS_SCALE not set")
	}
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	r := rand.New(rand.NewSource(1))
	people := []string{"Asha Rao", "Ben K", "Chen Li", "Divya S", "Eli M", "Farah N", "Gopal R", "Hana T"}
	lines := []string{
		"ok", "haha", "👍", "sounds good", "anyone free tomorrow?", "running 10 min late",
		"did you see the update on the portal?", "sharing the doc in a bit",
		"the meeting moved to 4pm, same room", "can someone check the build, it's failing on main again",
		"I think we should push the launch by a week, QA found two blockers in payments",
		"tickets for the concert go on sale Friday 10am, who's in?", "[image] screenshot",
		"reminder: rent is due on the 5th", "lol same", "new menu at the canteen is actually good",
	}
	needles := map[int]string{
		n / 5:      "@Me please approve the budget sheet by Thursday",
		n / 2:      "@Me can you call the landlord about the leak today?",
		n * 9 / 10: "@Me your passport appointment got moved to Monday 9am, confirm?",
	}
	start := time.Now().Add(-20 * time.Hour)
	msgs := make([]store.Message, 0, n)
	names := map[string]string{}
	for i := 0; i < n; i++ {
		chat := fmt.Sprintf("g%02d@g.us", r.Intn(30))
		names[chat] = fmt.Sprintf("Group %02d", chat[1:3][0]-'0'+(chat[2]-'0'))
		text := lines[r.Intn(len(lines))]
		if nd, ok := needles[i]; ok {
			text = nd
		}
		p := people[r.Intn(len(people))]
		msgs = append(msgs, store.Message{Chat: chat, ID: fmt.Sprint(i), At: start.Add(time.Duration(i) * 45 * time.Second),
			Sender: p, Name: p, Text: text})
	}
	for c := range names {
		names[c] = "Group " + c[1:3]
	}
	if err := s.PutMessages(ctx, msgs, names); err != nil {
		t.Fatal(err)
	}

	calls := 0
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	e := &Engine{Store: s, ContextTokens: 8000, Log: log, LLM: countCalls{&llm.OpenAICompat{
		BaseURL: os.Getenv("WPASS_LLM_URL"), Model: os.Getenv("WPASS_LLM_MODEL"), Key: key,
		ReasoningEffort: os.Getenv("WPASS_LLM_REASONING")}, &calls}}

	full, _ := e.build(ctx, store.Scope{UnreadOnly: true}, 1<<30)
	t.Logf("transcript: %d messages, %d chars (%.0f chars/message, ~%d tokens)",
		full.count, len(full.chunks[0]), float64(len(full.chunks[0]))/float64(full.count), len(full.chunks[0])/4)

	t0 := time.Now()
	sum, cnt, err := e.Summarize(ctx, store.Scope{UnreadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	learned, _ := s.Result(ctx, learnedBudgetKey)
	t.Logf("SUMMARY of %d messages: %d LLM calls, %v, learned budget %s chars\n%s",
		cnt, calls, time.Since(t0).Round(time.Second), learned, sum.Markdown(0))
	low := strings.ToLower(sum.Markdown(0))
	for _, want := range []string{"budget sheet", "landlord", "passport"} {
		if !strings.Contains(low, want) {
			t.Errorf("summary lost the ask about %q", want)
		}
	}
}

type countCalls struct {
	p llm.Provider
	n *int
}

func (c countCalls) Complete(ctx context.Context, sys string, turns []llm.Turn) (llm.Response, error) {
	*c.n++
	return c.p.Complete(ctx, sys, turns)
}
