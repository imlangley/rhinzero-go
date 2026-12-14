// payload_relay_cmds.go — v1 .colong/.c + .colongplay/.cp payload relay
// (helpers/Events/tools.js:82-103,683-734). A replied message's quoted proto
// is retained RAM-only, sender-bound, one-shot, 10-minute TTL, capped at 20;
// .cp replays it once into the current chat for the same sender.
//
// Go has no message store: the payload source is env.Quoted.RawQuoted, the
// caller-supplied ContextInfo.QuotedMessage (not an authenticated store),
// cloned and content-validated before retention. Never derive identity from
// digits; the DM target is env.SenderJID exactly.
package commands

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	payloadRelayTTL      = 10 * time.Minute
	payloadRelayMax      = 20
	payloadRelayMaxProto = media.MaxRelayProtoBytes // retained proto bytes per entry
	payloadRelayMaxText  = 60_000                   // DM text bound (WhatsApp text limit)
)

var (
	errPayloadCodeMissing  = errors.New("payload relay: code missing or expired")
	errPayloadCodeNotOwner = errors.New("payload relay: code belongs to another sender")
)

// relayLeafFields are ordinary content kinds safe to retain and replay. Any
// other top-level field (ProtocolMessage, reaction, pin, payment, status, ...)
// fails closed, including fields added by a future proto.
var relayLeafFields = map[string]struct{}{
	"conversation": {}, "extendedTextMessage": {}, "imageMessage": {},
	"videoMessage": {}, "audioMessage": {}, "documentMessage": {},
	"stickerMessage": {}, "contactMessage": {}, "contactsArrayMessage": {},
	"locationMessage": {}, "liveLocationMessage": {}, "buttonsMessage": {},
	"buttonsResponseMessage": {}, "listMessage": {}, "listResponseMessage": {},
	"templateMessage": {}, "templateButtonReplyMessage": {},
	"interactiveMessage": {}, "interactiveResponseMessage": {},
	"pollCreationMessage": {}, "pollCreationMessageV2": {}, "pollCreationMessageV3": {},
	"pollCreationMessageV5": {}, "pollCreationMessageV6": {},
	"pollResultSnapshotMessage": {}, "pollResultSnapshotMessageV3": {},
	"productMessage": {}, "ptvMessage": {}, "stickerPackMessage": {},
	"albumMessage": {}, "musicMessage": {}, "richResponseMessage": {},
	"instantImageMessage": {}, "instantVideoMessage": {},
	"groupInviteMessage": {}, "highlyStructuredMessage": {},
}

// relayWrapperFields are content wrappers that only carry an inner Message.
// Each is unwrapped and validated recursively; control-bearing wrappers
// (deviceSent/edited/bot/status) are absent and therefore rejected.
var relayWrapperFields = map[string]struct{}{
	"viewOnceMessage": {}, "viewOnceMessageV2": {}, "viewOnceMessageV2Extension": {},
	"documentWithCaptionMessage": {}, "ephemeralMessage": {},
	"lottieStickerMessage": {}, "audioStickerMessage": {}, "spoilerMessage": {},
	"pollCreationMessageV4": {},
}

const relayMaxDepth = 8

// relayPayloadSupported reports whether msg is exactly one ordinary content
// leaf, optionally wrapped by content-only wrappers. Mixed fields, unknown
// fields, protocol/control frames and nested controls fail closed.
func relayPayloadSupported(m *waE2E.Message) bool {
	return relaySupportedAt(m, 0)
}

func relaySupportedAt(m *waE2E.Message, depth int) bool {
	if m == nil || depth > relayMaxDepth {
		return false
	}
	rm := m.ProtoReflect()
	if len(rm.GetUnknown()) > 0 {
		return false
	}
	var field protoreflect.FieldDescriptor
	count := 0
	rm.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if fd.Name() == "messageContextInfo" {
			return true // metadata only; not content and not a control action
		}
		count++
		field = fd
		return count < 2 // stop on the first mixed field
	})
	if count != 1 {
		return false
	}
	name := string(field.Name())
	if _, ok := relayWrapperFields[name]; ok {
		return relaySupportedAt(relayWrapperInner(m, name), depth+1)
	}
	_, ok := relayLeafFields[name]
	return ok
}

