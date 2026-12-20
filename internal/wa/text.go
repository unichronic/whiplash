package wa

import (
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"go.mau.fi/whatsmeow/proto/waE2E"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

const (
	waProtoRevoke = waE2E.ProtocolMessage_REVOKE
	waProtoEdit   = waE2E.ProtocolMessage_MESSAGE_EDIT
)

// textOf returns what a person would read; "" for reactions, stickers and protocol noise.
func textOf(m *waE2E.Message) string {
	if m == nil {
		return ""
	}
	if t := m.GetConversation(); t != "" {
		return t
	}
	if x := m.GetExtendedTextMessage(); x.GetText() != "" {
		t := x.GetText()
		// WhatsApp's own link preview travels with the message: free context.
		if title := strings.TrimSpace(x.GetTitle()); title != "" {
			if d := strings.TrimSpace(x.GetDescription()); d != "" && d != title {
				title += " — " + clip(d, 160)
			}
			t += " [link: " + clip(title, 220) + "]"
		}
		return t
	}
	tag := func(kind, s string) string { return strings.TrimSpace("[" + kind + "] " + s) }
	switch {
	case m.GetImageMessage() != nil:
		return tag("image", m.GetImageMessage().GetCaption())
	case m.GetVideoMessage() != nil:
		return tag("video", m.GetVideoMessage().GetCaption())
	case m.GetDocumentMessage() != nil:
		d := m.GetDocumentMessage()
		return tag("document", firstNonEmpty(d.GetCaption(), d.GetFileName()))
	case m.GetDocumentWithCaptionMessage() != nil:
		return textOf(m.GetDocumentWithCaptionMessage().GetMessage())
	case m.GetAudioMessage() != nil:
		return "[voice note]"
	case m.GetLocationMessage() != nil:
		return tag("location", m.GetLocationMessage().GetName())
	case m.GetContactMessage() != nil:
		return tag("contact", m.GetContactMessage().GetDisplayName())
	case m.GetPollCreationMessage() != nil:
		return tag("poll", m.GetPollCreationMessage().GetName())
	case m.GetPollCreationMessageV3() != nil:
		return tag("poll", m.GetPollCreationMessageV3().GetName())
	}
	return ""
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

var urlRe = regexp.MustCompile(`https?://[^\s<>"']+`)

// mediaOf says what a message carries that enrich can turn into text:
// a photo or voice note (with what's needed to download it), or a link
// without WhatsApp's preview. Stickers and videos are left out.
func mediaOf(m *waE2E.Message) (kind string, data []byte) {
	switch {
	case m.GetImageMessage() != nil:
		b, _ := proto.Marshal(m.GetImageMessage())
		return "image", b
	case m.GetAudioMessage() != nil:
		b, _ := proto.Marshal(m.GetAudioMessage())
		return "audio", b
	}
	text := m.GetConversation()
	if x := m.GetExtendedTextMessage(); x != nil {
		if x.GetTitle() != "" {
			return "", nil // already described by WhatsApp's preview
		}
		text = x.GetText()
	}
	if u := urlRe.FindString(text); u != "" {
		return "link", []byte(u)
	}
	return "", nil
}

// contextOf returns the message's ContextInfo (mentions, quoted reply), if any.
func contextOf(m *waE2E.Message) *waE2E.ContextInfo {
	switch {
	case m.GetExtendedTextMessage() != nil:
		return m.GetExtendedTextMessage().GetContextInfo()
	case m.GetImageMessage() != nil:
		return m.GetImageMessage().GetContextInfo()
	case m.GetVideoMessage() != nil:
		return m.GetVideoMessage().GetContextInfo()
	case m.GetDocumentMessage() != nil:
		return m.GetDocumentMessage().GetContextInfo()
	case m.GetAudioMessage() != nil:
		return m.GetAudioMessage().GetContextInfo()
	}
	return nil
}

// annotate makes "who said what to whom" readable to the model:
// "@919876543210" becomes "@Asha" (or "@Me"), and a reply gets "(to Ben)".
// Without this, a request mentioning you shows up as a bare number and never
// reaches "Needs you". name resolves a JID's user part; "" leaves it as is.
func annotate(text string, mentions []string, replyTo string, name func(user string) string) string {
	for _, j := range mentions {
		user, _, _ := strings.Cut(j, "@")
		if n := name(user); n != "" {
			text = strings.ReplaceAll(text, "@"+user, "@"+n)
		}
	}
	if user, _, _ := strings.Cut(replyTo, "@"); user != "" {
		if n := name(user); n != "" {
			text = "(to " + n + ") " + text
		}
	}
	return text
}

// waLogger routes whatsmeow's log into slog. Its errors become "error"
// events; everything else is DEBUG (logcat only, and only with debug on).
type waLogger struct {
	log    *slog.Logger
	module string
	debug  bool
}

func (l *waLogger) Errorf(msg string, args ...any) {
	l.log.Warn("error", "where", l.module, "err", fmt.Sprintf(msg, args...))
}
func (l *waLogger) Warnf(msg string, args ...any)  { l.dbg(msg, args...) }
func (l *waLogger) Infof(msg string, args ...any)  { l.dbg(msg, args...) }
func (l *waLogger) Debugf(msg string, args ...any) { l.dbg(msg, args...) }
func (l *waLogger) dbg(msg string, args ...any) {
	if l.debug {
		l.log.Debug(l.module + ": " + fmt.Sprintf(msg, args...))
	}
}
func (l *waLogger) Sub(module string) waLog.Logger {
	return &waLogger{log: l.log, module: l.module + "/" + module, debug: l.debug}
}
