package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ChatMessage is one message of the panel's chat page.
type ChatMessage struct {
	Seq    int64 // arrival order, set by the log
	ID     string
	Sender string // as WhatsApp addressed it, for a quote
	Name   string
	Mine   bool
	Kind   string // text, image, video, view_once, hidden and so on
	Text   string
	Quote  string // ID of the message this one answers
	At     time.Time
	// Expires is when a disappearing message must be gone; zero keeps it.
	Expires time.Time
	// Media is the stripped WhatsApp message that can fetch the file again.
	Media []byte
	// Reply is the quoted message when the log still holds it.
	Reply *ChatMessage
}

// ChatSummary is one chat with its newest message.
type ChatSummary struct {
	Chat   string
	Unread int
	Last   ChatMessage
}

// ChatLog keeps the messages the bot saw in a file of their own, apart from
// the bot's data and its backups.
type ChatLog struct{ writer, reader *sql.DB }

const chatLogSchema = `
CREATE TABLE IF NOT EXISTS messages (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	chat TEXT NOT NULL, id TEXT NOT NULL,
	sender TEXT NOT NULL, name TEXT NOT NULL, mine INTEGER NOT NULL,
	kind TEXT NOT NULL, text TEXT NOT NULL, quote TEXT NOT NULL,
	at INTEGER NOT NULL, expires INTEGER NOT NULL, media BLOB,
	UNIQUE (chat, id)
);
CREATE INDEX IF NOT EXISTS messages_chat ON messages (chat, seq);
CREATE INDEX IF NOT EXISTS messages_at ON messages (at);
CREATE INDEX IF NOT EXISTS messages_expires ON messages (expires) WHERE expires > 0;
CREATE TABLE IF NOT EXISTS chats (chat TEXT PRIMARY KEY, last INTEGER NOT NULL, unread INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS chats_last ON chats (last);`

// joinDeviceChats moves messages kept under the address of a sender's linked
// device ("62…:7@…") to the chat of that person.
const joinDeviceChats = `
UPDATE OR IGNORE messages SET chat = substr(chat, 1, instr(chat, ':') - 1) || substr(chat, instr(chat, '@'))
	WHERE chat IN (SELECT chat FROM chats WHERE chat LIKE '%:%@%');
DELETE FROM messages WHERE chat IN (SELECT chat FROM chats WHERE chat LIKE '%:%@%');
INSERT INTO chats (chat, last, unread)
	SELECT substr(chat, 1, instr(chat, ':') - 1) || substr(chat, instr(chat, '@')) AS person, MAX(last), unread
	FROM chats WHERE chat LIKE '%:%@%' GROUP BY person
	ON CONFLICT (chat) DO UPDATE SET unread = CASE WHEN excluded.last > last THEN excluded.unread ELSE unread END, last = MAX(last, excluded.last);
DELETE FROM chats WHERE chat LIKE '%:%@%';`

// OpenChatLog opens or creates the log; ":memory:" keeps it until Close.
func OpenChatLog(ctx context.Context, path string) (*ChatLog, error) {
	// Deleted messages are overwritten, and a small cache is enough here.
	dsn := path + "?" + strings.Replace(dsnPragmas, "cache_size(-16000)", "cache_size(-2000)", 1) + "&_pragma=secure_delete(1)"
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("store: chat log folder: %w", err)
		}
	}
	writer, err := sql.Open("sqlite", dsn+"&_txlock=immediate")
	if err != nil {
		return nil, fmt.Errorf("store: open chat log: %w", err)
	}
	writer.SetMaxOpenConns(1)
	l := &ChatLog{writer: writer, reader: writer}
	if _, err := writer.ExecContext(ctx, chatLogSchema); err != nil {
		return nil, errors.Join(fmt.Errorf("store: chat log schema: %w", err), writer.Close())
	}
	if err := l.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, joinDeviceChats)
		return err
	}); err != nil {
		return nil, errors.Join(err, writer.Close())
	}
	if path != ":memory:" {
		if l.reader, err = sql.Open("sqlite", dsn+"&_pragma=query_only(1)"); err != nil {
			return nil, errors.Join(fmt.Errorf("store: open chat log: %w", err), writer.Close())
		}
		l.reader.SetMaxOpenConns(2)
	}
	return l, nil
}

func (l *ChatLog) Close() error {
	if l.reader == l.writer {
		return l.writer.Close()
	}
	return errors.Join(l.reader.Close(), l.writer.Close())
}

