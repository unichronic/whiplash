// Package wa is the WhatsApp adapter. whatsmeow types never leave it: it
// turns events into store.Message rows and read markers.
package wa

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waE2E"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/unichronic/whiplash/internal/store"
)

var ErrNotPaired = errors.New("not linked to WhatsApp yet")

func init() {
	// Ask for little history at link time: 7 days, no full sync (DESIGN.md §5).
	h := wastore.DeviceProps.HistorySyncConfig
	h.FullSyncDaysLimit = proto.Uint32(7)
	h.RecentSyncDaysLimit = proto.Uint32(7)
	h.FullSyncSizeMbLimit = proto.Uint32(20)
	h.StorageQuotaMb = proto.Uint32(100)
	wastore.DeviceProps.RequireFullSync = proto.Bool(false)
	wastore.SetOSInfo("Whiplash", [3]uint32{0, 1, 0})
}

type Client struct {
	cli *whatsmeow.Client
	st  *store.Store
	log *slog.Logger

	OnChange func() // chats changed (after a flush)
	OnPaired func() // pairing finished

	mu      sync.Mutex
	buf     []store.Message
	names   map[string]string
	reads   map[string]time.Time
	unreads map[string]bool
	timer   *time.Timer
	synced  chan struct{}
}

func New(ctx context.Context, st *store.Store, log *slog.Logger, debug bool) (*Client, error) {
	wl := &waLogger{log: log, debug: debug, module: "wa"}
	container := sqlstore.NewWithDB(st.DB(), "sqlite3", wl.Sub("db"))
	if err := container.Upgrade(ctx); err != nil {
		return nil, fmt.Errorf("whatsmeow store: %w", err)
	}
	dev, err := container.GetFirstDevice(ctx)
	if err != nil {
		return nil, err
	}
	c := &Client{st: st, log: log, OnChange: func() {}, OnPaired: func() {}}
	c.cli = whatsmeow.NewClient(dev, wl.Sub("client"))
	c.cli.EnableAutoReconnect = false
	c.cli.AddEventHandler(c.handle)
	return c, nil
}

func (c *Client) Paired() bool    { return c.cli.Store.ID != nil }
func (c *Client) Connected() bool { return c.cli.IsConnected() && c.cli.IsLoggedIn() }

// SetAutoReconnect is on while docked (charger pays) and off on battery.
func (c *Client) SetAutoReconnect(on bool) { c.cli.EnableAutoReconnect = on }

// Connect connects and waits until the server has delivered everything queued
// while we were offline (capped at 30 s).
func (c *Client) Connect(ctx context.Context) error {
	if !c.Paired() {
		return ErrNotPaired
	}
	if c.cli.IsConnected() {
		return nil
	}
	synced := make(chan struct{})
	c.mu.Lock()
	c.synced = synced
	c.mu.Unlock()
	start := time.Now()
	if err := c.cli.ConnectContext(ctx); err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	timedOut := false
	select {
	case <-synced:
	case <-time.After(30 * time.Second):
		timedOut = true
	case <-ctx.Done():
		return ctx.Err()
	}
	c.flush()
	c.log.Info("wa.catchup", "ms", time.Since(start).Milliseconds(), "timed_out", timedOut)
	// whatsmeow fetches app state (contact names, mutes) only once, right
	// after linking; retry any part that never synced. No-op once synced.
	for _, name := range appstate.AllPatchNames {
		if err := c.cli.FetchAppState(ctx, name, false, true); err != nil {
			c.log.Warn("wa.appstate", "name", name, "err", err)
		}
	}
	c.RefreshNames(ctx)
	return nil
}

var ErrOffline = errors.New("not connected")

// Download fetches and decrypts a queued photo ("image") or voice note
// ("audio") from WhatsApp's media servers. Only the bytes come back; nothing
// is written to disk.
func (c *Client) Download(ctx context.Context, kind string, data []byte) ([]byte, error) {
	if !c.Connected() {
		return nil, ErrOffline
	}
	var msg whatsmeow.DownloadableMessage
	switch kind {
	case "image":
		m := &waE2E.ImageMessage{}
		if err := proto.Unmarshal(data, m); err != nil {
			return nil, err
		}
		msg = m
	case "audio":
		m := &waE2E.AudioMessage{}
		if err := proto.Unmarshal(data, m); err != nil {
			return nil, err
		}
		msg = m
	default:
		return nil, fmt.Errorf("can't download %q", kind)
	}
	return c.cli.Download(ctx, msg)
}

