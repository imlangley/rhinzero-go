package panel

import (
	"cmp"
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const reportRows = 15

type reportDay struct {
	Day      string `json:"day"`
	Commands int64  `json:"commands"`
	Failed   int64  `json:"failed"`
	Credits  int64  `json:"credits"`
	Chats    int64  `json:"chats"`
}

type reportLine struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name"`
	Runs    int64  `json:"runs"`
	Failed  int64  `json:"failed"`
	Average int64  `json:"averageMs,omitempty"`
	Credits int64  `json:"credits"`
}

type reportPlan struct {
	Name  string `json:"name"`
	Users int64  `json:"users"`
	Price int    `json:"price"`
}

type report struct {
	Days     []reportDay  `json:"days"`
	Commands []reportLine `json:"commands"`
	Users    []reportLine `json:"users"`
	Groups   []reportLine `json:"groups"`
	Sites    []reportLine `json:"sites"`
	Plans    []reportPlan `json:"plans"`
}

// sumMetrics adds up daily counters per name, the most used first.
func sumMetrics(list []store.DailyMetric) []reportLine {
	at := map[string]int{}
	out := []reportLine{}
	for _, m := range list {
		i, ok := at[m.Name]
		if !ok {
			i = len(out)
			at[m.Name] = i
			out = append(out, reportLine{Name: m.Name})
		}
		out[i].Runs, out[i].Failed, out[i].Average = out[i].Runs+m.Count, out[i].Failed+m.Failed, out[i].Average+m.TotalMS
	}
	for i := range out {
		out[i].Average /= max(1, out[i].Runs)
	}
	slices.SortFunc(out, func(a, b reportLine) int { return cmp.Or(cmp.Compare(b.Runs, a.Runs), cmp.Compare(a.Name, b.Name)) })
	return out
}

func (s *Server) report(ctx context.Context, days int) (report, error) {
	db, now := s.opts.DB, time.Now()
	var out report
	// Whole WIB days, today included.
	from := store.WIBDay(now.AddDate(0, 0, 1-days))
	start, err := time.ParseInLocation(time.DateOnly, from, store.WIB)
	if err != nil {
		return out, err
	}
	commands, err := s.stats.daily(ctx, store.MetricCommand, days)
	if err != nil {
		return out, err
	}
	spent, err := db.ListCreditDays(ctx, start.UnixMilli())
	if err != nil {
		return out, err
	}
	groups, chats, err := db.ListGroupChats(ctx, from)
	if err != nil {
		return out, err
	}
	byDay := map[string]*reportDay{}
	for i := range days {
		out.Days = append(out.Days, reportDay{Day: store.WIBDay(start.AddDate(0, 0, i))})
	}
	for i := range out.Days {
		d := &out.Days[i]
		d.Credits, d.Chats = spent[d.Day], chats[d.Day]
		byDay[d.Day] = d
	}
	for _, m := range commands {
		if d := byDay[m.Day]; d != nil {
			d.Commands, d.Failed = d.Commands+m.Count, d.Failed+m.Failed
		}
	}
	spending, err := db.ListSpending(ctx, "", start.UnixMilli(), store.MaxPanelPage)
	if err != nil {
		return out, err
	}
	out.Commands = sumMetrics(commands)
	for i := range out.Commands {
		if j := slices.IndexFunc(spending, func(c store.CommandSpending) bool { return c.Command == out.Commands[i].Name }); j >= 0 {
			out.Commands[i].Credits = spending[j].Credits
		}
	}
	sites, err := s.stats.daily(ctx, store.MetricDownload, days)
	if err != nil {
		return out, err
	}
	out.Sites = sumMetrics(sites)
	users, err := db.ListActiveUsers(ctx, start.UnixMilli(), reportRows)
	if err != nil {
		return out, err
	}
	out.Users, out.Groups, out.Plans = []reportLine{}, []reportLine{}, []reportPlan{}
	for _, u := range users {
		out.Users = append(out.Users, reportLine{ID: s.auth.seal(u.JID), Name: cmp.Or(u.Name, maskID(u.JID)), Runs: u.Runs, Credits: u.Credits})
	}
	for _, g := range groups[:min(reportRows, len(groups))] {
		out.Groups = append(out.Groups, reportLine{ID: s.auth.seal(g.JID), Name: cmp.Or(s.groupName(g.JID), maskID(g.JID)), Runs: g.Runs})
	}
	counts, err := db.CountPlans(ctx)
	if err != nil {
		return out, err
	}
	for key, plan := range credits.CurrentPlans() {
		if !plan.Unlimited {
			out.Plans = append(out.Plans, reportPlan{Name: plan.Name, Users: counts[key], Price: plan.Price})
		}
	}
	slices.SortFunc(out.Plans, func(a, b reportPlan) int { return a.Price - b.Price })
	return out, nil
}

