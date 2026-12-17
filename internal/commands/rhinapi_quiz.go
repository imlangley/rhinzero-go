// rhinapi_quiz.go — RhinAPI quiz rounds (.kuis/.jawab/.batalkuis).
//
// One round is fetched from GET /v1/games/quiz?type=<canonical> and kept only
// in bounded RAM state, scoped chat+sender, lazily expired after 10 minutes.
// Answers never leave this process: the prompt carries the question (and safe
// media) only, and a correct answer is confirmed without revealing the rest.
// A pending slot is reserved before the provider call so two rapid starts can
// never double-fetch; every failure or ambiguous send releases the slot.
// Starting a round is the parent-mapped paid action (1 credit); .jawab and
// .batalkuis are free. No reward/XP, no timers, no persistence.
package commands

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"golang.org/x/text/unicode/norm"
)

// rhinapiQuizTypes mirrors the service capability QuizTypes (29 canonical
// types, schema {type,question,image_url?,audio_url?,answers[]}). Names are
// provisional (kuis/jawab/batalkuis) pending the designer's final pass.
var rhinapiQuizTypes = []string{
	"family100", "tebakgambar", "tebaklontong", "tebakbendera", "asahotak", "tebakkata",
	"tebakkalimat", "tebakkimia", "tebaklogo", "surah", "siapakahaku", "tebakhewan",
	"tebaklirik", "lengkapikalimat", "maths", "cc-sd", "tebaktebakan", "tebakgame",
	"karakter-freefire", "tebakkartun", "tebakheroml", "tebakjkt", "tebaklagu",
	"tekateki", "susunkata", "kabupaten", "tebakwarna", "tebakbenda", "tebakemoji",
}

var rhinapiQuizTypeSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(rhinapiQuizTypes))
	for _, t := range rhinapiQuizTypes {
		m[t] = struct{}{}
	}
	return m
}()

const (
	rhinapiQuizTTL             = 10 * time.Minute
	rhinapiQuizMaxActive       = 128
	rhinapiQuizMaxAnswers      = 100 // family100 is the largest canonical set
	rhinapiQuizMaxQuestion     = 2000
	rhinapiQuizMaxAnswerRunes  = 256
	rhinapiQuizMaxAnswerInput  = 512
	rhinapiQuizMaxURL          = 2048
	rhinapiQuizResponseMaxByte = 1 << 20
	rhinapiQuizTypesPerPage    = 10 // shared picker row limit
)

var (
	errQuizUnconfigured = errors.New("rhinapi quiz: layanan kuis belum dikonfigurasi")
	errQuizMalformed    = errors.New("rhinapi quiz: data soal tidak valid")
)

// rhinapiQuizQuestion is the canonical games.quiz payload. Answers stay
// server-side in RAM state only; they are never rendered.
type rhinapiQuizQuestion struct {
	Type     string   `json:"type"`
	Question string   `json:"question"`
	ImageURL string   `json:"image_url,omitempty"`
	AudioURL string   `json:"audio_url,omitempty"`
	Answers  []string `json:"answers"`
}

type rhinapiQuizFetchFunc func(ctx context.Context, quizType string) (rhinapiQuizQuestion, error)
type rhinapiQuizImageFunc func(ctx context.Context, rawURL string) ([]byte, error)

// rhinapiQuiz owns the fetches and the round store for one registration.
type rhinapiQuiz struct {
	deps *Deps
	// fetchQuiz/fetchImage are seams: tests replace them per instance; the
	// defaults come from newRhinAPIQuiz and stay nil-safe when deps change.
	fetchQuiz  rhinapiQuizFetchFunc
	fetchImage rhinapiQuizImageFunc
	store      *rhinapiQuizStore
}

func newRhinAPIQuiz(deps *Deps) *rhinapiQuiz {
	q := &rhinapiQuiz{deps: deps, store: newRhinAPIQuizStore()}
	if deps != nil && deps.RhinAPI != nil {
		q.fetchQuiz = q.fetchDefault
	}
	q.fetchImage = q.fetchImageDefault
	return q
}

