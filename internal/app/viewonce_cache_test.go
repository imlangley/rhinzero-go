package app

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func newViewOnceTestCache(t *testing.T) (*viewOnceCache, *store.DB) {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath: filepath.Join(t.TempDir(), "viewonce.sqlite"),
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return newViewOnceCache(db), db
}

func TestViewOnceCacheRetainsAndClones(t *testing.T) {
	c, _ := newViewOnceTestCache(t)
	ctx := context.Background()
	leaf := &waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/vo", "")}
	if err := c.remember(ctx, "chat@g.us", "VO1", leaf, time.Now()); err != nil {
		t.Fatalf("remember: %v", err)
	}
	leaf.ImageMessage.DirectPath = proto.String("mutated")
	got, err := c.get(ctx, "chat@g.us", "VO1")
	if err != nil || got == nil {
		t.Fatalf("retained payload = %v err=%v, want owned clone", got, err)
	}
	inner, kind := ingest.UnwrapMessage(got)
	if inner == nil || inner.GetImageMessage().GetDirectPath() != "/v1/media/vo" || kind == "" {
		t.Fatalf("get returned %v (kind=%q), want view-once wrapper around retained image", got, kind)
	}
	if got, err := c.get(ctx, "chat@g.us", "VO1"); err != nil || got == nil {
		t.Fatalf("get consumed the retained payload: got=%v err=%v", got, err)
	}
}

func TestViewOnceCacheExpires(t *testing.T) {
	c, _ := newViewOnceTestCache(t)
	ctx := context.Background()
	old := time.Now().Add(-store.ViewOnceTTL - time.Second)
	leaf := &waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/vo", "")}
	if err := c.remember(ctx, "chat@g.us", "VO1", leaf, old); err != nil {
		t.Fatalf("remember: %v", err)
	}
	if got, err := c.get(ctx, "chat@g.us", "VO1"); err != nil || got != nil {
		t.Fatalf("expired payload returned: got=%v err=%v", got, err)
	}
}

func TestViewOnceCacheIsChatScoped(t *testing.T) {
	c, _ := newViewOnceTestCache(t)
	ctx := context.Background()
	now := time.Now()
	if err := c.remember(ctx, "a@g.us", "VO1", &waE2E.Message{ImageMessage: viewOnceLeafImage("/a", "")}, now); err != nil {
		t.Fatalf("remember a: %v", err)
	}
	if err := c.remember(ctx, "b@g.us", "VO1", &waE2E.Message{ImageMessage: viewOnceLeafImage("/b", "")}, now); err != nil {
		t.Fatalf("remember b: %v", err)
	}
	assertCachedLeaf(t, c, ctx, "a@g.us", "VO1", "/a")
	assertCachedLeaf(t, c, ctx, "b@g.us", "VO1", "/b")
	if got, err := c.get(ctx, "c@g.us", "VO1"); err != nil || got != nil {
		t.Fatalf("unrelated chat read = %v err=%v", got, err)
	}
}

func assertCachedLeaf(t *testing.T, c *viewOnceCache, ctx context.Context, chat, id, path string) {
	t.Helper()
	got, err := c.get(ctx, chat, id)
	if err != nil || got == nil {
		t.Fatalf("get %s/%s = %v err=%v", chat, id, got, err)
	}
	inner, kind := ingest.UnwrapMessage(got)
	if inner == nil || kind == "" || inner.GetImageMessage().GetDirectPath() != path {
		t.Fatalf("cache %s/%s = %v kind=%q, want wrapper %q", chat, id, got, kind, path)
	}
}

func TestViewOnceCacheSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "viewonce.sqlite")
	db1, err := store.Open(ctx, store.Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	leaf := &waE2E.Message{VideoMessage: viewOnceLeafVideo("/v1/media/reopen", "", 100)}
	if err := newViewOnceCache(db1).remember(ctx, "chat@g.us", "VO1", leaf, time.Now()); err != nil {
		t.Fatalf("remember: %v", err)
	}
	if err := db1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	db2, err := store.Open(ctx, store.Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	got, err := newViewOnceCache(db2).get(ctx, "chat@g.us", "VO1")
	if err != nil || got == nil {
		t.Fatalf("payload after reopen = %v err=%v, want retained video", got, err)
	}
	inner, kind := ingest.UnwrapMessage(got)
	if inner == nil || kind == "" || inner.GetVideoMessage().GetDirectPath() != "/v1/media/reopen" {
		t.Fatalf("after reopen = %v kind=%q, want wrapper around video", got, kind)
	}
}

func TestViewOnceCacheDropsCorruptPayload(t *testing.T) {
	c, db := newViewOnceTestCache(t)
	ctx := context.Background()
	if err := db.RememberViewOnce(ctx, "chat@g.us", "VO1", []byte{0xff, 0xff, 0xff}, time.Now()); err != nil {
		t.Fatalf("seed corrupt row: %v", err)
	}
	if got, err := c.get(ctx, "chat@g.us", "VO1"); err != nil || got != nil {
		t.Fatalf("corrupt payload surfaced: got=%v err=%v", got, err)
	}
	if _, _, ok, err := db.GetViewOnce(ctx, "chat@g.us", "VO1", time.Now()); err != nil || ok {
		t.Fatalf("corrupt row not dropped: ok=%v err=%v", ok, err)
	}
}

func TestViewOnceCacheRejectsNonMediaPayload(t *testing.T) {
	c, db := newViewOnceTestCache(t)
	ctx := context.Background()
	payload, err := proto.Marshal(&waE2E.Message{Conversation: proto.String("not media")})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := db.RememberViewOnce(ctx, "chat@g.us", "VO1", payload, time.Now()); err != nil {
		t.Fatalf("seed non-media row: %v", err)
	}
	if got, err := c.get(ctx, "chat@g.us", "VO1"); err != nil || got != nil {
		t.Fatalf("non-media payload trusted: got=%v err=%v", got, err)
	}
	if _, _, ok, err := db.GetViewOnce(ctx, "chat@g.us", "VO1", time.Now()); err != nil || ok {
		t.Fatalf("non-media row not dropped: ok=%v err=%v", ok, err)
	}
}

func TestViewOnceCacheRejectsWrappedPayload(t *testing.T) {
	c, db := newViewOnceTestCache(t)
	ctx := context.Background()
	wrapper := &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/wrapped", "")},
	}}
	payload, err := proto.Marshal(wrapper)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := db.RememberViewOnce(ctx, "chat@g.us", "VO1", payload, time.Now()); err != nil {
		t.Fatalf("seed wrapped row: %v", err)
	}
	if got, err := c.get(ctx, "chat@g.us", "VO1"); err != nil || got != nil {
		t.Fatalf("wrapped payload trusted: got=%v err=%v", got, err)
	}
	if _, _, ok, err := db.GetViewOnce(ctx, "chat@g.us", "VO1", time.Now()); err != nil || ok {
		t.Fatalf("wrapped row not dropped: ok=%v err=%v", ok, err)
	}
}

