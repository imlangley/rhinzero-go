package config

import "testing"

func TestAIParityInputEnvironment(t *testing.T) {
	defaults := LoadEnv(lookupFrom(nil))
	if defaults.AIInputMaxChars != 4000 {
		t.Fatal("AI input source default not loaded")
	}
	env := LoadEnv(lookupFrom(map[string]string{
		"AI_INPUT_MAX_CHARS": "100",
	}))
	if env.AIInputMaxChars != 500 {
		t.Fatal("AI input minimum not enforced")
	}
	if LoadEnv(lookupFrom(map[string]string{"AI_INPUT_MAX_CHARS": "garbage"})).AIInputMaxChars != 4000 {
		t.Fatal("invalid AI input cap did not keep default")
	}
}

func TestAIParitySearchRoleEnvironment(t *testing.T) {
	env := LoadEnv(lookupFrom(map[string]string{
		"SEARCH_MODEL": "search-main", "SEARCH_FALLBACK_MODEL": "search-fallback", "PERSON_SEARCH_MODEL": "search-person",
	}))
	if env.SearchModel != "search-main" || env.SearchFallbackModel != "search-fallback" || env.PersonSearchModel != "search-person" {
		t.Fatal("search role overrides not loaded independently")
	}
	defaults := LoadEnv(lookupFrom(nil))
	if defaults.SearchFallbackModel != "" || defaults.PersonSearchModel != "" {
		t.Fatal("optional search role overrides mutated configured defaults")
	}
}

func TestAIParityMaxTokensEnvironment(t *testing.T) {
	if got := LoadEnv(lookupFrom(nil)).MaxTokens; got != 4096 {
		t.Fatalf("default max tokens = %d, want 4096", got)
	}
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"1", 256}, {"128000", 128000}, {"999999", 128000}, {"not-a-number", 4096},
	} {
		if got := LoadEnv(lookupFrom(map[string]string{"AI_MAX_TOKENS": tc.raw})).MaxTokens; got != tc.want {
			t.Errorf("AI_MAX_TOKENS=%q: got %d, want %d", tc.raw, got, tc.want)
		}
	}
}

func TestAIParityWebFetchContextBudgetEnvironment(t *testing.T) {
	if got := LoadEnv(lookupFrom(nil)).WebFetchContextBudget; got != 16000 {
		t.Fatalf("default web fetch context budget=%d, want 16000", got)
	}
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"1", 2000}, {"2000", 2000}, {"40000", 40000}, {"999999", 40000}, {"invalid", 16000},
	} {
		if got := LoadEnv(lookupFrom(map[string]string{"WEB_FETCH_CONTEXT_CHAR_BUDGET": tc.raw})).WebFetchContextBudget; got != tc.want {
			t.Errorf("WEB_FETCH_CONTEXT_CHAR_BUDGET=%q: got %d, want %d", tc.raw, got, tc.want)
		}
	}
}
