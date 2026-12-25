// diagnostic.go — the app-side bridge into internal/diagnostics. It records the
// private bot-interaction transcript (inbound messages, bot outbound replies and
// a few allowlisted runtime events) without changing any runtime outcome: every
// recorder failure is swallowed or logged through the base slog handler, never
// surfaced to the user and never allowed to abort a send or a dispatch.
package app

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/diagnostics"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// diagRuntimeEvents is the allowlist of InfoContext log messages mirrored into
// the transcript. Every other log line is passed through unchanged and never
// stored, so an unrelated error/body can never leak into the recorder.
var diagRuntimeEvents = map[string]bool{"command_latency": true, "credit_outcome": true, "ai_tool_call": true, "ai_turn_usage": true, "completion_attempt": true}

// diagAttrAllow is the allowlist of slog attribute keys copied into an event's
// Meta. Only scalar values are copied (see diagScalar), so a whitelisted key
// carrying a struct/body is omitted rather than stringified.
var diagAttrAllow = map[string]bool{"cmd": true, "msg_id": true, "tx_id": true, "cost": true, "noop": true, "charged": true, "outcome": true, "status": true, "name": true, "ledger": true, "model": true, "elapsed_ms": true, "duration_ms": true, "truncated": true, "tool": true, "tools_invoked": true, "tool_rounds": true, "input_tokens": true, "output_tokens": true, "total_tokens": true, "refundstatus": true, "ok": true, "usage_available": true, "tier": true, "attempt": true, "fetch_class": true, "http_status": true}

// diagSensitiveCommands are owner commands whose raw args may carry a credential
// (e.g. a typed API key); their frames are always stored content-free.
var diagSensitiveCommands = map[string]bool{"cekapikey": true}

// diagCredentialLabel reports whether a token names credential material. A
// false positive only drops diagnostic detail (fail closed).
func diagCredentialLabel(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return false
	}
	for _, l := range []string{"key", "token", "secret", "password", "passwd", "passphrase", "cookie", "session", "auth", "credential", "creds"} {
		if strings.Contains(s, l) {
			return true
		}
	}
	return false
}

// sensitiveInbound decides whether an inbound frame must be stored content-free:
// view-once content, a known credential command, or a command whose first arg
// names credential material (e.g. `.set apikey <opaque>`).
func sensitiveInbound(env ingest.Envelope) bool {
	if env.IsViewOnce {
		return true
	}
	if env.Kind != ingest.KindMessage || env.Command == "" {
		return false
	}
	if diagSensitiveCommands[env.Command] {
		return true
	}
	if f := strings.Fields(env.RawArgs); len(f) > 0 {
		return diagCredentialLabel(f[0])
	}
	return false
}

// diagScalar resolves an allowlisted attribute to a stored string only when it
// is a plain scalar; Any/Group/LogValuer (a possible body) is omitted.
func diagScalar(v slog.Value) (string, bool) {
	switch v.Kind() {
	case slog.KindString:
		return v.String(), true
	case slog.KindBool:
		return strconv.FormatBool(v.Bool()), true
	case slog.KindInt64:
		return strconv.FormatInt(v.Int64(), 10), true
	case slog.KindUint64:
		return strconv.FormatUint(v.Uint64(), 10), true
	case slog.KindFloat64:
		return strconv.FormatFloat(v.Float64(), 'g', -1, 64), true
	case slog.KindDuration:
		return v.Duration().String(), true
	default:
		return "", false
	}
}

// diagErrStatus reduces a recorder error to a safe status tag; the error text
// (which may carry a path) is never logged.
func diagErrStatus(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, diagnostics.ErrClosed):
		return "closed"
	case errors.Is(err, diagnostics.ErrEventTooLarge):
		return "too_large"
	case errors.Is(err, diagnostics.ErrCapExceeded):
		return "cap"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "io"
	}
}

// diagHandler wraps the real slog handler: it forwards every record the base
// accepts and, only when the context carries a Trace and the message is
// allowlisted, mirrors a bounded runtime event into the recorder. Enabled lets
// Info reach this handler independent of the base level (so mirroring still
// works at LOG_LEVEL=warn), but Handle forwards to the base only when the base
// itself is enabled, so no Info line is unexpectedly emitted to the journal.
type diagHandler struct {
	base  slog.Handler
	rec   *diagnostics.Recorder
	attrs []slog.Attr
}