// RegisterRhinAPIQuizCommands registers the provisional kuis/jawab/batalkuis
// routes. The parent wires costs (kuis 1; jawab/batalkuis 0) and the shared
// picker into Deps; this lane touches neither.
func RegisterRhinAPIQuizCommands(reg *dispatch.Registry, deps *Deps) error {
	if reg == nil {
		return errors.New("commands: rhinapi quiz needs a registry")
	}
	if deps == nil {
		deps = &Deps{}
	}
	return newRhinAPIQuiz(deps).register(reg)
}

func (q *rhinapiQuiz) register(reg *dispatch.Registry) error {
	specs := []dispatch.RouteSpec{
		{Name: "kuis", Category: "game", FreeMenuArgs: []string{"", "list", "menu"},
			Description: "Kuis RhinAPI: daftar jenis / mulai ronde baru", Handler: q.startCmd()},
		{Name: "jawab", Category: "game",
			Description: "Jawab ronde kuis aktif (gratis)", Handler: q.answerCmd()},
		{Name: "batalkuis", Category: "game",
			Description: "Batalkan ronde kuis aktif (gratis)", Handler: q.cancelCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// fetchDefault is the one bounded service call for a fresh question. Transport
// and quota failures keep their typed cause; nothing provider-shaped is echoed.
func (q *rhinapiQuiz) fetchDefault(ctx context.Context, quizType string) (rhinapiQuizQuestion, error) {
	if q == nil || q.deps == nil || q.deps.RhinAPI == nil {
		return rhinapiQuizQuestion{}, errQuizUnconfigured
	}
	var data rhinapiQuizQuestion
	_, err := q.deps.RhinAPI.Get(ctx, "/v1/games/quiz", url.Values{"type": {quizType}}, rhinapiQuizResponseMaxByte, &data)
	if errors.Is(err, rhinapi.ErrNotConfigured) {
		return rhinapiQuizQuestion{}, errQuizUnconfigured
	}
	if err != nil {
		return rhinapiQuizQuestion{}, fmt.Errorf("rhinapi quiz: %w", err)
	}
	return data, nil
}

// fetchImageDefault loads an image question through the shared SSRF-safe
// bounded fetch and the existing image validator. The URL is validated before
// any network use; audio is never fetched (see quizPromptText).
func (q *rhinapiQuiz) fetchImageDefault(ctx context.Context, rawURL string) ([]byte, error) {
	if !quizSafeURL(rawURL) {
		return nil, fmt.Errorf("%w: url gambar tidak aman", errQuizMalformed)
	}
	data, err := q.fetchImageBytes(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	if err := validateImageBytes(data); err != nil {
		return nil, fmt.Errorf("%w: gambar soal tidak valid", errQuizMalformed)
	}
	return data, nil
}

func (q *rhinapiQuiz) fetchImageBytes(ctx context.Context, rawURL string) ([]byte, error) {
	if q != nil && q.deps != nil {
		return httpGetBoundedVia(ctx, q.deps.ProviderHTTPClient, q.deps.ProviderLookup, rawURL, maxSendImageBytes, nil)
	}
	return httpGetBoundedVia(ctx, nil, nil, rawURL, maxSendImageBytes, nil)
}

// quizSafeURL mirrors the service-side safeURL rule locally: absolute
// http/https, a public host (no localhost/private/credentialed URLs), bounded
// length. Display-only links get no DNS here; the image fetch revalidates via
// httpGetBoundedVia with the real public-IP guard.
func quizSafeURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > rhinapiQuizMaxURL || !utf8.ValidString(raw) {
		return false
	}
	if err := download.ValidatePublicURL(raw); err != nil {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
}

// quizNormalizeAnswer is the stable minimal comparison form: NFC, lowercase,
// whitespace collapsed, edge punctuation stripped. Interior punctuation and
// word order stay significant — no fuzzy matching.
func quizNormalizeAnswer(s string) string {
	s = norm.NFC.String(s)
	s = strings.ToLower(s)
	parts := strings.Fields(s)
	out := parts[:0]
	for _, p := range parts {
		p = strings.TrimFunc(p, unicode.IsPunct)
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

// quizValidateQuestion bounds one provider payload and returns the normalized
// answer set. Validation errors never carry provider text (answers stay put).
func quizValidateQuestion(requested string, d rhinapiQuizQuestion) (map[string]struct{}, error) {
	if d.Type != "" && d.Type != requested {
		return nil, fmt.Errorf("%w: tipe tidak cocok", errQuizMalformed)
	}
	if utf8.RuneCountInString(d.Question) > rhinapiQuizMaxQuestion {
		return nil, fmt.Errorf("%w: soal kepanjangan", errQuizMalformed)
	}
	if strings.TrimSpace(d.Question) == "" && strings.TrimSpace(d.ImageURL) == "" && strings.TrimSpace(d.AudioURL) == "" {
		return nil, fmt.Errorf("%w: soal kosong", errQuizMalformed)
	}
	if strings.TrimSpace(d.ImageURL) != "" && !quizSafeURL(d.ImageURL) {
		return nil, fmt.Errorf("%w: url gambar tidak aman", errQuizMalformed)
	}
	if strings.TrimSpace(d.AudioURL) != "" && !quizSafeURL(d.AudioURL) {
		return nil, fmt.Errorf("%w: url audio tidak aman", errQuizMalformed)
	}
	if len(d.Answers) == 0 {
		return nil, fmt.Errorf("%w: jawaban kosong", errQuizMalformed)
	}
	if len(d.Answers) > rhinapiQuizMaxAnswers {
		return nil, fmt.Errorf("%w: jawaban kebanyakan", errQuizMalformed)
	}
	set := make(map[string]struct{}, len(d.Answers))
	for _, a := range d.Answers {
		if strings.TrimSpace(a) == "" || utf8.RuneCountInString(a) > rhinapiQuizMaxAnswerRunes {
			return nil, fmt.Errorf("%w: jawaban tidak valid", errQuizMalformed)
		}
		n := quizNormalizeAnswer(a)
		if n == "" {
			return nil, fmt.Errorf("%w: jawaban tidak valid", errQuizMalformed)
		}
		set[n] = struct{}{}
	}
	return set, nil
}

// quizPromptText is the ONE complete prompt: question (or media guidance), an
// honest audio link when the question is audio (audio transport carries no
// caption, so the playable link is shown instead of claiming a send), and the
// answer/cancel instructions. Answers are never part of it.
func quizPromptText(prefix, quizType string, d rhinapiQuizQuestion) string {
	rows := []string{uiFact("Jenis", quizType)}
	switch {
	case strings.TrimSpace(d.Question) != "":
		rows = append(rows, d.Question)
	case strings.TrimSpace(d.AudioURL) != "":
		rows = append(rows, "Dengarkan audio soal ini dari tautan di bawah, lalu jawab.")
	case strings.TrimSpace(d.ImageURL) != "":
		rows = append(rows, "Perhatikan gambar soal ini, lalu jawab.")
	}
	if strings.TrimSpace(d.AudioURL) != "" {
		rows = append(rows, uiFact("Audio", strings.TrimSpace(d.AudioURL)))
	}
	rows = append(rows, "Jawab: "+uiCommand(prefix+"jawab <jawaban>")+" · Batal: "+uiCommand(prefix+"batalkuis"))
	return uiCard("KUIS", rows...)
}

// ── bounded RAM round store ──────────────────────────────────────────────────

type rhinapiQuizRound struct {
	quizType    string
	pending     bool
	normAnswers map[string]struct{}
	solved      map[string]struct{}
	exp         time.Time
}

type rhinapiQuizStore struct {
	mu     sync.Mutex
	rounds map[string]*rhinapiQuizRound
}

func newRhinAPIQuizStore() *rhinapiQuizStore {
	return &rhinapiQuizStore{rounds: make(map[string]*rhinapiQuizRound)}
}

const (
	rhinapiQuizResOK = iota
	rhinapiQuizResTaken
	rhinapiQuizResFull
)

// reserve atomically claims the scope's pending slot before any provider call.
func (s *rhinapiQuizStore) reserve(scope, quizType string) (*rhinapiQuizRound, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.pruneLocked(now)
	if _, ok := s.rounds[scope]; ok {
		return nil, rhinapiQuizResTaken
	}
	if len(s.rounds) >= rhinapiQuizMaxActive {
		return nil, rhinapiQuizResFull
	}
	r := &rhinapiQuizRound{
		quizType: quizType, pending: true,
		solved: make(map[string]struct{}),
		exp:    now.Add(rhinapiQuizTTL),
	}
	s.rounds[scope] = r
	return r, rhinapiQuizResOK
}

func (s *rhinapiQuizStore) attachAnswers(scope string, round *rhinapiQuizRound, set map[string]struct{}) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rounds[scope] != round {
		return false
	}
	round.normAnswers = set
	return true
}

func (s *rhinapiQuizStore) live(scope string, round *rhinapiQuizRound) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(time.Now())
	return s.rounds[scope] == round
}

func (s *rhinapiQuizStore) activate(scope string, round *rhinapiQuizRound) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.pruneLocked(now)
	if s.rounds[scope] != round {
		return false
	}
	round.pending = false
	round.exp = now.Add(rhinapiQuizTTL)
	return true
}

func (s *rhinapiQuizStore) release(scope string, round *rhinapiQuizRound) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rounds[scope] == round {
		delete(s.rounds, scope)
	}
}

func (s *rhinapiQuizStore) cancel(scope string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(time.Now())
	if _, ok := s.rounds[scope]; !ok {
		return false
	}
	delete(s.rounds, scope)
	return true
}

func (s *rhinapiQuizStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(time.Now())
	return len(s.rounds)
}

const (
	rhinapiQuizAnsNone = iota
	rhinapiQuizAnsPending
	rhinapiQuizAnsWrong
	rhinapiQuizAnsRepeat
	rhinapiQuizAnsMore
	rhinapiQuizAnsDone
)

// answer matches one normalized input under the lock. family100 keeps every
// distinct answer; all other types close on the first correct one. Remaining
// answers are never revealed — only the outcome class leaves the store.
func (s *rhinapiQuizStore) answer(scope, normalized string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(time.Now())
	r, ok := s.rounds[scope]
	if !ok {
		return rhinapiQuizAnsNone
	}
	if r.pending {
		return rhinapiQuizAnsPending
	}
	if _, hit := r.normAnswers[normalized]; !hit {
		return rhinapiQuizAnsWrong
	}
	if r.quizType != "family100" {
		delete(s.rounds, scope)
		return rhinapiQuizAnsDone
	}
	if _, dup := r.solved[normalized]; dup {
		return rhinapiQuizAnsRepeat
	}
	r.solved[normalized] = struct{}{}
	if len(r.solved) < len(r.normAnswers) {
		return rhinapiQuizAnsMore
	}
	delete(s.rounds, scope)
	return rhinapiQuizAnsDone
}

func (s *rhinapiQuizStore) pruneLocked(now time.Time) {
	for scope, r := range s.rounds {
		if !now.Before(r.exp) {
			delete(s.rounds, scope)
		}
	}
}

// ── handlers ─────────────────────────────────────────────────────────────────

func (q *rhinapiQuiz) startCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		args := strings.Fields(strings.TrimSpace(env.RawArgs))
		if env.RawArgs == "" {
			args = env.Args
		}
		if len(args) > 1 {
			return &dispatch.UsageError{Message: "gunakan satu jenis kuis saja. Ketik " + uiCommand(prefix+"kuis") + " buat daftar."}
		}
		arg := ""
		if len(args) == 1 {
			arg = strings.ToLower(strings.TrimSpace(args[0]))
		}
		if arg == "" || arg == "list" || arg == "menu" {
			return q.listCmd(ctx, cc)
		}
		if _, ok := rhinapiQuizTypeSet[arg]; !ok {
			return &dispatch.UsageError{Message: fmt.Sprintf(
				"jenis kuis tidak dikenal: %q. Ketik %s buat daftarnya.",
				clampRunes(arg, 30), uiCommand(prefix+"kuis"))}
		}
		scope := confirmScope(env)
		if scope == "" {
			return &dispatch.UsageError{Message: "konteks chat/pengirim tidak lengkap, kuis tidak bisa dimulai."}
		}
		fetch := q.fetchQuiz
		if fetch == nil && q.deps != nil && q.deps.RhinAPI != nil {
			fetch = q.fetchDefault
		}
		if fetch == nil {
			return &dispatch.UsageError{Message: "kuis belum tersedia. hubungi owner buat mengaktifkannya."}
		}
		round, status := q.store.reserve(scope, arg)
		switch status {
		case rhinapiQuizResTaken:
			return &dispatch.UsageError{Message: "kamu masih punya ronde aktif. jawab dengan " +
				uiCommand(prefix+"jawab <jawaban>") + " atau batalkan dengan " + uiCommand(prefix+"batalkuis") + "."}
		case rhinapiQuizResFull:
			return &dispatch.UsageError{Message: "terlalu banyak ronde kuis yang menunggu. coba lagi nanti ya."}
		}
		// The provider call starts here: never auto-replay this frame.
		cc.MarkNoRetry()
		data, err := fetch(ctx, arg)
		if err != nil {
			q.store.release(scope, round)
			if errors.Is(err, errQuizUnconfigured) {
				return &dispatch.UsageError{Message: "kuis belum tersedia. hubungi owner buat mengaktifkannya."}
			}
			return err
		}
		set, verr := quizValidateQuestion(arg, data)
		if verr != nil {
			q.store.release(scope, round)
			return fmt.Errorf("rhinapi quiz soal: %w", verr)
		}
		if !q.store.attachAnswers(scope, round, set) {
			return &dispatch.UsageError{Message: "ronde kuis sudah dibatalkan."}
		}
		prompt := quizPromptText(prefix, arg, data)
		if strings.TrimSpace(data.ImageURL) != "" {
			if q.deps == nil || q.deps.Media == nil {
				q.store.release(scope, round)
				return &dispatch.UsageError{Message: "pengiriman gambar kuis belum tersedia."}
			}
			img, ierr := q.fetchImage(ctx, strings.TrimSpace(data.ImageURL))
			if ierr != nil {
				q.store.release(scope, round)
				return fmt.Errorf("rhinapi quiz gambar: %w", ierr)
			}
			if !q.store.live(scope, round) {
				return &dispatch.UsageError{Message: "ronde kuis sudah dibatalkan."}
			}
			if serr := q.deps.Media.SendImage(ctx, env.ChatJID, env.MessageID, prompt, img); serr != nil {
				// Ambiguous send: drop the round, offer no false answer path.
				q.store.release(scope, round)
				return fmt.Errorf("rhinapi quiz kirim gambar: %w", serr)
			}
		} else {
			if cc.Reply == nil {
				q.store.release(scope, round)
				return &dispatch.UsageError{Message: "pengirim pesan belum tersedia."}
			}
			if !q.store.live(scope, round) {
				return &dispatch.UsageError{Message: "ronde kuis sudah dibatalkan."}
			}
			if serr := cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, prompt); serr != nil {
				q.store.release(scope, round)
				return fmt.Errorf("rhinapi quiz kirim soal: %w", serr)
			}
		}
		// The prompt was accepted by the transport: the paid action took effect,
		// even if a concurrent cancel removed the round while sending.
		cc.MarkEffect()
		if !q.store.activate(scope, round) {
			// Cancelled while the prompt was in flight; the prompt may have
			// landed but no answerable round remains.
			return &dispatch.UsageError{Message: "ronde kuis sudah dibatalkan."}
		}
		return nil
	}
}

