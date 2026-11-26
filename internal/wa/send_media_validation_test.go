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
