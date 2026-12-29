<!-- SPDX-License-Identifier: MIT -->
# Contributing to Harmony MCP

PRs, bug reports, and platform ports are welcome. All commits must include a human DCO sign-off (`git commit -s`), and all files in this repository are licensed under the [MIT License](LICENSE) (`// SPDX-License-Identifier: MIT`). Contributors using AI coding agents must also follow [AGENTS.md](AGENTS.md).

## Repository layout

```text
cmd/harmony-mcp/       CLI entrypoint (start, service, init, doctor, revoke, version)
internal/auth/         Embedded OAuth 2.1 + single-use /oauth/pair + DPAPI store
internal/config/       YAML config loader, env overrides, validation
internal/hub/          Embedded universal stdio MCP Hub (lazy spawn, idle reap, meta-router & /mcp/s/{name})
internal/imgenc/       Pure-Go zero-CGo RFC 9649 VP8L lossless WebP encoder (with PNG fallback)
internal/lan/          Self-signed ECDSA LAN TLS (--lan/--tls/--tls-ephemeral), fp/cert_sha256 TOFU, pure-Go mDNS (_mcp._tcp), QR rendering
internal/overlay/      Glowing click-through screen border & dynamic client-name status pill
internal/platform/     OS abstraction interface, Mobile-VLM vision pipeline (SoM/dHash), Windows (Win32/UIA), Linux (X11/Wayland + /proc), and macOS drivers
internal/policy/       Permission profiles, kill-switch, rate limiter, JSONL audit log
internal/sanitize/     Unicode Cf/Cc/bidi/Tag indirect prompt-injection sanitizer for clipboard, windows & UI labels
internal/server/       MCP server setup, MCP 2026-07-28 resources/prompts/tasks, Streamable HTTP / Stdio transports, Control SSE, local /ui
internal/service/      Native user-level autostart daemon manager (Windows/Linux/macOS)
internal/tray/         Windows system tray controls
internal/tunnel/       Tunnel runners (tailscale-serve, tailscale, ngrok, cloudflared)
pkg/tools/             Modular MCP tool packs (shell, fs, office, gui, window, system, quran, batch, progress)
```

## Development workflow

Requires Go 1.27+ (zero CGo):

```bash
# Run static vet across all 5 release targets
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go vet ./...
CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go vet ./...
CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go vet ./...
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go vet ./...

# Run full unit & race-detector test suite
go test -v -race -count=1 ./...

# Build compact pure-Go binary
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -buildid=" -o bin/harmony-mcp ./cmd/harmony-mcp
```

## Adding a new tool

1. Keep tools small, focused, and well-typed with `jsonschema` struct tags.
2. Register through `tools.Register` (or `tools.RegisterRaw` for `ImageContent` / custom content) so policy profiles, kill-switch, rate limiting, live progress, execution tracking, and audit logging apply automatically.
3. Always set accurate `mcp.ToolAnnotations` (`ReadOnlyHint`, `DestructiveHint`, `IdempotentHint`, `OpenWorldHint`).
4. Sanitize untrusted OS/UI/clipboard strings through `internal/sanitize` before returning them to model context.
5. Add unit tests covering the new behavior and verify with `go test -v -race -count=1 ./...`.

## AI-Assisted & Coding Agent Pull Requests Policy

AI coding tools are welcome as productivity aids when guided by a responsible human contributor. Every AI-assisted PR must follow [AGENTS.md](AGENTS.md) and these non-negotiable standards:

- **Human Accountability & Comprehension:** You own 100% of every line you submit. Read every diff line, verify behavior locally, and be prepared to explain all logic and trade-offs during review without delegating answers to an AI.
- **No Unsupervised Autonomous Submissions:** Do not configure bots or agents to run `git push`, `gh pr create`, `gh issue create`, or post unsolicited reviews without explicit human review and approval.
- **Human-Only DCO & Transparent Disclosure:** Only a human may certify the Developer Certificate of Origin (`git commit -s` / `Signed-off-by:`). Disclose AI assistance using an `Assisted-by: <Tool / Model>` trailer and the `.github/pull_request_template.md` checkboxes — never list an AI model in `Co-authored-by:`.
- **Atomic Scope & Verbatim Evidence:** Submit one focused change per PR with zero drive-by refactors. Paste exact commands and observed outputs for `go vet`, `go test -v -race -count=1 ./...`, and builds — never fabricate or guess results.

## License & Privacy Firewall

- **MIT Clean-Room Only:** Every file must carry `SPDX-License-Identifier: MIT` and LF line endings (`CRLF = 0`). Never copy or port code from GPL, AGPL, LGPL, BUSL-1.1, MITNC-1.1, OOML, CC-BY-NC, or proprietary/source-available sources.
- **Zero Binaries or Private Data:** Never commit compiled binaries (`bin/`, `dist/`, `.exe`), credentials, tokens, private RFC1918 IP addresses, hostnames, or local workstation paths.
- **Security Disclosures:** Report suspected vulnerabilities privately per [SECURITY.md](SECURITY.md) rather than opening public issues or PRs.