func TestViewOnceCachePrunesExpired(t *testing.T) {
	c, db := newViewOnceTestCache(t)
	ctx := context.Background()
	old := time.Now().Add(-store.ViewOnceTTL - time.Minute)
	if err := db.RememberViewOnce(ctx, "chat@g.us", "OLD", []byte("x"), old); err != nil {
		t.Fatalf("seed expired row: %v", err)
	}
	if err := c.prune(ctx); err != nil {
		t.Fatalf("prune: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM viewonce_payloads`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("expired rows after prune = %d, want 0", n)
	}
}

func TestViewOnceIncompleteDuplicateDoesNotOverwrite(t *testing.T) {
	c, db := newViewOnceTestCache(t)
	ctx := context.Background()
	now := time.Now()
	full := &waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/full", "")}
	if err := c.remember(ctx, "chat@g.us", "VO1", full, now); err != nil {
		t.Fatalf("remember full: %v", err)
	}
	_, stamped, ok, err := db.GetViewOnce(ctx, "chat@g.us", "VO1", now)
	if err != nil || !ok {
		t.Fatalf("read full row: ok=%v err=%v", ok, err)
	}

	// An incomplete metadata-only duplicate is no-work: it must not upsert.
	inc := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype: proto.String("image/png"),
		ViewOnce: proto.Bool(true),
	}}
	if err := c.remember(ctx, "chat@g.us", "VO1", inc, now.Add(time.Second)); err != nil {
		t.Fatalf("incomplete duplicate remember: %v", err)
	}
	_, stamped2, ok, err := db.GetViewOnce(ctx, "chat@g.us", "VO1", now.Add(time.Second))
	if err != nil || !ok || stamped2 != stamped {
		t.Fatalf("incomplete duplicate changed the row: stamped=%d -> %d ok=%v err=%v", stamped, stamped2, ok, err)
	}
	assertCachedLeaf(t, c, ctx, "chat@g.us", "VO1", "/v1/media/full")
}

func TestViewOnceMixedDuplicateDoesNotOverwrite(t *testing.T) {
	c, db := newViewOnceTestCache(t)
	ctx := context.Background()
	now := time.Now()
	full := &waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/full", "")}
	if err := c.remember(ctx, "chat@g.us", "VO1", full, now); err != nil {
		t.Fatalf("remember full: %v", err)
	}
	_, stamped, ok, err := db.GetViewOnce(ctx, "chat@g.us", "VO1", now)
	if err != nil || !ok {
		t.Fatalf("read full row: ok=%v err=%v", ok, err)
	}

	mixed := &waE2E.Message{
		Conversation: proto.String("caption"),
		ImageMessage: viewOnceLeafImage("/v1/media/mixed", ""),
		VideoMessage: viewOnceLeafVideo("/v1/media/mixed-vid", "", 100),
	}
	if err := c.remember(ctx, "chat@g.us", "VO1", mixed, now.Add(time.Second)); err != nil {
		t.Fatalf("mixed duplicate remember: %v", err)
	}
	_, stamped2, ok, err := db.GetViewOnce(ctx, "chat@g.us", "VO1", now.Add(time.Second))
	if err != nil || !ok || stamped2 != stamped {
		t.Fatalf("mixed duplicate changed the row: stamped=%d -> %d ok=%v err=%v", stamped, stamped2, ok, err)
	}
	assertCachedLeaf(t, c, ctx, "chat@g.us", "VO1", "/v1/media/full")
}

func TestViewOnceGetRejectsSQLSeededInvalidRows(t *testing.T) {
	c, db := newViewOnceTestCache(t)
	ctx := context.Background()
	now := time.Now()

	mixed, err := proto.Marshal(&waE2E.Message{
		ImageMessage: viewOnceLeafImage("/m", ""),
		VideoMessage: viewOnceLeafVideo("/v", "", 100),
	})
	if err != nil {
		t.Fatalf("marshal mixed: %v", err)
	}
	if err := db.RememberViewOnce(ctx, "chat@g.us", "MIXED", mixed, now); err != nil {
		t.Fatalf("seed mixed: %v", err)
	}
	if got, err := c.get(ctx, "chat@g.us", "MIXED"); err != nil || got != nil {
		t.Fatalf("SQL-seeded mixed trusted: got=%v err=%v", got, err)
	}
	if _, _, ok, err := db.GetViewOnce(ctx, "chat@g.us", "MIXED", now); err != nil || ok {
		t.Fatalf("SQL-seeded mixed row not dropped: ok=%v err=%v", ok, err)
	}

	incomplete, err := proto.Marshal(&waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		DirectPath: proto.String("/no-key"),
		ViewOnce:   proto.Bool(true),
	}})
	if err != nil {
		t.Fatalf("marshal incomplete: %v", err)
	}
	if err := db.RememberViewOnce(ctx, "chat@g.us", "INCOMPLETE", incomplete, now); err != nil {
		t.Fatalf("seed incomplete: %v", err)
	}
	if got, err := c.get(ctx, "chat@g.us", "INCOMPLETE"); err != nil || got != nil {
		t.Fatalf("SQL-seeded incomplete trusted: got=%v err=%v", got, err)
	}
	if _, _, ok, err := db.GetViewOnce(ctx, "chat@g.us", "INCOMPLETE", now); err != nil || ok {
		t.Fatalf("SQL-seeded incomplete row not dropped: ok=%v err=%v", ok, err)
	}
}

