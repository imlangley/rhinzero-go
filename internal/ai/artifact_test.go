package ai

import (
	"context"
	"testing"
	"time"
)

func TestArtifactRegistryIssueTakeSingleUse(t *testing.T) {
	now := time.Unix(1700000000, 0)
	reg := NewArtifactRegistry("chat@s.whatsapp.net", "user@s.whatsapp.net", "turn-1", time.Hour)
	id, ok := reg.Issue(ArtifactURL, "https://example.com/x", "video", now)
	if !ok || id == "" {
		t.Fatalf("issue = %q,%v", id, ok)
	}
	art, ok := reg.Take(id, "chat@s.whatsapp.net", "user@s.whatsapp.net", now)
	if !ok || art.Value != "https://example.com/x" || art.Kind != ArtifactURL {
		t.Fatalf("take = %+v,%v", art, ok)
	}
	// Single use: the same handle never drives a second stage.
	if _, ok := reg.Take(id, "chat@s.whatsapp.net", "user@s.whatsapp.net", now); ok {
		t.Fatal("artifact was reused")
	}
}

func TestArtifactRegistryBounded(t *testing.T) {
	now := time.Unix(1700000000, 0)
	reg := NewArtifactRegistry("c", "u", "t", time.Hour)
	var first string
	for i := 0; i < MaxTurnArtifacts+2; i++ {
		id, ok := reg.Issue(ArtifactURL, "https://example.com/"+time.Duration(i).String(), "", now)
		if !ok {
			t.Fatalf("issue %d failed", i)
		}
		if i == 0 {
			first = id
		}
	}
	if reg.Len() != MaxTurnArtifacts {
		t.Fatalf("len = %d, want %d", reg.Len(), MaxTurnArtifacts)
	}
	// The oldest entry was evicted.
	if _, ok := reg.Take(first, "c", "u", now); ok {
		t.Fatal("oldest artifact survived eviction")
	}
}

func TestArtifactRegistryScopeAndExpiry(t *testing.T) {
	now := time.Unix(1700000000, 0)
	reg := NewArtifactRegistry("chat", "user", "turn", time.Hour)
	id, _ := reg.Issue(ArtifactText, "produced text", "", now)
	if _, ok := reg.Take(id, "other-chat", "user", now); ok {
		t.Fatal("foreign chat resolved")
	}
	if _, ok := reg.Take(id, "chat", "other-user", now); ok {
		t.Fatal("foreign sender resolved")
	}
	if _, ok := reg.Take(id, "chat", "user", now.Add(2*time.Hour)); ok {
		t.Fatal("expired artifact resolved")
	}
	// Still resolvable in-scope and unexpired after the denied attempts.
	if _, ok := reg.Take(id, "chat", "user", now); !ok {
		t.Fatal("in-scope artifact did not resolve")
	}
}

func TestArtifactRegistryTakeLast(t *testing.T) {
	now := time.Unix(1700000000, 0)
	reg := NewArtifactRegistry("c", "u", "t", time.Hour)
	_, _ = reg.Issue(ArtifactURL, "https://example.com/1", "", now)
	lastID, _ := reg.Issue(ArtifactURL, "https://example.com/2", "", now)
	art, ok := reg.TakeLast("c", "u", now)
	if !ok || art.ID != lastID || art.Value != "https://example.com/2" {
		t.Fatalf("takeLast = %+v,%v", art, ok)
	}
}

func TestArtifactRegistryContextRoundTrip(t *testing.T) {
	if _, ok := ArtifactRegistryFrom(context.Background()); ok {
		t.Fatal("bare context returned a registry")
	}
	reg := NewArtifactRegistry("c", "u", "t", time.Hour)
	ctx := WithArtifactRegistry(context.Background(), reg)
	got, ok := ArtifactRegistryFrom(ctx)
	if !ok || got != reg {
		t.Fatalf("round trip = %v,%v", got, ok)
	}
	if WithArtifactRegistry(ctx, nil) != ctx {
		t.Fatal("nil registry changed the context")
	}
}

func TestArtifactRegistryIssueMediaAndRevision(t *testing.T) {
	now := time.Unix(1700000000, 0)
	reg := NewArtifactRegistry("c", "u", "t", time.Hour)
	if reg.Revision() != 0 {
		t.Fatalf("initial revision = %d", reg.Revision())
	}
	data := []byte("produced-bytes")
	if _, ok := reg.IssueMedia(ArtifactImage, data, "image/png", "", now); !ok {
		t.Fatal("issue media failed")
	}
	if reg.Revision() != 1 {
		t.Fatalf("revision after issue = %d, want 1", reg.Revision())
	}
	art, ok := reg.TakeNewestMatching("c", "u", now, func(k ArtifactKind) bool { return k == ArtifactImage })
	if !ok || string(art.Bytes) != string(data) || art.Mime != "image/png" {
		t.Fatalf("taken media = %+v", art)
	}
	// A mismatched kind is not selected.
	if _, ok := reg.TakeNewestMatching("c", "u", now, func(k ArtifactKind) bool { return k == ArtifactAudio }); ok {
		t.Fatal("mismatched kind was taken")
	}
}

func TestArtifactRegistryAggregateBoundAndClose(t *testing.T) {
	now := time.Unix(1700000000, 0)
	reg := NewArtifactRegistry("c", "u", "t", time.Hour)
	chunk := make([]byte, MaxTurnArtifactBytes/2+1)
	if _, ok := reg.IssueMedia(ArtifactImage, chunk, "image/png", "", now); !ok {
		t.Fatal("first half-cap issue failed")
	}
	// A second half-cap payload would exceed the aggregate cap and is rejected.
	if _, ok := reg.IssueMedia(ArtifactVideo, chunk, "video/mp4", "", now); ok {
		t.Fatal("aggregate cap was not enforced")
	}
	// Consuming the retained handle releases its bytes and lets a new issue fit.
	if _, ok := reg.TakeNewestMatching("c", "u", now, func(k ArtifactKind) bool { return k == ArtifactImage }); !ok {
		t.Fatal("take failed")
	}
	if _, ok := reg.IssueMedia(ArtifactVideo, chunk, "video/mp4", "", now); !ok {
		t.Fatal("bytes were not released on take")
	}
	// Close drops everything for the turn.
	reg.Close()
	if n := reg.Len(); n != 0 {
		t.Fatalf("len after close = %d", n)
	}
	if _, ok := reg.Issue(ArtifactText, "late", "", now); ok {
		t.Fatal("closed registry accepted a late producer")
	}
}

func TestArtifactRegistryUnusedExposesOnlyHandles(t *testing.T) {
	now := time.Unix(1700000000, 0)
	reg := NewArtifactRegistry("c", "u", "t", time.Hour)
	id, _ := reg.Issue(ArtifactURL, "https://secret.example/x", "yt url", now)
	infos := reg.Unused("c", "u", now)
	if len(infos) != 1 || infos[0].ID != id || infos[0].Kind != ArtifactURL {
		t.Fatalf("unused = %+v", infos)
	}
	// The raw value is never part of the model-safe descriptor.
	if infos[0].Summary == "https://secret.example/x" {
		t.Fatal("raw value leaked into the exposed summary")
	}
	// A foreign chat/sender sees nothing.
	if got := reg.Unused("c", "other", now); len(got) != 0 {
		t.Fatalf("foreign scope saw handles: %+v", got)
	}
}
