package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"
)

const (
	// transcribeTimeout covers the live seat's own limits below plus one more seat.
	transcribeTimeout     = 120 * time.Second
	maxTranscribeResponse = 1 << 20
)

// transcribeFields leaves language and prompt out: every seat then detects the
// language itself, and voice notes here mix several.
var transcribeFields = [][2]string{
	{"response_format", "json"},
	{"temperature", "0"},          // read by the Groq seats only
	{"setup_timeout_ms", "10000"}, // read by the live seat only
	{"turn_timeout_ms", "60000"},  // read by the live seat only
}

// Transcribe implements ai.TranscribeProvider: one POST to RhinAI's
// /audio/transcriptions, with no retry and no other service behind it.
func (c *Client) Transcribe(ctx context.Context, audio []byte) (string, error) {
	started := time.Now()
	text, err := c.transcribe(ctx, audio)
	if c.OnCall != nil && !errors.Is(ctx.Err(), context.Canceled) {
		c.OnCall(err == nil, time.Since(started))
	}
	return text, err
}

func (c *Client) transcribe(ctx context.Context, audio []byte) (string, error) {
	if strings.TrimSpace(c.baseURL) == "" {
		return "", ErrAPINotConfigured
	}
	ctx, cancel := context.WithTimeout(ctx, transcribeTimeout)
	defer cancel()

	// Only the form around the audio is buffered; the audio itself is not copied.
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	for _, f := range append([][2]string{{"model", c.sttModel}}, transcribeFields...) {
		if err := w.WriteField(f[0], f[1]); err != nil {
			return "", fmt.Errorf("provider: transcribe form: %w", err)
		}
	}
	name, mime := audioFileType(audio)
	if _, err := w.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="` + name + `"`},
		"Content-Type":        {mime},
	}); err != nil {
		return "", fmt.Errorf("provider: transcribe form: %w", err)
	}
	head := form.Len()
	if err := w.Close(); err != nil {
		return "", fmt.Errorf("provider: transcribe form: %w", err)
	}
	body := io.MultiReader(bytes.NewReader(form.Bytes()[:head]), bytes.NewReader(audio), bytes.NewReader(form.Bytes()[head:]))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/audio/transcriptions", body)
	if err != nil {
		return "", fmt.Errorf("provider: transcribe request: %w", err)
	}
	req.ContentLength = int64(form.Len() + len(audio))
	req.Header.Set("Content-Type", w.FormDataContentType())
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	req.Header.Set("User-Agent", "rhinzero-go")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("provider: transcribe: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("provider: transcribe: HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTranscribeResponse+1))
	if err != nil {
		return "", fmt.Errorf("provider: transcribe body: %w", err)
	}
	if len(raw) > maxTranscribeResponse {
		return "", fmt.Errorf("provider: transcribe response exceeds %d bytes", maxTranscribeResponse)
	}
	var out struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("provider: transcribe response: %w", err)
	}
	if out.Text == nil {
		return "", errors.New("provider: transcribe response has no text field")
	}
	return strings.TrimSpace(*out.Text), nil
}

// audioFileType names the upload after its bytes: a seat may pick its decoder
// from the file name or type. Callers already checked that this is audio.
func audioFileType(b []byte) (name, mime string) {
	switch {
	case bytes.HasPrefix(b, []byte("OggS")):
		return "audio.ogg", "audio/ogg"
	case bytes.HasPrefix(b, []byte("RIFF")):
		return "audio.wav", "audio/wav"
	case len(b) > 1 && b[0] == 0xFF && b[1]&0xF6 == 0xF0: // ADTS
		return "audio.aac", "audio/aac"
	}
	return "audio.mp3", "audio/mpeg"
}
