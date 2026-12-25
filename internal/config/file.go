package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Package-scoped errors. Use errors.Is to classify recovery outcomes.
var (
	// ErrConfigMissing means the config file is absent (or empty) and no valid
	// backup exists. Callers decide whether to bootstrap in dev; never assumed.
	ErrConfigMissing = errors.New("config: file missing")
	// ErrConfigInvalidPreserved means the config file exists, is non-empty, and
	// is invalid JSON. The corrupt bytes were preserved at "<path>.invalid" for
	// operator forensics; the original file is NEVER overwritten or reset.
	ErrConfigInvalidPreserved = errors.New("config: invalid JSON preserved")
	// ErrConfigNil means SaveFileAtomic was called with a nil config.
	ErrConfigNil = errors.New("config: nil config")
)

// RecoveryEvent classifies what LoadFileWithRecovery did beyond a plain load.
type RecoveryEvent string

const (
	RecoveryNone               RecoveryEvent = ""
	RecoveryRestoredFromBackup RecoveryEvent = "config_restored_from_backup"
)

// FileConfig mirrors v1's toolkit/set/config.json shape. Unknown extra fields
// (root and inside "cfg") are preserved verbatim so an atomic save never drops
// live operator fields the struct does not model.
type FileConfig struct {
	Owner       []string   `json:"owner"`
	BotName     string     `json:"botname"`
	BotFullName string     `json:"botfullname"`
	BotNickname string     `json:"botnickname"`
	OwnerName   string     `json:"ownername"`
	Locale      string     `json:"locale"`
	Cfg         RuntimeCfg `json:"cfg"`
	API         APICfg     `json:"api"`
	// TTSVoices is the operator's TTS voice catalog (root tts_voices). Optional
	// and typed so a save preserves it instead of leaving it in extras; empty
	// means the built-in v1 default list applies.
	TTSVoices []string `json:"tts_voices,omitempty"`

	extras map[string]json.RawMessage // root keys outside the known set
}

// RuntimeCfg is the "cfg" object: runtime behaviour flags and AI tuning.
type RuntimeCfg struct {
	Public bool `json:"public"`
	// PublicMode carries the v1 string form of cfg.public ("onlypc" |
	// "onlygc" | "onlyjoingc") decoded from the SAME wire key. Empty means the
	// plain bool form. A mode string is truthy in v1, so Public stays true for
	// every bool caller while the mode gate reads PublicMode. See
	// PublicAccessMode / SetPublicAccessMode.
	PublicMode       string         `json:"-"`
	AIInteractive    AIInteractive  `json:"ai_interactive"`
	AutoTyping       bool           `json:"autotyping"`
	AutoReadSW       bool           `json:"autoreadsw"`
	AutoReadPC       bool           `json:"autoreadpc"`
	AutoReadGC       bool           `json:"autoreadgc"`
	LinkPreview      bool           `json:"linkpreview"`
	Welcome          string         `json:"welcome"`
	Prefixes         []string       `json:"prefixes"`
	AIVoice          string         `json:"ai_voice"`
	AIConfig         AIFileCfg      `json:"ai_config"`
	Ephemeral        int            `json:"ephemeral"`
	EphemeralGroup   int            `json:"ephemeralGroup"`
	EphemeralPrivate int            `json:"ephemeralPrivate"`
	AffinityTiers    map[string]int `json:"affinity_tiers"`
	Menu             MenuCfg        `json:"menu"`
	// Call is v1 cfg.call {block, reject} (index.js:641 — anti-call policy).
	Call CallCfg `json:"call,omitempty"`
	// ReactSW is v1 cfg.reactsw (index.js:424 — auto-react stories).
	ReactSW ReactSWCfg `json:"reactsw,omitempty"`
	// PrivateAutoAIGuard is v1's cfg.private_auto_ai_guard (verbatim shape).
	// Nil → the code-context fallback applies (see app/autoguard.go).
	PrivateAutoAIGuard *AIGuardConfig `json:"private_auto_ai_guard,omitempty"`
	// Offline carries the persisted v1 DM offline-assistant settings.
	Offline *OfflineCfg `json:"offline,omitempty"`
	// GCURLs is the operator-managed group-invite list (v1 cfg.gcurl).
	GCURLs []string `json:"gcurl,omitempty"`
	// BatchStyle is the owner-chosen multi-media delivery: "carousel" or
	// "album". Empty keeps the legacy RHINZERO_BATCH_STYLE fallback and the
	// carousel default; validation rejects any other stored value.
	BatchStyle string `json:"batch_style,omitempty"`
	// OwnerAlerts sends trouble found by the web panel to the first owner; nil
	// means on.
	OwnerAlerts *bool `json:"owner_alerts,omitempty"`
	// ChatDays is how long the panel keeps chat messages: 0 means
	// DefaultChatDays, -1 for ever.
	ChatDays int `json:"chat_days,omitempty"`
	// Prices replaces built-in prices one by one; see credits.SetPrices.
	Prices *PriceCfg `json:"prices,omitempty"`

	extras map[string]json.RawMessage // keys inside "cfg" outside the known set
}

