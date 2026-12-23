package netguard

import (
	"net"
	"testing"
)

func TestBlockedIPReservedAndMapped(t *testing.T) {
	blocked := []string{
		"0.0.0.0", "0.1.2.3", // this-network
		"127.0.0.1", "169.254.169.254", "10.0.0.1", "172.16.0.1", "192.168.0.1",
		"100.64.0.1", "198.18.0.1", "240.0.0.1", "255.255.255.255",
		"192.0.0.1", "192.0.2.1", "198.51.100.1", "203.0.113.1",
		"::1", "fe80::1", "fc00::1", "2001:db8::1",
		"::ffff:10.0.0.1", "::ffff:127.0.0.1", // IPv4-mapped
	}
	for _, s := range blocked {
		if !BlockedIP(net.ParseIP(s)) {
			t.Errorf("BlockedIP(%s) = false, want true", s)
		}
	}
	for _, s := range []string{"93.184.216.34", "8.8.8.8", "2606:4700:4700::1111"} {
		if BlockedIP(net.ParseIP(s)) {
			t.Errorf("BlockedIP(%s) = true, want false", s)
		}
	}
	if !BlockedIP(nil) {
		t.Error("BlockedIP(nil) = false, want true")
	}
}

func TestPrivateHost(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost": true, "app.localhost.": true, "nas.local": true, "db.internal": true,
		"127.0.0.1": true, "100.64.0.1": true, "::1": true, "8.8.8.8": false, "example.com": false,
	} {
		if got := PrivateHost(host); got != want {
			t.Errorf("PrivateHost(%q) = %v, want %v", host, got, want)
		}
	}
}
