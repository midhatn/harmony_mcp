package lan

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"net"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestIsAllowedHostFailClosedAndLAN(t *testing.T) {
	// Default (localhost-only) must reject LAN IPs, .local, .ts.net, and public domains.
	for _, host := range []string{"127.0.0.1", "localhost", "::1"} {
		if !IsAllowedHost(host, "", false, false) {
			t.Fatalf("expected loopback %q allowed by default", host)
		}
	}
	for _, host := range []string{"192.168.1.42", "10.0.0.5", "172.16.10.2", "100.64.1.2", "my-pc.local", "pc.tail.ts.net", "evil.example.com", "8.8.8.8"} {
		if IsAllowedHost(host, "", false, false) {
			t.Fatalf("expected %q REJECTED when LAN/tailnet disabled", host)
		}
	}

	// Explicit public URL host is allowed even when LAN is off.
	if !IsAllowedHost("demo.trycloudflare.com", "demo.trycloudflare.com", false, false) {
		t.Fatalf("expected explicit public host allowed")
	}

	// --lan alone allows RFC1918, IPv6 ULA, and .local, while rejecting carrier CGNAT 100.64/10, .ts.net, and public hosts.
	for _, host := range []string{"192.168.1.42", "10.20.30.40", "172.16.0.9", "172.31.255.1", "fd12::1", "workstation.local"} {
		if !IsAllowedHost(host, "", true, false) {
			t.Fatalf("expected %q allowed in LAN-only mode", host)
		}
	}
	for _, bad := range []string{"100.64.1.2", "100.100.10.5", "pc.tailnet.ts.net", "8.8.8.8", "172.32.0.1", "100.128.0.1", "evil.com", "evil.ts.net.attacker.com", "bad..local"} {
		if IsAllowedHost(bad, "", true, false) {
			t.Fatalf("expected %q REJECTED in LAN-only mode", bad)
		}
	}

	// Combined LAN + Tailnet mode permits both RFC1918/.local and 100.64/10 + *.ts.net.
	for _, host := range []string{"192.168.1.42", "100.100.10.5", "workstation.local", "pc.tailnet.ts.net"} {
		if !IsAllowedHost(host, "", true, true) {
			t.Fatalf("expected %q allowed in combined LAN+tailnet mode", host)
		}
	}

	// IsPrivateLANIP must exclude carrier CGNAT 100.64.0.0/10.
	if IsPrivateLANIP(net.ParseIP("100.64.1.2")) {
		t.Fatalf("expected IsPrivateLANIP to reject CGNAT 100.64.1.2")
	}
	if !IsPrivateLANIP(net.ParseIP("192.168.1.42")) || !IsPrivateLANIP(net.ParseIP("fd12::1")) {
		t.Fatalf("expected IsPrivateLANIP to accept RFC1918 and IPv6 ULA")
	}

	// --tunnel tailscale-serve allows *.ts.net and 100.64/10, while still rejecting LAN RFC1918 and public hosts.
	for _, host := range []string{"pc.tailnet.ts.net", "100.64.2.3"} {
		if !IsAllowedHost(host, "", false, true) {
			t.Fatalf("expected %q allowed in tailnet mode", host)
		}
	}
	for _, bad := range []string{"192.168.1.5", "my-pc.local", "evil.example.com"} {
		if IsAllowedHost(bad, "", false, true) {
			t.Fatalf("expected %q REJECTED in tailnet-only mode", bad)
		}
	}
}

func TestEnsureSelfSignedCertAndPersistence(t *testing.T) {
	dir := t.TempDir()
	cert1, fp1, err := EnsureSelfSignedCert(dir, []string{"demo.local"})
	if err != nil {
		t.Fatalf("EnsureSelfSignedCert first: %v", err)
	}
	if len(cert1.Certificate) == 0 || len(fp1) < 32 {
		t.Fatalf("unexpected cert/fingerprint: len=%d fp=%q", len(cert1.Certificate), fp1)
	}

	// Second call reuses persisted certificate with identical SHA-256 fingerprint.
	_, fp2, err := EnsureSelfSignedCert(dir, []string{"demo.local"})
	if err != nil {
		t.Fatalf("EnsureSelfSignedCert second: %v", err)
	}
	if fp1 != fp2 {
		t.Fatalf("expected persistent cert fingerprint %q == %q", fp1, fp2)
	}
}