// PriceCfg holds only the prices the owner changed, by command, plan and
// top-up key.
type PriceCfg struct {
	Commands map[string]int        `json:"commands,omitempty"`
	Plans    map[string]PlanPrice  `json:"plans,omitempty"`
	Topups   map[string]TopupPrice `json:"topups,omitempty"`
}

// PlanPrice is the 12-hour credit and the price in rupiah of a plan.
type PlanPrice struct {
	Limit int `json:"limit"`
	Price int `json:"price"`
}

// TopupPrice is the credit and the price in rupiah of a top-up.
type TopupPrice struct {
	Credit int `json:"credit"`
	Price  int `json:"price"`
}

// OfflineCfg mirrors owner.js cfg.offline; Time is Unix milliseconds.
type OfflineCfg struct {
	Reason string `json:"reason"`
	Time   int64  `json:"time"`
	Max    int    `json:"max"`
}

type AIInteractive struct {
	Group        bool `json:"group"`
	Private      bool `json:"private"`
	PartResponse bool `json:"partResponse"`
}

// AIGuardConfig is v1 helpers/interactive/privateAutoAiGuard.js's
// cfg.private_auto_ai_guard shape (verified against the live v1 config).
// Enabled is a pointer: v1 defaults the guard to ON and only an explicit
// `enabled:false` disables it, so an absent key must not read as false.
type AIGuardConfig struct {
	Enabled            *bool                   `json:"enabled,omitempty"`
	CodeContextKeyword []string                `json:"code_context_keywords"`
	Categories         []AIGuardCategoryConfig `json:"categories"`
}

// GuardEnabled reports the effective enabled state (nil = v1 default true).
func (c *AIGuardConfig) GuardEnabled() bool {
	return c == nil || c.Enabled == nil || *c.Enabled
}

// AIGuardCategoryConfig is one guard category: every keyword group must match;
// requires_machine_signal additionally demands machine-generated wording.
type AIGuardCategoryConfig struct {
	Reason                string     `json:"reason"`
	KeywordGroups         [][]string `json:"keyword_groups"`
	RequiresMachineSignal bool       `json:"requires_machine_signal"`
}

// CallCfg is v1 cfg.call (index.js:641): reject rings, optionally block.
type CallCfg struct {
	Block  bool `json:"block"`
	Reject bool `json:"reject"`
}

// ReactSWCfg is v1 cfg.reactsw (index.js:424): auto-react to stories.
type ReactSWCfg struct {
	On     bool     `json:"on"`
	Emojis []string `json:"emojis"`
}

type AIFileCfg struct {
	CompactionTokenThreshold   int    `json:"compaction_token_threshold"`
	MaxHistoryTokens           int    `json:"max_history_tokens"`
	RecentMessagesAfterCompact int    `json:"recent_messages_after_compact"`
	MaxToolRounds              int    `json:"max_tool_rounds"`
	ShortReplyPattern          string `json:"short_reply_pattern"`

	extras map[string]json.RawMessage // keys inside "ai_config" outside the known set
}

var aiFileKnownKeys = map[string]bool{
	"compaction_token_threshold": true, "max_history_tokens": true,
	"recent_messages_after_compact": true, "max_tool_rounds": true,
	"short_reply_pattern": true,
}

