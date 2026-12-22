# Networking, Private LAN TLS & HTTPS Tunnel Options

Harmony MCP (`harmony-mcp`) supports **zero-cloud private networking** (direct Wi-Fi LAN HTTPS with TOFU `cert_sha256` pinning + mDNS or private Tailscale Serve) as well as public HTTPS tunnels when connecting cloud-hosted OAuth 2.1 MCP clients.

## Comparison

| Mode / Provider | Public Internet Exposure | Best For |
| --- | --- | --- |
| **Direct Wi-Fi LAN (`--lan`)** | None (private LAN only) | Harmony Android (`@me`) on same Wi-Fi — auto-discovered via `_mcp._tcp` mDNS + TOFU `cert_sha256` TLS cert + 1-scan QR |
| **LAN TLS Only (`--tls` / `--tls-ephemeral`)** | None (private LAN only) | Self-signed ECDSA P-256 HTTPS + `cert_sha256=<hex>` TOFU QR pairing without mDNS broadcast (or ephemeral in-memory cert) |
| **Tailscale Serve (`--tunnel tailscale-serve`)** | None (private WireGuard tailnet only) | Harmony Android (`@me`) away from home / over cellular, or headless `@server` dev boxes |
| **Tailscale Funnel (`--tunnel tailscale`)** | Public `*.ts.net` | Cloud OAuth 2.1 MCP clients needing a permanent public HTTPS URL |
| **ngrok (`--tunnel ngrok`)** | Public ngrok domain | Quick public HTTPS tunnel |
| **Cloudflare Tunnel (`--tunnel cloudflared`)** | Public `trycloudflare.com` / custom domain | Cloud MCP clients via HTTP/2 |
| **Custom reverse proxy (`--public-url`)** | Your proxy | Caddy / Nginx / WireGuard self-hosters |

## 1. Zero-Cloud Private LAN (`--lan`, `--tls`, `--tls-ephemeral`)

```powershell
# Full private LAN HTTPS + _mcp._tcp.local. mDNS + 1-scan QR pairing:
.\bin\harmony-mcp.exe start --lan --tray

# Self-signed ECDSA P-256 HTTPS + cert_sha256 QR pairing without mDNS (or env HARMONY_MCP_TLS=1):
.\bin\harmony-mcp.exe start --tls --tray

# Ephemeral in-memory TLS cert (never writes lan_tls.{crt,key} to disk):
.\bin\harmony-mcp.exe start --lan --tls-ephemeral --tray
```

- By default, `--lan` or `--tls` generates and persists an ECDSA P-256 self-signed TLS certificate in `%LOCALAPPDATA%\harmony-mcp\lan_tls.{crt,key}` (or `~/.config/harmony-mcp/lan_tls.{crt,key}` on Linux/macOS). Adding `--tls-ephemeral` (or `server.tls_ephemeral: true` in `config.yaml`) keeps the certificate strictly in memory for the lifetime of the process.
- With `--lan`, advertises `_mcp._tcp.local.` over UDP multicast mDNS with TXT records (`v=1`, `name=<host>`, `handle=pc`, `path=/mcp`, `tls=1`, `fp=<b64url_sha256>`, `cert_sha256=<64_hex_sha256>`, and optional `ts=https://<host>.<tailnet>.ts.net/mcp`).
- Prints a terminal QR code (and serves `/api/qr.svg` on `/ui`) encoding `harmony-mcp://pair?url=...&pin=...&fp=<b64url>&cert_sha256=<64_hex>&handle=pc` so Harmony Android pins the exact host certificate via TOFU without any third-party CA.

## 2. Private Tailscale Serve (`--tunnel tailscale-serve`)

```powershell
.\bin\harmony-mcp.exe start --tunnel tailscale-serve --tray
```

Runs `tailscale serve --https=443 http://127.0.0.1:8765`, giving you a valid tailnet-only HTTPS certificate at `https://<hostname>.<tailnet>.ts.net/mcp` that is strictly unreachable from the public internet.

## 3. Public HTTPS Tunnels (for Cloud OAuth 2.1 Clients)

- **Tailscale Funnel:** `harmony-mcp start --tunnel tailscale --tray`
- **ngrok:** `harmony-mcp start --tunnel ngrok [--ngrok-domain your.ngrok-free.app]`
- **Cloudflare Tunnel:** `harmony-mcp start --tunnel cloudflared`
- **Custom reverse proxy:** `harmony-mcp start --public-url https://your-host.example`
