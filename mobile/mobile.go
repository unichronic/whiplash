// Package mobile is the API the Android app calls through gomobile bind, and
// the place where the pieces are wired. Data crosses the boundary as JSON strings.
//
// Lifecycle (DESIGN.md §3): the WhatsApp connection stays up while there is a
// reason ("ui", "power") or work in flight; when none are left it disconnects,
// frees memory and tells the app it may stop.
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/unichronic/whiplash/internal/digest"
	"github.com/unichronic/whiplash/internal/enrich"
	"github.com/unichronic/whiplash/internal/llm"
	"github.com/unichronic/whiplash/internal/store"
	"github.com/unichronic/whiplash/internal/wa"
)

const Version = "0.1.0"

// Listener is implemented by the app (Kotlin) to hear from the core.
type Listener interface {
	ChatsChanged()
	BriefReady(text string)
	Paired()
	WantStop() // no reasons left: stop the foreground service if running
	// Progress reports a long summary while it runs: {"done","total","summary"}.
	Progress(json string)
}

type Settings struct {
	BaseURL       string `json:"base_url"`
	Model         string `json:"model"`
	APIKey        string `json:"api_key,omitempty"`
	ContextTokens int    `json:"context_tokens"`
	BriefAt       string `json:"brief_at"`         // "HH:MM", local time
	Reasoning     string `json:"reasoning_effort"` // "", "low", "medium", "high"
	Debug         bool   `json:"debug"`
	// Media: describe photos, transcribe voice notes and read links so
	// summaries cover them. Uses the same provider and key.
	Media       bool   `json:"media"`
	VisionModel string `json:"vision_model"`
	AudioModel  string `json:"audio_model"`
}

type core struct {
	dir       string
	st        *store.Store
	wa        *wa.Client
	log       *slog.Logger
	logh      *store.LogHandler
	l         Listener
	http      *http.Client
	prov      *llm.OpenAICompat // one instance, so rate-limit pacing carries across calls
	enr       *enrich.Enricher  // likewise for the vision and speech models
	enriching bool              // the background media loop is running

	mu         sync.Mutex
	cfg        Settings
	reasons    map[string]bool
	work       int
	awakeSince time.Time
	uiTimer    *time.Timer
	briefTimer *time.Timer
}

var (
	startMu sync.Mutex
	c       *core
)

// Start opens the database and WhatsApp session. It does not connect.
// tz is the phone's IANA zone (Go on Android otherwise defaults to UTC).
func Start(dataDir, tz string, l Listener) error {
	startMu.Lock()
	defer startMu.Unlock()
	if c != nil {
		c.l = l
		return nil
	}
	if loc, err := time.LoadLocation(tz); err == nil && tz != "" {
		time.Local = loc
	}
	debug.SetMemoryLimit(32 << 20) // GOMEMLIMIT: GC works harder only near 32 MiB
	runtime.GOMAXPROCS(2)
	// Android has no /tmp: SQLite's temp files (big transactions, sorts) need a
	// writable folder, or it fails with "disk I/O error (6410)".
	tmp := filepath.Join(dataDir, "tmp")
	os.MkdirAll(tmp, 0o700)
	os.Setenv("TMPDIR", tmp)
	os.Setenv("SQLITE_TMPDIR", tmp)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	crash := readCrash(dataDir)

	st, err := store.Open(filepath.Join(dataDir, "wpass.db"))
	if err != nil {
		return err
	}
	k := &core{dir: dataDir, st: st, l: l, reasons: map[string]bool{},
		http: &http.Client{Timeout: 90 * time.Second}}
	k.cfg = k.loadSettings()
	k.logh = store.NewLogHandler(st, os.Stderr, time.Now().Unix(), k.cfg.Debug)
	k.log = slog.New(k.logh)
	slog.SetDefault(k.log)
	if crash != "" {
		k.log.Error("crash", "trace", crash)
	}
	st.PruneEvents(context.Background(), time.Now())

	k.wa, err = wa.New(context.Background(), st, k.log, k.cfg.Debug)
	if err != nil {
		st.Close()
		return err
	}
	k.wa.OnChange = func() { k.listener().ChatsChanged() }
	k.wa.OnPaired = func() { k.listener().Paired() }
	c = k
	return nil
}

func (k *core) listener() Listener {
	if k.l == nil {
		return nopListener{}
	}
	return k.l
}

