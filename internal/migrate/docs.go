package migrate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// Whole-collection JSON documents: one file (or one legacy doc table row)
// per collection. Per-chat data lives as object keys inside the document.
var docCollectionNames = []string{
	"cmd", "preferences", "users", "badwords", "links", "lids",
	"fquoted", "audio", "setCmd", "response",
}

var docArrayCollections = map[string]bool{
	"badwords": true, "links": true, "lids": true,
}

var prefBoolKeys = map[string]bool{
	"welcome": true, "leave": true, "mute": true, "onlyadmin": true,
	"antitagall": true, "antitagsw": true, "antibot": true, "antitoxic": true,
	"antidelete": true, "autosticker": true, "autodownload": true,
	"antiimg": true, "antivid": true, "antivoice": true, "antidoct": true,
	"antistk": true, "antistkpck": true, "antiaud": true,
}

// v1 stores preferences[chat].ai_interactive as BOOLEAN, seeded from
// cfg.ai_interactive[group|private] (helpers/client.js:184-185,
// helpers/Events/ai.js:245,250). A config-shaped object is not v1 evidence:
// preserve it only as an inert extra so it can never enable group AI.
var prefObjectKeys = map[string]bool{"ai_interactive": true}

var prefArrayKeys = map[string]bool{
	"links": true, "badwords": true, "cmdblocked": true, "blacklist": true,
}

var prefStringKeys = map[string]bool{"wtype": true, "ltype": true}

type docCollection struct {
	object  map[string]json.RawMessage
	array   []json.RawMessage
	isArray bool
}

type prefSource struct {
	chat       string
	features   map[string]json.RawMessage
	wtxt, ltxt string
	banned     []string
}

type scheduleSource struct {
	id, groupJID, message string
	action, kind, hhmm    string
	daysJSON, timeZone    string
	onceAt                int64
}

type audioSource struct{ list, url string }

type lidSource struct{ jid, lid string }

type userSource struct {
	key, jid string
	raw      json.RawMessage
}

type setCmdSource struct {
	hash, command, args string
}

type docSource struct {
	collections map[string]*docCollection
	docCounts   map[string]int
	prefs       []prefSource
	schedules   []scheduleSource
	audio       []audioSource
	badwords    []string
	lids        []lidSource
	users       []userSource
	setcmds     []setCmdSource
	digest      string
}

type digestEntry struct {
	collection string
	key        string
	payloadLen int
	value      []byte // expected canonical payload; digest itself uses length only
}

func newDocSource() *docSource {
	d := &docSource{
		collections: make(map[string]*docCollection, len(docCollectionNames)),
		docCounts:   make(map[string]int, len(docCollectionNames)),
	}
	for _, name := range docCollectionNames {
		d.collections[name] = &docCollection{object: map[string]json.RawMessage{}, isArray: docArrayCollections[name]}
	}
	return d
}

func (d *docSource) hasEntries() bool {
	for _, c := range d.collections {
		if len(c.object) > 0 || len(c.array) > 0 {
			return true
		}
	}
	return false
}

func (d *docSource) entries() []digestEntry {
	var out []digestEntry
	for name, c := range d.collections {
		if c.isArray {
			for i, raw := range c.array {
				out = append(out, digestEntry{collection: name, key: fmt.Sprintf("%06d", i), payloadLen: len(raw)})
			}
			continue
		}
		for key, raw := range c.object {
			out = append(out, digestEntry{collection: name, key: key, payloadLen: len(raw)})
		}
	}
	return out
}

// readDocSources merges legacy whole-collection SQLite doc rows first, then
// JSON files (files are canonical on a host where both exist). Strict corrupt
// documents abort before any target write; lenient mode counts and skips them.
func readDocSources(ctx context.Context, db *sql.DB, opts Options, groupJIDs map[string]bool, report *Report, strict bool) (*docSource, error) {
	d := newDocSource()
	for _, name := range docCollectionNames {
		ok, err := tableExists(ctx, db, name)
		if err != nil {
			return d, err
		}
		if !ok {
			continue
		}
		rows, err := db.QueryContext(ctx, `SELECT doc FROM "`+name+`" ORDER BY _id`)
		if err != nil {
			return d, fmt.Errorf("migration: read doc table %s: %w", name, err)
		}
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				rows.Close()
				return d, err
			}
			if err := d.merge(name, raw, "sqlite", strict, report); err != nil {
				rows.Close()
				return d, err
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return d, fmt.Errorf("migration: scan doc table %s: %w", name, err)
		}
		rows.Close()
	}
	if opts.V1DataDir != "" {
		for _, name := range docCollectionNames {
			path := filepath.Join(opts.V1DataDir, name+".json")
			if name == "users" {
				path = filepath.Join(opts.V1DataDir, "user", "users.json")
			}
			raw, err := os.ReadFile(path)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return d, fmt.Errorf("migration: read doc file %s: %w", name, err)
			}
			if err := d.merge(name, raw, "file", strict, report); err != nil {
				return d, err
			}
		}
	}
	d.countSources(report)
	d.digest = digestOf(d.entries())
	report.DocSourceDigest = d.digest
	if err := d.buildPlans(opts, groupJIDs, report, strict); err != nil {
		return d, err
	}
	return d, nil
}

func (d *docSource) merge(name string, raw []byte, origin string, strict bool, report *Report) error {
	bad := func(detail string) error {
		report.SkippedCorruptDoc++
		err := fmt.Errorf("%w: collection=%s source=%s: %s", ErrCorruptV1Document, name, origin, detail)
		if strict {
			return err
		}
		return nil
	}
	c := d.collections[name]
	if c.isArray {
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err != nil || arr == nil {
			return bad("invalid array document")
		}
		c.array = append(c.array, arr...)
		d.docCounts[name]++
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return bad("invalid object document")
	}
	for key, value := range obj {
		cp := make([]byte, len(value))
		copy(cp, value)
		c.object[key] = cp
	}
	d.docCounts[name]++
	return nil
}

