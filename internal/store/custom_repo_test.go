// custom_repo_test.go — per-chat isolation, hash/trigger normalization, bounded
// caps, strict single-leaf validation (multi-field/wrapper/provenance refusal)
// and corrupt-blob honesty for the custom response/command repository.
//
// The tables are provisioned by store.Open's versioned migration (v5), which
// applies the exact CustomSchemaSQL string shipped by the parent. No lazy
// CREATE runs in production helpers, and tests must not apply it twice.
package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// openCustomDB opens a temp DB whose v5 migration already created the custom tables.
func openCustomDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(context.Background(), Options{AppDataPath: filepath.Join(t.TempDir(), "custom.sqlite")})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func mustTextPayload(t *testing.T, text string) []byte {
	t.Helper()
	b, err := proto.Marshal(&waE2E.Message{Conversation: proto.String(text)})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func mustMarshalMsg(t *testing.T, msg *waE2E.Message) []byte {
	t.Helper()
	b, err := proto.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

// TestCustomResponseSameChatOnly proves a response stored in one chat never
// resolves in another (the deliberate privacy improvement over v1's global map).
func TestCustomResponseSameChatOnly(t *testing.T) {
	db := openCustomDB(t)
	ctx := context.Background()
	if _, err := db.PutCustomResponse(ctx, "chatA@g.us", "halo", "text", mustTextPayload(t, "hai")); err != nil {
		t.Fatalf("put: %v", err)
	}
	msg, found, err := db.TryCustomResponse(ctx, "chatA@g.us", "HALO")
	if err != nil || !found {
		t.Fatalf("same chat: found=%v err=%v", found, err)
	}
	if msg.GetConversation() != "hai" {
		t.Fatalf("payload = %q", msg.GetConversation())
	}
	if _, found, err := db.TryCustomResponse(ctx, "chatB@g.us", "halo"); err != nil || found {
		t.Fatalf("other chat: found=%v err=%v, want not found", found, err)
	}
}

// TestCustomTriggerNormalizationWindowsOnlySpace proves the v1 key rule: lower
// case and ASCII spaces removed, nothing else (a tab stays a distinct key).
func TestCustomTriggerNormalization(t *testing.T) {
	if got := NormalizeCustomTrigger("Halo Semua"); got != "halosemua" {
		t.Fatalf("normalize = %q", got)
	}
	if NormalizeCustomTrigger("a\tb") == NormalizeCustomTrigger("ab") {
		t.Fatalf("tab must not be stripped")
	}
	db := openCustomDB(t)
	ctx := context.Background()
	if _, err := db.PutCustomResponse(ctx, "c", "halo semua", "text", mustTextPayload(t, "x")); err == nil {
		t.Fatalf("a non-normalized trigger must be refused")
	}
}

// TestCustomMediaHashCanonical proves a nil/short hash is refused, a real 32-byte
// digest is stored as canonical base64, and a non-canonical/overlong key is
// rejected before base64 decoding.
func TestCustomMediaHashCanonical(t *testing.T) {
	db := openCustomDB(t)
	ctx := context.Background()
	if _, _, err := db.TryCustomMediaCommand(ctx, "chatA@lid", nil); err != nil {
		t.Fatalf("nil hash: unexpected err %v", err)
	}
	if _, err := db.PutCustomMediaCommand(ctx, "chatA@lid", "", "menu", ""); !errors.Is(err, ErrCustomMediaHashInvalid) {
		t.Fatalf("empty hash err = %v, want invalid", err)
	}
	digest := make([]byte, 32)
	for i := range digest {
		digest[i] = byte(i + 1)
	}
	canonical := base64.StdEncoding.EncodeToString(digest)
	rec, err := db.PutCustomMediaCommand(ctx, "chatA@lid", canonical, "sticker", "brat")
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	got, found, err := db.TryCustomMediaCommand(ctx, "chatA@lid", digest)
	if err != nil || !found {
		t.Fatalf("lookup: found=%v err=%v", found, err)
	}
	if got.MediaHash != rec.MediaHash || strings.Contains(got.MediaHash, "628") {
		t.Fatalf("stored key = %q, want the base64 digest only", got.MediaHash)
	}
	// Overlong / non-canonical inputs are rejected before decode.
	for _, bad := range []string{canonical + "AAAA", canonical + "=", " " + canonical, strings.ToLower(canonical)} {
		if _, err := db.GetCustomMediaCommand(ctx, "chatA@lid", bad); !errors.Is(err, ErrCustomMediaHashInvalid) {
			t.Fatalf("non-canonical %q err = %v, want invalid", bad, err)
		}
	}
}

// TestCustomResponseCapReached proves the per-chat cap is enforced in-tx and
// that replacing an existing key does not trip it.
func TestCustomResponseCapReached(t *testing.T) {
	db := openCustomDB(t)
	ctx := context.Background()
	body := mustTextPayload(t, "x")
	for i := 0; i < MaxCustomResponsesPerChat; i++ {
		if _, err := db.PutCustomResponse(ctx, "full@g.us", "k"+strconv.Itoa(i), "text", body); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}
	if _, err := db.PutCustomResponse(ctx, "full@g.us", "overflow", "text", body); !errors.Is(err, ErrCustomCapReached) {
		t.Fatalf("overflow err = %v, want cap", err)
	}
	// Updating an existing key is allowed at the cap.
	if _, err := db.PutCustomResponse(ctx, "full@g.us", "k0", "text", mustTextPayload(t, "y")); err != nil {
		t.Fatalf("replace at cap: %v", err)
	}
}

// TestCustomMediaCmdCap256 proves the 256-per-chat media cap in one transaction.
func TestCustomMediaCmdCap256(t *testing.T) {
	db := openCustomDB(t)
	ctx := context.Background()
	if MaxCustomMediaCmdsPerChat != 256 {
		t.Fatalf("cap = %d, want 256", MaxCustomMediaCmdsPerChat)
	}
	for i := 0; i < MaxCustomMediaCmdsPerChat; i++ {
		d := make([]byte, 32)
		d[0], d[1] = byte(i>>8), byte(i)
		if _, err := db.PutCustomMediaCommand(ctx, "m@g.us", base64.StdEncoding.EncodeToString(d), "menu", ""); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}
	d := make([]byte, 32)
	d[0], d[1] = 0xff, 0xff
	if _, err := db.PutCustomMediaCommand(ctx, "m@g.us", base64.StdEncoding.EncodeToString(d), "menu", ""); !errors.Is(err, ErrCustomCapReached) {
		t.Fatalf("overflow err = %v, want cap", err)
	}
}

// TestCustomPayloadRejectsMultiFieldAndProvenance proves the store trust
// boundary refuses multi-field protos, wrappers, protocol payloads, message
// context, and leaves carrying quote/mention/expiration/view-once provenance.
func TestCustomPayloadRejectsMultiFieldAndProvenance(t *testing.T) {
	unknown := &waE2E.Message{Conversation: proto.String("unknown")}
	unknown.ProtoReflect().SetUnknown([]byte{0xA0, 0x06, 0x01})
	digest := make([]byte, 32)
	cases := []struct {
		name string
		msg  *waE2E.Message
	}{
		{"text+image", &waE2E.Message{
			Conversation: proto.String("hi"),
			ImageMessage: &waE2E.ImageMessage{FileSHA256: digest},
		}},
		{"image+protocol", &waE2E.Message{
			ImageMessage:    &waE2E.ImageMessage{FileSHA256: digest},
			ProtocolMessage: &waE2E.ProtocolMessage{},
		}},
		{"view-once wrapper", &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{FileSHA256: digest}},
		}}},
		{"ephemeral wrapper", &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{Conversation: proto.String("x")},
		}}},
		{"message context", &waE2E.Message{
			Conversation:       proto.String("x"),
			MessageContextInfo: &waE2E.MessageContextInfo{},
		}},
		{"leaf view-once flag", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			FileSHA256: digest, ViewOnce: proto.Bool(true),
		}}},
		{"quoted context", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			FileSHA256: digest,
			ContextInfo: &waE2E.ContextInfo{
				StanzaID:      proto.String("other"),
				QuotedMessage: &waE2E.Message{Conversation: proto.String("secret")},
			},
		}}},
		{"mentioned context", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String("hi"),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"628111111111@s.whatsapp.net"}},
		}}},
		{"expiration context", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			FileSHA256:  digest,
			ContextInfo: &waE2E.ContextInfo{Expiration: proto.Uint32(86400)},
		}}},
		{"contact leaf", &waE2E.Message{ContactMessage: &waE2E.ContactMessage{DisplayName: proto.String("x")}}},
		{"unknown field", unknown},
	}
	for _, tc := range cases {
		if _, err := ValidateCustomPayload(mustMarshalMsg(t, tc.msg)); err == nil {
			t.Fatalf("%s: must be refused", tc.name)
		}
	}
	// The plain single leaves stay accepted.
	for _, ok := range []*waE2E.Message{
		{Conversation: proto.String("hi")},
		{ImageMessage: &waE2E.ImageMessage{FileSHA256: digest}},
		{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("hi")}},
	} {
		if _, err := ValidateCustomPayload(mustMarshalMsg(t, ok)); err != nil {
			t.Fatalf("valid leaf refused: %v", err)
		}
	}
}

