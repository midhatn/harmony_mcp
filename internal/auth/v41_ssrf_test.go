// SPDX-License-Identifier: MIT

package auth

import (
	"net"
	"testing"
)

func TestCIMDSSRFBlocksTrailingDotFQDNsAndNAT64IPv6(t *testing.T) {
	blockedHosts := []string{
		"localhost",
		"localhost.",
		"LOCALHOST..",
		"sub.localhost.",
		"printer.local.",
		"metadata.google.internal.",
		"127.0.0.1",
		"169.254.169.254",
		"[::1]",
		"[64:ff9b::169.254.169.254]",
		"[64:ff9b:1::127.0.0.1]",
		"[2001:db8::1]",
	}
	for _, host := range blockedHosts {
		if err := validateCIMDHost(host); err == nil {
			t.Fatalf("expected validateCIMDHost(%q) to reject SSRF host, but got nil", host)
		}
	}

	if err := validateCIMDHost("example.com"); err != nil {
		t.Fatalf("expected public host example.com to be allowed, got %v", err)
	}

	blockedIPs := []string{
		"127.0.0.1",
		"169.254.169.254",
		"100.64.0.1",
		"64:ff9b::169.254.169.254",
		"64:ff9b:1::127.0.0.1",
		"2001:db8::42",
		"100::1",
	}
	for _, raw := range blockedIPs {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("bad test IP %q", raw)
		}
		if isPublicSafeIP(ip) {
			t.Fatalf("expected isPublicSafeIP(%q) == false", raw)
		}
	}
	if !isPublicSafeIP(net.ParseIP("93.184.216.34")) {
		t.Fatalf("expected public IPv4 93.184.216.34 to be allowed")
	}
}
