// ai_output.go — F7c output interfaces for AI tool results (v1
// helpers/interactive.js:2070-2135,2315-2367,2395+, imageSourceFlow.js,
// aiAnswerDeliveryFlow.js). All choices are opaque, chat+actor scoped, one-shot
// and RAM-only: a restart expires them safely. A model-supplied id is never
// executed as a command — only the semantic label reaches the resume callback.
package commands

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	"go.mau.fi/whatsmeow"
)

const (
	aiOutputChoiceTTL    = 10 * time.Minute
	aiOutputMaxChoices   = 64
	aiOutputMaxButtons   = 3
	aiOutputRowTitleRune = 24
	aiOutputMaxText      = 120_000
	aiOutputMaxFiles     = 40
	aiOutputMaxBytes     = 180_000
	aiOutputMaxPath      = 240
)

// AIOutputRequest is the source-shaped tool result: cmd, msg and opaque cfg.
// The parent action layer can build it from a trusted admitted command.
type AIOutputRequest struct {
	Command string
	Msg     string
	Cfg     json.RawMessage
}

type aiOutputCfg struct {
	Msg        string            `json:"msg"`
	Footer     string            `json:"footer"`
	Title      string            `json:"title"`
	ButtonText string            `json:"buttonText"`
	Buttons    []aiOutputButton  `json:"buttons"`
	Sections   []aiOutputSection `json:"sections"`
	Query      string            `json:"query"`
	Delivery   *aiOutputDelivery `json:"delivery"`
	VoiceLimit int               `json:"voiceLimit"`
}

type aiOutputButton struct {
	DisplayText string `json:"displayText"`
	ID          string `json:"id"`
}

type aiOutputRow struct {
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	ID          string `json:"id"`
}

type aiOutputSection struct {
	Title          string        `json:"title"`
	HighlightLabel string        `json:"highlight_label,omitempty"`
	Rows           []aiOutputRow `json:"rows"`
}

// aiListChoice is one normalized selectable row kept for the native list and
// the complete text fallback. title is also the semantic label for resume.
type aiListChoice struct {
	title, description, kind, query string
}

type aiListSection struct {
	title, highlightLabel string
	rows                  []aiListChoice
}

// aiListSpec is the immutable full-list state for one output surface.
type aiListSpec struct {
	title, body, button, footer string
	sections                    []aiListSection
}

type aiOutputDelivery struct {
	Offer     bool             `json:"offer"`
	OfferText string           `json:"offerText"`
	Prompt    string           `json:"prompt"`
	Title     string           `json:"title"`
	FileName  string           `json:"fileName"`
	Files     []aiOutputFileIn `json:"files"`
}

type aiOutputFileIn struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// AIOutputs owns bounded choice state and the output senders. Deps is read
// only: the parent wires the instance into its action/PEL layer.
type AIOutputs struct {
	deps      *Deps
	resume    func(context.Context, *dispatch.CommandContext, string, string, string) error
	mu        sync.Mutex
	pending   map[string]*aiPendingChoice
	platforms map[string]aiPlatformChoice
}

type aiPlatformChoice struct {
	platform string
	expires  time.Time
}

type aiPendingChoice struct {
	token, scope, kind, label, query, group string
	exp                                     time.Time
	text, fileName                          string
	files                                   []aiOutputFile
}

type aiOutputFile struct {
	path, content string
}

// NewAIOutputs builds an empty output handler. SetResume installs the
// conversation continuation used for semantic button/list choices.
func NewAIOutputs(deps *Deps) *AIOutputs {
	return &AIOutputs{deps: deps, pending: make(map[string]*aiPendingChoice), platforms: make(map[string]aiPlatformChoice)}
}

// RememberDownloadPlatform stores only the user's successful scoped selection,
// never a URL/body. A restart discards this waiting-link state safely.
func (o *AIOutputs) RememberDownloadPlatform(env ingest.Envelope, platform string) error {
	if scope := confirmScope(env); scope != "" && aiPlatformCommand(platform) != "" {
		o.mu.Lock()
		defer o.mu.Unlock()
		now := time.Now()
		for key, choice := range o.platforms {
			if !now.Before(choice.expires) {
				delete(o.platforms, key)
			}
		}
		if _, exists := o.platforms[scope]; !exists && len(o.platforms) >= aiOutputMaxChoices {
			return &dispatch.UsageError{Message: "pilihan unduhan yang nunggu kebanyakan nih; coba lagi bentar ya."}
		}
		o.platforms[scope] = aiPlatformChoice{platform: platform, expires: now.Add(aiOutputChoiceTTL)}
		return nil
	}
	return &dispatch.UsageError{Message: "platform atau konteks unduhannya ga valid nih."}
}

