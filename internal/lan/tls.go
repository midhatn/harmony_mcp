package lan

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	_, cidr10, _      = net.ParseCIDR("10.0.0.0/8")
	_, cidr172, _     = net.ParseCIDR("172.16.0.0/12")
	_, cidr192, _     = net.ParseCIDR("192.168.0.0/16")
	_, cidrCGNAT, _   = net.ParseCIDR("100.64.0.0/10")
	_, cidrULA, _     = net.ParseCIDR("fc00::/7")
	_, cidrLinkLoc, _ = net.ParseCIDR("169.254.0.0/16")
)

// IsPrivateLANIP reports whether ip is loopback, RFC1918 private LAN, or IPv6 ULA.
// It intentionally excludes carrier CGNAT (100.64.0.0/10); use IsTailnetIP when Tailscale is enabled.
func IsPrivateLANIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		return cidr10.Contains(v4) || cidr172.Contains(v4) || cidr192.Contains(v4)
	}
	return cidrULA.Contains(ip)
}

// IsPrivateOrTailnetIP reports whether ip is loopback, RFC1918 private, Tailscale CGNAT (100.64/10), or IPv6 ULA.
func IsPrivateOrTailnetIP(ip net.IP) bool {
	return IsPrivateLANIP(ip) || IsTailnetIP(ip)
}

// IsTailnetIP reports whether ip is in the Tailscale CGNAT range (100.64.0.0/10).
func IsTailnetIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		return cidrCGNAT.Contains(v4)
	}
	return false
}

// IsAllowedHost checks whether host (hostname or IP without port) is permitted under
// loopback, explicit publicHost, private LAN (--lan), or Tailscale tailnet (--tunnel tailscale-serve) rules.
func IsAllowedHost(host, publicHost string, allowLAN, allowTailnet bool) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if h == "" {
		return false
	}
	if h == "127.0.0.1" || h == "localhost" || h == "::1" {
		return true
	}
	if publicHost != "" && strings.EqualFold(h, strings.Trim(strings.TrimSpace(publicHost), "[]")) {
		return true
	}
	if !allowLAN && !allowTailnet {
		return false
	}
	if ip := net.ParseIP(h); ip != nil {
		if allowLAN && IsPrivateLANIP(ip) {
			return true
		}
		if allowTailnet && IsTailnetIP(ip) {
			return true
		}
		return false
	}
	if !isValidDNSName(h) {
		return false
	}
	if allowLAN && strings.HasSuffix(h, ".local") {
		return true
	}
	if allowTailnet && strings.HasSuffix(h, ".ts.net") {
		return true
	}
	return false
}

func isValidDNSName(name string) bool {
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	if len(labels) < 2 {
		return false
	}
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > 63 {
			return false
		}
		if lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return false
		}
		for i := 0; i < len(lbl); i++ {
			c := lbl[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	return true
}

// PrivateLANIPs returns all active non-loopback RFC1918 LAN IPv4 addresses
// (excluding carrier CGNAT 100.64.0.0/10 so ISP CGNAT interfaces are not embedded in LAN TLS SANs or mDNS).
func PrivateLANIPs() []net.IP {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []net.IP
	seen := map[string]bool{}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || cidrLinkLoc.Contains(v4) {
				continue
			}
			if !IsPrivateLANIP(v4) {
				continue
			}
			s := v4.String()
			if !seen[s] {
				seen[s] = true
				out = append(out, v4)
			}
		}
	}
	return out
}

// PrimaryLANIP picks the best local private LAN IPv4 address for QR pairing and mDNS.
func PrimaryLANIP() string {
	ips := PrivateLANIPs()
	if len(ips) == 0 {
		return "127.0.0.1"
	}
	bestScore := -1
	best := ips[0]
	for _, ip := range ips {
		score := 1
		switch {
		case cidr192.Contains(ip):
			score = 4
		case cidr10.Contains(ip):
			score = 3
		case cidr172.Contains(ip):
			score = 2
		case cidrCGNAT.Contains(ip):
			score = 1
		}
		if score > bestScore {
			bestScore = score
			best = ip
		}
	}
	return best.String()
}

// CertFingerprint returns the base64url (no padding) SHA-256 digest of the leaf DER certificate.
func CertFingerprint(cert tls.Certificate) (string, error) {
	if len(cert.Certificate) == 0 {
		return "", fmt.Errorf("certificate has no DER bytes")
	}
	sum := sha256.Sum256(cert.Certificate[0])
	return base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

// CertFingerprintHex returns the lowercase 64-char hex SHA-256 digest of the leaf DER certificate
// for Android TOFU pinning (`cert_sha256=<hex>`).
func CertFingerprintHex(cert tls.Certificate) (string, error) {
	if len(cert.Certificate) == 0 {
		return "", fmt.Errorf("certificate has no DER bytes")
	}
	sum := sha256.Sum256(cert.Certificate[0])
	return hex.EncodeToString(sum[:]), nil
}

// FingerprintToHex converts a 64-char hex or 43-char base64url SHA-256 digest into lowercase hex.
// Returns "" if fp is not a valid 32-byte SHA-256 digest.
func FingerprintToHex(fp string) string {
	s := strings.TrimSpace(fp)
	if len(s) == 64 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == sha256.Size {
			return hex.EncodeToString(b)
		}
	}
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil && len(b) == sha256.Size {
		return hex.EncodeToString(b)
	}
	return ""
}

