# Contributing to Harmony MCP

PRs, bug reports, and platform ports are welcome. All commits should include a DCO sign-off (`git commit -s`), and all source files in this repository are licensed under the [MIT License](LICENSE) (`// SPDX-License-Identifier: MIT`).

## Repository layout

```text
cmd/harmony-mcp/       CLI entrypoint (start, init, doctor, revoke, version)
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
internal/tray/         Windows system tray controls
internal/tunnel/       Tunnel runners (tailscale-serve, tailscale, ngrok, cloudflared)
pkg/tools/             Modular MCP tool packs (shell, fs, office, gui, window, system, batch, progress)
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