// PreparePlatformDownload peeks before admission: duplicates cannot consume a
// choice, and mismatched/unknown hosts never become an arbitrary downloader.
func (o *AIOutputs) PreparePlatformDownload(env ingest.Envelope) (ingest.Envelope, bool) {
	if env.Command != "" || env.Kind != ingest.KindMessage || len(env.URLs) == 0 {
		return env, false
	}
	o.mu.Lock()
	choice, exists := o.platforms[confirmScope(env)]
	o.mu.Unlock()
	if !exists || !time.Now().Before(choice.expires) {
		return env, false
	}
	for _, rawURL := range env.URLs {
		plan := download.PlanForURL(rawURL)
		platform := choice.platform
		if platform == "ytmusic" {
			platform = "youtube"
		}
		if string(plan.Platform) != platform {
			continue
		}
		env.Command, env.RawArgs, env.Args = aiPlatformCommand(choice.platform), rawURL, []string{rawURL}
		return env, true
	}
	return env, false
}

func (o *AIOutputs) ConsumePlatformDownload(env ingest.Envelope) {
	o.mu.Lock()
	delete(o.platforms, confirmScope(env))
	o.mu.Unlock()
}

func aiPlatformCommand(platform string) string {
	switch platform {
	case "youtube", "tiktok", "instagram", "facebook", "x", "reddit", "soundcloud", "bandcamp", "mixcloud", "spotify", "mediafire":
		return platform
	case "ytmusic":
		return "ytm4a"
	case "pinterest":
		return "pinterestdl"
	}
	return ""
}

func (o *AIOutputs) SetResume(fn func(context.Context, *dispatch.CommandContext, string, string, string) error) {
	o.resume = fn
}

// SetReply was removed: the text sender must be the per-call admitted
// CommandContext.Reply, never shared mutable state across turns.

// Register exposes the opaque-token choice route. No model-configurable
// command string can reach dispatch through this route.
func (o *AIOutputs) Register(reg *dispatch.Registry) error {
	if err := reg.Register(dispatch.RouteSpec{
		Name: "ai_choice", Category: "ai", Hidden: true,
		Description: "lanjutin pilihan AI (token sekali pakai)",
		Handler:     o.choiceHandler(),
	}); err != nil {
		return err
	}
	// Only a semantic continuation starts a new paid AI text turn.
	return reg.Register(dispatch.RouteSpec{Name: "ai_continue", Category: "ai", Hidden: true, Description: "lanjutin percakapan AI", Handler: o.choiceHandler()})
}

func newOpaqueToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("ai output token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (o *AIOutputs) choiceActionID(env ingest.Envelope, token string) string {
	key, _, _ := strings.Cut(token, ":")
	command := "ai_choice"
	o.mu.Lock()
	if pending := o.pending[key]; pending != nil && pending.kind == "semantic" {
		command = "ai_continue"
	}
	o.mu.Unlock()
	return menuPrefix(env.Prefix) + command + " " + token
}

func (o *AIOutputs) addPending(env ingest.Envelope, group, kind, label, query string, text, fileName string, files []aiOutputFile) (string, error) {
	scope := confirmScope(env)
	if scope == "" {
		return "", &dispatch.UsageError{Message: "konteks chat/pengirim ga lengkap nih, pilihan AI ga bisa dibuat."}
	}
	token, err := newOpaqueToken()
	if err != nil {
		return "", err
	}
	now := time.Now()
	o.mu.Lock()
	for key, p := range o.pending {
		if now.After(p.exp) {
			delete(o.pending, key)
		}
	}
	if len(o.pending) >= aiOutputMaxChoices {
		o.mu.Unlock()
		return "", &dispatch.UsageError{Message: "pilihan AI yang nunggu kebanyakan nih. coba lagi bentar ya."}
	}
	o.pending[token] = &aiPendingChoice{
		token: token, scope: scope, kind: kind, label: label, query: query, group: group,
		exp: now.Add(aiOutputChoiceTTL), text: text, fileName: fileName, files: files,
	}
	o.mu.Unlock()
	return token, nil
}

// takePending validates chat+actor+expiry BEFORE consuming, then consumes the
// whole sibling group so another button of the same prompt can never replay.
func (o *AIOutputs) takePending(env ingest.Envelope, token string) (*aiPendingChoice, error) {
	scope := confirmScope(env)
	if scope == "" || strings.TrimSpace(token) == "" {
		return nil, &dispatch.UsageError{Message: "pilihan AI-nya ga dikenal atau udah kedaluwarsa nih."}
	}
	o.mu.Lock()
	p := o.pending[token]
	if p == nil || p.scope != scope || !time.Now().Before(p.exp) {
		o.mu.Unlock()
		return nil, &dispatch.UsageError{Message: "pilihan AI-nya ga dikenal atau udah kedaluwarsa nih."}
	}
	delete(o.pending, token)
	if p.group != "" {
		for key, sibling := range o.pending {
			if sibling.group == p.group {
				delete(o.pending, key)
			}
		}
	}
	o.mu.Unlock()
	return p, nil
}

