package commands

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
)

// TestSetPublicNamedModes proves the owner can switch the live cfg.public
// string modes, that each reaches disk on the same wire key, and that an
// unknown mode is a single usage hint with no config change.
func TestSetPublicNamedModes(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct {
		mode, label string
	}{
		{"onlypc", "Hanya chat pribadi"},
		{"onlygc", "Hanya grup"},
		{"onlyjoingc", "Hanya grup yang diikuti"},
	} {
		if err := invokeUX(t, h, uxEnvelope("set", "public", tc.mode), true); err != nil {
			t.Fatalf("set public %s: %v", tc.mode, err)
		}
		live := h.cfg.Snapshot().Cfg
		if live.PublicAccessMode() != tc.mode || !live.Public {
			t.Fatalf("live public after %s = %+v", tc.mode, live)
		}
		loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Cfg.PublicAccessMode() != tc.mode || !loaded.Cfg.Public {
			t.Fatalf("persisted public after %s = %+v", tc.mode, loaded.Cfg)
		}
		if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, tc.label) {
			t.Fatalf("set public %s reply = %q", tc.mode, out)
		}
	}

	// Invalid mode: no mutation, usage lists the supported values.
	if err := invokeUX(t, h, uxEnvelope("set", "public", "onlyadmins"), true); err != nil {
		t.Fatalf("invalid public mode: %v", err)
	}
	if got := h.cfg.Snapshot().Cfg.PublicAccessMode(); got != "onlyjoingc" {
		t.Fatalf("invalid mode changed live config to %q", got)
	}
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "onlyjoingc") {
		t.Fatalf("invalid mode hint = %q", out)
	}

	// Bool compatibility: the old on/off spellings still clear a named mode.
	if err := invokeUX(t, h, uxEnvelope("set", "public", "off"), true); err != nil {
		t.Fatal(err)
	}
	if got := h.cfg.Snapshot().Cfg.PublicAccessMode(); got != "off" || h.cfg.Snapshot().Cfg.Public {
		t.Fatalf("set public off left mode %q/public %v", got, h.cfg.Snapshot().Cfg.Public)
	}
}

func TestSetLinkPreviewUpdatesLiveAndPersistedConfig(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct {
		value string
		want  bool
	}{{"on", true}, {"off", false}} {
		if err := invokeUX(t, h, uxEnvelope("set", "linkpreview", tc.value), true); err != nil {
			t.Fatalf("set linkpreview %s: %v", tc.value, err)
		}
		if got := h.cfg.Snapshot().Cfg.LinkPreview; got != tc.want {
			t.Fatalf("live linkpreview = %v, want %v", got, tc.want)
		}
		loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
		if err != nil || loaded.Cfg.LinkPreview != tc.want {
			t.Fatalf("persisted linkpreview = %v, err=%v, want %v", loaded.Cfg.LinkPreview, err, tc.want)
		}
	}
}