// UnmarshalJSON decodes known AI tuning fields and keeps every other
// "ai_config" key verbatim, so a v1 file's unmodelled settings survive a save.
func (c *AIFileCfg) UnmarshalJSON(data []byte) error {
	type alias AIFileCfg
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	extras, err := extractExtras(data, aiFileKnownKeys)
	if err != nil {
		return err
	}
	*c = AIFileCfg(a)
	c.extras = extras
	return nil
}

func (c AIFileCfg) MarshalJSON() ([]byte, error) {
	type alias AIFileCfg
	knownRaw, err := json.Marshal(alias(c))
	if err != nil {
		return nil, err
	}
	return mergeIntoRawObject(knownRaw, c.extras)
}

type MenuCfg struct {
	Tags                     map[string]string `json:"tags"`
	ChID                     MenuChID          `json:"chId"`
	ThumbnailURL             string            `json:"thumbnailUrl"`
	OwnerContactsDisplayName string            `json:"ownerContactsDisplayName"`
	OwnerContactDefaults     map[string]string `json:"ownerContactDefaults"`
	OwnerContacts            []json.RawMessage `json:"ownerContacts"`
	Video                    string            `json:"video"`
	ActiveType               string            `json:"activeType"`
}

type MenuChID struct {
	NewsletterJID   string `json:"newsletterJid"`
	ServerMessageID int    `json:"serverMessageId"`
	NewsletterName  string `json:"newsletterName"`
	ChannelURL      string `json:"channelUrl"`
}

type APICfg struct {
	Xterm struct {
		Key string `json:"key"`
		URL string `json:"url"`
	} `json:"xterm"`
}

var rootKnownKeys = map[string]bool{
	"owner": true, "botname": true, "botfullname": true, "botnickname": true,
	"ownername": true, "locale": true, "cfg": true, "api": true,
	"tts_voices": true,
}

var cfgKnownKeys = map[string]bool{
	"public": true, "ai_interactive": true, "autotyping": true, "autoreadsw": true,
	"autoreadpc": true, "autoreadgc": true, "linkpreview": true, "welcome": true,
	"batch_style": true, "owner_alerts": true, "prices": true, "chat_days": true, "prefixes": true, "ai_voice": true, "ai_config": true,
	"ephemeral": true, "ephemeralGroup": true, "ephemeralPrivate": true,
	"affinity_tiers": true, "menu": true,
	// Typed in this struct (see the field comments above) — explicit so the
	// extras map only carries keys the struct does not model.
	"call": true, "reactsw": true, "private_auto_ai_guard": true,
	"offline": true, "gcurl": true,
}

// UnmarshalJSON decodes known fields and records unknown root keys as extras.
func (f *FileConfig) UnmarshalJSON(data []byte) error {
	type alias FileConfig
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	extras, err := extractExtras(data, rootKnownKeys)
	if err != nil {
		return err
	}
	*f = FileConfig(a)
	f.extras = extras
	return nil
}

// MarshalJSON re-emits known fields on top of preserved extras.
func (f FileConfig) MarshalJSON() ([]byte, error) {
	type alias FileConfig
	return mergeExtras(alias(f), f.extras)
}

// publicAccessModes are the v1 string values cfg.public may hold besides the
// plain booleans (helpers/Events/owner.js:101,125-130; helpers/client.js:223-237).
var publicAccessModes = map[string]bool{
	"onlypc": true, "onlygc": true, "onlyjoingc": true,
}

// PublicAccessMode reports the effective cfg.public value: the v1 string mode,
// or "on"/"off" for the plain bool form.
func (c *RuntimeCfg) PublicAccessMode() string {
	if c.PublicMode != "" {
		return c.PublicMode
	}
	if c.Public {
		return "on"
	}
	return "off"
}

// SetPublicAccessMode validates and writes one v1 cfg.public value. "on"/"off"
// (and the Go bool spellings) clear any named mode; a named mode sets Public
// true because a v1 non-empty string is truthy.
func (c *RuntimeCfg) SetPublicAccessMode(mode string) error {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "on", "true", "1":
		c.Public, c.PublicMode = true, ""
		return nil
	case "off", "false", "0":
		c.Public, c.PublicMode = false, ""
		return nil
	}
	if !publicAccessModes[mode] {
		return fmt.Errorf("mode akses ga dikenal: %q (on, off, onlypc, onlygc, onlyjoingc)", mode)
	}
	c.Public, c.PublicMode = true, mode
	return nil
}

