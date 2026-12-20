package wa

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/unichronic/whiplash/internal/store"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestTextOf(t *testing.T) {
	s := proto.String
	cases := []struct {
		m    *waE2E.Message
		want string
	}{
		{&waE2E.Message{Conversation: s("hi")}, "hi"},
		{&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: s("link")}}, "link"},
		{&waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: s("pic")}}, "[image] pic"},
		{&waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}, "[image]"},
		{&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileName: s("a.pdf")}}, "[document] a.pdf"},
		{&waE2E.Message{AudioMessage: &waE2E.AudioMessage{}}, "[voice note]"},
		{&waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: s("👍")}}, ""},
		{&waE2E.Message{}, ""},
		{nil, ""},
	}
	for _, c := range cases {
		if got := textOf(c.m); got != c.want {
			t.Errorf("textOf(%v) = %q, want %q", c.m, got, c.want)
		}
	}
}

func TestSharesOneDatabase(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c, err := New(context.Background(), st, slog.New(slog.NewTextHandler(io.Discard, nil)), false)
	if err != nil {
		t.Fatal(err)
	}
	if c.Paired() || c.Connected() {
		t.Fatal("fresh store must be unpaired")
	}
	if err := c.Connect(context.Background()); err != ErrNotPaired {
		t.Fatalf("want ErrNotPaired, got %v", err)
	}
}

func TestAnnotate(t *testing.T) {
	names := map[string]string{"919800000000": "Me", "919811111111": "Asha", "12345": "Ben"}
	name := func(u string) string { return names[u] }
	got := annotate("@919800000000 can you check with @12345? cc @919899999999",
		[]string{"919800000000@s.whatsapp.net", "12345@lid", "919899999999@s.whatsapp.net"},
		"919811111111@s.whatsapp.net", name)
	want := "(to Asha) @Me can you check with @Ben? cc @919899999999" // unknown numbers stay as they are
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if got := annotate("plain", nil, "", name); got != "plain" {
		t.Fatal(got)
	}
}

// Reading in the app must never show up on WhatsApp: no read receipts (blue
// ticks), no online/typing presence, no messages sent. This guards the source.
func TestNeverTellsWhatsAppWeRead(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, call := range []string{".MarkRead(", ".SendPresence(", ".SendChatPresence(", ".SendMessage(", ".SubscribePresence("} {
			if strings.Contains(string(b), "cli"+call) {
				t.Errorf("%s calls cli%s: reading in the app would become visible on WhatsApp", f, call)
			}
		}
	}
}

func TestMediaOf(t *testing.T) {
	if k, d := mediaOf(&waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("x")}}); k != "image" || len(d) == 0 {
		t.Fatalf("image: %q", k)
	}
	if k, _ := mediaOf(&waE2E.Message{AudioMessage: &waE2E.AudioMessage{PTT: proto.Bool(true)}}); k != "audio" {
		t.Fatalf("audio: %q", k)
	}
	if k, d := mediaOf(&waE2E.Message{Conversation: proto.String("see https://go.dev/doc, ok")}); k != "link" || string(d) != "https://go.dev/doc," {
		t.Fatalf("link: %q %q", k, d)
	}
	withPreview := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("https://go.dev"), Title: proto.String("The Go Programming Language"), Description: proto.String("Build simple, secure software.")}}
	if k, _ := mediaOf(withPreview); k != "" {
		t.Fatal("previewed link queued for fetching")
	}
	if got := textOf(withPreview); got != "https://go.dev [link: The Go Programming Language — Build simple, secure software.]" {
		t.Fatalf("preview text: %q", got)
	}
	if k, _ := mediaOf(&waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}); k != "" {
		t.Fatal("sticker queued")
	}
}
