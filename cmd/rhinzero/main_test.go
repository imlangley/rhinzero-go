package main

import "testing"

func TestRunVersionFlag(t *testing.T) {
	if err := run([]string{"-version"}); err != nil {
		t.Fatalf("run(-version) failed: %v", err)
	}
}
