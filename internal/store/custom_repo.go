// custom_repo.go — per-chat owner custom responses and media-command mappings
// (v1 helpers/Events/owner.js:1814-1966 addrespon/setresponse/setrespon/
// adresponse, delrespon/delresponse, listrespon/listresponse, setcmd, delcmd;
// replay at helpers/interactive.js:2688-2702 and helpers/utils.js:343-352).
//
// v1 DID persist both maps — toolkit/set/global.js:270-271 declares
// `setCmd.json`/`response.json` and toolkit/detector.js saveData() flushes
// Data[name] on a timer — but they were ONE process-global object shared by
// every chat. So a response captured in one chat replayed in every other chat.
// v2 keeps the persistence and fixes the scoping: every row is keyed
// (chat_jid, key) in SQL, the payload is bounded, and the stored value is a
// validated single-leaf message proto.
//
// Store trust boundary: the payload is re-validated on write AND on read.
// A stored blob must decode to exactly one supported leaf with no wrapper,
// no protocol/unknown field, no MessageContextInfo, and no quote/mention/
// expiration/view-once provenance on the leaf or its ContextInfo. A blob that
// fails is reported (never silently deleted or reset), so a corrupt row stays
// visible instead of becoming a silent default.
//
// Migration: the parent appends CustomSchemaSQL as one additive migration; this
// file never CREATEs at runtime (no lazy DDL in production helpers).
package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// CustomSchemaSQL is the exact additive DDL for the two custom-command tables.
// The parent owns the migration version/name; this string is all it needs.
const CustomSchemaSQL = `
CREATE TABLE custom_responses (
	chat_jid   TEXT NOT NULL,
	trig_key   TEXT NOT NULL,
	leaf_kind  TEXT NOT NULL,
	payload    BLOB NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (chat_jid, trig_key)
);
CREATE INDEX idx_custom_responses_chat ON custom_responses(chat_jid);

CREATE TABLE custom_media_cmds (
	chat_jid   TEXT NOT NULL,
	media_hash TEXT NOT NULL,
	command    TEXT NOT NULL,
	args       TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (chat_jid, media_hash)
);
CREATE INDEX idx_custom_media_cmds_chat ON custom_media_cmds(chat_jid);
`

// Bounds. v1's maps were unbounded; every value that reaches SQL is capped so
// one owner command can never grow a chat's row set or a payload without limit.
const (
	// MaxCustomResponsesPerChat caps stored responses per chat (v1 had none).
	MaxCustomResponsesPerChat = 64
	// MaxCustomResponseBytes caps one stored message proto (256 KiB).
	MaxCustomResponseBytes = 256 * 1024
	// MaxCustomTriggerBytes caps the normalized response trigger.
	MaxCustomTriggerBytes = 200
	// MaxCustomMediaCmdsPerChat caps media→command mappings per chat.
	MaxCustomMediaCmdsPerChat = 256
	// MaxCustomCommandBytes caps the stored command + its args.
	MaxCustomCommandBytes = 4096
	// customMediaHashBytes is the SHA-256 length; anything else is not a media
	// FileSHA256. v1 keyed Data.setCmd by base64(fileSha256); the same canonical
	// key is kept here, validated to be exactly one 32-byte digest.
	customMediaHashBytes = 32
)

// Custom errors. ErrNotFound (profiles.go) is reused for missing rows.
var (
	ErrCustomCapReached       = errors.New("store: custom item limit reached")
	ErrCustomTriggerInvalid   = errors.New("store: custom trigger invalid")
	ErrCustomPayloadTooLarge  = errors.New("store: custom payload too large")
	ErrCustomKindUnsupported  = errors.New("store: custom message kind unsupported")
	ErrCustomPayloadCorrupt   = errors.New("store: custom payload corrupt")
	ErrCustomMediaHashInvalid = errors.New("store: custom media hash invalid")
	ErrCustomCommandInvalid   = errors.New("store: custom command invalid")
	ErrCustomCommandTooLarge  = errors.New("store: custom command too large")
)

