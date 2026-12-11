package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadFileValid(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json")
	mustWrite(t, path, `{"owner":["628111@s.whatsapp.net"],"botname":"rhinzu","cfg":{"prefixes":["."]}}`)
	cfg, event, err := LoadFileWithRecovery(path)
	if err != nil {
		t.Fatal(err)
	}
	if event != RecoveryNone {
		t.Errorf("event = %q, want none", event)
	}
	if cfg.BotName != "rhinzu" || len(cfg.Owner) != 1 {
		t.Errorf("parsed cfg = %+v", cfg)
	}
}

func TestLoadFileEmptyRestoresFromBackup(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json")
	mustWrite(t, path+".bak", `{"botname":"frombackup"}`)

	cfg, event, err := LoadFileWithRecovery(path)
	if err != nil {
		t.Fatal(err)
	}
	if event != RecoveryRestoredFromBackup {
		t.Errorf("event = %q, want %q", event, RecoveryRestoredFromBackup)
	}
	if cfg.BotName != "frombackup" {
		t.Errorf("BotName = %q", cfg.BotName)
	}
	// Restored atomically onto the primary path.
	onDisk, err := os.ReadFile(path)
	if err != nil || cfg.BotName != "frombackup" {
		t.Fatalf("primary not restored: %v %s", err, onDisk)
	}
}

func TestLoadFileMissingNoBackup(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json")
	_, _, err := LoadFileWithRecovery(path)
	if !errors.Is(err, ErrConfigMissing) {
		t.Fatalf("err = %v, want ErrConfigMissing", err)
	}
}

func TestLoadFileEmptyNoBackup(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json")
	mustWrite(t, path, "   \n")
	_, _, err := LoadFileWithRecovery(path)
	if !errors.Is(err, ErrConfigMissing) {
		t.Fatalf("err = %v, want ErrConfigMissing", err)
	}
}

func TestLoadFileCorruptNonEmptyPreserved(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	corrupt := `{"botname":"broken",,,,,`
	mustWrite(t, path, corrupt)

	cfg, _, err := LoadFileWithRecovery(path)
	if !errors.Is(err, ErrConfigInvalidPreserved) {
		t.Fatalf("err = %v, want ErrConfigInvalidPreserved", err)
	}
	if cfg != nil {
		t.Errorf("cfg = %+v, want nil", cfg)
	}
	// Corrupt bytes preserved verbatim at path+".invalid".
	invalidRaw, rerr := os.ReadFile(path + ".invalid")
	if rerr != nil || string(invalidRaw) != corrupt {
		t.Fatalf(".invalid = %q (err %v), want %q", invalidRaw, rerr, corrupt)
	}
	// Original file NOT clobbered.
	primary, rerr := os.ReadFile(path)
	if rerr != nil || string(primary) != corrupt {
		t.Fatalf("primary clobbered: %q (err %v)", primary, rerr)
	}
}

func TestLoadFileInvalidBackupIgnoredOnCorruptPrimary(t *testing.T) {
	t.Parallel()
	// A corrupt NON-EMPTY primary must never be replaced by the backup.
	path := filepath.Join(t.TempDir(), "config.json")
	corrupt := `{"broken":`
	mustWrite(t, path, corrupt)
	mustWrite(t, path+".bak", `{"botname":"should-not-win"}`)

	_, _, err := LoadFileWithRecovery(path)
	if !errors.Is(err, ErrConfigInvalidPreserved) {
		t.Fatalf("err = %v", err)
	}
	primary, _ := os.ReadFile(path)
	if string(primary) != corrupt {
		t.Fatalf("primary was replaced: %q", primary)
	}
}