func TestPairURIAndQRRendering(t *testing.T) {
	uri := BuildPairURI(PairURIParams{
		URL:         "https://192.168.1.42:8765",
		PIN:         "482-915",
		Fingerprint: "abc123XYZ",
		Handle:      "@pc",
	})
	if !strings.HasPrefix(uri, "harmony-mcp://pair?") {
		t.Fatalf("unexpected scheme in pair URI: %q", uri)
	}
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse pair URI: %v", err)
	}
	q := u.Query()
	if q.Get("url") != "https://192.168.1.42:8765" || q.Get("pin") != "482-915" || q.Get("fp") != "abc123XYZ" || q.Get("handle") != "pc" {
		t.Fatalf("unexpected query params: %v", q)
	}

	termQR, err := RenderTerminalQR(uri)
	if err != nil {
		t.Fatalf("RenderTerminalQR: %v", err)
	}
	if !strings.Contains(termQR, "█") || strings.Count(termQR, "\n") < 10 {
		t.Fatalf("terminal QR looks malformed:\n%s", termQR)
	}

	svgQR, err := RenderSVGQR(uri)
	if err != nil {
		t.Fatalf("RenderSVGQR: %v", err)
	}
	if !strings.HasPrefix(svgQR, "<svg ") || !strings.Contains(svgQR, "<path d=") {
		t.Fatalf("SVG QR looks malformed: %q", svgQR[:min(80, len(svgQR))])
	}
}

func TestMDNSPacketAndQueryMatching(t *testing.T) {
	opts := MDNSOptions{
		InstanceName: "harmony-dev",
		HostName:     "devbox",
		Port:         8765,
		IPs:          []net.IP{net.ParseIP("192.168.1.42")},
		TXT:          []string{"v=1", "path=/mcp", "tls=1", "fp=testfp", "handle=pc"},
	}

	pkt := BuildAnnouncementPacket(opts, 120)
	if len(pkt) < 40 {
		t.Fatalf("announcement packet too short: %d", len(pkt))
	}
	flags := binary.BigEndian.Uint16(pkt[2:4])
	ancount := binary.BigEndian.Uint16(pkt[6:8])
	if flags != 0x8400 || ancount != 5 {
		t.Fatalf("unexpected DNS header flags=0x%x ancount=%d", flags, ancount)
	}
	if !bytes.Contains(pkt, []byte("_mcp")) || !bytes.Contains(pkt, []byte("fp=testfp")) {
		t.Fatalf("expected _mcp and TXT record in mDNS packet")
	}

	// Build a standard PTR query for _mcp._tcp.local.
	var q bytes.Buffer
	_ = binary.Write(&q, binary.BigEndian, uint16(0))
	_ = binary.Write(&q, binary.BigEndian, uint16(0)) // query
	_ = binary.Write(&q, binary.BigEndian, uint16(1)) // 1 question
	_ = binary.Write(&q, binary.BigEndian, uint16(0))
	_ = binary.Write(&q, binary.BigEndian, uint16(0))
	_ = binary.Write(&q, binary.BigEndian, uint16(0))
	q.Write(encodeDNSName("_mcp._tcp.local."))
	_ = binary.Write(&q, binary.BigEndian, dnsTypePTR)
	_ = binary.Write(&q, binary.BigEndian, dnsClassIN)

	if !MatchesQuery(q.Bytes(), opts) {
		t.Fatalf("expected PTR query for _mcp._tcp.local. to match")
	}
	// Announcement response should NOT match as a query.
	if MatchesQuery(pkt, opts) {
		t.Fatalf("response packet should not match as query")
	}
}

