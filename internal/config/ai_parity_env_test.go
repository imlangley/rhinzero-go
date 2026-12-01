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
