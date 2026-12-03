package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const localConfigJSON = `{"botname":"Synthetic","owner":[],"cfg":{"prefixes":["."],"future_cfg":{"keep":true}},"future_root":{"keep":true}}`

func localConfigJSONEqual(tb testing.TB, raw, want string) bool {
	tb.Helper()
	var got, expected any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		tb.Fatalf("unknown JSON %q: %v", raw, err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		tb.Fatalf("expected JSON %q: %v", want, err)
	}
	return reflect.DeepEqual(got, expected)
}

func localBenchConfig(tb testing.TB, path string) *FileConfig {
	tb.Helper()
	if err := os.WriteFile(path, []byte(localConfigJSON), 0o600); err != nil {
		tb.Fatal(err)
	}
	cfg, _, err := LoadFileWithRecovery(path)
	if err != nil {
		tb.Fatal(err)
	}
	if cfg.BotName != "Synthetic" || !localConfigJSONEqual(tb, string(cfg.extras["future_root"]), `{"keep":true}`) || !localConfigJSONEqual(tb, string(cfg.Cfg.extras["future_cfg"]), `{"keep":true}`) {
		tb.Fatalf("synthetic config fixture: %+v", cfg)
	}
	return cfg
}

func BenchmarkLocalConfigSnapshot(b *testing.B) {
	dir := b.TempDir()
	cfg := localBenchConfig(b, filepath.Join(dir, "synthetic-config.json"))
	m := NewManager(filepath.Join(dir, "synthetic-config.json"), cfg)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		snap := m.Snapshot()
		if snap == nil || snap.BotName != "Synthetic" || len(snap.Owner) != 0 || len(snap.Cfg.Prefixes) != 1 || snap.Cfg.Prefixes[0] != "." {
			b.Fatalf("snapshot: %+v", snap)
		}
	}
}

func BenchmarkLocalConfigParse(b *testing.B) {
	raw := []byte(localConfigJSON)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cfg, err := ParseFileConfig(raw)
		if err != nil || cfg.BotName != "Synthetic" || !localConfigJSONEqual(b, string(cfg.extras["future_root"]), `{"keep":true}`) || !localConfigJSONEqual(b, string(cfg.Cfg.extras["future_cfg"]), `{"keep":true}`) {
			b.Fatalf("parse: %+v, %v", cfg, err)
		}
	}
}

func BenchmarkLocalConfigLoadWithRecovery(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "synthetic-config.json")
	localBenchConfig(b, path)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cfg, event, err := LoadFileWithRecovery(path)
		if err != nil || event != RecoveryNone || cfg.BotName != "Synthetic" || len(cfg.Owner) != 0 || !localConfigJSONEqual(b, string(cfg.extras["future_root"]), `{"keep":true}`) {
			b.Fatalf("load: %+v/%v, %v", cfg, event, err)
		}
	}
}

func BenchmarkLocalConfigSaveAtomic(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "synthetic-config.json")
	cfg := localBenchConfig(b, path)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := SaveFileAtomic(path, cfg); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	loaded, _, err := LoadFileWithRecovery(path)
	if err != nil || loaded.BotName != "Synthetic" || !localConfigJSONEqual(b, string(loaded.extras["future_root"]), `{"keep":true}`) || !localConfigJSONEqual(b, string(loaded.Cfg.extras["future_cfg"]), `{"keep":true}`) {
		b.Fatalf("atomic save lost unknown keys: %+v, %v", loaded, err)
	}
}

func BenchmarkLocalConfigManagerUpdate(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "synthetic-config.json")
	cfg := localBenchConfig(b, path)
	m := NewManager(path, cfg)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := m.Update(func(next *FileConfig) error {
			next.BotNickname = "SyntheticBench"
			return nil
		}); err != nil {
			b.Fatal(err)
		}
		snap := m.Snapshot()
		if snap.BotNickname != "SyntheticBench" || snap.BotName != "Synthetic" || !localConfigJSONEqual(b, string(snap.extras["future_root"]), `{"keep":true}`) || !localConfigJSONEqual(b, string(snap.Cfg.extras["future_cfg"]), `{"keep":true}`) {
			b.Fatalf("updated snapshot: %+v", snap)
		}
	}
	b.StopTimer()
	loaded, _, err := LoadFileWithRecovery(path)
	if err != nil || loaded.BotNickname != "SyntheticBench" || !localConfigJSONEqual(b, string(loaded.extras["future_root"]), `{"keep":true}`) || !localConfigJSONEqual(b, string(loaded.Cfg.extras["future_cfg"]), `{"keep":true}`) {
		b.Fatalf("updated persisted config: %+v, %v", loaded, err)
	}
}

func BenchmarkLocalConfigPublicAccessMode(b *testing.B) {
	cfg, err := ParseFileConfig([]byte(`{"cfg":{"public":"onlypc"}}`))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if cfg.Cfg.PublicAccessMode() != "onlypc" {
			b.Fatalf("mode: %q", cfg.Cfg.PublicAccessMode())
		}
	}
}

func TestLocalConfigUnknownFieldsFixture(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "synthetic-config.json")
	cfg := localBenchConfig(t, path)
	m := NewManager(path, cfg)
	if err := m.Update(func(next *FileConfig) error {
		next.Cfg.BatchStyle = "carousel"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := LoadFileWithRecovery(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Cfg.BatchStyle != "carousel" || !localConfigJSONEqual(t, string(loaded.extras["future_root"]), `{"keep":true}`) || !localConfigJSONEqual(t, string(loaded.Cfg.extras["future_cfg"]), `{"keep":true}`) {
		t.Fatalf("unknown fields after update: %+v", loaded)
	}
}