func TestSaveFileAtomicRoundTripPreservesExtras(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json")
	// Live operator file with unknown extra fields at root and inside cfg.
	mustWrite(t, path, `{"botname":"x","future_root":{"a":1},"cfg":{"public":true,"future_cfg":[1,2,3]}}`)

	loaded, _, err := LoadFileWithRecovery(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded.BotName = "renamed"
	loaded.Cfg.Prefixes = []string{"!"}
	if err := SaveFileAtomic(path, loaded); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var round map[string]any
	if err := json.Unmarshal(raw, &round); err != nil {
		t.Fatalf("saved file invalid: %v", err)
	}
	if round["botname"] != "renamed" {
		t.Errorf("botname = %v", round["botname"])
	}
	if _, ok := round["future_root"]; !ok {
		t.Error("root extra field lost on save")
	}
	cfgObj, ok := round["cfg"].(map[string]any)
	if !ok {
		t.Fatal("cfg missing")
	}
	if _, ok := cfgObj["future_cfg"]; !ok {
		t.Error("cfg extra field lost on save")
	}
	if v, _ := cfgObj["prefixes"].([]any); len(v) != 1 || v[0] != "!" {
		t.Errorf("prefixes = %v", cfgObj["prefixes"])
	}

	// .bak holds the pre-save content.
	bak, err := os.ReadFile(path + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	var bakCfg map[string]any
	if err := json.Unmarshal(bak, &bakCfg); err != nil {
		t.Fatalf(".bak invalid: %v", err)
	}
	if bakCfg["botname"] != "x" {
		t.Errorf(".bak botname = %v, want pre-save value", bakCfg["botname"])
	}
}

func TestPublicAccessModesRoundTripAndValidation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"onlypc", "onlygc", "onlyjoingc"} {
		cfg, err := ParseFileConfig([]byte(`{"cfg":{"public":"` + mode + `","future":{"keep":true}}}`))
		if err != nil {
			t.Fatalf("parse %s: %v", mode, err)
		}
		if !cfg.Cfg.Public || cfg.Cfg.PublicMode != mode || cfg.Cfg.PublicAccessMode() != mode {
			t.Fatalf("%s decode = public:%v mode:%q effective:%q", mode, cfg.Cfg.Public, cfg.Cfg.PublicMode, cfg.Cfg.PublicAccessMode())
		}
		path := filepath.Join(t.TempDir(), "config.json")
		if err := SaveFileAtomic(path, cfg); err != nil {
			t.Fatal(err)
		}
		loaded, _, err := LoadFileWithRecovery(path)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Cfg.PublicMode != mode || !loaded.Cfg.Public {
			t.Fatalf("%s lost on save: %+v", mode, loaded.Cfg)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var disk struct {
			Cfg struct {
				Public string          `json:"public"`
				Future map[string]bool `json:"future"`
			} `json:"cfg"`
		}
		if err := json.Unmarshal(raw, &disk); err != nil {
			t.Fatal(err)
		}
		if disk.Cfg.Public != mode || !disk.Cfg.Future["keep"] {
			t.Fatalf("wire form = %s, want string mode with extra preserved", raw)
		}
	}

	boolCases := []struct {
		raw  string
		want string
	}{
		{`{"cfg":{"public":true}}`, "on"},
		{`{"cfg":{"public":false}}`, "off"},
	}
	for _, tc := range boolCases {
		cfg, err := ParseFileConfig([]byte(tc.raw))
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.Cfg.PublicAccessMode(); got != tc.want {
			t.Fatalf("%s effective mode = %q, want %q", tc.raw, got, tc.want)
		}
	}

	var cfg RuntimeCfg
	for _, value := range []string{"on", "true", "off", "false", "onlypc", "onlygc", "onlyjoingc"} {
		if err := cfg.SetPublicAccessMode(value); err != nil {
			t.Fatalf("SetPublicAccessMode(%q): %v", value, err)
		}
	}
	if cfg.PublicAccessMode() != "onlyjoingc" || !cfg.Public {
		t.Fatalf("named mode lost bool truthiness: %+v", cfg)
	}
	if err := cfg.SetPublicAccessMode("onlyadmins"); err == nil {
		t.Fatal("unknown public mode must fail validation")
	}
	if _, err := ParseFileConfig([]byte(`{"cfg":{"public":"onlyadmins"}}`)); err == nil {
		t.Fatal("unknown public mode in config must fail closed")
	}
}

func TestSaveFileAtomicNilConfig(t *testing.T) {
	t.Parallel()
	if err := SaveFileAtomic(filepath.Join(t.TempDir(), "config.json"), nil); !errors.Is(err, ErrConfigNil) {
		t.Fatalf("err = %v", err)
	}
}

func TestExampleTemplateSafetyGate(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "configs", "config.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseFileConfig(raw)
	if err != nil {
		t.Fatalf("template must parse cleanly: %v", err)
	}
	if len(cfg.Owner) != 0 {
		t.Errorf("template owner must be empty, got %v", cfg.Owner)
	}
	if len(cfg.Cfg.Menu.OwnerContacts) != 0 {
		t.Errorf("template ownerContacts must be empty, got %v", cfg.Cfg.Menu.OwnerContacts)
	}
	// Belt-and-braces: no phone-like digits anywhere in the template.
	var blob map[string]any
	if err := json.Unmarshal(raw, &blob); err != nil {
		t.Fatal(err)
	}
	var scan func(any)
	scan = func(v any) {
		switch tv := v.(type) {
		case string:
			count := 0
			for _, r := range tv {
				if r >= '0' && r <= '9' {
					count++
				}
			}
			if count > 10 {
				t.Errorf("phone-like value in template: %q", tv)
			}
		case []any:
			for _, e := range tv {
				scan(e)
			}
		case map[string]any:
			for _, e := range tv {
				scan(e)
			}
		}
	}
	scan(blob)
}

func TestManagerConcurrentSnapshotUpdate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	seed := &FileConfig{BotName: "seed", Cfg: RuntimeCfg{Public: true}}
	if err := SaveFileAtomic(path, seed); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := LoadFileWithRecovery(path)
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(path, loaded)

	const workers = 8
	const iterations = 25
	var wg sync.WaitGroup
	errCh := make(chan error, workers*2)

	// Snapshot readers.
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iterations {
				snap := m.Snapshot()
				if snap == nil {
					errCh <- errors.New("nil snapshot")
					return
				}
			}
		}()
	}
	// Serialized updaters.
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := range iterations {
				err := m.Update(func(cfg *FileConfig) error {
					cfg.Cfg.Ephemeral++
					return nil
				})
				_ = j
				if err != nil {
					errCh <- err
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	// Every update landed exactly once (no lost updates).
	if got := m.Snapshot().Cfg.Ephemeral; got != workers*iterations {
		t.Errorf("Ephemeral = %d, want %d", got, workers*iterations)
	}
}

// TestSaveFileAtomicPreservesUnmodelledV1Keys pins the round trip of v1 keys
// this struct no longer models (cfg.similarCmd/first, ai_config session/error
// settings plus unknown nested keys): a save must keep their semantic values
// instead of dropping or zeroing them. Numbers are read back as JSON float64.
func TestSaveFileAtomicPreservesUnmodelledV1Keys(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json")
	mustWrite(t, path, `{"botname":"x","cfg":{"similarCmd":true,"first":{"autoai":{"max":3,"delay":900}},"ai_config":{"compaction_token_threshold":90000,"session_timeout_min":20,"error_msg_quota":"q","error_msg_general":"g","future_ai":{"keep":1}}}}`)

	loaded, _, err := LoadFileWithRecovery(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Cfg.extras["similarCmd"] == nil || loaded.Cfg.extras["first"] == nil {
		t.Fatal("cfg-level unmodelled keys must be preserved as extras")
	}
	if loaded.Cfg.AIConfig.CompactionTokenThreshold != 90000 {
		t.Fatalf("typed ai_config field = %d, want 90000", loaded.Cfg.AIConfig.CompactionTokenThreshold)
	}
	for _, key := range []string{"session_timeout_min", "error_msg_quota", "error_msg_general", "future_ai"} {
		if loaded.Cfg.AIConfig.extras[key] == nil {
			t.Fatalf("ai_config key %q missing from extras", key)
		}
	}

	loaded.BotName = "renamed"
	if err := SaveFileAtomic(path, loaded); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var round map[string]any
	if err := json.Unmarshal(raw, &round); err != nil {
		t.Fatalf("saved file invalid: %v", err)
	}
	cfg, _ := round["cfg"].(map[string]any)
	if cfg["similarCmd"] != true {
		t.Errorf("similarCmd = %v, want true", cfg["similarCmd"])
	}
	first, _ := cfg["first"].(map[string]any)
	autoai, _ := first["autoai"].(map[string]any)
	if autoai["max"] != float64(3) || autoai["delay"] != float64(900) {
		t.Errorf("first.autoai = %v, want max 3 / delay 900", autoai)
	}
	ai, _ := cfg["ai_config"].(map[string]any)
	if ai["compaction_token_threshold"] != float64(90000) {
		t.Errorf("compaction_token_threshold = %v, want 90000", ai["compaction_token_threshold"])
	}
	if ai["session_timeout_min"] != float64(20) || ai["error_msg_quota"] != "q" || ai["error_msg_general"] != "g" {
		t.Errorf("unmodelled ai_config values lost: %v", ai)
	}
	future, _ := ai["future_ai"].(map[string]any)
	if future["keep"] != float64(1) {
		t.Errorf("unknown ai_config key lost: %v", future)
	}
}

func BenchmarkSnapshot(b *testing.B) {
	m := NewManager("", &FileConfig{BotName: "bench"})
	b.ReportAllocs()
	for b.Loop() {
		if m.Snapshot() == nil {
			b.Fatal("nil snapshot")
		}
	}
}
