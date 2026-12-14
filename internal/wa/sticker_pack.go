// sticker_pack.go — native WhatsApp StickerPackMessage send.
//
// v1 (zapo-js 1.12.0, client/messaging/messages.js:640-702) uploads a ZIP and a
// JPEG cover with ONE media key, two different HKDF info strings, and sends one
// proto. whatsmeow pin 494ae5d exposes RawUpload, but its padded base64 token
// and missing thumbnail media type do not reproduce Zapo's two exact URLs. A
// narrow MediaConn POST handles both encrypted uploads; both ciphertexts are
// AES-256-CBC + 10-byte HMAC-SHA256, with plaintext/encrypted SHA-256 hashes.
package wa

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/util/cbcutil"
	"go.mau.fi/whatsmeow/util/hkdfutil"
	"google.golang.org/protobuf/proto"
)

const (
	stickerPackHKDFInfo       = "WhatsApp Sticker Pack Keys"
	stickerPackThumbHKDFInfo  = "WhatsApp Sticker Pack Thumbnail Keys"
	stickerPackUploadPath     = "/mms/sticker-pack"
	stickerPackThumbPath      = "/mms/thumbnail-sticker-pack"
	stickerPackZIPMIME        = "application/zip"
	stickerPackCoverMIME      = "image/jpeg"
	stickerPackMediaHKDFBytes = 80
	stickerPackMACBytes       = 10
	stickerPackOrigin         = "https://web.whatsapp.com"
	maxStickerPackZIPBytes    = media.MaxPackZIPBytes
	maxStickerPackReplyBytes  = 1 << 20
	stickerPackUploadTimeout  = 30 * time.Second
)

// StickerPackUploader is the narrow outbound seam for encrypted pack bytes.
// Both methods receive ciphertext, never plaintext.
type StickerPackUploader interface {
	UploadRaw(ctx context.Context, ciphertext, fileEncSHA256 []byte) (whatsmeow.UploadResponse, error)
	UploadThumbnail(ctx context.Context, ciphertext, fileEncSHA256 []byte) (whatsmeow.UploadResponse, error)
}

// StickerPackSender builds and sends one native StickerPackMessage. It owns no
// bundle: the command layer removes the bundle ZIP after Send returns.
type StickerPackSender struct {
	sender interface {
		SendProto(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error)
	}
	uploader StickerPackUploader
	now      func() time.Time
	// observe reports this sender's own pre-send failures only; the final send
	// is observed by SendProto, never duplicated here. Nil disables it.
	observe func(SendObservation)
}

// NewStickerPackSender binds the live sender and client. Headless tests build
// StickerPackSender directly with injected seams.
func NewStickerPackSender(sender *Sender, client *whatsmeow.Client) *StickerPackSender {
	sp := &StickerPackSender{
		sender: sender,
		uploader: clientStickerPackUploader{
			conn: clientStickerPackMediaConn{client: client},
			http: &http.Client{Timeout: stickerPackUploadTimeout},
		},
		now: time.Now,
	}
	if sender != nil {
		// Bound method: reads the live observer at call time, so a later
		// SetObserver is honoured.
		sp.observe = sender.observeSend
	}
	return sp
}

