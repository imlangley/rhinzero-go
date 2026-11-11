package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
)

// LoadDotEnvFile parses a `.env` file and sets any variables not already
// present in the process environment. A missing file is tolerated (no-op).
//
// Supported syntax:
//   - optional leading `export `
//   - `#` comments (full-line and trailing on unquoted values)
//   - single quotes: literal, no escapes
//   - double quotes: supports \\, \", \n, \t escapes
func LoadDotEnvFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("dotenv: %w", err)
	}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		key, val, ok := parseDotEnvLine(string(line))
		if !ok {
			continue
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
	return nil
}

func parseDotEnvLine(line string) (key, val string, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	line = strings.TrimPrefix(line, "export ")
	key, rest, found := strings.Cut(line, "=")
	if !found {
		return "", "", false
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", "", false
	}
	val = strings.TrimSpace(rest)
	switch {
	case len(val) >= 2 && strings.HasPrefix(val, "'") && strings.HasSuffix(val, "'"):
		// single quotes: literal
		val = val[1 : len(val)-1]
	case len(val) >= 2 && strings.HasPrefix(val, "\"") && strings.HasSuffix(val, "\""):
		val = unescapeDouble(val[1 : len(val)-1])
	default:
		// strip trailing comment on unquoted values
		if i := strings.Index(val, "#"); i >= 0 {
			val = strings.TrimSpace(val[:i])
		}
	}
	return key, val, true
}

func unescapeDouble(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case 'n':
				b.WriteByte('\n')
				i++
				continue
			case 't':
				b.WriteByte('\t')
				i++
				continue
			case '\\', '"':
				b.WriteByte(s[i+1])
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
