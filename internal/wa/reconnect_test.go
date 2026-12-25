package wa

import (
	"errors"
	"testing"

	"go.mau.fi/whatsmeow/types/events"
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
	if code, qr, waiting := s.Pairing(); code+qr != "" || waiting {
		t.Fatalf("no pairing yet: %q %q", code, qr)
	}
	s.pairMgr = &PairManager{code: "ABCDEFGH", lastQR: "qr"}
	if code, qr, waiting := s.Pairing(); code != groupCode("ABCDEFGH") || qr != "qr" || !waiting {
		t.Fatalf("waiting: %q %q", code, qr)
	}
	s.pairMgr.paired = true
	if code, qr, waiting := s.Pairing(); code+qr != "" || waiting {
		t.Fatalf("paired still shows %q %q", code, qr)
	}
}

func TestLinkedBotStartsAgainOnceConfirmed(t *testing.T) {
	var reasons []string
	s := newTestService(t, Options{OnTerminal: func(reason string) { reasons = append(reasons, reason) }})
	s.pairMgr = NewPairManager(PairOptions{Mode: "qr"})
	s.handleEvent(&events.PairSuccess{})
	if _, _, waiting := s.Pairing(); waiting || len(reasons) != 0 {
		t.Fatalf("before WhatsApp confirmed: waiting %v, ended %v", waiting, reasons)
	}
	s.handleEvent(&events.ManualLoginReconnect{})
	s.pairDone() // the timer finds it done
	if len(reasons) != 1 || reasons[0] != "paired" {
		t.Fatalf("ended = %v", reasons)
	}
}
