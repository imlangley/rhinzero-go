package commands

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// Group settings shared by the group commands and the web panel.

// GroupFeature is one .on/.off switch with its current state.
type GroupFeature struct {
	Key        string `json:"key"`
	Label      string `json:"label"`
	Hint       string `json:"hint"`
	On         bool   `json:"on"`
	Moderation bool   `json:"moderation"` // needs the bot to be a group admin
}

// featuresWithoutAdmin are the group switches that delete nothing.
var featuresWithoutAdmin = map[string]bool{"mute": true, "onlyadmin": true, "ai": true}

// GroupFeatures lists every switch except antilink, which has a mode instead.
func GroupFeatures(f store.GroupFeatures, aiDefault bool) []GroupFeature {
	out := make([]GroupFeature, 0, len(groups.FeatureActions))
	for _, a := range groups.FeatureActions {
		if !a.Wired || a.Name == "antilink" {
			continue
		}
		label := labelFor(groupFeatureLabels, a.Name)
		on := groups.FeatureEnabled(f, a.Name)
		if a.Name == "ai" {
			on = f.AIInteractiveEnabled(aiDefault)
		}
		out = append(out, GroupFeature{Key: a.Name, Label: label.title, Hint: label.purpose, On: on, Moderation: a.Group && !featuresWithoutAdmin[a.Name]})
	}
	return out
}

// SetGroupFeature switches one feature; antilink also takes "kick".
func (d *Deps) SetGroupFeature(ctx context.Context, groupJID, key, value string) error {
	if key == "antilink" {
		mode, ok := map[string]string{"off": groups.AntilinkOff, "on": groups.AntilinkDelete, "kick": groups.AntilinkKick}[value]
		if !ok {
			return &SettingError{Text: "Pilihan antitautan itu tidak ada."}
		}
		return d.setAntilinkMode(ctx, groupJID, mode)
	}
	a, known := groups.KnownFeature(key)
	on, ok := parseOnOff(value)
	if !known || !a.Wired || !ok {
		return &SettingError{Text: "Fitur itu tidak dikenal."}
	}
	return d.setGroupFeature(ctx, groupJID, a.Name, on)
}

// setGroupFeature writes the feature document and the older settings columns
// that still mirror three of the switches.
func (d *Deps) setGroupFeature(ctx context.Context, groupJID, token string, on bool) error {
	if err := d.DB.SetGroupFeature(ctx, groupJID, func(f *store.GroupFeatures) {
		groups.ApplyGroupFeature(f, token, on)
		// v1: `.on welcome` also enables leave (group.js:575-581).
		if a, ok := groups.KnownFeature(token); ok && on && a.Pair != "" {
			groups.ApplyGroupFeature(f, a.Pair, true)
		}
	}); err != nil {
		return fmt.Errorf("group feature: %w", err)
	}
	if token != "welcome" && token != "antibot" && token != "antitoxic" {
		return nil
	}
	g, err := d.loadSettings(ctx, groupJID)
	if err != nil {
		return err
	}
	switch token {
	case "welcome": // the welcomer reads this column
		g.WelcomeEnabled = on
	case "antibot":
		g.AntibotEnabled = on
	case "antitoxic":
		g.AntitoxicEnabled = on
	}
	g.UpdatedAt = 0 // store stamps it
	return d.saveSettings(ctx, g)
}

// setAntilinkMode also seeds the link filter when deleting is switched on
// (v1 group.js:585-586).
func (d *Deps) setAntilinkMode(ctx context.Context, groupJID, mode string) error {
	g, err := d.loadSettings(ctx, groupJID)
	if err != nil {
		return err
	}
	g.AntilinkMode, g.UpdatedAt = mode, 0
	if err := d.saveSettings(ctx, g); err != nil {
		return err
	}
	if mode != groups.AntilinkDelete {
		return nil
	}
	if err := d.DB.SetGroupFeature(ctx, groupJID, func(f *store.GroupFeatures) {
		if len(f.Links) == 0 {
			f.Links = []string{defaultAntilinkLink}
		}
	}); err != nil {
		return fmt.Errorf("antilink links: %w", err)
	}
	return nil
}

