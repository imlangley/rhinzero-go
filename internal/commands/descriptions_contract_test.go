package commands

import (
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

const maxCommandDescriptionRunes = 60

// Descriptions appear in every menu row and in the AI feature index: short
// neutral sentences, no persona slang, access notes, syntax or service details.
func TestCommandDescriptionsAreShortNeutralSentences(t *testing.T) {
	reg := dispatch.NewRegistry()
	deps := &Deps{}
	if err := RegisterAll(reg, deps); err != nil {
		t.Fatal(err)
	}
	router := reg.Freeze()
	slang := regexp.MustCompile("(?i)\\b(bikin|ga|gak|lu|gua|nih|jernihin|naikin|warnain|terjemahin|tebak lagu|user|member|reply|owner|remote|runtime)\\b|[()`|]|jadiin|\\bimage\\b|\\.$")
	checked := 0
	for _, route := range router.Routes() {
		cmd := route.Spec
		if cmd.Hidden || cmd.Description == "" {
			continue
		}
		checked++
		first, _ := utf8.DecodeRuneInString(cmd.Description)
		if !unicode.IsUpper(first) || utf8.RuneCountInString(cmd.Description) > maxCommandDescriptionRunes ||
			slang.MatchString(cmd.Description) || strings.TrimSpace(cmd.Description) != cmd.Description {
			t.Errorf("%s: description %q breaks the menu copy contract", cmd.Name, cmd.Description)
		}
	}
	if checked < 150 {
		t.Fatalf("checked only %d descriptions", checked)
	}
}
