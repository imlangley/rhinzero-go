package buildinfo_test

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/buildinfo"
)

func TestSummaryDefaults(t *testing.T) {
	ver, commit, goVer := buildinfo.Summary()
	if ver == "" {
		t.Fatal("expected non-empty version")
	}
	if commit == "" {
		t.Fatal("expected non-empty commit")
	}
	if !strings.HasPrefix(goVer, "go1.") {
		t.Fatalf("unexpected goVersion %q", goVer)
	}
}
