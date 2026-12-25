package panel

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/botlabel"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/jobs"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	snapshotFresh  = time.Minute
	maxBulkGroups  = 200
	maxMemberStats = 5000
	hourWindow     = 29 // days before today
)

type groupView struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Members  int      `json:"members"`
	BotAdmin bool     `json:"botAdmin"`
	Messages int64    `json:"messages"`
	AI       bool     `json:"ai"`
	Antilink string   `json:"antilink"`
	On       []string `json:"on"` // names of the features that are on
}

type groupInfoView struct {
	groupView
	Description string                  `json:"description"`
	Created     int64                   `json:"created"`
	Closed      bool                    `json:"closed"`
	Admins      int                     `json:"admins"`
	Live        bool                    `json:"live"` // false when WhatsApp did not answer
	Features    []commands.GroupFeature `json:"features"`
	Links       []string                `json:"links"`
	Badwords    []string                `json:"badwords"`
	Commands    []string                `json:"commands"`
	Welcome     noticeView              `json:"welcome"`
	Leave       noticeView              `json:"leave"`
	Label       *labelView              `json:"label"`
	Schedules   []scheduleView          `json:"schedules"`
	Days        []store.GroupDay        `json:"days"`
	Hours       []int64                 `json:"hours"` // chats per hour of the day, 30 days
	HourDays    int64                   `json:"hourDays"`
	Top         []memberView            `json:"top"`
}

type noticeView struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type scheduleView struct {
	ID      string `json:"id"`
	Action  string `json:"action"`
	Kind    string `json:"kind"`
	Time    string `json:"time"`
	Zone    string `json:"zone"`
	Message string `json:"message"`
	NextAt  int64  `json:"nextAt"`
	Error   bool   `json:"error"`
	Paused  bool   `json:"paused"`
}

type memberView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Number      string `json:"number"`
	Admin       bool   `json:"admin"`
	Self        bool   `json:"self"`
	Owner       bool   `json:"owner"`
	Messages    int64  `json:"messages"`
	LastSeen    int64  `json:"lastSeen"`
	Warnings    int    `json:"warnings"`
	Blacklisted bool   `json:"blacklisted"`
	Gone        bool   `json:"gone"` // blacklisted, but no longer a member
}

// snapshot is one group's live state, kept for a minute because each read
// costs WhatsApp a request.
type snapshot struct {
	at   time.Time
	data commands.GroupSnapshot
}

func (s *Server) groupSnapshot(ctx context.Context, d *commands.Deps, jid string) (commands.GroupSnapshot, error) {
	if v, ok := s.snapshots.Load(jid); ok && time.Since(v.(snapshot).at) < snapshotFresh {
		return v.(snapshot).data, nil
	}
	ctx, cancel := context.WithTimeout(ctx, groupsBound)
	defer cancel()
	data, err := d.GroupSnapshotOf(ctx, jid)
	if err != nil {
		return data, err
	}
	s.snapshots.Range(func(k, v any) bool {
		if time.Since(v.(snapshot).at) > snapshotFresh {
			s.snapshots.Delete(k)
		}
		return true
	})
	s.snapshots.Store(jid, snapshot{at: time.Now(), data: data})
	return data, nil
}

func (s *Server) aiDefault(d *commands.Deps) bool {
	return d.Config != nil && d.Config.Snapshot().Cfg.AIInteractive.Group
}

