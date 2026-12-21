package lan

import (
	"fmt"
	"net/url"
	"strings"

	qrcode "github.com/skip2/go-qrcode"
)

// PairURIParams holds the fields encoded into a Harmony MCP QR pairing URI.
type PairURIParams struct {
	URL          string // primary HTTPS/HTTP endpoint (e.g. https://192.168.1.42:8765 or https://pc.tail.ts.net)
	PIN          string // 6-digit pairing PIN (e.g. 482-915)
	Fingerprint  string // optional base64url SHA-256 fingerprint of LAN self-signed TLS cert
	CertSHA256   string // optional 64-char lowercase hex SHA-256 cert digest for TOFU pinning
	Handle       string // Harmony device handle (e.g. pc, mac, server)
	TailscaleURL string // optional secondary Tailscale Serve HTTPS URL for off-LAN roaming
	Name         string // optional host display name
}

// BuildPairURI formats a compact harmony-mcp://pair URI for QR scanning by Harmony Android.
func BuildPairURI(p PairURIParams) string {
	var parts []string
	add := func(k, v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		parts = append(parts, k+"="+url.QueryEscape(v))
	}
	handle := strings.TrimPrefix(strings.TrimSpace(p.Handle), "@")
	if handle == "" {
		handle = "pc"
	}
	add("url", strings.TrimRight(p.URL, "/"))
	add("pin", p.PIN)
	add("fp", p.Fingerprint)
	certHex := strings.ToLower(strings.TrimSpace(p.CertSHA256))
	if certHex == "" && p.Fingerprint != "" {
		certHex = FingerprintToHex(p.Fingerprint)
	}
	add("cert_sha256", certHex)
	add("handle", handle)
	if p.TailscaleURL != "" && strings.TrimRight(p.TailscaleURL, "/") != strings.TrimRight(p.URL, "/") {
		add("ts", strings.TrimRight(p.TailscaleURL, "/"))
	}
	if p.Name != "" {
		add("name", p.Name)
	}
	return "harmony-mcp://pair?" + strings.Join(parts, "&")
}

// RenderTerminalQR renders payload as a compact UTF-8 half-block QR code suitable for terminals.
// Uses dark-on-light contrast (white background modules) so phone cameras scan reliably on dark terminals.
func RenderTerminalQR(payload string) (string, error) {
	q, err := qrcode.New(payload, qrcode.Medium)
	if err != nil {
		return "", fmt.Errorf("encode QR: %w", err)
	}
	q.DisableBorder = false
	bmp := q.Bitmap()
	if len(bmp) == 0 {
		return "", fmt.Errorf("empty QR bitmap")
	}

	var sb strings.Builder
	rows := len(bmp)
	cols := len(bmp[0])
	// Invert so light (false) renders solid white block and dark (true) renders terminal background.
	for y := 0; y < rows; y += 2 {
		sb.WriteString("  ")
		for x := 0; x < cols; x++ {
			topLight := !bmp[y][x]
			botLight := true
			if y+1 < rows {
				botLight = !bmp[y+1][x]
			}
			switch {
			case topLight && botLight:
				sb.WriteRune('█')
			case topLight && !botLight:
				sb.WriteRune('▀')
			case !topLight && botLight:
				sb.WriteRune('▄')
			default:
				sb.WriteRune(' ')
			}
		}
		sb.WriteByte('\n')
	}
	return sb.String(), nil
}

// RenderSVGQR renders payload as a crisp, self-contained inline SVG QR code for the /ui dashboard.
func RenderSVGQR(payload string) (string, error) {
	q, err := qrcode.New(payload, qrcode.Medium)
	if err != nil {
		return "", fmt.Errorf("encode QR SVG: %w", err)
	}
	q.DisableBorder = false
	bmp := q.Bitmap()
	size := len(bmp)
	if size == 0 {
		return "", fmt.Errorf("empty QR bitmap")
	}

	var path strings.Builder
	for y := 0; y < size; y++ {
		for x := 0; x < len(bmp[y]); x++ {
			if bmp[y][x] {
				fmt.Fprintf(&path, "M%d,%dh1v1h-1z", x, y)
			}
		}
	}
	return fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="180" height="180" shape-rendering="crispEdges"><rect width="100%%" height="100%%" fill="#ffffff"/><path d="%s" fill="#111111"/></svg>`,
		size, size, path.String(),
	), nil
}
