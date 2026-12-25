package panel

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
)

type auditView struct {
	ID       int64  `json:"id"`
	At       int64  `json:"at"`
	Origin   string `json:"origin"`
	Action   string `json:"action"`
	Target   string `json:"target,omitempty"`
	TargetID string `json:"targetId,omitempty"`
	Link     string `json:"link,omitempty"` // "user" or "grup" when the target has a page
	Before   string `json:"before,omitempty"`
	After    string `json:"after,omitempty"`
	// Changes are whole sentences; Before and After stay empty then.
	Changes []string `json:"changes,omitempty"`
	Result  string   `json:"result"`
}

func (s *Server) auditList(r *http.Request) (any, error) {
	q := r.URL.Query()
	query := store.AuditQuery{Origin: q.Get("origin"), Action: q.Get("action"), Limit: intParam(r, "limit", 50, store.MaxPanelPage)}
	query.BeforeID, _ = strconv.ParseInt(q.Get("before"), 10, 64)
	if id := q.Get("target"); id != "" {
		jid, ok := s.auth.open(id)
		if !ok {
			return nil, notFound("Data itu tidak ditemukan.")
		}
		query.Target = jid
	}
	list, err := s.opts.DB.ListAudit(r.Context(), query)
	if err != nil {
		return nil, err
	}
	// A fresh start has no group names yet; without WhatsApp the numbers stay.
	if _, err := s.groupList(r.Context()); err != nil && asAPIError(err) == nil {
		return nil, err
	}
	names := map[string]string{}
	out := make([]auditView, 0, len(list))
	for _, e := range list {
		out = append(out, s.auditRow(r.Context(), e, names))
	}
	return out, nil
}

func (s *Server) auditRow(ctx context.Context, e store.AuditEntry, names map[string]string) auditView {
	v := auditView{ID: e.ID, At: e.CreatedAt, Origin: e.Origin, Action: e.Action, Result: e.Result}
	jid := strings.Contains(e.Target, "@") && !strings.HasPrefix(e.Action, "panel.")
	if jid {
		v.TargetID, v.Target, v.Link = s.auth.seal(e.Target), s.whoIs(ctx, e.Target, names), "user"
		if strings.HasSuffix(e.Target, "@g.us") {
			v.Link = "grup"
		}
	} else {
		v.Target = observability.RedactString(targetName(e.Target))
	}
	v.Changes = changeSentences(e)
	if e.Action == "user.plan" || e.Action == "user.ban" || e.Action == "user.unban" {
		// Plan names and dates only; the redactor takes a date for a number.
		if v.Changes == nil {
			v.Before, v.After = e.Before, e.After
		}
		return v
	}
	if v.Changes == nil {
		v.Before, v.After = s.withNames(ctx, plainValue(e.Before), names), s.withNames(ctx, plainValue(e.After), names)
	}
	for i := range v.Changes {
		v.Changes[i] = s.withNames(ctx, v.Changes[i], names)
	}
	return v
}

// whoIs names a person or group the way the lists do, never by full number.
func (s *Server) whoIs(ctx context.Context, jid string, names map[string]string) string {
	if name, ok := names[jid]; ok {
		return name
	}
	name := maskID(jid)
	if strings.HasSuffix(jid, "@g.us") {
		name = cmp.Or(s.groupName(jid), name)
	} else if push := s.nameOf(ctx, jid); push != "" {
		name = push + " (" + name + ")"
	}
	names[jid] = name
	return name
}

var jidInText = regexp.MustCompile(`\d{5,20}@(s\.whatsapp\.net|lid|g\.us)`)

func (s *Server) withNames(ctx context.Context, text string, names map[string]string) string {
	return observability.RedactString(jidInText.ReplaceAllStringFunc(text, func(jid string) string { return s.whoIs(ctx, jid, names) }))
}

func targetName(target string) string {
	return cmp.Or(map[string]string{store.BotLabelAbout: "About bot", store.BotLabelAllGroups: "Semua grup"}[target], target)
}

var settingNames = sync.OnceValue(commands.SettingNames)

// planWords are stored values with a name of their own.
var planWords = map[string]string{"free": "Free", "lite": "Lite", "plus": "Plus", "pro": "Pro", "vip": "VIP", "owner": "Owner",
	"stranger": "Stranger", "acquaintance": "Acquaintance", "homie": "Homie", "confidant": "Confidant", "inseparable": "Inseparable", "soulbound": "Soulbound"}

// plainValue drops the notes the ledger keeps for itself.
func plainValue(v string) string { return ledgerNotes.Replace(v) }

