# Contributing to Harmony MCP

PRs, bug reports, and platform ports are welcome. All commits should include a DCO sign-off (`git commit -s`).

## Repository layout

```text
cmd/harmony-mcp/       CLI entrypoint (start, init, doctor, revoke, version)
internal/auth/         Embedded OAuth 2.1 + single-use /oauth/pair + DPAPI store
internal/config/       YAML config loader, env overrides, validation
internal/hub/          Embedded universal stdio MCP Hub (lazy spawn, idle reap, meta-router & /mcp/s/{name})
internal/lan/          Self-signed ECDSA LAN TLS, SHA-256 fingerprint, pure-Go mDNS (_mcp._tcp), QR rendering
internal/overlay/      Glowing click-through screen border & dynamic client-name status pill
internal/platform/     OS abstraction interface, Mobile-VLM vision pipeline (SoM/dHash), Windows & Linux /proc backends
internal/policy/       Permission profiles, kill-switch, rate limiter, JSONL audit log
internal/server/       MCP server setup, Streamable HTTP / Stdio transports, Control SSE, local /ui
internal/tray/         Windows system tray controls
internal/tunnel/       Tunnel runners (tailscale-serve, tailscale, ngrok, cloudflared)
pkg/tools/             Modular MCP tool packs (shell, fs, gui, window, system, batch, progress)
```

## Development workflow

Requires Go 1.27+ (zero CGo):

```powershell
# Run vet and tests
go vet ./...
go test -v ./...

# Build compact pure-Go binary
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags="-s -w" -o bin\harmony-mcp.exe .\cmd\harmony-mcp
```

## Adding a new tool

1. Keep tools small, focused, and well-typed with `jsonschema` struct tags.
2. Register through `tools.Register` (or `tools.RegisterRaw` for `ImageContent` / custom content) so policy profiles, kill-switch, rate limiting, live progress, execution tracking, and audit logging apply automatically.
3. Always set accurate `mcp.ToolAnnotations` (`ReadOnlyHint`, `DestructiveHint`, `IdempotentHint`, `OpenWorldHint`).
4. Add unit tests covering the new behavior.