func (d *docSource) collection(name string) *docCollection { return d.collections[name] }

func (d *docSource) countSources(report *Report) {
	report.SourceCmdDocs = int64(d.docCounts["cmd"])
	prefs := d.collection("preferences")
	report.SourcePrefChats = int64(len(prefs.object))
	for _, raw := range prefs.object {
		obj, ok := decodeObject(raw)
		if !ok {
			continue
		}
		for key, value := range obj {
			switch {
			case prefBoolKeys[key], prefStringKeys[key], prefArrayKeys[key], prefObjectKeys[key]:
				if validTypedValue(key, value) {
					report.SourcePrefToggles++
				}
			case key == "schedules":
				if arr, valid := decodeArray(value); valid {
					report.SourcePrefSchedules += int64(len(arr))
				}
			case key == "opentime", key == "closetime":
				sched, valid := decodeObject(value)
				if !valid {
					continue
				}
				if hasJSON(sched["weekly"]) {
					if weekly, valid := decodeObject(sched["weekly"]); valid {
						for _, rawTimes := range weekly {
							if times, ok := decodeArray(rawTimes); ok {
								report.SourcePrefSchedules += int64(len(times))
							}
						}
					}
				}
				if hasJSON(sched["once"]) {
					if once, valid := decodeArray(sched["once"]); valid {
						report.SourcePrefSchedules += int64(len(once))
					}
				}
			}
		}
	}
	report.SourceUsers = int64(len(d.collection("users").object))
	report.SourceBadwords = int64(len(d.collection("badwords").array))
	report.SourceLinksGlobal = int64(len(d.collection("links").array))
	report.SourceLids = int64(len(d.collection("lids").array))
	report.SourceFquoted = int64(len(d.collection("fquoted").object))
	audio := d.collection("audio")
	report.SourceAudioLists = int64(len(audio.object))
	for _, raw := range audio.object {
		if urls, ok := decodeArray(raw); ok {
			report.SourceAudioURLs += int64(len(urls))
		}
	}
	report.SourceSetCmd = int64(len(d.collection("setCmd").object))
	report.SourceResponse = int64(len(d.collection("response").object))
}

func (d *docSource) buildPlans(opts Options, groupJIDs map[string]bool, report *Report, strict bool) error {
	corrupt := func(detail string) error {
		report.SkippedCorruptDoc++
		err := fmt.Errorf("%w: %s", ErrCorruptV1Document, detail)
		if strict {
			return err
		}
		return nil
	}
	if err := d.planPreferences(groupJIDs, corrupt, report); err != nil {
		return err
	}
	if err := d.planAudio(corrupt, report); err != nil {
		return err
	}
	if err := d.planBadwords(corrupt, report); err != nil {
		return err
	}
	if err := d.planLIDs(opts, corrupt, report); err != nil {
		return err
	}
	if err := d.planUsers(opts, report); err != nil {
		return err
	}
	if err := d.planSetCmd(opts, corrupt, report); err != nil {
		return err
	}
	report.SkippedCmd = report.SourceCmdDocs
	report.SkippedLinksGlobal = report.SourceLinksGlobal
	report.SkippedFquoted = report.SourceFquoted
	report.SkippedResponse = report.SourceResponse
	report.TargetCustomResponses = 0
	return nil
}

func collectGroupJIDs(docs []document) map[string]bool {
	out := make(map[string]bool, len(docs))
	for _, doc := range docs {
		jid := firstStr(doc.fields, "groupJid", "jid", "id")
		if jid == "" {
			if meta := obj(doc.fields, "metadata"); meta != nil {
				jid = str(meta, "id")
			}
		}
		if jid == "" {
			jid = doc.id
		}
		if jid != "" {
			out[jid] = true
		}
	}
	return out
}

func sortedKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (d *docSource) planPreferences(groupJIDs map[string]bool, corrupt func(string) error, report *Report) error {
	prefs := d.collection("preferences")
	sourceIndex := 0
	for _, chat := range sortedKeys(prefs.object) {
		if !strings.HasSuffix(chat, "@g.us") {
			report.SkippedPrivatePref++
			continue
		}
		if !groupJIDs[chat] {
			report.SkippedPrefNoGroup++
			continue
		}
		doc, ok := decodeObject(prefs.object[chat])
		if !ok {
			if err := corrupt("invalid preference chat document"); err != nil {
				return err
			}
			continue
		}
		p := prefSource{chat: chat, features: map[string]json.RawMessage{}}
		for _, key := range sortedKeys(doc) {
			raw := doc[key]
			switch {
			case prefBoolKeys[key], prefStringKeys[key], prefArrayKeys[key] && key != "cmdblocked":
				if !validTypedValue(key, raw) {
					if err := corrupt("invalid preference feature value"); err != nil {
						return err
					}
					continue
				}
				cp := make([]byte, len(raw))
				copy(cp, raw)
				p.features[key] = cp
			case prefObjectKeys[key]:
				if err := applyAIFeature(&p, raw); err != nil {
					if err := corrupt("invalid ai_interactive preference"); err != nil {
						return err
					}
					continue
				}
			case key == "wtxt", key == "ltxt":
				value, valid := decodeString(raw)
				if !valid {
					if err := corrupt("invalid preference notice text"); err != nil {
						return err
					}
					continue
				}
				if key == "wtxt" {
					p.wtxt = value
				} else {
					p.ltxt = value
				}
			case key == "cmdblocked":
				values, ok := decodeStringArray(raw)
				if !ok {
					if err := corrupt("invalid command block list"); err != nil {
						return err
					}
					continue
				}
				p.banned, _ = unionStringLists(nil, values)
			case key == "schedules":
				items, ok := decodeArray(raw)
				if !ok {
					if err := corrupt("invalid schedule list"); err != nil {
						return err
					}
					continue
				}
				for _, item := range items {
					s, ok := parseScheduleItem(item, "", sourceIndex, chat, "daily", "")
					if !ok {
						if err := corrupt("invalid daily schedule"); err != nil {
							return err
						}
						continue
					}
					d.schedules = append(d.schedules, s)
					sourceIndex++
				}
			case key == "opentime", key == "closetime":
				action := "open"
				if key == "closetime" {
					action = "close"
				}
				schedules, ok, err := parseOpenClose(raw, action, &sourceIndex, chat, corrupt)
				if err != nil {
					return err
				}
				if ok {
					d.schedules = append(d.schedules, schedules...)
				}
			}
		}
		d.prefs = append(d.prefs, p)
	}
	return nil
}