func validWelcomeType(kind string) bool {
	switch kind {
	case welcomeTypeText, welcomeTypeImage, welcomeTypeLinkPreview, welcomeTypeOrder, welcomeTypeProduct:
		return true
	}
	return false
}

func badWelcomeTags(text string) []string {
	var bad []string
	for _, m := range welcomeTemplateTagRe.FindAllStringSubmatch(text, -1) {
		if m[1] != "subject" && m[1] != "members" && m[1] != "desc" {
			bad = append(bad, m[1])
		}
	}
	return bad
}

// setWelcome saves the type and, when given, the text of one notice.
func (d *Deps) setWelcome(ctx context.Context, groupJID string, leave bool, kind, text string) error {
	g, err := d.loadSettings(ctx, groupJID)
	if err != nil {
		return err
	}
	if text != "" {
		if leave {
			g.LeaveText = text
		} else {
			g.WelcomeText = text
		}
	}
	if !leave {
		g.WelcomeEnabled = true
	}
	if err := d.saveSettings(ctx, g); err != nil {
		return err
	}
	if err := d.DB.SetGroupFeature(ctx, groupJID, func(f *store.GroupFeatures) {
		if leave {
			f.LeaveType = kind
		} else {
			f.WelcomeType = kind
		}
	}); err != nil {
		return fmt.Errorf("setwelcome: save type: %w", err)
	}
	return nil
}

// SetWelcome is setWelcome with the checks of .setwelcome and .setleave.
func (d *Deps) SetWelcome(ctx context.Context, groupJID string, leave bool, kind, text string) error {
	text = strings.TrimSpace(text)
	if !validWelcomeType(kind) {
		return &SettingError{Text: "Jenis pesan itu tidak ada."}
	}
	if utf8.RuneCountInString(text) > maxWelcomeRunes {
		return &SettingError{Text: fmt.Sprintf("Teksnya paling panjang %d huruf.", maxWelcomeRunes)}
	}
	if bad := badWelcomeTags(text); len(bad) > 0 {
		return &SettingError{Text: "Penanda <" + strings.Join(bad, ">, <") + "> tidak dikenal. Yang bisa: <members>, <subject>, <desc>."}
	}
	return d.setWelcome(ctx, groupJID, leave, kind, text)
}

const (
	maxWelcomeRunes = 4000
	maxSchedules    = 50
	maxScheduleText = 4000
)

// GroupList names one word list of a group.
type GroupList string

const (
	GroupLinks    GroupList = "links"
	GroupBadwords GroupList = "badwords"
	GroupCommands GroupList = "commands"
)

// ChangeGroupList adds or removes one entry under the rules of .antilink,
// .antitoxic and .bancmd.
func (d *Deps) ChangeGroupList(ctx context.Context, groupJID string, list GroupList, value string, add bool) error {
	value = strings.TrimSpace(value)
	if list == GroupCommands {
		return d.changeBannedCommands(ctx, groupJID, strings.ToLower(value), add)
	}
	get, set, kind := func(f *store.GroupFeatures) []string { return f.Links }, func(f *store.GroupFeatures, v []string) { f.Links = v }, "link"
	switch list {
	case GroupLinks:
	case GroupBadwords:
		get, set, kind = func(f *store.GroupFeatures) []string { return f.Badwords }, func(f *store.GroupFeatures, v []string) { f.Badwords = v }, "kata"
	default:
		return &SettingError{Text: "Daftar itu tidak dikenal."}
	}
	if add {
		if _, err := validateListValue(kind, value); err != nil {
			return &SettingError{Text: "Isinya tidak bisa dipakai. Tulis satu kata atau satu tautan tanpa spasi."}
		}
		f, err := d.DB.GetGroupFeatures(ctx, groupJID)
		if err != nil {
			return fmt.Errorf("group list read: %w", err)
		}
		if len(get(&f)) >= maxListEntries {
			return &SettingError{Text: fmt.Sprintf("Daftarnya penuh, paling banyak %d.", maxListEntries)}
		}
	}
	return updateGroupList(ctx, d.DB, groupJID, get, set, []string{value}, add)
}