// TestCustomPayloadKindMustMatch proves a leaf_kind that disagrees with the
// decoded payload is refused at write and at read.
func TestCustomPayloadKindMustMatch(t *testing.T) {
	db := openCustomDB(t)
	ctx := context.Background()
	img := mustMarshalMsg(t, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{FileSHA256: make([]byte, 32)}})
	if _, err := db.PutCustomResponse(ctx, "c", "k", "text", img); !errors.Is(err, ErrCustomKindUnsupported) {
		t.Fatalf("mismatched write err = %v, want kind mismatch", err)
	}
	// Plant a row whose stored kind lies about its payload.
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO custom_responses (chat_jid, trig_key, leaf_kind, payload, created_at, updated_at)
			VALUES ('c', 'lie', 'text', ?, 0, 0)`, img)
		return err
	}); err != nil {
		t.Fatalf("plant: %v", err)
	}
	if _, _, err := db.TryCustomResponse(ctx, "c", "lie"); !errors.Is(err, ErrCustomPayloadCorrupt) {
		t.Fatalf("mismatched read err = %v, want corrupt", err)
	}
}

// TestCustomPayloadBounds proves oversize blobs are refused before validation.
func TestCustomPayloadBounds(t *testing.T) {
	db := openCustomDB(t)
	ctx := context.Background()
	if _, err := db.PutCustomResponse(ctx, "c", "big", "text", make([]byte, MaxCustomResponseBytes+1)); !errors.Is(err, ErrCustomPayloadTooLarge) {
		t.Fatalf("oversize err = %v, want too large", err)
	}
	if _, err := ValidateCustomPayload(nil); !errors.Is(err, ErrCustomPayloadTooLarge) {
		t.Fatalf("empty err = %v, want too large", err)
	}
}

// TestCustomCorruptBlobErrorsNotReset proves a malformed stored blob is reported
// and left in place — never silently deleted or reset to a default.
func TestCustomCorruptBlobErrorsNotReset(t *testing.T) {
	db := openCustomDB(t)
	ctx := context.Background()
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO custom_responses (chat_jid, trig_key, leaf_kind, payload, created_at, updated_at)
			VALUES ('c', 'bad', 'text', ?, 0, 0)`, []byte{0xff, 0xff, 0xff})
		return err
	}); err != nil {
		t.Fatalf("plant corrupt: %v", err)
	}
	if _, _, err := db.TryCustomResponse(ctx, "c", "bad"); !errors.Is(err, ErrCustomPayloadCorrupt) {
		t.Fatalf("corrupt lookup err = %v, want corrupt", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM custom_responses WHERE chat_jid='c' AND trig_key='bad'`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("corrupt row vanished: n=%d", n)
	}
}

// TestCustomCanceledContextWritesNothing proves a canceled context writes no row.
func TestCustomCanceledContextWritesNothing(t *testing.T) {
	db := openCustomDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := db.PutCustomResponse(ctx, "c", "k", "text", mustTextPayload(t, "x")); err == nil {
		t.Fatalf("canceled write must fail")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM custom_responses`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("canceled write stored %d rows", n)
	}
}