func validTypedValue(key string, raw json.RawMessage) bool {
	switch {
	case prefBoolKeys[key]:
		_, ok := decodeBool(raw)
		return ok
	case prefStringKeys[key]:
		_, ok := decodeString(raw)
		return ok
	case prefArrayKeys[key]:
		_, ok := decodeArray(raw)
		return ok
	case prefObjectKeys[key]:
		if _, ok := decodeBool(raw); ok {
			return true
		}
		obj, ok := decodeObject(raw)
		if !ok {
			return false
		}
		_, hasGroup := decodeBool(obj["group"])
		_, hasPrivate := decodeBool(obj["private"])
		_, groupPresent := obj["group"]
		_, privatePresent := obj["private"]
		return (hasGroup || hasPrivate) && (!groupPresent || hasGroup) && (!privatePresent || hasPrivate)
	}
	return false
}

// applyAIFeature keeps the real v1 boolean typed. An object form is not a v1
// preference: preserve it under an extras key without deriving any permission.
func applyAIFeature(p *prefSource, raw json.RawMessage) error {
	if !validTypedValue("ai_interactive", raw) {
		return fmt.Errorf("%w: invalid ai_interactive", ErrCorruptV1Document)
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	if _, isObject := decodeObject(raw); isObject {
		p.features["ai_interactive_unrecognized"] = cp
		return nil
	}
	p.features["ai_interactive"] = cp
	return nil
}

func parseOpenClose(raw json.RawMessage, action string, sourceIndex *int, chat string, corrupt func(string) error) ([]scheduleSource, bool, error) {
	doc, ok := decodeObject(raw)
	if !ok {
		if err := corrupt("invalid open/close schedule document"); err != nil {
			return nil, false, err
		}
		return nil, false, nil
	}
	var out []scheduleSource
	if hasJSON(doc["weekly"]) {
		weekly, valid := decodeObject(doc["weekly"])
		if !valid {
			if err := corrupt("invalid weekly schedule map"); err != nil {
				return nil, false, err
			}
		} else {
			for _, day := range sortedKeys(weekly) {
				times, valid := decodeStringArray(weekly[day])
				if !valid {
					if err := corrupt("invalid weekly schedule list"); err != nil {
						return nil, false, err
					}
					continue
				}
				days, _ := json.Marshal([]string{day})
				for _, hhmm := range times {
					s, valid := parseScheduleItem(nil, hhmm, *sourceIndex, chat, "weekly", string(days))
					if !valid {
						if err := corrupt("invalid weekly schedule time"); err != nil {
							return nil, false, err
						}
						continue
					}
					s.action, s.timeZone = action, store.DefaultGroupTimeZone
					out = append(out, s)
					*sourceIndex++
				}
			}
		}
	}
	if hasJSON(doc["once"]) {
		once, valid := decodeArray(doc["once"])
		if !valid {
			if err := corrupt("invalid one-shot schedule list"); err != nil {
				return nil, false, err
			}
		} else {
			for _, item := range once {
				s, valid := parseScheduleItem(item, "", *sourceIndex, chat, "once", "[]")
				if !valid {
					if err := corrupt("invalid one-shot schedule"); err != nil {
						return nil, false, err
					}
					continue
				}
				if s.action == "" {
					s.action = action
				}
				s.timeZone, s.daysJSON = store.DefaultGroupTimeZone, "[]"
				out = append(out, s)
				*sourceIndex++
			}
		}
	}
	return out, true, nil
}

// parseScheduleItem accepts either a v1 schedule object or an explicit HH:MM
// for weekly rows. Action tokens follow v1's stored values, not command words.
func parseScheduleItem(raw json.RawMessage, hhmm string, index int, chat, kind, days string) (scheduleSource, bool) {
	s := scheduleSource{
		id:       "v1pref_" + sha256Hex(chat+"|"+strconv.Itoa(index)),
		groupJID: chat,
		kind:     kind,
		daysJSON: days,
		timeZone: store.DefaultGroupTimeZone,
	}
	if kind == "once" {
		obj, ok := decodeObject(raw)
		if !ok {
			return scheduleSource{}, false
		}
		stamp, ok := decodeString(obj["time"])
		if !ok {
			return scheduleSource{}, false
		}
		rawTime, _ := json.Marshal(stamp)
		s.onceAt = timestamp(map[string]json.RawMessage{"time": rawTime}, "time", 0)
		if s.onceAt <= 0 {
			return scheduleSource{}, false
		}
		if action, ok := decodeString(obj["action"]); ok {
			s.action = mapV1ScheduleAction(action)
		}
		if s.action == "" {
			return scheduleSource{}, false
		}
		return s, true
	}
	if kind == "daily" {
		obj, ok := decodeObject(raw)
		if !ok {
			return scheduleSource{}, false
		}
		value, ok := decodeString(obj["time"])
		if !ok {
			return scheduleSource{}, false
		}
		s.hhmm = value
		if msg, ok := decodeString(obj["msg"]); ok {
			s.message = msg
		}
		if zone, ok := decodeString(obj["timeZone"]); ok {
			s.timeZone = zone
		}
		if action, ok := decodeString(obj["action"]); ok {
			s.action = mapV1ScheduleAction(action)
		}
	} else {
		s.hhmm = hhmm
	}
	if s.action == "" {
		if kind == "weekly" {
			s.action = "none" // caller supplies open/close from the parent document
		} else {
			return scheduleSource{}, false
		}
	}
	if _, _, ok := groups.ParseHHMM(s.hhmm); !ok {
		return scheduleSource{}, false
	}
	if !groups.ValidTimeZone(s.timeZone) {
		s.timeZone = store.DefaultGroupTimeZone
	}
	return s, true
}

func mapV1ScheduleAction(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "not_announcement":
		return "open"
	case "announcement":
		return "close"
	case "-":
		return "none"
	}
	if action, ok := groups.ScheduleAction(raw); ok {
		return action
	}
	return ""
}

