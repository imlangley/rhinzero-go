// prefix_mode_test.go — runtime contract for the prefix seam: nil Prefixes
// defaults to ".", an EXPLICIT empty list is no-prefix mode where only a first
// token the router serves dispatches (v1 utils.js:240-264). Quote/PN namespaces
// are untouched by this path.
package app

import (
	"context"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
)

// TestPrefixModeRuntimeDispatch proves the end-to-end effect of the prefix
// contract on HandleInboundMessage: a known bare token dispatches only in
// no-prefix mode; an unknown bare word never becomes a ghost command.
func TestPrefixModeRuntimeDispatch(t *testing.T) {
	a, replies := e2eApp(t)
	ctx := context.Background()
	const user = "628100000111@s.whatsapp.net"

	count := func() int { return len(replies.texts) }

	// Default (nil prefixes): ".about" dispatches; bare "about" does not.
	a.HandleInboundMessage(ctx, dmEvent("pfx-dot", user, user, ".about"))
	if count() != 1 {
		t.Fatalf("default: .about should dispatch, replies=%d", count())
	}
	before := count()
	a.HandleInboundMessage(ctx, dmEvent("pfx-bare-default", user, user, "about"))
	if count() != before {
		t.Fatal("default: a bare token must not dispatch (no ghost command)")
	}

	// No-prefix mode (explicit empty): the known bare token now dispatches.
	if err := a.ConfigMgr.Update(func(c *config.FileConfig) error {
		c.Cfg.Prefixes = []string{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before = count()
	a.HandleInboundMessage(ctx, dmEvent("pfx-bare-known", user, user, "about"))
	if count() != before+1 {
		t.Fatal("no-prefix mode: a known bare command must dispatch")
	}
	// An unknown bare word stays prose (auto-AI off => silent drop, no reply).
	before = count()
	a.HandleInboundMessage(ctx, dmEvent("pfx-bare-unknown", user, user, "halo apa kabar"))
	if count() != before {
		t.Fatal("no-prefix mode: an unknown bare word must not dispatch")
	}
	// A dotted token is not special in no-prefix mode: ".about" is an unknown
	// bare token, so it stays prose (no dispatch, no ghost command).
	before = count()
	a.HandleInboundMessage(ctx, dmEvent("pfx-dot-nomode", user, user, ".about"))
	if count() != before {
		t.Fatal("no-prefix mode: an unknown dotted token must stay prose")
	}
}
