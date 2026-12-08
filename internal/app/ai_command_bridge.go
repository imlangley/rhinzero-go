package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func (a *App) executeAICommand(ctx context.Context, deps *commands.Deps, dispatcher *dispatch.Dispatcher, outputs *commands.AIOutputs, tc ai.ToolContext, req actions.Request) (ai.ToolResult, error) {
	env, ok := dispatch.ReplyEnvelope(ctx)
	if !ok || !dispatch.IsAdmitted(ctx) || env.ChatJID != tc.ChatJID || env.SenderJID != tc.SenderJID || env.IsGroup != tc.IsGroup {
		return ai.ToolResult{Terminal: true, IsError: true}, errors.New("app: action requires its admitted source frame")
	}
	if dispatcher == nil || deps == nil {
		return ai.ToolResult{Terminal: true, IsError: true}, errors.New("app: action dispatcher unavailable")
	}
	// A trusted reference replaces a model URL/text: resolve it server-side and
	// re-check chat/requester/expiry before any child work. An absent,
	// expired, foreign or incompatible reference is an explicit no-work (one
	// hint, full refund), never a hidden conversion or a model path.
	if req.Ref != "" {
		if strings.HasPrefix(req.Ref, "input:") {
			n, _ := strconv.Atoi(strings.TrimPrefix(req.Ref, "input:"))
			sources := dispatch.BurstSourcesFromContext(ctx)
			if n < 1 || n > len(sources) || !envelopeCarriesConsumed(sources[n-1], req.RefConsumes) {
				return a.aiActionNoWork(ctx, dispatcher, env, "input media itu tidak tersedia atau tidak cocok untuk aksi ini.")
			}
			source := burstActionSource(sources[n-1])
			ctx = dispatch.WithTrustedInput(ctx, dispatch.TrustedInput{Source: &source})
		} else {
			resolved, ok, err := a.resolveActionRef(ctx, env, req)
			if err != nil {
				return ai.ToolResult{Terminal: true, IsError: true}, fmt.Errorf("app: resolve action ref: %w", err)
			}
			if !ok {
				return a.aiActionNoWork(ctx, dispatcher, env, "referensi hasil yang kamu maksud nggak ada, sudah kedaluwarsa, atau nggak cocok buat aksi ini.")
			}
			if resolved.media != nil {
				// Exact produced bytes for a same-turn consumer. The source page URL
				// is deliberately NOT used here: a page URL is not the media bytes.
				// A trusted input overlay supplies the child's media source without
				// touching the parent identity or the outbound quote; the bytes ride
				// the separate adapter read seam. The consumer keeps its own args.
				if mi, ok := artifactMediaInfo(*resolved.media); ok {
					ctx = dispatch.WithTrustedInput(ctx, dispatch.TrustedInput{Media: &mi})
				}
				ctx = withResolvedMedia(ctx, *resolved.media)
				req.URL = ""
			} else {
				req, err = actions.ResolvePayload(req, resolved.value)
				if err != nil {
					return a.aiActionNoWork(ctx, dispatcher, env, "hasil itu tidak cocok dengan format input aksi ini; belum ada aksi lanjutan yang dijalankan.")
				}
			}
		}
	}
	// A media consumer with no explicit ref may still have a trusted input in the
	// burst: the anchor's own media rides the child envelope, or a SOLE sibling
	// carries a compatible media. Two or more compatible sources is ambiguous and
	// must be named with a ref — never guessed. The overlay changes only the
	// child's media source, not the parent identity or outbound quote.
	if req.Ref == "" && mediaConsumer(req.RefConsumes) {
		in, ok, ambiguous := selectTrustedMediaInput(env, dispatch.BurstSourcesFromContext(ctx), req.RefConsumes)
		if ambiguous {
			return a.aiActionNoWork(ctx, dispatcher, env, "ada beberapa media di kiriman ini; sebutkan yang mana yang mau dipakai (mis. media pertama/kedua atau yang dikutip).")
		}
		if ok {
			ctx = dispatch.WithTrustedInput(ctx, in)
		}
	}
	if req.Ref == "" && req.URL != "" && !aiURLInSource(env, req.URL) {
		return a.aiActionNoWork(ctx, dispatcher, env, "URL aksi harus berasal dari pesan atau kutipan yang kamu kirim.")
	}
	if req.Source == "image_source_chooser" {
		req.Config = aiChooserConfigWithAmount(req)
	}
	// NekosAPI serves anime neko/catgirl art; a real-cat request must not be
	// answered with it. Explicit `.neko` and a user-picked chooser never reach
	// this bridge.
	if aiNekoRealCatQuery(req, aiTurnUserText(env)) {
		return a.aiActionNoWork(ctx, dispatcher, env, "NekosAPI cuma punya gambar neko/anime, bukan kucing asli. Untuk kucing asli, pakai .openimg atau .gis ya.")
	}
	if req.Output {
		if outputs == nil || dispatcher.Reply == nil {
			return a.aiActionNoWork(ctx, dispatcher, env, "Pilihan output AI belum siap.")
		}
		outCmd := req.OutputCommand
		switch req.Source {
		case "download_choice", "download_platform_list":
			// Source declares these as send_button/send_list, but the runtime
			// owns their fixed choice payload and the trusted source URL.
			outCmd = req.Source
		}
		terminal, err := outputs.Execute(ctx, dispatcher.Reply, env, commands.AIOutputRequest{
			Command: outCmd, Msg: req.Message, Cfg: req.Config,
		})
		if err != nil {
			return ai.ToolResult{Terminal: true, IsError: true}, fmt.Errorf("app: ai output: %w", err)
		}
		if terminal {
			dispatch.RecordEffect(ctx)
			return ai.ToolResult{Terminal: true, Content: "Output delivered: " + req.OutputCommand}, nil
		}
		// Short plain answer: the model's message is the deliverable.
		if strings.TrimSpace(req.Message) == "" {
			return a.aiActionNoWork(ctx, dispatcher, env, "Jawaban AI kosong.")
		}
		if err := dispatcher.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, req.Message); err != nil {
			return ai.ToolResult{Terminal: true, IsError: true}, fmt.Errorf("app: ai output text: %w", err)
		}
		dispatch.RecordEffect(ctx)
		return ai.ToolResult{Terminal: true, Content: "Answer delivered"}, nil
	}
	if isAIGroupMutation(req.Source) { // Privileged actions wait for a one-tap user confirmation scoped to the
		// chat+clicker; a model-supplied confirm flag never authorizes them.
		if deps.Confirms == nil {
			return a.aiActionNoWork(ctx, dispatcher, env, "Konfirmasi aksi grup belum tersedia, coba lagi nanti.")
		}
		inv := dispatch.NestedInvocation{Command: req.Command, RawArgs: req.RawArgs, Args: req.Args}
		switch req.Source {
		case "kick", "add", "promote", "demote":
			// The click envelope has no mention/quote, so the resolved target is
			// stored now and passed as the child's trusted argument.
			target, ok := aiTrustedTarget(env, req.Target)
			if !ok {
				return a.aiActionNoWork(ctx, dispatcher, env, "Tag atau kutip member yang mau di-"+req.Source+" dulu ya.")
			}
			inv = dispatch.NestedInvocation{Command: req.Command, RawArgs: req.RawArgs, Args: []string{target}}
		}
		if err := deps.Confirms.Offer(ctx, dispatcher.Reply, env, aiConfirmGroupPrompt(req),
			"aksi grup jalan setelah kamu tap", "Ya, jalankan", commands.ConfirmPayload{Kind: "group_action", Inv: inv}); err != nil {
			return ai.ToolResult{Terminal: true, IsError: true}, fmt.Errorf("app: confirm group action: %w", err)
		}
		return ai.ToolResult{Terminal: true, Content: "confirmation sent"}, nil
	}
	// v1 aiCommandSanitize: a draft-only/preview personal request becomes a
	// truthful plain draft. It must never reach the child command, so no row is
	// persisted, no child lease is taken, and there is no second synthesis.
	if draft, ok := aiPersonalDraft(req, aiTurnUserText(env)); ok {
		if dispatcher.Reply == nil {
			return ai.ToolResult{Terminal: true, IsError: true}, errors.New("app: draft reply transport unavailable")
		}
		if err := dispatcher.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, draft); err != nil {
			// The draft is the only deliverable; never replay it ambiguously.
			dispatch.MarkNoRetry(ctx)
			return ai.ToolResult{Terminal: true, IsError: true}, fmt.Errorf("app: personal draft reply: %w", err)
		}
		dispatch.RecordEffect(ctx)
		return ai.ToolResult{Terminal: true, Content: "draft delivered"}, nil
	}
	inv := aiActionInvocation(req)
	if aiNSFWSearchIntent(req) {
		if deps.Confirms == nil {
			return a.aiActionNoWork(ctx, dispatcher, env, "Konfirmasi pencarian NSFW belum tersedia, coba lagi nanti.")
		}
		confirmed := inv
		confirmed.RawArgs = strings.TrimSpace("--confirm " + confirmed.RawArgs)
		confirmed.Args = strings.Fields(confirmed.RawArgs)
		if err := deps.Confirms.Offer(ctx, dispatcher.Reply, env, aiNSFWSearchPrompt(req.Source),
			"pencarian NSFW jalan setelah kamu tap", "Ya, cari",
			commands.ConfirmPayload{Kind: "image_search", Inv: confirmed}); err != nil {
			return ai.ToolResult{Terminal: true, IsError: true}, fmt.Errorf("app: confirm nsfw search: %w", err)
		}
		return ai.ToolResult{Terminal: true, Content: "confirmation sent"}, nil
	}
	if req.Source == "voice" {
		ctx = commands.AIVoiceContext(ctx)
	}
	if len(req.Gen) > 0 {
		var options ai.ImageGenerationOptions
		if err := json.Unmarshal(req.Gen, &options); err != nil {
			return a.aiActionNoWork(ctx, dispatcher, env, "Opsi gambar AI tidak valid.")
		}
		normalized, err := ai.NormalizeImageGeneration(&options)
		if err != nil {
			return a.aiActionNoWork(ctx, dispatcher, env, "Opsi gambar AI tidak valid.")
		}
		ctx = ai.WithImageGeneration(ctx, *normalized)
	}
	ctx = ai.WithArtifactCapture(ctx, req.Produces)
	res := dispatcher.ExecuteNested(dispatch.SuppressFailureFeedback(ctx), inv, time.Now())
	if req.Source == "voice" {
		a.aiVoice.record(env.ChatJID, env.SenderJID, res.Err, time.Now())
	}
	if res.MediaFailed {
		// The outer AI lease is not a second media lease: its refund is full;
		// the child pipeline already applied the action's media refund ratio.
		if res.Err == nil {
			res.Err = errors.New("app: action media failure")
		}
	}
	if res.Err != nil || res.Result == dispatch.ResultFailed {
		err := res.Err
		if err == nil {
			err = errors.New("app: nested action failed")
		}
		return ai.ToolResult{Terminal: true, IsError: true}, fmt.Errorf("app: execute action: %w", err)
	}
	if res.Usage || res.Result == dispatch.ResultGuardRejected || res.Result == dispatch.ResultInsufficientCredits || res.Result == dispatch.ResultUnknownCommand {
		return ai.ToolResult{Terminal: true, NoWork: true, IsError: true}, nil
	}
	if !res.EffectDone {
		return ai.ToolResult{Terminal: true, IsError: true}, errors.New("app: action completed without an effect")
	}
	result := ai.ToolResult{Terminal: true, Content: "Confirmed action delivered: " + req.Source, Continue: req.Continue}
	return result, nil
}