func (d *docSource) planAudio(corrupt func(string) error, report *Report) error {
	seen := map[string]bool{}
	for _, list := range sortedKeys(d.collection("audio").object) {
		values, ok := decodeStringArray(d.collection("audio").object[list])
		if !ok {
			if err := corrupt("invalid audio list"); err != nil {
				return err
			}
			continue
		}
		if !store.ValidAudioList(list) {
			report.SkippedUnknownList += int64(len(values))
			continue
		}
		for _, value := range values {
			url := strings.TrimSpace(value)
			if !store.ValidAudioListURL(url) {
				report.SkippedInvalidURL++
				continue
			}
			key := list + "\x00" + url
			if seen[key] {
				continue
			}
			seen[key] = true
			d.audio = append(d.audio, audioSource{list: list, url: url})
		}
	}
	return nil
}

// planBadwords imports v1's GLOBAL Data.badwords (owner content, not personal
// data) into the new global_badwords list by default. A non-string entry is a
// corrupt document (aborts in strict mode); a word outside the store's
// rune bounds is skipped; duplicates are collapsed; the list is capped. Every
// planned word is counted as TargetBadwords; every dropped word as
// SkippedBadwords, so the report replaces the old skip-only line.
func (d *docSource) planBadwords(corrupt func(string) error, report *Report) error {
	seen := map[string]bool{}
	for _, raw := range d.collection("badwords").array {
		value, ok := decodeString(raw)
		if !ok {
			if err := corrupt("invalid badword entry"); err != nil {
				return err
			}
			continue
		}
		// A word shorter than the floor is v1's dropped input, not corruption;
		// an overlong word is a corrupt document (abort strict / skip lenient).
		trimmed := strings.TrimSpace(value)
		n := len([]rune(trimmed))
		if n < store.MinBadwordRunes {
			report.SkippedBadwords++
			continue
		}
		if n > store.MaxBadwordRunes {
			if err := corrupt("overlong badword entry"); err != nil {
				return err
			}
			continue
		}
		word := trimmed
		if seen[word] {
			continue
		}
		if len(d.badwords) >= store.MaxBadwords {
			report.SkippedCap++
			continue
		}
		seen[word] = true
		d.badwords = append(d.badwords, word)
	}
	return nil
}

func (d *docSource) planLIDs(opts Options, corrupt func(string) error, report *Report) error {
	if !opts.ImportLIDs {
		report.SkippedLIDs = report.SourceLids
		return nil
	}
	for _, raw := range d.collection("lids").array {
		obj, ok := decodeObject(raw)
		if !ok {
			if err := corrupt("invalid lid entry"); err != nil {
				return err
			}
			continue
		}
		lid, valid := decodeString(obj["lid"])
		id, validID := decodeString(obj["id"])
		if !valid || !validID || lid == "" {
			if err := corrupt("incomplete lid entry"); err != nil {
				return err
			}
			continue
		}
		digits := digitsOnly(id)
		if len(digits) < 5 {
			report.SkippedUnmappedLID++
			continue
		}
		d.lids = append(d.lids, lidSource{jid: digits + "@s.whatsapp.net", lid: lid})
	}
	return nil
}

func (d *docSource) planUsers(opts Options, report *Report) error {
	if !opts.ImportUsers {
		report.SkippedUsers = report.SourceUsers
		return nil
	}
	for _, key := range sortedKeys(d.collection("users").object) {
		digits := digitsOnly(key)
		if len(digits) < 5 {
			report.SkippedUsers++
			continue
		}
		d.users = append(d.users, userSource{key: key, jid: digits + "@s.whatsapp.net", raw: d.collection("users").object[key]})
	}
	return nil
}