func newDiagHandler(base slog.Handler, rec *diagnostics.Recorder) slog.Handler {
	return &diagHandler{base: base, rec: rec}
}

func (h *diagHandler) Enabled(ctx context.Context, l slog.Level) bool {
	if l >= slog.LevelInfo {
		return true
	}
	return h.base.Enabled(ctx, l)
}

func (h *diagHandler) Handle(ctx context.Context, r slog.Record) error {
	h.capture(ctx, r)
	if !h.base.Enabled(ctx, r.Level) {
		return nil
	}
	return h.base.Handle(ctx, r)
}

func (h *diagHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := &diagHandler{base: h.base.WithAttrs(attrs), rec: h.rec}
	next.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return next
}

func (h *diagHandler) WithGroup(name string) slog.Handler {
	return &diagHandler{base: h.base.WithGroup(name), rec: h.rec, attrs: h.attrs}
}

func (h *diagHandler) capture(ctx context.Context, r slog.Record) {
	if h.rec == nil || r.Level < slog.LevelInfo || !diagRuntimeEvents[r.Message] {
		return
	}
	tr, ok := diagnostics.TraceFrom(ctx)
	if !ok {
		return
	}
	meta := make(map[string]string, 8)
	add := func(a slog.Attr) {
		if !diagAttrAllow[a.Key] {
			return
		}
		if v, ok := diagScalar(a.Value); ok {
			meta[a.Key] = v
		}
	}
	for _, a := range h.attrs {
		add(a)
	}
	r.Attrs(func(a slog.Attr) bool {
		add(a)
		return true
	})
	// Recheck forwarded attributes too: a safe key alone doesn't make its value safe.
	if meta["fetch_class"] != "" || meta["http_status"] != "" {
		code, _ := strconv.Atoi(meta["http_status"])
		class, code := tools.SafeFetchMetadata(meta["fetch_class"], code)
		delete(meta, "fetch_class")
		delete(meta, "http_status")
		if r.Message == "ai_tool_call" && meta["tool"] == "web_fetch" && meta["status"] == "error" && class != "" {
			meta["fetch_class"] = class
			if code != 0 {
				meta["http_status"] = strconv.Itoa(code)
			}
		}
	}
	ev := diagnostics.Event{Type: "runtime", Chat: tr.Chat, Sender: tr.Sender, RequestID: tr.RequestID, Command: tr.Command, Outcome: meta["outcome"], Meta: meta, Sensitive: tr.Sensitive}
	ev.Meta["event"] = r.Message
	if ev.Command == "" {
		ev.Command = meta["cmd"]
	}
	if len(tr.OriginalIDs) > 1 {
		ev.Meta["orig_ids"] = strings.Join(tr.OriginalIDs, ",")
	}
	if err := h.rec.Append(context.WithoutCancel(ctx), ev); err != nil {
		slog.New(h.base).Warn("diagnostic_append_failed", "type", "runtime", "status", diagErrStatus(err))
	}
}

// diagAppend is the single app-side append seam: a failed write is logged via
// the BASE logger with only a safe type/status, never surfaced to the caller and
// never allowed to change a runtime outcome.
func (a *App) diagAppend(ctx context.Context, ev diagnostics.Event) {
	rec := a.diag
	if rec == nil {
		return
	}
	if err := rec.Append(context.WithoutCancel(ctx), ev); err != nil {
		base := a.diagBase
		if base == nil {
			base = a.Logger
		}
		if base != nil {
			base.Warn("diagnostic_append_failed", "type", ev.Type, "status", diagErrStatus(err))
		}
	}
}

// traceForEnv derives the correlation Trace for one inbound envelope. Chat and
// Sender are privacy hashes; Sensitive carries the frame's privacy/credential
// verdict so outbound and runtime events inherit it. OriginalIDs starts with
// this frame's id so a coalesced burst can append its siblings.
func traceForEnv(env ingest.Envelope) diagnostics.Trace {
	return diagnostics.Trace{Chat: observability.HashSender(env.ChatJID), Sender: observability.HashSender(env.SenderJID), RequestID: env.MessageID, Command: env.Command, Sensitive: sensitiveInbound(env), OriginalIDs: []string{env.MessageID}}
}