// aiResolvedRef is one trusted value resolved from a durable W4 result reference
// or an in-turn artifact handle.
type aiResolvedRef struct {
	kind  string // url/text or a media kind (image/video/audio/document/sticker)
	value string
	// media is set only for an in-turn produced media handle (exact bytes), never
	// for a durable source-page URL, which must not be treated as media bytes.
	media *ai.Artifact
}

// resolveActionRef maps a model reference token onto a trusted value:
//   - "quote": the durable result ref anchored to the exact quoted bot message;
//   - "item:N": the Nth live durable result ref for this chat+requester;
//   - "prev"/"artifact:<id>": a turn-scoped handle a prior stage produced.
//
// Every path is chat+requester scoped (the store filters in SQL; the registry
// re-checks) and only yields a value whose kind the action declared it consumes.
func (a *App) resolveActionRef(ctx context.Context, env ingest.Envelope, req actions.Request) (aiResolvedRef, bool, error) {
	ref := strings.TrimSpace(req.Ref)
	if ref == "" {
		return aiResolvedRef{}, false, nil
	}
	consumes := func(kind string) bool {
		for _, k := range req.RefConsumes {
			if k == kind {
				return true
			}
		}
		return false
	}
	switch {
	case ref == "quote":
		if env.Quoted == nil || env.Quoted.StanzaID == "" || a.Store == nil {
			return aiResolvedRef{}, false, nil
		}
		refs, err := a.Store.ResultRefsForMessage(ctx, env.ChatJID, env.SenderJID, env.Quoted.StanzaID)
		if err != nil {
			return aiResolvedRef{}, false, err
		}
		if len(refs) > 0 {
			if v, ok := aiRefValue(refs[0], consumes); ok {
				return v, true, nil
			}
		}
		return aiResolvedRef{}, false, nil
	case strings.HasPrefix(ref, "item:"):
		if a.Store == nil {
			return aiResolvedRef{}, false, nil
		}
		n, err := strconv.Atoi(strings.TrimPrefix(ref, "item:"))
		if err != nil || n < 1 {
			return aiResolvedRef{}, false, nil
		}
		refs, err := a.Store.ListResultRefs(ctx, env.ChatJID, env.SenderJID)
		if err != nil {
			return aiResolvedRef{}, false, err
		}
		if env.Quoted != nil && env.Quoted.StanzaID != "" {
			refs, err = a.Store.ResultRefsForMessage(ctx, env.ChatJID, env.SenderJID, env.Quoted.StanzaID)
			if err != nil {
				return aiResolvedRef{}, false, err
			}
		}
		for _, r := range refs {
			if r.ItemOrdinal != n {
				continue
			}
			if v, ok := aiRefValue(r, consumes); ok {
				return v, true, nil
			}
			return aiResolvedRef{}, false, nil // never substitute an older search for the newest matching ordinal
		}
		return aiResolvedRef{}, false, nil
	case ref == "prev", strings.HasPrefix(ref, "artifact:"):
		reg, ok := ai.ArtifactRegistryFrom(ctx)
		if !ok {
			return aiResolvedRef{}, false, nil
		}
		var art ai.Artifact
		if ref == "prev" {
			art, ok = reg.TakeNewestMatching(env.ChatJID, env.SenderJID, time.Now(), func(k ai.ArtifactKind) bool {
				return consumes(string(k))
			})
		} else {
			art, ok = reg.Take(strings.TrimPrefix(ref, "artifact:"), env.ChatJID, env.SenderJID, time.Now())
		}
		if !ok || !consumes(string(art.Kind)) {
			return aiResolvedRef{}, false, nil
		}
		// Produced bytes (media) take priority; a source-page URL is never a
		// stand-in for bytes. Only url/text artifacts carry a Value.
		if len(art.Bytes) > 0 {
			return aiResolvedRef{kind: string(art.Kind), media: &art}, true, nil
		}
		if strings.TrimSpace(art.Value) == "" {
			return aiResolvedRef{}, false, nil
		}
		return aiResolvedRef{kind: string(art.Kind), value: art.Value}, true, nil
	}
	return aiResolvedRef{}, false, nil
}

