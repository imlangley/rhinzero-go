package download

import (
	"html"
	"regexp"
	"sync"
	"testing"
)

// referenceAttrRegexp is the pre-hoist construction: one regexp compiled per
// attribute name. htmlAttr now receives the hoisted regexp instead.
func referenceAttrRegexp(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?is)\b` + regexp.QuoteMeta(name) + `\s*=\s*["']([^"']*)["']`)
}

func referenceHTMLAttr(tag, name string) string {
	if m := referenceAttrRegexp(name).FindStringSubmatch(tag); m != nil {
		return html.UnescapeString(m[1])
	}
	return ""
}

func TestMediaFireHTMLAttrMatchesReference(t *testing.T) {
	cases := []struct {
		name string
		attr string
		re   *regexp.Regexp
		tag  string
		want string
	}{
		{"scrambled double", "data-scrambled-url", mediaFireScrambledURLAttrRe, `<a data-scrambled-url="abc">`, "abc"},
		{"scrambled single", "data-scrambled-url", mediaFireScrambledURLAttrRe, `<a data-scrambled-url='abc'>`, "abc"},
		{"scrambled unquoted", "data-scrambled-url", mediaFireScrambledURLAttrRe, `<a data-scrambled-url=abc>`, ""},
		{"scrambled missing", "data-scrambled-url", mediaFireScrambledURLAttrRe, `<a href="x">`, ""},
		{"scrambled case", "data-scrambled-url", mediaFireScrambledURLAttrRe, `<a DATA-SCRAMBLED-URL="abc">`, "abc"},
		{"scrambled spaces", "data-scrambled-url", mediaFireScrambledURLAttrRe, `<a data-scrambled-url = "a b">`, "a b"},
		{"href keeps case", "href", mediaFireHrefAttrRe, `<a href="HTTPS://X">`, "HTTPS://X"},
		{"href not matched by prefix", "href", mediaFireHrefAttrRe, `<a xhref="no">`, ""},
		{"title entity", "title", mediaFireTitleAttrRe, `<div title="a &amp; b">`, "a & b"},
		{"title single", "title", mediaFireTitleAttrRe, `<div title='paket.zip'>`, "paket.zip"},
		{"title unquoted", "title", mediaFireTitleAttrRe, `<div title=paket.zip>`, ""},
		{"title missing", "title", mediaFireTitleAttrRe, `<div>`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := htmlAttr(tc.tag, tc.re)
			if got != tc.want {
				t.Errorf("htmlAttr(%q) = %q, want %q", tc.tag, got, tc.want)
			}
			if ref := referenceHTMLAttr(tc.tag, tc.attr); ref != got {
				t.Errorf("htmlAttr(%q) = %q, reference = %q", tc.tag, got, ref)
			}
		})
	}
}

// The hoisted regexes are shared package state; concurrent reads must stay
// independent and race-free.
func TestMediaFireHTMLAttrConcurrent(t *testing.T) {
	tag := `<a href="https://download.mediafire.com/x" data-scrambled-url="c2NyYW1ibGVk" title="paket.zip">`
	want := []string{
		htmlAttr(tag, mediaFireScrambledURLAttrRe),
		htmlAttr(tag, mediaFireHrefAttrRe),
		htmlAttr(tag, mediaFireTitleAttrRe),
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				got := []string{
					htmlAttr(tag, mediaFireScrambledURLAttrRe),
					htmlAttr(tag, mediaFireHrefAttrRe),
					htmlAttr(tag, mediaFireTitleAttrRe),
				}
				for j := range want {
					if got[j] != want[j] {
						t.Errorf("concurrent htmlAttr[%d] = %q, want %q", j, got[j], want[j])
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}