func (c *Client) Disconnect() {
	c.cli.Disconnect()
	c.flush()
}

// Pair starts phone-number linking and returns the code to type into
// WhatsApp → Linked devices → Link with phone number. Completion arrives via OnPaired.
func (c *Client) Pair(ctx context.Context, phone string) (string, error) {
	if c.Paired() {
		return "", errors.New("already linked")
	}
	c.cli.Disconnect()
	qr, err := c.cli.GetQRChannel(context.Background()) // lives as long as the login socket (~160 s)
	if err != nil {
		return "", err
	}
	if err := c.cli.ConnectContext(context.Background()); err != nil {
		return "", fmt.Errorf("connect: %w", err)
	}
	select {
	case <-qr: // socket ready; the QR itself is ignored
	case <-time.After(20 * time.Second):
		return "", errors.New("WhatsApp did not respond")
	case <-ctx.Done():
		return "", ctx.Err()
	}
	go func() {
		for range qr { // drain so whatsmeow never blocks on the channel
		}
	}()
	return c.cli.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
}

// ---- events ----

func (c *Client) handle(evt any) {
	ctx := context.Background()
	switch e := evt.(type) {
	case *events.Message:
		c.onMessage(ctx, e)
	case *events.Receipt:
		// You read the chat on another device (read-self when your read receipts are off).
		if e.IsFromMe && (e.Type == types.ReceiptTypeRead || e.Type == types.ReceiptTypeReadSelf) {
			c.mark(c.canon(ctx, e.Chat, types.EmptyJID), e.Timestamp, false)
		}
	case *events.MarkChatAsRead:
		c.mark(c.canon(ctx, e.JID, types.EmptyJID), e.Timestamp, !e.Action.GetRead())
	case *events.AppStateSyncComplete:
		if e.Name == appstate.WAPatchCriticalUnblockLow { // the contact list
			go c.RefreshNames(ctx)
		}
	case *events.HistorySync:
		c.onHistory(ctx, e)
	case *events.OfflineSyncCompleted:
		c.mu.Lock()
		if c.synced != nil {
			close(c.synced)
			c.synced = nil
		}
		c.mu.Unlock()
	case *events.Connected:
		c.log.Info("wa.connect")
	case *events.Disconnected:
		c.log.Info("wa.disconnect")
		c.flush()
	case *events.PairSuccess:
		c.log.Info("wa.paired")
		c.OnPaired()
	case *events.LoggedOut:
		c.log.Warn("wa.logged_out", "reason", int(e.Reason))
		c.OnChange()
	case *events.StreamReplaced:
		c.log.Warn("wa.stream_replaced")
	}
}

func (c *Client) onMessage(ctx context.Context, e *events.Message) {
	if skipChat(e.Info.Chat) {
		return
	}
	chat := c.chatOf(ctx, e.Info.MessageSource)
	if pm := e.Message.GetProtocolMessage(); pm != nil {
		c.flush() // the target row must be written before we touch it
		id := pm.GetKey().GetID()
		switch pm.GetType() {
		case waProtoRevoke:
			c.st.DeleteMessage(ctx, chat, id)
		case waProtoEdit:
			if t := textOf(pm.GetEditedMessage()); t != "" {
				c.st.EditMessage(ctx, chat, id, t)
			}
		}
		return
	}
	text := c.annotated(ctx, e.Message)
	if text == "" {
		return
	}
	m := store.Message{Chat: chat, ID: e.Info.ID, At: e.Info.Timestamp, Name: c.nameOf(ctx, e.Info.Sender, e.Info.PushName),
		Sender: c.canon(ctx, e.Info.Sender, e.Info.SenderAlt), FromMe: e.Info.IsFromMe, Text: text}
	m.Kind, m.Media = mediaOf(e.Message)
	name := ""
	if !e.Info.IsGroup && !e.Info.IsFromMe {
		name = m.Name // a DM is named after the other person
	}
	c.add(m, name)
}