// selectTrustedMediaInput chooses the child input source for a media-consuming
// action that carried no explicit ref. It counts DISTINCT compatible media
// sources (a shared quoted leaf across siblings is ONE source). Zero → no
// overlay (the child fails closed on its own); one that is the anchor → no
// overlay (already in the child envelope); one sibling → overlay it; two or more
// distinct sources is ambiguous (no anchor guess) and the caller asks for an
// explicit reference.
func selectTrustedMediaInput(env ingest.Envelope, siblings []ingest.Envelope, consumes []string) (dispatch.TrustedInput, bool, bool) {
	type source struct {
		env      ingest.Envelope
		isAnchor bool
	}
	seen := make(map[string]bool)
	var sources []source
	add := func(e ingest.Envelope, isAnchor bool) {
		if len(siblings) > 1 && (e.ChatJID != env.ChatJID || e.SenderJID != env.SenderJID) {
			return
		}
		if len(siblings) > 1 {
			e = burstActionSource(e)
		}
		if !envelopeCarriesConsumed(e, consumes) {
			return
		}
		key := mediaSourceKey(e)
		if seen[key] {
			return
		}
		seen[key] = true
		sources = append(sources, source{env: e, isAnchor: isAnchor})
	}
	add(env, true)
	for _, sib := range siblings {
		if sib.MessageID == env.MessageID {
			continue
		}
		add(sib, false)
	}
	switch len(sources) {
	case 0:
		return dispatch.TrustedInput{}, false, false
	case 1:
		if sources[0].isAnchor && len(siblings) <= 1 {
			return dispatch.TrustedInput{}, false, false
		}
		src := sources[0].env
		return dispatch.TrustedInput{Source: &src}, true, false
	default:
		return dispatch.TrustedInput{}, false, true
	}
}

