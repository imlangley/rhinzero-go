package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// EnvOverridesPath holds the settings changed in the web panel. They win over
// .env, which the panel never touches; deleting the file brings .env back.
const EnvOverridesPath = "data/env-overrides.json"

// ErrEnvValue is a setting that may not be changed, or a value it cannot take.
var ErrEnvValue = errors.New("config: setting cannot take that value")

// EnvRule says what the panel may put in a setting: one of Options, a number
// from Min to Max, or else a model name.
type EnvRule struct {
	Options []string `json:"options,omitempty"`
	Min     int      `json:"min,omitempty"`
	Max     int      `json:"max,omitempty"`
}

var (
	onOff     = EnvRule{Options: []string{"true", "false"}}
	modelName = EnvRule{}
	modelText = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,119}$`)
)

// envRules lists what the panel may change. Keys, addresses, paths, programs,
// the WhatsApp session and the panel itself are left out on purpose.
var envRules = map[string]EnvRule{
	"AI_MODEL": modelName, "FAST_MODEL": modelName, "FALLBACK_MODEL": modelName, "VISION_MODEL": modelName, "STT_MODEL": modelName, "IMAGE_EDIT_MODEL": modelName,
	"SEARCH_MODEL": modelName, "SEARCH_FALLBACK_MODEL": modelName, "PERSON_SEARCH_MODEL": modelName, "WEB_FETCH_MODEL": modelName,
	"THINKING_EFFORT":               {Options: []string{"low", "medium", "high"}},
	"WEB_FETCH_URLS_MAX":            {Min: 1, Max: 8},
	"WEB_FETCH_CONTEXT_CHAR_BUDGET": {Min: 2000, Max: 40000},
	"IMAGE_EDIT_SIZE":               {Options: imageEditSizes},
	"IMAGE_EDIT_QUALITY":            {Options: imageEditQualities},
	"IMAGE_EDIT_BACKGROUND":         {Options: imageEditBackgrounds},
	"IMAGE_EDIT_DETAIL":             {Options: imageEditDetails},
	"IMAGE_EDIT_CODEC":              {Options: imageEditCodecs},
	"IMAGE_EDIT_COMPRESSION":        {Min: 0, Max: 100},
	"IMAGE_EDIT_MAX_OUTPUT_MB":      {Min: 1, Max: maxImageOutputMB},
	"AI_INPUT_MAX_CHARS":            {Min: 500, Max: 20000},
	"PEL_ENABLED":                   onOff,
	"AI_MAX_TOKENS":                 {Min: 256, Max: 128000},
	"AI_MAX_TOOL_ROUNDS":            {Min: 1, Max: 64},
	"AI_TURN_BUDGET_MS":             {Min: 30000, Max: 600000},
	"PEL_MAX_SEARCH":                {Min: 1, Max: 20},
	"PEL_MAX_FETCH":                 {Min: 1, Max: 20},
	"AI_TOOL_RESULT_CHAR_BUDGET":    {Min: 1000, Max: 60000},
	"YTDLP_CONCURRENCY":             {Min: 1, Max: 4},
	"YTDLP_MAX_QUEUE":               {Min: 1, Max: 200},
	"YTDLP_PRIVATE_PRIORITY":        {Options: []string{"1", "0"}},
	"GALLERY_DL_CONCURRENCY":        {Min: 1, Max: 6},
	"GALLERY_DL_MAX_QUEUE":          {Min: 1, Max: 200},
	"YTDLP_AUTO_UPDATE":             onOff,
	"YTDLP_AUTO_UPDATE_HOURS":       {Min: 1, Max: 720},
	"GALLERY_DL_AUTO_UPDATE":        onOff,
	"GALLERY_DL_AUTO_UPDATE_HOURS":  {Min: 1, Max: 720},
	"WA_MARK_ONLINE":                onOff,
	"LOG_LEVEL":                     {Options: []string{"debug", "info", "warn", "error"}},
	"DIAGNOSTIC_RECORDING":          onOff,
}

func (r EnvRule) accepts(value string) bool {
	switch {
	case len(r.Options) > 0:
		return slices.Contains(r.Options, value)
	case r.Max > 0:
		n, err := strconv.Atoi(value)
		return err == nil && n >= r.Min && n <= r.Max
	}
	return modelText.MatchString(value)
}

var overrides struct {
	sync.Mutex
	base map[string]string // what .env said, for names an override replaced
}

func readOverrides(path string) (map[string]string, error) {
	out := map[string]string{}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		return nil, fmt.Errorf("config: panel settings: %w", err)
	}
	return out, nil
}

// ApplyEnvOverrides puts the panel's settings over .env before the settings
// are read. An entry that is no longer allowed is skipped.
func ApplyEnvOverrides(path string) error {
	overrides.Lock()
	defer overrides.Unlock()
	overrides.base = map[string]string{}
	own, err := readOverrides(path)
	if err != nil {
		return err
	}
	for name, value := range own {
		rule, ok := envRules[name]
		if !ok || !rule.accepts(value) {
			continue
		}
		before := os.Getenv(name)
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("config: panel settings: %w", err)
		}
		overrides.base[name] = before
	}
	return nil
}

// SaveEnvOverride changes one setting for the next start; "" goes back to
// .env. It returns the value that was planned before.
func SaveEnvOverride(path, name, value string) (before string, err error) {
	value = strings.TrimSpace(value)
	if rule, ok := envRules[name]; !ok || (value != "" && !rule.accepts(value)) {
		return "", ErrEnvValue
	}
	overrides.Lock()
	defer overrides.Unlock()
	own, err := readOverrides(path)
	if err != nil {
		return "", err
	}
	before = own[name]
	if value == "" {
		delete(own, name)
	} else {
		own[name] = value
	}
	raw, err := json.MarshalIndent(own, "", "  ")
	if err != nil {
		return "", fmt.Errorf("config: panel settings: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("config: panel settings: %w", err)
	}
	if err := writeFileAtomic(path, append(raw, '\n')); err != nil {
		return "", fmt.Errorf("config: panel settings: %w", err)
	}
	return before, nil
}

// EditableEnv is DescribeEnv with what the panel may change and what it has
// changed for the next start.
func EditableEnv(path string) ([]EnvSetting, error) {
	list := DescribeEnv(os.LookupEnv)
	overrides.Lock()
	defer overrides.Unlock()
	own, err := readOverrides(path)
	if err != nil {
		return nil, err
	}
	for i := range list {
		e := &list[i]
		rule, ok := envRules[e.Name]
		if !ok {
			continue
		}
		base, replaced := overrides.base[e.Name]
		if !replaced {
			base = e.Value
		}
		e.Rule, e.FromFile, e.Own = &rule, base, own[e.Name]
		next := e.Own
		if next == "" {
			next = base
		}
		e.Waiting = next != e.Value
	}
	return list, nil
}