func relayWrapperInner(m *waE2E.Message, field string) *waE2E.Message {
	switch field {
	case "viewOnceMessage":
		return m.GetViewOnceMessage().GetMessage()
	case "viewOnceMessageV2":
		return m.GetViewOnceMessageV2().GetMessage()
	case "viewOnceMessageV2Extension":
		return m.GetViewOnceMessageV2Extension().GetMessage()
	case "documentWithCaptionMessage":
		return m.GetDocumentWithCaptionMessage().GetMessage()
	case "ephemeralMessage":
		return m.GetEphemeralMessage().GetMessage()
	case "lottieStickerMessage":
		return m.GetLottieStickerMessage().GetMessage()
	case "audioStickerMessage":
		return m.GetAudioStickerMessage().GetMessage()
	case "spoilerMessage":
		return m.GetSpoilerMessage().GetMessage()
	case "pollCreationMessageV4":
		return m.GetPollCreationMessageV4().GetMessage()
	}
	return nil
}

type payloadRelayEntry struct {
	sender  string
	message *waE2E.Message
	exp     time.Time
	seq     uint64
}

// PayloadRelay is the bounded RAM-only relay state. A restart expires every
// entry safely, matching v1's module-scope Map.
type PayloadRelay struct {
	mu      sync.Mutex
	pending map[string]*payloadRelayEntry
	seq     uint64
}

// NewPayloadRelay builds empty relay state; entries live only in this process.
func NewPayloadRelay() *PayloadRelay {
	return &PayloadRelay{pending: make(map[string]*payloadRelayEntry)}
}

// Register exposes the four v1 triggers; colongplay keeps v1's listmenu:false.
func (p *PayloadRelay) Register(reg *dispatch.Registry) error {
	if err := reg.Register(dispatch.RouteSpec{
		Name: "colong", Aliases: []string{"c"}, Category: "utility",
		Description: "Salin payload lengkap pesan yang di-reply (via DM)",
		Handler:     p.colongHandler(),
	}); err != nil {
		return err
	}
	return reg.Register(dispatch.RouteSpec{
		Name: "colongplay", Aliases: []string{"cp"}, Category: "utility", Hidden: true,
		Description: "Tampilkan ulang payload .colong sekali pakai",
		Handler:     p.playHandler(),
	})
}

func (p *PayloadRelay) colongHandler() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if cc == nil || cc.Reply == nil {
			return &dispatch.UsageError{Message: "Balasan belum siap, coba lagi nanti."}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		if env.Quoted == nil {
			prefix := menuPrefix(env.Prefix)
			return &dispatch.UsageError{Message: "Balas pesan yang mau disalin dulu.\n\nCara:\n- " + prefix + "colong (reply pesan)\n- " + prefix + "c (reply pesan)"}
		}
		if env.Quoted.RawQuoted == nil {
			return &dispatch.UsageError{Message: "Pesan itu tidak ada di penyimpanan (mungkin dikirim sebelum bot restart)."}
		}
		if strings.TrimSpace(env.SenderJID) == "" || strings.TrimSpace(env.ChatJID) == "" {
			return &dispatch.UsageError{Message: "Pengirim atau chat tidak dikenali."}
		}
		if size := proto.Size(env.Quoted.RawQuoted); size > payloadRelayMaxProto {
			return &dispatch.UsageError{Message: fmt.Sprintf("Pesannya terlalu besar buat di-relay: %d byte (batas %s).", size, media.LimitLabel(payloadRelayMaxProto))}
		}
		raw := proto.Clone(env.Quoted.RawQuoted).(*waE2E.Message)
		if !relayPayloadSupported(raw) {
			return &dispatch.UsageError{Message: "Payload itu bukan konten pesan biasa (protocol/kontrol), ga bisa di-colong."}
		}
		rendered, err := (protojson.MarshalOptions{Multiline: true, Indent: "  "}).Marshal(raw)
		if err != nil {
			return &dispatch.UsageError{Message: "Payload pesan tidak bisa dibaca."}
		}
		if len(rendered) > payloadRelayMaxText {
			return &dispatch.UsageError{Message: "Payload pesan terlalu besar buat dikirim lewat DM."}
		}
		code, err := p.remember(env.SenderJID, raw)
		if err != nil {
			return err
		}
		// v1 order: reply the code in the current chat, then DM the payload.
		prefix := menuPrefix(env.Prefix)
		instruction := fmt.Sprintf("Payload lengkap dikirim via chat pribadi. Ketik *%scp %s* di chat mana aja buat nampilin ulang pesannya (berlaku 10 menit, cuma lu yang bisa).", prefix, code)
		if err := cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, instruction); err != nil {
			p.drop(code)
			return err
		}
		dmText := fmt.Sprintf("Exp.sendContent(%s, %s)", env.ChatJID, rendered)
		if err := cc.Reply.Send(ctx, env.SenderJID, &waE2E.Message{Conversation: proto.String(dmText)}); err != nil {
			// Keep the code so .cp can still retrieve the payload after a DM
			// failure; the error still reaches the dispatcher for a refund.
			return fmt.Errorf("colong dm: %w", err)
		}
		return nil
	}
}