// listCmd shows the canonical types through the shared picker (pages of 10,
// complete command syntax in the text fallback). It performs no API call.
func (q *rhinapiQuiz) listCmd(ctx context.Context, cc *dispatch.CommandContext) error {
	if q == nil || q.deps == nil || q.deps.RhinAPIPicker == nil {
		return &dispatch.UsageError{Message: "menu kuis belum tersedia."}
	}
	prefix := menuPrefix(cc.Envelope.Prefix)
	var pages []RhinAPIPage
	for i := 0; i < len(rhinapiQuizTypes); i += rhinapiQuizTypesPerPage {
		end := min(i+rhinapiQuizTypesPerPage, len(rhinapiQuizTypes))
		rows := []string{
			uiFact("Jenis", fmt.Sprintf("%d", len(rhinapiQuizTypes))),
			"Pilih jenis buat mulai ronde baru (1 kredit). Jawab/batal gratis.",
		}
		var choices []RhinAPIChoice
		for _, t := range rhinapiQuizTypes[i:end] {
			rows = append(rows, uiItem("Jenis "+t+": "+uiCommand(prefix+"kuis "+t)))
			choices = append(choices, RhinAPIChoice{Title: t, Command: "kuis", RawArgs: t})
		}
		pages = append(pages, RhinAPIPage{Body: uiCard("KUIS", rows...), Choices: choices})
	}
	if err := q.deps.RhinAPIPicker.Show(ctx, cc, "Kuis RhinAPI", pages); err != nil {
		return err
	}
	// The menu itself is the complete reply: refund the paid .kuis frame so a
	// list costs 0; a failed picker send keeps its own error cause above.
	return &dispatch.UsageError{}
}

