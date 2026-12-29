<!-- SPDX-License-Identifier: MIT -->
# AGENTS.md — Harmony MCP (`harmony_mcp`)

Canonical instructions for human contributors and AI coding agents working in `midhatn/harmony_mcp` (MIT licensed, pure-Go zero-CGo computer-use server & universal `stdio` MCP Hub). See [CONTRIBUTING.md](CONTRIBUTING.md) and [SECURITY.md](SECURITY.md) for contributor & vulnerability policies.

## Verification Commands (Run First)

Requires **Go 1.27+** (`go.mod`) with **`CGO_ENABLED=0`** across all 5 release targets:

```bash
# 1. Static vet across all 5 release OS/arch targets
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go vet ./...
CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go vet ./...
CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go vet ./...
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go vet ./...

# 2. Full unit & race-detector test suite
go test -v -race -count=1 ./...

# 3. Pure-Go zero-CGo release binary build
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -buildid=" -o bin/harmony-mcp ./cmd/harmony-mcp
```

## Architecture Map

| Path | Responsibility |
| --- | --- |
| `cmd/harmony-mcp/` | CLI entrypoint (`start`, `service`, `init`, `doctor`, `revoke`, `version`) |
| `internal/auth/` | Embedded OAuth 2.1 (PKCE/RFC 8707/9207), single-use `/oauth/pair`, DPAPI/file token store |
| `internal/config/` | YAML config loader, environment overrides, validation |
| `internal/hub/` | Universal `stdio` MCP Hub (lazy spawn, idle reap, 3-tool meta-router, `/mcp/s/{name}`) |
| `internal/imgenc/` | Pure-Go RFC 9649 VP8L lossless WebP encoder (with PNG fallback) |
| `internal/lan/` | Self-signed ECDSA LAN TLS (`--lan`/`--tls`/`--tls-ephemeral`), TOFU `fp`/`cert_sha256`, pure-Go mDNS (`_mcp._tcp`), QR |
| `internal/overlay/` | Click-through screen border & dynamic client-name status pill |
| `internal/platform/` | OS abstraction, Mobile-VLM vision pipeline (SoM/dHash/ROI), Windows (Win32/UIA), Linux (X11/Wayland/`/proc`), macOS drivers |
| `internal/policy/` | Permission profiles, host kill-switch, rate limiter, JSONL audit log |
| `internal/sanitize/` | Unicode `Cf`/`Cc`/bidi/Plane-14 Tag indirect prompt-injection sanitizer |
| `internal/server/` | MCP `2026-07-28` server (Streamable HTTP, Stdio, Control SSE `/api/v1/events`, `/api/v1/control`, `/ui`) |
| `internal/service/` | Native user-level autostart daemon manager (Windows/Linux/macOS) |
| `internal/tray/` | Windows system tray controls |
| `internal/tunnel/` | Tunnel runners (`tailscale-serve`, `tailscale`, `ngrok`, `cloudflared`) |
| `pkg/tools/` | Tool registry (`Register`/`RegisterRaw`), batch/progress helpers, packs (`fs`, `gui`, `office`, `quran`, `shell`, `system`, `window`) |

## Three-Tier Boundaries

### Always
- Keep builds **100% pure Go (`CGO_ENABLED=0`)** and verify all 5 target `GOOS`/`GOARCH` pairs with `go vet ./...`.
- Register every MCP tool through `tools.Register` or `tools.RegisterRaw` with accurate `mcp.ToolAnnotations` (`ReadOnlyHint`, `DestructiveHint`, `IdempotentHint`, `OpenWorldHint`) and `jsonschema` struct tags.
- Sanitize all untrusted OS, UIA, window-title, and clipboard strings through `internal/sanitize` before returning them to LLM context.
- Use strict `argv` slices (`exec.Command`) — never interpolate untrusted inputs into shell command strings.
- Add or update unit tests and run `go test -v -race -count=1 ./...` before finalizing changes.
- Preserve LF-only line endings (`CRLF = 0`) and `// SPDX-License-Identifier: MIT` (or `<!-- SPDX-License-Identifier: MIT -->` in Markdown) headers.

### Ask First
- Adding, upgrading, or replacing any `go.mod` dependency.
- Modifying OAuth 2.1, `/oauth/pair`, LAN TLS, TOFU pinning, mDNS discovery, or fail-closed host/loopback allowlists.
- Changing MCP wire schemas, JSON-RPC error semantics, HTTP routes (`/mcp`, `/mcp/s/*`, `/api/v1/*`, `/ui`), or CLI flags/subcommands.

### Never
- Bypass `internal/policy` profiles, the host kill-switch (including keeping remote `resume` blocked with `403`), rate limits, or `audit.jsonl` logging.
- Commit compiled binaries (`bin/`, `dist/`, `.exe`), secrets, tokens, keys, private RFC1918 IPs, hostnames, or local workstation paths.
- Copy or adapt code from GPL, AGPL, LGPL, BUSL-1.1, MITNC-1.1, OOML, CC-BY-NC, or proprietary/source-available projects; all contributions must be clean-room MIT-compatible original work.

## AI Coding Agent Rules

1. **Human-in-the-Loop Accountability & Comprehension:** A human contributor owns 100% of every line in a PR and must personally read, test, and be able to explain every change and trade-off without querying an AI.
2. **No Autonomous / Unsupervised Submissions:** Agents must **never** run `git push`, `gh pr create`, `gh issue create`, or post unsolicited PR reviews/comments without explicit human confirmation.
3. **Human-Only Legal DCO & Transparent Disclosure:** Only a human may certify the Developer Certificate of Origin (`git commit -s` / `Signed-off-by:`). Disclose AI tooling with an `Assisted-by: <Tool / Model>` commit trailer and the PR template checkboxes — never add AI tools as `Co-authored-by:`.
4. **Atomic Scope:** Keep each PR focused on one issue or feature; do not mix unrelated formatting, refactors, or dependency bumps.
5. **Verbatim Evidence Only:** Never fabricate, summarize from memory, or extrapolate `go vet`, `go test -race`, or build results; paste exact commands and observed outputs (or explicitly state `"not run locally"` if a toolchain is unavailable).
