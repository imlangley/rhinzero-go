package commands

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestSoundStickerHelpUsesInvokedAliasAndNativeTutorial(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := registerMakerCommands(reg, &Deps{}); err != nil {
		t.Fatal(err)
	}
	router := reg.Freeze()
	for _, alias := range []string{"soundsticker", "audiosticker", "ss", "sa"} {
		for _, prefix := range []string{".", "!", ""} {
			route, ok := router.Lookup(alias)
			if !ok {
				t.Fatalf("alias %q not registered", alias)
			}
			err := route.Spec.Handler(context.Background(), &dispatch.CommandContext{Envelope: ingest.Envelope{
				Command: alias, Prefix: prefix,
			}})
			var usage *dispatch.UsageError
			if !errors.As(err, &usage) {
				t.Fatalf("%s%s without media = %v, want usage", prefix, alias, err)
			}
			for _, want := range []string{"*Stiker Suara*", "1. ", "2. ", "`" + prefix + alias + "`", "10 detik"} {
				if !strings.Contains(usage.Message, want) {
					t.Errorf("%s%s help missing %q: %q", prefix, alias, want, usage.Message)
				}
			}
		}
	}
}