func (d *docSource) planSetCmd(opts Options, corrupt func(string) error, report *Report) error {
	if opts.SetCmdChat == "" {
		report.SkippedSetCmd = report.SourceSetCmd
		return nil
	}
	for _, key := range sortedKeys(d.collection("setCmd").object) {
		rawHash, err := base64.StdEncoding.DecodeString(key)
		if err != nil || base64.StdEncoding.EncodeToString(rawHash) != key {
			report.SkippedSetCmd++
			continue
		}
		hash, err := store.NormalizeCustomMediaHash(rawHash)
		if err != nil || hash != key {
			report.SkippedSetCmd++
			continue
		}
		caption, ok := decodeString(d.collection("setCmd").object[key])
		if !ok {
			if err := corrupt("invalid setcmd caption"); err != nil {
				return err
			}
			continue
		}
		command, args := splitCommandCaption(caption)
		if command == "" || len(command)+len(args) > store.MaxCustomCommandBytes {
			report.SkippedSetCmd++
			continue
		}
		d.setcmds = append(d.setcmds, setCmdSource{hash: hash, command: command, args: args})
	}
	return nil
}

func splitCommandCaption(caption string) (string, string) {
	value := strings.TrimSpace(caption)
	if value == "" {
		return "", ""
	}
	i := strings.IndexAny(value, " \t\r\n")
	if i < 0 {
		return strings.ToLower(value), ""
	}
	return strings.ToLower(value[:i]), strings.TrimSpace(value[i+1:])
}

func importDocs(ctx context.Context, tx *sql.Tx, d *docSource, opts Options, report *Report) error {
	now := time.Now()
	expected := make([]digestEntry, 0)
	if err := importPreferences(ctx, tx, d, report, &expected, now.UnixMilli()); err != nil {
		return err
	}
	if err := importSchedules(ctx, tx, d, report, &expected, now); err != nil {
		return err
	}
	if err := importAudio(ctx, tx, d, report, &expected, now.UnixMilli()); err != nil {
		return err
	}
	if err := importBadwords(ctx, tx, d, report, &expected, now.UnixMilli()); err != nil {
		return err
	}
	if err := importLIDs(ctx, tx, d, opts, report, &expected); err != nil {
		return err
	}
	if err := importUsers(ctx, tx, d, opts, report, &expected); err != nil {
		return err
	}
	if err := importSetCmds(ctx, tx, d, opts, report, &expected, now.UnixMilli()); err != nil {
		return err
	}
	return verifyDocEntries(ctx, tx, d, opts, expected, report)
}

func importPreferences(ctx context.Context, tx *sql.Tx, d *docSource, report *Report, expected *[]digestEntry, nowMS int64) error {
	for _, p := range d.prefs {
		var rawFeatures, welcomeText, leaveText, bannedJSON string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(features_json,'{}'), welcome_text, leave_text, COALESCE(banned_cmds_json,'[]')
			FROM group_settings WHERE group_jid = ?`, p.chat).Scan(&rawFeatures, &welcomeText, &leaveText, &bannedJSON); err != nil {
			return fmt.Errorf("%w: group settings row missing", ErrDocMigrationIntegrityMismatch)
		}
		features := map[string]json.RawMessage{}
		if rawFeatures != "" {
			if err := json.Unmarshal([]byte(rawFeatures), &features); err != nil || features == nil {
				return fmt.Errorf("decode stored group features: %w", err)
			}
		}
		for key, value := range p.features {
			if !prefArrayKeys[key] {
				features[key] = value
				continue
			}
			merged, err := unionJSONArrays(features[key], value)
			if err != nil {
				return fmt.Errorf("merge group feature %s: %w", key, err)
			}
			features[key] = merged
		}
		featureBlob, err := json.Marshal(features)
		if err != nil {
			return fmt.Errorf("encode group features: %w", err)
		}
		if p.wtxt != "" {
			if welcomeText == "" {
				welcomeText = p.wtxt
			} else {
				report.SkippedTextConflict++
			}
		}
		if p.ltxt != "" {
			if leaveText == "" {
				leaveText = p.ltxt
			} else {
				report.SkippedTextConflict++
			}
		}
		banned, err := unionStringLists([]byte(bannedJSON), p.banned)
		if err != nil {
			return fmt.Errorf("merge banned commands: %w", err)
		}
		bannedBlob, err := json.Marshal(banned)
		if err != nil {
			return err
		}
		for _, value := range p.banned {
			for _, existing := range banned {
				if value == existing {
					report.TargetBannedCmdMerged++
					break
				}
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE group_settings SET features_json=?, welcome_text=?, leave_text=?,
			banned_cmds_json=?, updated_at=? WHERE group_jid=?`,
			string(featureBlob), welcomeText, leaveText, string(bannedBlob), nowMS, p.chat)
		if err != nil {
			return fmt.Errorf("write group preferences: %w", err)
		}
		*expected = append(*expected,
			digestEntry{"preferences", p.chat, len(featureBlob), append([]byte(nil), featureBlob...)},
			digestEntry{"preferences_banned", p.chat, len(bannedBlob), append([]byte(nil), bannedBlob...)})
		report.TargetPrefFeatures++
	}
	return nil
}

