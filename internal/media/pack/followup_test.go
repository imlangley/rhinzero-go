package pack

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
)

func TestFollowUpCandidatesPerChatSoundAndBound(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	chatA, chatB := "123@s.whatsapp.net", "456@s.whatsapp.net"
	webpA, opusA := variantSticker(t, 91), []byte("opus-a")
	waveform := make([]byte, 64)
	// CaptureSound persists the WebP itself; a sound sticker is ONE candidate
	// with a paired audio key, never a separate ordinary+sound pair.
	if err := st.CaptureSound(ctx, chatA, webpA, opusA, 1200, waveform); err != nil {
		t.Fatal(err)
	}
	webpOrd := variantSticker(t, 93)
	if err := st.Capture(ctx, chatA, webpOrd); err != nil {
		t.Fatal(err)
	}
	webpB := variantSticker(t, 92)
	if err := st.Capture(ctx, chatB, webpB); err != nil {
		t.Fatal(err)
	}

	gotA, err := st.FollowUpCandidates(ctx, chatA, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotA) != 2 {
		t.Fatalf("chat A candidates = %d, want sound + ordinary WebP", len(gotA))
	}
	wantSoundKey := SoundKey(webpA, opusA)
	seen := make(map[string]bool, len(gotA))
	for _, c := range gotA {
		if seen[c.Hash] {
			t.Fatalf("duplicate candidate hash %s", c.Hash)
		}
		seen[c.Hash] = true
		switch c.Hash {
		case sha256Hex(webpA):
			if c.SoundKey != wantSoundKey {
				t.Fatalf("sound candidate key = %q, want %q", c.SoundKey, wantSoundKey)
			}
		case sha256Hex(webpOrd):
			if c.SoundKey != "" {
				t.Fatalf("ordinary candidate has sound key %q", c.SoundKey)
			}
		default:
			t.Fatalf("unexpected chat A candidate %+v", c)
		}
	}
	gotB, err := st.FollowUpCandidates(ctx, chatB, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotB) != 1 || gotB[0].SoundKey != "" || gotB[0].Hash != sha256Hex(webpB) {
		t.Fatalf("chat B candidates = %+v, want only chat B's ordinary sticker", gotB)
	}
	bounded, err := st.FollowUpCandidates(ctx, chatA, 1)
	if err != nil || len(bounded) != 1 {
		t.Fatalf("bounded candidates = %+v, %v", bounded, err)
	}
	raw, err := st.Sticker(ctx, chatA, sha256Hex(webpA))
	if err != nil || !bytes.Equal(raw, webpA) {
		t.Fatalf("sticker read = %d bytes, %v", len(raw), err)
	}
	if _, err := st.Sticker(ctx, chatB, sha256Hex(webpA)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cross-chat sticker read error = %v, want not-exist", err)
	}
}