// Send uploads the ZIP and cover with one shared 32-byte media key, then sends
// exactly one StickerPackMessage through SendProto (hooks and cancellation
// included). A nil result is never returned before the proto send is accepted.
func (s *StickerPackSender) Send(ctx context.Context, to types.JID, b *pack.Bundle) (result SendResult, err error) {
	// Observe this sender's own pre-send failures only. The final SendProto
	// reports the actual send, so handedOff suppresses a duplicate callback.
	zipLen := 0
	handedOff := false
	defer func() {
		if s != nil && s.observe != nil && !handedOff && err != nil {
			s.observe(SendObservation{
				Context: ctx,
				To:      to,
				Phase:   SendPhasePrepare,
				Err:     err,
				Pack:    stickerPackMeta(b, zipLen),
			})
		}
	}()
	if s == nil || s.sender == nil {
		return SendResult{}, errors.New("wa: sticker pack sender is not bound")
	}
	if s.uploader == nil {
		return SendResult{}, errors.New("wa: sticker pack uploader is not bound")
	}
	if err := ctx.Err(); err != nil {
		return SendResult{}, err
	}
	if b == nil || len(b.Stickers) == 0 {
		return SendResult{}, pack.ErrPackEmpty
	}

	zipPlain, err := readStickerPackZIP(b)
	if err != nil {
		return SendResult{}, err
	}
	zipLen = len(zipPlain)
	if len(b.CoverThumbnail) == 0 {
		return SendResult{}, errors.New("wa: sticker pack has no cover thumbnail")
	}
	coverWidth, coverHeight, err := stickerPackCoverSize(b.CoverThumbnail)
	if err != nil {
		return SendResult{}, err
	}
	mediaKey := make([]byte, 32)
	if _, err := rand.Read(mediaKey); err != nil {
		return SendResult{}, fmt.Errorf("wa: sticker pack media key: %w", err)
	}

	zipEnc, zipPlainHash, zipEncHash, err := encryptStickerPackMedia(mediaKey, stickerPackHKDFInfo, zipPlain)
	if err != nil {
		return SendResult{}, err
	}
	coverEnc, coverPlainHash, coverEncHash, err := encryptStickerPackMedia(mediaKey, stickerPackThumbHKDFInfo, b.CoverThumbnail)
	if err != nil {
		return SendResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return SendResult{}, err
	}

	zipResp, err := s.uploader.UploadRaw(ctx, zipEnc, zipEncHash)
	if err != nil {
		return SendResult{}, fmt.Errorf("wa: sticker pack bundle upload: %w", err)
	}
	coverResp, err := s.uploader.UploadThumbnail(ctx, coverEnc, coverEncHash)
	if err != nil {
		return SendResult{}, fmt.Errorf("wa: sticker pack thumbnail upload: %w", err)
	}
	if zipResp.URL == "" || zipResp.DirectPath == "" {
		return SendResult{}, errors.New("wa: sticker pack bundle upload response missing url/direct_path")
	}
	if coverResp.URL == "" || coverResp.DirectPath == "" {
		return SendResult{}, errors.New("wa: sticker pack thumbnail upload response missing url/direct_path")
	}
	zipResp.MediaKey = append([]byte(nil), mediaKey...)
	zipResp.FileSHA256 = zipPlainHash
	zipResp.FileEncSHA256 = zipEncHash
	zipResp.FileLength = uint64(len(zipPlain))
	coverResp.MediaKey = append([]byte(nil), mediaKey...)
	coverResp.FileSHA256 = coverPlainHash
	coverResp.FileEncSHA256 = coverEncHash
	coverResp.FileLength = uint64(len(b.CoverThumbnail))

	now := time.Now
	if s.now != nil {
		now = s.now
	}
	msg := &waE2E.Message{StickerPackMessage: buildStickerPackMessage(
		b, zipResp, coverResp, coverPlainHash, coverWidth, coverHeight, now().Unix(),
	)}
	handedOff = true
	return s.sender.SendProto(ctx, to, msg, nil)
}

// stickerPackMeta is the bounded bundle projection for a prepare-phase
// observation: name, sticker count and ZIP size only (never ZIP bytes/keys).
func stickerPackMeta(b *pack.Bundle, zipLen int) *PackMeta {
	if b == nil {
		return nil
	}
	m := &PackMeta{Count: len(b.Stickers)}
	m.Name = boundText(b.Name, &m.Truncated)
	if zipLen > 0 {
		m.FileSize = int64(zipLen)
	} else if b.FileLength > 0 {
		m.FileSize = int64(b.FileLength)
	}
	return m
}

