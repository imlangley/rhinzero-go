package wa

import (
	"encoding/binary"
	"testing"
)

func testMP4Box(typ string, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(b[:4], uint32(len(b)))
	copy(b[4:8], typ)
	copy(b[8:], payload)
	return b
}

// testMP4 builds a minimal generic-brand (isom) MP4 with one trak per handler.
func testMP4(handlers ...string) []byte {
	var traks []byte
	for _, h := range handlers {
		hdlr := make([]byte, 12) // version/flags + pre_defined + handler_type
		copy(hdlr[8:12], h)
		mdia := testMP4Box("mdia", testMP4Box("hdlr", hdlr))
		traks = append(traks, testMP4Box("trak", mdia)...)
	}
	ftyp := testMP4Box("ftyp", []byte("isom\x00\x00\x00\x00isom"))
	return append(ftyp, testMP4Box("moov", traks)...)
}

// TestSniffAudioTypeGenericMP4 proves an audio-only MP4 with a generic isom
// brand is accepted as audio, while any real video track keeps video/mp4.
func TestSniffAudioTypeGenericMP4(t *testing.T) {
	audioOnly := testMP4("soun")
	if got := sniffAudioType(audioOnly); got != "audio/mp4" {
		t.Fatalf("audio-only isom MP4 sniffed %q, want audio/mp4", got)
	}
	if _, err := audioMime(audioOnly, "", false); err != nil {
		t.Fatalf("audio-only isom MP4 rejected: %v", err)
	}
	withVideo := testMP4("vide", "soun")
	if got := sniffAudioType(withVideo); got != "video/mp4" {
		t.Fatalf("video isom MP4 sniffed %q, want video/mp4", got)
	}
	if _, err := audioMime(withVideo, "audio/mp4", false); err == nil {
		t.Fatal("video MP4 declared as audio/mp4 was accepted")
	}
	// An unparseable/truncated MP4 stays conservative.
	if got := sniffAudioType([]byte("\x00\x00\x00\x18ftypisom\x00\x00\x00\x00")); got != "video/mp4" {
		t.Fatalf("truncated isom MP4 sniffed %q, want video/mp4", got)
	}
}
