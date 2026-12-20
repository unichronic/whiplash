package mobile

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestNextBrief(t *testing.T) {
	loc := time.FixedZone("IST", 5*3600+1800)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 17, h, m, 0, 0, loc) }
	cases := []struct {
		now  time.Time
		last string
		want time.Duration
	}{
		{at(5, 0), "2026-12-16", time.Hour},                      // before 06:00: wait for it
		{at(7, 30), "2026-12-16", 0},                             // docked after 06:00, today's not written: now
		{at(7, 30), "2026-12-17", 22*time.Hour + 30*time.Minute}, // already written: tomorrow
		{at(23, 0), "", 0},                                       // first ever dock
	}
	for _, c := range cases {
		if got := nextBrief(c.now, "06:00", c.last); got != c.want {
			t.Errorf("nextBrief(%v, %q) = %v, want %v", c.now, c.last, got, c.want)
		}
	}
}

func TestStartSettingsAndLifecycle(t *testing.T) {
	dir := t.TempDir()
	if err := Start(dir, "Asia/Kolkata", nil); err != nil {
		t.Fatal(err)
	}
	defer Stop()

	if err := SaveSettings(`{"base_url":"http://x","model":"m","api_key":"secret","brief_at":"07:15"}`); err != nil {
		t.Fatal(err)
	}
	SaveSettings(`{"model":"m2"}`) // partial update keeps the key
	s := GetSettings()
	if strings.Contains(s, "secret") || !strings.Contains(s, `"key_set":true`) || !strings.Contains(s, `"model":"m2"`) {
		t.Fatalf("settings leak or lost: %s", s)
	}
	if SaveSettings(`{"brief_at":"7am"}`) == nil {
		t.Fatal("bad brief time accepted")
	}

	var st map[string]any
	json.Unmarshal([]byte(Status()), &st)
	if st["paired"] != false {
		t.Fatalf("status %v", st)
	}
	chats, err := Chats()
	if err != nil || chats != "[]" {
		t.Fatalf("%q %v", chats, err)
	}
	out, err := Digest(`{"unread_only":true}`)
	if err != nil || !strings.Contains(out, "No messages") {
		t.Fatalf("%q %v", out, err)
	}

	// A reason wakes the core; losing it ends the run and logs run.end.
	SetReason("power", true)
	SetReason("power", false)
	if d := Debug(); !strings.Contains(d, `"run.start"`) || !strings.Contains(d, `"run.end"`) {
		t.Fatalf("debug missing run events: %s", d)
	}
}

// TestImportRules enforces DESIGN.md §4.
func TestImportRules(t *testing.T) {
	allowed := map[string][]string{
		"github.com/unichronic/whiplash/internal/store":  {},
		"github.com/unichronic/whiplash/internal/llm":    {},
		"github.com/unichronic/whiplash/internal/enrich": {"github.com/unichronic/whiplash/internal/store", "github.com/unichronic/whiplash/internal/llm"},
		"github.com/unichronic/whiplash/internal/wa":     {"github.com/unichronic/whiplash/internal/store"},
		"github.com/unichronic/whiplash/internal/digest": {"github.com/unichronic/whiplash/internal/store", "github.com/unichronic/whiplash/internal/llm"},
	}
	for pkg, ok := range allowed {
		out, err := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, pkg).Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range strings.Fields(string(out)) {
			if !strings.HasPrefix(imp, "github.com/unichronic/whiplash/") {
				continue
			}
			found := false
			for _, a := range ok {
				found = found || a == imp
			}
			if !found {
				t.Errorf("%s must not import %s", pkg, imp)
			}
		}
	}
}