var ledgerNotes = strings.NewReplacer("manual_topup: ", "", "manual_deduct: ", "", "manual_topup", "tanpa alasan")

// changeSentences says in words what a settings change did; nil when the entry
// is not one.
func changeSentences(e store.AuditEntry) []string {
	switch e.Action {
	case "user.plan", "user.affinity":
		word := func(v string) string {
			plan, end, _ := strings.Cut(v, " ")
			return strings.TrimSpace(cmp.Or(planWords[plan], plan, "otomatis") + " " + end)
		}
		return []string{word(e.Before) + " menjadi " + word(e.After)}
	case "settings", "group.features", "group.settings":
	default:
		return nil
	}
	was, now := leaves(e.Before), leaves(e.After)
	if was == nil || now == nil {
		return nil
	}
	out := []string{}
	for _, l := range now {
		i := slices.IndexFunc(was, func(w leaf) bool { return w.path == l.path })
		if i < 0 {
			return nil
		}
		if line := sentence(l.path, was[i].value, l.value); line != "" {
			out = append(out, line)
		}
	}
	return out
}

type leaf struct {
	path  string
	value any
}

// leaves reads the "path=json, path=json" list store.DiffJSON writes. A list
// that was cut short is shown as it is instead.
func leaves(text string) []leaf {
	var out []leaf
	for text != "" {
		path, rest, ok := strings.Cut(text, "=")
		if !ok {
			return nil
		}
		d := json.NewDecoder(bytes.NewReader([]byte(rest)))
		var value any
		if d.Decode(&value) != nil {
			return nil
		}
		out = append(out, leaf{path, value})
		text = strings.TrimPrefix(rest[d.InputOffset():], ", ")
	}
	return out
}

func sentence(path string, was, now any) string {
	name := settingNames()[path]
	if name == "" {
		_, last, nested := strings.Cut(path, ".")
		name = strings.NewReplacer("_", " ", ".", " ").Replace(cmp.Or(last, path))
		if !nested {
			name = strings.ReplaceAll(path, "_", " ")
		}
	}
	if path == "EphemeralKnown" {
		return ""
	}
	if path == "AntilinkMode" && was == "" { // never set
		was = "off"
	}
	_, wasBool := was.(bool)
	on, nowBool := now.(bool)
	if nowBool || (wasBool && now == nil) {
		return name + map[bool]string{true: " dinyalakan", false: " dimatikan"}[on]
	}
	if path == "cfg.offline.time" || path == "cfg.offline" {
		return name + map[bool]string{true: " dinyalakan", false: " dimatikan"}[now != nil]
	}
	a, wasList := was.([]any)
	b, nowList := now.([]any)
	if text, ok := now.(string); ok && path == "BannedCmdsJSON" {
		old, _ := was.(string)
		if json.Unmarshal([]byte(cmp.Or(old, "[]")), &a) == nil && json.Unmarshal([]byte(cmp.Or(text, "[]")), &b) == nil {
			nowList = true
		}
	}
	if wasList || nowList {
		return listSentence(name, a, b)
	}
	from, to := valueWord(was), valueWord(now)
	if from == to { // two spellings of the same value
		return ""
	}
	return name + ": " + from + " menjadi " + to
}

func listSentence(name string, was, now []any) string {
	missing := func(from, in []any) []string {
		var out []string
		for _, v := range from {
			if !slices.ContainsFunc(in, func(w any) bool { return valueWord(w) == valueWord(v) }) {
				out = append(out, valueWord(v))
			}
		}
		return out
	}
	var parts []string
	if added := missing(now, was); len(added) > 0 {
		parts = append(parts, "ditambah "+strings.Join(added, ", "))
	}
	if gone := missing(was, now); len(gone) > 0 {
		parts = append(parts, "dihapus "+strings.Join(gone, ", "))
	}
	return name + ": " + cmp.Or(strings.Join(parts, "; "), "urutannya berubah")
}

func valueWord(v any) string {
	switch v := v.(type) {
	case nil:
		return "bawaan"
	case string:
		return cmp.Or(map[string]string{"off": "mati", "delete": "hapus pesannya", "kick": "hapus dan keluarkan"}[v], v, "kosong")
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(raw)
}

// lastAudit is when an action last happened to a target; zero when never.
func (s *Server) lastAudit(ctx context.Context, action, target string) (time.Time, error) {
	list, err := s.opts.DB.ListAudit(ctx, store.AuditQuery{Action: action, Target: target, Limit: 1})
	if err != nil || len(list) == 0 {
		return time.Time{}, err
	}
	return time.UnixMilli(list[0].CreatedAt), nil
}