func TestCertFingerprintHexAndPairURITOFU(t *testing.T) {
	// 1. Ephemeral in-memory ECDSA P-256 cert (dir == "").
	cert, fp, shaHex, err := EnsureSelfSignedCertWithHex("", []string{"harmony-test.local"})
	if err != nil {
		t.Fatalf("EnsureSelfSignedCertWithHex(ephemeral): %v", err)
	}
	if len(shaHex) != 64 {
		t.Fatalf("expected 64-char hex cert_sha256, got %q (len=%d)", shaHex, len(shaHex))
	}
	wantSum := sha256.Sum256(cert.Certificate[0])
	wantHex := hex.EncodeToString(wantSum[:])
	if shaHex != wantHex {
		t.Fatalf("shaHex mismatch: got %q want %q", shaHex, wantHex)
	}
	if gotHex := FingerprintToHex(fp); gotHex != wantHex {
		t.Fatalf("FingerprintToHex(fp) = %q, want %q", gotHex, wantHex)
	}

	// 2. Pairing URI embeds cert_sha256=<hex> both explicitly and via automatic derivation from fp.
	uriExplicit := BuildPairURI(PairURIParams{
		URL:         "https://192.168.1.42:8765",
		PIN:         "123-456",
		Fingerprint: fp,
		CertSHA256:  shaHex,
		Handle:      "pc",
	})
	u1, err := url.Parse(uriExplicit)
	if err != nil {
		t.Fatalf("parse uriExplicit: %v", err)
	}
	if u1.Query().Get("cert_sha256") != wantHex {
		t.Fatalf("expected cert_sha256=%q in pair URI, got %q", wantHex, u1.Query().Get("cert_sha256"))
	}

	uriDerived := BuildPairURI(PairURIParams{
		URL:         "https://192.168.1.42:8765",
		PIN:         "123-456",
		Fingerprint: fp,
		Handle:      "pc",
	})
	u2, _ := url.Parse(uriDerived)
	if u2.Query().Get("cert_sha256") != wantHex {
		t.Fatalf("expected auto-derived cert_sha256=%q, got %q", wantHex, u2.Query().Get("cert_sha256"))
	}

	// 3. End-to-end TLS handshake TOFU pin verification on loopback.
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, aErr := ln.Accept()
		if aErr != nil {
			return
		}
		defer conn.Close()
		if tc, ok := conn.(*tls.Conn); ok {
			_ = tc.Handshake()
		}
	}()

	clientConn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
		InsecureSkipVerify: true, // TOFU verification checks exact cert_sha256 below
		MinVersion:         tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("tls.Dial: %v", err)
	}
	defer clientConn.Close()
	peers := clientConn.ConnectionState().PeerCertificates
	if len(peers) == 0 {
		t.Fatalf("expected peer certificate from TLS server")
	}
	peerSum := sha256.Sum256(peers[0].Raw)
	peerHex := hex.EncodeToString(peerSum[:])
	if peerHex != u1.Query().Get("cert_sha256") {
		t.Fatalf("TOFU pin mismatch: peer=%q uri=%q", peerHex, u1.Query().Get("cert_sha256"))
	}
}

func TestEnsureSelfSignedCertRegeneratesOnExtraHostChangeAndMDNSUTF8(t *testing.T) {
	dir := t.TempDir()
	_, fp1, err := EnsureSelfSignedCert(dir, []string{"host-a.local"})
	if err != nil {
		t.Fatalf("first cert: %v", err)
	}
	_, fp2, err := EnsureSelfSignedCert(dir, []string{"host-a.local"})
	if err != nil || fp2 != fp1 {
		t.Fatalf("expected same cert reused for identical DNS SANs: fp1=%q fp2=%q err=%v", fp1, fp2, err)
	}
	// Adding a new extraHost DNS SAN must regenerate instead of silently reusing stale cert!
	_, fp3, err := EnsureSelfSignedCert(dir, []string{"host-a.local", "host-b.ts.net"})
	if err != nil {
		t.Fatalf("third cert: %v", err)
	}
	if fp3 == fp1 {
		t.Fatalf("expected certificate regeneration when extraHosts DNS SAN changed")
	}

	// mDNS label and TXT truncation must remain valid UTF-8 on multi-byte Arabic/CJK strings.
	longLabel := strings.Repeat("مرحبا", 20)
	dnsEnc := encodeDNSName(longLabel + ".local.")
	if lLen := int(dnsEnc[0]); lLen > 63 || !utf8.Valid(dnsEnc[1:1+lLen]) {
		t.Fatalf("encodeDNSName produced invalid UTF-8 label (len=%d)", lLen)
	}
	longTXT := "name=" + strings.Repeat("日本語テスト", 30)
	txtEnc := encodeTXTRecords([]string{longTXT})
	if tLen := int(txtEnc[0]); tLen > 255 || !utf8.Valid(txtEnc[1:1+tLen]) {
		t.Fatalf("encodeTXTRecords produced invalid UTF-8 TXT entry (len=%d)", tLen)
	}
}
