package config

import (
	"os"
	"path/filepath"
	"testing"
)

// lookup builds a hermetic lookup func from a map (nil map = empty env).
func lookupFrom(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestLoadDotEnvFile(t *testing.T) {
	tests := []struct {
		name    string
		content string
		preSet  map[string]string
		want    map[string]string // key → expected process-env value after load
		wantErr bool
	}{
		{
			name:    "missing file is tolerated",
			content: "",
			want:    map[string]string{},
		},
		{
			name:    "comments and blank lines skipped",
			content: "# comment\n\n   \nKEY=val\n",
			want:    map[string]string{"KEY": "val"},
		},
		{
			name:    "export prefix stripped",
			content: "export KEY=val\n",
			want:    map[string]string{"KEY": "val"},
		},
		{
			name:    "double quotes with escapes",
			content: "A=\"line\\nbreak\"\nB=\"q\\\"uote\"\nC=\"back\\\\slash\"\n",
			want:    map[string]string{"A": "line\nbreak", "B": `q"uote`, "C": `back\slash`},
		},
		{
			name:    "single quotes are literal",
			content: "A='no\\nescape'\n",
			want:    map[string]string{"A": `no\nescape`},
		},
		{
			name:    "trailing comment on unquoted value",
			content: "KEY=val # trailing\n",
			want:    map[string]string{"KEY": "val"},
		},
		{
			name:    "existing env wins",
			content: "KEY=fromfile\n",
			preSet:  map[string]string{"KEY": "fromenv"},
			want:    map[string]string{"KEY": "fromenv"},
		},
		{
			name:    "lines without = skipped",
			content: "NOKEY\n",
			want:    map[string]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// t.Setenv is incompatible with t.Parallel; dotenv tests touch
			// process env, so they run serially.
			dir := t.TempDir()
			path := filepath.Join(dir, ".env")
			if tt.content != "" {
				if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// Seed from a clean process-env slice per subtest is not possible
			// with os.Setenv; instead verify via t.Setenv-free semantics:
			// pre-set values are applied first and must win.
			for k, v := range tt.preSet {
				t.Setenv(k, v)
			}
			for k := range tt.want {
				if _, pre := tt.preSet[k]; pre {
					continue
				}
				t.Cleanup(func() { _ = os.Unsetenv(k) })
			}
			if err := LoadDotEnvFile(path); (err != nil) != tt.wantErr {
				t.Fatalf("LoadDotEnvFile() err = %v, wantErr %v", err, tt.wantErr)
			}
			for k, want := range tt.want {
				if got := os.Getenv(k); got != want {
					t.Errorf("env %s = %q, want %q", k, got, want)
				}
			}
		})
	}
}

func TestPairingModeNormalization(t *testing.T) {
	t.Parallel()
	tests := []struct {
		raw  string
		want string
	}{
		{"code", "code"},
		{"CODE", "code"},
		{" qr ", "qr"},
		{"QR", "qr"},
		{"auto", "code"},
		{"AUTO", "code"},
		{"totally-bogus", "code"},
		{"", "code"},
	}
	for _, tt := range tests {
		env := LoadEnv(lookupFrom(map[string]string{"WA_PAIRING_MODE": tt.raw}))
		if env.PairingMode != tt.want {
			t.Errorf("PairingMode(%q) = %q, want %q", tt.raw, env.PairingMode, tt.want)
		}
	}
}

func TestSessionIDAliasFallback(t *testing.T) {
	t.Parallel()

	env := LoadEnv(lookupFrom(map[string]string{"WA_SESSION_ID": "wa-one"}))
	if env.SessionID != "wa-one" {
		t.Errorf("WA_SESSION_ID alone: got %q", env.SessionID)
	}

	env = LoadEnv(lookupFrom(map[string]string{"WA_SESSION_ID": "wa-one", "ZAPO_SESSION_ID": "zapo-two"}))
	if env.SessionID != "wa-one" {
		t.Errorf("WA_SESSION_ID must win over ZAPO alias: got %q", env.SessionID)
	}

	env = LoadEnv(lookupFrom(map[string]string{"ZAPO_SESSION_ID": "zapo-two"}))
	if env.SessionID != "zapo-two" {
		t.Errorf("ZAPO_SESSION_ID fallback: got %q", env.SessionID)
	}

	env = LoadEnv(lookupFrom(nil))
	if env.SessionID != "default" {
		t.Errorf("default session id: got %q", env.SessionID)
	}
}

func TestMaxReconnectAliasFallback(t *testing.T) {
	t.Parallel()

	env := LoadEnv(lookupFrom(map[string]string{"ZAPO_MAX_RECONNECT": "7"}))
	if env.MaxReconnect != 7 {
		t.Errorf("ZAPO_MAX_RECONNECT fallback: got %d", env.MaxReconnect)
	}
	env = LoadEnv(lookupFrom(map[string]string{"WA_MAX_RECONNECT": "3", "ZAPO_MAX_RECONNECT": "7"}))
	if env.MaxReconnect != 3 {
		t.Errorf("WA_MAX_RECONNECT must win: got %d", env.MaxReconnect)
	}
	env = LoadEnv(lookupFrom(nil))
	if env.MaxReconnect != 10 {
		t.Errorf("default max reconnect: got %d", env.MaxReconnect)
	}
}

func TestLoadEnvDefaultsAndOwnerNumbers(t *testing.T) {
	t.Parallel()

	env := LoadEnv(lookupFrom(nil))
	if env.Port != 8080 {
		t.Errorf("Port default = %d, want 8080", env.Port)
	}
	if !env.MarkOnline {
		t.Error("MarkOnline default should be true")
	}
	if !env.PELEnabled {
		t.Error("PELEnabled default should be true")
	}
	if env.PairingRetry != 90_000_000_000 {
		t.Errorf("PairingRetry default = %v", env.PairingRetry)
	}

	env = LoadEnv(lookupFrom(map[string]string{
		"BOT_OWNER_NUMBERS": "628111, 628222 ,628333,,",
		"PORT":              "3000",
	}))
	if len(env.BotOwnerNumbers) != 3 || env.BotOwnerNumbers[1] != "628222" {
		t.Errorf("BotOwnerNumbers = %v", env.BotOwnerNumbers)
	}
	if env.Port != 3000 {
		t.Errorf("Port = %d", env.Port)
	}
	if err := env.Validate(); err != nil {
		t.Errorf("Validate() = %v", err)
	}
}

func TestEnvValidateRejectsBadPort(t *testing.T) {
	t.Parallel()
	env := LoadEnv(lookupFrom(map[string]string{"PORT": "99999"}))
	if err := env.Validate(); err == nil {
		t.Error("expected error for out-of-range PORT")
	}
}
