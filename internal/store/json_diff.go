package store

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
)

// DiffJSON names the leaves that differ between two JSON objects as
// "path=value" lists, so the change log shows only what changed.
func DiffJSON(before, after []byte) (string, string) {
	var b, a any
	if json.Unmarshal(before, &b) != nil {
		b = nil
	}
	if json.Unmarshal(after, &a) != nil {
		a = nil
	}
	var was, now []string
	diffJSON("", b, a, &was, &now)
	return strings.Join(was, ", "), strings.Join(now, ", ")
}

func diffJSON(path string, b, a any, was, now *[]string) {
	if reflect.DeepEqual(b, a) {
		return
	}
	bm, bIsMap := b.(map[string]any)
	am, aIsMap := a.(map[string]any)
	if (bIsMap || b == nil) && (aIsMap || a == nil) && (bIsMap || aIsMap) {
		keys := map[string]bool{}
		for k := range bm {
			keys[k] = true
		}
		for k := range am {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			sub := k
			if path != "" {
				sub = path + "." + k
			}
			diffJSON(sub, bm[k], am[k], was, now)
		}
		return
	}
	*was = append(*was, path+"="+compactJSON(b))
	*now = append(*now, path+"="+compactJSON(a))
}

func compactJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "?"
	}
	return string(raw)
}
