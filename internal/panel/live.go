package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// ring keeps the newest n items.
type ring[T any] struct {
	items []T
	next  int
	size  int
}

func (r *ring[T]) add(v T) {
	if len(r.items) < r.size {
		r.items = append(r.items, v)
		return
	}
	r.items[r.next] = v
	r.next = (r.next + 1) % r.size
}

// newest lists the items newest first.
func (r *ring[T]) newest(keep func(T) bool, limit int) []T {
	out := make([]T, 0, min(limit, len(r.items)))
	for i := range r.items {
		v := r.items[(r.next+len(r.items)-1-i)%len(r.items)]
		if keep == nil || keep(v) {
			if out = append(out, v); len(out) >= limit {
				break
			}
		}
	}
	return out
}

// maxStreams bounds the open live connections.
const maxStreams = 3

type event struct {
	name string
	data any
}

type hub struct {
	mu   sync.Mutex
	subs map[chan event]bool
}

func newHub() *hub { return &hub{subs: map[chan event]bool{}} }

func (h *hub) subscribe() (chan event, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.subs) >= maxStreams {
		return nil, false
	}
	ch := make(chan event, 32)
	h.subs[ch] = true
	return ch, true
}

func (h *hub) unsubscribe(ch chan event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subs, ch)
}

// publish never blocks the bot: a slow browser misses events and reloads.
func (h *hub) publish(name string, data any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- event{name, data}:
		default:
		}
	}
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	ch, ok := s.hub.subscribe()
	if !ok {
		s.writeError(w, r, &apiError{status: 429, code: "streams", message: "Panel sudah terbuka di 3 tempat."})
		return
	}
	defer s.hub.unsubscribe(ch)
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(format string, args ...any) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !send(": ok\n\n") {
		return
	}
	beat := time.NewTicker(25 * time.Second)
	defer beat.Stop()
	login, _ := s.auth.allowedUser(r)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
			// A signed-out session must not keep listening.
			if _, err := s.auth.session(r, login, time.Now()); err != nil {
				send("event: signed_out\ndata: {}\n\n")
				return
			}
			if !send(": ok\n\n") {
				return
			}
		case ev := <-ch:
			raw, err := json.Marshal(ev.data)
			if err != nil {
				continue
			}
			if !send("event: %s\ndata: %s\n\n", ev.name, raw) {
				return
			}
		}
	}
}

// Activity is one finished command, without content or sender.
type Activity struct {
	At      int64  `json:"at"`
	Command string `json:"command"`
	Result  string `json:"result"` // ok | failed | rejected | help
	Group   bool   `json:"group"`
	Millis  int64  `json:"ms"`
}

const activityKept = 2000

// Recorder counts finished commands in memory and writes totals every minute.
type Recorder struct {
	db  *store.DB
	hub *hub

	mu     sync.Mutex
	calls  ring[serviceCall]
	recent ring[Activity]
	totals map[metricKey]*store.DailyMetric
	now    func() time.Time
}

type metricKey struct{ day, kind, name string }

func newRecorder(db *store.DB, h *hub) *Recorder {
	return &Recorder{db: db, hub: h, recent: ring[Activity]{size: activityKept}, calls: ring[serviceCall]{size: serviceKept}, totals: map[metricKey]*store.DailyMetric{}, now: time.Now}
}

// Command records one finished command; it is the dispatcher's observer.
func (c *Recorder) Command(o dispatch.Observation) {
	a := Activity{At: c.now().UnixMilli(), Command: o.Command, Group: o.Group, Millis: o.Elapsed.Milliseconds(), Result: "ok"}
	switch {
	case o.Result == dispatch.ResultFailed:
		a.Result = "failed"
	case o.Result == dispatch.ResultGuardRejected, o.Result == dispatch.ResultInsufficientCredits:
		a.Result = "rejected"
	case o.Usage:
		a.Result = "help"
	}
	c.mu.Lock()
	c.recent.add(a)
	c.mu.Unlock()
	if a.Result == "ok" || a.Result == "failed" {
		c.Add(store.MetricCommand, a.Command, a.Result == "failed", a.Millis)
	}
	c.hub.publish("activity", a)
}

// Add counts one event of any kind.
func (c *Recorder) Add(kind, name string, failed bool, amount int64) {
	k := metricKey{store.WIBDay(c.now()), kind, name}
	c.mu.Lock()
	defer c.mu.Unlock()
	if kind == store.MetricService {
		c.calls.add(serviceCall{c.now(), name, !failed})
	}
	m := c.totals[k]
	if m == nil {
		m = &store.DailyMetric{Day: k.day, Kind: kind, Name: name}
		c.totals[k] = m
	}
	m.Count++
	m.TotalMS += amount
	if failed {
		m.Failed++
	}
}