// buildStickerPackMessage projects one bundle and both upload responses onto
// the pinned waE2E proto. Pure: no client, no clock, no IO.
func buildStickerPackMessage(b *pack.Bundle, zipResp, coverResp whatsmeow.UploadResponse, coverSHA []byte, coverWidth, coverHeight uint32, timestamp int64) *waE2E.StickerPackMessage {
	name := b.Name
	if b.PackNumber > 0 {
		name = fmt.Sprintf("%s %d", name, b.PackNumber)
	}
	msg := &waE2E.StickerPackMessage{
		StickerPackID:       proto.String(b.StickerPackID),
		Name:                proto.String(name),
		Publisher:           proto.String(b.Publisher),
		FileLength:          proto.Uint64(zipResp.FileLength),
		FileSHA256:          append([]byte(nil), zipResp.FileSHA256...),
		FileEncSHA256:       append([]byte(nil), zipResp.FileEncSHA256...),
		MediaKey:            append([]byte(nil), zipResp.MediaKey...),
		DirectPath:          proto.String(zipResp.DirectPath),
		MediaKeyTimestamp:   proto.Int64(timestamp),
		TrayIconFileName:    proto.String(b.TrayFileName),
		ThumbnailDirectPath: proto.String(coverResp.DirectPath),
		ThumbnailSHA256:     append([]byte(nil), coverResp.FileSHA256...),
		ThumbnailEncSHA256:  append([]byte(nil), coverResp.FileEncSHA256...),
		ThumbnailWidth:      proto.Uint32(coverWidth),
		ThumbnailHeight:     proto.Uint32(coverHeight),
		ImageDataHash:       proto.String(base64.StdEncoding.EncodeToString(coverSHA)),
		StickerPackSize:     proto.Uint64(zipResp.FileLength),
		StickerPackOrigin:   waE2E.StickerPackMessage_USER_CREATED.Enum(),
	}
	for _, ref := range b.Stickers {
		msg.Stickers = append(msg.Stickers, &waE2E.StickerPackMessage_Sticker{
			FileName:   proto.String(ref.FileName),
			IsAnimated: proto.Bool(ref.Animated),
			Emojis:     append([]string(nil), ref.Emojis...),
			Mimetype:   proto.String("image/webp"),
		})
	}
	return msg
}

func readStickerPackZIP(b *pack.Bundle) ([]byte, error) {
	if b.ZipPath == "" {
		return nil, errors.New("wa: sticker pack ZIP path is empty")
	}
	f, err := os.Open(b.ZipPath)
	if err != nil {
		return nil, fmt.Errorf("wa: open sticker pack ZIP: %w", err)
	}
	defer f.Close()
	// Stat first: an oversized file is rejected without ever allocating its
	// bytes. whatsmeow then encrypts the accepted payload, so a 128 MiB read
	// just to fail would double the peak for nothing.
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("wa: stat sticker pack ZIP: %w", err)
	}
	if info.Size() > maxStickerPackZIPBytes {
		return nil, fmt.Errorf("wa: sticker pack ZIP is %d bytes, over the %d byte cap", info.Size(), maxStickerPackZIPBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxStickerPackZIPBytes+1))
	if err != nil {
		return nil, fmt.Errorf("wa: read sticker pack ZIP: %w", err)
	}
	if len(data) > maxStickerPackZIPBytes {
		return nil, fmt.Errorf("wa: sticker pack ZIP grew to %d bytes, over the %d byte cap", len(data), maxStickerPackZIPBytes)
	}
	if len(data) == 0 {
		return nil, errors.New("wa: sticker pack ZIP is empty")
	}
	if b.FileLength != 0 && b.FileLength != uint64(len(data)) {
		return nil, errors.New("wa: sticker pack ZIP length does not match bundle")
	}
	sum := sha256.Sum256(data)
	if len(b.FileSHA256) > 0 && !bytes.Equal(b.FileSHA256, sum[:]) {
		return nil, errors.New("wa: sticker pack ZIP hash does not match bundle")
	}
	if err := validateStickerPackZIP(b, data); err != nil {
		return nil, err
	}
	return data, nil
}

