package provider

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// newImageEditMessage builds the vision-style user message for an image
// edit: image_url part (when an image is attached) + text instruction.
func newImageEditMessage(prompt string, img ai.MediaPart) ai.Message {
	m := ai.Message{Role: ai.RoleUser, Text: prompt}
	if img.URL != "" || len(img.Data) > 0 {
		m.ImageInputs = []ai.MediaPart{img}
	}
	return m
}

// decodeImagePayload extracts image bytes from a completion text: either a
// bare/inline base64 payload or a JSON object {"b64_json": ...} / data URL.
func decodeImagePayload(text string) (data []byte, mime string, ok bool) {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil, "", false
	}
	// data URL form.
	if idx := strings.Index(s, "base64,"); idx >= 0 {
		if d, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s[idx+len("base64,"):])); err == nil {
			return d, sniffMime(d), true
		}
	}
	// JSON wrapper form.
	if strings.HasPrefix(s, "{") {
		var wrapper struct {
			B64    string `json:"b64_json"`
			B64Alt string `json:"b64"`
			Mime   string `json:"mime_type"`
		}
		if err := json.Unmarshal([]byte(s), &wrapper); err == nil {
			enc := firstNonEmpty(wrapper.B64, wrapper.B64Alt)
			if enc != "" {
				if d, err := base64.StdEncoding.DecodeString(enc); err == nil {
					return d, firstNonEmpty(wrapper.Mime, sniffMime(d)), true
				}
			}
		}
	}
	// Bare base64 blob.
	if d, err := base64.StdEncoding.DecodeString(stripWhitespace(s)); err == nil && http.DetectContentType(d[:min(len(d), 512)]) == "application/octet-stream" && !isProbablyText(d) {
		return nil, "", false
	} else if err == nil {
		if isImageMime(sniffMime(d)) {
			return d, sniffMime(d), true
		}
	}
	return nil, "", false
}

func sniffMime(d []byte) string {
	if len(d) == 0 {
		return "image/jpeg"
	}
	mime := http.DetectContentType(d[:min(len(d), 512)])
	if isImageMime(mime) {
		return mime
	}
	return "image/jpeg"
}

func isImageMime(m string) bool {
	switch m {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
		return true
	}
	return false
}

func isProbablyText(d []byte) bool {
	for _, b := range d {
		if b < 0x20 && b != '\n' && b != '\r' && b != '\t' {
			return false
		}
	}
	return true
}

func stripWhitespace(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\n' && r != '\r' && r != ' ' && r != '\t' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
