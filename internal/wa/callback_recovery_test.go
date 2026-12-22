package wa

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// TestPumpAndAuxRecoverFromCallbackPanic proves one panicking queued callback
// is logged with its stack and does not kill the ordered worker; the next
// callback still runs and shutdown still follows ctx cancellation.
func TestPumpAndAuxRecoverFromCallbackPanic(t *testing.T) {
	for _, lane := range []string{"pump", "aux"} {
		t.Run(lane, func(t *testing.T) {
			var logs bytes.Buffer
			svc := newTestService(t, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
			ctx, cancel := context.WithCancel(context.Background())
			exited := make(chan struct{})
			switch lane {
			case "pump":
				go func() { defer close(exited); svc.pump(ctx) }()
			case "aux":
				go func() { defer close(exited); svc.aux(ctx) }()
			}

			continued := make(chan struct{})
			boom := func() { panic("boom-" + lane) }
			after := func() { close(continued) }
			if lane == "pump" {
				svc.evtCh <- boom
				svc.evtCh <- after
			} else if !svc.enqueueAux(boom) || !svc.enqueueAux(after) {
				t.Fatal("enqueueAux refused before cancellation")
			}

			select {
			case <-continued:
			case <-time.After(2 * time.Second):
				t.Fatalf("%s lane stopped after panicking callback", lane)
			}
			cancel()
			select {
			case <-exited:
			case <-time.After(2 * time.Second):
				t.Fatalf("%s lane did not exit after cancellation", lane)
			}

			out := logs.String()
			for _, want := range []string{"wa_callback_panic", "lane=" + lane, "boom-" + lane, "stack=", "goroutine "} {
				if !strings.Contains(out, want) {
					t.Fatalf("%s panic log %q missing %q", lane, out, want)
				}
			}
		})
	}
}