func (d *Deps) changeBannedCommands(ctx context.Context, groupJID, name string, add bool) error {
	if add {
		route, ok := d.Router.Lookup(name)
		if !ok || route.Spec.Hidden {
			return &SettingError{Text: "Perintah itu tidak ada."}
		}
		name = route.Name()
		if name == "bancmd" || name == "unbancmd" {
			return &SettingError{Text: "Perintah itu tidak bisa dimatikan."}
		}
	}
	g, err := d.loadSettings(ctx, groupJID)
	if err != nil {
		return err
	}
	next := slices.DeleteFunc(groups.BannedCmds(g), func(c string) bool { return strings.EqualFold(c, name) })
	if add {
		next = append(next, name)
	}
	g.BannedCmdsJSON = groups.SetBannedCmds(next)
	return d.saveSettings(ctx, g)
}

// ScheduleRequest is one new open, close or message schedule in WIB.
type ScheduleRequest struct {
	Action  string `json:"action"` // open | close | none
	Kind    string `json:"kind"`   // daily | weekly | once
	Time    string `json:"time"`   // HH:MM
	Day     string `json:"day"`    // weekly: senin..minggu
	Date    string `json:"date"`   // once: 2006-01-02
	Message string `json:"message"`
}

// AddGroupSchedule saves a schedule that the shared schedule job runs.
func (d *Deps) AddGroupSchedule(ctx context.Context, groupJID string, r ScheduleRequest, now time.Time) error {
	action, ok := groups.ScheduleAction(r.Action)
	if !ok {
		return &SettingError{Text: "Pilih buka, tutup, atau kirim pesan."}
	}
	r.Message = strings.TrimSpace(r.Message)
	if utf8.RuneCountInString(r.Message) > maxScheduleText || (action == "none" && r.Message == "") {
		return &SettingError{Text: "Isi pesannya, paling panjang 4.000 huruf."}
	}
	hh, mm, ok := groups.ParseHHMM(r.Time)
	if !ok {
		return &SettingError{Text: "Jamnya tidak bisa dibaca."}
	}
	loc := groups.LocationForTimeZone(store.DefaultGroupTimeZone)
	s := store.GroupSchedule{GroupJID: groupJID, Message: r.Message, Action: action, Kind: r.Kind, TimeHHMM: r.Time, DaysJSON: "[]",
		TimeZone: store.DefaultGroupTimeZone, Status: store.GroupSchedulePending, CreatedAt: now.UnixMilli()}
	var next time.Time
	switch r.Kind {
	case "daily":
		next = groups.NextDailyRun(now, hh, mm, loc)
	case "weekly":
		day, ok := groups.ParseWeekday(r.Day)
		if !ok {
			return &SettingError{Text: "Harinya tidak dikenal."}
		}
		s.DaysJSON = `["` + groups.WeekdayName(day) + `"]`
		next = groups.NextWeeklyRun(now, day, hh, mm, loc)
	case "once":
		date, err := time.ParseInLocation(time.DateOnly, r.Date, loc)
		if err != nil {
			return &SettingError{Text: "Tanggalnya tidak bisa dibaca."}
		}
		next = date.Add(time.Duration(hh)*time.Hour + time.Duration(mm)*time.Minute)
		if !next.After(now) || next.After(now.AddDate(1, 0, 0)) {
			return &SettingError{Text: "Pilih waktu yang belum lewat dan paling lama setahun lagi."}
		}
	default:
		return &SettingError{Text: "Pilih harian, mingguan, atau sekali."}
	}
	existing, err := d.DB.ListGroupSchedules(ctx, groupJID)
	if err != nil {
		return fmt.Errorf("schedule list: %w", err)
	}
	if len(existing) >= maxSchedules {
		return &SettingError{Text: fmt.Sprintf("Jadwal grup ini penuh, paling banyak %d.", maxSchedules)}
	}
	for _, e := range existing {
		// .schedule delete finds a daily entry by its time, so times stay unique.
		if e.Kind == s.Kind && e.TimeHHMM == s.TimeHHMM && e.DaysJSON == s.DaysJSON && (s.Kind == "daily" || e.NextRunAt == next.UnixMilli()) {
			return &SettingError{Text: "Sudah ada jadwal di waktu itu."}
		}
	}
	if s.ScheduleID, err = store.NewGroupScheduleID(); err != nil {
		return fmt.Errorf("schedule id: %w", err)
	}
	s.NextRunAt = next.UnixMilli()
	return d.DB.UpsertGroupSchedule(ctx, s)
}

