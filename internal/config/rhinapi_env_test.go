package config

import "testing"

func TestRhinAPIEnvironmentEmptyUnconfigured(t *testing.T) {
	env := LoadEnv(lookupFrom(nil))
	if env.RhinAPIBaseURL != "" || env.RhinAPIAPIKey != "" {
		t.Fatalf("RhinAPI env defaults must be empty: base=%q keySet=%t", env.RhinAPIBaseURL, env.RhinAPIAPIKey != "")
	}
}

func TestRhinAPIEnvironmentNoCrossFallback(t *testing.T) {
	env := LoadEnv(lookupFrom(map[string]string{
		"RHIN_API_KEY":      "rhinai-synthetic-key",
		"RHIN_API_BASE_URL": "https://rhinai.example.test",
		"XTERM_API_KEY":     "xterm-synthetic-key",
		"XTERM_API_URL":     "https://xterm.example.test",
		"TERMAI_API_KEY":    "termai-synthetic-key",
		"TERMAI_API_URL":    "https://termai.example.test",
		"TERMAI_CDN_KEY":    "cdn-synthetic-key",
		"RHINAPI_BASE_URL":  "",
		"RHINAPI_API_KEY":   "",
	}))
	if env.RhinAPIBaseURL != "" || env.RhinAPIAPIKey != "" {
		t.Fatalf("RhinAPI must not inherit other providers: base=%q keySet=%t", env.RhinAPIBaseURL, env.RhinAPIAPIKey != "")
	}
	// Existing RhinAI fields stay independent.
	if env.APIKey != "rhinai-synthetic-key" || env.APIBaseURL != "https://rhinai.example.test" {
		t.Fatal("RhinAI env fields changed")
	}
}

func TestRhinAPIEnvironmentParsing(t *testing.T) {
	env := LoadEnv(lookupFrom(map[string]string{
		"RHINAPI_BASE_URL":  "http://127.0.0.1:8090",
		"RHINAPI_API_KEY":   "synthetic-key",
		"RHIN_API_KEY":      "rhinai-other-key",
		"RHIN_API_BASE_URL": "https://rhinai.example.test",
	}))
	if env.RhinAPIBaseURL != "http://127.0.0.1:8090" {
		t.Fatalf("RhinAPIBaseURL = %q", env.RhinAPIBaseURL)
	}
	if env.RhinAPIAPIKey != "synthetic-key" {
		t.Fatal("RhinAPIAPIKey not parsed")
	}
	if env.APIKey != "rhinai-other-key" || env.APIBaseURL != "https://rhinai.example.test" {
		t.Fatal("RhinAPI env must not overwrite RhinAI env")
	}
}