func (c *Client) onHistory(ctx context.Context, e *events.HistorySync) {
	pushnames := map[string]string{}
	for _, p := range e.Data.GetPushnames() {
		pushnames[p.GetID()] = p.GetPushname()
	}
	var msgs []store.Message
	names := map[string]string{}
	unread := map[string]int{}
	for _, conv := range e.Data.GetConversations() {
		jid, err := types.ParseJID(conv.GetID())
		if err != nil || skipChat(jid) {
			continue
		}
		if pn, err := types.ParseJID(conv.GetPnJID()); err == nil && !pn.IsEmpty() {
			jid = pn
		}
		chat := c.canon(ctx, jid, types.EmptyJID)
		names[chat] = firstNonEmpty(conv.GetName(), conv.GetDisplayName(), pushnames[conv.GetID()])
		unread[chat] = int(conv.GetUnreadCount())
		for _, hm := range conv.GetMessages() {
			evt, err := c.cli.ParseWebMessage(jid, hm.GetMessage())
			if err != nil {
				continue
			}
			text := c.annotated(ctx, evt.Message)
			if text == "" || evt.Message.GetProtocolMessage() != nil {
				continue
			}
			sender := c.canon(ctx, evt.Info.Sender, evt.Info.SenderAlt)
			m := store.Message{Chat: chat, ID: evt.Info.ID, At: evt.Info.Timestamp,
				Sender: sender, Name: c.nameOf(ctx, evt.Info.Sender, firstNonEmpty(evt.Info.PushName, pushnames[sender])),
				FromMe: evt.Info.IsFromMe, Text: text}
			m.Kind, m.Media = mediaOf(evt.Message)
			msgs = append(msgs, m)
		}
	}
	if err := c.st.PutMessages(ctx, msgs, names); err != nil {
		c.log.Error("error", "where", "history", "err", err)
		return
	}
	for chat, n := range unread {
		c.st.SetUnreadCount(ctx, chat, n)
	}
	c.log.Info("wa.history", "chunk", e.Data.GetChunkOrder(), "messages", len(msgs))
	c.OnChange()
}

// ---- buffering: one transaction per batch keeps flash writes and fsyncs low ----

func (c *Client) add(m store.Message, chatName string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf = append(c.buf, m)
	if chatName != "" {
		if c.names == nil {
			c.names = map[string]string{}
		}
		c.names[m.Chat] = chatName
	}
	if len(c.buf) >= 200 {
		go c.flush()
	} else if c.timer == nil {
		c.timer = time.AfterFunc(5*time.Second, c.flush)
	}
}

func (c *Client) mark(chat string, at time.Time, unread bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if unread {
		if c.unreads == nil {
			c.unreads = map[string]bool{}
		}
		c.unreads[chat] = true
		return
	}
	if c.reads == nil {
		c.reads = map[string]time.Time{}
	}
	if at.After(c.reads[chat]) {
		c.reads[chat] = at
	}
	if c.timer == nil {
		c.timer = time.AfterFunc(5*time.Second, c.flush)
	}
}

func (c *Client) flush() {
	c.mu.Lock()
	buf, names, reads, unreads := c.buf, c.names, c.reads, c.unreads
	c.buf, c.names, c.reads, c.unreads = nil, nil, nil, nil
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.mu.Unlock()
	if len(buf) == 0 && len(names) == 0 && len(reads) == 0 && len(unreads) == 0 {
		return
	}
	ctx := context.Background()
	if err := c.st.PutMessages(ctx, buf, names); err != nil {
		c.log.Error("error", "where", "flush", "err", err)
		return
	}
	for chat := range unreads {
		c.st.MarkUnread(ctx, chat)
	}
	for chat, at := range reads {
		c.st.MarkRead(ctx, chat, at)
	}
	c.nameGroups(ctx, buf)
	c.OnChange()
}