// GroupSnapshotOf reads one group's live detail and roster.
func (d *Deps) GroupSnapshotOf(ctx context.Context, groupJID string) (GroupSnapshot, error) {
	if snap, ok := d.GroupLister.(GroupSnapshotter); ok {
		return snap.GroupSnapshot(ctx, groupJID, "")
	}
	return GroupSnapshot{}, errors.New("group snapshot: WhatsApp is not connected")
}

// liveBotAdmin re-reads the group, because the bot may have lost its rank
// since the page was opened.
func (d *Deps) liveBotAdmin(ctx context.Context, groupJID string) (GroupSnapshot, error) {
	snap, err := d.GroupSnapshotOf(ctx, groupJID)
	if err != nil {
		return snap, err
	}
	if !snap.Detail.IsBotAdmin {
		return snap, &SettingError{Text: "Bot bukan admin di grup ini. Jadikan admin dulu dari WhatsApp."}
	}
	return snap, nil
}

// EditGroup changes the live group: name, description, open or closed.
func (d *Deps) EditGroup(ctx context.Context, groupJID, what, value string) error {
	limits := map[string]int{"name": maxGroupNameRunes, "description": maxGroupDescriptionRunes}
	if limit, ok := limits[what]; ok && !validGroupDetailText(value, limit) {
		return &SettingError{Text: fmt.Sprintf("Isinya harus 1 sampai %d huruf dalam satu baris.", limit)}
	}
	if d.GroupsTransport == nil {
		return &SettingError{Text: "WhatsApp belum tersambung."}
	}
	if _, err := d.liveBotAdmin(ctx, groupJID); err != nil {
		return err
	}
	details := groupDetailsTransportOf(d)
	switch what {
	case "name", "description":
		if details == nil {
			return &SettingError{Text: "WhatsApp belum tersambung."}
		}
		if what == "name" {
			return details.GroupSetName(ctx, groupJID, value)
		}
		return details.GroupSetDescription(ctx, groupJID, value)
	case "open", "close":
		return d.GroupsTransport.GroupSetOpen(ctx, groupJID, what == "close")
	}
	return &SettingError{Text: "Perubahan itu tidak dikenal."}
}

// GroupInvite returns the invite link; reset makes the old one stop working.
func (d *Deps) GroupInvite(ctx context.Context, groupJID string, reset bool) (string, error) {
	if d.GroupsTransport == nil {
		return "", &SettingError{Text: "WhatsApp belum tersambung."}
	}
	if _, err := d.liveBotAdmin(ctx, groupJID); err != nil {
		return "", err
	}
	return d.GroupsTransport.GroupInviteLink(ctx, groupJID, reset)
}

// SetGroupPhoto replaces a group's photo.
func (d *Deps) SetGroupPhoto(ctx context.Context, groupJID string, data []byte) error {
	setter := groupProfilePhotoSetterOf(d)
	if setter == nil {
		return &SettingError{Text: "WhatsApp belum tersambung."}
	}
	photo, err := profilePhotoJPEG(data)
	if err != nil {
		return &SettingError{Text: "Gambar itu tidak bisa dibaca. Pakai JPG, PNG, atau WebP."}
	}
	if _, err := d.liveBotAdmin(ctx, groupJID); err != nil {
		return err
	}
	_, err = setter.SetGroupProfilePhoto(ctx, groupJID, photo)
	return err
}