func (p *PayloadRelay) playHandler() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if cc == nil || cc.Reply == nil {
			return &dispatch.UsageError{Message: "Balasan belum siap, coba lagi nanti."}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		msg, err := p.take(strings.TrimSpace(env.RawArgs), env.SenderJID)
		if err != nil {
			if errors.Is(err, errPayloadCodeNotOwner) {
				return &dispatch.UsageError{Message: "Kode itu bukan punya lu."}
			}
			return &dispatch.UsageError{Message: "Kode ga ada atau udah kedaluwarsa (berlaku 10 menit). Colong ulang aja."}
		}
		if !relayPayloadSupported(msg) {
			return &dispatch.UsageError{Message: "Payload itu bukan konten pesan biasa (protocol/kontrol), ga bisa dikirim ulang."}
		}
		if err := cc.Reply.Send(ctx, env.ChatJID, msg); err != nil {
			return fmt.Errorf("colongplay send: %w", err)
		}
		return nil
	}
}

// remember stores a cloned payload under a fresh 6-digit code. Expired entries
// are dropped first; at the cap the oldest insertion is evicted (v1
// `while (size >= MAX) delete oldest`).
func (p *PayloadRelay) remember(sender string, message *waE2E.Message) (string, error) {
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, entry := range p.pending {
		if !now.Before(entry.exp) {
			delete(p.pending, key)
		}
	}
	for len(p.pending) >= payloadRelayMax {
		oldest := ""
		var oldestSeq uint64
		for key, entry := range p.pending {
			if oldest == "" || entry.seq < oldestSeq {
				oldest, oldestSeq = key, entry.seq
			}
		}
		if oldest == "" {
			break
		}
		delete(p.pending, oldest)
	}
	code, err := p.newCodeLocked()
	if err != nil {
		return "", err
	}
	p.seq++
	p.pending[code] = &payloadRelayEntry{
		sender: sender, message: message, exp: now.Add(payloadRelayTTL), seq: p.seq,
	}
	return code, nil
}

// take validates expiry and sender BEFORE consuming. A wrong sender never
// consumes the entry; a valid take deletes it, so replay is one-shot even if
// the following send fails (v1 delete-before-send).
func (p *PayloadRelay) take(code, sender string) (*waE2E.Message, error) {
	if code == "" {
		return nil, errPayloadCodeMissing
	}
	p.mu.Lock()
	entry := p.pending[code]
	if entry == nil {
		p.mu.Unlock()
		return nil, errPayloadCodeMissing
	}
	if !time.Now().Before(entry.exp) {
		delete(p.pending, code)
		p.mu.Unlock()
		return nil, errPayloadCodeMissing
	}
	if entry.sender != sender {
		p.mu.Unlock()
		return nil, errPayloadCodeNotOwner
	}
	delete(p.pending, code)
	p.mu.Unlock()
	return entry.message, nil
}

func (p *PayloadRelay) drop(code string) {
	p.mu.Lock()
	delete(p.pending, code)
	p.mu.Unlock()
}

func (p *PayloadRelay) newCodeLocked() (string, error) {
	for i := 0; i < 10; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(900_000))
		if err != nil {
			return "", fmt.Errorf("colong code: %w", err)
		}
		code := fmt.Sprintf("%06d", n.Int64()+100_000)
		if _, exists := p.pending[code]; !exists {
			return code, nil
		}
	}
	return "", &dispatch.UsageError{Message: "Kode relay sedang penuh, coba lagi nanti."}
}
