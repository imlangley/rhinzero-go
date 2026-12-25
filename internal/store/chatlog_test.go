package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestChatLogSurvivesARestartAndForgets(t *testing.T) {
	ctx, path, now := t.Context(), filepath.Join(t.TempDir(), "chats", "chats.sqlite"), time.Now()
	open := func() *ChatLog {
		l, err := OpenChatLog(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := open()
	add := func(chat string, m ChatMessage) bool {
		t.Helper()
		ok, err := l.Add(ctx, chat, m)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	page := func(chat string, before int64, limit int) []ChatMessage {
		t.Helper()
		list, err := l.Page(ctx, chat, now, before, limit)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	add("a", ChatMessage{ID: "old", Text: "lama", At: now.AddDate(0, 0, -100)})
	for i := range 5 { // WhatsApp stamps whole seconds, so arrival decides the order
		add("a", ChatMessage{ID: fmt.Sprint("m", 9-i), Text: fmt.Sprint("halo 100% ", i), Quote: "old", Media: []byte{1}, At: now})
	}
	if add("a", ChatMessage{ID: "m9", At: now}) {
		t.Fatal("a repeated delivery was kept twice")
	}
	add("b", ChatMessage{ID: "x", Text: "hilang", At: now, Expires: now.Add(time.Minute)})
	add("b", ChatMessage{ID: "y", Text: "tinggal", Mine: true, At: now})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	l = open()
	defer func() { _ = l.Close() }()
	chats, err := l.Chats(ctx, now, 10)
	if err != nil || len(chats) != 2 || chats[0].Chat != "b" || chats[0].Unread != 0 || chats[1].Unread != 6 || chats[1].Last.ID != "m5" {
		t.Fatalf("chats = %+v, %v", chats, err)
	}
	newest := page("a", 0, 2)
	if len(newest) != 2 || newest[0].ID != "m6" || newest[1].ID != "m5" || newest[1].Reply == nil || newest[1].Reply.Text != "lama" || len(newest[1].Media) != 1 || !newest[1].At.Equal(now.Truncate(time.Millisecond)) {
		t.Fatalf("newest = %+v", newest)
	}
	if older := page("a", newest[0].Seq, 10); len(older) != 4 || older[0].ID != "old" || older[3].ID != "m7" {
		t.Fatalf("older = %+v", older)
	}
	if hits, err := l.Search(ctx, now, "100% 3", 10); err != nil || len(hits) != 1 || hits[0].Chat != "a" {
		t.Fatalf("hits = %+v, %v", hits, err)
	}
	if hits, _ := l.Search(ctx, now, "h_lo", 10); len(hits) != 0 {
		t.Fatalf("a wildcard matched: %+v", hits)
	}
	if err := l.Read(ctx, "a"); err != nil {
		t.Fatal(err)
	}

	now = now.Add(2 * time.Minute)
	if list := page("b", 0, 10); len(list) != 1 || list[0].ID != "y" {
		t.Fatalf("an expired message is shown: %+v", list)
	}
	if err := l.Purge(ctx, now, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if list := page("a", 0, 10); len(list) != 6 {
		t.Fatalf("keeping forever left %d", len(list))
	}
	if err := l.Purge(ctx, now, now.AddDate(0, 0, -90)); err != nil {
		t.Fatal(err)
	}
	if list := page("a", 0, 10); len(list) != 5 || list[0].Reply != nil {
		t.Fatalf("after 90 days = %+v", list)
	}
	var left int
	if err := l.reader.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&left); err != nil || left != 6 {
		t.Fatalf("%d rows left, %v", left, err)
	}
	if err := l.Forget(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Message(ctx, "a", now, "m9"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a forgotten message = %v", err)
	}
	if chats, _ := l.Chats(ctx, now, 10); len(chats) != 1 {
		t.Fatalf("chats left = %+v", chats)
	}
}

func TestChatLogJoinsAChatSplitByDevice(t *testing.T) {
	ctx, now := t.Context(), time.Now()
	path := filepath.Join(t.TempDir(), "chats.sqlite")
	const plain, device = "6281200000001@s.whatsapp.net", "6281200000001:62@s.whatsapp.net"
	l, err := OpenChatLog(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct {
		chat, id string
		mine     bool
	}{{device, "q1", false}, {plain, "a1", true}, {device, "q2", false}, {"5@g.us", "g", false}} {
		if _, err := l.Add(ctx, m.chat, ChatMessage{ID: m.id, Mine: m.mine, Kind: "text", Text: m.id, At: now}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // joining again changes nothing
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		if l, err = OpenChatLog(ctx, path); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { _ = l.Close() }()
	chats, err := l.Chats(ctx, now, 10)
	if err != nil || len(chats) != 2 || chats[1].Chat != plain || chats[1].Last.ID != "q2" || chats[1].Unread != 2 {
		t.Fatalf("chats = %+v, %v", chats, err)
	}
	for _, id := range []string{"q1", "a1", "q2"} {
		if _, err := l.Message(ctx, plain, now, id); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
}

func TestChatLogPutsHistoryInOrder(t *testing.T) {
	ctx, now := t.Context(), time.Now().Truncate(time.Second)
	l, err := OpenChatLog(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	msg := func(id string, minutes int) ChatMessage {
		return ChatMessage{ID: id, Kind: "text", Text: id, At: now.Add(time.Duration(minutes) * time.Minute)}
	}
	for _, m := range []ChatMessage{msg("live1", -60), msg("live2", -10)} {
		if _, err := l.Add(ctx, "a", m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.Add(ctx, "b", msg("other", -5)); err != nil {
		t.Fatal(err)
	}
	add := func(chat string, want int, list ...ChatMessage) {
		t.Helper()
		if n, err := l.AddHistory(ctx, chat, list); err != nil || n != want {
			t.Fatalf("added %d, %v; want %d", n, err, want)
		}
	}
	add("a", 3, msg("missed", -30), msg("live1", -60), msg("old2", -90), msg("old1", -120)) // the bot was off for one
	add("a", 1, msg("older", -300))
	add("a", 0, msg("older", -300))
	add("new", 1, msg("n", -7))

	var got []string
	for before := int64(0); ; { // page by page, also past the ones below zero
		page, err := l.Page(ctx, "a", now, before, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		got = append([]string{page[0].ID, page[len(page)-1].ID}, got...)
		before = page[0].Seq
	}
	if s := fmt.Sprint(got); s != "[older old1 old2 live1 missed live2]" {
		t.Fatalf("order = %s", s)
	}
	chats, err := l.Chats(ctx, now, 10)
	if err != nil || len(chats) != 3 || chats[0].Chat != "b" || chats[1].Chat != "new" || chats[1].Unread != 0 || chats[2].Last.ID != "live2" || chats[2].Unread != 2 {
		t.Fatalf("chats = %+v, %v", chats, err)
	}
	if added, err := l.Add(ctx, "a", msg("next", 0)); err != nil || !added {
		t.Fatalf("a new message = %v, %v", added, err)
	}
	if page, _ := l.Page(ctx, "a", now, 0, 1); page[0].ID != "next" {
		t.Fatalf("newest = %+v", page)
	}
}