func (o *AIOutputs) sendButtons(ctx context.Context, env ingest.Envelope, text, footer string, buttons []interactive.QuickReply) error {
	if o.deps == nil || o.deps.InteractiveSender == nil {
		return &dispatch.UsageError{Message: "tombol interaktifnya" + NotReady}
	}
	actions := make([]interactive.QuickReply, len(buttons))
	for i, button := range buttons {
		actions[i] = interactive.QuickReply{Title: button.Title, ID: o.choiceActionID(env, button.ID)}
	}
	msg, err := interactive.BuildNativeFlowQuickReplies("AI", text, footer, actions)
	if err != nil {
		return fmt.Errorf("ai output buttons: %w", err)
	}
	dispatch.MarkNoRetry(ctx)
	if err := o.deps.InteractiveSender.SendInteractive(ctx, env.ChatJID, msg); err != nil {
		return fmt.Errorf("ai output buttons: %w", err)
	}
	return nil
}

func (o *AIOutputs) dropPendingGroup(group string) {
	if group == "" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for token, choice := range o.pending {
		if choice.group == group {
			delete(o.pending, token)
		}
	}
}

// listLabelGroup is a source category with its choice labels.
type listLabelGroup struct {
	title  string
	labels []string
}

type listTitlePlan struct {
	titles       [][]string
	descriptions [][]string
}

// planListTitles keeps every complete label in its native row payload. Long or
// duplicate labels receive a short visible title and a complete description.
func planListTitles(groups []listLabelGroup, limit int) listTitlePlan {
	plan := listTitlePlan{titles: make([][]string, len(groups)), descriptions: make([][]string, len(groups))}
	counts := map[string]int{}
	for _, group := range groups {
		for _, label := range group.labels {
			counts[strings.TrimSpace(label)]++
		}
	}
	ordinal := 0
	used := map[string]bool{}
	for gi, group := range groups {
		plan.titles[gi] = make([]string, len(group.labels))
		plan.descriptions[gi] = make([]string, len(group.labels))
		for i, label := range group.labels {
			ordinal++
			full := strings.TrimSpace(label)
			title := listTitleLine(label)
			if limit > 0 && utf8.RuneCountInString(title) > limit {
				title = clampRunes(title, limit)
			}
			if counts[full] > 1 || used[title] {
				// Number a repeated label but keep the label itself readable.
				title = fmt.Sprintf("%d. %s", ordinal, listTitleLine(label))
				if limit > 0 {
					title = clampRunes(title, limit)
				}
			}
			used[title] = true
			plan.titles[gi][i] = title
			if utf8.RuneCountInString(full) > limit || counts[full] > 1 {
				plan.descriptions[gi][i] = full
			}
		}
	}
	return plan
}

// listTitleLine flattens a label for the single-line native row title; the full
// label is retained in the row description whenever normalization changes it.
func listTitleLine(label string) string {
	label = strings.TrimSpace(label)
	label = strings.ReplaceAll(label, "\r\n", " ")
	label = strings.ReplaceAll(label, "\n", " ")
	label = strings.ReplaceAll(label, "\r", " ")
	label = strings.ReplaceAll(label, "\t", " ")
	label = strings.TrimSpace(label)
	if label == "" {
		return "Pilihan"
	}
	return label
}

// renderAIListText is a concise pre-send fallback with no numbered legend.
func renderAIListText(spec *aiListSpec) string {
	lines := []string{uiBold(fallback(spec.title, "Pilihan"))}
	for _, sec := range spec.sections {
		for _, row := range sec.rows {
			line := strings.TrimSpace(row.title)
			if desc := strings.TrimSpace(row.description); desc != "" && desc != line && !strings.Contains(line, desc) {
				line += " — " + desc
			}
			lines = append(lines, uiItem(line))
		}
	}
	card := strings.Join(lines, "\n")
	if body := strings.TrimSpace(spec.body); body != "" {
		return body + "\n\n" + card
	}
	return card
}

