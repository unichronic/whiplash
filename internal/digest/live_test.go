package digest

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/unichronic/whiplash/internal/llm"
	"github.com/unichronic/whiplash/internal/store"
)

// TestLive runs the real pipeline against an OpenAI-compatible provider.
// Skipped unless WPASS_LLM_KEY is set, e.g.:
//
//	WPASS_LLM_KEY=... WPASS_LLM_URL=https://api.groq.com/openai/v1 WPASS_LLM_MODEL=openai/gpt-oss-120b go test -run Live -v ./internal/digest
func TestLive(t *testing.T) {
	key := os.Getenv("WPASS_LLM_KEY")
	if key == "" {
		t.Skip("WPASS_LLM_KEY not set")
	}
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	now := time.Now()
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	team, ravi := "120363@g.us", "919800000001@s.whatsapp.net"
	s.PutMessages(ctx, []store.Message{
		{Chat: team, ID: "1", At: ago(300), Sender: "a", Name: "Asha Rao", Text: "Hackathon venue options: Hall A (200 seats) or the Auditorium (400)"},
		{Chat: team, ID: "2", At: ago(290), Sender: "b", Name: "Ben K", Text: "Auditorium needs booking by Friday, costs 15k"},
		{Chat: team, ID: "3", At: ago(250), Sender: "me", FromMe: true, Text: "Registrations are at 260 so far"},
		{Chat: team, ID: "4", At: ago(120), Sender: "a", Name: "Asha Rao", Text: "Decided: Auditorium. Ben please book it"},
		{Chat: team, ID: "5", At: ago(100), Sender: "b", Name: "Ben K", Text: "ok booking tomorrow"},
		{Chat: team, ID: "6", At: ago(60), Sender: "a", Name: "Asha Rao", Text: "@Me can you send the sponsor deck to Infosys by Monday?"},
		{Chat: team, ID: "7", At: ago(30), Sender: "c", Name: "Chen", Text: "[image] poster draft v2"},
		{Chat: ravi, ID: "8", At: ago(45), Sender: ravi, Name: "Ravi", Text: "Are we still on for dinner Saturday 8pm?"},
		{Chat: ravi, ID: "9", At: ago(44), Sender: ravi, Name: "Ravi", Text: "I'll book the table if yes"},
	}, map[string]string{team: "Hackathon core", ravi: "Ravi"})

	e := &Engine{Store: s, ContextTokens: 8000, Log: slog.Default(), LLM: &llm.OpenAICompat{
		BaseURL: os.Getenv("WPASS_LLM_URL"), Model: os.Getenv("WPASS_LLM_MODEL"), Key: key,
		ReasoningEffort: os.Getenv("WPASS_LLM_REASONING")}}

	start := time.Now()
	sum, n, err := e.Summarize(ctx, store.Scope{UnreadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("SUMMARY (%d unread messages, %v):\n%s", n, time.Since(start).Round(time.Millisecond), sum.Markdown(0))
	if n != 6 { // 4-7 after my reply in the team chat, plus Ravi's two
		t.Errorf("unread count %d, want 6", n)
	}
	low := strings.ToLower(sum.Markdown(0))
	for _, want := range []string{"auditorium", "sponsor", "ravi"} {
		if !strings.Contains(low, want) {
			t.Errorf("summary misses %q", want)
		}
	}

	start = time.Now()
	ans, _, err := e.Ask(ctx, store.Scope{Chats: []string{team}}, "Which venue did we pick and who is booking it?", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("ASK (%v):\n%s", time.Since(start).Round(time.Millisecond), ans)
	if l := strings.ToLower(ans); !strings.Contains(l, "auditorium") || !strings.Contains(l, "ben") {
		t.Errorf("answer misses facts")
	}
	ans2, _, err := e.Ask(ctx, store.Scope{Chats: []string{team}}, "How much does it cost?",
		[]llm.Turn{{Role: "user", Text: "Which venue did we pick and who is booking it?"}, {Role: "assistant", Text: ans}})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("FOLLOW-UP:\n%s", ans2)
	if !strings.Contains(ans2, "15") {
		t.Errorf("follow-up misses the cost")
	}

	start = time.Now()
	brief, err := e.Brief(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("BRIEF (%v):\n%s", time.Since(start).Round(time.Millisecond), brief)
	if !strings.Contains(strings.ToLower(brief), "needs you") {
		t.Errorf("brief misses the Needs you section")
	}
}