// customResponseKinds is the allowed response leaf set: text plus the five media
// leaves v1 stored. Location/contact/reaction wrappers are deliberately absent.
var customResponseKinds = map[string]struct{}{
	"text": {}, "image": {}, "video": {}, "audio": {}, "document": {}, "sticker": {},
}

// customMediaKinds is the allowed .setcmd leaf set (v1 media.type allow-list).
var customMediaKinds = map[string]struct{}{
	"image": {}, "video": {}, "audio": {}, "document": {}, "sticker": {},
}

// ValidCustomResponseKind reports whether kind may be stored as a response.
func ValidCustomResponseKind(kind string) bool {
	_, ok := customResponseKinds[kind]
	return ok
}

// ValidCustomMediaKind reports whether kind may carry a .setcmd mapping.
func ValidCustomMediaKind(kind string) bool {
	_, ok := customMediaKinds[kind]
	return ok
}

// customLeafFieldNames maps a waE2E.Message oneof field name to the v1 kind word.
// Only these six are storable; every other field (wrappers, protocol, unknown
// payloads) makes the blob invalid.
var customLeafFieldNames = map[string]string{
	"conversation":        "text",
	"extendedTextMessage": "text",
	"imageMessage":        "image",
	"videoMessage":        "video",
	"audioMessage":        "audio",
	"documentMessage":     "document",
	"stickerMessage":      "sticker",
}

// CustomProtoKind classifies an already-unwrapped leaf into v1's cht.type word
// ("text"/"image"/"video"/"audio"/"document"/"sticker"). "" when unsupported.
//
// It shares singleLeafKind's rule: a multi-field Message, a wrapper, a
// protocol/unknown field or a MessageContextInfo yields "". It is the kind word
// only; ValidateCustomPayload is the store trust boundary that also rejects
// provenance (quote/mention/expiration/view-once) and gates every write.
func CustomProtoKind(msg *waE2E.Message) string {
	kind, ok := singleLeafKind(msg)
	if !ok {
		return ""
	}
	return kind
}

// singleLeafKind inspects the message's ACTUAL populated oneof field. It returns
// ("", false) unless exactly one field is set and it is one of the six storable
// leaves, so a multi-field Message (text+image+protocol, view-once wrapper, …)
// can never be classified as a leaf.
func singleLeafKind(msg *waE2E.Message) (string, bool) {
	if msg == nil {
		return "", false
	}
	m := msg.ProtoReflect()
	if len(m.GetUnknown()) > 0 {
		return "", false
	}
	fields := m.Descriptor().Fields()
	set := 0
	kind := ""
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !m.Has(fd) {
			continue
		}
		set++
		if set > 1 {
			return "", false
		}
		k, ok := customLeafFieldNames[string(fd.Name())]
		if !ok {
			return "", false
		}
		kind = k
	}
	if set != 1 {
		return "", false
	}
	return kind, true
}

// customLeafContextInfo returns the leaf's ContextInfo, if any.
func customLeafContextInfo(inner *waE2E.Message) *waE2E.ContextInfo {
	switch {
	case inner.GetImageMessage() != nil:
		return inner.GetImageMessage().GetContextInfo()
	case inner.GetVideoMessage() != nil:
		return inner.GetVideoMessage().GetContextInfo()
	case inner.GetAudioMessage() != nil:
		return inner.GetAudioMessage().GetContextInfo()
	case inner.GetDocumentMessage() != nil:
		return inner.GetDocumentMessage().GetContextInfo()
	case inner.GetStickerMessage() != nil:
		return inner.GetStickerMessage().GetContextInfo()
	case inner.GetExtendedTextMessage() != nil:
		return inner.GetExtendedTextMessage().GetContextInfo()
	default:
		return nil
	}
}