func (l *ChatLog) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := l.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: chat log: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return fmt.Errorf("store: chat log: %w", err)
	}
	return tx.Commit()
}

const insertMessage = `INSERT OR IGNORE INTO messages (seq, chat, id, sender, name, mine, kind, text, quote, at, expires, media)
	VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`

func expiry(m ChatMessage) int64 {
	if m.Expires.IsZero() {
		return 0
	}
	return m.Expires.UnixMilli()
}

// Add keeps one message; false means it was already there.
func (l *ChatLog) Add(ctx context.Context, chat string, m ChatMessage) (added bool, err error) {
	err = l.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, insertMessage, nil, chat, m.ID, m.Sender, m.Name, m.Mine, m.Kind, m.Text, m.Quote, m.At.UnixMilli(), expiry(m), m.Media)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err // WhatsApp delivered it again
		}
		added = true
		seq, err := res.LastInsertId()
		if err != nil {
			return err
		}
		// An answer from the bot means the chat was dealt with.
		_, err = tx.ExecContext(ctx, `INSERT INTO chats (chat, last, unread) VALUES (?1, ?2, NOT ?3)
			ON CONFLICT (chat) DO UPDATE SET last = ?2, unread = CASE WHEN ?3 THEN 0 ELSE unread + 1 END`, chat, seq, m.Mine)
		return err
	})
	return added && err == nil, err
}

// AddHistory puts messages from the phone, in any order, where they belong in
// time and returns how many were new. They do not count as unread.
func (l *ChatLog) AddHistory(ctx context.Context, chat string, list []ChatMessage) (added int, err error) {
	err = l.tx(ctx, func(tx *sql.Tx) error {
		var seq int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MIN(seq), 0) FROM messages`).Scan(&seq); err != nil {
			return err
		}
		seq = min(seq, 0) // history counts down from -1
		for _, m := range slices.SortedStableFunc(slices.Values(list), func(x, y ChatMessage) int { return y.At.Compare(x.At) }) {
			res, err := tx.ExecContext(ctx, insertMessage, seq-1, chat, m.ID, m.Sender, m.Name, m.Mine, m.Kind, m.Text, m.Quote, m.At.UnixMilli(), expiry(m), m.Media)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n > 0 {
				seq--
				added++
			}
		}
		if added == 0 {
			return nil
		}
		if err := sortChat(ctx, tx, chat); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO chats (chat, last, unread) SELECT ?1, MAX(seq), 0 FROM messages WHERE chat = ?1
			ON CONFLICT (chat) DO UPDATE SET last = excluded.last`, chat)
		return err
	})
	if err != nil {
		return 0, err
	}
	return added, nil
}