// deliverAIList registers one one-shot token per choice and sends the complete
// choice set as ONE scrollable native list without a duplicate text legend.
func (o *AIOutputs) deliverAIList(ctx context.Context, reply dispatch.ReplyMessenger, env ingest.Envelope, spec *aiListSpec) error {
	total := 0
	groups := make([]listLabelGroup, len(spec.sections))
	for i, sec := range spec.sections {
		total += len(sec.rows)
		labels := make([]string, len(sec.rows))
		for j, row := range sec.rows {
			labels[j] = row.title
		}
		groups[i] = listLabelGroup{title: fallback(strings.TrimSpace(sec.title), "Pilihan"), labels: labels}
	}
	if total > aiOutputMaxChoices {
		return &dispatch.UsageError{Message: fmt.Sprintf(
			"hasil berisi %d pilihan dan melebihi batas tampilan interaktif; gua belum bisa menampilkan semuanya dengan aman.", total)}
	}
	plan := planListTitles(groups, aiOutputRowTitleRune)
	nativeBody := strings.TrimSpace(spec.body)
	if len(nativeBody) > aiOutputMaxText {
		return &dispatch.UsageError{Message: "keterangan pilihannya kepanjangan buat dikirim nih."}
	}
	group, err := newOpaqueToken()
	if err != nil {
		return err
	}
	out := make([]interactive.ListSection, 0, total)
	usedTitles := make(map[string]bool, total)
	for i, sec := range spec.sections {
		base := fallback(strings.TrimSpace(sec.title), "Pilihan")
		badge := ""
		if len(sec.rows) == 1 {
			badge = strings.TrimSpace(sec.highlightLabel)
		}
		for j, row := range sec.rows {
			token, err := o.addPending(env, group, row.kind, row.title, row.query, "", "", nil)
			if err != nil {
				o.dropPendingGroup(group)
				return err
			}
			description := row.description
			if full := plan.descriptions[i][j]; full != "" && full != description {
				if description == "" {
					description = full
				} else if !strings.Contains(description, full) {
					description = full + " · " + description
				}
			}
			// The source section name stays visible, so grouping survives
			// one-row sections without repeating the row label.
			sectionTitle := base
			if len(sec.rows) > 1 || strings.EqualFold(base, plan.titles[i][j]) {
				sectionTitle = fmt.Sprintf("%s %d", base, j+1)
			}
			for n := j + 2; usedTitles[sectionTitle]; n++ {
				sectionTitle = fmt.Sprintf("%s %d", base, n)
			}
			usedTitles[sectionTitle] = true
			listRow := interactive.ListRow{Title: plan.titles[i][j], Description: description, RowID: token}
			out = append(out, interactive.ListSection{Title: sectionTitle, HighlightLabel: badge, Rows: []interactive.ListRow{listRow}})
		}
	}
	sentInteractive, err := o.sendList(ctx, reply, env, spec.title, nativeBody, spec.button, spec.footer, out, renderAIListText(spec))
	if err != nil || !sentInteractive {
		o.dropPendingGroup(group)
	}
	return err
}

// sendList delivers one interactive list. An absent adapter, a build failure
// and a definitive server rejection fall back to the complete text list; an
// ambiguous transport error keeps its cause and is never replayed as text.
func (o *AIOutputs) sendList(ctx context.Context, reply dispatch.ReplyMessenger, env ingest.Envelope, title, body, buttonText, footer string, sections []interactive.ListSection, fallbackText string) (bool, error) {
	if o.deps == nil || o.deps.InteractiveSender == nil {
		return false, o.replyText(ctx, reply, env, fallbackText)
	}
	actions := make([]interactive.ListSection, len(sections))
	for i, section := range sections {
		actions[i] = section
		actions[i].Rows = make([]interactive.ListRow, len(section.Rows))
		for j, row := range section.Rows {
			actions[i].Rows[j] = interactive.ListRow{Title: row.Title, Description: row.Description, RowID: o.choiceActionID(env, row.RowID)}
		}
	}
	title = fallback(title, "Pilihan")
	buttonText = fallback(buttonText, "Pilih")
	msg, err := interactive.BuildListMessageWithHeader(title, body, buttonText, footer,
		interactive.ListHeaderMedia{}, actions, nil, nil, buttonText)
	if err != nil {
		slog.Warn("ai_output_list_build_failed", "err", err.Error())
		return false, o.replyText(ctx, reply, env, fallbackText)
	}
	dispatch.MarkNoRetry(ctx)
	if err := o.deps.InteractiveSender.SendInteractive(ctx, env.ChatJID, msg); err != nil {
		if errors.Is(err, whatsmeow.ErrServerReturnedError) {
			return false, o.replyText(ctx, reply, env, fallbackText)
		}
		return false, fmt.Errorf("ai output list: %w", err)
	}
	return true, nil
}

func (o *AIOutputs) replyText(ctx context.Context, reply dispatch.ReplyMessenger, env ingest.Envelope, text string) error {
	if reply == nil {
		return &dispatch.UsageError{Message: "pengirim pesannya" + NotReady}
	}
	return reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, text)
}