// leafHasViewOnceFlag reports whether a media leaf carries its own viewOnce
// flag (ImageMessage/VideoMessage/AudioMessage expose one).
func leafHasViewOnceFlag(inner *waE2E.Message) bool {
	switch {
	case inner.GetImageMessage() != nil:
		return inner.GetImageMessage().GetViewOnce()
	case inner.GetVideoMessage() != nil:
		return inner.GetVideoMessage().GetViewOnce()
	case inner.GetAudioMessage() != nil:
		return inner.GetAudioMessage().GetViewOnce()
	default:
		return false
	}
}

// ValidateCustomPayload proves payload is exactly one storable, provenance-free
// leaf and returns its kind. It is the store's trust boundary: called on every
// write and every read. Rejections never mutate or delete the row.
//
// Refused:
//   - any wrapper (view-once/ephemeral/document-with-caption/edited/device-sent),
//   - protocol/unknown/extra fields or a MessageContextInfo,
//   - a leaf whose ContextInfo carries a quoted message, mentions or expiration,
//   - a media leaf with its own viewOnce flag,
//   - an empty or oversize blob, or a blob that does not unmarshal.
func ValidateCustomPayload(payload []byte) (string, error) {
	if len(payload) == 0 || len(payload) > MaxCustomResponseBytes {
		return "", ErrCustomPayloadTooLarge
	}
	msg := &waE2E.Message{}
	if err := proto.Unmarshal(payload, msg); err != nil {
		return "", fmt.Errorf("%w: %w", ErrCustomPayloadCorrupt, err)
	}
	kind, ok := singleLeafKind(msg)
	if !ok {
		return "", fmt.Errorf("%w: not exactly one supported leaf", ErrCustomPayloadCorrupt)
	}
	if msg.GetMessageContextInfo() != nil {
		return "", fmt.Errorf("%w: message context present", ErrCustomPayloadCorrupt)
	}
	if leafHasViewOnceFlag(msg) {
		return "", fmt.Errorf("%w: view-once leaf", ErrCustomPayloadCorrupt)
	}
	if ci := customLeafContextInfo(msg); ci != nil {
		if ci.GetQuotedMessage() != nil {
			return "", fmt.Errorf("%w: quoted context", ErrCustomPayloadCorrupt)
		}
		if len(ci.GetMentionedJID()) > 0 {
			return "", fmt.Errorf("%w: mentions", ErrCustomPayloadCorrupt)
		}
		if ci.GetExpiration() > 0 {
			return "", fmt.Errorf("%w: ephemeral expiration", ErrCustomPayloadCorrupt)
		}
	}
	return kind, nil
}

// DecodeCustomPayload unmarshals a stored response proto and re-validates it,
// returning the proto plus its kind. A malformed/unsafe blob is an error and the
// row is left untouched (never a silent reset).
func DecodeCustomPayload(payload []byte) (*waE2E.Message, string, error) {
	kind, err := ValidateCustomPayload(payload)
	if err != nil {
		return nil, "", err
	}
	msg := &waE2E.Message{}
	if err := proto.Unmarshal(payload, msg); err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrCustomPayloadCorrupt, err)
	}
	return msg, kind, nil
}

// NormalizeCustomTrigger is v1's response key normalization
// (interactive.js:939 / owner.js:1824: `args.toLowerCase().replace(/ /g, "")`):
// lowercase and ASCII spaces removed, nothing else.
func NormalizeCustomTrigger(raw string) string {
	return strings.ReplaceAll(strings.ToLower(raw), " ", "")
}