func importSchedules(ctx context.Context, tx *sql.Tx, d *docSource, report *Report, expected *[]digestEntry, now time.Time) error {
	for _, s := range d.schedules {
		next := s.onceAt
		if s.kind != "once" {
			hh, mm, ok := groups.ParseHHMM(s.hhmm)
			if !ok {
				return fmt.Errorf("%w: invalid migrated schedule time", ErrCorruptV1Document)
			}
			next = groups.NextDailyRun(now, hh, mm, groups.LocationForTimeZone(s.timeZone)).UnixMilli()
		}
		if next <= 0 {
			return fmt.Errorf("%w: invalid migrated schedule next run", ErrCorruptV1Document)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO group_schedules
			(schedule_id, group_jid, message, action, kind, time_hhmm, days_json, time_zone,
			 next_run_at, status, attempts, claimed_at, last_error, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', 0, 0, '', ?, ?)
			ON CONFLICT(schedule_id) DO NOTHING`,
			s.id, s.groupJID, s.message, s.action, s.kind, s.hhmm, s.daysJSON,
			s.timeZone, next, now.UnixMilli(), now.UnixMilli())
		if err != nil {
			return fmt.Errorf("write migrated schedule: %w", err)
		}
		payload, err := json.Marshal(schedulePayload(s))
		if err != nil {
			return err
		}
		*expected = append(*expected, digestEntry{"preferences_schedules", s.id, len(payload), payload})
		report.TargetPrefSchedules++
	}
	return nil
}

type schedulePayloadView struct {
	GroupJID string `json:"g"`
	Message  string `json:"m"`
	Action   string `json:"a"`
	Kind     string `json:"k"`
	Time     string `json:"t"`
	Days     string `json:"d"`
	Zone     string `json:"z"`
}

func schedulePayload(s scheduleSource) schedulePayloadView {
	return schedulePayloadView{s.groupJID, s.message, s.action, s.kind, s.hhmm, s.daysJSON, s.timeZone}
}

func importAudio(ctx context.Context, tx *sql.Tx, d *docSource, report *Report, expected *[]digestEntry, nowMS int64) error {
	counts := map[string]int{}
	for _, a := range d.audio {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM welcome_audio WHERE list_name=?`, a.list).Scan(&n); err != nil {
			return fmt.Errorf("count audio list: %w", err)
		}
		counts[a.list] = n
	}
	for _, a := range d.audio {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM welcome_audio WHERE list_name=? AND audio_url=?`, a.list, a.url).Scan(&exists); err != nil {
			return fmt.Errorf("check audio URL: %w", err)
		}
		if exists == 0 {
			if counts[a.list] >= store.MaxAudioListEntries {
				report.SkippedCap++
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO welcome_audio (list_name, audio_url, created_at) VALUES (?, ?, ?)`,
				a.list, a.url, nowMS); err != nil {
				return fmt.Errorf("insert audio URL: %w", err)
			}
			counts[a.list]++
		}
		report.TargetAudioURLs++
		*expected = append(*expected, digestEntry{"audio", a.list + "\x00" + a.url, len(a.url), []byte(a.url)})
	}
	return nil
}

// importBadwords writes the planned global badword list (owner content, not
// personal data) and counts each word in the report + digest. Idempotent: an
// already-present word is not re-inserted but still counts once per run so a
// rerun report matches the first.
func importBadwords(ctx context.Context, tx *sql.Tx, d *docSource, report *Report, expected *[]digestEntry, nowMS int64) error {
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM global_badwords`).Scan(&count); err != nil {
		return fmt.Errorf("count badwords: %w", err)
	}
	for _, w := range d.badwords {
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM global_badwords WHERE word=?`, w).Scan(&exists)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("lookup badword: %w", err)
		}
		if errors.Is(err, sql.ErrNoRows) {
			// Union cap: existing target rows count against the bound, so an
			// import can never push the list past MaxBadwords.
			if count >= store.MaxBadwords {
				report.SkippedCap++
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO global_badwords (word, created_at) VALUES (?, ?)`, w, nowMS); err != nil {
				return fmt.Errorf("insert badword: %w", err)
			}
			count++
		}
		report.TargetBadwords++
		*expected = append(*expected, digestEntry{"badwords", w, len(w), []byte(w)})
	}
	return nil
}

func importLIDs(ctx context.Context, tx *sql.Tx, d *docSource, opts Options, report *Report, expected *[]digestEntry) error {
	if !opts.ImportLIDs {
		return nil
	}
	for _, entry := range d.lids {
		var current string
		err := tx.QueryRowContext(ctx, `SELECT lid FROM user_profiles WHERE jid=?`, entry.jid).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			report.SkippedLIDNoProfile++
			continue
		}
		if err != nil {
			return fmt.Errorf("read lid target: %w", err)
		}
		if current == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE user_profiles SET lid=? WHERE jid=?`, entry.lid, entry.jid); err != nil {
				return fmt.Errorf("write migrated lid: %w", err)
			}
			current = entry.lid
		}
		report.TargetLidsMapped++
		*expected = append(*expected, digestEntry{"lids", entry.jid, len(current), []byte(current)})
	}
	return nil
}