// JoinGroup accepts an invite link.
func (d *Deps) JoinGroup(ctx context.Context, link string) (string, error) {
	code := gcInviteCode(link)
	if code == "" || len(code) > maxInviteCodeLen {
		return "", &SettingError{Text: "Tautan undangannya tidak dikenal. Contoh: https://chat.whatsapp.com/xxxx"}
	}
	joiner := groupJoinerOf(d)
	if joiner == nil {
		return "", &SettingError{Text: "WhatsApp belum tersambung."}
	}
	return joiner.JoinGroupByInvite(ctx, code)
}

// ChangeGroupMember runs one member action after checking the live group.
func (d *Deps) ChangeGroupMember(ctx context.Context, groupJID, memberJID, action string) error {
	if d.GroupsTransport == nil {
		return &SettingError{Text: "WhatsApp belum tersambung."}
	}
	var snap GroupSnapshot
	var err error
	if action == "unwarn" || action == "unblacklist" || action == "warn" {
		snap, err = d.GroupSnapshotOf(ctx, groupJID)
	} else {
		snap, err = d.liveBotAdmin(ctx, groupJID)
	}
	if err != nil {
		return err
	}
	if action == "add" {
		return d.GroupsTransport.GroupAdd(ctx, groupJID, memberJID)
	}
	i := slices.IndexFunc(snap.Members, func(m GroupMemberName) bool {
		return sameUserJID(m.JID, memberJID) || sameUserJID(m.AltJID, memberJID)
	})
	switch {
	case action == "unblacklist":
		return d.unblacklist(ctx, groupJID, memberJID)
	case i < 0:
		return &SettingError{Text: "Orang itu sudah tidak ada di grup ini."}
	}
	m := snap.Members[i]
	isOwner := d.OwnerCheck != nil && d.OwnerCheck(m.JID, m.AltJID)
	isBot := sameUserJID(m.JID, d.BotJID) || sameUserJID(m.AltJID, d.BotJID)
	switch action {
	case "promote":
		return d.GroupsTransport.GroupPromote(ctx, groupJID, m.JID)
	case "demote", "kick":
		if isBot || isOwner {
			return &SettingError{Text: "Bot dan owner tidak bisa dikeluarkan atau diturunkan dari sini."}
		}
		if action == "demote" {
			return d.GroupsTransport.GroupDemote(ctx, groupJID, m.JID)
		}
		return d.GroupsTransport.GroupKick(ctx, groupJID, m.JID)
	case "warn", "blacklist":
		if d.warnTargetProtected(m, snap.Detail, "") {
			return &SettingError{Text: "Admin, owner, dan bot tidak bisa diberi peringatan atau masuk daftar hitam."}
		}
		if action == "warn" {
			_, err := d.DB.ManualWarnAdd(ctx, groupJID, m.JID, time.Now().UnixMilli())
			return err
		}
		return updateGroupList(ctx, d.DB, groupJID, blacklistOf, setBlacklist, []string{credits.CanonicalUserJID(m.JID)}, true)
	case "unwarn":
		_, err := d.DB.ManualWarnDecrement(ctx, groupJID, m.JID, time.Now().UnixMilli())
		return err
	}
	return &SettingError{Text: "Tindakan itu tidak dikenal."}
}

func blacklistOf(f *store.GroupFeatures) []string     { return f.Blacklist }
func setBlacklist(f *store.GroupFeatures, v []string) { f.Blacklist = v }

func (d *Deps) unblacklist(ctx context.Context, groupJID, memberJID string) error {
	return updateGroupList(ctx, d.DB, groupJID, blacklistOf, setBlacklist, []string{credits.CanonicalUserJID(memberJID), memberJID}, false)
}

// LeaveGroup makes the bot leave; the leave event then drops its group data.
func (d *Deps) LeaveGroup(ctx context.Context, groupJID string) error {
	if d.GroupLister == nil {
		return &SettingError{Text: "WhatsApp belum tersambung."}
	}
	return d.GroupLister.LeaveGroup(ctx, groupJID)
}
