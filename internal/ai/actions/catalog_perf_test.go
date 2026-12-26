package actions

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestActionBuildRejectsOversizeBeforePeeking(t *testing.T) {
	d := descriptor(t, "text2img")
	if len(d.Consumes) == 0 || !d.offersContinue {
		t.Fatal("fixture must exercise both JSON peeks")
	}
	raw := json.RawMessage(`{"args":"` + strings.Repeat("x", MaxPayloadBytes) + `","ref":"prev","continue":true}`)
	want := fmt.Sprintf("payload exceeds %d bytes", MaxPayloadBytes)
	allocs := testing.AllocsPerRun(10, func() {
		if _, err := d.Build(raw); err == nil || err.Error() != want {
			t.Fatalf("oversize error = %v, want %q", err, want)
		}
	})
	if allocs > 4 {
		t.Fatalf("oversize Build allocated %.0f times; reject before parsing ref/continue", allocs)
	}
}

func TestActionBuildSizeBoundaryMatchesDecoder(t *testing.T) {
	d := descriptor(t, "menu")
	for _, raw := range []json.RawMessage{
		nil,
		json.RawMessage(strings.Repeat(" ", MaxPayloadBytes+1)),
		json.RawMessage(`{}` + strings.Repeat(" ", MaxPayloadBytes-2)),
		json.RawMessage(`{}` + strings.Repeat(" ", MaxPayloadBytes-1)),
		json.RawMessage(strings.Repeat("x", MaxPayloadBytes+1)),
	} {
		_, expected := decodeObject(raw, d.fields)
		_, actual := d.Build(raw)
		if (expected == nil) != (actual == nil) || (expected != nil && expected.Error() != actual.Error()) {
			t.Fatalf("length %d: Build error %v, decoder error %v", len(raw), actual, expected)
		}
	}
}

// The closed-object boundary must survive replacing the per-object field map
// with a bounded linear scan over schema fields.
func TestDecodeObjectClosedObjectAfterLinearScan(t *testing.T) {
	cases := []struct {
		name, source, raw, want string
	}{
		{"empty", "menu", `{}`, ""},
		{"unknown", "image_search", `{"source":"pinterest","query":"x","jid":"6281@s.whatsapp.net"}`, "unknown field"},
		{"null", "text2img", `{"args":null}`, "null"},
		{"trailing", "text2img", `{"args":"x"} {}`, "trailing"},
		{"nested unknown", "download_choice", `{"msg":"x","buttons":[{"displayText":"A","id":"a","jid":"x"}]}`, "unknown field"},
		{"gen unknown", "text2img", `{"args":"cat","gen":{"size":"16:9","bogus":1}}`, "unknown field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := descriptor(t, tc.source).Build(json.RawMessage(tc.raw))
			if tc.want == "" {
				if err != nil {
					t.Fatalf("valid request rejected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func BenchmarkLocalActionDecodeObjectClosedObject(b *testing.B) {
	d, ok := lookupDescriptor("image_search")
	if !ok {
		b.Fatal("missing pinterest descriptor")
	}
	raw := json.RawMessage(`{"query":"x","jid":"bench@s.whatsapp.net"}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := d.Build(raw); err == nil {
			b.Fatal("unknown field accepted")
		}
	}
}