func TestWithViewOnceDownloadHydratesQuote(t *testing.T) {
	c, _ := newViewOnceTestCache(t)
	ctx := context.Background()
	leaf := &waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/wrapped", "")}
	if err := c.remember(ctx, "chat@g.us", "VO1", leaf, time.Now()); err != nil {
		t.Fatalf("remember: %v", err)
	}
	var seen ingest.Envelope
	base := func(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
		seen = env
		return []byte("media"), "image/png", nil
	}
	if _, _, err := withViewOnceDownload(base, c)(ctx, ingest.Envelope{
		ChatJID: "chat@g.us",
		Quoted:  &ingest.QuotedMessage{StanzaID: "VO1"},
	}); err != nil {
		t.Fatalf("download: %v", err)
	}
	if seen.Quoted == nil || seen.Quoted.RawQuoted == nil || seen.Quoted.Media.Kind != ingest.MediaImage {
		t.Fatalf("quote not hydrated: %+v", seen.Quoted)
	}
	if _, kind := ingest.UnwrapMessage(seen.Quoted.RawQuoted); kind == "" {
		t.Fatalf("hydrated quote lost view-once provenance: %v", seen.Quoted.RawQuoted)
	}
}

func TestWithViewOnceQuotedHydratesMetadataOnlyViewOnce(t *testing.T) {
	c, _ := newViewOnceTestCache(t)
	ctx := context.Background()
	cached := &waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/cached", "")}
	if err := c.remember(ctx, "chat@g.us", "VO1", cached, time.Now()); err != nil {
		t.Fatalf("remember: %v", err)
	}
	meta := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype: proto.String("image/png"),
		ViewOnce: proto.Bool(true),
	}}
	env, err := withViewOnceQuoted(ctx, ingest.Envelope{
		ChatJID: "chat@g.us",
		Quoted:  &ingest.QuotedMessage{StanzaID: "VO1", RawQuoted: meta},
	}, c.get)
	if err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	if env.Quoted == nil || env.Quoted.RawQuoted == nil {
		t.Fatal("metadata-only quote not hydrated")
	}
	inner, kind := ingest.UnwrapMessage(env.Quoted.RawQuoted)
	if inner == nil || kind == "" || inner.GetImageMessage().GetDirectPath() != "/v1/media/cached" {
		t.Fatalf("metadata-only quote not replaced with wrapper: %v kind=%q", env.Quoted.RawQuoted, kind)
	}
	if env.Quoted.Media.Kind != ingest.MediaImage {
		t.Fatalf("media kind = %v, want image", env.Quoted.Media.Kind)
	}
}