// Execute delivers one v1-shaped output. reply is the per-call admitted
// CommandContext.Reply (never shared mutable state). It reports whether the
// tool turn is terminal (the handler owns its one deliverable) and any cause.
func (o *AIOutputs) Execute(ctx context.Context, reply dispatch.ReplyMessenger, env ingest.Envelope, req AIOutputRequest) (terminal bool, err error) {
	var pendingGroup, pendingToken string
	defer func() {
		if err == nil {
			return
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		for token, choice := range o.pending {
			if token == pendingToken || (pendingGroup != "" && choice.group == pendingGroup) {
				delete(o.pending, token)
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var cfg aiOutputCfg
	if len(req.Cfg) > 0 {
		if err := json.Unmarshal(req.Cfg, &cfg); err != nil {
			return false, &dispatch.UsageError{Message: "konfigurasi keluaran AI-nya ga valid nih."}
		}
	}
	text := strings.TrimSpace(req.Msg)
	if text == "" {
		text = strings.TrimSpace(cfg.Msg) // parent Request.Config may flatten msg
	}
	cmd := strings.ToLower(strings.TrimSpace(req.Command))
	switch cmd {
	case "", "text":
		if text == "" {
			return false, &dispatch.UsageError{Message: "jawabannya kosong nih, coba lagi ya."}
		}
		if !shouldOfferAnswerDelivery(text, cfg) {
			return false, nil // parent keeps its plain short reply
		}
		state, files, err := sanitizeAnswerDelivery(text, cfg, env)
		if err != nil {
			return false, err
		}
		token, err := o.addPending(env, "", "ai_answer", "", "", state.text, state.fileName, files)
		if err != nil {
			return false, err
		}
		pendingToken = token
		buttons := []interactive.QuickReply{
			{Title: "Chat", ID: token + ":chat"},
			{Title: map[bool]string{true: "File ZIP", false: "File"}[len(files) > 1], ID: token + ":file"},
			{Title: "Batal", ID: token + ":cancel"},
		}
		prompt, footer := "", ""
		if cfg.Delivery != nil {
			prompt = cfg.Delivery.OfferText
			if prompt == "" {
				prompt = cfg.Delivery.Prompt
			}
			footer = cfg.Delivery.Title
		}
		prompt = strings.TrimSpace(prompt)
		if prompt == "" {
			if len(files) > 1 {
				prompt = "nih ada file/config juga. mau gua kirim di chat atau jadi file?"
			} else {
				prompt = "jawabannya agak panjang. mau gua kirim di chat atau jadi file?"
			}
		}
		if footer == "" {
			footer = "pilih format jawaban"
		}
		if err := o.sendButtons(ctx, env, prompt, footer, buttons); err != nil {
			o.mu.Lock()
			delete(o.pending, token)
			o.mu.Unlock()
			return true, err
		}
		return true, nil
	case "send_button":
		if o.resume == nil || len(cfg.Buttons) == 0 || len(cfg.Buttons) > aiOutputMaxButtons {
			return false, &dispatch.UsageError{Message: "tombol AI-nya" + NotReady}
		}
		buttons := make([]interactive.QuickReply, 0, len(cfg.Buttons))
		tokens := make([]string, 0, len(cfg.Buttons))
		group, err := newOpaqueToken()
		if err != nil {
			return false, err
		}
		pendingGroup = group
		for _, b := range cfg.Buttons {
			label := strings.TrimSpace(b.DisplayText)
			if label == "" || len([]rune(label)) > 80 {
				return false, &dispatch.UsageError{Message: "label tombol AI-nya ga valid nih."}
			}
			token, err := o.addPending(env, group, "semantic", label, cfg.Query, "", "", nil)
			if err != nil {
				return false, err
			}
			tokens = append(tokens, token)
			buttons = append(buttons, interactive.QuickReply{Title: label, ID: token})
		}
		if err := o.sendButtons(ctx, env, fallback(text, "pilih salah satu ya:"), cfg.Footer, buttons); err != nil {
			o.mu.Lock()
			for _, token := range tokens {
				delete(o.pending, token)
			}
			o.mu.Unlock()
			return true, err
		}
		return true, nil
	case "send_list", "image_source_chooser", "download_platform_list":
		sections := cfg.Sections
		switch cmd {
		case "image_source_chooser":
			sections = imageSourceSections()
		case "download_platform_list":
			sections = downloadPlatformSections()
		}
		if o.resume == nil || len(sections) == 0 {
			return false, &dispatch.UsageError{Message: "daftar pilihan AI-nya" + NotReady}
		}
		normalized := make([]aiListSection, 0, len(sections))
		for _, sec := range sections {
			if strings.TrimSpace(sec.Title) == "" || len(sec.Rows) == 0 {
				return false, &dispatch.UsageError{Message: "daftar pilihan AI-nya ga valid."}
			}
			listRows := make([]aiListChoice, 0, len(sec.Rows))
			for _, row := range sec.Rows {
				label := strings.TrimSpace(row.Title)
				if label == "" || len([]rune(label)) > 80 {
					return false, &dispatch.UsageError{Message: "label pilihannya ga valid."}
				}
				kind := "semantic"
				switch cmd {
				case "image_source_chooser":
					kind = "image_source:" + strings.TrimPrefix(row.ID, "imgsrc_")
				case "download_platform_list":
					kind = "download_platform:" + strings.TrimPrefix(row.ID, "platform_")
				}
				listRows = append(listRows, aiListChoice{title: label, description: strings.TrimSpace(row.Description), kind: kind, query: cfg.Query})
			}
			normalized = append(normalized, aiListSection{title: sec.Title, highlightLabel: sec.HighlightLabel, rows: listRows})
		}
		body := fallback(text, "Pilih dari menu:")
		if cmd == "image_source_chooser" {
			body = "oke, mau gua ambil " + fallback(cfg.Query, "itu") + " dari source yang mana?"
			if len([]rune(strings.TrimSpace(text))) >= 8 {
				body = text
			}
		}
		if cmd == "download_platform_list" {
			body = "Pilih layanan yang sesuai dengan tautan atau media yang ingin diunduh."
		}
		spec := &aiListSpec{title: cfg.Title, body: body, button: cfg.ButtonText, footer: cfg.Footer, sections: normalized}
		if err := o.deliverAIList(ctx, reply, env, spec); err != nil {
			return true, err
		}
		return true, nil
	case "download_format", "download_choice":
		url := sourceDownloadURL(env)
		if url == "" || o.resume == nil {
			return false, &dispatch.UsageError{Message: "tautan aslinya belum ada buat pilih formatnya nih."}
		}
		choices := []struct{ label, kind string }{{"MP4", "download_mp4"}, {"MP3", "download_mp3"}, {"Batal", "cancel"}}
		buttons := make([]interactive.QuickReply, 0, len(choices))
		group, err := newOpaqueToken()
		if err != nil {
			return false, err
		}
		pendingGroup = group
		for _, c := range choices {
			token, err := o.addPending(env, group, c.kind, c.label, url, "", "", nil)
			if err != nil {
				return false, err
			}
			buttons = append(buttons, interactive.QuickReply{Title: c.label, ID: token})
		}
		if err := o.sendButtons(ctx, env, fallback(text, "mau format apa?"), "pilih format", buttons); err != nil {
			return true, err
		}
		return true, nil
	case "voice_limit":
		if cfg.VoiceLimit <= 0 {
			return false, &dispatch.UsageError{Message: "batas voice AI belum diatur nih."}
		}
		return true, o.replyText(ctx, reply, env, fmt.Sprintf("batas voice AI: %d karakter sekali kirim.", cfg.VoiceLimit))
	}
	return false, &dispatch.UsageError{Message: "jenis keluaran AI-nya ga dikenal nih."}
}

func fallback(v, def string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return def
}

func shouldOfferAnswerDelivery(text string, cfg aiOutputCfg) bool {
	if cfg.Delivery != nil && cfg.Delivery.Offer {
		return true
	}
	lines := strings.Count(text, "\n") + 1
	fences := strings.Count(text, "```")
	return len(text) >= 3500 || lines >= 80 || (fences >= 2 && len(text) >= 1200)
}

type aiAnswerState struct {
	text, fileName string
}

func sanitizeAnswerDelivery(text string, cfg aiOutputCfg, env ingest.Envelope) (aiAnswerState, []aiOutputFile, error) {
	if len(text) > aiOutputMaxText {
		return aiAnswerState{}, nil, &dispatch.UsageError{Message: fmt.Sprintf(
			"jawabannya kegedean buat dikirim lengkap nih (%d byte, maksimal %d byte). minta jawabannya dibagi jadi bagian lebih kecil ya.",
			len(text), aiOutputMaxText)}
	}
	state := aiAnswerState{text: text, fileName: "rhin-answer.md"}
	if cfg.Delivery == nil {
		return state, nil, nil
	}
	if name := strings.TrimSpace(cfg.Delivery.FileName); name != "" {
		state.fileName = safeAnswerFileName(name)
	}
	var files []aiOutputFile
	total := 0
	seen := map[string]bool{}
	for _, f := range cfg.Delivery.Files {
		if len(files) >= aiOutputMaxFiles {
			return state, nil, &dispatch.UsageError{Message: "file jawaban AI-nya kebanyakan nih."}
		}
		path := safeZipEntry(f.Path)
		if path == "" || seen[path] {
			return state, nil, &dispatch.UsageError{Message: "nama file jawaban AI-nya ga valid nih."}
		}
		seen[path] = true
		total += len(f.Content)
		if total > aiOutputMaxBytes {
			return state, nil, &dispatch.UsageError{Message: "file jawaban AI-nya kegedean: " +
				media.SizeHint(uint64(total), aiOutputMaxBytes) + "."}
		}
		files = append(files, aiOutputFile{path: path, content: f.Content})
	}
	return state, files, nil
}

func safeAnswerFileName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "rhin-answer.md"
	}
	if r := []rune(name); len(r) > 120 {
		name = string(r[:120])
	}
	if !strings.Contains(name, ".") {
		name += ".md"
	}
	return name
}

func safeZipEntry(path string) string {
	path = strings.ReplaceAll(strings.TrimSpace(path), "\\", "/")
	if path == "" || strings.HasPrefix(path, "/") || strings.Contains(path, ":") {
		return ""
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return ""
		}
	}
	if len(path) > aiOutputMaxPath {
		return ""
	}
	return path
}

func buildAnswerZip(files []aiOutputFile) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.Create(f.path)
		if err != nil {
			return nil, fmt.Errorf("ai answer zip: %w", err)
		}
		if _, err := w.Write([]byte(f.content)); err != nil {
			return nil, fmt.Errorf("ai answer zip: %w", err)
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("ai answer zip: %w", err)
	}
	return buf.Bytes(), nil
}