func burstActionSource(env ingest.Envelope) ingest.Envelope {
	if env.Media.Kind != ingest.MediaNone {
		env.Quoted = nil
	}
	return env
}

// mediaSourceKey identifies the actual media leaf a source carries: a quoted
// leaf is shared by stanza id, an attached leaf by message id. Two frames that
// reference the same quote therefore collapse to ONE source.
func mediaSourceKey(e ingest.Envelope) string {
	if e.Quoted != nil && e.Quoted.Media.Kind != ingest.MediaNone && e.Quoted.StanzaID != "" {
		return "quote:" + e.Quoted.StanzaID
	}
	return "msg:" + e.MessageID
}

// aiRefValue extracts a consumable value from one durable ref, preferring a
// public URL for URL consumers and the stored summary for text consumers. A
// ref lacking the needed field is incompatible (no hidden conversion).
func aiRefValue(r store.ResultRef, consumes func(string) bool) (aiResolvedRef, bool) {
	if consumes("url") {
		if u := strings.TrimSpace(r.SourceURL); u != "" && aiActionURLKey(u) != "" {
			return aiResolvedRef{kind: "url", value: u}, true
		}
	}
	if consumes("text") {
		if s := strings.TrimSpace(r.Summary); s != "" {
			return aiResolvedRef{kind: "text", value: s}, true
		}
	}
	return aiResolvedRef{}, false
}