func TestWithViewOnceQuotedPreservesUsableQuotes(t *testing.T) {
	newViewOnceTestCache(t)
	ctx := context.Background()
	cached := &waE2E.Message{ImageMessage: viewOnceLeafImage("/cached", "")}
	calls := 0
	lookup := func(context.Context, string, string) (*waE2E.Message, error) {
		calls++
		return cached, nil
	}
	complete := &waE2E.Message{ImageMessage: viewOnceLeafImage("/quoted", "")}
	complete.ImageMessage.ViewOnce = proto.Bool(true)
	env, err := withViewOnceQuoted(ctx, ingest.Envelope{
		Quoted: &ingest.QuotedMessage{StanzaID: "VO1", RawQuoted: complete},
	}, lookup)
	if err != nil || env.Quoted.RawQuoted != complete || calls != 0 {
		t.Fatalf("complete view-once quote overwritten: calls=%d err=%v", calls, err)
	}
	normal := &waE2E.Message{ImageMessage: viewOnceLeafImage("/normal", "")}
	env, err = withViewOnceQuoted(ctx, ingest.Envelope{
		Quoted: &ingest.QuotedMessage{StanzaID: "N1", RawQuoted: normal},
	}, lookup)
	if err != nil || env.Quoted.RawQuoted != normal || calls != 0 {
		t.Fatalf("normal quote replaced: calls=%d err=%v", calls, err)
	}
	env, err = withViewOnceQuoted(ctx, ingest.Envelope{Quoted: nil}, lookup)
	if err != nil || env.Quoted != nil || calls != 0 {
		t.Fatalf("nil quote touched: calls=%d err=%v", calls, err)
	}
}

func TestWithViewOnceQuotedPreservesInvokingFlags(t *testing.T) {
	c, _ := newViewOnceTestCache(t)
	ctx := context.Background()
	leaf := &waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/vo", "")}
	if err := c.remember(ctx, "chat@g.us", "VO1", leaf, time.Now()); err != nil {
		t.Fatalf("remember: %v", err)
	}
	env, err := withViewOnceQuoted(ctx, ingest.Envelope{
		IsViewOnce:          false,
		EphemeralExpiration: 7,
		ChatJID:             "chat@g.us",
		Quoted:              &ingest.QuotedMessage{StanzaID: "VO1"},
	}, c.get)
	if err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	if env.IsViewOnce || env.EphemeralExpiration != 7 {
		t.Fatalf("hydration mutated invoking flags: IsViewOnce=%v EphemeralExpiration=%d",
			env.IsViewOnce, env.EphemeralExpiration)
	}
}

func TestWithViewOnceQuotedPopulatesAudioMedia(t *testing.T) {
	c, _ := newViewOnceTestCache(t)
	ctx := context.Background()
	cached := &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
		DirectPath:    proto.String("/v1/media/audio"),
		MediaKey:      bytes.Repeat([]byte{7}, 32),
		FileEncSHA256: bytes.Repeat([]byte{3}, 32),
	}}
	if err := c.remember(ctx, "chat@g.us", "VO1", cached, time.Now()); err != nil {
		t.Fatalf("remember: %v", err)
	}
	env, err := withViewOnceQuoted(ctx, ingest.Envelope{
		ChatJID: "chat@g.us",
		Quoted:  &ingest.QuotedMessage{StanzaID: "VO1"},
	}, c.get)
	if err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	if env.Quoted == nil || env.Quoted.Media.Kind != ingest.MediaAudio {
		t.Fatalf("audio media = %+v, want audio", env.Quoted)
	}
	if _, kind := ingest.UnwrapMessage(env.Quoted.RawQuoted); kind == "" {
		t.Fatalf("audio hydration lost view-once provenance: %v", env.Quoted.RawQuoted)
	}
}

func TestWithViewOnceQuotedFillsMissingPayload(t *testing.T) {
	c, _ := newViewOnceTestCache(t)
	ctx := context.Background()
	leaf := &waE2E.Message{VideoMessage: viewOnceLeafVideo("/v1/media/vo-video", "", 100)}
	if err := c.remember(ctx, "chat@g.us", "VO1", leaf, time.Now()); err != nil {
		t.Fatalf("remember: %v", err)
	}
	env, err := withViewOnceQuoted(ctx, ingest.Envelope{
		ChatJID: "chat@g.us",
		Quoted:  &ingest.QuotedMessage{StanzaID: "VO1"},
	}, c.get)
	if err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	if env.Quoted == nil || env.Quoted.RawQuoted == nil {
		t.Fatal("quoted payload not filled")
	}
	if env.Quoted.Media.Kind != ingest.MediaVideo {
		t.Fatalf("quoted media kind = %v, want video", env.Quoted.Media.Kind)
	}
}
