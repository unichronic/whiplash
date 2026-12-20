// Package store owns the single SQLite file: our tables, whatsmeow's session
// tables, and the event log. It also defines the types every other package
// passes around.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure Go: no cgo, cross-compiles to Android
)

type Message struct {
	Chat   string
	ID     string
	At     time.Time
	Sender string
	Name   string
	FromMe bool
	Text   string
	// Kind and Media mark a photo, voice note or link still to be turned into
	// text ("image", "audio", "link"); Media is what's needed to fetch it.
	Kind  string
	Media []byte
}

type Chat struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Unread int       `json:"unread"`
	LastAt time.Time `json:"last_at"`
	Last   string    `json:"last"` // preview of the newest message: "Asha: text" ("You: " for mine)
}

// Scope selects messages. Zero values mean "no limit".
type Scope struct {
	Chats      []string  `json:"chats"`
	From       time.Time `json:"from"`
	To         time.Time `json:"to"`
	UnreadOnly bool      `json:"unread_only"`
}

type Store struct{ db *sql.DB }

// Each entry runs once, in order; PRAGMA user_version records progress.
var migrations = []string{
	`create table chats(id text primary key, name text not null default '', read_at int not null default 0);
	 create table messages(chat text not null, id text not null, at int not null, sender text not null,
	   name text not null, from_me int not null, text text not null, primary key(chat, id)) without rowid;
	 create index messages_chat_at on messages(chat, at);
	 create table results(key text primary key, text text not null, at int not null);
	 create table events(id integer primary key, run int not null, at int not null, level text not null,
	   name text not null, attrs text not null);`,
	// Photos, voice notes and links waiting to be described; media is cleared once done.
	`alter table messages add column kind text not null default '';
	 alter table messages add column media blob;
	 alter table messages add column tries int not null default 0;`,
}

func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)" +
		"&_pragma=busy_timeout(5000)&_pragma=cache_size(-1024)&_pragma=mmap_size(0)&_pragma=temp_store(FILE)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// ponytail: 2 connections so whatsmeow's transactions never wait on a reader; each costs ~1 MB of cache.
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

// DB is shared with whatsmeow's sqlstore so there is one file and one page cache.
func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	var v int
	if err := s.db.QueryRow("pragma user_version").Scan(&v); err != nil {
		return err
	}
	for i := v; i < len(migrations); i++ {
		if _, err := s.db.Exec(migrations[i]); err != nil {
			return err
		}
		if _, err := s.db.Exec(fmt.Sprintf("pragma user_version = %d", i+1)); err != nil {
			return err
		}
	}
	return nil
}

