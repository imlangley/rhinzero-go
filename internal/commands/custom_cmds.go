// custom_cmds.go — the owner custom-response and media-command families
// (v1 helpers/Events/owner.js:1814-1966 addrespon/setresponse/setrespon/
// adresponse, delrespon/delresponse, listrespon/listresponse, setcmd, delcmd).
//
// v1 persisted both maps (toolkit/set/global.js:270-271 `setCmd.json`/
// `response.json`, flushed by toolkit/detector.js saveData) but as ONE global
// object shared by every chat, so a mapping captured in one chat replayed in
// every other chat. v2 keeps persistence and scopes it: rows are keyed
// (chat_jid, key) in SQL (store/custom_repo.go), which owns caps, hash/trigger
// normalization and the strict single-leaf payload validation.
//
// Every route here is OwnerOnly. Capture requires a QUOTED target (v1
// `isQuoted` on addrespon and the `media` gate on setcmd) — the invocation's own
// caption text is never captured by accident. Only a text or the five media
// leaves are storable; wrappers (view-once/ephemeral/document-with-caption),
// foreign quoted/mention provenance and multi-field protos are refused by the
// store trust boundary. A retrieval surfaces only the stored payload to the
// same chat; .listrespon lists keys only.
//
// Wiring: RegisterCustomCommands is the single entry point. This file does NOT
// register itself in builtin.go/RegisterAll — the parent threads it after
// handoff, so it never fights another writer for the registration line. The
// runtime calls TryCustom only for a frame with no command, and re-dispatches a
// mapped command through the normal Dispatcher (auth/rate/reserve on the ACTUAL
// command — owner privilege is never borrowed by the replay).
package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// CustomCommandKind classifies what a runtime TryCustom hit wants the parent to
// do next.
type CustomCommandKind uint8

const (
	// CustomNone means no custom mapping matched.
	CustomNone CustomCommandKind = iota
	// CustomResponse means Reply carries a message proto to send verbatim.
	CustomResponse
	// CustomMediaCommand means Command/Args must be re-dispatched normally.
	CustomMediaCommand
)

// CustomHit is the runtime resolution result.
type CustomHit struct {
	Kind    CustomCommandKind
	Reply   *waE2E.Message
	Command string
	Args    string
}

