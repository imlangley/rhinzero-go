// send_media_validation_test.go - outbound payload honesty: an empty or
// mislabeled payload must fail BEFORE upload, otherwise the device shows
// nothing usable while the command is counted as a successful send.
package wa

import (
	"bytes"
	"strings"
	"testing"
)

func TestValidateMediaRejectsEmptyPayload(t *testing.T) {
	if _, err := validateMedia(MediaSpec{Kind: MediaKindImage, Data: nil, MimeType: "image/png"}); err == nil {
		t.Fatal("empty image payload must fail before upload")
	}
}

func TestValidateMediaRejectsDeclaredMimeAgainstBytes(t *testing.T) {
	_, err := validateMedia(MediaSpec{Kind: MediaKindImage, Data: pngFixture(t), MimeType: "video/mp4"})
	if err == nil || !strings.Contains(err.Error(), "does not match kind") {
		t.Fatalf("mislabeled image must fail with kind mismatch, got %v", err)
	}
}

func TestValidateMediaRejectsRelabelledVoiceNote(t *testing.T) {
	mp3 := []byte("ID3\x03\x00\x00\x00\x00\x00\x00")
	_, err := validateMedia(MediaSpec{Kind: MediaKindAudio, Data: mp3, MimeType: "audio/mpeg", PTT: true})
	if err == nil || !strings.Contains(err.Error(), "not Ogg Opus") {
		t.Fatalf("MP3 relabelled as voice note must fail, got %v", err)
	}
}

func TestValidateMediaAcceptsOggOpusVoiceNote(t *testing.T) {
	opus := append([]byte("OggS\x00"), bytes.Repeat([]byte("x"), 32)...)
	opus = append(opus, []byte("OpusHead")...)
	spec, err := validateMedia(MediaSpec{Kind: MediaKindAudio, Data: opus, PTT: true})
	if err != nil {
		t.Fatalf("real Ogg Opus payload: %v", err)
	}
	if spec.MimeType != "audio/ogg; codecs=opus" {
		t.Fatalf("voice mime = %q", spec.MimeType)
	}
}

// TestValidateInlineAudio pins the exported commands preflight: it reuses the
// send parser (no duplicate sniffing rules), rejects FLAC, a generic MP4 with a
// video track and a non-Opus voice note, and preserves an audio-only generic
// MP4 as audio/mp4.
func TestValidateInlineAudio(t *testing.T) {
	reject := []struct {
		name string
		data []byte
		ptt  bool
	}{
		{"flac", []byte("fLaC\x00\x00\x00\x22"), false},
		{"generic video mp4", testMP4("vide", "soun"), false},
		{"non-opus ptt", []byte("ID3\x03\x00\x00\x00\x00\x00\x00"), true},
		{"empty", nil, false},
		{"oversize", make([]byte, maxInlineImageAudioBytes+1), false},
	}
	for _, tc := range reject {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ValidateInlineAudio(tc.data, tc.ptt); err == nil {
				t.Fatalf("ValidateInlineAudio accepted %s", tc.name)
			}
		})
	}

	audioOnly, err := ValidateInlineAudio(testMP4("soun"), false)
	if err != nil || audioOnly != "audio/mp4" {
		t.Fatalf("audio-only mp4 = %q, %v; want audio/mp4", audioOnly, err)
	}
	voice, err := ValidateInlineAudio(opusFixture(t), true)
	if err != nil || voice != "audio/ogg; codecs=opus" {
		t.Fatalf("opus ptt = %q, %v; want audio/ogg; codecs=opus", voice, err)
	}
}
