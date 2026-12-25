// send_observation.go — the transport-side observation hook for the private
// diagnostic recorder. It is deliberately independent of internal/diagnostics:
// the sender only hands the recorder a callback carrying the real post-hook
// message, destination, result and error, and a pure bounded snapshot helper so
// the recorder can build its own Event without importing this package's
// internals (or leaking URLs, media keys, thumbnails or provider bodies).
package wa

import (
	"context"
	"encoding/json"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// SendPhase identifies where an observation was taken.
type SendPhase string

const (
	// SendPhaseSend is one post-hook send attempt through SendProto.
	SendPhaseSend SendPhase = "send"
	// SendPhasePrepare is a pre-send media/pack preparation failure (no attempt
	// reached the socket).
	SendPhasePrepare SendPhase = "prepare"
)

// errSendPanic marks a send whose outcome is unknown because the transport
// panicked before returning a result. It is observed as a failure (never as a
// delivered message) and the original panic is re-raised unchanged.
var errSendPanic = errSendPanicType{}

type errSendPanicType struct{}

func (errSendPanicType) Error() string { return "wa: send panicked" }

// SendObservation is one transport-level observation. The observer must treat
// Message as read-only and must not retain Context. Every callback runs
// synchronously on the sending goroutine; a callback panic is swallowed so it
// can never change the send result, trigger a replay or escape the sender.
type SendObservation struct {
	// Context is the caller's send context (valid only for the callback).
	Context context.Context
	// To is the destination chat. Zero for a prepare-phase failure that had no
	// destination (a direct PrepareMedia call; the recorder can use its trace).
	To types.JID
	// Phase is send (post-hook attempt) or prepare (pre-send failure).
	Phase SendPhase
	// Message is the exact post-hook proto handed to whatsmeow, read-only. Nil
	// when the failure produced no message (nil input, prepare failure).
	Message *waE2E.Message
	// Result is the send result (zero on failure).
	Result SendResult
	// Err is the terminal error; nil on success.
	Err error
	// Unknown reports that delivery is not provable: a transport panic or an
	// ambiguous send. A proven pre-send failure (nil message, not connected,
	// marshal, validation, upload) is false.
	Unknown bool
	// AttemptedID is the caller-supplied SendRequestExtra.ID, when provided. It
	// is NOT an ACK and does not prove delivery.
	AttemptedID string
	// Media carries bounded MediaSpec metadata on a prepare failure. It never
	// contains payload bytes or upload keys.
	Media *MediaMeta
	// Pack carries bounded bundle metadata on a sticker-pack prepare failure.
	Pack *PackMeta
}

// SendObserver is the single transport callback installed by SetObserver. It
// receives one SendObservation per send attempt (or per prepare failure).
type SendObserver func(SendObservation)

// MediaMeta is the safe projection of a MediaSpec for a prepare-phase
// observation: kind, MIME, file name, caption and byte length only.
type MediaMeta struct {
	Kind      MediaKind `json:"kind,omitempty"`
	MimeType  string    `json:"mime_type,omitempty"`
	FileName  string    `json:"file_name,omitempty"`
	Caption   string    `json:"caption,omitempty"`
	Size      int       `json:"size,omitempty"`
	PTT       bool      `json:"ptt,omitempty"`
	Truncated bool      `json:"truncated,omitempty"`
}

// PackMeta is the safe projection of a sticker pack bundle for a prepare-phase
// observation: name, sticker count and ZIP size only (no ZIP bytes or keys).
type PackMeta struct {
	Name      string `json:"name,omitempty"`
	Count     int    `json:"count,omitempty"`
	FileSize  int64  `json:"file_size,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// SetObserver installs the single transport observer. Passing nil disables it.
// The sender keeps exactly one callback; setter and read are mutex-protected.
func (s *Sender) SetObserver(obs SendObserver) {
	s.observerMu.Lock()
	s.observer = obs
	s.observerMu.Unlock()
}

// observeSend invokes the observer, if any, recovering any panic it raises so
// the original send result/error is never altered and no replay is triggered.
func (s *Sender) observeSend(o SendObservation) {
	s.observerMu.RLock()
	obs := s.observer
	s.observerMu.RUnlock()
	if obs == nil {
		return
	}
	defer func() { _ = recover() }()
	obs(o)
}

// withSendDestination annotates ctx with the destination chat so a prepare
// failure reached through SendMedia can report an accurate To without a second
// send or a signature change. Direct PrepareMedia callers leave it unset.
type sendDestinationKey struct{}

func withSendDestination(ctx context.Context, to types.JID) context.Context {
	return context.WithValue(ctx, sendDestinationKey{}, to)
}

func sendDestination(ctx context.Context) types.JID {
	if ctx != nil {
		if to, ok := ctx.Value(sendDestinationKey{}).(types.JID); ok {
			return to
		}
	}
	return types.JID{}
}

// mediaMeta projects a MediaSpec onto bounded metadata; bytes and keys are
// dropped on purpose.
func mediaMeta(spec MediaSpec) *MediaMeta {
	m := &MediaMeta{
		Kind: spec.Kind,
		Size: len(spec.Data),
		PTT:  spec.PTT,
	}
	m.MimeType = boundText(spec.MimeType, &m.Truncated)
	m.FileName = boundText(spec.FileName, &m.Truncated)
	m.Caption = boundText(spec.Caption, &m.Truncated)
	return m
}

// Bounds for the bounded snapshot. Text/caption are kept complete up to a large
// explicit cap (not the old 100-char log cut); list/carousel fan-out is capped
// so a crafted payload cannot blow the event budget.
const (
	MaxSnapshotTextBytes     = 128 << 10
	MaxSnapshotParamsBytes   = 128 << 10
	MaxSnapshotButtons       = 100
	MaxSnapshotSections      = 50
	MaxSnapshotCarouselCards = 50
)

// SendSnapshot is the bounded, whitelisted projection of one outbound message.
// It intentionally carries no media bytes, thumbnails, media keys, CDN/direct
// paths, protobuf dump, provider body, contact vCard or raw sender identifiers.
type SendSnapshot struct {
	Kind           string               `json:"kind"`
	Text           string               `json:"text,omitempty"`
	Caption        string               `json:"caption,omitempty"`
	Name           string               `json:"name,omitempty"`
	FileName       string               `json:"file_name,omitempty"`
	MimeType       string               `json:"mime_type,omitempty"`
	FileSize       uint64               `json:"file_size,omitempty"`
	Count          int                  `json:"count,omitempty"`
	Quote          *SnapshotQuote       `json:"quote,omitempty"`
	RelatedID      string               `json:"related_id,omitempty"`
	Interactive    *SnapshotInteractive `json:"interactive,omitempty"`
	ViewOnce       bool                 `json:"view_once,omitempty"`
	Ephemeral      bool                 `json:"ephemeral,omitempty"`
	Expiration     uint32               `json:"-"` // seconds a disappearing message may stay
	Truncated      bool                 `json:"truncated,omitempty"`
	ContentOmitted bool                 `json:"content_omitted,omitempty"`
}

// SnapshotQuote is the quoted-message context. Sender identity is deliberately
// omitted (the recorder hashes/correlates by QuoteID against its own inbound
// records); a fabricated empty quote is flagged Unverified rather than shown as
// real text.
type SnapshotQuote struct {
	ID         string `json:"id,omitempty"`
	Text       string `json:"text,omitempty"`
	Unverified bool   `json:"unverified,omitempty"`
}

// SnapshotInteractive is the bounded header/body/footer + button metadata for
// native-flow, list, buttons, template and carousel payloads.
type SnapshotInteractive struct {
	Header     string           `json:"header,omitempty"`
	Body       string           `json:"body,omitempty"`
	Footer     string           `json:"footer,omitempty"`
	ButtonText string           `json:"button_text,omitempty"`
	Buttons    []SnapshotButton `json:"buttons,omitempty"`
}

// SnapshotButton is one interactive control. Name is the native-flow button
// type (quick_reply, single_select, cta_url, flow, ...); ID/Label are the
// actual pagination/action id and display text.
type SnapshotButton struct {
	Name  string `json:"name,omitempty"`
	ID    string `json:"id,omitempty"`
	Label string `json:"label,omitempty"`
}

// SnapshotMessage turns the post-hook proto into a bounded whitelisted snapshot.
// It is pure and never returns raw payload fields. A view-once media/text frame
// suppresses all content (including any nested quote); the bot's interactive
// envelope, which rides inside a view-once frame, is still extracted because its
// buttons are the diagnostic payload.
func SnapshotMessage(msg *waE2E.Message) *SendSnapshot {
	if msg == nil {
		return nil
	}
	priv := ingest.ChainPrivacyFlags(msg)
	inner, _ := ingest.UnwrapMessage(msg)
	if inner == nil {
		inner = msg
	}
	snap := &SendSnapshot{Ephemeral: priv.Ephemeral}
	if priv.ViewOnce && !isInteractiveOnly(inner) {
		// Real view-once media/text: never copy caption/text/quote/buttons. Only
		// a PURE bot interactive envelope (no co-present text/media) is exempt
		// below; a mixed view-once payload is metadata-only so an adversarial
		// frame cannot smuggle its media/text past the suppression.
		snap.ViewOnce = true
		snap.Kind = "view_once"
		return snap
	}
	extractLeaf(inner, snap)
	return snap
}

// isInteractiveOnly reports whether m is exactly the bot's interactive
// envelope: an interactive/list/buttons/template payload with no co-present
// text or media field. Such a frame is wrapped in a view-once frame purely for
// transport, so its buttons are the diagnostic payload. Anything else that is
// view-once is treated as real (disappearing) user content.
func isInteractiveOnly(m *waE2E.Message) bool {
	if m == nil {
		return false
	}
	if m.GetInteractiveMessage() == nil && m.GetListMessage() == nil &&
		m.GetButtonsMessage() == nil && m.GetTemplateMessage() == nil {
		return false
	}
	return m.GetConversation() == "" &&
		m.GetExtendedTextMessage() == nil &&
		m.GetImageMessage() == nil &&
		m.GetVideoMessage() == nil &&
		m.GetPtvMessage() == nil &&
		m.GetAudioMessage() == nil &&
		m.GetDocumentMessage() == nil &&
		m.GetStickerMessage() == nil &&
		m.GetStickerPackMessage() == nil &&
		m.GetAlbumMessage() == nil &&
		m.GetReactionMessage() == nil &&
		m.GetProtocolMessage() == nil
}

func extractLeaf(m *waE2E.Message, snap *SendSnapshot) {
	switch {
	case m.GetConversation() != "":
		snap.Kind = "text"
		snap.Text = boundText(m.GetConversation(), &snap.Truncated)
	case m.GetExtendedTextMessage() != nil:
		em := m.GetExtendedTextMessage()
		snap.Kind = "text"
		snap.Text = boundText(em.GetText(), &snap.Truncated)
		extractQuote(em.GetContextInfo(), snap)
	case m.GetImageMessage() != nil:
		im := m.GetImageMessage()
		snap.Kind = "image"
		fillMedia(snap, im.GetCaption(), im.GetMimetype(), "", im.GetFileLength())
		extractQuote(im.GetContextInfo(), snap)
	case m.GetVideoMessage() != nil:
		vm := m.GetVideoMessage()
		snap.Kind = "video"
		fillMedia(snap, vm.GetCaption(), vm.GetMimetype(), "", vm.GetFileLength())
		extractQuote(vm.GetContextInfo(), snap)
	case m.GetPtvMessage() != nil:
		vm := m.GetPtvMessage()
		snap.Kind = "video"
		fillMedia(snap, vm.GetCaption(), vm.GetMimetype(), "", vm.GetFileLength())
		extractQuote(vm.GetContextInfo(), snap)
	case m.GetAudioMessage() != nil:
		am := m.GetAudioMessage()
		snap.Kind = "audio"
		if am.GetPTT() {
			snap.Kind = "voice"
		}
		fillMedia(snap, "", am.GetMimetype(), "", am.GetFileLength())
		extractQuote(am.GetContextInfo(), snap)
	case m.GetDocumentMessage() != nil:
		dm := m.GetDocumentMessage()
		snap.Kind = "document"
		fillMedia(snap, dm.GetCaption(), dm.GetMimetype(), dm.GetFileName(), dm.GetFileLength())
		if snap.FileName == "" {
			snap.FileName = boundText(dm.GetTitle(), &snap.Truncated)
		}
		extractQuote(dm.GetContextInfo(), snap)
	case m.GetStickerMessage() != nil:
		sm := m.GetStickerMessage()
		snap.Kind = "sticker"
		fillMedia(snap, "", sm.GetMimetype(), "", sm.GetFileLength())
		extractQuote(sm.GetContextInfo(), snap)
	case m.GetStickerPackMessage() != nil:
		sp := m.GetStickerPackMessage()
		snap.Kind = "sticker_pack"
		snap.Name = boundText(sp.GetName(), &snap.Truncated)
		snap.Count = len(sp.GetStickers())
		snap.FileSize = sp.GetStickerPackSize()
		if snap.FileSize == 0 {
			snap.FileSize = sp.GetFileLength()
		}
		extractQuote(sp.GetContextInfo(), snap)
	case m.GetAlbumMessage() != nil:
		am := m.GetAlbumMessage()
		snap.Kind = "album"
		snap.Count = int(am.GetExpectedImageCount() + am.GetExpectedVideoCount())
		extractQuote(am.GetContextInfo(), snap)
	case m.GetReactionMessage() != nil:
		rm := m.GetReactionMessage()
		snap.Kind = "reaction"
		snap.Text = boundText(rm.GetText(), &snap.Truncated)
		snap.RelatedID = boundText(rm.GetKey().GetID(), &snap.Truncated)
	case m.GetProtocolMessage() != nil:
		pm := m.GetProtocolMessage()
		snap.Kind = "protocol"
		if pm.GetType() == waE2E.ProtocolMessage_REVOKE {
			snap.Kind = "revoke"
			snap.RelatedID = boundText(pm.GetKey().GetID(), &snap.Truncated)
		} else {
			snap.ContentOmitted = true
		}
	case m.GetListMessage() != nil:
		lm := m.GetListMessage()
		snap.Kind = "list"
		si := &SnapshotInteractive{
			Header:     boundText(lm.GetTitle(), &snap.Truncated),
			Body:       boundText(lm.GetDescription(), &snap.Truncated),
			Footer:     boundText(lm.GetFooterText(), &snap.Truncated),
			ButtonText: boundText(lm.GetButtonText(), &snap.Truncated),
		}
	sections:
		for _, sec := range lm.GetSections() {
			for _, row := range sec.GetRows() {
				if len(si.Buttons) >= MaxSnapshotButtons {
					snap.Truncated = true
					break sections
				}
				si.Buttons = append(si.Buttons, SnapshotButton{
					ID:    row.GetRowID(),
					Label: boundText(row.GetTitle(), &snap.Truncated),
				})
			}
		}
		snap.Interactive = si
		extractQuote(lm.GetContextInfo(), snap)
	case m.GetButtonsMessage() != nil:
		bm := m.GetButtonsMessage()
		snap.Kind = "buttons"
		si := &SnapshotInteractive{
			Header: boundText(bm.GetText(), &snap.Truncated),
			Body:   boundText(bm.GetContentText(), &snap.Truncated),
			Footer: boundText(bm.GetFooterText(), &snap.Truncated),
		}
		for _, btn := range bm.GetButtons() {
			if len(si.Buttons) >= MaxSnapshotButtons {
				snap.Truncated = true
				break
			}
			si.Buttons = append(si.Buttons, SnapshotButton{
				Name:  btn.GetNativeFlowInfo().GetName(),
				ID:    btn.GetButtonID(),
				Label: boundText(btn.GetButtonText().GetDisplayText(), &snap.Truncated),
			})
		}
		snap.Interactive = si
		extractQuote(bm.GetContextInfo(), snap)
	case m.GetInteractiveMessage() != nil:
		extractInteractive(m.GetInteractiveMessage(), snap)
	case m.GetTemplateMessage() != nil:
		tm := m.GetTemplateMessage()
		snap.Kind = "template"
		if im := tm.GetInteractiveMessageTemplate(); im != nil {
			extractInteractive(im, snap)
			snap.Kind = "template"
		} else if ht := tm.GetHydratedFourRowTemplate(); ht != nil {
			snap.Interactive = &SnapshotInteractive{
				Header: boundText(ht.GetHydratedTitleText(), &snap.Truncated),
				Body:   boundText(ht.GetHydratedContentText(), &snap.Truncated),
				Footer: boundText(ht.GetHydratedFooterText(), &snap.Truncated),
			}
		} else {
			snap.ContentOmitted = true
		}
		extractQuote(tm.GetContextInfo(), snap)
	default:
		// Contact vCards, locations, payments and any other shape: keep only the
		// kind, never the payload.
		snap.Kind = "unknown"
		snap.ContentOmitted = true
	}
}

func fillMedia(snap *SendSnapshot, caption, mime, fileName string, size uint64) {
	if caption != "" {
		snap.Caption = boundText(caption, &snap.Truncated)
	}
	if mime != "" {
		snap.MimeType = boundText(mime, &snap.Truncated)
	}
	if fileName != "" {
		snap.FileName = boundText(fileName, &snap.Truncated)
	}
	snap.FileSize = size
}

func extractQuote(ci *waE2E.ContextInfo, snap *SendSnapshot) {
	snap.Expiration = max(snap.Expiration, ci.GetExpiration())
	if ci.GetStanzaID() == "" {
		return
	}
	q := &SnapshotQuote{ID: boundText(ci.GetStanzaID(), &snap.Truncated)}
	quoted := ci.GetQuotedMessage()
	if quoted != nil && !ingest.HasPrivateWrapper(quoted) {
		if text, _ := ingest.ExtractText(quoted); text != "" {
			q.Text = boundText(text, &snap.Truncated)
		}
	}
	if q.Text == "" {
		// replyContextInfo fabricates an empty conversation when the real leaf
		// is unknown; annotate instead of pretending it is real quote text.
		q.Unverified = true
	}
	snap.Quote = q
}

func extractInteractive(im *waE2E.InteractiveMessage, snap *SendSnapshot) {
	if im == nil {
		return
	}
	snap.Kind = "interactive"
	si := &SnapshotInteractive{}
	if h := im.GetHeader(); h != nil {
		si.Header = boundText(h.GetTitle(), &snap.Truncated)
		if sub := h.GetSubtitle(); sub != "" {
			if si.Header != "" {
				si.Header += " / "
			}
			si.Header += boundText(sub, &snap.Truncated)
		}
	}
	if b := im.GetBody(); b != nil {
		si.Body = boundText(b.GetText(), &snap.Truncated)
	}
	if f := im.GetFooter(); f != nil {
		si.Footer = boundText(f.GetText(), &snap.Truncated)
	}
	if nf := im.GetNativeFlowMessage(); nf != nil {
		for _, btn := range nf.GetButtons() {
			if len(si.Buttons) >= MaxSnapshotButtons {
				snap.Truncated = true
				break
			}
			appendNativeFlowButton(si, btn.GetName(), btn.GetButtonParamsJSON(), snap)
		}
	}
	if car := im.GetCarouselMessage(); car != nil {
		snap.Kind = "carousel"
		for i, card := range car.GetCards() {
			if i >= MaxSnapshotCarouselCards || len(si.Buttons) >= MaxSnapshotButtons {
				snap.Truncated = true
				break
			}
			if card == nil {
				continue
			}
			if nf := card.GetNativeFlowMessage(); nf != nil {
				for _, btn := range nf.GetButtons() {
					if len(si.Buttons) >= MaxSnapshotButtons {
						snap.Truncated = true
						break
					}
					appendNativeFlowButton(si, btn.GetName(), btn.GetButtonParamsJSON(), snap)
				}
			}
			if b := card.GetBody(); b != nil && b.GetText() != "" {
				if len(si.Buttons) >= MaxSnapshotButtons {
					snap.Truncated = true
					break
				}
				si.Buttons = append(si.Buttons, SnapshotButton{
					Label: boundText(b.GetText(), &snap.Truncated),
				})
			}
		}
	}
	snap.Interactive = si
	extractQuote(im.GetContextInfo(), snap)
}

// appendNativeFlowButton parses a native-flow button's paramsJSON with a strict
// whitelist: display text, action id, and single-select section row ids (the
// actual pagination ids). URLs, flow tokens and any opaque keys are never
// copied; an unrecognized shape is flagged ContentOmitted instead.
func appendNativeFlowButton(si *SnapshotInteractive, name, paramsJSON string, snap *SendSnapshot) {
	if len(si.Buttons) >= MaxSnapshotButtons {
		snap.Truncated = true
		return
	}
	btn := SnapshotButton{Name: boundText(name, &snap.Truncated)}
	if paramsJSON == "" {
		si.Buttons = append(si.Buttons, btn)
		return
	}
	if len(paramsJSON) > MaxSnapshotParamsBytes {
		// Never parse an unbounded payload; keep only the button name.
		snap.Truncated = true
		snap.ContentOmitted = true
		si.Buttons = append(si.Buttons, btn)
		return
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(paramsJSON), &params); err != nil {
		snap.ContentOmitted = true
		si.Buttons = append(si.Buttons, btn)
		return
	}
	btn.Label = boundText(firstString(params, "title", "display_text"), &snap.Truncated)
	btn.ID = boundText(firstString(params, "id"), &snap.Truncated)
	si.Buttons = append(si.Buttons, btn)
	if raw, ok := params["sections"]; ok {
		sections, ok := raw.([]any)
		if !ok {
			snap.ContentOmitted = true
		}
		for i, sec := range sections {
			if i >= MaxSnapshotSections {
				snap.Truncated = true
				break
			}
			m, ok := sec.(map[string]any)
			if !ok {
				snap.ContentOmitted = true
				continue
			}
			rows, _ := m["rows"].([]any)
			for _, row := range rows {
				if len(si.Buttons) >= MaxSnapshotButtons {
					snap.Truncated = true
					return
				}
				rm, ok := row.(map[string]any)
				if !ok {
					continue
				}
				rb := SnapshotButton{
					ID:    boundText(firstString(rm, "id"), &snap.Truncated),
					Label: boundText(firstString(rm, "title"), &snap.Truncated),
				}
				if rb.ID == "" && rb.Label == "" {
					continue
				}
				si.Buttons = append(si.Buttons, rb)
			}
		}
	}
	if btn.Label == "" && btn.ID == "" {
		// e.g. a flow/cta button whose only useful fields are opaque secrets.
		snap.ContentOmitted = true
	}
}

func firstString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := m[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// boundText truncates s to MaxSnapshotTextBytes without splitting a UTF-8 rune
// and reports whether it was cut. Truncation can leave a prefix of an embedded
// credential in the snapshot; universal detection is out of scope here, so the
// recorder must redact after extraction.
func boundText(s string, truncated *bool) string {
	if len(s) <= MaxSnapshotTextBytes {
		return s
	}
	*truncated = true
	cut := MaxSnapshotTextBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
