package config

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// TestBatchStyleRoundTripKeepsUnknownFields pins the saved owner choice and the
// extras contract: a known typed field persists, unknown root/cfg keys survive.
func TestBatchStyleRoundTripKeepsUnknownFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	raw := []byte(`{
		"botname": "x",
		"keep_root": {"a": 1},
		"cfg": {"batch_style": "album", "keep_cfg": [1, 2]}
	}`)
	fc, err := ParseFileConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := fc.Cfg.BatchStyleMode(); got != "album" {
		t.Fatalf("mode = %q, want album", got)
	}
	if err := SaveFileAtomic(path, fc); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := LoadFileWithRecovery(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Cfg.BatchStyleMode(); got != "album" {
		t.Fatalf("reloaded mode = %q, want album", got)
	}
	out, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		KeepRoot json.RawMessage            `json:"keep_root"`
		Cfg      map[string]json.RawMessage `json:"cfg"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.KeepRoot) == 0 {
		t.Fatal("unknown root key dropped")
	}
	if len(decoded.Cfg["keep_cfg"]) == 0 {
		t.Fatal("unknown cfg key dropped")
	}
	if len(decoded.Cfg["batch_style"]) == 0 {
		t.Fatal("batch_style not written as a cfg key")
	}
}

func TestBatchStyleUnsetOrExplicit(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`{"cfg":{}}`, ""},
		{`{"cfg":{"batch_style":""}}`, ""},
		{`{"cfg":{"batch_style":"carousel"}}`, "carousel"},
		{`{"cfg":{"batch_style":"Album"}}`, "album"},
	} {
		fc, err := ParseFileConfig([]byte(tc.raw))
		if err != nil {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		if got := fc.Cfg.BatchStyleMode(); got != tc.want {
			t.Fatalf("%s: mode = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestBatchStyleRejectsUnknownStoredValue(t *testing.T) {
	_, err := ParseFileConfig([]byte(`{"cfg":{"batch_style":"list"}}`))
	if err == nil || !strings.Contains(err.Error(), "batch_style") {
		t.Fatalf("invalid stored value error = %v", err)
	}
}
