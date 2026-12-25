package pack

import (
	"errors"
	"io/fs"
	"testing"
)

func TestSwitchedOffStickerStaysAwayUntilDeleted(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := t.Context()
	keep, gone := variantSticker(t, 1), variantSticker(t, 2)
	audio := []byte("OggS suara")
	if err := s.Capture(ctx, "a@g.us", keep); err != nil {
		t.Fatal(err)
	}
	if err := s.CaptureSound(ctx, "a@g.us", gone, audio, 900, make([]byte, 64)); err != nil {
		t.Fatal(err)
	}
	hash, key := sha256Hex(gone), SoundKey(gone, audio)
	if err := s.Delete(ctx, hash); !errors.Is(err, ErrStillOn) {
		t.Fatalf("delete while on = %v", err)
	}
	if err := s.SetOff(ctx, hash, true); err != nil {
		t.Fatal(err)
	}
	served := func(s *Store) (n int) {
		t.Helper()
		list, err := s.List(ctx, "a@g.us")
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range list {
			n += p.Total
		}
		return n
	}
	if n := served(s); n != 1 {
		t.Fatalf("served %d stickers, want 1", n)
	}
	if _, err := s.Sticker(ctx, "a@g.us", hash); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("switched-off sticker = %v", err)
	}
	if _, _, err := s.SoundSticker(ctx, "a@g.us", key); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("switched-off sound = %v", err)
	}
	items, err := s.Items(ctx)
	if err != nil || len(items) != 2 {
		t.Fatalf("items = %+v, %v", items, err)
	}
	for _, i := range items {
		if want := i.Hash == hash; i.Off != want || (i.Sound == key) != want {
			t.Fatalf("item = %+v", i)
		}
	}
	if err := s.Delete(ctx, hash); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Raw(hash); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("deleted sticker = %v", err)
	}
	if _, err := s.RawSound(key); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("deleted sound = %v", err)
	}

	// The choice survives a restart, also when the same sticker is sent again.
	_ = s.Close()
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	if err := s.Capture(ctx, "a@g.us", gone); err != nil {
		t.Fatal(err)
	}
	if n := served(s); n != 1 {
		t.Fatalf("served %d stickers after sending it again, want 1", n)
	}
	if err := s.SetOff(ctx, "../config.json", true); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("outside name = %v", err)
	}
}