// RegisterCustomCommands registers the owner custom-response + media-command
// family. deps.DB is required; deps.Router is read at call time (the boot shell
// assigns it right after Freeze), so a nil router at registration is fine.
func RegisterCustomCommands(reg *dispatch.Registry, deps *Deps) error {
	if deps == nil || deps.DB == nil {
		return errors.New("commands: custom commands need a store")
	}
	c := &customCommands{deps: deps}
	specs := []dispatch.RouteSpec{
		{Name: "setrespon", Aliases: []string{"addrespon", "setresponse", "adresponse"}, Category: "owner", OwnerOnly: true,
			Description: "Simpan balasan otomatis", Handler: c.setResponseCmd()},
		{Name: "delrespon", Aliases: []string{"delresponse"}, Category: "owner", OwnerOnly: true,
			Description: "Hapus balasan otomatis", Handler: c.delResponseCmd()},
		{Name: "listrespon", Aliases: []string{"listresponse"}, Category: "owner", OwnerOnly: true,
			Description: "Daftar balasan otomatis", Handler: c.listResponseCmd()},
		{Name: "setcmd", Category: "owner", OwnerOnly: true,
			Description: "Jadikan media sebagai pintasan perintah", Handler: c.setCmdCmd()},
		{Name: "delcmd", Category: "owner", OwnerOnly: true,
			Description: "Hapus pintasan media", Handler: c.delCmdCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// customCommands is the handler set.
type customCommands struct {
	deps *Deps
}

// replyCustom sends one plain-text reply. A nil reply surface is a no-op here;
// handlers that can ONLY reply guard it up front as a UsageError.
func replyCustom(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	if cc == nil || cc.Reply == nil {
		return nil
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text)
}

// canReply reports whether the invocation has a reply surface at all.
func canReply(cc *dispatch.CommandContext) bool { return cc != nil && cc.Reply != nil }

// ── capture: quoted target only ────────────────────────────────────────────

// customQuotedLeaf unwraps the QUOTED message and returns its validated kind
// plus a context-free clone. Capture always requires a quote (v1 `isQuoted` /
// the media gate), so the invocation's own text is never captured.
//
// Refused here (before the store sees it): no quote, a wrapper on the quoted
// payload (view-once/ephemeral/document-with-caption/edited/device-sent), a
// multi-field or unsupported leaf, and any foreign quote/mention provenance.
func customQuotedLeaf(env ingest.Envelope) (string, *waE2E.Message, error) {
	if env.Quoted == nil || env.Quoted.RawQuoted == nil {
		return "", nil, &dispatch.UsageError{Message: "balas dulu pesan yang mau dipakai, baru ketik perintahnya ya."}
	}
	inner, wrapperKind := ingest.UnwrapMessage(env.Quoted.RawQuoted)
	if wrapperKind != "" || inner == nil {
		return "", nil, &dispatch.UsageError{Message: "pesan sekali lihat atau sementara ga bisa disimpan jadi respon ya."}
	}
	// Bound the payload with proto.Size BEFORE any marshal/clone copy: an
	// oversize quoted media must never be serialized into RAM just to be
	// rejected afterwards.
	if size := proto.Size(inner); size > store.MaxCustomResponseBytes {
		return "", nil, customPayloadUsage(store.ErrCustomPayloadTooLarge, size)
	}
	// The store owns the authoritative validation; run it on the exact bytes we
	// would persist so the reported kind can never disagree with the row.
	raw, err := proto.Marshal(inner)
	if err != nil {
		return "", nil, fmt.Errorf("custom: marshal quoted leaf: %w", err)
	}
	kind, err := store.ValidateCustomPayload(raw)
	if err != nil {
		return "", nil, customPayloadUsage(err, len(raw))
	}
	return kind, customCloneLeaf(inner, kind), nil
}

// customPayloadUsage maps a store validation error onto the honest user hint.
func customPayloadUsage(err error, size int) error {
	switch {
	case errors.Is(err, store.ErrCustomPayloadTooLarge):
		return &dispatch.UsageError{Message: "pesannya kosong atau terlalu besar. coba balas pesan yang lebih ringkas ya."}
	case errors.Is(err, store.ErrCustomKindUnsupported), errors.Is(err, store.ErrCustomPayloadCorrupt):
		return &dispatch.UsageError{Message: "pesan itu ga bisa disimpan ya. harus teks, image, video, audio, dokumen, atau stiker tanpa quote/mention."}
	default:
		return err
	}
}

// customCloneLeaf deep-copies the leaf and strips its ContextInfo so the stored
// snapshot can never carry foreign quote/mention provenance to a later replay.
func customCloneLeaf(inner *waE2E.Message, kind string) *waE2E.Message {
	clone := proto.Clone(inner).(*waE2E.Message)
	switch kind {
	case "image":
		if m := clone.GetImageMessage(); m != nil {
			m.ContextInfo = nil
		}
	case "video":
		if m := clone.GetVideoMessage(); m != nil {
			m.ContextInfo = nil
		}
	case "audio":
		if m := clone.GetAudioMessage(); m != nil {
			m.ContextInfo = nil
		}
	case "document":
		if m := clone.GetDocumentMessage(); m != nil {
			m.ContextInfo = nil
		}
	case "sticker":
		if m := clone.GetStickerMessage(); m != nil {
			m.ContextInfo = nil
		}
	default:
		if m := clone.GetExtendedTextMessage(); m != nil {
			m.ContextInfo = nil
		}
	}
	return clone
}

// customMediaHashOf returns the leaf's FileSHA256 bytes (never a derived hash).
func customMediaHashOf(inner *waE2E.Message) []byte {
	switch {
	case inner.GetImageMessage() != nil:
		return inner.GetImageMessage().GetFileSHA256()
	case inner.GetVideoMessage() != nil:
		return inner.GetVideoMessage().GetFileSHA256()
	case inner.GetAudioMessage() != nil:
		return inner.GetAudioMessage().GetFileSHA256()
	case inner.GetDocumentMessage() != nil:
		return inner.GetDocumentMessage().GetFileSHA256()
	case inner.GetStickerMessage() != nil:
		return inner.GetStickerMessage().GetFileSHA256()
	default:
		return nil
	}
}

// ── runtime handoff seams ──────────────────────────────────────────────────

// EnvelopeCustomMediaHash returns the CURRENT attached media leaf's FileSHA256
// for the runtime mapping lookup. It deliberately ignores any quoted payload: a
// random quote on an unrelated command must never become a mapped action, and
// the runtime only consults this for a frame with no command. found=false when
// the frame carries no current media or is view-once/ephemeral.
func EnvelopeCustomMediaHash(env ingest.Envelope) ([]byte, bool) {
	if env.IsViewOnce || env.EphemeralExpiration > 0 || env.Raw == nil {
		return nil, false
	}
	// env.Raw is already the ingest-unwrapped current leaf; re-unwrapping is a
	// no-op on a leaf and a defensive reject if a wrapper slipped through.
	inner, wrapper := ingest.UnwrapMessage(env.Raw)
	if wrapper != "" || inner == nil {
		return nil, false
	}
	if h := customMediaHashOf(inner); len(h) > 0 {
		return h, true
	}
	return nil, false
}

// CustomCommandCaptureHash mirrors v1 getMediaType() for the .delcmd handler:
// the quoted media when the reply carries one, else the attached media. It is
// the COMMAND capture path only — the runtime lookup never uses a quote.
func CustomCommandCaptureHash(env ingest.Envelope) ([]byte, bool) {
	if env.Quoted != nil && env.Quoted.RawQuoted != nil {
		if inner, wrapper := ingest.UnwrapMessage(env.Quoted.RawQuoted); wrapper == "" && inner != nil {
			if h := customMediaHashOf(inner); len(h) > 0 {
				return h, true
			}
		}
		return nil, false
	}
	if env.IsViewOnce || env.EphemeralExpiration > 0 || env.Raw == nil {
		return nil, false
	}
	if inner, wrapper := ingest.UnwrapMessage(env.Raw); wrapper == "" && inner != nil {
		if h := customMediaHashOf(inner); len(h) > 0 {
			return h, true
		}
	}
	return nil, false
}

// TryCustom is the runtime entry: given a normalized command-less envelope it
// resolves, in that chat only, a media→command mapping or a text response. A
// media frame with no mapping FALLS THROUGH to the text-response lookup (its
// caption can still be a stored trigger). A mapped command must be re-dispatched
// through the normal Dispatcher by the caller. Payload errors are returned
// (never swallowed) so a corrupt row is visible.
func TryCustom(ctx context.Context, db *store.DB, env ingest.Envelope) (CustomHit, error) {
	if db == nil || env.Command != "" || env.IsViewOnce || env.EphemeralExpiration > 0 {
		return CustomHit{}, nil
	}
	if err := ctx.Err(); err != nil {
		return CustomHit{}, err
	}
	if hash, ok := EnvelopeCustomMediaHash(env); ok {
		rec, found, err := db.TryCustomMediaCommand(ctx, env.ChatJID, hash)
		if err != nil {
			return CustomHit{}, err
		}
		if found {
			return CustomHit{Kind: CustomMediaCommand, Command: rec.Command, Args: rec.Args}, nil
		}
		// No media mapping: keep going so the caption can match a text response.
	}
	if env.RawText == "" {
		return CustomHit{}, nil
	}
	msg, found, err := db.TryCustomResponse(ctx, env.ChatJID, env.RawText)
	if err != nil {
		return CustomHit{}, err
	}
	if found {
		return CustomHit{Kind: CustomResponse, Reply: msg}, nil
	}
	return CustomHit{}, nil
}

// ── .setrespon / .delrespon / .listrespon ──────────────────────────────────

// setResponseCmd is v1 addrespon: reply a message with the trigger text.
func (c *customCommands) setResponseCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !canReply(cc) {
			return &dispatch.UsageError{}
		}
		trigger := store.NormalizeCustomTrigger(cc.Envelope.RawArgs)
		if trigger == "" {
			return &dispatch.UsageError{Message: commandUsage("Simpan balasan otomatis dari sebuah pesan.", menuPrefix(cc.Envelope.Prefix)+"setrespon <teks pemicu> (balas pesan yang mau disimpan)")}
		}
		// Byte bound on the normalized trigger, checked before any copy.
		if len(trigger) > store.MaxCustomTriggerBytes {
			return &dispatch.UsageError{Message: "teks pemicunya kepanjangan. coba pakai kata yang lebih pendek tanpa spasi ya."}
		}
		kind, leaf, err := customQuotedLeaf(cc.Envelope)
		if err != nil {
			return err
		}
		payload, err := proto.Marshal(leaf)
		if err != nil {
			return fmt.Errorf("setrespon: marshal: %w", err)
		}
		if _, err := c.deps.DB.PutCustomResponse(ctx, cc.Envelope.ChatJID, trigger, kind, payload); err != nil {
			if errors.Is(err, store.ErrCustomCapReached) {
				return &dispatch.UsageError{Message: fmt.Sprintf("response di chat ini udah penuh (maks %d).", store.MaxCustomResponsesPerChat)}
			}
			if errors.Is(err, store.ErrCustomPayloadTooLarge) || errors.Is(err, store.ErrCustomKindUnsupported) ||
				errors.Is(err, store.ErrCustomPayloadCorrupt) {
				return customPayloadUsage(err, len(payload))
			}
			return fmt.Errorf("setrespon: %w", err)
		}
		prefix := menuPrefix(cc.Envelope.Prefix)
		return replyCustom(ctx, cc, uiJoin(
			uiCard("Balasan Tersimpan", uiFact("Jenis", kind)),
			uiNote(fmt.Sprintf("kalau ada pesan \"%s\", gua bakal bales pakai pesan yang lu pilih ya.", cc.Envelope.RawArgs)),
			uiNote("lihat: "+uiCommand(prefix+"listrespon")+" · hapus: "+uiCommand(prefix+"delrespon <teks>")),
		))
	}
}

// delResponseCmd is v1 delrespon: no args lists the keys, else deletes one.
func (c *customCommands) delResponseCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !canReply(cc) {
			return &dispatch.UsageError{}
		}
		raw := strings.TrimSpace(cc.Envelope.RawArgs)
		if raw == "" {
			keys, err := c.deps.DB.ListCustomResponseKeys(ctx, cc.Envelope.ChatJID)
			if err != nil {
				return fmt.Errorf("delrespon: %w", err)
			}
			if len(keys) == 0 {
				return replyCustom(ctx, cc, "belum ada respon yang disimpan nih.")
			}
			rows := make([]string, 0, len(keys))
			for _, k := range keys {
				rows = append(rows, uiItem(uiCommand(k)))
			}
			rows = append(rows, "", uiNote("Hapus: "+uiCommand(menuPrefix(cc.Envelope.Prefix)+"delrespon <teks>")))
			return replyCustom(ctx, cc, uiCard("Pemicu Balasan", rows...))
		}
		key := store.NormalizeCustomTrigger(raw)
		if err := c.deps.DB.DeleteCustomResponse(ctx, cc.Envelope.ChatJID, key); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return &dispatch.UsageError{Message: fmt.Sprintf("gua ga nemu respon \"%s\" nih.", raw)}
			}
			return fmt.Errorf("delrespon: %w", err)
		}
		return replyCustom(ctx, cc, fmt.Sprintf("respon \"%s\" udah gua hapus.", raw))
	}
}