// sourceDownloadURL reads the original URL from the trusted leaf. Never invent
// one from captions or model text.
func sourceDownloadURL(env ingest.Envelope) string {
	if len(env.URLs) > 0 {
		return env.URLs[0]
	}
	if env.Quoted != nil {
		if len(env.Quoted.URLs) > 0 {
			return env.Quoted.URLs[0]
		}
		if urls := ingest.ExtractURLs(env.Quoted.Text); len(urls) > 0 {
			return urls[0]
		}
	}
	return ""
}

// imageSourceSections is the fixed chooser menu. Sources that can show adult
// content ask a group admin first, in their own command.
func imageSourceSections() []aiOutputSection {
	return []aiOutputSection{
		{Title: "Foto dan umum", Rows: []aiOutputRow{
			{Title: "Pinterest", Description: "Umum: ide, meme, estetik", ID: "imgsrc_pinterest"},
			{Title: "Pinterest Video", Description: "Video pendek", ID: "imgsrc_pinterestvideo"},
			{Title: "Google Image", Description: "Umum: foto, produk, logo", ID: "imgsrc_googleimage"},
			{Title: "Bing", Description: "Umum: foto dan gambar web", ID: "imgsrc_bing"},
			{Title: "Openverse", Description: "Foto berlisensi bebas", ID: "imgsrc_openimg"},
			{Title: "Wikimedia", Description: "Ensiklopedia: tempat, tokoh, sejarah", ID: "imgsrc_wikimedia"},
			{Title: "Wallpaper", Description: "Latar HP dan komputer", ID: "imgsrc_wallpaper"},
		}},
		{Title: "Anime dan ilustrasi", Rows: []aiOutputRow{
			{Title: "Safebooru", Description: "Fanart anime yang aman", ID: "imgsrc_safebooru"},
			{Title: "Danbooru", Description: "Fanart anime bertag, bisa dewasa", ID: "imgsrc_danbooru"},
			{Title: "Pixiv", Description: "Ilustrasi seniman Jepang, bisa dewasa", ID: "imgsrc_pixiv"},
			{Title: "Yande", Description: "Ilustrasi anime resolusi tinggi, bisa dewasa", ID: "imgsrc_yande"},
			{Title: "Konachan", Description: "Wallpaper anime", ID: "imgsrc_konachan"},
			{Title: "Waifu", Description: "Karakter waifu acak per kategori", ID: "imgsrc_waifu"},
			{Title: "Neko", Description: "Neko/catgirl anime acak", ID: "imgsrc_neko"},
		}},
	}
}