// recordInbound stores one inbound interaction. A sensitive frame (view-once or
// a credential command) keeps no content; an ordinary frame keeps bounded
// text/caption/quote/button metadata, media metadata and the quote id only
// (never media bytes or a raw protobuf).
func (a *App) recordInbound(ctx context.Context, env ingest.Envelope, command string, extra map[string]string) {
	if a.diag == nil {
		return
	}
	tr := traceForEnv(env)
	ev := diagnostics.Event{Type: "inbound", Chat: tr.Chat, Sender: tr.Sender, RequestID: tr.RequestID, Command: command, Outcome: "received", Meta: map[string]string{}}
	if tr.Sensitive {
		ev.Sensitive = true
	} else {
		ev.Content = envelopeContent(env)
	}
	if env.Kind == ingest.KindReaction {
		ev.Meta["kind"] = "reaction"
		if env.ReactionEmoji != "" {
			ev.Meta["emoji"] = env.ReactionEmoji
		}
		if env.ReactionTargetID != "" {
			ev.Meta["reaction_target"] = env.ReactionTargetID
		}
	}
	if env.Media.Kind != ingest.MediaNone {
		ev.Meta["media"] = mediaKindLabel(env.Media.Kind)
		if env.Media.MimeType != "" {
			ev.Meta["media_mime"] = env.Media.MimeType
		}
		if env.Media.Size > 0 {
			ev.Meta["media_size"] = strconv.FormatUint(env.Media.Size, 10)
		}
		if env.Media.FileName != "" {
			ev.Meta["media_name"] = env.Media.FileName
		}
	}
	if env.Quoted != nil && env.Quoted.StanzaID != "" {
		ev.Meta["quote_id"] = env.Quoted.StanzaID
	}
	for k, v := range extra {
		ev.Meta[k] = v
	}
	if len(ev.Meta) == 0 {
		ev.Meta = nil
	}
	a.diagAppend(ctx, ev)
}

// recordInboundRetry stores a TRUE content-free marker for the one allowed retry
// of a failed frame: the same identity as the original, no Content, so a
// redelivery can never duplicate the stored message.
func (a *App) recordInboundRetry(ctx context.Context, env ingest.Envelope) {
	if a.diag == nil {
		return
	}
	tr := traceForEnv(env)
	ev := diagnostics.Event{Type: "inbound", Chat: tr.Chat, Sender: tr.Sender, RequestID: tr.RequestID, Command: env.Command, Outcome: "retry", Sensitive: tr.Sensitive, Meta: map[string]string{"retry": "1"}}
	a.diagAppend(ctx, ev)
}

// recordResolved stores a deferred interaction (custom trigger or auto content
// route) exactly once: full content on the first attempt, a content-free marker
// on the one allowed retry, and nothing when the frame was already captured at
// dedupe.
func (a *App) recordResolved(ctx context.Context, env ingest.Envelope, command string, extra map[string]string, alreadyRecorded, fresh bool) {
	if a.diag == nil || alreadyRecorded {
		return
	}
	if fresh {
		a.recordInbound(ctx, env, command, extra)
	} else {
		a.recordInboundRetry(ctx, env)
	}
}

// recordTerminal records a bounded runtime status for an admitted frame that was
// terminally handled BEFORE reaching the dispatcher (an early guard/route exit),
// so the interaction is not silently absent from the transcript. No-op when
// recording is off or the frame carries no Trace.
func (a *App) recordTerminal(ctx context.Context, env ingest.Envelope, outcome string) {
	if a.diag == nil {
		return
	}
	tr, ok := diagnostics.TraceFrom(ctx)
	if !ok {
		return
	}
	ev := diagnostics.Event{Type: "runtime", Chat: tr.Chat, Sender: tr.Sender, RequestID: tr.RequestID, Command: env.Command, Outcome: outcome}
	a.diagAppend(ctx, ev)
}

// envelopeContent projects an inbound envelope onto bounded message content. A
// quote carried behind a private wrapper (view-once/ephemeral) is never copied;
// its id survives only in Meta.
func envelopeContent(env ingest.Envelope) *diagnostics.Content {
	c := &diagnostics.Content{}
	if env.Kind == ingest.KindMessage {
		c.Text = env.RawText
	}
	if env.Quoted != nil && !ingest.HasPrivateWrapper(env.Quoted.RawQuoted) {
		q := &diagnostics.Quote{}
		if env.Quoted.Participant != "" {
			q.Sender = observability.HashSender(env.Quoted.Participant)
		}
		if env.Quoted.Text != "" {
			q.Text = env.Quoted.Text
		}
		if q.Text != "" || q.Sender != "" {
			c.Quote = q
		}
	}
	if c.Text == "" && c.Quote == nil {
		return nil
	}
	return c
}