// TestCustomDeleteScoped proves per-chat delete for both custom tables.
func TestCustomDeleteScoped(t *testing.T) {
	db := openCustomDB(t)
	ctx := context.Background()
	body := mustTextPayload(t, "x")
	digest := make([]byte, 32)
	hash := base64.StdEncoding.EncodeToString(digest)
	if _, err := db.PutCustomResponse(ctx, "a@g.us", "k", "text", body); err != nil {
		t.Fatalf("put resp: %v", err)
	}
	if _, err := db.PutCustomMediaCommand(ctx, "a@g.us", hash, "menu", ""); err != nil {
		t.Fatalf("put cmd: %v", err)
	}
	if err := db.DeleteCustomResponse(ctx, "a@g.us", "k"); err != nil {
		t.Fatalf("delete resp: %v", err)
	}
	if err := db.DeleteCustomResponse(ctx, "a@g.us", "k"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("re-delete err = %v, want not found", err)
	}
	if err := db.DeleteCustomMediaCommand(ctx, "a@g.us", hash); err != nil {
		t.Fatalf("delete cmd: %v", err)
	}
	if err := db.DeleteCustomMediaCommand(ctx, "a@g.us", hash); !errors.Is(err, ErrNotFound) {
		t.Fatalf("re-delete cmd err = %v, want not found", err)
	}
	keys, err := db.ListCustomResponseKeys(ctx, "a@g.us")
	if err != nil || len(keys) != 0 {
		t.Fatalf("keys after delete = %v err=%v", keys, err)
	}
	if _, found, err := db.TryCustomMediaCommand(ctx, "a@g.us", digest); err != nil || found {
		t.Fatalf("media after delete: found=%v err=%v", found, err)
	}
}
