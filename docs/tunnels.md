# Networking, Private LAN & HTTPS Tunnel Options

Harmony MCP (`harmony-mcp`) supports **zero-cloud private networking** (direct Wi-Fi LAN HTTPS + mDNS or private Tailscale Serve) as well as public HTTPS tunnels when connecting cloud-hosted MCP clients such as Gemini Web/Mobile.

## Comparison

| Mode / Provider | Public Internet Exposure | Best For |
|---|---|---|
| **Direct Wi-Fi LAN (`--lan`)** | None (private LAN only) | Harmony Android (`@me`) on same Wi-Fi — auto-discovered via `_mcp._tcp` mDNS + TOFU SHA-256 TLS cert + 1-scan QR |
| **Tailscale Serve (`--tunnel tailscale-serve`)** | None (private WireGuard tailnet only) | Harmony Android (`@me`) away from home / over cellular, or headless `@server` dev boxes |
| **Tailscale Funnel (`--tunnel tailscale`)** | Public `*.ts.net` | Cloud MCP clients (Gemini web/mobile) needing a permanent public HTTPS URL |
| **ngrok (`--tunnel ngrok`)** | Public ngrok domain | Quick public HTTPS tunnel |
| **Cloudflare Tunnel (`--tunnel cloudflared`)** | Public `trycloudflare.com` / custom domain | Cloud MCP clients via HTTP/2 |
| **Custom reverse proxy (`--public-url`)** | Your proxy | Caddy / Nginx / WireGuard self-hosters |

## 1. Zero-Cloud Private LAN (`--lan`)

```powershell
.\bin\harmony-mcp.exe start --lan --tray
```

- Generates a persistent ECDSA P-256 self-signed TLS certificate in `%LOCALAPPDATA%\harmony-mcp\lan_tls.{crt,key}`.
- Advertises `_mcp._tcp.local.` over UDP multicast mDNS with TXT records (`v=1`, `path=/mcp`, `tls=1`, `fp=<sha256>`, `handle=pc`).
- Prints a terminal QR code (and serves `/api/qr.svg` on `/ui`) encoding `harmony-mcp://pair?url=...&pin=...&fp=...&handle=pc`.

## 2. Private Tailscale Serve (`--tunnel tailscale-serve`)

```powershell
.\bin\harmony-mcp.exe start --tunnel tailscale-serve --tray
```

Runs `tailscale serve --https=443 http://127.0.0.1:8765`, giving you a valid tailnet-only HTTPS certificate at `https://<hostname>.<tailnet>.ts.net/mcp` that is strictly unreachable from the public internet.

## 3. Public HTTPS Tunnels (for cloud Gemini App)

- **Tailscale Funnel:** `harmony-mcp start --tunnel tailscale --tray`
- **ngrok:** `harmony-mcp start --tunnel ngrok [--ngrok-domain your.ngrok-free.app]`
- **Cloudflare Tunnel:** `harmony-mcp start --tunnel cloudflared`
- **Custom reverse proxy:** `harmony-mcp start --public-url https://your-host.example`
