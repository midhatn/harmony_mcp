<div align="center">

<img src="docs/assets/icon.svg" width="72" height="72" alt="Harmony MCP icon" />

# Harmony MCP (`harmony-mcp`)

Zero-cloud computer-use server and universal `stdio` MCP Hub for **`@pc`**, **`@mac`**, and **`@server`** — connecting privately over Wi-Fi LAN or Tailscale to **Harmony Android (`@me`)** or any MCP client (**Gemini, Claude, Cursor, Antigravity**).

[![Go 1.27+](https://img.shields.io/badge/go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![CI](https://github.com/midhatn/harmony_mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/midhatn/harmony_mcp/actions/workflows/ci.yml)
[![Zero CGo](https://img.shields.io/badge/CGo-0%20(pure%20Go)-16a34a)](#build-from-source)

</div>

`harmony-mcp` is a single pure-Go (`CGO_ENABLED=0`) binary derived from MIT-licensed [`Waddah0-0/gemini-pc-mcp`](https://github.com/Waddah0-0/gemini-pc-mcp) (see [NOTICE](NOTICE)). No Python, no Node.js, no Docker, and no third-party cloud relay required.

## What makes Harmony MCP different

1. **Zero-Cloud Private LAN (`--lan`) & Tailscale Serve (`--tunnel tailscale-serve`):**
   - **Direct Wi-Fi LAN HTTPS:** Automatically generates a persistent ECDSA P-256 self-signed certificate with a SHA-256 TOFU fingerprint (`fp`), announces **`_mcp._tcp.local.`** via pure-Go mDNS, and renders a 1-scan **terminal QR code + `/ui` SVG QR** (`harmony-mcp://pair?url=...&pin=...&fp=...&handle=pc`).
   - **Private Tailnet HTTPS:** `--tunnel tailscale-serve` exposes `https://<host>.<tailnet>.ts.net/mcp` strictly inside your WireGuard tailnet with zero public internet Funnel exposure.
   - **One-Tap Direct Pairing (`POST /oauth/pair`):** Exchanges a single-use 6-digit Pairing PIN directly for OAuth 2.1 access & rotating refresh tokens (no mobile browser redirect required), while keeping full RFC 9728 / 8414 / 7591 / 8707 / PKCE S256 OAuth 2.1 for Gemini, Claude, and web clients.
   - **Fail-Closed Host Allowlist:** Loopback-only (`127.0.0.1`, `localhost`, `::1`) by default; permits RFC 1918 LAN IPs, Tailscale CGNAT (`100.64/10`), `*.local`, and `*.ts.net` only when `--lan` or `--tunnel tailscale-serve` is explicitly enabled.

2. **Mobile-VLM Screen Perception (`Q4V1` 64–128 Visual Tokens + `Waraqa` OCR):**
   - **`target_tokens` & 32px alignment:** `screen_capture(target_tokens=112)` produces exact 32px-aligned `448×256` frames (`112` visual tokens at 32×32 px/token) instead of `1280×720` (~920 tokens).
   - **Post-Downscale Set-of-Mark (`som: true`):** Downscales first, then renders razor-sharp 5×7 bitmap numbered badges (`[1]..[N]`) and caches `som_id -> UIElement` for direct `ui_click(som_id)` and `gui_batch(type="som_click")` dispatch with zero coordinate guessing.
   - **64-bit dHash Frame Dedup (`skip_if_unchanged: true`):** Returns `{"unchanged": true}` with **0 image bytes** when the screen has not changed.
   - **1:1 Native ROI Zoom (`zoom_som_id` / `quadrant`):** Captures padded 1:1 native-resolution crops around any SoM element for dense error logs or Arabic `Waraqa` OCR.
   - **Compact UIA (`ui_inspect(format="compact")`):** ~4× fewer tokens with `StructuredContent` omitted to eliminate JSON duplication.

3. **Live Streaming Progress, Win32 Job Objects & Bidirectional Control Sync:**
   - Propagates MCP `progressToken` through the tool registry so `shell_exec`, `gui_batch`, `batch`/`batch_read`, and `fs_search` stream real-time `notifications/progress` (powering Android 16 `Notification.ProgressStyle` Live Updates).
   - Wraps `shell_exec` and interactive shell sessions in **Win32 Job Objects (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`)** on Windows (and process groups on Unix) so cancellation cleanly terminates the entire build process tree.
   - Adds Bearer-authenticated **`GET /api/v1/events` SSE** (pushing tray pause/resume, active jobs, and activity events in real time) and **`POST /api/v1/control`** (`cancel_all`, `pause`, `resume`), plus dynamic authenticated `client_name` branding on the glowing screen overlay pill (`Harmony · ...`).

4. **Embedded Universal `stdio` MCP Hub:**
   - Configure arbitrary local PC `stdio` MCP servers (Git, Playwright, Chrome DevTools, Obsidian, Blender, SQLite, etc.) via `hub.servers` / `hub_servers` in `config.yaml` or standard `mcpServers` JSON via `--hub-config`.
   - Lazy subprocess spawning, automatic idle timeout reaping, full policy profile (`readonly`/`balanced`/`full`) + `audit.jsonl` enforcement.
   - Dual exposure: per-server HTTP routes **`/mcp/s/{name}`** AND a compact **3-tool meta-router** (`hub_list_servers`, `hub_search_tools`, `hub_call` — ~250 prompt tokens total) on `/mcp` so mobile LLMs reach every local MCP server without context bloat.

5. **Cross-Platform `--headless` Mode (`@server` / `@mac`):**
   - Native Linux `/proc` process & memory telemetry (`ListProcesses`, `/proc/meminfo`, `/proc/uptime`).
   - `--headless` (auto-detected on Linux when `DISPLAY` & `WAYLAND_DISPLAY` are empty) cleanly hides desktop GUI/window tools and disables overlay & tray while exposing shell, interactive terminals, filesystem, processes, system info, and the embedded `stdio` MCP Hub.

---

## Quickstart

### 1. Build from source

Requires Go 1.27+ (zero CGo):

```powershell
git clone https://github.com/midhatn/harmony_mcp.git
cd harmony_mcp
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags="-s -w" -o bin\harmony-mcp.exe .\cmd\harmony-mcp
```

Linux / macOS:

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/harmony-mcp ./cmd/harmony-mcp
```

### 2. Zero-Cloud Private Wi-Fi LAN (`@pc` / `@mac`)

```powershell
.\bin\harmony-mcp.exe start --lan --tray
```

Scan the printed terminal QR code (or open `https://127.0.0.1:8765/ui` for the SVG QR) in **Harmony Android (`@me`)** to pin the LAN certificate fingerprint and pair in one tap.

### 3. Private Tailscale Serve (zero public exposure)

```powershell
.\bin\harmony-mcp.exe start --tunnel tailscale-serve --tray
```

### 4. Headless Linux / WSL2 / macOS Dev Server (`@server`)

```bash
./bin/harmony-mcp start --headless --tunnel tailscale-serve --handle server
```

### 5. Attach your existing local `stdio` MCP servers (Hub Mode)

```powershell
.\bin\harmony-mcp.exe start --lan --hub-config "$env:APPDATA\Claude\claude_desktop_config.json"
```

### 6. Local Stdio Clients (Gemini CLI, Claude Desktop, Cursor, Antigravity)

```json
{
  "mcpServers": {
    "harmony-pc": {
      "command": "C:\\path\\to\\harmony-mcp.exe",
      "args": ["start", "--transport", "stdio"]
    }
  }
}
```

---

## CLI reference

```text
harmony-mcp start    Run the MCP server (--lan, --tunnel, --handle, --headless, --hub-config, --transport, --profile, --tray, --stateful)
harmony-mcp init     Generate default config.yaml
harmony-mcp doctor   Check OS, DPI, shell, tunnels, LAN IP, config, and OAuth store
harmony-mcp revoke   Revoke all paired OAuth clients and active tokens
harmony-mcp version  Print version and build platform
```

## Tools & endpoints

| Category | Tools / Endpoints | Highlights |
|---|---|---|
| Screen & Vision | `screen_info`, `screen_capture`, `ui_inspect`, `ui_click` | `target_tokens` (32px-aligned), post-downscale SoM `[1]..[N]`, dHash `skip_if_unchanged`, 1:1 `zoom_som_id`, compact UIA |
| Input & Batch | `mouse_action`, `keyboard_action`, `gui_batch`, `batch_read`, `batch` | `som_click`, live `notifications/progress`, turn collapsing |
| Shell & Processes | `shell_exec`, `shell_session_start`, `shell_session_send`, `shell_session_close`, `process_list`, `process_kill` | Live progress tail, Win32 Job Object / Unix PGID kill-tree, Linux `/proc` support |
| Filesystem | `fs_read`, `fs_write`, `fs_edit`, `fs_list`, `fs_search`, `fs_manage` | Line ranges, native image viewing, Recycle Bin deletes, search progress |
| Embedded MCP Hub | `hub_list_servers`, `hub_search_tools`, `hub_call` + `/mcp/s/{name}` | Lazy spawn, idle reaping, policy + `audit.jsonl`, compact ~250-token meta-router |
| System & Control | `system_info`, `clipboard_*`, `notify`, `media_control`, `system_power` + `POST /oauth/pair`, `GET /api/v1/events`, `POST /api/v1/control` | Single-use QR PIN pairing, live SSE tray sync, remote `cancel_all` / `pause` / `resume` |

Read-only MCP resources: `host://system/summary`, `host://windows/open`, `host://clipboard/text` (desktop mode).

## Security & Attribution

- Full threat model and hardening guide: [docs/security.md](docs/security.md)
- Tunnel & private networking options: [docs/tunnels.md](docs/tunnels.md)
- Local stdio client configuration: [docs/local-clients.md](docs/local-clients.md)
- Gemini App OAuth 2.1 setup: [docs/gemini-app-setup.md](docs/gemini-app-setup.md)
- Upstream credit & modifications: [NOTICE](NOTICE) · License: [MIT](LICENSE)
