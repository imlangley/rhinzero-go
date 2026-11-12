package provider

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
)

// newImageEditMessage builds the image and instruction in the same user turn.
func newImageEditMessage(prompt string, img ai.MediaPart) ai.Message {
	m := ai.Message{Role: ai.RoleUser, Text: prompt}
	if img.URL != "" || len(img.Data) > 0 {
		m.ImageInputs = []ai.MediaPart{img}
	}
	return m
}

// decodeImagePayload accepts the provider's base64/data-URL/JSON forms only
// when the decoded bytes are a bounded, decodable image. Declared MIME is not trusted.
func decodeImagePayload(text string) (data []byte, mime string, ok bool) {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil, "", false
	}
	if strings.HasPrefix(s, "{") {
		var wrapper struct {
			B64    string `json:"b64_json"`
			B64Alt string `json:"b64"`
		}
		if err := json.Unmarshal([]byte(s), &wrapper); err != nil {
			return nil, "", false
		}
		s = firstNonEmpty(wrapper.B64, wrapper.B64Alt)
	} else if strings.HasPrefix(s, "data:") {
		header, payload, found := strings.Cut(s, ",")
		if !found || !strings.HasSuffix(header, ";base64") {
			return nil, "", false
		}
		s = payload
	}
	const maxImageBytes = 8 << 20
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, s)
	if len(s) == 0 || base64.StdEncoding.DecodedLen(len(s)) > maxImageBytes {
		return nil, "", false
	}
	d, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(d) == 0 {
		return nil, "", false
	}
	mime = http.DetectContentType(d[:min(len(d), 512)])
	switch mime {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
	default:
		return nil, "", false
	}
	// A small header is not proof of a valid image; check dimensions before decoding.
	if _, _, err := mediaimage.DecodeBounded(bytes.NewReader(d), maxImageBytes, 4096); err != nil {
		return nil, "", false
	}
	return d, mime, true
}