// aiActionInvocation maps the validated action to the child command. The
// structured amount wins over any legacy --geser still present in the query
// text, so V1-style callers keep working without controlling the new field.
func aiActionInvocation(req actions.Request) dispatch.NestedInvocation {
	inv := dispatch.NestedInvocation{Command: req.Command, RawArgs: req.RawArgs, Args: req.Args}
	if amount, ok := aiActionSearchAmount(req); ok {
		inv.RawArgs = strings.TrimSpace(fmt.Sprintf("--geser %d %s", amount, inv.RawArgs))
		inv.Args = strings.Fields(inv.RawArgs)
	}
	return inv
}

// aiActionSearchAmount reads the model's explicit image count. Presence is
// distinguished from omission: an omitted field leaves the command default,
// while a present integer is clamped to the command layer's 1..MaxAmount rule.
// Config is canonical from Build: non-integer types are rejected there and a
// numeric string is already an integer (V1's parseInt behavior).
func aiActionSearchAmount(req actions.Request) (int, bool) {
	var cfg struct {
		Amount *int64 `json:"amount"`
	}
	if len(req.Config) == 0 || json.Unmarshal(req.Config, &cfg) != nil || cfg.Amount == nil {
		return 0, false
	}
	amount := *cfg.Amount
	if amount < 1 {
		amount = 1
	}
	if amount > search.MaxAmount {
		amount = search.MaxAmount
	}
	return int(amount), true
}

