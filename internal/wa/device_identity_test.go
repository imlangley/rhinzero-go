package wa

import (
	"testing"

	"go.mau.fi/whatsmeow"
	waCompanionReg "go.mau.fi/whatsmeow/proto/waCompanionReg"
	waWa6 "go.mau.fi/whatsmeow/proto/waWa6"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/util/keys"
	"google.golang.org/protobuf/proto"

	"github.com/imlangley/rhinzero-go/internal/config"
)

// pristineIdentity returns a function that resets whatsmeow's package-level
// identity globals to the pristine state captured at call time, undoing any
// applyDeviceOverrides mutations. Each call reassigns fresh deep copies, so a
// later mutation never leaks into the baseline.
func pristineIdentity() func() {
	props := proto.Clone(store.DeviceProps).(*waCompanionReg.DeviceProps)
	payload := proto.Clone(store.BaseClientPayload).(*waWa6.ClientPayload)
	return func() {
		store.DeviceProps = proto.Clone(props).(*waCompanionReg.DeviceProps)
		store.BaseClientPayload = proto.Clone(payload).(*waWa6.ClientPayload)
	}
}

// newSyntheticDevice builds a store.Device with throwaway keys, enough for
// (*store.Device).GetClientPayload to build both payload kinds without a DB.
func newSyntheticDevice() *store.Device {
	identity := keys.NewKeyPair()
	return &store.Device{
		NoiseKey:       keys.NewKeyPair(),
		IdentityKey:    identity,
		RegistrationID: 42,
		SignedPreKey:   identity.CreateSignedPreKey(1),
		AdvSecretKey:   []byte("synthetic-adv-secret"),
	}
}

// roundTripPayload marshals and unmarshals payload so the test asserts on the
// exact wire bytes a pairing would send, not on in-memory pointers.
func roundTripPayload(t *testing.T, payload *waWa6.ClientPayload) *waWa6.ClientPayload {
	t.Helper()
	wire, err := proto.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal client payload: %v", err)
	}
	var back waWa6.ClientPayload
	if err := proto.Unmarshal(wire, &back); err != nil {
		t.Fatalf("unmarshal client payload: %v", err)
	}
	return &back
}

func TestApplyDeviceOverrides(t *testing.T) {
	reset := pristineIdentity()
	t.Cleanup(reset)

	tests := []struct {
		name     string
		browser  string
		platform waWa6.ClientPayload_UserAgent_Platform
		webInfo  bool
		devProps waCompanionReg.DeviceProps_PlatformType
	}{
		{"unset keeps whatsmeow default web identity", "",
			waWa6.ClientPayload_UserAgent_WEB, true, waCompanionReg.DeviceProps_UNKNOWN},
		{"chrome stays a web browser", "chrome",
			waWa6.ClientPayload_UserAgent_WEB, true, waCompanionReg.DeviceProps_CHROME},
		{"android personal companion", "android",
			waWa6.ClientPayload_UserAgent_ANDROID, false, waCompanionReg.DeviceProps_ANDROID_PHONE},
		{"smb_android business companion", "smb_android",
			waWa6.ClientPayload_UserAgent_SMB_ANDROID, true, waCompanionReg.DeviceProps_ANDROID_PHONE},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reset()
			applyDeviceOverrides(config.Env{DeviceBrowser: tc.browser})

			device := newSyntheticDevice()
			reg := roundTripPayload(t, device.GetClientPayload())
			if got := reg.GetUserAgent().GetPlatform(); got != tc.platform {
				t.Errorf("registration platform = %v, want %v", got, tc.platform)
			}
			if got := reg.GetWebInfo() != nil; got != tc.webInfo {
				t.Errorf("registration WebInfo present = %v, want %v", got, tc.webInfo)
			}
			if reg.GetDevicePairingData() == nil {
				t.Fatalf("registration payload lost DevicePairingData")
			}
			var props waCompanionReg.DeviceProps
			if err := proto.Unmarshal(reg.GetDevicePairingData().GetDeviceProps(), &props); err != nil {
				t.Fatalf("unmarshal embedded DeviceProps: %v", err)
			}
			if got := props.GetPlatformType(); got != tc.devProps {
				t.Errorf("DeviceProps PlatformType = %v, want %v", got, tc.devProps)
			}

			jid := types.NewJID("6281234567890", types.DefaultUserServer)
			device.ID = &jid
			login := roundTripPayload(t, device.GetClientPayload())
			if got := login.GetUserAgent().GetPlatform(); got != tc.platform {
				t.Errorf("login platform = %v, want %v", got, tc.platform)
			}
			if got := login.GetWebInfo() != nil; got != tc.webInfo {
				t.Errorf("login WebInfo present = %v, want %v", got, tc.webInfo)
			}
			if login.GetDevicePairingData() != nil {
				t.Errorf("login payload must not carry DevicePairingData")
			}
		})
	}
}

func TestDeviceQRClientType(t *testing.T) {
	reset := pristineIdentity()
	t.Cleanup(reset)

	tests := []struct {
		name    string
		browser string
		setQR   bool
		want    whatsmeow.PairClientType
	}{
		{"unset keeps default web QR type", "", false, whatsmeow.PairClientOtherWebClient},
		{"chrome QR type", "chrome", false, whatsmeow.PairClientChrome},
		{"android QR inferred as android from DeviceProps", "android", false, whatsmeow.PairClientAndroid},
		{"smb_android QR forced chrome by Boot", "smb_android", true, whatsmeow.PairClientChrome},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reset()
			applyDeviceOverrides(config.Env{DeviceBrowser: tc.browser})

			client := whatsmeow.NewClient(newSyntheticDevice(), nil)
			if tc.setQR {
				// Mirrors the exact Boot line: SMB_ANDROID forces Chrome despite
				// the Android DeviceProps (which would otherwise infer Android).
				client.QRClientType = whatsmeow.PairClientChrome
			}
			//nolint:staticcheck // The effective QR type has no public accessor; this read-only test never connects.
			if got := client.DangerousInternals().GetQRClientType(); got != tc.want {
				t.Errorf("GetQRClientType = %q, want %q", got, tc.want)
			}
		})
	}
}
