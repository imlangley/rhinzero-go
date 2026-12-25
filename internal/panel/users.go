package panel

import (
	"cmp"
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	maxReasonRunes = 200
	maxBan         = 365 * 24 * time.Hour
	idleAfter      = 30 * 24 * time.Hour
	pageSize       = 50
	maxNoteRunes   = 1000
	maxPlanDays    = 366
	maxBulkUsers   = 200
)

// maskID shows enough of a number to tell people apart. A LID is not a phone
// number and is shown as it is, never guessed into one.
func maskID(jid string) string {
	user, server, _ := strings.Cut(jid, "@")
	switch {
	case server == "lid":
		return "LID " + user
	case server == "g.us":
		return "Grup " + user[max(0, len(user)-4):]
	case len(user) < 8:
		return strings.Repeat("•", len(user))
	}
	return user[:2] + "•••••" + user[len(user)-4:]
}

type userView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Number    string `json:"number"`
	Plan      string `json:"plan"`
	Credits   int64  `json:"credits"`
	Remaining int64  `json:"remaining"`
	Limit     int    `json:"limit"`
	Unlimited bool   `json:"unlimited"`
	Affinity  string `json:"affinity"`
	Owner     bool   `json:"owner"`
	LastSeen  int64  `json:"lastSeen"`
	Banned    int64  `json:"bannedUntil"`
}

type userDetail struct {
	userView
	XP          int64                   `json:"xp"`
	Override    string                  `json:"affinityOverride"`
	Tier        string                  `json:"tier"`
	WindowReset int64                   `json:"windowReset"`
	PlanEnds    int64                   `json:"planEnds"`
	Bonus       int64                   `json:"bonus"` // extra allowance from affinity
	Note        string                  `json:"note"`
	Commands    int64                   `json:"commands"`
	AIUses      int64                   `json:"aiUses"`
	Created     int64                   `json:"created"`
	Personal    store.PersonalCounts    `json:"personal"`
	Spending    []store.CommandSpending `json:"spending"`
}

func (s *Server) isOwner(jid string) bool {
	rt := s.runtime.Load()
	return rt != nil && rt.Deps.OwnerCheck != nil && rt.Deps.OwnerCheck(jid, "")
}

func (s *Server) tiers() map[string]int {
	if rt := s.runtime.Load(); rt != nil {
		return rt.Deps.Tiers
	}
	return nil
}

func (s *Server) userView(p *store.Profile, seen int64) userView {
	owner := s.isOwner(p.JID)
	st := credits.StatusFromProfile(p, owner, s.tiers())
	return userView{ID: s.auth.seal(p.JID), Name: p.PushName, Number: maskID(p.JID), Plan: st.PlanName, Credits: p.Credits,
		Remaining: st.PlanRemaining, Limit: st.PlanLimit, Unlimited: st.Unlimited, Affinity: st.Affinity.TierLabel, Owner: owner,
		LastSeen: seen, Banned: p.BanDeadline(time.Now())}
}

// userID opens the address id of a person.
func (s *Server) userID(r *http.Request) (string, error) {
	jid, ok := s.auth.open(r.PathValue("id"))
	if !ok || (!strings.HasSuffix(jid, "@s.whatsapp.net") && !strings.HasSuffix(jid, "@lid")) {
		return "", notFound("User itu tidak ditemukan.")
	}
	return jid, nil
}

// onUser registers a change of one user. The store logs it unless the handler
// clears stored.
func (s *Server) onUser(mux *http.ServeMux, pattern, action, confirm string, h func(r *http.Request, jid string) (any, error)) {
	s.change(mux, pattern, action, confirm, func(r *http.Request) (any, error) {
		jid, err := s.userID(r)
		if err != nil {
			return nil, err
		}
		n := noteOf(r)
		n.target, n.stored = jid, true
		return h(r, jid)
	})
}

func reasonOf(raw string) (string, error) {
	reason := strings.Join(strings.Fields(raw), " ")
	if reason == "" || len([]rune(reason)) > maxReasonRunes {
		return "", badRequest(fmt.Sprintf("Isi alasannya, paling panjang %d huruf.", maxReasonRunes))
	}
	return reason, nil
}