// aiChooserConfigWithAmount folds the validated chooser amount into the pending
// query (field wins over any legacy --geser) so the selected source delivers N.
func aiChooserConfigWithAmount(req actions.Request) json.RawMessage {
	amount, ok := aiActionSearchAmount(req)
	if !ok {
		return req.Config
	}
	var cfg struct {
		Msg    string `json:"msg"`
		Query  string `json:"query"`
		Footer string `json:"footer"`
	}
	if json.Unmarshal(req.Config, &cfg) != nil || strings.TrimSpace(cfg.Query) == "" {
		return req.Config
	}
	cfg.Query = aiQueryWithGeser(cfg.Query, amount)
	raw, err := json.Marshal(cfg)
	if err != nil {
		return req.Config
	}
	return raw
}

// aiQueryWithGeser drops the legacy --geser token and appends the structured
// count exactly once, so the child parses one authoritative count.
func aiQueryWithGeser(query string, amount int) string {
	fields := strings.Fields(query)
	clean := make([]string, 0, len(fields)+2)
	for i := 0; i < len(fields); i++ {
		switch {
		case strings.EqualFold(fields[i], "--geser"):
			if i+1 < len(fields) {
				if _, err := strconv.Atoi(fields[i+1]); err == nil {
					i++
				}
			}
		case strings.HasPrefix(strings.ToLower(fields[i]), "--geser="):
		default:
			clean = append(clean, fields[i])
		}
	}
	return strings.Join(clean, " ") + " --geser " + strconv.Itoa(amount)
}

// aiNSFWSearchIntent reports a model-emitted explicit-content search request.
// pixiv_nsfw is NSFW by definition; danbooru/waifu need the legacy --nsfw flag.
func aiNSFWSearchIntent(req actions.Request) bool {
	if req.Output {
		return false
	}
	return aiNSFWQueryIntent(req.Source, req.RawArgs)
}

// aiNSFWQueryIntent is the shared source+query check for the direct action and
// the picked-source resume path. Only the two legacy shapes count; a model or
// user string can never turn into --confirm here.
func aiNSFWQueryIntent(source, query string) bool {
	switch source {
	case "pixiv_nsfw":
		return true
	case "danbooru", "waifu":
		for _, token := range strings.Fields(strings.ToLower(query)) {
			if token == "--nsfw" {
				return true
			}
		}
	}
	return false
}

// aiNSFWSearchPrompt names the provider and the explicit nature of the content.
func aiNSFWSearchPrompt(source string) string {
	switch source {
	case "pixiv_nsfw":
		return "Cari karya Pixiv NSFW (R-18/eksplisit)?"
	case "danbooru":
		return "Cari Danbooru mode NSFW (konten eksplisit)?"
	case "waifu":
		return "Cari Waifu.im mode NSFW (konten eksplisit)?"
	}
	return "Pencarian NSFW?"
}

// aiNekoRealCatQuery reports a model-emitted `.neko` action for an
// unambiguous real-cat subject. The sender's own wording wins when it mentions
// cats at all; the model query is only the fallback signal.
func aiNekoRealCatQuery(req actions.Request, userText string) bool {
	if req.Source != "neko" {
		return false
	}
	if aiCatMention(userText) {
		return aiRealCatOnly(userText)
	}
	var cfg struct {
		Query string `json:"query"`
	}
	_ = json.Unmarshal(req.Config, &cfg)
	return aiRealCatOnly(cfg.Query)
}

var (
	aiRealCatWords  = regexp.MustCompile(`(?i)\b(?:kucing(?:nya)?|cats?|kitt(?:en|ens|y|ies))\b`)
	aiAnimeCatWords = regexp.MustCompile(`(?i)\b(?:neko|catgirls?|anime|waifu|manga|chibi|kawaii|fanart)\b|cat\s+girls?`)
)