// listResponseCmd is v1 listrespon: keys only, never the stored payload.
func (c *customCommands) listResponseCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !canReply(cc) {
			return &dispatch.UsageError{}
		}
		keys, err := c.deps.DB.ListCustomResponseKeys(ctx, cc.Envelope.ChatJID)
		if err != nil {
			return fmt.Errorf("listrespon: %w", err)
		}
		if len(keys) == 0 {
			return replyCustom(ctx, cc, "belum ada respon yang disimpan nih.")
		}
		rows := make([]string, 0, len(keys)+1)
		rows = append(rows, uiNote(fmt.Sprintf("Total: %d respon", len(keys))), "")
		for _, k := range keys {
			rows = append(rows, uiItem(uiCommand(k)))
		}
		return replyCustom(ctx, cc, uiCard("Pemicu Balasan", rows...))
	}
}

// ── .setcmd / .delcmd ──────────────────────────────────────────────────────

// mediaCommandParts splits the caption into the command word and the rest.
// The rest is preserved EXACTLY as typed (v1 args keep a multiline caption), so
// only the first token is lowercased/normalized.
func mediaCommandParts(raw string) (command, args string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	if i := strings.IndexAny(trimmed, " \t\r\n"); i >= 0 {
		return strings.ToLower(trimmed[:i]), trimmed[i+1:]
	}
	return strings.ToLower(trimmed), ""
}