// DefaultChatDays is how long chat messages are kept unless the owner chose.
const DefaultChatDays = 90

// KeepChatDays is how long the panel keeps chat messages, 0 for ever.
func (c *RuntimeCfg) KeepChatDays() int {
	if c.ChatDays == 0 {
		return DefaultChatDays
	}
	return max(c.ChatDays, 0)
}

// BatchStyleMode reports the saved batch delivery mode, or "" when unset so
// the legacy env fallback still applies.
func (c *RuntimeCfg) BatchStyleMode() string {
	if c == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(c.BatchStyle)) {
	case "album":
		return "album"
	case "carousel":
		return "carousel"
	}
	return ""
}

// validateBatchStyle rejects a stored value outside the two delivery modes;
// an absent/empty value means the legacy fallback, which is valid.
func (c *RuntimeCfg) validateBatchStyle() error {
	switch strings.ToLower(strings.TrimSpace(c.BatchStyle)) {
	case "", "carousel", "album":
		return nil
	}
	return fmt.Errorf("config: unknown batch_style %q (carousel, album)", c.BatchStyle)
}

func (c *RuntimeCfg) UnmarshalJSON(data []byte) error {
	type alias RuntimeCfg
	// publicRaw captures the wire value before the alias decode: its bool field
	// rejects a JSON string, which is a real v1 cfg.public form.
	var publicRaw struct {
		Public json.RawMessage `json:"public"`
	}
	if err := json.Unmarshal(data, &publicRaw); err != nil {
		return err
	}
	if len(publicRaw.Public) > 0 {
		var mode string
		if err := json.Unmarshal(publicRaw.Public, &mode); err == nil && mode != "" {
			mode = strings.ToLower(strings.TrimSpace(mode))
			if !publicAccessModes[mode] {
				return fmt.Errorf("config: unknown public mode %q", mode)
			}
			var a alias
			// Decode the bool-compatible view of the same object; the string is
			// restored on MarshalJSON from PublicMode.
			if err := json.Unmarshal(patchPublicWire(data, json.RawMessage("true")), &a); err != nil {
				return err
			}
			extras, err := extractExtras(data, cfgKnownKeys)
			if err != nil {
				return err
			}
			*c = RuntimeCfg(a)
			c.Public, c.PublicMode, c.extras = true, mode, extras
			return c.validateBatchStyle()
		}
	}
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	extras, err := extractExtras(data, cfgKnownKeys)
	if err != nil {
		return err
	}
	*c = RuntimeCfg(a)
	c.extras = extras
	return c.validateBatchStyle()
}

// patchPublicWire replaces the value of the top-level "public" key in a cfg
// object. Input and replacement are raw JSON bytes.
func patchPublicWire(data []byte, replacement json.RawMessage) []byte {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return data
	}
	all["public"] = replacement
	out, err := json.Marshal(all)
	if err != nil {
		return data
	}
	return out
}

func (c RuntimeCfg) MarshalJSON() ([]byte, error) {
	type alias RuntimeCfg
	knownRaw, err := json.Marshal(alias(c))
	if err != nil {
		return nil, err
	}
	if c.PublicMode != "" {
		modeRaw, err := json.Marshal(c.PublicMode)
		if err != nil {
			return nil, err
		}
		knownRaw = patchPublicWire(knownRaw, modeRaw)
	}
	return mergeIntoRawObject(knownRaw, c.extras)
}

// mergeIntoRawObject adds preserved extras into an already-encoded JSON object.
// mergeExtras marshals Go values, which would base64-encode raw extras here.
func mergeIntoRawObject(knownRaw []byte, extras map[string]json.RawMessage) ([]byte, error) {
	if len(extras) == 0 {
		return knownRaw, nil
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(knownRaw, &out); err != nil {
		return nil, err
	}
	for k, v := range extras {
		if _, exists := out[k]; !exists {
			out[k] = v
		}
	}
	return json.Marshal(out)
}

func extractExtras(data []byte, known map[string]bool) (map[string]json.RawMessage, error) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	var extras map[string]json.RawMessage
	for k, v := range all {
		if !known[k] {
			if extras == nil {
				extras = make(map[string]json.RawMessage, len(all))
			}
			extras[k] = v
		}
	}
	return extras, nil
}

