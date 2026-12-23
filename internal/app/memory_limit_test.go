package app

import (
	"context"
	"path/filepath"
	"runtime/debug"
	"testing"
)

// The service unit sets GOMEMLIMIT; boot must keep it unless GO_MEM_LIMIT holds
// a usable value.
func TestBootKeepsServiceMemoryLimit(t *testing.T) {
	const unit, own = int64(300 << 20), int64(200 << 20)
	old := debug.SetMemoryLimit(unit)
	defer debug.SetMemoryLimit(old)
	for _, tc := range []struct {
		value string
		want  int64
	}{{"", unit}, {"1GiB", unit}, {"200MiB", own}} {
		debug.SetMemoryLimit(unit)
		env := testEnv(t)
		env.GOMemLimit = tc.value
		a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: filepath.Join(env.AuthDir, "tmp")})
		if err := a.Boot(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := debug.SetMemoryLimit(-1)
		if err := a.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("GO_MEM_LIMIT=%q: limit = %d MiB, want %d MiB", tc.value, got>>20, tc.want>>20)
		}
	}
}
