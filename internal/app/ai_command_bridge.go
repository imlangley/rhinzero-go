package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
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
	if req.URL != "" && !aiURLInSource(env, req.URL) {
		return a.aiActionNoWork(ctx, dispatcher, env, "URL aksi harus berasal dari pesan atau kutipan yang kamu kirim.")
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
	if draft, ok := aiPersonalDraft(req, aiSourceText(env)); ok {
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
	inv := dispatch.NestedInvocation{Command: req.Command, RawArgs: req.RawArgs, Args: req.Args}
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
	res := dispatcher.ExecuteNested(ctx, inv, time.Now())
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
	return ai.ToolResult{Terminal: true, Content: "Confirmed action delivered: " + req.Source}, nil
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

// aiSourceText is the trusted current-message text: the typed command args when
// this is a command, otherwise the raw plain text. It never includes quoted,
// document, transcript or history text, so those cannot grant/deny a draft.
func aiSourceText(env ingest.Envelope) string {
	if strings.TrimSpace(env.Command) != "" {
		return strings.TrimSpace(env.RawArgs)
	}
	return strings.TrimSpace(env.RawText)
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