func (s *Server) reportRoutes(mux *http.ServeMux) {
	s.get(mux, "/report", func(r *http.Request) (any, error) {
		if _, err := s.groupList(r.Context()); err != nil && asAPIError(err) == nil {
			return nil, err
		}
		return s.report(r.Context(), intParam(r, "days", 7, 90))
	})
	mux.HandleFunc("GET /api/v1/report.csv", func(w http.ResponseWriter, r *http.Request) {
		days := intParam(r, "days", 30, 90)
		rep, err := s.report(r.Context(), days)
		if err == nil {
			err = s.viewed(r, "report", fmt.Sprintf("%d hari", days))
		}
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="laporan-`+store.WIBDay(time.Now())+`.csv"`)
		out := csv.NewWriter(w)
		number := func(n int64) string { return strconv.FormatInt(n, 10) }
		_ = out.Write([]string{"bagian", "nama", "jumlah", "gagal", "kredit"})
		for _, d := range rep.Days {
			_ = out.Write([]string{"perintah per hari", d.Day, number(d.Commands), number(d.Failed), number(d.Credits)})
			_ = out.Write([]string{"chat grup per hari", d.Day, number(d.Chats), "", ""})
		}
		for _, part := range []struct {
			name  string
			lines []reportLine
		}{{"perintah", rep.Commands}, {"unduhan", rep.Sites}, {"user", rep.Users}, {"grup", rep.Groups}} {
			for _, l := range part.lines {
				_ = out.Write([]string{part.name, csvText(l.Name), number(l.Runs), number(l.Failed), number(l.Credits)})
			}
		}
		out.Flush()
	})
	s.agendaRoutes(mux)
}

type agendaSchedule struct {
	scheduleView
	GroupID string `json:"groupId"`
	Group   string `json:"group"`
}

type agendaReminder struct {
	ID     string `json:"id"`
	UserID string `json:"userId"`
	Name   string `json:"name"`
	Chat   string `json:"chat"`
	Due    int64  `json:"due"`
	Left   int64  `json:"left"`
	Series bool   `json:"series"`
}

// agendaRoutes lists everything the bot will send by itself. What a reminder
// says stays on the user's own page, where opening it is logged.
func (s *Server) agendaRoutes(mux *http.ServeMux) {
	db := s.opts.DB
	s.get(mux, "/agenda", func(r *http.Request) (any, error) {
		if _, err := s.groupList(r.Context()); err != nil && asAPIError(err) == nil {
			return nil, err
		}
		schedules, err := db.ListAllGroupSchedules(r.Context())
		if err != nil {
			return nil, err
		}
		groups := []agendaSchedule{}
		for _, j := range schedules {
			groups = append(groups, agendaSchedule{scheduleView: viewSchedule(j), GroupID: s.auth.seal(j.GroupJID), Group: cmp.Or(s.groupName(j.GroupJID), maskID(j.GroupJID))})
		}
		waiting, total, err := db.ListWaitingReminders(r.Context(), store.MaxPanelPage)
		if err != nil {
			return nil, err
		}
		reminders := []agendaReminder{}
		for _, w := range waiting {
			reminders = append(reminders, agendaReminder{ID: cmp.Or(w.Series, w.ID), UserID: s.auth.seal(w.Owner), Name: cmp.Or(w.Name, maskID(w.Owner)),
				Chat: s.chatName(w.Chat), Due: w.DueAt, Left: w.Left, Series: w.Series != ""})
		}
		return map[string]any{"schedules": groups, "reminders": reminders, "reminderTotal": total}, nil
	})
	s.change(mux, "DELETE /users/{id}/reminders/{reminder}", "user.reminder_cancel", func(r *http.Request) (any, error) {
		jid, err := s.userID(r)
		if err != nil {
			return nil, err
		}
		noteOf(r).target = jid
		id, now := r.PathValue("reminder"), time.Now().UnixMilli()
		if store.ValidReminderSeriesID(id) {
			return true, db.CancelReminderSeries(r.Context(), jid, id, now)
		}
		return true, db.CancelReminder(r.Context(), jid, id, now)
	})
}