// validateStickerPackZIP checks the names Zapo requires before uploading: one
// entry per sticker, one separate tray icon, no duplicates, no extras.
func validateStickerPackZIP(b *pack.Bundle, data []byte) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("wa: invalid sticker pack ZIP: %w", err)
	}
	want := make(map[string]bool, len(b.Stickers)+1)
	for _, ref := range b.Stickers {
		if ref.FileName == "" {
			return errors.New("wa: sticker pack has an unnamed sticker")
		}
		if want[ref.FileName] {
			return fmt.Errorf("wa: duplicate sticker name %q", ref.FileName)
		}
		want[ref.FileName] = true
	}
	if b.TrayFileName == "" || want[b.TrayFileName] {
		return errors.New("wa: sticker pack tray name is empty or collides")
	}
	want[b.TrayFileName] = true
	seen := make(map[string]bool, len(zr.File))
	for _, entry := range zr.File {
		if seen[entry.Name] {
			return fmt.Errorf("wa: duplicate ZIP entry %q", entry.Name)
		}
		seen[entry.Name] = true
	}
	if len(seen) != len(want) {
		return errors.New("wa: sticker pack ZIP entries do not match bundle")
	}
	for name := range want {
		if !seen[name] {
			return fmt.Errorf("wa: sticker pack ZIP lacks %q", name)
		}
	}
	return nil
}

func stickerPackCoverSize(data []byte) (uint32, uint32, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, fmt.Errorf("wa: sticker pack cover is not JPEG: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxImageDimension || cfg.Height > maxImageDimension {
		return 0, 0, fmt.Errorf("wa: sticker pack cover dimensions %dx%d are invalid", cfg.Width, cfg.Height)
	}
	return uint32(cfg.Width), uint32(cfg.Height), nil
}

// deriveStickerPackKeys follows zapo-js protocol/media.js: HKDF-SHA256 with
// nil salt, 80 bytes split into IV(16) + AES key(32) + MAC key(32).
func deriveStickerPackKeys(mediaKey []byte, info string) (iv, encKey, macKey []byte, err error) {
	if len(mediaKey) != 32 {
		return nil, nil, nil, fmt.Errorf("wa: sticker pack media key length %d, want 32", len(mediaKey))
	}
	expanded := hkdfutil.SHA256(mediaKey, nil, []byte(info), stickerPackMediaHKDFBytes)
	return expanded[:16], expanded[16:48], expanded[48:80], nil
}

// encryptStickerPackMedia is byte-equivalent to Zapo WaMediaCrypto.encryptBytes
// with sidecar disabled: PKCS#7 AES-CBC, HMAC(iv||ciphertext)[:10] trailer,
// SHA-256 of plaintext, SHA-256 of ciphertext||MAC.
func encryptStickerPackMedia(mediaKey []byte, info string, plaintext []byte) (encrypted, plainHash, encHash []byte, err error) {
	if len(plaintext) == 0 {
		return nil, nil, nil, errors.New("wa: empty sticker pack media")
	}
	iv, encKey, macKey, err := deriveStickerPackKeys(mediaKey, info)
	if err != nil {
		return nil, nil, nil, err
	}
	ciphertext, err := cbcutil.Encrypt(encKey, iv, plaintext)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("wa: sticker pack encrypt: %w", err)
	}
	h := hmac.New(sha256.New, macKey)
	h.Write(iv)
	h.Write(ciphertext)
	encrypted = make([]byte, 0, len(ciphertext)+stickerPackMACBytes)
	encrypted = append(encrypted, ciphertext...)
	encrypted = append(encrypted, h.Sum(nil)[:stickerPackMACBytes]...)
	plainSum := sha256.Sum256(plaintext)
	encSum := sha256.Sum256(encrypted)
	return encrypted, plainSum[:], encSum[:], nil
}

type stickerPackMediaConnSource interface {
	MediaConn(ctx context.Context) (*whatsmeow.MediaConn, error)
	UserAgent() string
}

type clientStickerPackMediaConn struct {
	client *whatsmeow.Client
}

func (c clientStickerPackMediaConn) MediaConn(ctx context.Context) (*whatsmeow.MediaConn, error) {
	if c.client == nil {
		return nil, whatsmeow.ErrClientIsNil
	}
	//nolint:staticcheck // MediaConn is only exposed through this documented narrow seam.
	return c.client.DangerousInternals().RefreshMediaConn(ctx, false)
}

