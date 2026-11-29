package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"

	"github.com/HugoSmits86/nativewebp"
)

const testUUID = "11111111-2222-3333-4444-555555555555"

func webpFixture(t *testing.T, i int) []byte {
	t.Helper()
	side := 32
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(i), G: uint8(x), B: uint8(y), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode fixture: %v", err)
	}
	return buf.Bytes()
}

func hashOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// writePool builds a tiny v1-shaped staging copy.
func writePool(t *testing.T, count int) string {
	t.Helper()
	root := t.TempDir()
	files := filepath.Join(root, "files")
	if err := os.MkdirAll(files, 0o700); err != nil {
		t.Fatal(err)
	}
	var index, items []map[string]any
	for i := 0; i < count; i++ {
		raw := webpFixture(t, i)
		h := hashOf(raw)
		if err := os.WriteFile(filepath.Join(files, h+".webp"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		index = append(index, map[string]any{
			"hash": h, "file": "files/" + h + ".webp", "path": "files/" + h + ".webp", "active": true,
		})
		items = append(items, map[string]any{"hash": h, "emoji": "🦏", "isAnimated": false, "active": true})
	}
	writeJSON(t, filepath.Join(root, "index.json"), map[string]any{"stickers": index})
	writeJSON(t, filepath.Join(root, "packs.json"), map[string]any{"packs": []any{map[string]any{
		"id": "rhinzu-default-pack", "uuid": testUUID, "name": "legacy pack", "publisher": "rinz",
		"isDefault": true, "items": items,
	}}})
	return root
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunDryRunWritesNothing(t *testing.T) {
	src := writePool(t, 2)
	dst := t.TempDir()
	report := filepath.Join(t.TempDir(), "report.json")
	var out, errOut bytes.Buffer
	code := run([]string{"-source-dir", src, "-target-dir", dst, "-report", report}, &out, &errOut)
	if code != 0 {
		t.Fatalf("dry run exit = %d, stderr = %s", code, errOut.String())
	}
	if _, err := os.Stat(filepath.Join(dst, "_legacy")); !os.IsNotExist(err) {
		t.Fatalf("dry run created legacy scope: %v", err)
	}
	var rep map[string]any
	raw, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatal(err)
	}
	if rep["dry_run"] != true || rep["imported"] != float64(2) || rep["applied"] != false {
		t.Fatalf("report = %v", rep)
	}
}

func TestRunApplyNeedsExplicitPermission(t *testing.T) {
	src := writePool(t, 1)
	dst := t.TempDir()
	var out, errOut bytes.Buffer
	if code := run([]string{"-source-dir", src, "-target-dir", dst, "-apply"}, &out, &errOut); code == 0 {
		t.Fatal("apply without -allow-shared-legacy succeeded")
	}
	if _, err := os.Stat(filepath.Join(dst, "_legacy")); !os.IsNotExist(err) {
		t.Fatalf("refused apply still created legacy scope: %v", err)
	}
}

func TestRunReportNeverOverwritesSourceOrManifest(t *testing.T) {
	src := writePool(t, 1)
	index := filepath.Join(src, "index.json")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"-source-dir", src, "-report", index}, &out, &errOut); code == 0 {
		t.Fatal("report overwrote the source index")
	}
	after, err := os.ReadFile(index)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("source index changed: %v", err)
	}
	dst := t.TempDir()
	manifest := filepath.Join(dst, "_legacy", "manifest.json")
	args := []string{"-source-dir", src, "-target-dir", dst, "-apply", "-allow-shared-legacy"}
	if code := run(append(args, "-report", manifest), &out, &errOut); code == 0 {
		t.Fatal("report overwrote the promoted manifest")
	}
	if code := run(args, &out, &errOut); code != 0 {
		t.Fatalf("imported manifest not intact: exit=%d stderr=%s", code, errOut.String())
	}
}

func TestRunApplyPromotesAndRerunIsNoop(t *testing.T) {
	src := writePool(t, 2)
	dst := t.TempDir()
	var out, errOut bytes.Buffer
	args := []string{"-source-dir", src, "-target-dir", dst, "-apply", "-allow-shared-legacy"}
	if code := run(args, &out, &errOut); code != 0 {
		t.Fatalf("apply exit = %d, stderr = %s", code, errOut.String())
	}
	manifest := filepath.Join(dst, "_legacy", "manifest.json")
	first, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	out.Reset()
	errOut.Reset()
	if code := run(args, &out, &errOut); code != 0 {
		t.Fatalf("rerun exit = %d, stderr = %s", code, errOut.String())
	}
	second, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("rerun rewrote the existing legacy manifest")
	}
	var rep map[string]any
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("rerun report: %v\n%s", err, out.String())
	}
	if rep["unchanged"] != true || rep["applied"] != false {
		t.Fatalf("rerun report = %v", rep)
	}
}