func (s *Server) groupRoutes(mux *http.ServeMux) {
	s.get(mux, "/groups", func(r *http.Request) (any, error) {
		d, err := s.deps()
		if err != nil {
			return nil, err
		}
		list, err := s.groupList(r.Context())
		if err != nil {
			return nil, err
		}
		stored, err := s.opts.DB.ListGroupOverviews(r.Context(), store.WeekStart(time.Now()))
		if err != nil {
			return nil, err
		}
		out := make([]groupView, 0, len(list))
		for _, g := range list {
			out = append(out, s.groupRow(d, g, stored[g.JID]))
		}
		slices.SortFunc(out, func(a, b groupView) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
		return out, nil
	})
	s.get(mux, "/groups/{id}", func(r *http.Request) (any, error) {
		d, jid, err := s.group(r)
		if err != nil {
			return nil, err
		}
		return s.groupInfo(r.Context(), d, jid)
	})
	s.get(mux, "/groups/{id}/members", func(r *http.Request) (any, error) {
		d, jid, err := s.group(r)
		if err != nil {
			return nil, err
		}
		return s.groupMembers(r.Context(), d, jid)
	})

	// onGroup runs one change on the group in the address. Stored settings are
	// logged by the store, live WhatsApp changes by the shared change handler.
	onGroup := func(pattern, action, confirm string, stored bool, h func(r *http.Request, d *commands.Deps, jid string) (any, error)) {
		s.change(mux, pattern, action, confirm, func(r *http.Request) (any, error) {
			d, jid, err := s.group(r)
			if err != nil {
				return nil, err
			}
			noteOf(r).target, noteOf(r).stored = jid, stored
			out, err := h(r, d, jid)
			if !stored {
				s.snapshots.Delete(jid)
				s.forgetGroups()
			}
			if err = settingFailure(err); err != nil && !stored && asAPIError(err) == nil {
				s.opts.Logger.Warn("panel_group_change_failed", "action", action, "err", err)
				err = &apiError{status: 502, code: "whatsapp_refused", message: "WhatsApp menolak atau tidak menjawab. Periksa grupnya dulu sebelum mengulang.", unknown: true}
			}
			if err != nil {
				return nil, err
			}
			if out == nil {
				out = true
			}
			return out, nil
		})
	}
	onGroup("PATCH /groups/{id}", "group.features", "", true, func(r *http.Request, d *commands.Deps, jid string) (any, error) {
		var body struct{ Key, Value string }
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		return nil, d.SetGroupFeature(r.Context(), jid, body.Key, body.Value)
	})
	onGroup("PATCH /groups/{id}/list", "group.features", "", true, func(r *http.Request, d *commands.Deps, jid string) (any, error) {
		var body struct {
			List  commands.GroupList `json:"list"`
			Value string             `json:"value"`
			Add   bool               `json:"add"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		return nil, d.ChangeGroupList(r.Context(), jid, body.List, body.Value, body.Add)
	})
	onGroup("PATCH /groups/{id}/notice", "group.settings", "", true, func(r *http.Request, d *commands.Deps, jid string) (any, error) {
		var body struct {
			Leave bool   `json:"leave"`
			Type  string `json:"type"`
			Text  string `json:"text"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		return nil, d.SetWelcome(r.Context(), jid, body.Leave, body.Type, body.Text)
	})
	s.change(mux, "PATCH /groups/{id}/label", "group.label", "", func(r *http.Request) (any, error) {
		_, jid, err := s.group(r)
		if err != nil {
			return nil, err
		}
		return true, s.changeLabel(r, jid, botlabel.MaxTagRunes)
	})
	onGroup("POST /groups/{id}/schedules", "group.schedule_add", "", false, func(r *http.Request, d *commands.Deps, jid string) (any, error) {
		var body commands.ScheduleRequest
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		noteOf(r).after = strings.TrimSpace(body.Action + " " + body.Kind + " " + body.Day + body.Date + " " + body.Time)
		return nil, d.AddGroupSchedule(r.Context(), jid, body, time.Now())
	})
	onGroup("DELETE /groups/{id}/schedules/{schedule}", "group.schedule_remove", "", false, func(r *http.Request, _ *commands.Deps, jid string) (any, error) {
		return nil, s.opts.DB.DeleteGroupSchedule(r.Context(), jid, r.PathValue("schedule"))
	})
	for path, paused := range map[string]bool{"pause": true, "resume": false} {
		onGroup("POST /groups/{id}/schedules/{schedule}/"+path, "group.schedule_"+path, "", false, func(r *http.Request, _ *commands.Deps, jid string) (any, error) {
			return nil, s.pauseSchedule(r.Context(), jid, r.PathValue("schedule"), paused)
		})
	}
	onGroup("PATCH /groups/{id}/info", "group.edit", "", false, func(r *http.Request, d *commands.Deps, jid string) (any, error) {
		var body struct{ What, Value string }
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		noteOf(r).after = strings.TrimSpace(body.What + " " + body.Value)
		return nil, d.EditGroup(r.Context(), jid, body.What, body.Value)
	})
	onGroup("POST /groups/{id}/photo", "group.photo", "", false, func(r *http.Request, d *commands.Deps, jid string) (any, error) {
		data, err := s.upload(r, maxPhotoBytes)
		if err != nil {
			return nil, err
		}
		return nil, d.SetGroupPhoto(r.Context(), jid, data)
	})
	onGroup("POST /groups/{id}/invite", "group.invite", "", false, func(r *http.Request, d *commands.Deps, jid string) (any, error) {
		var body struct {
			Reset bool `json:"reset"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		noteOf(r).after = map[bool]string{true: "tautan baru", false: "tautan dibuka"}[body.Reset]
		return d.GroupInvite(r.Context(), jid, body.Reset)
	})
	onGroup("POST /groups/{id}/members", "group.member_add", "", false, func(r *http.Request, d *commands.Deps, jid string) (any, error) {
		var body struct {
			Number string `json:"number"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		member, ok := credits.PhoneUserJID(credits.NormalizePhoneDigits(body.Number) + "@s.whatsapp.net")
		if !ok {
			return nil, badRequest("Nomor itu tidak bisa dibaca. Pakai kode negara, misalnya 628xxxxxxxxxx.")
		}
		noteOf(r).after = member
		return nil, d.ChangeGroupMember(r.Context(), jid, member, "add")
	})
	onGroup("POST /groups/{id}/members/{member}/{action}", "group.member", "", false, func(r *http.Request, d *commands.Deps, jid string) (any, error) {
		member, ok := s.auth.open(r.PathValue("member"))
		if !ok {
			return nil, notFound("Orang itu tidak ditemukan.")
		}
		noteOf(r).after = r.PathValue("action") + " " + member
		return nil, d.ChangeGroupMember(r.Context(), jid, member, r.PathValue("action"))
	})
	onGroup("POST /groups/{id}/leave", "group.leave", "KELUAR", false, func(r *http.Request, d *commands.Deps, jid string) (any, error) {
		return nil, d.LeaveGroup(r.Context(), jid)
	})
	onGroup("DELETE /groups/{id}", "group.forget", "HAPUS", false, func(r *http.Request, _ *commands.Deps, jid string) (any, error) {
		return nil, s.opts.DB.ForgetChat(r.Context(), jid)
	})

	s.change(mux, "POST /groups/join", "group.join", "", func(r *http.Request) (any, error) {
		d, err := s.deps()
		if err != nil {
			return nil, err
		}
		var body struct {
			Link string `json:"link"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		jid, err := d.JoinGroup(r.Context(), body.Link)
		noteOf(r).target = jid
		s.forgetGroups()
		return true, settingFailure(err)
	})
	s.change(mux, "POST /groups/bulk", "group.bulk", "", s.bulkFeature)
	s.change(mux, "POST /groups/copy", "group.copy", "", s.copyGroup)
}

// group resolves the group in the address.
func (s *Server) group(r *http.Request) (*commands.Deps, string, error) {
	d, err := s.deps()
	if err != nil {
		return nil, "", err
	}
	jid, ok := s.auth.open(r.PathValue("id"))
	if !ok || !strings.HasSuffix(jid, "@g.us") {
		return nil, "", notFound("Grup itu tidak ditemukan.")
	}
	return d, jid, nil
}

func (s *Server) groupRow(d *commands.Deps, g commands.GroupSummary, o store.GroupOverview) groupView {
	v := groupView{ID: s.auth.seal(g.JID), Name: g.Subject, Members: g.Members, BotAdmin: g.IsBotAdmin, Messages: o.Messages, Antilink: antilinkValue(o.AntilinkMode), On: []string{}}
	for _, f := range commands.GroupFeatures(o.Features, s.aiDefault(d)) {
		if f.On {
			v.On = append(v.On, f.Key)
			v.AI = v.AI || f.Key == "ai"
		}
	}
	if v.Antilink != "off" {
		v.On = append(v.On, "antilink")
	}
	return v
}

func antilinkValue(mode string) string {
	switch mode {
	case groups.AntilinkDelete:
		return "on"
	case groups.AntilinkKick:
		return "kick"
	}
	return "off"
}

func (s *Server) groupInfo(ctx context.Context, d *commands.Deps, jid string) (groupInfoView, error) {
	db := s.opts.DB
	f, err := db.GetGroupFeatures(ctx, jid)
	if err != nil {
		return groupInfoView{}, err
	}
	settings, err := groups.Settings(ctx, db, jid)
	if err != nil {
		return groupInfoView{}, err
	}
	g := commands.GroupSummary{JID: jid, Subject: s.groupName(jid)}
	v := groupInfoView{Features: commands.GroupFeatures(f, s.aiDefault(d)), Links: list(f.Links), Badwords: list(f.Badwords), Commands: list(groups.BannedCmds(settings)),
		Welcome: noticeView{Type: f.WelcomeType, Text: settings.WelcomeText}, Leave: noticeView{Type: f.LeaveType, Text: settings.LeaveText}, Schedules: []scheduleView{}, Top: []memberView{}}
	if live, err := s.groupSnapshot(ctx, d, jid); err == nil {
		g = commands.GroupSummary{JID: jid, Subject: live.Detail.Subject, Members: len(live.Members), IsBotAdmin: live.Detail.IsBotAdmin}
		v.Live, v.Description, v.Closed, v.Admins, v.Created = true, live.Detail.Topic, live.Detail.Announce, len(live.Detail.Admins), live.Detail.Created.UnixMilli()
	} else {
		s.opts.Logger.Warn("panel_group_read_failed", "err", err)
	}
	if v.Days, err = db.ListGroupDays(ctx, jid); err != nil {
		return v, err
	}
	hours, hourDays, err := db.ListGroupHours(ctx, jid, store.WIBDay(time.Now().AddDate(0, 0, -hourWindow)))
	if err != nil {
		return v, err
	}
	v.Hours, v.HourDays = hours[:], hourDays
	overview := store.GroupOverview{Features: f, AntilinkMode: settings.AntilinkMode}
	for _, day := range v.Days {
		overview.Messages += day.Messages
	}
	v.groupView = s.groupRow(d, g, overview)
	schedules, err := db.ListGroupSchedules(ctx, jid)
	if err != nil {
		return v, err
	}
	for _, j := range schedules {
		v.Schedules = append(v.Schedules, viewSchedule(j))
	}
	stats, err := db.ListGroupMemberStats(ctx, jid, 5)
	if err != nil {
		return v, err
	}
	for _, m := range stats {
		v.Top = append(v.Top, memberView{ID: s.auth.seal(m.MemberJID), Name: s.nameOf(ctx, m.MemberJID), Number: maskID(m.MemberJID), Messages: m.MsgCount, LastSeen: m.LastSeenAt})
	}
	if d.BotLabels != nil {
		l, err := d.BotLabels.View(ctx, jid)
		if err != nil {
			return v, err
		}
		v.Label = &labelView{Mode: l.Mode, Inherited: l.Inherited, Text: l.Text, Shown: l.Shown, ExpiresAt: l.ExpiresAt}
	}
	return v, nil
}

func viewSchedule(j store.GroupSchedule) scheduleView {
	return scheduleView{ID: j.ScheduleID, Action: j.Action, Kind: j.Kind, Time: j.TimeHHMM, Zone: j.TimeZone, Message: j.Message, NextAt: j.NextRunAt, Error: j.LastError != "", Paused: j.Paused}
}

func list(v []string) []string { return append([]string{}, v...) }

// nameOf is the display name a user last had, or "".
func (s *Server) nameOf(ctx context.Context, jid string) string {
	if p, err := s.opts.DB.GetProfile(ctx, jid); err == nil {
		return p.PushName
	}
	return ""
}

func (s *Server) groupMembers(ctx context.Context, d *commands.Deps, jid string) ([]memberView, error) {
	live, err := s.groupSnapshot(ctx, d, jid)
	if err != nil {
		s.opts.Logger.Warn("panel_group_read_failed", "err", err)
		return nil, errOffline
	}
	f, err := s.opts.DB.GetGroupFeatures(ctx, jid)
	if err != nil {
		return nil, err
	}
	stats, err := s.opts.DB.ListGroupMemberStats(ctx, jid, maxMemberStats)
	if err != nil {
		return nil, err
	}
	counted := make(map[string]store.GroupMemberStat, len(stats))
	for _, m := range stats {
		counted[m.MemberJID] = m
	}
	warned := map[string]int{}
	rows, _, err := s.opts.DB.ManualWarnList(ctx, jid, maxMemberStats, 0)
	if err != nil {
		return nil, err
	}
	for _, w := range rows {
		warned[w.MemberJID] = w.Count
	}
	black := map[string]bool{}
	for _, b := range f.Blacklist {
		black[b] = true
	}
	out := make([]memberView, 0, len(live.Members))
	for _, m := range live.Members {
		shown := m.JID
		if strings.HasSuffix(m.AltJID, "@s.whatsapp.net") {
			shown = m.AltJID
		}
		v := memberView{ID: s.auth.seal(m.JID), Name: m.Name, Number: maskID(shown), Owner: d.OwnerCheck != nil && d.OwnerCheck(m.JID, m.AltJID)}
		for _, id := range []string{m.JID, m.AltJID} {
			if id == "" {
				continue
			}
			v.Admin = v.Admin || slices.Contains(live.Detail.Admins, id)
			v.Self = v.Self || id == d.BotJID
			v.Messages += counted[id].MsgCount
			v.LastSeen = max(v.LastSeen, counted[id].LastSeenAt)
			v.Warnings = max(v.Warnings, warned[id])
			v.Blacklisted = v.Blacklisted || black[id]
			delete(black, id)
		}
		out = append(out, v)
	}
	// People who left stay on the blacklist until someone removes them.
	for id := range black {
		out = append(out, memberView{ID: s.auth.seal(id), Number: maskID(id), Blacklisted: true, Gone: true})
	}
	slices.SortStableFunc(out, func(a, b memberView) int {
		if a.Admin != b.Admin {
			if a.Admin {
				return -1
			}
			return 1
		}
		return int(b.Messages - a.Messages)
	})
	return out, nil
}

type bulkResult struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// bulkFeature changes one switch in several groups and reports each one.
func (s *Server) bulkFeature(r *http.Request) (any, error) {
	d, err := s.deps()
	if err != nil {
		return nil, err
	}
	var body struct {
		IDs   []string `json:"ids"`
		Key   string   `json:"key"`
		Value string   `json:"value"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	if len(body.IDs) == 0 || len(body.IDs) > maxBulkGroups {
		return nil, badRequest("Pilih 1 sampai 200 grup.")
	}
	out, tally := s.eachGroup(body.IDs, func(jid string) error { return d.SetGroupFeature(r.Context(), jid, body.Key, body.Value) })
	noteOf(r).after = body.Key + " " + body.Value + " di " + tally
	return out, nil
}

// eachGroup runs one change per group and says how many took it.
func (s *Server) eachGroup(ids []string, do func(jid string) error) (out []bulkResult, tally string) {
	failed := 0
	for _, id := range ids {
		res := bulkResult{ID: id, OK: true}
		jid, ok := s.auth.open(id)
		if !ok || !strings.HasSuffix(jid, "@g.us") {
			res.OK, res.Error = false, "Grup itu tidak ditemukan."
		} else {
			res.Name = s.groupName(jid)
			if err := do(jid); err != nil {
				res.OK, res.Error = false, publicMessage(settingFailure(err))
			}
		}
		if !res.OK {
			failed++
		}
		out = append(out, res)
	}
	return out, strconv.Itoa(len(out)-failed) + " dari " + strconv.Itoa(len(out)) + " grup"
}

// copyGroup gives several groups the settings of one.
func (s *Server) copyGroup(r *http.Request) (any, error) {
	d, err := s.deps()
	if err != nil {
		return nil, err
	}
	var body struct {
		From  string               `json:"from"`
		IDs   []string             `json:"ids"`
		Parts []commands.GroupPart `json:"parts"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	from, ok := s.auth.open(body.From)
	if !ok || !strings.HasSuffix(from, "@g.us") {
		return nil, notFound("Grup asalnya tidak ditemukan.")
	}
	if len(body.IDs) == 0 || len(body.IDs) > maxBulkGroups {
		return nil, badRequest("Pilih 1 sampai 200 grup.")
	}
	noteOf(r).target = from
	out, tally := s.eachGroup(body.IDs, func(jid string) error { return d.CopyGroupSettings(r.Context(), from, jid, body.Parts) })
	noteOf(r).after = "ke " + tally
	return out, nil
}

// pauseSchedule stops a schedule, or resumes it at its next normal time: what
// passed during the pause is not made up for.
func (s *Server) pauseSchedule(ctx context.Context, jid, id string, paused bool) error {
	list, err := s.opts.DB.ListGroupSchedules(ctx, jid)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(j store.GroupSchedule) bool { return j.ScheduleID == id })
	if i < 0 {
		return notFound("Jadwal itu sudah tidak ada.")
	}
	next, now := list[i].NextRunAt, time.Now()
	if !paused && next <= now.UnixMilli() {
		at, done := jobs.NextGroupScheduleRun(list[i], now)
		if done {
			return conflict("passed", "Waktu jadwal ini sudah lewat. Hapus lalu buat yang baru.")
		}
		next = at.UnixMilli()
	}
	return s.opts.DB.PauseGroupSchedule(ctx, jid, id, paused, next)
}