// EnsureSelfSignedCertWithHex loads or generates an ECDSA P-256 self-signed TLS certificate
// (ephemeral in-memory when dir == "", persisted to dir otherwise) and returns both its
// base64url fingerprint and lowercase hex SHA-256 digest.
func EnsureSelfSignedCertWithHex(dir string, extraHosts []string) (tls.Certificate, string, string, error) {
	cert, fp, err := EnsureSelfSignedCert(dir, extraHosts)
	if err != nil {
		return tls.Certificate{}, "", "", err
	}
	hexFP, err := CertFingerprintHex(cert)
	if err != nil {
		return tls.Certificate{}, "", "", err
	}
	return cert, fp, hexFP, nil
}

// EnsureSelfSignedCert loads a valid persisted ECDSA P-256 LAN TLS certificate from dir
// (or generates a new one covering current LAN IPs, localhost, and <hostname>.local).
// If dir is empty, the certificate is generated in memory only (useful for tests).
func EnsureSelfSignedCert(dir string, extraHosts []string) (tls.Certificate, string, error) {
	lanIPs := collectCertIPs()
	dnsNames := collectCertDNSNames(extraHosts)

	var certPath, keyPath string
	if dir != "" {
		certPath = filepath.Join(dir, "lan_tls.crt")
		keyPath = filepath.Join(dir, "lan_tls.key")
		if cert, ok := tryLoadValidCert(certPath, keyPath, lanIPs, dnsNames); ok {
			fp, err := CertFingerprint(cert)
			if err == nil {
				return cert, fp, nil
			}
		}
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("generate ECDSA key: %w", err)
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("generate cert serial: %w", err)
	}

	host, _ := os.Hostname()
	if host == "" {
		host = "harmony-mcp"
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "harmony-mcp (" + host + ")",
			Organization: []string{"Harmony MCP Local LAN"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IPAddresses:           lanIPs,
		DNSNames:              dnsNames,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("create self-signed cert: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("marshal EC key: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return tls.Certificate{}, "", fmt.Errorf("create cert dir: %w", err)
		}
		if err := atomicWritePEM(certPath, certPEM, 0o600); err != nil {
			return tls.Certificate{}, "", fmt.Errorf("write cert: %w", err)
		}
		if err := atomicWritePEM(keyPath, keyPEM, 0o600); err != nil {
			return tls.Certificate{}, "", fmt.Errorf("write key: %w", err)
		}
	}

	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("parse keypair: %w", err)
	}
	fp, err := CertFingerprint(tlsCert)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return tlsCert, fp, nil
}

func collectCertIPs() []net.IP {
	ips := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	ips = append(ips, PrivateLANIPs()...)
	return ips
}

func collectCertDNSNames(extra []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	add("localhost")
	if h, err := os.Hostname(); err == nil && h != "" {
		clean := strings.Split(h, ".")[0]
		add(h)
		add(clean + ".local")
	}
	for _, e := range extra {
		add(e)
	}
	return out
}

func atomicWritePEM(targetPath string, data []byte, perm os.FileMode) error {
	tmpFile, err := os.CreateTemp(filepath.Dir(targetPath), ".lan_tls-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmpFile.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmpFile.Chmod(perm); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		cleanup()
		return err
	}
	return nil
}

func tryLoadValidCert(certPath, keyPath string, requiredIPs []net.IP, requiredDNS []string) (tls.Certificate, bool) {
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil || len(cert.Certificate) == 0 {
		return tls.Certificate{}, false
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return tls.Certificate{}, false
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || now.Add(7*24*time.Hour).After(leaf.NotAfter) {
		return tls.Certificate{}, false
	}
	haveIP := map[string]bool{}
	for _, ip := range leaf.IPAddresses {
		haveIP[ip.String()] = true
	}
	for _, req := range requiredIPs {
		if !haveIP[req.String()] {
			return tls.Certificate{}, false
		}
	}
	haveDNS := map[string]bool{}
	for _, dns := range leaf.DNSNames {
		haveDNS[strings.ToLower(dns)] = true
	}
	for _, req := range requiredDNS {
		if !haveDNS[strings.ToLower(req)] {
			return tls.Certificate{}, false
		}
	}
	return cert, true
}