func downloadPlatformSections() []aiOutputSection {
	return []aiOutputSection{{Title: "Video dan jejaring sosial", Rows: []aiOutputRow{
		{Title: "YouTube", ID: "platform_youtube"},
		{Title: "TikTok", ID: "platform_tiktok"},
		{Title: "Instagram", ID: "platform_instagram"},
		{Title: "Facebook", ID: "platform_facebook"},
		{Title: "X / Twitter", ID: "platform_x"},
		{Title: "Reddit", ID: "platform_reddit"},
	}}, {Title: "Audio dan berkas", Rows: []aiOutputRow{
		{Title: "SoundCloud", ID: "platform_soundcloud"},
		{Title: "Bandcamp", ID: "platform_bandcamp"},
		{Title: "Mixcloud", ID: "platform_mixcloud"},
		{Title: "YouTube Music", ID: "platform_ytmusic"},
		{Title: "Spotify", ID: "platform_spotify"},
		{Title: "MediaFire", ID: "platform_mediafire"},
		{Title: "Pinterest", ID: "platform_pinterest"},
	}}}
}

// choiceHandler is registered by Register; parent admitted clicks carry only
// the opaque token (optionally "token:choice" for long-answer buttons).
func (o *AIOutputs) choiceHandler() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		arg := ""
		if len(env.Args) > 0 {
			arg = strings.TrimSpace(env.Args[0])
		}
		parts := strings.SplitN(arg, ":", 2)
		p, err := o.takePending(env, parts[0])
		if err != nil {
			return err
		}
		if (p.kind == "semantic") != strings.EqualFold(env.Command, "ai_continue") {
			return &dispatch.UsageError{Message: "pilihan AI harus dilanjutkan dari tombol aslinya."}
		}
		// The suffix can never override the saved label: only the ai_answer
		// kind has bound choices (chat/file/cancel); every other kind must be
		// clicked with its bare token.
		suffix := ""
		if len(parts) == 2 {
			suffix = strings.ToLower(strings.TrimSpace(parts[1]))
		}
		if p.kind == "ai_answer" {
			switch suffix {
			case "chat", "file", "cancel":
			default:
				return &dispatch.UsageError{Message: "pilihan jawaban AI-nya ga dikenal nih."}
			}
			dispatch.MarkNoRetry(ctx)
			if err := o.deliverAnswer(ctx, cc.Reply, env, p, suffix); err != nil {
				return err
			}
			cc.MarkEffect()
			return nil
		}
		if suffix != "" {
			return &dispatch.UsageError{Message: "pilihan AI-nya ga dikenal nih."}
		}
		if o.resume == nil {
			return &dispatch.UsageError{Message: "pilihan AI-nya ga bisa dilanjutin nih."}
		}
		if err := o.resume(ctx, cc, p.kind, p.label, p.query); err != nil {
			return err
		}
		return nil
	}
}