func mergeExtras(alias any, extras map[string]json.RawMessage) ([]byte, error) {
	knownRaw, err := json.Marshal(alias)
	if err != nil {
		return nil, err
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(knownRaw, &out); err != nil {
		return nil, err
	}
	for k, v := range extras {
		if _, exists := out[k]; !exists {
			out[k] = v
		}
	}
	return json.Marshal(out)
}

// ParseFileConfig decodes config JSON bytes into a FileConfig.
func ParseFileConfig(data []byte) (*FileConfig, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return nil, errors.New("config: expected a JSON object")
	}
	var cfg FileConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("config: parse %w", err)
	}
	return &cfg, nil
}

// saveMutex serializes all atomic writes process-wide; nested SaveFileAtomic
// callers (e.g. Manager.Update) stay safe.
var saveMutex sync.Mutex

// LoadFileWithRecovery loads path, recovering exactly like v1's
// loadConfigWithRecovery:
//   - missing or 0-byte file + valid non-empty "<path>.bak" → restore from
//     backup atomically, event RecoveryRestoredFromBackup;
//   - missing or 0-byte file, no usable backup → ErrConfigMissing (the example
//     template is never copied silently);
//   - non-empty but invalid JSON → the corrupt bytes are preserved verbatim at
//     "<path>.invalid" and ErrConfigInvalidPreserved is returned; the original
//     file is never overwritten or reset.
func LoadFileWithRecovery(path string) (*FileConfig, RecoveryEvent, error) {
	raw, readErr := os.ReadFile(path)
	empty := readErr != nil || len(bytes.TrimSpace(raw)) == 0

	if empty {
		lastErr := ErrConfigMissing
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			lastErr = fmt.Errorf("config: read %s: %w", path, readErr)
		}
		bakRaw, bakErr := os.ReadFile(path + ".bak")
		if bakErr == nil && len(bytes.TrimSpace(bakRaw)) > 0 {
			if cfg, err := ParseFileConfig(bakRaw); err == nil {
				if werr := writeFileAtomic(path, bakRaw); werr != nil {
					return nil, RecoveryNone, fmt.Errorf("config: restore %s: %w", path, werr)
				}
				return cfg, RecoveryRestoredFromBackup, nil
			}
		}
		return nil, RecoveryNone, lastErr
	}

	cfg, err := ParseFileConfig(raw)
	if err != nil {
		// Preserve corrupt bytes for forensics; never touch the original.
		if werr := writeFileAtomic(path+".invalid", raw); werr != nil {
			return nil, RecoveryNone, errors.Join(ErrConfigInvalidPreserved, err, werr)
		}
		return nil, RecoveryNone, fmt.Errorf("%w: %s: %v (preserved at %s)",
			ErrConfigInvalidPreserved, path, err, path+".invalid")
	}
	return cfg, RecoveryNone, nil
}

// SaveFileAtomic persists cfg to path: it first snapshots the current valid
// file to "<path>.bak", then writes a temp file in the same directory, fsyncs,
// and os.Renames it over path. Unlike v1's 20-second background rewrite tick,
// v2 only writes when a setting explicitly mutates.
func SaveFileAtomic(path string, fc *FileConfig) error {
	if fc == nil {
		return ErrConfigNil
	}
	data, err := json.MarshalIndent(fc, "", "    ")
	if err != nil {
		return fmt.Errorf("config: marshal: %w", err)
	}
	data = append(data, '\n')

	saveMutex.Lock()
	defer saveMutex.Unlock()

	if cur, err := os.ReadFile(path); err == nil && len(cur) > 0 {
		if err := writeFileAtomic(path+".bak", cur); err != nil {
			return fmt.Errorf("config: backup %s: %w", path, err)
		}
	}
	return writeFileAtomic(path, data)
}

// writeFileAtomic writes a temp file next to target, fsyncs, and renames it
// over target. Caller must hold saveMutex (or know it is not contended).
func writeFileAtomic(target string, data []byte) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