func importUsers(ctx context.Context, tx *sql.Tx, d *docSource, opts Options, report *Report, expected *[]digestEntry) error {
	if !opts.ImportUsers {
		return nil
	}
	for _, entry := range d.users {
		var raw string
		err := tx.QueryRowContext(ctx, `SELECT extra_json FROM user_profiles WHERE jid=?`, entry.jid).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			report.SkippedUserNoProfile++
			continue
		}
		if err != nil {
			return fmt.Errorf("read user target: %w", err)
		}
		extra := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(raw), &extra); err != nil || extra == nil {
			return fmt.Errorf("decode stored profile extra_json: %w", err)
		}
		legacy := map[string]json.RawMessage{}
		if existing := extra["legacy_users"]; len(existing) > 0 {
			if err := json.Unmarshal(existing, &legacy); err != nil || legacy == nil {
				return fmt.Errorf("decode stored legacy_users: %w", err)
			}
		}
		expectedValue, found := legacy[entry.key]
		if found && !jsonSemanticEqual(expectedValue, entry.raw) {
			report.SkippedUserConflict++
			continue
		}
		if !found {
			cp := make([]byte, len(entry.raw))
			copy(cp, entry.raw)
			expectedValue = cp
			legacy[entry.key] = cp
			legacyBlob, err := json.Marshal(legacy)
			if err != nil {
				return err
			}
			extra["legacy_users"] = legacyBlob
			extraBlob, err := json.Marshal(extra)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE user_profiles SET extra_json=? WHERE jid=?`, string(extraBlob), entry.jid); err != nil {
				return fmt.Errorf("merge legacy user: %w", err)
			}
		}
		report.TargetUsersLegacyMerged++
		*expected = append(*expected, digestEntry{"users", entry.key, len(expectedValue), expectedValue})
	}
	return nil
}

func importSetCmds(ctx context.Context, tx *sql.Tx, d *docSource, opts Options, report *Report, expected *[]digestEntry, nowMS int64) error {
	if opts.SetCmdChat == "" {
		return nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM custom_media_cmds WHERE chat_jid=?`, opts.SetCmdChat).Scan(&count); err != nil {
		return fmt.Errorf("count custom media commands: %w", err)
	}
	for _, s := range d.setcmds {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM custom_media_cmds WHERE chat_jid=? AND media_hash=?`, opts.SetCmdChat, s.hash).Scan(&exists); err != nil {
			return fmt.Errorf("check custom media command: %w", err)
		}
		if exists == 0 && count >= store.MaxCustomMediaCmdsPerChat {
			report.SkippedSetCmd++
			continue
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO custom_media_cmds
			(chat_jid, media_hash, command, args, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(chat_jid, media_hash) DO UPDATE SET
				command=excluded.command, args=excluded.args, updated_at=excluded.updated_at`,
			opts.SetCmdChat, s.hash, s.command, s.args, nowMS, nowMS)
		if err != nil {
			return fmt.Errorf("write custom media command: %w", err)
		}
		if exists == 0 {
			count++
		}
		report.TargetCustomMediaCmds++
		*expected = append(*expected, digestEntry{"setCmd", s.hash, len(s.command) + 1 + len(s.args),
			[]byte(s.command + "\x00" + s.args)})
	}
	return nil
}

func verifyDocEntries(ctx context.Context, tx *sql.Tx, d *docSource, opts Options, expected []digestEntry, report *Report) error {
	actual := make([]digestEntry, 0, len(expected))
	for _, entry := range expected {
		var payloadLen int
		switch entry.collection {
		case "preferences":
			var raw string
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(features_json,'{}') FROM group_settings WHERE group_jid=?`, entry.key).Scan(&raw); err != nil {
				return fmt.Errorf("%w: verify group features", ErrDocMigrationIntegrityMismatch)
			}
			if !payloadMatches(entry, []byte(raw)) {
				return fmt.Errorf("%w: group features payload mismatch", ErrDocMigrationIntegrityMismatch)
			}
			payloadLen = len(raw)
		case "preferences_banned":
			var raw string
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(banned_cmds_json,'[]') FROM group_settings WHERE group_jid=?`, entry.key).Scan(&raw); err != nil {
				return fmt.Errorf("%w: verify banned commands", ErrDocMigrationIntegrityMismatch)
			}
			if !payloadMatches(entry, []byte(raw)) {
				return fmt.Errorf("%w: banned commands payload mismatch", ErrDocMigrationIntegrityMismatch)
			}
			payloadLen = len(raw)
		case "preferences_schedules":
			var view schedulePayloadView
			err := tx.QueryRowContext(ctx, `SELECT group_jid, message, action, kind, time_hhmm, days_json, time_zone
				FROM group_schedules WHERE schedule_id=?`, entry.key).
				Scan(&view.GroupJID, &view.Message, &view.Action, &view.Kind, &view.Time, &view.Days, &view.Zone)
			if err != nil {
				return fmt.Errorf("%w: verify schedule", ErrDocMigrationIntegrityMismatch)
			}
			blob, _ := json.Marshal(view)
			if !payloadMatches(entry, blob) {
				return fmt.Errorf("%w: schedule payload mismatch", ErrDocMigrationIntegrityMismatch)
			}
			payloadLen = len(blob)
		case "audio":
			list, url, ok := splitDigestKey(entry.key)
			if !ok {
				return fmt.Errorf("%w: verify audio key", ErrDocMigrationIntegrityMismatch)
			}
			var value string
			if err := tx.QueryRowContext(ctx, `SELECT audio_url FROM welcome_audio WHERE list_name=? AND audio_url=? LIMIT 1`, list, url).Scan(&value); err != nil {
				return fmt.Errorf("%w: verify audio URL", ErrDocMigrationIntegrityMismatch)
			}
			if !payloadMatches(entry, []byte(value)) {
				return fmt.Errorf("%w: audio payload mismatch", ErrDocMigrationIntegrityMismatch)
			}
			payloadLen = len(value)
		case "badwords":
			var value string
			if err := tx.QueryRowContext(ctx, `SELECT word FROM global_badwords WHERE word=?`, entry.key).Scan(&value); err != nil {
				return fmt.Errorf("%w: verify badword", ErrDocMigrationIntegrityMismatch)
			}
			if !payloadMatches(entry, []byte(value)) {
				return fmt.Errorf("%w: badword payload mismatch", ErrDocMigrationIntegrityMismatch)
			}
			payloadLen = len(value)
		case "lids":
			var value string
			if err := tx.QueryRowContext(ctx, `SELECT lid FROM user_profiles WHERE jid=?`, entry.key).Scan(&value); err != nil {
				return fmt.Errorf("%w: verify lid", ErrDocMigrationIntegrityMismatch)
			}
			if !payloadMatches(entry, []byte(value)) {
				return fmt.Errorf("%w: lid payload mismatch", ErrDocMigrationIntegrityMismatch)
			}
			payloadLen = len(value)
		case "users":
			var jid string
			for _, user := range d.users {
				if user.key == entry.key {
					jid = user.jid
					break
				}
			}
			var raw string
			if jid == "" || tx.QueryRowContext(ctx, `SELECT extra_json FROM user_profiles WHERE jid=?`, jid).Scan(&raw) != nil {
				return fmt.Errorf("%w: verify legacy user", ErrDocMigrationIntegrityMismatch)
			}
			var extra map[string]json.RawMessage
			if err := json.Unmarshal([]byte(raw), &extra); err != nil {
				return fmt.Errorf("%w: verify legacy user JSON", ErrDocMigrationIntegrityMismatch)
			}
			var legacy map[string]json.RawMessage
			if err := json.Unmarshal(extra["legacy_users"], &legacy); err != nil {
				return fmt.Errorf("%w: verify legacy_users JSON", ErrDocMigrationIntegrityMismatch)
			}
			value := legacy[entry.key]
			if !payloadMatches(entry, value) {
				return fmt.Errorf("%w: legacy user payload mismatch", ErrDocMigrationIntegrityMismatch)
			}
			payloadLen = len(value)
		case "setCmd":
			var command, args string
			if err := tx.QueryRowContext(ctx, `SELECT command, args FROM custom_media_cmds WHERE chat_jid=? AND media_hash=?`,
				opts.SetCmdChat, entry.key).Scan(&command, &args); err != nil {
				return fmt.Errorf("%w: verify custom media command", ErrDocMigrationIntegrityMismatch)
			}
			actual := []byte(command + "\x00" + args)
			if !payloadMatches(entry, actual) {
				return fmt.Errorf("%w: custom media command payload mismatch", ErrDocMigrationIntegrityMismatch)
			}
			payloadLen = len(actual)
		default:
			return fmt.Errorf("%w: unknown entry", ErrDocMigrationIntegrityMismatch)
		}
		actual = append(actual, digestEntry{collection: entry.collection, key: entry.key, payloadLen: payloadLen})
	}
	report.DocTargetDigest = digestOf(actual)
	if len(actual) != len(expected) || report.DocTargetDigest != digestOf(expected) {
		detail := ""
		for i := range actual {
			if i < len(expected) && (actual[i].collection != expected[i].collection || actual[i].key != expected[i].key || actual[i].payloadLen != expected[i].payloadLen) {
				detail = fmt.Sprintf(" entry %d collection=%s lengths=%d/%d", i, actual[i].collection, expected[i].payloadLen, actual[i].payloadLen)
				break
			}
		}
		return fmt.Errorf("%w: expected %d document entries, verified %d, digests %s/%s%s",
			ErrDocMigrationIntegrityMismatch, len(expected), len(actual), digestOf(expected), report.DocTargetDigest, detail)
	}
	return nil
}

