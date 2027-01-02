<div align="center">

<img src="docs/assets/icon.svg" width="72" height="72" alt="Harmony MCP icon" />

# Harmony MCP (`harmony-mcp`)

Zero-cloud computer-use server and universal `stdio` MCP Hub for **`@pc`**, **`@mac`**, and **`@server`** — connecting privately over Wi-Fi LAN or Tailscale to **Harmony Android** or any MCP client (**Claude, Gemini, Cursor, Antigravity**).

[![Go 1.27+](https://img.shields.io/badge/go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Release v1.2.2](https://img.shields.io/badge/release-v1.2.2-2563eb)](https://github.com/midhatn/harmony_mcp/releases/tag/v1.2.2)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![CI](https://github.com/midhatn/harmony_mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/midhatn/harmony_mcp/actions/workflows/ci.yml)
[![Zero CGo](https://img.shields.io/badge/CGo-0%20%28pure%20Go%29-16a34a)](#1-build-from-source)

</div>

`harmony-mcp` (`v1.2.2`) is a single pure-Go (`CGO_ENABLED=0`) binary derived from MIT-licensed [`Waddah0-0/gemini-pc-mcp`](https://github.com/Waddah0-0/gemini-pc-mcp) (see [NOTICE](NOTICE)). No Python, no Node.js, no Docker, and no third-party cloud relay required.

## Harmony 4-Repo Ecosystem (Source of Truth)

| Repository / Hub | Role | Release | License |
| --- | --- | :---: | --- |
| [`midhatn/harmony-hexagon-v81`](https://github.com/midhatn/harmony-hexagon-v81) | Bare-metal Hexagon `v85`/`v81`/`v79` HVX/HMX & ARM64/Adreno C11 5-pillar runtime (`q4-npu`, Image, OCR, Voice, Audio-Visual Video) | [`v5.0.0`](https://github.com/midhatn/harmony-hexagon-v81/releases/tag/v5.0.0) | Apache-2.0 |
| [`midhatn/harmony-android`](https://github.com/midhatn/harmony-android) | **Harmony: Offline Private AI** Android app (Google Play + GitHub Sideload — `Qwen4-35B` NPU, Tilawa Quran Hifz, Play-safe Browser Agent, Voice/AV/OCR/FLUX.2 & `@me` MCP) | [`v5.0.0`](https://github.com/midhatn/harmony-android/releases/tag/v5.0.0) | Apache-2.0 |
| [`MidhatN/Harmony-v5`](https://huggingface.co/MidhatN/Harmony-v5) | 3-Option `.q4*` model hub (`core/`, `voice/`, `image/`), `manifest.json`, `harmony_v5_core_pack.json` & `manifests/SHA256SUMS.json` (Hugging Face Hub; read-only legacy v4 at [`MidhatN/Harmony-v4`](https://huggingface.co/MidhatN/Harmony-v4)) | `v5.0.0` | Apache-2.0 / MIT / BSD-2-Clause / BSD-3-Clause / CC BY 3.0 / SIL OFL 1.1 |
| [`midhatn/harmony_mcp`](https://github.com/midhatn/harmony_mcp) *(this repo)* | Zero-cloud pure-Go computer-use server & universal `stdio` MCP Hub (`@pc` / `@mac` / `@server`) | [`v1.2.2`](https://github.com/midhatn/harmony_mcp/releases/tag/v1.2.2) | MIT |

## What makes Harmony MCP different

1. **Zero-Cloud Private LAN (`--lan` / `--tls`) & Tailscale Serve (`--tunnel tailscale-serve`):**
   - **Direct Wi-Fi LAN HTTPS with TOFU Pinning:** `--lan` or `--tls` (env: `HARMONY_MCP_TLS=1`) generates a persistent ECDSA P-256 self-signed TLS certificate (`lan_tls.{crt,key}`), or an in-memory ephemeral certificate with `--tls-ephemeral`. Both the base64url fingerprint (`fp`) and lowercase 64-hex SHA-256 digest (`cert_sha256`) are embedded in **`_mcp._tcp.local.`** mDNS TXT records and the 1-scan **terminal QR code + `/ui` SVG QR** (`harmony-mcp://pair?url=...&pin=...&fp=...&cert_sha256=<hex>&handle=pc`) for Android TOFU verification.
   - **Private Tailnet HTTPS:** `--tunnel tailscale-serve` exposes `https://<host>.<tailnet>.ts.net/mcp` strictly inside your WireGuard tailnet with zero public internet Funnel exposure.
   - **One-Tap Direct Pairing (`POST /oauth/pair`):** Exchanges a single-use 6-digit Pairing PIN directly for OAuth 2.1 access & rotating refresh tokens (no mobile browser redirect required), while keeping full RFC 9728 / 8414 / 7591 / 8707 / 9207 / PKCE S256 OAuth 2.1 for cloud MCP clients.
   - **Fail-Closed Host Allowlist:** Loopback-only (`127.0.0.1`, `localhost`, `::1`) by default; `--lan` / `--tls` permits RFC 1918 LAN IPs, IPv6 ULA, and `*.local` (excluding carrier CGNAT `100.64/10`), while Tailscale CGNAT (`100.64/10`) and `*.ts.net` are enabled only when Tailscale is active or `--tunnel tailscale-serve` is configured.

2. **Mobile-VLM Screen Perception (`Q4V1` 64–128 Visual Tokens, Pure-Go VP8L WebP & `Waraqa` OCR):**
   - **Pure-Go RFC 9649 VP8L Lossless WebP (`format=webp|png|jpeg`):** `screen_capture` supports zero-CGo lossless WebP encoding (`internal/imgenc`, with automatic PNG fallback), PNG, and JPEG (default `jpeg` on direct `screen_capture`; default `webp` in the guided `inspect_screen` prompt).
   - **`target_tokens` & 32px alignment:** `screen_capture(target_tokens=112)` produces exact 32px-aligned `448×256` frames (`112` visual tokens at 32×32 px/token) instead of `1280×720` (~920 tokens).
   - **Post-Downscale Set-of-Mark (`som: true`):** Downscales first, then renders razor-sharp 5×7 bitmap numbered badges (`[1]..[N]`) and caches `som_id -> UIElement` for direct `ui_click(som_id)` and `gui_batch(type="som_click")` dispatch with zero coordinate guessing.
   - **64-bit dHash Frame Dedup (`skip_if_unchanged: true`):** Returns `{"unchanged": true}` with **0 image bytes** when the screen has not changed.
   - **1:1 Native ROI Zoom (`zoom_som_id` / `quadrant`):** Captures padded 1:1 native-resolution crops around any SoM element for dense error logs or Arabic `Waraqa` OCR.
   - **Compact UIA (`ui_inspect(format="compact")`):** ~4× fewer tokens with `StructuredContent` omitted to eliminate JSON duplication.

3. **MCP `2026-07-28` Primitives & Indirect Prompt-Injection Sanitization:**
   - **Read-Only Resources:** `harmony://system/info`, `harmony://clipboard`, and `harmony://windows` (plus legacy aliases `host://system/summary`, `host://clipboard/text`, `host://windows/open`).
   - **Guided Prompts:** `inspect_screen` (`goal`, `target_tokens`, `format` default `webp`) and `summarize_workspace` (`path`).
   - **Cancellable Long-Running Tasks:** `tasks/get`, `tasks/cancel`, and `tasks/list` (advertised under `capabilities.experimental.tasks`), paired with live `notifications/progress` streaming and Win32 Job Objects (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`) / Unix process groups for full process-tree termination.
   - **Invisible-Character & Prompt-Breakout Sanitizer (`internal/sanitize`):** Strips Unicode `Cf` format controls (bidi overrides, zero-width joiners, Plane-14 Unicode Tag characters `U+E0000..U+E007F`, preserving `U+06DD` End-of-Ayah) and `Cc` control characters, and defuses ChatML/tool-call breakout delimiters from clipboard reads, window titles, and UI labels before returning them to an LLM.

4. **Cross-Platform Desktop Drivers & `--headless` Mode (`@pc` / `@mac` / `@server`):**
   - **Windows (`@pc`):** Native Win32/UIA GUI automation, DPAPI encrypted token store, Win32 Job Objects, system tray (`--tray`), and glowing click-through screen overlay.
   - **Linux X11 / Wayland (`@pc` / `@server`):** Pure-Go zero-CGo drivers (strict argv execution, zero shell interpolation) for screen capture, clipboard, windows, and input alongside native `/proc` telemetry. Automatically enables `--headless` when `DISPLAY` and `WAYLAND_DISPLAY` are empty.
   - **macOS (`@mac`):** Pure-Go zero-CGo drivers using `screencapture`, `pbcopy`/`pbpaste`, and `osascript` (JXA) with strict argv arrays.

5. **Embedded Universal `stdio` MCP Hub & Bidirectional Control Sync:**
   - Configure arbitrary local `stdio` MCP servers (Git, Playwright, Chrome DevTools, Obsidian, Blender, SQLite, etc.) via `hub.servers` / `hub_servers` in `config.yaml` or standard `mcpServers` JSON via `--hub-config`.
   - Dual exposure: per-server HTTP routes **`/mcp/s/{name}`** AND a compact **3-tool meta-router** (`hub_list_servers`, `hub_search_tools`, `hub_call` — ~250 prompt tokens total) on `/mcp`, with lazy spawn, idle reaping, policy profiles, and `audit.jsonl`.
   - Bearer-authenticated **`GET /api/v1/events` SSE** and **`POST /api/v1/control`** (`cancel_all`, `pause`; remote `resume` is intentionally blocked `403` to protect the host kill-switch), plus dynamic authenticated `client_name` branding on the screen overlay pill (`Harmony · ...`).

---

## Prebuilt Releases (`v1.2.2`)

Download prebuilt zero-CGo binaries (each archive bundles `harmony-mcp`, `README.md`, `LICENSE`, `NOTICE`, and `config.example.yaml`) and `checksums.txt` from [**GitHub Releases (`v1.2.2`)**](https://github.com/midhatn/harmony_mcp/releases/latest):

| Platform | Archive |
| --- | --- |
| Windows (`amd64`) | `harmony-mcp_1.2.2_windows_amd64.zip` |
| Linux (`amd64`) | `harmony-mcp_1.2.2_linux_amd64.tar.gz` |
| Linux (`arm64`) | `harmony-mcp_1.2.2_linux_arm64.tar.gz` |
| macOS Intel (`darwin/amd64`) | `harmony-mcp_1.2.2_darwin_amd64.tar.gz` |
| macOS Apple Silicon (`darwin/arm64`) | `harmony-mcp_1.2.2_darwin_arm64.tar.gz` |

Verify downloaded archives against `checksums.txt`:

```bash
sha256sum -c --ignore-missing checksums.txt
```

```powershell
# PowerShell verification against checksums.txt
$expected = (Select-String -Path checksums.txt -Pattern 'harmony-mcp_1.2.2_windows_amd64.zip').Line.Split()[0]
(Get-FileHash .\harmony-mcp_1.2.2_windows_amd64.zip -Algorithm SHA256).Hash.ToLower() -eq $expected.ToLower()
```

---

## Quickstart

### 1. Build from source

Requires Go 1.27+ (`CGO_ENABLED=0`, zero CGo):

```powershell
git clone https://github.com/midhatn/harmony_mcp.git
cd harmony_mcp
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags="-s -w -buildid= -X github.com/midhatn/harmony_mcp/internal/server.Version=1.2.2" -o bin\harmony-mcp.exe .\cmd\harmony-mcp
```

Linux / macOS (native or cross-compiled across all 5 release targets):

```bash
git clone https://github.com/midhatn/harmony_mcp.git
cd harmony_mcp
LDFLAGS="-s -w -buildid= -X github.com/midhatn/harmony_mcp/internal/server.Version=1.2.2"
CGO_ENABLED=0 go build -trimpath -ldflags="${LDFLAGS}" -o bin/harmony-mcp ./cmd/harmony-mcp

# Optional 5-target cross-compile matrix:
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="${LDFLAGS}" -o dist/harmony-mcp_windows_amd64.exe ./cmd/harmony-mcp
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags="${LDFLAGS}" -o dist/harmony-mcp_linux_amd64       ./cmd/harmony-mcp
CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -trimpath -ldflags="${LDFLAGS}" -o dist/harmony-mcp_linux_arm64       ./cmd/harmony-mcp
CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -trimpath -ldflags="${LDFLAGS}" -o dist/harmony-mcp_darwin_amd64      ./cmd/harmony-mcp
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -trimpath -ldflags="${LDFLAGS}" -o dist/harmony-mcp_darwin_arm64      ./cmd/harmony-mcp
```

Run static checks and race-detector tests (note: `internal/platform/platform_windows_test.go` is `//go:build windows`, and `TestWebPLosslessFFmpegInterop` runs when `ffmpeg` is on `PATH` and skips cleanly otherwise):

```bash
go vet ./...
go test -v -race -count=1 ./...
```

### 2. Zero-Cloud Private Wi-Fi LAN (`@pc` / `@mac`)

```powershell
.\bin\harmony-mcp.exe start --lan --tray
```

Use `--tls` to enable self-signed ECDSA P-256 HTTPS + `cert_sha256` TOFU QR without mDNS, or `--tls-ephemeral` for an in-memory certificate that is never written to disk. Scan the printed terminal QR code (or open `https://127.0.0.1:8765/ui` for the SVG QR) in **Harmony Android** to pin `cert_sha256` and pair in one tap.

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

### 6. Local Stdio Clients (Claude Desktop, Cursor, Gemini CLI, Antigravity)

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
harmony-mcp start    Run the MCP server (--lan, --tls, --tls-ephemeral, --tunnel, --handle, --headless, --hub-config, --transport, --profile, --tray, --stateful)
harmony-mcp service  Install, uninstall, or inspect user-level autostart service (systemd --user / launchd / Windows Task Scheduler or Startup)
harmony-mcp init     Generate default config.yaml
harmony-mcp doctor   Check OS, DPI, shell, tunnels, LAN IP, config, and OAuth store
harmony-mcp revoke   Revoke all paired OAuth clients and active tokens
harmony-mcp version  Print version and build platform
```

## Tools, Primitives & Endpoints

| Category | Tools / Primitives / Endpoints | Highlights |
| --- | --- | --- |
| Screen & Vision | `screen_info`, `screen_capture`, `ui_inspect`, `ui_click` | `format=webp\|png\|jpeg` (pure-Go VP8L WebP), `target_tokens` (32px-aligned), post-downscale SoM `[1]..[N]`, dHash `skip_if_unchanged`, 1:1 `zoom_som_id`, compact UIA |
| Input & Batch | `mouse_action`, `keyboard_action`, `gui_batch`, `batch_read`, `batch` | `som_click`, live `notifications/progress`, turn collapsing |
| Shell & Processes | `shell_exec`, `shell_session_start`, `shell_session_send`, `shell_session_close`, `process_list`, `process_kill` | Live progress tail, Win32 Job Object / Unix PGID kill-tree, native Linux `/proc` & macOS support |
| Filesystem | `fs_read`, `fs_write`, `fs_edit`, `fs_list`, `fs_search`, `fs_manage` | Line ranges, native image viewing, Recycle Bin deletes, search progress |
| Office Documents | `office_inspect`, `office_read`, `office_create`, `office_edit` | Pure-Go OOXML (`.docx`, `.xlsx`, `.pptx`), Arabic UTF-8/RTL, atomic writes, zip-bomb/zip-slip/XXE/sandbox hardening |
| Quran (Offline) | `quran_grounding_rules`, `quran_lookup_ayah`, `quran_verify_quote`, `quran_search_offline`, `quran_metadata` | 100%-offline zero-corruption Tanzil CC-BY-3.0 metadata & verbatim verification with `U+06DD` carve-out |
| MCP `2026-07-28` Primitives | Resources: `harmony://system/info`, `harmony://clipboard`, `harmony://windows` *(+ legacy `host://*`)* · Prompts: `inspect_screen`, `summarize_workspace` · Tasks: `tasks/get`, `tasks/cancel`, `tasks/list` | `internal/sanitize` strips `Cf`/`Cc`/bidi/Unicode Tag spoofing characters on clipboard & UI/window metadata |
| Embedded MCP Hub | `hub_list_servers`, `hub_search_tools`, `hub_call` + `/mcp/s/{name}` | Lazy spawn, idle reaping, policy + `audit.jsonl`, compact ~250-token meta-router |
| System & Control | `system_info`, `clipboard_*`, `notify`, `media_control`, `system_power` + `POST /oauth/pair`, `GET /api/v1/events`, `POST /api/v1/control` | Single-use QR PIN + `cert_sha256` TOFU pairing, live SSE tray sync, remote `cancel_all` / `pause` (host-only resume) |

## Documentation, Security & Attribution

- Full threat model and hardening guide: [docs/security.md](docs/security.md)
- LAN TLS TOFU (`--tls`, `--tls-ephemeral`, `cert_sha256`) & tunnels: [docs/tunnels.md](docs/tunnels.md)
- Local stdio client configuration: [docs/local-clients.md](docs/local-clients.md)
- Cloud OAuth 2.1 client setup (Gemini, Claude & web clients): [docs/gemini-app-setup.md](docs/gemini-app-setup.md)
- Configuration reference: [config.example.yaml](config.example.yaml) · Agent playbook: [skills/pc-control/SKILL.md](skills/pc-control/SKILL.md)
- Contributing & development workflow: [CONTRIBUTING.md](CONTRIBUTING.md)
- Upstream credit & modifications: [NOTICE](NOTICE) · License: [MIT](LICENSE)
