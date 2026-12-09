package download

import (
	"context"
	"net"
	"net/http"
	"testing"
)

// TestPinnedDialRejectsReboundPrivateAnswer is the regression for the DNS
// rebinding window: validation resolved a public address, but the connect-time
// lookup answers a private one. The dial must refuse instead of connecting.
func TestPinnedDialRejectsReboundPrivateAnswer(t *testing.T) {
	_, err := pinnedDial(func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("192.168.1.10")}, nil
	})(context.Background(), "tcp", "rebind.example:80")
	if err == nil {
		t.Fatal("pinned dial connected to a rebound private address")
	}
}

// TestPinnedDialBlocksLiteralPrivate pins the literal-IP path.
func TestPinnedDialBlocksLiteralPrivate(t *testing.T) {
	for _, addr := range []string{"10.0.0.5:80", "127.0.0.1:8080", "[::1]:80"} {
		if _, err := pinnedDial(nil)(context.Background(), "tcp", addr); err == nil {
			t.Fatalf("pinned dial allowed %s", addr)
		}
	}
}

// TestPinnedTransportKeepsTestFake proves an injected non-*http.Transport (the
// offline fake every resolver test uses) is left untouched, while a real
// transport is cloned with the pin and the environment proxy disabled.
func TestPinnedTransportKeepsTestFake(t *testing.T) {
	fake := targetTransport(func(*http.Request) (*http.Response, error) { return nil, nil })
	if _, ok := pinnedTransport(fake, nil).(targetTransport); !ok {
		t.Fatalf("test fake transport was replaced: %T", pinnedTransport(fake, nil))
	}
	tr, ok := pinnedTransport(http.DefaultTransport, nil).(*http.Transport)
	if !ok {
		t.Fatal("real transport was not cloned")
	}
	if tr.DialContext == nil || tr.Proxy != nil {
		t.Fatalf("pinned transport dial=%v proxySet=%v", tr.DialContext != nil, tr.Proxy != nil)
	}
	if http.DefaultTransport.(*http.Transport).DialContext == nil {
		t.Fatal("default transport was mutated")
	}
}
