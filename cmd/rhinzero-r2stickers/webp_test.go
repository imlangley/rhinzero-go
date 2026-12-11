package main

import "testing"

// TestValidateWebPContract pins the staging validator to the strict container
// policy: complete RIFF size, a frame chunk, and a structural ANMF animation.
func TestValidateWebPContract(t *testing.T) {
	still := fixtureWebP(t, "fixtures-vp8.webp")
	if animated, err := validateWebP(still); err != nil || animated {
		t.Fatalf("still: animated=%v err=%v", animated, err)
	}
	animated := fixtureWebP(t, "fixtures-animated.webp")
	if got, err := validateWebP(animated); err != nil || !got {
		t.Fatalf("animated: animated=%v err=%v", got, err)
	}
	if _, err := validateWebP(animated[:len(animated)-1]); err == nil {
		t.Fatal("truncated container accepted")
	}
	if _, err := validateWebP(append(append([]byte{}, animated...), 0)); err == nil {
		t.Fatal("trailing byte accepted")
	}
	if _, err := validateWebP([]byte("RIFF\x04\x00\x00\x00WEBP")); err == nil {
		t.Fatal("header-only container accepted")
	}
}