// setCmdCmd is v1 setcmd: reply media with the target command as caption.
func (c *customCommands) setCmdCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !canReply(cc) {
			return &dispatch.UsageError{}
		}
		command, args := mediaCommandParts(cc.Envelope.RawArgs)
		if command == "" {
			return &dispatch.UsageError{Message: commandUsage("Jadikan stiker atau media sebagai perintah.", menuPrefix(cc.Envelope.Prefix)+"setcmd <perintah> (balas media)")}
		}
		if c.deps.Router == nil {
			return &dispatch.UsageError{Message: "daftar perintahnya belum siap nih, coba lagi bentar ya."}
		}
		if _, ok := c.deps.Router.Lookup(command); !ok {
			return &dispatch.UsageError{Message: fmt.Sprintf("gua ga kenal perintah *%s* nih.", command)}
		}
		kind, leaf, err := customQuotedLeaf(cc.Envelope)
		if err != nil {
			return err
		}
		if !store.ValidCustomMediaKind(kind) {
			return &dispatch.UsageError{Message: "perintah cuma bisa dipasang ke gambar, stiker, video, audio, atau dokumen."}
		}
		hash, err := store.NormalizeCustomMediaHash(customMediaHashOf(leaf))
		if err != nil {
			return &dispatch.UsageError{Message: "medianya ga bisa gua kenali nih. kirim ulang medianya, terus balas lagi ya."}
		}
		if _, err := c.deps.DB.PutCustomMediaCommand(ctx, cc.Envelope.ChatJID, hash, command, args); err != nil {
			if errors.Is(err, store.ErrCustomCapReached) {
				return &dispatch.UsageError{Message: fmt.Sprintf("perintah media di chat ini udah penuh, maksimal %d. hapus satu dulu ya.", store.MaxCustomMediaCmdsPerChat)}
			}
			if errors.Is(err, store.ErrCustomCommandTooLarge) {
				return &dispatch.UsageError{Message: "perintahnya kepanjangan. coba ringkas dulu ya."}
			}
			if errors.Is(err, store.ErrCustomMediaHashInvalid) || errors.Is(err, store.ErrCustomCommandInvalid) {
				return &dispatch.UsageError{Message: "perintah itu ga bisa dipasang ke media ini. coba media atau perintah lain ya."}
			}
			return fmt.Errorf("setcmd: %w", err)
		}
		return replyCustom(ctx, cc, uiCard("Perintah Disimpan", uiFact("Media", mediaKindTitle(kind)), uiFact("Perintah", cc.Envelope.RawArgs)))
	}
}