func (s *Server) userRoutes(mux *http.ServeMux) {
	db := s.opts.DB
	s.get(mux, "/users", func(r *http.Request) (any, error) {
		q := r.URL.Query()
		query := store.UserQuery{Text: q.Get("q"), Plan: q.Get("plan"), Sort: q.Get("sort"), Banned: q.Get("show") == "banned", Limit: pageSize}
		query.Offset, _ = strconv.Atoi(q.Get("offset"))
		if q.Get("show") == "ending" {
			query.EndsBy = time.Now().Add(planWarn).UnixMilli()
		}
		if q.Get("show") == "idle" {
			query.IdleFrom = time.Now().Add(-idleAfter).UnixMilli()
		}
		list, total, err := db.ListUsers(r.Context(), query)
		if err != nil {
			return nil, err
		}
		out := make([]userView, 0, len(list))
		for _, u := range list {
			out = append(out, s.userView(&u.Profile, u.LastSeenAt))
		}
		return map[string]any{"list": out, "total": total}, nil
	})
	s.get(mux, "/users/{id}", func(r *http.Request) (any, error) {
		jid, err := s.userID(r)
		if err != nil {
			return nil, err
		}
		p, err := db.GetProfile(r.Context(), jid)
		if err != nil {
			return nil, err
		}
		seen, err := db.LastSeen(r.Context(), jid)
		if err != nil {
			return nil, err
		}
		d := userDetail{userView: s.userView(p, seen), XP: p.XP, Override: p.AffinityOverride.String, Commands: p.CommandCount, AIUses: p.AIUsageCount,
			Created: p.CreatedAt, WindowReset: credits.WIBWindow(time.Now()).ResetAt.UnixMilli()}
		if d.PlanEnds, err = db.PlanEnd(r.Context(), jid); err != nil {
			return nil, err
		}
		if d.Note, err = db.UserNote(r.Context(), jid); err != nil {
			return nil, err
		}
		d.Tier = string(credits.StatusFromProfile(p, d.Owner, s.tiers()).Affinity.Tier)
		d.Bonus = store.AffinityBonus(d.Tier)
		if d.Personal, err = db.CountPersonal(r.Context(), jid); err != nil {
			return nil, err
		}
		if d.Spending, err = db.ListSpending(r.Context(), jid, time.Now().AddDate(0, 0, -30).UnixMilli(), 10); err != nil {
			return nil, err
		}
		return d, nil
	})
	s.get(mux, "/users/{id}/number", func(r *http.Request) (any, error) {
		jid, err := s.userID(r)
		if err != nil {
			return nil, err
		}
		if err := s.viewed(r, "number", jid); err != nil {
			return nil, err
		}
		number, server, _ := strings.Cut(jid, "@")
		if server == "lid" {
			return "LID " + number, nil
		}
		return "+" + number, nil
	})

	s.onUser(mux, "PATCH /users/{id}", "user.edit", "", func(r *http.Request, jid string) (any, error) {
		var body struct {
			Plan     *string `json:"plan"`
			Affinity *string `json:"affinity"`
			Days     int     `json:"days"` // how long the plan lasts, 0 for no end
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		if (body.Plan == nil) == (body.Affinity == nil) {
			return nil, badRequest("Kirim satu perubahan saja.")
		}
		if body.Plan != nil {
			return true, s.setPlan(r.Context(), jid, *body.Plan, body.Days)
		}
		if *body.Affinity == "" {
			return true, db.ClearAffinityOverride(r.Context(), jid)
		}
		if !store.AffinityTierValid(*body.Affinity) {
			return nil, badRequest("Tingkat itu tidak ada.")
		}
		if *body.Affinity == string(credits.TierSoulbound) && !s.isOwner(jid) {
			return nil, badRequest("Soulbound hanya untuk owner.")
		}
		return true, db.SetAffinityOverride(r.Context(), jid, *body.Affinity)
	})
	s.onUser(mux, "PUT /users/{id}/note", "user.note", "", func(r *http.Request, jid string) (any, error) {
		var body struct {
			Note string `json:"note"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		note := strings.TrimSpace(body.Note)
		if utf8.RuneCountInString(note) > maxNoteRunes {
			return nil, badRequest(fmt.Sprintf("Catatannya paling panjang %d huruf.", maxNoteRunes))
		}
		return true, db.SetUserNote(r.Context(), jid, note)
	})
	s.change(mux, "POST /users/bulk", "user.bulk", "", s.bulkUsers)
	s.onUser(mux, "POST /users/{id}/credits", "user.credits", "", func(r *http.Request, jid string) (any, error) {
		var body struct {
			Amount int64  `json:"amount"`
			Reason string `json:"reason"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		reason, err := reasonOf(body.Reason)
		if err != nil {
			return nil, err
		}
		if body.Amount == 0 || body.Amount > commands.MaxTopupAmount || body.Amount < -commands.MaxTopupAmount {
			return nil, badRequest("Jumlah kreditnya tidak bisa dipakai.")
		}
		var balance int64
		if body.Amount > 0 {
			balance, err = db.AddTopupCredit(r.Context(), jid, body.Amount, "manual_topup: "+reason)
		} else {
			balance, err = db.DeductTopupCredit(r.Context(), jid, -body.Amount, reason)
		}
		return balance, err
	})
	s.onUser(mux, "POST /users/{id}/reset-window", "user.window_reset", "", func(r *http.Request, jid string) (any, error) {
		return true, db.ResetDailyWindow(r.Context(), jid)
	})
	s.onUser(mux, "POST /users/{id}/reset-rate", "user.rate_reset", "", func(r *http.Request, jid string) (any, error) {
		noteOf(r).stored = false
		n, err := db.DeleteRateLimits(r.Context(), credits.CanonicalUserJID(jid))
		noteOf(r).before = fmt.Sprintf("%d batas", n)
		return n, err
	})
	s.onUser(mux, "POST /users/{id}/ban", "user.ban", "", func(r *http.Request, jid string) (any, error) {
		var body struct {
			Hours int `json:"hours"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		length := time.Duration(body.Hours) * time.Hour
		if body.Hours <= 0 || length > maxBan || length <= 0 {
			return nil, badRequest("Lama blokir antara 1 jam dan 365 hari.")
		}
		if s.isOwner(jid) {
			return nil, badRequest("Owner tidak bisa diblokir.")
		}
		until := time.Now().Add(length).UnixMilli()
		return until, db.SetBanned(r.Context(), jid, until)
	})
	s.onUser(mux, "DELETE /users/{id}/ban", "user.unban", "", func(r *http.Request, jid string) (any, error) {
		return true, db.ClearBanned(r.Context(), jid)
	})
	s.onUser(mux, "DELETE /users/{id}/facts", "user.memory_clear", "HAPUS", func(r *http.Request, jid string) (any, error) {
		return db.ClearFactsOf(r.Context(), jid)
	})

	s.get(mux, "/transactions", func(r *http.Request) (any, error) {
		q := r.URL.Query()
		query := store.TransactionQuery{Status: q.Get("status"), Limit: pageSize}
		query.Before, _ = strconv.ParseInt(q.Get("before"), 10, 64)
		if id := q.Get("user"); id != "" {
			jid, ok := s.auth.open(id)
			if !ok {
				return nil, notFound("User itu tidak ditemukan.")
			}
			query.JID = jid
		}
		out := []transactionView{}
		err := db.EachTransaction(r.Context(), query, func(t store.TransactionRow) error {
			out = append(out, s.transactionView(t))
			return nil
		})
		return out, err
	})
	s.get(mux, "/spending", func(r *http.Request) (any, error) {
		return db.ListSpending(r.Context(), "", time.Now().AddDate(0, 0, -intParam(r, "days", 7, 365)).UnixMilli(), 20)
	})
	mux.HandleFunc("GET /api/v1/transactions.csv", s.exportTransactions)
	s.get(mux, "/pricing", s.pricing)
}

// setPlan follows .setplan: the unlimited plan belongs to verified owners.
func (s *Server) setPlan(ctx context.Context, jid, key string, days int) error {
	plan, ok := credits.Plans[key]
	if !ok || plan.Unlimited {
		return badRequest("Paket itu tidak bisa dipilih.")
	}
	if days < 0 || days > maxPlanDays || (days > 0 && plan.Key == store.PlanFree) {
		return badRequest("Lama paketnya tidak bisa dipakai.")
	}
	ends := int64(0)
	if days > 0 {
		ends = time.Now().AddDate(0, 0, days).UnixMilli()
	}
	return s.opts.DB.SetPlanUntil(ctx, jid, plan.Key, ends)
}

// bulkUsers makes one change for several users and reports each one.
func (s *Server) bulkUsers(r *http.Request) (any, error) {
	var body struct {
		IDs    []string `json:"ids"`
		Plan   string   `json:"plan"` // either a plan
		Days   int      `json:"days"`
		Amount int64    `json:"amount"` // or credit to add
		Reason string   `json:"reason"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	if len(body.IDs) == 0 || len(body.IDs) > maxBulkUsers {
		return nil, badRequest(fmt.Sprintf("Pilih 1 sampai %d user.", maxBulkUsers))
	}
	if (body.Plan == "") == (body.Amount == 0) {
		return nil, badRequest("Pilih ganti paket atau tambah kredit.")
	}
	do, what := func(jid string) error { return s.setPlan(r.Context(), jid, body.Plan, body.Days) }, "paket "+body.Plan
	if body.Plan == "" {
		reason, err := reasonOf(body.Reason)
		if err != nil {
			return nil, err
		}
		if body.Amount < 1 || body.Amount > commands.MaxTopupAmount {
			return nil, badRequest("Jumlah kreditnya tidak bisa dipakai.")
		}
		do = func(jid string) error {
			_, err := s.opts.DB.AddTopupCredit(r.Context(), jid, body.Amount, "manual_topup: "+reason)
			return err
		}
		what = fmt.Sprintf("tambah %d kredit", body.Amount)
	}
	out, failed := make([]bulkResult, 0, len(body.IDs)), 0
	seen := map[string]bool{}
	for _, id := range body.IDs {
		res := bulkResult{ID: id}
		jid, ok := s.auth.open(id)
		switch {
		case !ok || (!strings.HasSuffix(jid, "@s.whatsapp.net") && !strings.HasSuffix(jid, "@lid")):
			res.Error = "User itu tidak ditemukan."
		case seen[jid]: // never add credit twice
			continue
		case body.Plan != "" && s.isOwner(jid):
			res.Error = "Paket owner tidak bisa diganti."
		default:
			seen[jid] = true
			res.Name = cmp.Or(s.nameOf(r.Context(), jid), maskID(jid))
			if err := do(jid); err != nil {
				res.Error = publicMessage(err)
			}
		}
		if res.OK = res.Error == ""; !res.OK {
			failed++
		}
		out = append(out, res)
	}
	noteOf(r).after = fmt.Sprintf("%s, %d dari %d user", what, len(out)-failed, len(out))
	return out, nil
}

type transactionView struct {
	Cursor  int64  `json:"cursor"`
	At      int64  `json:"at"`
	UserID  string `json:"userId"`
	Name    string `json:"name"`
	Number  string `json:"number"`
	Command string `json:"command"`
	Cost    int64  `json:"cost"`
	Refund  int64  `json:"refunded"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
}

func (s *Server) transactionView(t store.TransactionRow) transactionView {
	return transactionView{Cursor: t.Cursor, At: t.CreatedAt, UserID: s.auth.seal(t.JID), Name: t.Name, Number: maskID(t.JID),
		Command: t.Command, Cost: t.Cost, Refund: t.Refunded, Status: t.Status, Reason: t.Reason}
}

// csvText stops a spreadsheet from running a name as a formula.
func csvText(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

func (s *Server) exportTransactions(w http.ResponseWriter, r *http.Request) {
	days := intParam(r, "days", 30, 366)
	if err := s.viewed(r, "transactions", fmt.Sprintf("%d hari", days)); err != nil {
		s.writeError(w, r, err)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Minute))
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="kredit-`+store.WIBDay(time.Now())+`.csv"`)
	out := csv.NewWriter(w)
	_ = out.Write([]string{"waktu", "nama", "nomor", "perintah", "harga", "dikembalikan", "status", "alasan"})
	err := s.opts.DB.EachTransaction(r.Context(), store.TransactionQuery{Since: time.Now().AddDate(0, 0, -days).UnixMilli()}, func(t store.TransactionRow) error {
		return out.Write([]string{time.UnixMilli(t.CreatedAt).In(store.WIB).Format(time.DateTime), csvText(t.Name), csvText(maskID(t.JID)),
			csvText(t.Command), strconv.FormatInt(t.Cost, 10), strconv.FormatInt(t.Refunded, 10), t.Status, csvText(t.Reason)})
	})
	out.Flush()
	if err != nil {
		// The header is gone, so a broken connection is the only honest signal.
		s.opts.Logger.Warn("panel_export_failed", "err", err)
		panic(http.ErrAbortHandler)
	}
}

type commandPrice struct {
	Name string `json:"name"`
	Cost int    `json:"cost"`
}

func (s *Server) pricing(*http.Request) (any, error) {
	rt := s.runtime.Load()
	if rt == nil {
		return nil, errStarting
	}
	plans := make([]credits.Plan, 0, len(credits.Plans))
	for _, p := range credits.Plans {
		plans = append(plans, p)
	}
	slices.SortFunc(plans, func(a, b credits.Plan) int {
		if a.Unlimited != b.Unlimited {
			if a.Unlimited {
				return 1
			}
			return -1
		}
		return a.CreditLimit - b.CreditLimit
	})
	topups := make([]credits.TopupPackage, 0, len(credits.TopupPackages))
	for _, t := range credits.TopupPackages {
		topups = append(topups, t)
	}
	slices.SortFunc(topups, func(a, b credits.TopupPackage) int { return a.Price - b.Price })
	prices := []commandPrice{}
	for _, spec := range rt.Deps.Router.Routes() {
		if !spec.Spec.Hidden && !spec.Spec.OwnerOnly {
			prices = append(prices, commandPrice{Name: spec.Spec.Name, Cost: credits.CommandCost(spec.Spec.Name).Cost})
		}
	}
	slices.SortFunc(prices, func(a, b commandPrice) int { return strings.Compare(a.Name, b.Name) })
	return map[string]any{"plans": plans, "topups": topups, "commands": prices}, nil
}
