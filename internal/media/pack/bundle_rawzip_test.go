package pack

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"io"
	"os"
	"testing"
)

// TestBundleLocalHeadersCarryCRCAndSizes proves every local file header is
// written without the data-descriptor flag and with the real CRC and both
// sizes, which some native pack readers require (v1 zapo-js hand-writes them).
func TestBundleLocalHeadersCarryCRCAndSizes(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	a, b := variantSticker(t, 11), variantSticker(t, 12)
	for _, raw := range [][]byte{a, b} {
		if err := s.Capture(ctx, chatA, raw); err != nil {
			t.Fatal(err)
		}
	}
	bundle, err := s.BuildBundle(ctx, chatA, 1)
	if err != nil {
		t.Fatalf("build bundle: %v", err)
	}
	defer bundle.Remove()

	archive, err := os.ReadFile(bundle.ZipPath)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{
		sha256Hex(a) + ".webp": a,
		sha256Hex(b) + ".webp": b,
		bundle.TrayFileName:    bundle.TrayIcon,
	}

	off := 0
	seen := 0
	for off+30 <= len(archive) && binary.LittleEndian.Uint32(archive[off:]) == 0x04034b50 {
		flags := binary.LittleEndian.Uint16(archive[off+6:])
		method := binary.LittleEndian.Uint16(archive[off+8:])
		crc := binary.LittleEndian.Uint32(archive[off+14:])
		compSize := binary.LittleEndian.Uint32(archive[off+18:])
		uncompSize := binary.LittleEndian.Uint32(archive[off+22:])
		nameLen := int(binary.LittleEndian.Uint16(archive[off+26:]))
		extraLen := int(binary.LittleEndian.Uint16(archive[off+28:]))
		name := string(archive[off+30 : off+30+nameLen])
		dataStart := off + 30 + nameLen + extraLen

		if flags&0x8 != 0 {
			t.Errorf("%s: local header has data-descriptor flag", name)
		}
		if method != zip.Store {
			t.Errorf("%s: method = %d, want Store", name, method)
		}
		payload, ok := want[name]
		if !ok {
			t.Fatalf("%s: unexpected local entry", name)
		}
		if compSize == 0 || uncompSize == 0 {
			t.Errorf("%s: sizes = %d/%d, want nonzero", name, compSize, uncompSize)
		}
		if int(compSize) != len(payload) || int(uncompSize) != len(payload) {
			t.Errorf("%s: sizes = %d/%d, want %d", name, compSize, uncompSize, len(payload))
		}
		if crc != crc32.ChecksumIEEE(payload) {
			t.Errorf("%s: local CRC = %#x, want %#x", name, crc, crc32.ChecksumIEEE(payload))
		}
		if !bytes.Equal(archive[dataStart:dataStart+int(compSize)], payload) {
			t.Errorf("%s: local data does not match", name)
		}
		seen++
		off = dataStart + int(compSize)
	}
	if seen != len(want) {
		t.Fatalf("walked %d local entries, want %d", seen, len(want))
	}

	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatalf("archive/zip reader: %v", err)
	}
	if len(zr.File) != len(want) {
		t.Fatalf("central entries = %d, want %d", len(zr.File), len(want))
	}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("%s: open: %v", f.Name, err)
		}
		got, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("%s: read: %v", f.Name, err)
		}
		if !bytes.Equal(got, want[f.Name]) {
			t.Errorf("%s: archive/zip extraction mismatch", f.Name)
		}
	}
}