func aiCatMention(text string) bool {
	return aiRealCatWords.MatchString(text) || aiAnimeCatWords.MatchString(text)
}

// aiRealCatOnly is the narrow classifier: a real-cat word and no anime/catgirl
// marker in the same text. Ambiguous or anime wording stays allowed.
func aiRealCatOnly(text string) bool {
	return aiRealCatWords.MatchString(text) && !aiAnimeCatWords.MatchString(text)
}

func (a *App) aiActionNoWork(ctx context.Context, dispatcher *dispatch.Dispatcher, env ingest.Envelope, hint string) (ai.ToolResult, error) {
	if dispatcher.Reply == nil {
		return ai.ToolResult{Terminal: true, IsError: true}, errors.New("app: action reply transport unavailable")
	}
	if err := dispatcher.Reply.ReplyText(dispatch.ProgressContext(ctx), env.ChatJID, env.MessageID, env.SenderJID, hint); err != nil {
		dispatch.MarkNoRetry(ctx)
		return ai.ToolResult{Terminal: true, IsError: true}, fmt.Errorf("app: action usage reply: %w", err)
	}
	return ai.ToolResult{Terminal: true, NoWork: true, IsError: true}, nil
}

func aiTrustedTarget(env ingest.Envelope, hint string) (string, bool) {
	hint = strings.TrimSpace(hint)
	var candidates []string
	candidates = append(candidates, env.MentionedJIDs...)
	if env.Quoted != nil {
		candidates = append(candidates, env.Quoted.Participant, env.QuotedParticipantAlt)
	}
	for _, raw := range candidates {
		jid := credits.CanonicalUserJID(raw)
		if jid == "" {
			continue
		}
		if hint == jid || (strings.HasSuffix(jid, "@s.whatsapp.net") && strings.TrimPrefix(hint, "@") == strings.TrimSuffix(jid, "@s.whatsapp.net")) {
			return jid, true
		}
	}
	return "", false
}

func isAIGroupMutation(source string) bool {
	switch source {
	case "kick", "add", "promote", "demote", "opengroup", "closegroup", "setdesc", "setname", "hidetag", "toggle", "resetlink":
		return true
	}
	return false
}

// aiConfirmGroupPrompt names the action without echoing JIDs/LIDs. Only the
// setname/setdesc value is shown, sanitized and capped.
func aiConfirmGroupPrompt(req actions.Request) string {
	switch req.Source {
	case "setname", "setdesc":
		val := aiConfirmValue(strings.Join(req.Args, " "))
		if val != "" {
			return "Ubah " + map[string]string{"setname": "nama", "setdesc": "deskripsi"}[req.Source] + " grup jadi: " + val + "?"
		}
	case "kick", "add", "promote", "demote":
		return "Yakin mau " + req.Source + " member yang kamu tag/kutip?"
	}
	return "Yakin mau jalankan " + req.Source + " di grup ini?"
}

// aiPersonalDraft ports v1 coerceDraftOnlyPersonalCommand for the two personal
// sources. The model's own message/confirm fields never decide this.
func aiPersonalDraft(req actions.Request, userText string) (string, bool) {
	if req.Source != "remind" && req.Source != "checklist" {
		return "", false
	}
	var cfg struct {
		Action   string   `json:"action"`
		Title    string   `json:"title"`
		Duration string   `json:"duration"`
		Text     string   `json:"text"`
		Items    []string `json:"items"`
	}
	if len(req.Config) > 0 {
		if err := json.Unmarshal(req.Config, &cfg); err != nil {
			return "", false
		}
	}
	if !strings.EqualFold(strings.TrimSpace(cfg.Action), "preview") && !ai.LooksLikeDraftOnlyRequest(userText) {
		return "", false
	}
	return ai.PersonalDraftMessage(req.Source, cfg.Title, cfg.Duration, cfg.Text, cfg.Items), true
}

func aiConfirmValue(v string) string {
	v = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, strings.TrimSpace(v))
	v = strings.Join(strings.Fields(v), " ")
	if r := []rune(v); len(r) > 80 {
		v = string(r[:80])
	}
	return v
}