// observeSend is the transport observer installed on the live Sender. It maps
// the real post-hook send (or prepare failure) onto one outbound event. A bot
// send with no originating Trace (scheduled reminder, welcome, call notice) is
// still recorded as an isolated outbound with the actual target hash and an
// "unsolicited" flag, never a fabricated user context. An unknown outcome
// (panic/ambiguous) is never shown as delivered.
func (a *App) observeSend(o wa.SendObservation) {
	a.panelSent(o)
	if a.diag == nil {
		return
	}
	ctx := o.Context
	if ctx == nil {
		ctx = context.Background()
	}
	tr, traced := diagnostics.TraceFrom(ctx)
	ev := diagnostics.Event{Type: "outbound", Meta: map[string]string{}}
	if traced {
		ev.Sender = tr.Sender
		ev.Command = tr.Command
		ev.RequestID = tr.RequestID
		ev.Sensitive = tr.Sensitive
		if len(tr.OriginalIDs) > 1 {
			ev.Meta["orig_ids"] = strings.Join(tr.OriginalIDs, ",")
		}
	}
	if !o.To.IsEmpty() {
		h := observability.HashSender(o.To.String())
		ev.Chat = h
		ev.Meta["target_hash"] = h
		if traced && tr.Chat != "" && tr.Chat != h {
			// Broadcast/mismatch: keep the ACTUAL chat and record the origin so
			// the transcript never attributes the send to the wrong chat.
			ev.Meta["origin_chat"] = tr.Chat
		}
	} else if traced {
		ev.Chat = tr.Chat
	}
	if !traced || tr.Sender == "" {
		ev.Meta["unsolicited"] = "1"
	}
	if o.AttemptedID != "" {
		// The caller-supplied id is an attempt hint, distinct from any ACK id.
		ev.Meta["attempted_id"] = o.AttemptedID
	}

	var snap *wa.SendSnapshot
	if o.Message != nil {
		snap = wa.SnapshotMessage(o.Message)
	}
	if snap != nil {
		ev.Meta["kind"] = snap.Kind
		if snap.FileName != "" {
			ev.Meta["file_name"] = snap.FileName
		}
		if snap.MimeType != "" {
			ev.Meta["mime"] = snap.MimeType
		}
		if snap.FileSize > 0 {
			ev.Meta["file_size"] = strconv.FormatUint(snap.FileSize, 10)
		}
		if snap.Count > 0 {
			ev.Meta["count"] = strconv.Itoa(snap.Count)
		}
		if snap.RelatedID != "" {
			ev.Meta["related_id"] = snap.RelatedID
		}
		if snap.Quote != nil {
			if snap.Quote.ID != "" {
				ev.Meta["quote_id"] = snap.Quote.ID
			}
			if snap.Quote.Unverified {
				ev.Meta["quote_unverified"] = "1"
			}
		}
		if snap.Interactive != nil && snap.Interactive.Footer != "" {
			ev.Meta["footer"] = snap.Interactive.Footer
		}
		if snap.ViewOnce {
			ev.Meta["view_once"] = "1"
		}
		if snap.Ephemeral {
			ev.Meta["ephemeral"] = "1"
		}
		if snap.ContentOmitted {
			ev.Meta["content_omitted"] = "1"
		}
		if snap.Truncated {
			ev.Truncated = true
		}
		if snap.ViewOnce && snap.Kind == "view_once" {
			ev.Sensitive = true // real view-once media/text: never store content
		}
		if !ev.Sensitive {
			ev.Content = snapshotContent(snap)
		}
	}
	if o.Media != nil && o.Media.Truncated {
		ev.Truncated = true
	}
	if o.Pack != nil && o.Pack.Truncated {
		ev.Truncated = true
	}

	switch {
	case o.Phase == wa.SendPhasePrepare:
		ev.Outcome = "prepare_error"
		if o.Err != nil {
			ev.Error = o.Err.Error()
		}
		if o.Media != nil {
			ev.Meta["kind"] = string(o.Media.Kind)
			if o.Media.MimeType != "" {
				ev.Meta["mime"] = o.Media.MimeType
			}
			if o.Media.FileName != "" {
				ev.Meta["file_name"] = o.Media.FileName
			}
			if o.Media.Size > 0 {
				ev.Meta["size"] = strconv.Itoa(o.Media.Size)
			}
			if o.Media.PTT {
				ev.Meta["ptt"] = "1"
			}
			if !ev.Sensitive && o.Media.Caption != "" && ev.Content == nil {
				ev.Content = &diagnostics.Content{Caption: o.Media.Caption}
			}
		}
		if o.Pack != nil {
			if o.Pack.Name != "" {
				ev.Meta["pack_name"] = o.Pack.Name
			}
			if o.Pack.Count > 0 {
				ev.Meta["pack_count"] = strconv.Itoa(o.Pack.Count)
			}
			if o.Pack.FileSize > 0 {
				ev.Meta["pack_size"] = strconv.FormatInt(o.Pack.FileSize, 10)
			}
		}
	case o.Unknown || wa.IsSendAmbiguous(o.Err):
		// Delivery is not provable: never a false "sent".
		ev.Outcome = "unknown"
		if o.Err != nil {
			ev.Error = o.Err.Error()
		}
		if wa.IsSendAmbiguous(o.Err) {
			ev.Meta["ambiguous"] = "1"
		}
	case o.Err != nil:
		ev.Outcome = "error"
		ev.Error = o.Err.Error()
	case o.Result.ID == "":
		// A nil error with no ACK id is not proof of delivery.
		ev.Outcome = "accepted_without_id"
	default:
		ev.Outcome = "sent"
	}
	if o.Result.ID != "" {
		ev.MessageID = string(o.Result.ID)
		ev.Meta["msg_id"] = ev.MessageID
	}
	if dispatch.IsProgress(ctx) {
		ev.Meta["progress"] = "1"
	}
	if cmd, ok := dispatch.BotActionCommand(ctx); ok {
		ev.Meta["bot_action"] = cmd
	}
	if len(ev.Meta) == 0 {
		ev.Meta = nil
	}
	a.diagAppend(ctx, ev)
}