func payloadMatches(entry digestEntry, actual []byte) bool {
	switch entry.collection {
	case "preferences", "preferences_banned", "preferences_schedules", "users":
		return jsonSemanticEqual(entry.value, actual)
	default:
		return bytes.Equal(entry.value, actual)
	}
}

func splitDigestKey(key string) (string, string, bool) {
	i := strings.Index(key, "\x00")
	if i < 0 {
		return "", "", false
	}
	return key[:i], key[i+1:], true
}

func digestOf(entries []digestEntry) string {
	rows := append([]digestEntry(nil), entries...)
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].collection != rows[j].collection {
			return rows[i].collection < rows[j].collection
		}
		if rows[i].key != rows[j].key {
			return rows[i].key < rows[j].key
		}
		return rows[i].payloadLen < rows[j].payloadLen
	})
	h := sha256.New()
	for _, row := range rows {
		fmt.Fprintf(h, "%s|%s|%d\n", row.collection, row.key, row.payloadLen)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func unionJSONArrays(existing, incoming json.RawMessage) (json.RawMessage, error) {
	left, right := []string{}, []string{}
	if len(existing) > 0 {
		if err := json.Unmarshal(existing, &left); err != nil {
			return nil, err
		}
	}
	if len(incoming) > 0 {
		if err := json.Unmarshal(incoming, &right); err != nil {
			return nil, err
		}
	}
	merged, err := unionStringLists(nil, append(left, right...))
	if err != nil {
		return nil, err
	}
	return json.Marshal(merged)
}

func unionStringLists(existing json.RawMessage, incoming []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	if len(existing) > 0 {
		if err := json.Unmarshal(existing, &out); err != nil {
			return nil, err
		}
	}
	for _, value := range incoming {
		seen[value] = true
	}
	for _, value := range out {
		seen[value] = true
	}
	out = out[:0]
	for value := range seen {
		out = append(out, value)
	}
	sort.Strings(out)
	return out, nil
}

func jsonSemanticEqual(left, right json.RawMessage) bool {
	var a, b any
	if json.Unmarshal(left, &a) != nil || json.Unmarshal(right, &b) != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

func hasJSON(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, false
	}
	return m, true
}

func decodeArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	var a []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &a) != nil || a == nil {
		return nil, false
	}
	return a, true
}

func decodeString(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func decodeBool(raw json.RawMessage) (bool, bool) {
	var b bool
	if len(raw) == 0 || json.Unmarshal(raw, &b) != nil {
		return false, false
	}
	return b, true
}

func decodeStringArray(raw json.RawMessage) ([]string, bool) {
	items, ok := decodeArray(raw)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(items))
	for _, rawItem := range items {
		value, valid := decodeString(rawItem)
		if !valid {
			return nil, false
		}
		out = append(out, value)
	}
	return out, true
}

func digitsOnly(value string) string {
	var b strings.Builder
	for _, r := range value {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