// sortChat hands the places a chat has to its messages by time, for history
// that falls between messages already kept.
func sortChat(ctx context.Context, tx *sql.Tx, chat string) error {
	rows, err := tx.QueryContext(ctx, `SELECT seq, at FROM messages WHERE chat = ? ORDER BY seq`, chat)
	if err != nil {
		return err
	}
	defer rows.Close()
	type place struct{ seq, at int64 }
	var places []place
	for rows.Next() {
		var p place
		if err := rows.Scan(&p.seq, &p.at); err != nil {
			return err
		}
		places = append(places, p)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	byTime := slices.SortedStableFunc(slices.Values(places), func(x, y place) int { return cmp.Compare(x.at, y.at) })
	const aside = int64(1) << 60 // out of the way first, as a place holds one message
	for _, back := range []bool{false, true} {
		for i, p := range byTime {
			from, to := p.seq, places[i].seq-aside
			if from == places[i].seq {
				continue
			}
			if back {
				from, to = to, places[i].seq
			}
			if _, err := tx.ExecContext(ctx, `UPDATE messages SET seq = ? WHERE seq = ?`, to, from); err != nil {
				return err
			}
		}
	}
	return nil
}

// alive leaves out disappearing messages whose time is up.
const (
	alive       = `(m.expires = 0 OR m.expires > ?)`
	messageCols = `m.seq, m.id, m.sender, m.name, m.mine, m.kind, m.text, m.quote, m.at, m.media`
)

func scanMessage(m *ChatMessage) []any {
	return []any{&m.Seq, &m.ID, &m.Sender, &m.Name, &m.Mine, &m.Kind, &m.Text, &m.Quote, (*milliTime)(&m.At), &m.Media}
}

type milliTime time.Time

func (t *milliTime) Scan(v any) error {
	ms, ok := v.(int64)
	if !ok {
		return fmt.Errorf("store: time is %T", v)
	}
	*t = milliTime(time.UnixMilli(ms))
	return nil
}

func (l *ChatLog) summaries(ctx context.Context, query string, args ...any) ([]ChatSummary, error) {
	rows, err := l.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: chat log: %w", err)
	}
	defer rows.Close()
	out := []ChatSummary{}
	for rows.Next() {
		var c ChatSummary
		if err := rows.Scan(append([]any{&c.Chat, &c.Unread}, scanMessage(&c.Last)...)...); err != nil {
			return nil, fmt.Errorf("store: chat log: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Chats lists the chats, the newest first.
func (l *ChatLog) Chats(ctx context.Context, now time.Time, limit int) ([]ChatSummary, error) {
	return l.summaries(ctx, `SELECT c.chat, c.unread, `+messageCols+` FROM chats c JOIN messages m ON m.seq =
		(SELECT m.seq FROM messages m WHERE m.chat = c.chat AND `+alive+` ORDER BY m.seq DESC LIMIT 1)
		ORDER BY m.at DESC, m.seq DESC LIMIT ?`, now.UnixMilli(), limit)
}

// Search finds messages holding text in any chat, the newest first.
func (l *ChatLog) Search(ctx context.Context, now time.Time, text string, limit int) ([]ChatSummary, error) {
	like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(text) + "%"
	return l.summaries(ctx, `SELECT m.chat, 0, `+messageCols+` FROM messages m WHERE m.text LIKE ? ESCAPE '\' AND `+alive+`
		ORDER BY m.at DESC, m.seq DESC LIMIT ?`, like, now.UnixMilli(), limit)
}

// Page returns up to limit messages of a chat before seq (0 is the newest),
// oldest first, each with the message it answers.
func (l *ChatLog) Page(ctx context.Context, chat string, now time.Time, before int64, limit int) ([]ChatMessage, error) {
	if before == 0 {
		before = 1<<63 - 1
	}
	found, err := l.summaries(ctx, `SELECT m.chat, 0, `+messageCols+` FROM messages m WHERE m.chat = ? AND m.seq < ? AND `+alive+`
		ORDER BY m.seq DESC LIMIT ?`, chat, before, now.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	out := make([]ChatMessage, len(found))
	for i, f := range found {
		m := f.Last
		if m.Quote != "" {
			reply, err := l.Message(ctx, chat, now, m.Quote)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			m.Reply = reply
		}
		out[len(found)-1-i] = m
	}
	return out, nil
}

// Message returns one message, or sql.ErrNoRows.
func (l *ChatLog) Message(ctx context.Context, chat string, now time.Time, id string) (*ChatMessage, error) {
	m := &ChatMessage{}
	err := l.reader.QueryRowContext(ctx, `SELECT `+messageCols+` FROM messages m WHERE m.chat = ? AND m.id = ? AND `+alive, chat, id, now.UnixMilli()).Scan(scanMessage(m)...)
	if err != nil {
		return nil, fmt.Errorf("store: chat message: %w", err)
	}
	return m, nil
}

// Read clears the unread count of a chat.
func (l *ChatLog) Read(ctx context.Context, chat string) error {
	return l.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE chats SET unread = 0 WHERE chat = ? AND unread > 0`, chat)
		return err
	})
}

// Forget deletes everything kept of a chat.
func (l *ChatLog) Forget(ctx context.Context, chat string) error {
	return l.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE chat = ?`, chat)
		if err == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM chats WHERE chat = ?`, chat)
		}
		return err
	})
}

// purgeStep keeps one delete short, so new messages never wait long.
const purgeStep = 1000

// Purge deletes messages from before keep, when it is set, and the
// disappearing ones whose time is up.
func (l *ChatLog) Purge(ctx context.Context, now, keep time.Time) error {
	limit := int64(-1 << 62)
	if !keep.IsZero() {
		limit = keep.UnixMilli()
	}
	for {
		var n int64
		err := l.tx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE seq IN
				(SELECT seq FROM messages WHERE at < ? OR (expires > 0 AND expires <= ?) LIMIT ?)`, limit, now.UnixMilli(), purgeStep)
			if err != nil {
				return err
			}
			if n, err = res.RowsAffected(); err != nil || n == purgeStep {
				return err
			}
			_, err = tx.ExecContext(ctx, `DELETE FROM chats WHERE NOT EXISTS (SELECT 1 FROM messages m WHERE m.chat = chats.chat)`)
			return err
		})
		if err != nil || n < purgeStep {
			return err
		}
	}
}
