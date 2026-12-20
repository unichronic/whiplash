package store

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func at(sec int64) time.Time { return time.Unix(sec, 0) }

func ids(t *testing.T, s *Store, sc Scope) []string {
	t.Helper()
	var out []string
	if err := s.Each(context.Background(), sc, func(m Message, _ string) error {
		out = append(out, m.ID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func eq(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
}

func TestUnreadAndScopes(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	g := "g@g.us"
	must(t, s.PutMessages(ctx, []Message{
		{Chat: g, ID: "1", At: at(100), Sender: "a", Name: "Asha", Text: "lunch?"},
		{Chat: g, ID: "2", At: at(200), Sender: "me", FromMe: true, Text: "yes"},
		{Chat: g, ID: "3", At: at(300), Sender: "b", Name: "Ben", Text: "1pm"},
	}, map[string]string{g: "Team"}))

	cs, _ := s.Chats(ctx)
	if len(cs) != 1 || cs[0].Name != "Team" || cs[0].Unread != 1 {
		t.Fatalf("chats %+v", cs) // my reply at 200 marked 1 as read
	}
	eq(t, ids(t, s, Scope{UnreadOnly: true}), "3")
	eq(t, ids(t, s, Scope{From: at(150), To: at(250)}), "2")

	must(t, s.MarkRead(ctx, g, at(50))) // never moves back
	eq(t, ids(t, s, Scope{UnreadOnly: true}), "3")
	must(t, s.MarkRead(ctx, g, at(300)))
	eq(t, ids(t, s, Scope{UnreadOnly: true}))
	must(t, s.MarkUnread(ctx, g))
	eq(t, ids(t, s, Scope{UnreadOnly: true}), "1", "3")

	// an empty name never overwrites a known one
	must(t, s.PutMessages(ctx, nil, map[string]string{g: ""}))
	if cs, _ := s.Chats(ctx); cs[0].Name != "Team" {
		t.Fatal("name lost")
	}
}

func TestSetUnreadCount(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	d := "d@s.whatsapp.net"
	must(t, s.PutMessages(ctx, []Message{
		{Chat: d, ID: "x", At: at(10), Text: "a"},
		{Chat: d, ID: "y", At: at(20), Text: "b"},
		{Chat: d, ID: "z", At: at(30), Text: "c"},
	}, nil))
	must(t, s.SetUnreadCount(ctx, d, 2))
	eq(t, ids(t, s, Scope{UnreadOnly: true}), "y", "z")
	must(t, s.SetUnreadCount(ctx, d, 9))
	eq(t, ids(t, s, Scope{UnreadOnly: true}), "x", "y", "z")
	must(t, s.SetUnreadCount(ctx, d, 0))
	eq(t, ids(t, s, Scope{UnreadOnly: true}))
}

func TestEditDeletePrune(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	c := "c@s.whatsapp.net"
	now := at(100 * 86400)
	must(t, s.PutMessages(ctx, []Message{
		{Chat: c, ID: "old", At: now.Add(-40 * 24 * time.Hour), Text: "old"},
		{Chat: c, ID: "new", At: now, Text: "typo"},
		{Chat: c, ID: "gone", At: now, Text: "oops"},
	}, nil))
	must(t, s.EditMessage(ctx, c, "new", "fixed"))
	must(t, s.DeleteMessage(ctx, c, "gone"))
	must(t, s.PutResult(ctx, "brief:2026-01-01", "b", now.Add(-60*24*time.Hour)))
	must(t, s.PutResult(ctx, "sum:x", "s", now.Add(-8*24*time.Hour)))
	must(t, s.Prune(ctx, now, 30*24*time.Hour))
	eq(t, ids(t, s, Scope{}), "new")
	s.Each(ctx, Scope{}, func(m Message, _ string) error {
		if m.Text != "fixed" {
			t.Fatal("edit lost")
		}
		return nil
	})
	if _, ok := s.Result(ctx, "sum:x"); ok {
		t.Fatal("old result kept")
	}
	if b, _ := s.Briefs(ctx, 5); len(b) != 1 || b[0].Day != "2026-01-01" {
		t.Fatalf("briefs %+v", b)
	}
}

func TestEventLog(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	log := slog.New(NewLogHandler(s, io.Discard, 7, false))
	log.Debug("noise")
	log.With("mode", "session").Info("run.start", "n", 3)
	ev, err := s.Events(ctx, 10, 7)
	if err != nil || len(ev) != 1 || ev[0].Name != "run.start" || string(ev[0].Attrs) != `{"mode":"session","n":3}` {
		t.Fatalf("events %+v %v", ev, err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestChatPreview(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	at := time.Unix(1000, 0)
	s.PutMessages(ctx, []Message{
		{Chat: "g@g.us", ID: "1", At: at, Sender: "a", Name: "Asha Rao", Text: "first"},
		{Chat: "g@g.us", ID: "2", At: at.Add(time.Minute), Sender: "a", Name: "Asha Rao", Text: "latest"},
		{Chat: "d@s.whatsapp.net", ID: "3", At: at, Sender: "me", FromMe: true, Text: "mine"},
	}, nil)
	cs, err := s.Chats(ctx)
	if err != nil || len(cs) != 2 || cs[0].Last != "Asha Rao: latest" || cs[1].Last != "You: mine" {
		t.Fatalf("%v %+v", err, cs)
	}
}

func TestMediaQueue(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	at := time.Unix(10_000, 0)
	img := Message{Chat: "g@g.us", ID: "1", At: at, Sender: "a", Text: "[image] look", Kind: "image", Media: []byte{1, 2}}
	must(t, s.PutMessages(ctx, []Message{img, {Chat: "g@g.us", ID: "2", At: at, Sender: "a", Text: "plain"}}, nil))
	p, err := s.PendingMedia(ctx, at.Add(-time.Hour), nil, 10)
	if err != nil || len(p) != 1 || p[0].Kind != "image" || len(p[0].Media) != 2 {
		t.Fatalf("%v %+v", err, p)
	}
	if p, _ := s.PendingMedia(ctx, at.Add(time.Hour), nil, 10); len(p) != 0 {
		t.Fatal("since ignored")
	}
	if p, _ := s.PendingMedia(ctx, time.Time{}, []string{"other"}, 10); len(p) != 0 {
		t.Fatal("chat filter ignored")
	}
	must(t, s.Described(ctx, "g@g.us", "1", "[image: a cat] look"))
	// The same message arriving again (history sync) keeps its description.
	must(t, s.PutMessages(ctx, []Message{img}, nil))
	if p, _ := s.PendingMedia(ctx, time.Time{}, nil, 10); len(p) != 0 {
		t.Fatalf("re-queued after description: %+v", p)
	}
	var text string
	must(t, s.Each(ctx, Scope{}, func(m Message, _ string) error {
		if m.ID == "1" {
			text = m.Text
		}
		return nil
	}))
	if text != "[image: a cat] look" {
		t.Fatalf("description lost: %q", text)
	}
	// Three failures and it is left alone.
	vn := Message{Chat: "g@g.us", ID: "3", At: at, Sender: "a", Text: "[voice note]", Kind: "audio", Media: []byte{3}}
	must(t, s.PutMessages(ctx, []Message{vn}, nil))
	for i := 0; i < 3; i++ {
		must(t, s.MediaFailed(ctx, "g@g.us", "3"))
	}
	if p, _ := s.PendingMedia(ctx, time.Time{}, nil, 10); len(p) != 0 {
		t.Fatal("failed item retried forever")
	}
}