func (c clientStickerPackMediaConn) UserAgent() string {
	if c.client == nil {
		return ""
	}
	//nolint:staticcheck // User-agent is only exposed through this documented narrow seam.
	return c.client.DangerousInternals().GetUserAgent()
}

type stickerPackHTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type clientStickerPackUploader struct {
	conn stickerPackMediaConnSource
	http stickerPackHTTPDoer
}

func (u clientStickerPackUploader) UploadRaw(ctx context.Context, ciphertext, fileEncSHA256 []byte) (whatsmeow.UploadResponse, error) {
	return u.upload(ctx, stickerPackUploadPath, stickerPackZIPMIME, ciphertext, fileEncSHA256)
}

func (u clientStickerPackUploader) UploadThumbnail(ctx context.Context, ciphertext, fileEncSHA256 []byte) (whatsmeow.UploadResponse, error) {
	return u.upload(ctx, stickerPackThumbPath, stickerPackCoverMIME, ciphertext, fileEncSHA256)
}

// upload posts already-encrypted bytes only. The MediaConn comes from the
// pinned client; the URL and headers match zapo-js buildMediaUploadUrl plus
// whatsmeow's media origin/user-agent handling.
func (u clientStickerPackUploader) upload(ctx context.Context, path, mime string, ciphertext, encHash []byte) (whatsmeow.UploadResponse, error) {
	var resp whatsmeow.UploadResponse
	if u.conn == nil || u.http == nil {
		return resp, errors.New("wa: sticker pack uploader is not bound")
	}
	conn, err := u.conn.MediaConn(ctx)
	if err != nil {
		return resp, fmt.Errorf("wa: sticker pack media connection: %w", err)
	}
	req, err := buildStickerPackUploadRequest(ctx, conn, path, mime, ciphertext, encHash, u.conn.UserAgent())
	if err != nil {
		return resp, err
	}
	httpResp, err := u.http.Do(req)
	if err != nil {
		return resp, fmt.Errorf("wa: sticker pack media upload %s: %w", path, err)
	}
	defer httpResp.Body.Close()
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		return resp, fmt.Errorf("wa: sticker pack media upload %s status %d", path, httpResp.StatusCode)
	}
	var parsed struct {
		URL        string `json:"url"`
		DirectPath string `json:"direct_path"`
	}
	if err := json.NewDecoder(io.LimitReader(httpResp.Body, maxStickerPackReplyBytes)).Decode(&parsed); err != nil {
		return resp, fmt.Errorf("wa: sticker pack media upload %s response: %w", path, err)
	}
	return whatsmeow.UploadResponse{URL: parsed.URL, DirectPath: parsed.DirectPath}, nil
}

// buildStickerPackUploadRequest reproduces Zapo's encrypted-upload URL:
// https://<media-host><path>/<base64url(encHash)>?auth=...&token=...
func buildStickerPackUploadRequest(ctx context.Context, conn *whatsmeow.MediaConn, path, mime string, ciphertext, encHash []byte, userAgent string) (*http.Request, error) {
	if conn == nil || len(conn.Hosts) == 0 || conn.Hosts[0].Hostname == "" || conn.Auth == "" {
		return nil, errors.New("wa: sticker pack media connection has no usable host/auth")
	}
	token := base64.RawURLEncoding.EncodeToString(encHash)
	u := url.URL{
		Scheme:   "https",
		Host:     conn.Hosts[0].Hostname,
		Path:     path + "/" + token,
		RawQuery: url.Values{"auth": {conn.Auth}, "token": {token}}.Encode(),
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(ciphertext))
	if err != nil {
		return nil, fmt.Errorf("wa: sticker pack media request: %w", err)
	}
	req.Header.Set("Origin", stickerPackOrigin)
	req.Header.Set("Referer", stickerPackOrigin+"/")
	req.Header.Set("Content-Type", mime)
	req.ContentLength = int64(len(ciphertext))
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	return req, nil
}