// nameGroups fetches a group's name once, the first time we see it.
func (c *Client) nameGroups(ctx context.Context, msgs []store.Message) {
	seen := map[string]bool{}
	for _, m := range msgs {
		if seen[m.Chat] || !c.st.ChatNeedsName(ctx, m.Chat) {
			continue
		}
		seen[m.Chat] = true
		jid, err := types.ParseJID(m.Chat)
		if err != nil || jid.Server != types.GroupServer {
			continue
		}
		info, err := c.cli.GetGroupInfo(ctx, jid)
		if err == nil && info.Name != "" {
			c.st.PutMessages(ctx, nil, map[string]string{m.Chat: info.Name})
		}
	}
}

// ---- names: who said what ----

// nameOf prefers the name saved in your phone's contacts (synced to linked
// devices), then the name the person set for themselves.
func (c *Client) nameOf(ctx context.Context, j types.JID, pushName string) string {
	j = j.ToNonAD()
	// Contacts may be stored under the phone number or under the LID: try both.
	ids := []types.JID{j}
	if j.Server == types.HiddenUserServer {
		if pn, err := c.cli.Store.LIDs.GetPNForLID(ctx, j); err == nil && !pn.IsEmpty() {
			ids = []types.JID{pn, j}
		}
	} else if lid, err := c.cli.Store.LIDs.GetLIDForPN(ctx, j); err == nil && !lid.IsEmpty() {
		ids = append(ids, lid)
	}
	for _, id := range ids {
		if ci, err := c.cli.Store.Contacts.GetContact(ctx, id); err == nil && ci.Found {
			if n := firstNonEmpty(ci.FullName, ci.FirstName); n != "" {
				return n
			}
			pushName = firstNonEmpty(pushName, ci.PushName, ci.BusinessName)
		}
	}
	return pushName
}

// RefreshNames names one-to-one chats after the person: the name saved in
// your contacts, else their WhatsApp profile name. Chats with neither keep
// what they have.
func (c *Client) RefreshNames(ctx context.Context) {
	ids, err := c.st.DirectChats(ctx)
	if err != nil {
		return
	}
	names := map[string]string{}
	for _, id := range ids {
		if j, err := types.ParseJID(id); err == nil {
			if n := c.nameOf(ctx, j, ""); n != "" {
				names[id] = n
			}
		}
	}
	if len(names) > 0 {
		c.st.PutMessages(ctx, nil, names)
		c.log.Info("wa.names", "direct_chats", len(ids), "named", len(names))
		c.OnChange()
	}
}

// annotated is the message text with mentions and replies spelled out by name.
func (c *Client) annotated(ctx context.Context, m *waE2E.Message) string {
	text := textOf(m)
	ci := contextOf(m)
	if text == "" || ci == nil {
		return text
	}
	me, myLID := "", c.cli.Store.LID.User
	if c.cli.Store.ID != nil {
		me = c.cli.Store.ID.User
	}
	replyTo := ""
	if ci.GetStanzaID() != "" {
		replyTo = ci.GetParticipant()
	}
	return annotate(text, ci.GetMentionedJID(), replyTo, func(user string) string {
		if user == me || (myLID != "" && user == myLID) {
			return "Me"
		}
		for _, server := range []string{types.DefaultUserServer, types.HiddenUserServer} {
			if n := c.nameOf(ctx, types.NewJID(user, server), ""); n != "" {
				if f := strings.Fields(n); len(f) > 0 {
					return f[0] // first names, as in the transcript
				}
			}
		}
		return ""
	})
}

// ---- identity: one chat per person, always under the phone-number JID ----

func (c *Client) chatOf(ctx context.Context, src types.MessageSource) string {
	if src.IsGroup {
		return src.Chat.ToNonAD().String()
	}
	alt := src.SenderAlt
	if src.IsFromMe {
		alt = src.RecipientAlt
	}
	return c.canon(ctx, src.Chat, alt)
}

func (c *Client) canon(ctx context.Context, j, alt types.JID) string {
	j = j.ToNonAD()
	if j.Server == types.HiddenUserServer {
		if alt.Server == types.DefaultUserServer {
			return alt.ToNonAD().String()
		}
		if pn, err := c.cli.Store.LIDs.GetPNForLID(ctx, j); err == nil && !pn.IsEmpty() {
			return pn.ToNonAD().String()
		}
	}
	return j.String()
}

func skipChat(j types.JID) bool {
	return j.Server == types.BroadcastServer || j.Server == types.NewsletterServer
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
