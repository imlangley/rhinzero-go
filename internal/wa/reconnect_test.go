package wa

import (
	"errors"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/types"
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

// Ending before whatsmeow deleted the session starts the bot with a dead one,
// again and again until systemd gives up.
func TestLogoutWaitsUntilTheSessionIsGone(t *testing.T) {
	ended := make(chan bool, 1)
	var s *Service
	gone := func() bool {
		d, err := s.opts.Store.Whatsmeow().GetFirstDevice(t.Context())
		return err == nil && d.ID == nil
	}
	s = newTestService(t, Options{OnTerminal: func(string) { ended <- gone() }})
	device := s.opts.Store.Whatsmeow().NewDevice()
	id := types.NewJID("6281200000009", types.DefaultUserServer)
	device.ID, device.LID, device.Account = &id, types.NewJID("99", types.HiddenUserServer), &waAdv.ADVSignedDeviceIdentity{
		Details: []byte{1}, AccountSignatureKey: make([]byte, 32), AccountSignature: make([]byte, 64), DeviceSignature: make([]byte, 64)}
	if err := device.Save(t.Context()); err != nil {
		t.Fatal(err)
	}
	if gone() {
		t.Fatal("the session was not stored")
	}
	go s.handleEvent(&events.LoggedOut{OnConnect: true})
	time.Sleep(200 * time.Millisecond)
	if err := device.Delete(t.Context()); err != nil { // whatsmeow's own delete
		t.Fatal(err)
	}
	select {
	case ok := <-ended:
		if !ok {
			t.Fatal("ended while the dead session was still stored")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("never ended")
	}
}
