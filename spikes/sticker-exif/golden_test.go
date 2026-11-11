package main

import (
	"bytes"
	"os"
	"testing"
)

// Compares our injectEXIF output to the file produced by v1's node-webpmux
// (fixtures-v1-output.webp, generated in TEMP via golden.mjs).
func TestGoldenOutputMatchesNodeWebpmux(t *testing.T) {
	src, e := os.ReadFile("fixtures-vp8.webp")
	if e != nil {
		t.Fatal(e)
	}
	golden, e := os.ReadFile("fixtures-v1-output.webp")
	if e != nil {
		t.Skip("fixtures-v1-output.webp missing")
	}
	ex, e := buildEXIF(StickerMetadata{Packname: "rhinzu pack", Author: "rhin"})
	if e != nil {
		t.Fatal(e)
	}
	got, err := injectEXIF(src, ex)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, golden) {
		t.Fatalf("byte mismatch vs node-webpmux: got %d bytes, golden %d bytes", len(got), len(golden))
	}
}

// Odd-size chunk must get a single 0 pad byte; parse must skip it.
func TestOddSizeChunkPadding(t *testing.T) {
	c := []chunk{
		{"VP8X", make([]byte, 10)},
		{"ICCP", []byte{1, 2, 3}}, // odd size, needs 1 pad byte
	}
	b := writeContainer(c)
	if b[len(b)-1] != 0 {
		t.Fatalf("missing pad byte at end: %x", b[len(b)-1])
	}
	parsed, err := parseContainer(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed) != 2 || parsed[1].FourCC != "ICCP" {
		t.Fatalf("round trip failed: %+v", parsed)
	}
}