// NormalizeCustomMediaHash turns a proto FileSHA256 into v1's base64 map key,
// refusing anything that is not exactly one 32-byte digest. A missing/short
// hash must fail here, never be faked from media content or a phone/LID.
func NormalizeCustomMediaHash(raw []byte) (string, error) {
	if len(raw) != customMediaHashBytes {
		return "", fmt.Errorf("%w: got %d bytes, want %d", ErrCustomMediaHashInvalid, len(raw), customMediaHashBytes)
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// decodeCustomMediaHash validates a stored/looked-up key: it must be the
// CANONICAL base64 of exactly one 32-byte digest. Overlong/non-canonical input
// (extra padding, whitespace, a different encoding) is rejected before decoding.
func decodeCustomMediaHash(hash string) ([]byte, error) {
	if len(hash) != base64.StdEncoding.EncodedLen(customMediaHashBytes) {
		return nil, ErrCustomMediaHashInvalid
	}
	raw, err := base64.StdEncoding.DecodeString(hash)
	if err != nil || len(raw) != customMediaHashBytes {
		return nil, ErrCustomMediaHashInvalid
	}
	if base64.StdEncoding.EncodeToString(raw) != hash {
		return nil, ErrCustomMediaHashInvalid // non-canonical encoding
	}
	return raw, nil
}

// CustomResponse is one custom_responses row.
type CustomResponse struct {
	ChatJID    string
	TriggerKey string
	LeafKind   string
	Payload    []byte
	CreatedAt  int64
	UpdatedAt  int64
}

// CustomMediaCommand is one custom_media_cmds row.
type CustomMediaCommand struct {
	ChatJID   string
	MediaHash string
	Command   string
	Args      string
	CreatedAt int64
	UpdatedAt int64
}

// PutCustomResponse upserts one chat-scoped response. The proto is validated
// (single leaf, no provenance) and its kind must MATCH leafKind before anything
// is written; the per-chat cap is enforced in the same transaction as the
// insert so concurrent writes cannot exceed it. Replacing an existing key
// preserves created_at and never trips the cap.
func (db *DB) PutCustomResponse(ctx context.Context, chatJID, triggerKey, leafKind string, payload []byte) (CustomResponse, error) {
	rec := CustomResponse{ChatJID: strings.TrimSpace(chatJID), TriggerKey: triggerKey, LeafKind: leafKind, Payload: payload}
	if rec.ChatJID == "" {
		return CustomResponse{}, ErrInvalidOwner
	}
	if triggerKey == "" || len(triggerKey) > MaxCustomTriggerBytes || NormalizeCustomTrigger(triggerKey) != triggerKey {
		return CustomResponse{}, ErrCustomTriggerInvalid
	}
	if !ValidCustomResponseKind(leafKind) {
		return CustomResponse{}, ErrCustomKindUnsupported
	}
	if len(payload) == 0 || len(payload) > MaxCustomResponseBytes {
		return CustomResponse{}, ErrCustomPayloadTooLarge
	}
	decodedKind, err := ValidateCustomPayload(payload)
	if err != nil {
		return CustomResponse{}, err
	}
	if decodedKind != leafKind {
		return CustomResponse{}, fmt.Errorf("%w: leaf_kind %q != decoded %q", ErrCustomKindUnsupported, leafKind, decodedKind)
	}
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		var created int64
		err := tx.QueryRowContext(ctx,
			`SELECT created_at FROM custom_responses WHERE chat_jid = ? AND trig_key = ?`,
			rec.ChatJID, rec.TriggerKey).Scan(&created)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			var n int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM custom_responses WHERE chat_jid = ?`, rec.ChatJID).Scan(&n); err != nil {
				return fmt.Errorf("store: count custom responses: %w", err)
			}
			if n >= MaxCustomResponsesPerChat {
				return ErrCustomCapReached
			}
			rec.CreatedAt = nowMillis()
		case err != nil:
			return fmt.Errorf("store: lookup custom response: %w", err)
		default:
			rec.CreatedAt = created
		}
		rec.UpdatedAt = nowMillis()
		if _, err := tx.ExecContext(ctx, `INSERT INTO custom_responses
			(chat_jid, trig_key, leaf_kind, payload, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(chat_jid, trig_key) DO UPDATE SET
				leaf_kind = excluded.leaf_kind,
				payload = excluded.payload,
				updated_at = excluded.updated_at`,
			rec.ChatJID, rec.TriggerKey, rec.LeafKind, rec.Payload, rec.CreatedAt, rec.UpdatedAt); err != nil {
			return fmt.Errorf("store: upsert custom response: %w", err)
		}
		return nil
	})
	if err != nil {
		return CustomResponse{}, err
	}
	return rec, nil
}

// GetCustomResponse returns one chat-scoped row, or ErrNotFound.
func (db *DB) GetCustomResponse(ctx context.Context, chatJID, triggerKey string) (CustomResponse, error) {
	var rec CustomResponse
	err := db.QueryRowContext(ctx, `SELECT chat_jid, trig_key, leaf_kind, payload, created_at, updated_at
		FROM custom_responses WHERE chat_jid = ? AND trig_key = ?`, chatJID, triggerKey).
		Scan(&rec.ChatJID, &rec.TriggerKey, &rec.LeafKind, &rec.Payload, &rec.CreatedAt, &rec.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return CustomResponse{}, ErrNotFound
	}
	if err != nil {
		return CustomResponse{}, fmt.Errorf("store: get custom response: %w", err)
	}
	return rec, nil
}

// TryCustomResponse is the runtime retrieval seam: it normalizes rawText the way
// v1 did, looks the key up in THAT chat only, and returns the validated proto.
// found=false means "no mapping"; a corrupt/unsafe stored blob returns an error
// and the row is left in place.
func (db *DB) TryCustomResponse(ctx context.Context, chatJID, rawText string) (*waE2E.Message, bool, error) {
	key := NormalizeCustomTrigger(rawText)
	if key == "" || len(key) > MaxCustomTriggerBytes {
		return nil, false, nil
	}
	rec, err := db.GetCustomResponse(ctx, chatJID, key)
	if errors.Is(err, ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	msg, kind, err := DecodeCustomPayload(rec.Payload)
	if err != nil {
		return nil, false, err
	}
	if kind != rec.LeafKind {
		return nil, false, fmt.Errorf("%w: stored leaf_kind %q != decoded %q", ErrCustomPayloadCorrupt, rec.LeafKind, kind)
	}
	return msg, true, nil
}

// ListCustomResponseKeys returns the chat's trigger keys, sorted, keys only —
// the payload is never read out for a list surface (no private-message leak).
func (db *DB) ListCustomResponseKeys(ctx context.Context, chatJID string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT trig_key FROM custom_responses
		WHERE chat_jid = ? ORDER BY trig_key ASC LIMIT ?`, chatJID, MaxCustomResponsesPerChat)
	if err != nil {
		return nil, fmt.Errorf("store: list custom responses: %w", err)
	}
	defer rows.Close()
	out := make([]string, 0, MaxCustomResponsesPerChat)
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("store: scan custom response: %w", err)
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

// DeleteCustomResponse removes one chat-scoped row, or ErrNotFound.
func (db *DB) DeleteCustomResponse(ctx context.Context, chatJID, triggerKey string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM custom_responses WHERE chat_jid = ? AND trig_key = ?`, chatJID, triggerKey)
		if err != nil {
			return fmt.Errorf("store: delete custom response: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: delete custom response rows: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// PutCustomMediaCommand upserts one chat-scoped media→command mapping. command
// must be a single non-empty word and command+args fit MaxCustomCommandBytes.
func (db *DB) PutCustomMediaCommand(ctx context.Context, chatJID, mediaHash, command, args string) (CustomMediaCommand, error) {
	rec := CustomMediaCommand{
		ChatJID:   strings.TrimSpace(chatJID),
		MediaHash: mediaHash,
		Command:   strings.ToLower(strings.TrimSpace(command)),
		Args:      args,
	}
	if rec.ChatJID == "" {
		return CustomMediaCommand{}, ErrInvalidOwner
	}
	if _, err := decodeCustomMediaHash(mediaHash); err != nil {
		return CustomMediaCommand{}, err
	}
	if rec.Command == "" || strings.ContainsAny(rec.Command, " \t\r\n") {
		return CustomMediaCommand{}, ErrCustomCommandInvalid
	}
	if len(rec.Command)+len(rec.Args) > MaxCustomCommandBytes {
		return CustomMediaCommand{}, ErrCustomCommandTooLarge
	}
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		var created int64
		err := tx.QueryRowContext(ctx,
			`SELECT created_at FROM custom_media_cmds WHERE chat_jid = ? AND media_hash = ?`,
			rec.ChatJID, rec.MediaHash).Scan(&created)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			var n int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM custom_media_cmds WHERE chat_jid = ?`, rec.ChatJID).Scan(&n); err != nil {
				return fmt.Errorf("store: count custom media cmds: %w", err)
			}
			if n >= MaxCustomMediaCmdsPerChat {
				return ErrCustomCapReached
			}
			rec.CreatedAt = nowMillis()
		case err != nil:
			return fmt.Errorf("store: lookup custom media cmd: %w", err)
		default:
			rec.CreatedAt = created
		}
		rec.UpdatedAt = nowMillis()
		if _, err := tx.ExecContext(ctx, `INSERT INTO custom_media_cmds
			(chat_jid, media_hash, command, args, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(chat_jid, media_hash) DO UPDATE SET
				command = excluded.command,
				args = excluded.args,
				updated_at = excluded.updated_at`,
			rec.ChatJID, rec.MediaHash, rec.Command, rec.Args, rec.CreatedAt, rec.UpdatedAt); err != nil {
			return fmt.Errorf("store: upsert custom media cmd: %w", err)
		}
		return nil
	})
	if err != nil {
		return CustomMediaCommand{}, err
	}
	return rec, nil
}