// delCmdCmd is v1 delcmd: reply the mapped media to remove its mapping.
func (c *customCommands) delCmdCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if !canReply(cc) {
			return &dispatch.UsageError{}
		}
		hashBytes, ok := CustomCommandCaptureHash(cc.Envelope)
		if !ok {
			return &dispatch.UsageError{Message: commandUsage("Hapus perintah dari stiker atau media.", menuPrefix(cc.Envelope.Prefix)+"delcmd (balas medianya)")}
		}
		hash, err := store.NormalizeCustomMediaHash(hashBytes)
		if err != nil {
			return &dispatch.UsageError{Message: "medianya ga bisa gua kenali nih. kirim ulang medianya, terus balas lagi ya."}
		}
		rec, err := c.deps.DB.GetCustomMediaCommand(ctx, cc.Envelope.ChatJID, hash)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return &dispatch.UsageError{Message: "belum ada perintah yang nyambung ke media itu nih."}
			}
			return fmt.Errorf("delcmd: %w", err)
		}
		label := rec.Command
		if rec.Args != "" {
			label += " " + rec.Args
		}
		if err := c.deps.DB.DeleteCustomMediaCommand(ctx, cc.Envelope.ChatJID, hash); err != nil {
			return fmt.Errorf("delcmd: %w", err)
		}
		return replyCustom(ctx, cc, uiCard("Perintah Dihapus", uiFact("Perintah", label)))
	}
}