// ---- crash capture (DESIGN.md §13.3) ----

func readCrash(dir string) string {
	path := filepath.Join(dir, "crash.txt")
	b, _ := os.ReadFile(path)
	if f, err := os.Create(path); err == nil { // fresh file for this process's crash output
		debug.SetCrashOutput(f, debug.CrashOptions{})
		f.Close()
	}
	if len(b) > 8000 {
		b = b[:8000]
	}
	return strings.TrimSpace(string(b))
}

// guard turns a panic in a goroutine we started into an "error" event.
func (k *core) guard(where string) {
	if r := recover(); r != nil {
		k.log.Error("error", "where", where, "err", fmt.Sprint(r), "stack", string(debug.Stack()))
	}
}

// ---- reasons and the awake period ----

// SetReason is safe to call from the Android main thread: it never blocks.
func SetReason(name string, on bool) {
	k := must()
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	switch name {
	case "ui":
		if k.uiTimer != nil {
			k.uiTimer.Stop()
			k.uiTimer = nil
		}
		if !on { // keep the session 3 minutes after the app leaves the screen
			k.uiTimer = time.AfterFunc(3*time.Minute, func() {
				k.mu.Lock()
				delete(k.reasons, "ui")
				k.maybeSleepLocked()
				k.mu.Unlock()
			})
			return
		}
	case "power":
		k.wa.SetAutoReconnect(on)
		if on {
			k.scheduleBriefLocked()
			go k.maintenance()
		} else if k.briefTimer != nil {
			k.briefTimer.Stop()
			k.briefTimer = nil
		}
	default:
		return
	}
	if on {
		k.wakeLocked()
		k.reasons[name] = true
		go k.connect()
	} else {
		delete(k.reasons, name)
		k.maybeSleepLocked()
	}
}

func (k *core) wakeLocked() {
	if k.awakeSince.IsZero() {
		k.awakeSince = time.Now()
		k.logh.Run.Store(k.awakeSince.Unix())
		k.log.Info("run.start", "version", Version, "reasons", k.reasonList())
	}
}

func (k *core) reasonList() string {
	var r []string
	for n := range k.reasons {
		r = append(r, n)
	}
	return strings.Join(r, ",")
}

func (k *core) maybeSleepLocked() {
	if len(k.reasons) > 0 || k.work > 0 || k.awakeSince.IsZero() {
		return
	}
	k.wa.Disconnect()
	k.log.Info("run.end", "seconds", int(time.Since(k.awakeSince).Seconds()), "peak_rss_kb", peakRSSKB())
	k.awakeSince = time.Time{}
	debug.FreeOSMemory()
	go k.listener().WantStop()
}

func (k *core) connect() {
	defer k.guard("connect")
	if err := k.wa.Connect(context.Background()); err != nil && !errors.Is(err, wa.ErrNotPaired) {
		k.log.Warn("error", "where", "connect", "err", err)
		return
	}
	k.mu.Lock()
	start := !k.enriching && k.cfg.Media
	k.enriching = k.enriching || start
	k.mu.Unlock()
	if start {
		go k.enrichLoop()
	}
}

// enricher builds the media describer from the settings (nil when off).
func (k *core) enricher() *enrich.Enricher {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.cfg.Media {
		return nil
	}
	if k.enr == nil {
		mk := func(model string) *llm.OpenAICompat {
			return &llm.OpenAICompat{BaseURL: k.cfg.BaseURL, Model: model, Key: k.cfg.APIKey, HTTP: k.http}
		}
		k.enr = &enrich.Enricher{Store: k.st, Log: k.log, Download: k.wa.Download, Online: k.wa.Connected}
		if k.cfg.VisionModel != "" {
			k.enr.Vision = mk(k.cfg.VisionModel)
		}
		if k.cfg.AudioModel != "" {
			a := mk(k.cfg.AudioModel)
			a.TranslateAudio = true // summaries are in English; this also fixes Hindi coming back in Urdu script
			k.enr.Audio = a
		}
	}
	return k.enr
}

