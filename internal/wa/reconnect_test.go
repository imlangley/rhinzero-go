package wa

import (
	"errors"
	"testing"
)

func TestReconnectNeedsALiveSession(t *testing.T) {
	for name, s := range map[string]*Service{"not started": {}, "ended": {terminated: true}} {
		if err := s.Reconnect(); !errors.Is(err, ErrNotReconnectable) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPairingIsHiddenOncePaired(t *testing.T) {
	s := &Service{}
	if code, qr := s.Pairing(); code+qr != "" {
		t.Fatalf("no pairing yet: %q %q", code, qr)
	}
	s.pairMgr = &PairManager{code: "ABCDEFGH", lastQR: "qr"}
	if code, qr := s.Pairing(); code != groupCode("ABCDEFGH") || qr != "qr" {
		t.Fatalf("waiting: %q %q", code, qr)
	}
	s.pairMgr.paired = true
	if code, qr := s.Pairing(); code+qr != "" {
		t.Fatalf("paired still shows %q %q", code, qr)
	}
}