func (q *rhinapiQuiz) answerCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		input := strings.TrimSpace(strings.Join(env.Args, " "))
		if input == "" {
			return &dispatch.UsageError{Message: "jawab apa? ketik " + uiCommand(prefix+"jawab <jawaban>") + "."}
		}
		if utf8.RuneCountInString(input) > rhinapiQuizMaxAnswerInput {
			return &dispatch.UsageError{Message: "jawaban kepanjangan."}
		}
		scope := confirmScope(env)
		if scope == "" {
			return &dispatch.UsageError{Message: "konteks chat/pengirim tidak lengkap."}
		}
		switch q.store.answer(scope, quizNormalizeAnswer(input)) {
		case rhinapiQuizAnsNone:
			return &dispatch.UsageError{Message: "tidak ada ronde kuis aktif. mulai dengan " + uiCommand(prefix+"kuis") + "."}
		case rhinapiQuizAnsPending:
			return &dispatch.UsageError{Message: "ronde kuis kamu sedang dibuat, sebentar ya."}
		case rhinapiQuizAnsWrong:
			return q.replyOnce(ctx, cc, "Belum tepat. Coba jawab lagi ya.")
		case rhinapiQuizAnsRepeat:
			return q.replyOnce(ctx, cc, "Itu sudah kamu jawab benar tadi. Lanjut jawaban lain ya.")
		case rhinapiQuizAnsMore:
			return q.replyOnce(ctx, cc, "Betul! Masih ada jawaban lain di ronde ini, lanjutkan.")
		default: // rhinapiQuizAnsDone (never echo the answer back)
			return q.replyOnce(ctx, cc, "Benar! Ronde selesai. Mulai lagi: "+uiCommand(prefix+"kuis"))
		}
	}
}

func (q *rhinapiQuiz) cancelCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		scope := confirmScope(env)
		if scope == "" {
			return &dispatch.UsageError{Message: "konteks chat/pengirim tidak lengkap."}
		}
		if !q.store.cancel(scope) {
			return &dispatch.UsageError{Message: "tidak ada ronde kuis aktif. mulai dengan " + uiCommand(prefix+"kuis") + "."}
		}
		return q.replyOnce(ctx, cc, "Ronde kuis dibatalkan.")
	}
}

// replyOnce sends the single receipt of a free answer/cancel turn. The frame
// is marked no-retry first so a failed receipt can never replay the turn.
func (q *rhinapiQuiz) replyOnce(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	if cc == nil || cc.Reply == nil {
		return &dispatch.UsageError{Message: "pengirim pesan belum tersedia."}
	}
	cc.MarkNoRetry()
	if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text); err != nil {
		return fmt.Errorf("rhinapi quiz jawab: %w", err)
	}
	// State changed and the receipt landed: the nested tap executor must see a
	// real effect even when the command itself is free.
	cc.MarkEffect()
	return nil
}