// snapshotContent copies only the whitelisted snapshot fields; media bytes,
// keys, thumbnails and CDN paths never exist in a SendSnapshot.
func snapshotContent(s *wa.SendSnapshot) *diagnostics.Content {
	if s == nil {
		return nil
	}
	c := &diagnostics.Content{Text: s.Text, Caption: s.Caption}
	if s.Quote != nil && s.Quote.Text != "" {
		c.Quote = &diagnostics.Quote{Text: s.Quote.Text}
	}
	if s.Interactive != nil {
		if c.Text == "" {
			c.Text = s.Interactive.Body
		}
		if c.Caption == "" && s.Interactive.Header != "" {
			c.Caption = s.Interactive.Header
		}
		for _, b := range s.Interactive.Buttons {
			c.Buttons = append(c.Buttons, diagnostics.Button{ID: b.ID, Label: b.Label})
		}
	}
	if c.Text == "" && c.Caption == "" && c.Quote == nil && len(c.Buttons) == 0 {
		return nil
	}
	return c
}

// withTraceCtx re-attaches a captured Trace to a scheduler worker context. The
// worker runs on a fresh context, so the trace must be injected before the job.
func withTraceCtx(fn func(context.Context), tr diagnostics.Trace) func(context.Context) {
	if fn == nil {
		return nil
	}
	return func(ctx context.Context) { fn(diagnostics.WithTrace(ctx, tr)) }
}

func mediaKindLabel(k ingest.MediaKind) string {
	switch k {
	case ingest.MediaImage:
		return "image"
	case ingest.MediaVideo:
		return "video"
	case ingest.MediaGif:
		return "gif"
	case ingest.MediaSticker:
		return "sticker"
	case ingest.MediaAnimatedSticker:
		return "animated_sticker"
	case ingest.MediaAudio:
		return "audio"
	case ingest.MediaVoiceNote:
		return "voice"
	case ingest.MediaDocument:
		return "document"
	case ingest.MediaContact:
		return "contact"
	case ingest.MediaLocation:
		return "location"
	default:
		return ""
	}
}
