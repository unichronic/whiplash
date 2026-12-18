package store

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync/atomic"
	"time"
)

// Event is one row of the on-device event log (DESIGN.md §13).
type Event struct {
	Run   int64           `json:"run"`
	At    time.Time       `json:"at"`
	Level string          `json:"level"`
	Name  string          `json:"name"`
	Attrs json.RawMessage `json:"attrs"`
}

// LogHandler writes every record to w (logcat via stderr) and records at
// INFO and above in the events table. Run groups one awake period; the
// caller advances it when a new period starts.
type LogHandler struct {
	text  slog.Handler
	store *Store
	Run   *atomic.Int64
	attrs []slog.Attr
}

func NewLogHandler(s *Store, w io.Writer, run int64, debug bool) *LogHandler {
	r := new(atomic.Int64)
	r.Store(run)
	lvl := slog.LevelInfo
	if debug {
		lvl = slog.LevelDebug
	}
	return &LogHandler{text: slog.NewTextHandler(w, &slog.HandlerOptions{Level: lvl}), store: s, Run: r}
}

func (h *LogHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.text.Enabled(ctx, l) }

func (h *LogHandler) Handle(ctx context.Context, r slog.Record) error {
	h.text.Handle(ctx, r)
	if r.Level < slog.LevelInfo || h.store == nil {
		return nil
	}
	m := map[string]any{}
	for _, a := range h.attrs {
		m[a.Key] = a.Value.Any()
	}
	r.Attrs(func(a slog.Attr) bool {
		v := a.Value.Resolve().Any()
		if err, ok := v.(error); ok {
			v = err.Error()
		}
		m[a.Key] = v
		return true
	})
	b, _ := json.Marshal(m)
	_, err := h.store.db.ExecContext(context.Background(),
		`insert into events(run, at, level, name, attrs) values(?, ?, ?, ?, ?)`,
		h.Run.Load(), r.Time.Unix(), r.Level.String(), r.Message, string(b))
	return err
}

func (h *LogHandler) WithAttrs(as []slog.Attr) slog.Handler {
	c := *h
	c.text = h.text.WithAttrs(as)
	c.attrs = append(append([]slog.Attr{}, h.attrs...), as...)
	return &c
}

func (h *LogHandler) WithGroup(name string) slog.Handler {
	c := *h
	c.text = h.text.WithGroup(name)
	return &c
}

// PruneEvents keeps the last 2,000 rows from the last 14 days.
func (s *Store) PruneEvents(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `delete from events where at < ? or id <= (select max(id) - 2000 from events)`,
		now.Add(-14*24*time.Hour).Unix())
	return err
}

// Events returns the newest n events, optionally only for one run.
func (s *Store) Events(ctx context.Context, n int, run int64) ([]Event, error) {
	q, args := `select run, at, level, name, attrs from events`, []any{}
	if run != 0 {
		q += ` where run = ?`
		args = append(args, run)
	}
	rows, err := s.db.QueryContext(ctx, q+` order by id desc limit ?`, append(args, n)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var at int64
		var attrs string
		if err := rows.Scan(&e.Run, &at, &e.Level, &e.Name, &attrs); err != nil {
			return nil, err
		}
		e.At, e.Attrs = time.Unix(at, 0), json.RawMessage(attrs)
		out = append(out, e)
	}
	return out, rows.Err()
}