// enrichLoop describes recent photos, voice notes and links while WhatsApp
// is connected (on battery too), a few at a time, newest first, so opening
// a chat finds them already readable. It ends when the connection does.
func (k *core) enrichLoop() {
	defer k.guard("enrich")
	defer func() { k.mu.Lock(); k.enriching = false; k.mu.Unlock() }()
	for k.wa.Connected() {
		e := k.enricher()
		if e == nil {
			return
		}
		n, err := e.Run(context.Background(), nil, time.Now().Add(-72*time.Hour), 6)
		switch {
		case errors.Is(err, llm.ErrRateLimited):
			k.log.Info("enrich.paused", "reason", "provider quota")
			return
		case n > 0:
			k.listener().ChatsChanged()
			continue
		}
		time.Sleep(20 * time.Second) // idle: wait for new media
	}
}

// enrichScope describes the scope's undescribed media before it is
// summarized or asked about (bounded, so a summary never waits long).
func (k *core) enrichScope(sc store.Scope) {
	e := k.enricher()
	if e == nil || !k.wa.Connected() {
		return
	}
	since := sc.From
	if since.IsZero() {
		since = time.Now().Add(-7 * 24 * time.Hour)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if n, err := e.Run(ctx, sc.Chats, since, 12); n > 0 || err != nil {
		k.log.Info("enrich.scope", "described", n, "err", err)
	}
}

// withWork keeps the connection and process alive until fn returns, so
// unplugging never cuts a brief off halfway.
func (k *core) withWork(fn func() error) error {
	k.mu.Lock()
	k.wakeLocked()
	k.work++
	k.mu.Unlock()
	defer func() {
		k.mu.Lock()
		k.work--
		k.maybeSleepLocked()
		k.mu.Unlock()
	}()
	return fn()
}

// ---- docked: brief timer and maintenance ----

// nextBrief returns how long to wait before writing the brief: 0 if today's
// is due and not yet written, else until the next briefAt.
func nextBrief(now time.Time, briefAt string, lastDay string) time.Duration {
	h, m := 6, 0
	fmt.Sscanf(briefAt, "%d:%d", &h, &m)
	due := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
	if !now.Before(due) {
		if lastDay != now.Format("2006-01-02") {
			return 0
		}
		due = due.AddDate(0, 0, 1)
	}
	return due.Sub(now)
}

func (k *core) scheduleBriefLocked() {
	if k.briefTimer != nil {
		k.briefTimer.Stop()
	}
	last := ""
	if b, _ := k.st.Briefs(context.Background(), 1); len(b) == 1 {
		last = b[0].Day
	}
	wait := nextBrief(time.Now(), k.cfg.BriefAt, last)
	k.briefTimer = time.AfterFunc(wait, func() {
		defer k.guard("brief")
		text, err := BriefNow()
		if err != nil {
			k.log.Warn("error", "where", "brief", "err", err)
		} else {
			k.listener().BriefReady(text)
		}
		k.mu.Lock()
		if k.reasons["power"] {
			k.scheduleBriefLocked()
		}
		k.mu.Unlock()
	})
}

func (k *core) maintenance() {
	defer k.guard("maintenance")
	k.withWork(func() error {
		ctx, now := context.Background(), time.Now()
		if err := k.st.Prune(ctx, now, 30*24*time.Hour); err != nil {
			return err
		}
		return k.st.VacuumMonthly(ctx, now)
	})
}

// ---- API for the app ----

func must() *core {
	startMu.Lock()
	defer startMu.Unlock()
	return c
}

var errNotStarted = errors.New("core not started")

func (k *core) engine() *digest.Engine {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.prov == nil {
		k.prov = &llm.OpenAICompat{BaseURL: k.cfg.BaseURL, Model: k.cfg.Model, Key: k.cfg.APIKey,
			ReasoningEffort: k.cfg.Reasoning, HTTP: k.http}
	}
	return &digest.Engine{Store: k.st, Log: k.log, ContextTokens: k.cfg.ContextTokens, LLM: k.prov}
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// Status: {"paired","connected","reasons","version","ai_requests_left"} (-1: unknown).
func Status() string {
	k := must()
	if k == nil {
		return "{}"
	}
	k.mu.Lock()
	reasons, left := k.reasonList(), -1
	if k.prov != nil {
		left = k.prov.RequestsLeft()
	}
	k.mu.Unlock()
	return toJSON(map[string]any{"paired": k.wa.Paired(), "connected": k.wa.Connected(),
		"reasons": reasons, "version": Version, "ai_requests_left": left})
}

// Pair returns the 8-character code to enter on the phone.
func Pair(phone string) (string, error) {
	k := must()
	if k == nil {
		return "", errNotStarted
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return k.wa.Pair(ctx, strings.TrimPrefix(strings.ReplaceAll(phone, " ", ""), "+"))
}

// Sync blocks until connected and caught up. Call it off the main thread.
func Sync() error {
	k := must()
	if k == nil {
		return errNotStarted
	}
	return k.withWork(func() error { return k.wa.Connect(context.Background()) })
}

func Chats() (string, error) {
	k := must()
	if k == nil {
		return "", errNotStarted
	}
	cs, err := k.st.Chats(context.Background())
	if cs == nil {
		cs = []store.Chat{}
	}
	return toJSON(cs), err
}

type scopeIn struct {
	Chats      []string `json:"chats"`
	From       int64    `json:"from"` // unix seconds; 0 = open
	To         int64    `json:"to"`
	UnreadOnly bool     `json:"unread_only"`
}

func (s scopeIn) scope() store.Scope {
	sc := store.Scope{Chats: s.Chats, UnreadOnly: s.UnreadOnly}
	if s.From > 0 {
		sc.From = time.Unix(s.From, 0)
	}
	if s.To > 0 {
		sc.To = time.Unix(s.To, 0)
	}
	return sc
}

// Digest summarizes a scope: {"chats":[],"from":0,"to":0,"unread_only":true} →
// {"summary":{"needs":[...],"chats":[{"chat","items":[{"at","who","text"}]}]},"count","text"}.
// Long ranges also stream partial summaries through Listener.Progress.
func Digest(scopeJSON string) (string, error) {
	k := must()
	if k == nil {
		return "", errNotStarted
	}
	var in scopeIn
	if err := json.Unmarshal([]byte(scopeJSON), &in); err != nil {
		return "", fmt.Errorf("bad scope: %w", err)
	}
	var out string
	err := k.withWork(func() error {
		k.enrichScope(in.scope())
		e := k.engine()
		e.Progress = func(done, total int, partial digest.Summary) {
			k.listener().Progress(toJSON(map[string]any{"done": done, "total": total, "summary": partial}))
		}
		sum, n, err := e.Summarize(context.Background(), in.scope())
		text := ""
		if err != nil && (len(sum.Needs) > 0 || len(sum.Chats) > 0) {
			// Keep what finished; the cached parts make the next try pay only for the rest.
			text = "Stopped early (" + err.Error() + "). Showing what's ready; summarize again later to finish."
			err = nil
		} else if n == 0 {
			text = "No messages in that range."
		} else if len(sum.Needs) == 0 && len(sum.Chats) == 0 {
			text = "Nothing meaningful in these messages: just small talk."
		}
		out = toJSON(map[string]any{"summary": sum, "count": n, "text": text})
		return err
	})
	return out, err
}

type askIn struct {
	scopeIn
	Question string `json:"question"`
	History  []struct {
		Q string `json:"q"`
		A string `json:"a"`
	} `json:"history"`
}

// Ask: {...scope, "question", "history":[{"q","a"}]} → {"text","count"}.
func Ask(reqJSON string) (string, error) {
	k := must()
	if k == nil {
		return "", errNotStarted
	}
	var in askIn
	if err := json.Unmarshal([]byte(reqJSON), &in); err != nil {
		return "", fmt.Errorf("bad request: %w", err)
	}
	var hist []llm.Turn
	for _, h := range in.History {
		hist = append(hist, llm.Turn{Role: "user", Text: h.Q}, llm.Turn{Role: "assistant", Text: h.A})
	}
	var out string
	err := k.withWork(func() error {
		k.enrichScope(in.scope())
		text, n, err := k.engine().Ask(context.Background(), in.scope(), in.Question, hist)
		out = toJSON(map[string]any{"text": text, "count": n})
		return err
	})
	return out, err
}

// BriefNow catches up and writes the brief immediately.
func BriefNow() (string, error) {
	k := must()
	if k == nil {
		return "", errNotStarted
	}
	var text string
	err := k.withWork(func() error {
		if err := k.wa.Connect(context.Background()); err != nil && !errors.Is(err, wa.ErrNotPaired) {
			k.log.Warn("error", "where", "brief.connect", "err", err)
		}
		var err error
		text, err = k.engine().Brief(context.Background(), time.Now())
		return err
	})
	return text, err
}

func Briefs() (string, error) {
	k := must()
	if k == nil {
		return "", errNotStarted
	}
	b, err := k.st.Briefs(context.Background(), 14)
	if b == nil {
		b = []store.Brief{}
	}
	return toJSON(b), err
}

// ---- settings: settings.json (0600) in the app-private folder ----

// testKey is a default API key for local test builds only, injected with
// WPASS_TEST_KEY=... ./build.sh (-ldflags -X). Empty in source and releases:
// anything baked into an APK can be extracted from it.
var testKey string

func (k *core) loadSettings() Settings {
	// Defaults fit Groq's free tier (8k tokens/request-minute, 100 requests/day);
	// only the key has to be entered.
	s := Settings{BaseURL: "https://api.groq.com/openai/v1", Model: "openai/gpt-oss-120b",
		Reasoning: "low", ContextTokens: 8000, BriefAt: "06:00", APIKey: testKey,
		Media: true, VisionModel: "qwen/qwen3.8-27b", AudioModel: "whisper-large-v3"}
	if b, err := os.ReadFile(filepath.Join(k.dir, "settings.json")); err == nil {
		json.Unmarshal(b, &s)
	}
	return s
}

// GetSettings never returns the key, only whether one is set.
func GetSettings() string {
	k := must()
	if k == nil {
		return "{}"
	}
	k.mu.Lock()
	s := k.cfg
	k.mu.Unlock()
	keySet := s.APIKey != ""
	s.APIKey = ""
	return toJSON(struct {
		Settings
		KeySet bool `json:"key_set"`
	}{s, keySet})
}

// SaveSettings merges JSON fields into the settings; an empty api_key keeps the old one.
func SaveSettings(settingsJSON string) error {
	k := must()
	if k == nil {
		return errNotStarted
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	s := k.cfg
	if err := json.Unmarshal([]byte(settingsJSON), &s); err != nil {
		return fmt.Errorf("bad settings: %w", err)
	}
	if s.APIKey == "" {
		s.APIKey = k.cfg.APIKey
	}
	if _, err := time.Parse("15:04", s.BriefAt); err != nil {
		return errors.New("brief time must be HH:MM")
	}
	switch s.Reasoning {
	case "", "low", "medium", "high":
	default:
		return errors.New("reasoning effort must be blank, low, medium or high")
	}
	if s.ContextTokens < 1000 {
		return errors.New("context tokens must be at least 1000")
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	if err := os.WriteFile(filepath.Join(k.dir, "settings.json"), b, 0o600); err != nil {
		return err
	}
	if s.BaseURL != k.cfg.BaseURL || s.Model != k.cfg.Model || s.ContextTokens != k.cfg.ContextTokens || s.APIKey != k.cfg.APIKey {
		k.st.DeleteResult(context.Background(), "meta:budget") // new provider/tier: re-learn its limit
	}
	k.cfg = s
	k.prov, k.enr = nil, nil // rebuilt with the new settings on next use
	if k.reasons["power"] {
		k.scheduleBriefLocked()
	}
	return nil
}

// ---- debug (DESIGN.md §13.4) ----

func Debug() string {
	k := must()
	if k == nil {
		return "{}"
	}
	ctx := context.Background()
	events, _ := k.st.Events(ctx, 200, 0)
	var runs []store.Event
	for _, e := range events {
		if e.Name == "run.end" {
			runs = append(runs, e)
		}
	}
	var status map[string]any
	json.Unmarshal([]byte(Status()), &status)
	status["db_bytes"] = k.st.Size(ctx)
	status["settings"] = json.RawMessage(GetSettings())
	status["rss_kb_peak"] = peakRSSKB()
	return toJSON(map[string]any{"status": status, "runs": runs, "events": events})
}

// peakRSSKB reads VmHWM from /proc (Linux/Android); 0 elsewhere.
func peakRSSKB() int {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "VmHWM:") {
			var kb int
			fmt.Sscanf(strings.TrimPrefix(line, "VmHWM:"), "%d", &kb)
			return kb
		}
	}
	return 0
}

// Stop flushes, disconnects and closes the database (app shutdown or CLI exit).
func Stop() {
	startMu.Lock()
	defer startMu.Unlock()
	if c == nil {
		return
	}
	c.wa.Disconnect()
	c.st.Close()
	c = nil
}

type nopListener struct{}

func (nopListener) ChatsChanged()     {}
func (nopListener) BriefReady(string) {}
func (nopListener) Paired()           {}
func (nopListener) WantStop()         {}
func (nopListener) Progress(string)   {}