// PutMessages writes a batch in one transaction (one fsync). Existing rows are
// overwritten, which is how edits land. Your own message marks the chat read.
func (s *Store) PutMessages(ctx context.Context, msgs []Message, chatNames map[string]string) error {
	if len(msgs) == 0 && len(chatNames) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for chat, name := range chatNames {
		if _, err := tx.Exec(`insert into chats(id, name) values(?, ?)
			on conflict(id) do update set name = case when excluded.name != '' then excluded.name else chats.name end`,
			chat, name); err != nil {
			return err
		}
	}
	for _, m := range msgs {
		if _, err := tx.Exec(`insert into chats(id) values(?) on conflict(id) do nothing`, m.Chat); err != nil {
			return err
		}
		var media any
		if len(m.Media) > 0 {
			media = m.Media
		}
		// A message seen again (history after live) must not undo its description:
		// once described (kind set, media cleared) its text stays.
		if _, err := tx.Exec(`insert into messages(chat, id, at, sender, name, from_me, text, kind, media) values(?,?,?,?,?,?,?,?,?)
			on conflict(chat, id) do update set at = excluded.at, sender = excluded.sender, name = excluded.name,
			  from_me = excluded.from_me,
			  text = case when messages.kind != '' and messages.media is null then messages.text else excluded.text end,
			  media = case when messages.kind != '' and messages.media is null then null else excluded.media end,
			  kind = excluded.kind`,
			m.Chat, m.ID, m.At.Unix(), m.Sender, m.Name, m.FromMe, m.Text, m.Kind, media); err != nil {
			return err
		}
		if m.FromMe {
			if _, err := tx.Exec(`update chats set read_at = max(read_at, ?) where id = ?`, m.At.Unix(), m.Chat); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// DirectChats lists one-to-one chats (everything but groups).
func (s *Store) DirectChats(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `select id from chats where id not like '%@g.us'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// PendingMedia returns undescribed photos, voice notes and links sent at or
// after since, newest first; chats limits it (nil = all). Items that failed
// three times are left alone.
func (s *Store) PendingMedia(ctx context.Context, since time.Time, chats []string, limit int) ([]Message, error) {
	q := `select chat, id, at, text, kind, media from messages where media is not null and tries < 3 and at >= ?`
	args := []any{since.Unix()}
	if len(chats) > 0 {
		q += ` and chat in (?` + strings.Repeat(",?", len(chats)-1) + `)`
		for _, c := range chats {
			args = append(args, c)
		}
	}
	q += ` order by at desc limit ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var at int64
		if err := rows.Scan(&m.Chat, &m.ID, &at, &m.Text, &m.Kind, &m.Media); err != nil {
			return nil, err
		}
		m.At = time.Unix(at, 0)
		out = append(out, m)
	}
	return out, rows.Err()
}

// Described stores a media message's new text and takes it off the queue.
func (s *Store) Described(ctx context.Context, chat, id, text string) error {
	_, err := s.db.ExecContext(ctx, `update messages set text = ?, media = null where chat = ? and id = ?`, text, chat, id)
	return err
}

// MediaFailed counts a failed attempt; after three it stops being retried.
func (s *Store) MediaFailed(ctx context.Context, chat, id string) error {
	_, err := s.db.ExecContext(ctx, `update messages set tries = tries + 1 where chat = ? and id = ?`, chat, id)
	return err
}

// EditMessage replaces the text of an existing message; a missing message is ignored.
func (s *Store) EditMessage(ctx context.Context, chat, id, text string) error {
	_, err := s.db.ExecContext(ctx, `update messages set text = ? where chat = ? and id = ?`, text, chat, id)
	return err
}

func (s *Store) DeleteMessage(ctx context.Context, chat, id string) error {
	_, err := s.db.ExecContext(ctx, `delete from messages where chat = ? and id = ?`, chat, id)
	return err
}

// ChatNeedsName reports chats we know of that have no name yet.
func (s *Store) ChatNeedsName(ctx context.Context, chat string) bool {
	var name string
	err := s.db.QueryRowContext(ctx, `select name from chats where id = ?`, chat).Scan(&name)
	return err == nil && name == ""
}

// MarkRead moves a chat's read marker forward; it never moves back.
func (s *Store) MarkRead(ctx context.Context, chat string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `update chats set read_at = max(read_at, ?) where id = ?`, at.Unix(), chat)
	return err
}

// MarkUnread is the one way a read marker moves back: you marked the chat unread.
func (s *Store) MarkUnread(ctx context.Context, chat string) error {
	_, err := s.db.ExecContext(ctx, `update chats set read_at = 0 where id = ?`, chat)
	return err
}

// SetUnreadCount turns history sync's "n unread" into a read marker: the
// (n+1)-th newest incoming message is the last one read.
func (s *Store) SetUnreadCount(ctx context.Context, chat string, n int) error {
	var at int64
	err := s.db.QueryRowContext(ctx, `select at from messages where chat = ? and from_me = 0
		order by at desc limit 1 offset ?`, chat, n).Scan(&at)
	if err == sql.ErrNoRows {
		if n > 0 {
			at = 0 // fewer messages than unread: all of them are unread
		} else {
			err = s.db.QueryRowContext(ctx, `select coalesce(max(at), 0) from messages where chat = ?`, chat).Scan(&at)
		}
	}
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	_, err = s.db.ExecContext(ctx, `update chats set read_at = ? where id = ?`, at, chat)
	return err
}

func (s *Store) Chats(ctx context.Context) ([]Chat, error) {
	rows, err := s.db.QueryContext(ctx, `select c.id, c.name, max(m.at), sum(m.at > c.read_at and m.from_me = 0),
		(select case when l.from_me then 'You: ' when c.id like '%@g.us' and l.name != '' then l.name || ': ' else '' end
			|| substr(l.text, 1, 120) from messages l where l.chat = c.id order by l.at desc limit 1)
		from chats c join messages m on m.chat = c.id group by c.id order by max(m.at) desc`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Chat
	for rows.Next() {
		var c Chat
		var last int64
		if err := rows.Scan(&c.ID, &c.Name, &last, &c.Unread, &c.Last); err != nil {
			return nil, err
		}
		c.LastAt = time.Unix(last, 0)
		if c.Name == "" {
			c.Name = strings.SplitN(c.ID, "@", 2)[0]
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Each streams the scope's messages ordered by chat, then time, without
// holding the whole range in memory. chatName is passed alongside.
func (s *Store) Each(ctx context.Context, sc Scope, fn func(m Message, chatName string) error) error {
	q := `select m.chat, m.id, m.at, m.sender, m.name, m.from_me, m.text, c.name
		from messages m join chats c on c.id = m.chat where m.at >= ? and m.at <= ?`
	to := int64(1 << 62)
	if !sc.To.IsZero() {
		to = sc.To.Unix()
	}
	args := []any{sc.From.Unix(), to}
	if sc.From.IsZero() {
		args[0] = 0
	}
	if len(sc.Chats) > 0 {
		q += " and m.chat in (?" + strings.Repeat(",?", len(sc.Chats)-1) + ")"
		for _, c := range sc.Chats {
			args = append(args, c)
		}
	}
	if sc.UnreadOnly {
		q += " and m.at > c.read_at and m.from_me = 0"
	}
	rows, err := s.db.QueryContext(ctx, q+" order by m.chat, m.at", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var m Message
		var at int64
		var name string
		if err := rows.Scan(&m.Chat, &m.ID, &at, &m.Sender, &m.Name, &m.FromMe, &m.Text, &name); err != nil {
			return err
		}
		m.At = time.Unix(at, 0)
		if err := fn(m, name); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ---- results: cached LLM output; briefs are results keyed "brief:<date>" ----

func (s *Store) Result(ctx context.Context, key string) (string, bool) {
	var text string
	err := s.db.QueryRowContext(ctx, `select text from results where key = ?`, key).Scan(&text)
	return text, err == nil
}

func (s *Store) PutResult(ctx context.Context, key, text string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `insert or replace into results values(?, ?, ?)`, key, text, at.Unix())
	return err
}

func (s *Store) DeleteResult(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `delete from results where key = ?`, key)
	return err
}

type Brief struct {
	Day  string    `json:"day"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

func (s *Store) Briefs(ctx context.Context, n int) ([]Brief, error) {
	rows, err := s.db.QueryContext(ctx, `select substr(key, 7), text, at from results
		where key like 'brief:%' order by key desc limit ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Brief
	for rows.Next() {
		var b Brief
		var at int64
		if err := rows.Scan(&b.Day, &b.Text, &at); err != nil {
			return nil, err
		}
		b.At = time.Unix(at, 0)
		out = append(out, b)
	}
	return out, rows.Err()
}

// Prune applies retention. Briefs are kept; other results expire after 7 days.
func (s *Store) Prune(ctx context.Context, now time.Time, keepMessages time.Duration) error {
	if _, err := s.db.ExecContext(ctx, `delete from messages where at < ?`, now.Add(-keepMessages).Unix()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `delete from results where key not like 'brief:%' and key not like 'meta:%' and at < ?`,
		now.Add(-7*24*time.Hour).Unix())
	return err
}

// VacuumMonthly reclaims space at most once every 30 days.
func (s *Store) VacuumMonthly(ctx context.Context, now time.Time) error {
	var last int64
	s.db.QueryRowContext(ctx, `select at from results where key = 'meta:vacuum'`).Scan(&last)
	if now.Unix()-last < 30*86400 {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `vacuum`); err != nil {
		return err
	}
	return s.PutResult(ctx, "meta:vacuum", "", now)
}

// Size returns the database size in bytes.
func (s *Store) Size(ctx context.Context) int64 {
	var pages, size int64
	s.db.QueryRowContext(ctx, `pragma page_count`).Scan(&pages)
	s.db.QueryRowContext(ctx, `pragma page_size`).Scan(&size)
	return pages * size
}
