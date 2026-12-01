package commands

// ai_output_runtime_test.go — narrow parity check for the single-file answer
// delivery label. The v1 table is aiAnswerDeliveryFlow.js:14-42.

import "testing"

func TestAIOutputRuntimeAnswerMIMEParity(t *testing.T) {
	for name, want := range map[string]string{
		"main.go":      "text/x-go",
		"script.py":    "text/x-python",
		"config.yaml":  "application/yaml",
		"index.tsx":    "text/typescript",
		"notes.md":     "text/markdown",
		"payload.json": "application/json",
		"unknown.bin":  "text/plain",
	} {
		if got := answerMIME(name); got != want {
			t.Fatalf("answerMIME(%q) = %q, want %q", name, got, want)
		}
	}
}
