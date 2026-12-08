package config

import "testing"

// TestDiagnosticRecordingEnv locks the DIAGNOSTIC_RECORDING contract: off by
// default, opt-in on "true", and any unparseable value keeps it off.
func TestDiagnosticRecordingEnv(t *testing.T) {
	if LoadEnv(lookupFrom(nil)).DiagnosticRecording {
		t.Fatal("diagnostic recording must default to off")
	}
	if !LoadEnv(lookupFrom(map[string]string{"DIAGNOSTIC_RECORDING": "true"})).DiagnosticRecording {
		t.Fatal("DIAGNOSTIC_RECORDING=true must enable recording")
	}
	if !LoadEnv(lookupFrom(map[string]string{"DIAGNOSTIC_RECORDING": " 1 "})).DiagnosticRecording {
		t.Fatal("DIAGNOSTIC_RECORDING=1 must enable recording")
	}
	if LoadEnv(lookupFrom(map[string]string{"DIAGNOSTIC_RECORDING": "garbage"})).DiagnosticRecording {
		t.Fatal("invalid DIAGNOSTIC_RECORDING must stay off")
	}
}
