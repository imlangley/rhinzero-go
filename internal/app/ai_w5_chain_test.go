package app

// W5 — compatible composition through a trusted reference.
//
// A consumer action resolves its input from a W4 durable result reference
// (exact quoted bot message or "item:N tadi") or an in-turn artifact handle,
// never from a model-supplied URL/path. These tests drive the real resolver and
// the real entry path; the downloader child is stubbed at the CLI/media boundary
// like the provider, so no network or WhatsApp socket is touched.

import (
	"context"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// TestW5ResolveInTurnArtifactPrev proves the turn-scoped handle seam: a stage's
// produced value is resolvable by "prev" exactly once within the same turn and
// cannot be replayed.
func TestW5ResolveInTurnArtifactPrev(t *testing.T) {
	a, _ := e2eApp(t)
	const chat, user = "6281200000003@s.whatsapp.net", "6281200000003@s.whatsapp.net"
	reg := ai.NewArtifactRegistry(chat, user, "turn", time.Hour)
	if _, ok := reg.Issue(ai.ArtifactURL, "https://youtu.be/xyz", "", time.Now()); !ok {
		t.Fatal("issue artifact")
	}
	ctx := ai.WithArtifactRegistry(context.Background(), reg)
	env := ingest.Envelope{ChatJID: chat, SenderJID: user}
	got, ok, err := a.resolveActionRef(ctx, env, actions.Request{Ref: "prev", RefConsumes: []string{"url"}})
	if err != nil || !ok || got.kind != "url" || got.value != "https://youtu.be/xyz" {
		t.Fatalf("prev resolve = %+v,%v,%v", got, ok, err)
	}
	if _, ok, _ := a.resolveActionRef(ctx, env, actions.Request{Ref: "prev", RefConsumes: []string{"url"}}); ok {
		t.Fatal("prev artifact was reused")
	}
}

func TestW5ResolveDurableRefItemURL(t *testing.T) {
	a, _ := e2eApp(t)
	ctx := context.Background()
	const chat, user = "6281200000001@s.whatsapp.net", "6281200000001@s.whatsapp.net"
	if err := a.Store.AppendResultRef(ctx, store.ResultRef{
		ChatJID: chat, RequesterJID: user, MessageID: "m1", Command: "yt", Kind: "video",
		Summary: "video", SourceURL: "https://youtu.be/abc", ItemOrdinal: 1,
	}); err != nil {
		t.Fatal(err)
	}
	env := ingest.Envelope{ChatJID: chat, SenderJID: user}
	got, ok, err := a.resolveActionRef(ctx, env, actions.Request{Ref: "item:1", RefConsumes: []string{"url"}})
	if err != nil || !ok || got.kind != "url" || got.value != "https://youtu.be/abc" {
		t.Fatalf("resolve = %+v,%v,%v", got, ok, err)
	}
}

func TestW5ResolveRefScopeIncompatibleDenied(t *testing.T) {
	a, _ := e2eApp(t)
	ctx := context.Background()
	const chat, user = "6281200000002@s.whatsapp.net", "6281200000002@s.whatsapp.net"
	// A text-only ref (no SourceURL) cannot satisfy a URL consumer.
	if err := a.Store.AppendResultRef(ctx, store.ResultRef{
		ChatJID: chat, RequesterJID: user, MessageID: "m2", Command: "rhin", Kind: "vision_analysis",
		Summary: "gambarnya kucing", ItemOrdinal: 1,
	}); err != nil {
		t.Fatal(err)
	}
	env := ingest.Envelope{ChatJID: chat, SenderJID: user}
	if _, ok, _ := a.resolveActionRef(ctx, env, actions.Request{Ref: "item:1", RefConsumes: []string{"url"}}); ok {
		t.Fatal("text-only ref resolved as url")
	}
	// Another requester cannot resolve this user's ref.
	foreign := ingest.Envelope{ChatJID: chat, SenderJID: "6289999999999@s.whatsapp.net"}
	if _, ok, _ := a.resolveActionRef(ctx, foreign, actions.Request{Ref: "item:1", RefConsumes: []string{"text"}}); ok {
		t.Fatal("foreign requester resolved another user's ref")
	}
	// The owning text consumer can use the stored summary.
	if got, ok, _ := a.resolveActionRef(ctx, env, actions.Request{Ref: "item:1", RefConsumes: []string{"text"}}); !ok || got.kind != "text" || got.value != "gambarnya kucing" {
		t.Fatalf("text resolve = %+v,%v", got, ok)
	}
}

// TestW5TextConsumerUsesDurableRef drives the real entry path: the model asks
// for action_textdoc with a ref, the bridge resolves the stored summary, and the
// real textdoc handler delivers a document. No model URL/path is involved.
func TestW5TextConsumerUsesDurableRef(t *testing.T) {
	a, _, media := bridgeApp(t)
	ctx := context.Background()
	if err := a.Store.AppendResultRef(ctx, store.ResultRef{
		ChatJID: passiveChat, RequesterJID: passiveUser, MessageID: "seed-text",
		Command: "rhin", Kind: "vision_analysis", Summary: "deskripsi kucing oren di sofa", ItemOrdinal: 1,
	}); err != nil {
		t.Fatal(err)
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_textdoc", `{"ref":"item:1"}`))
	bridgeDispatch(t, a, dmEvent("w5-textdoc", passiveChat, passiveUser, "bikin dokumen dari deskripsi tadi"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_textdoc") {
		t.Fatalf("provider rounds = %d", len(p.reqs))
	}
	if media.count(func(m *bridgeMedia) int { return m.docs }) != 1 {
		t.Fatal("textdoc did not deliver a document from the resolved ref")
	}
	rows := passiveLedger(t, a)
	if len(rows) == 0 || rows[0].Command != "rhin" || rows[0].Status != "committed" {
		t.Fatalf("ledger = %+v", rows)
	}
}

// TestW5URLConsumerResolvesDurableRef proves a URL downloader consumes the
// stored source URL ("video tadi -> mp3") through the real queue/CLI/media path.
// It needs real encoded media, so it skips without ffmpeg.
func TestW5URLConsumerResolvesDurableRef(t *testing.T) {
	fx := matrixFixtures(t)
	const ytURL = "https://www.youtube.com/watch?v=abc"
	a, _, media, exec := matrixDownloadApp(t, fx)
	ctx := context.Background()
	if err := a.Store.AppendResultRef(ctx, store.ResultRef{
		ChatJID: passiveChat, RequesterJID: passiveUser, MessageID: "seed-yt",
		Command: "yt", Kind: "video", Summary: "video", SourceURL: ytURL, ItemOrdinal: 1,
	}); err != nil {
		t.Fatal(err)
	}
	p := bridgeWireAction(t, a, bridgeActionCall(t, "action_ytdlp", `{"ref":"item:1","type":"mp3"}`))
	bridgeDispatch(t, a, dmEvent("w5-mp3", passiveChat, passiveUser, "ambil mp3 dari video tadi"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_ytdlp") {
		t.Fatalf("provider rounds = %d (ytdlp offered=%v)", len(p.reqs),
			len(p.reqs) > 0 && offeredTool(p.reqs[0], "action_ytdlp"))
	}
	if exec.lastOpts().Binary != download.YTDLPBinary {
		t.Fatalf("resolver CLI = %q, want yt-dlp", exec.lastOpts().Binary)
	}
	if media.countKind("document") == 0 {
		t.Fatal("no MP3 document delivered from the resolved URL")
	}
	rows := passiveLedger(t, a)
	if len(rows) < 2 || rows[0].Command != "rhin" || rows[0].Status != "committed" {
		t.Fatalf("ledger = %+v", rows)
	}
}

// TestW5ResolveInTurnMediaPrev proves a media consumer resolves the exact bytes
// an earlier stage produced this turn, and not any source-page URL.
func TestW5ResolveInTurnMediaPrev(t *testing.T) {
	a, _ := e2eApp(t)
	const chat, user = "6281200000004@s.whatsapp.net", "6281200000004@s.whatsapp.net"
	reg := ai.NewArtifactRegistry(chat, user, "turn", time.Hour)
	if _, ok := reg.IssueMedia(ai.ArtifactImage, []byte("produced-png"), "image/png", "", time.Now()); !ok {
		t.Fatal("issue media")
	}
	ctx := ai.WithArtifactRegistry(context.Background(), reg)
	env := ingest.Envelope{ChatJID: chat, SenderJID: user}
	got, ok, err := a.resolveActionRef(ctx, env, actions.Request{Ref: "prev", RefConsumes: []string{"image"}})
	if err != nil || !ok || got.media == nil || string(got.media.Bytes) != "produced-png" {
		t.Fatalf("media prev = %+v,%v,%v", got, ok, err)
	}
	// A media consumer must NOT accept an audio-only kind.
	if _, ok, _ := a.resolveActionRef(ctx, env, actions.Request{Ref: "prev", RefConsumes: []string{"audio"}}); ok {
		t.Fatal("image artifact resolved as audio")
	}
}

// TestW5MediaConsumerRejectsPageURLRef encodes the operator rule: a media
// consumer must never infer bytes from a durable source-page URL. A URL consumer
// still resolves that same page URL.
func TestW5MediaConsumerRejectsPageURLRef(t *testing.T) {
	a, _ := e2eApp(t)
	ctx := context.Background()
	const chat, user = "6281200000005@s.whatsapp.net", "6281200000005@s.whatsapp.net"
	if err := a.Store.AppendResultRef(ctx, store.ResultRef{
		ChatJID: chat, RequesterJID: user, MessageID: "m-page", Command: "gis", Kind: "image",
		Summary: "kucing", SourceURL: "https://example.com/pin/page", ItemOrdinal: 1,
	}); err != nil {
		t.Fatal(err)
	}
	env := ingest.Envelope{ChatJID: chat, SenderJID: user}
	if _, ok, _ := a.resolveActionRef(ctx, env, actions.Request{Ref: "item:1", RefConsumes: []string{"image"}}); ok {
		t.Fatal("media consumer inferred bytes from a source-page URL")
	}
	if got, ok, _ := a.resolveActionRef(ctx, env, actions.Request{Ref: "item:1", RefConsumes: []string{"url"}}); !ok || got.value != "https://example.com/pin/page" {
		t.Fatalf("url consumer = %+v,%v", got, ok)
	}
}