// GetCustomMediaCommand returns one chat-scoped mapping, or ErrNotFound.
func (db *DB) GetCustomMediaCommand(ctx context.Context, chatJID, mediaHash string) (CustomMediaCommand, error) {
	if _, err := decodeCustomMediaHash(mediaHash); err != nil {
		return CustomMediaCommand{}, err
	}
	var rec CustomMediaCommand
	err := db.QueryRowContext(ctx, `SELECT chat_jid, media_hash, command, args, created_at, updated_at
		FROM custom_media_cmds WHERE chat_jid = ? AND media_hash = ?`, chatJID, mediaHash).
		Scan(&rec.ChatJID, &rec.MediaHash, &rec.Command, &rec.Args, &rec.CreatedAt, &rec.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return CustomMediaCommand{}, ErrNotFound
	}
	if err != nil {
		return CustomMediaCommand{}, fmt.Errorf("store: get custom media cmd: %w", err)
	}
	return rec, nil
}

// TryCustomMediaCommand is the runtime retrieval seam for media: it normalizes
// the leaf's FileSHA256 and returns the chat's mapping. A missing hash or a
// missing mapping is found=false with no error.
func (db *DB) TryCustomMediaCommand(ctx context.Context, chatJID string, sha256 []byte) (CustomMediaCommand, bool, error) {
	hash, err := NormalizeCustomMediaHash(sha256)
	if err != nil {
		return CustomMediaCommand{}, false, nil
	}
	rec, err := db.GetCustomMediaCommand(ctx, chatJID, hash)
	if errors.Is(err, ErrNotFound) {
		return CustomMediaCommand{}, false, nil
	}
	if err != nil {
		return CustomMediaCommand{}, false, err
	}
	return rec, true, nil
}

// DeleteCustomMediaCommand removes one chat-scoped mapping, or ErrNotFound.
func (db *DB) DeleteCustomMediaCommand(ctx context.Context, chatJID, mediaHash string) error {
	if _, err := decodeCustomMediaHash(mediaHash); err != nil {
		return err
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM custom_media_cmds WHERE chat_jid = ? AND media_hash = ?`, chatJID, mediaHash)
		if err != nil {
			return fmt.Errorf("store: delete custom media cmd: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: delete custom media cmd rows: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// DeleteChatCustom purges every custom row for one chat. The parent calls it
// when a group is disabled or the bot leaves; it never touches other chats.
func (db *DB) DeleteChatCustom(ctx context.Context, chatJID string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM custom_responses WHERE chat_jid = ?`, chatJID); err != nil {
			return fmt.Errorf("store: purge custom responses: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM custom_media_cmds WHERE chat_jid = ?`, chatJID); err != nil {
			return fmt.Errorf("store: purge custom media cmds: %w", err)
		}
		return nil
	})
}