func (o *AIOutputs) deliverAnswer(ctx context.Context, reply dispatch.ReplyMessenger, env ingest.Envelope, p *aiPendingChoice, choice string) error {
	switch choice {
	case "cancel":
		return o.replyText(ctx, reply, env, "oke, batal.")
	case "chat":
		return o.replyText(ctx, reply, env, p.text)
	case "file":
		doc, ok := o.deps.Media.(DocumentMessenger)
		if !ok {
			return &dispatch.UsageError{Message: "gua belum bisa kirim dokumennya nih."}
		}
		if len(p.files) > 1 {
			buf, err := buildAnswerZip(p.files)
			if err != nil {
				return err
			}
			return doc.SendDocument(ctx, env.ChatJID, env.MessageID, "rhin-answer.zip", "application/zip", buf)
		}
		name, content, mime := p.fileName, p.text, "text/plain"
		if len(p.files) == 1 {
			name, content, mime = p.files[0].path, p.files[0].content, answerMIME(p.files[0].path)
		}
		return doc.SendDocument(ctx, env.ChatJID, env.MessageID, name, mime, []byte(content))
	}
	return &dispatch.UsageError{Message: "pilihan jawaban AI-nya ga dikenal nih."}
}

// answerMIME mirrors the v1 aiAnswerDeliveryFlow.js MIME table for single-file
// delivery; an unknown extension keeps the generic text/plain label.
func answerMIME(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".c":
		return "text/x-c"
	case ".cpp":
		return "text/x-c++src"
	case ".css":
		return "text/css"
	case ".csv":
		return "text/csv"
	case ".go":
		return "text/x-go"
	case ".html":
		return "text/html"
	case ".java":
		return "text/x-java-source"
	case ".js", ".jsx", ".mjs":
		return "text/javascript"
	case ".json":
		return "application/json"
	case ".lua":
		return "text/x-lua"
	case ".md":
		return "text/markdown"
	case ".py":
		return "text/x-python"
	case ".rs":
		return "text/x-rust"
	case ".sh":
		return "application/x-sh"
	case ".toml":
		return "application/toml"
	case ".ts", ".tsx":
		return "text/typescript"
	case ".xml":
		return "application/xml"
	case ".yaml", ".yml":
		return "application/yaml"
	case ".zip":
		return "application/zip"
	}
	return "text/plain"
}