// Flush writes the buffered totals; a failed write keeps them for the next try.
func (c *Recorder) Flush(ctx context.Context) error {
	c.mu.Lock()
	pending := c.totals
	c.totals = map[metricKey]*store.DailyMetric{}
	c.mu.Unlock()
	batch := make([]store.DailyMetric, 0, len(pending))
	for _, m := range pending {
		batch = append(batch, *m)
	}
	err := c.db.AddDailyMetrics(ctx, batch)
	if err == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, m := range pending {
		if cur := c.totals[k]; cur != nil {
			cur.Count, cur.Failed, cur.TotalMS = cur.Count+m.Count, cur.Failed+m.Failed, cur.TotalMS+m.TotalMS
		} else {
			c.totals[k] = m
		}
	}
	return err
}

// Recent lists finished commands newest first.
func (c *Recorder) Recent(limit int, since int64) []Activity {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.recent.newest(func(a Activity) bool { return a.At >= since }, limit)
}

// daily merges the stored totals with the minute still in memory.
func (c *Recorder) daily(ctx context.Context, kind string, days int) ([]store.DailyMetric, error) {
	from := store.WIBDay(c.now().AddDate(0, 0, 1-days))
	list, err := c.db.ListDailyMetrics(ctx, kind, from)
	if err != nil {
		return nil, err
	}
	at := map[metricKey]int{}
	for i, m := range list {
		at[metricKey{m.Day, m.Kind, m.Name}] = i
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, m := range c.totals {
		if k.kind != kind || k.day < from {
			continue
		}
		if i, ok := at[k]; ok {
			list[i].Count, list[i].Failed, list[i].TotalMS = list[i].Count+m.Count, list[i].Failed+m.Failed, list[i].TotalMS+m.TotalMS
		} else {
			list = append(list, *m)
		}
	}
	return list, nil
}

// LogLine is one redacted log record.
type LogLine struct {
	At    string `json:"at"`
	Level string `json:"level"`
	Msg   string `json:"msg"`
	Attrs string `json:"attrs,omitempty"`
}

const logLines = 2000

// maxLogLine bounds what one record may hold in memory.
const maxLogLine = 1024

// LogRing keeps the newest log lines in memory, already redacted.
type LogRing struct {
	mu    sync.Mutex
	lines ring[LogLine]
	hub   *hub
}

// NewLogRing builds an empty log tail.
func NewLogRing() *LogRing { return &LogRing{lines: ring[LogLine]{size: logLines}} }

// Tee returns base with every record also kept in the ring. The copy passes
// the same redaction as the real log.
func (l *LogRing) Tee(base *slog.Logger, level string) *slog.Logger {
	return slog.New(teeHandler{base.Handler(), observability.NewLogger(observability.Options{Level: level, Out: l}).Handler()})
}

// Write takes one JSON log record from the redacting handler.
func (l *LogRing) Write(p []byte) (int, error) {
	var rec map[string]any
	d := json.NewDecoder(bytes.NewReader(p))
	d.UseNumber()
	if d.Decode(&rec) != nil {
		return len(p), nil
	}
	text := func(k string) string { v, _ := rec[k].(string); return v }
	line := LogLine{At: text(slog.TimeKey), Level: text(slog.LevelKey), Msg: text(slog.MessageKey)}
	for _, k := range []string{slog.TimeKey, slog.LevelKey, slog.MessageKey, "version", "commit", "go"} {
		delete(rec, k)
	}
	if len(rec) > 0 {
		raw, _ := json.Marshal(rec)
		line.Attrs = strings.ToValidUTF8(string(raw[:min(len(raw), maxLogLine)]), "")
	}
	l.mu.Lock()
	l.lines.add(line)
	h := l.hub
	l.mu.Unlock()
	if h != nil {
		h.publish("log", line)
	}
	return len(p), nil
}

func (l *LogRing) attach(h *hub) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hub = h
}

func (l *LogRing) list(keep func(LogLine) bool, limit int) []LogLine {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.newest(keep, limit)
}

type teeHandler struct{ a, b slog.Handler }

func (t teeHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return t.a.Enabled(ctx, level) || t.b.Enabled(ctx, level)
}

func (t teeHandler) Handle(ctx context.Context, r slog.Record) error {
	if t.b.Enabled(ctx, r.Level) {
		_ = t.b.Handle(ctx, r.Clone())
	}
	if !t.a.Enabled(ctx, r.Level) {
		return nil
	}
	return t.a.Handle(ctx, r)
}

func (t teeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return teeHandler{t.a.WithAttrs(attrs), t.b.WithAttrs(attrs)}
}

func (t teeHandler) WithGroup(name string) slog.Handler {
	return teeHandler{t.a.WithGroup(name), t.b.WithGroup(name)}
}
