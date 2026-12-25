# Security Model

`harmony-mcp` is designed for zero-cloud local-first security by default, while remaining safe when exposed through private Tailscale Serve or public HTTPS tunnels.

## Core Protections

1. **Fail-closed host allowlist & binding.** By default, `harmony-mcp` binds to `127.0.0.1:8765` and rejects every non-loopback `Host` header (`403 Forbidden`) except an explicitly configured `public_url` hostname. Enabling `--lan` or `--tls` permits RFC 1918 LAN IPs (`10/8`, `172.16/12`, `192.168/16`), Tailscale CGNAT (`100.64/10`), `*.local`, and `*.ts.net` while continuing to block public internet domains against DNS rebinding.
2. **TOFU LAN TLS pinning (`cert_sha256` + `fp`).** `--lan` and `--tls` generate an ECDSA P-256 self-signed TLS certificate (persisted to `lan_tls.{crt,key}`, or kept strictly in memory via `--tls-ephemeral`) and embed both its base64url fingerprint (`fp`) and lowercase 64-hex SHA-256 digest (`cert_sha256`) in the `harmony-mcp://pair` QR URI and `_mcp._tcp.local.` mDNS TXT record so Harmony Android verifies the exact host certificate without third-party CAs.
3. **OAuth 2.1 + single-use Pairing PIN.** Every request to `/mcp`, `/mcp/s/{name}`, `/api/v1/events`, and `/api/v1/control` requires a valid OAuth 2.1 Bearer token (`401 Unauthorized` otherwise). Pairing via either `POST /oauth/pair` or `/oauth/authorize` uses constant-time PIN comparison, brute-force rate limiting, and **immediately rotates the random 6-digit PIN after one successful pairing**.
4. **Encrypted token storage.** On Windows, `%LOCALAPPDATA%\harmony-mcp\oauth_state.dat` is encrypted with Windows DPAPI (`CryptProtectData`), bound to the current Windows user account.
5. **Loopback-only admin dashboard.** `/ui`, `/api/qr.svg`, `/api/status`, `/api/pause`, `/api/cancel`, and `/api/revoke` reject any remote or proxied request (`X-Forwarded-*`, `CF-Connecting-IP`, or non-loopback peer/Host) with `403`.
6. **Bidirectional kill-switch, Win32 Job Objects & audit log.** Pausing from the Windows tray, `/ui`, or `POST /api/v1/control` takes effect immediately and streams `pause_changed` over `GET /api/v1/events`. `cancel_all` (and MCP `tasks/cancel`) aborts active tool contexts and kills entire `shell_exec` process trees via Win32 Job Objects (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`) on Windows or process groups on Unix. Every native and Hub tool call is logged to `audit.jsonl`.
7. **Indirect prompt-injection sanitization (`internal/sanitize`).** Untrusted host metadata returned by `harmony://clipboard`, `harmony://windows`, `clipboard_get`, `window_list`, and `ui_inspect` is scrubbed of Unicode `Cf` format controls (bidi overrides, zero-width joiners, Plane-14 Unicode Tag characters `U+E0000..U+E007F`) and `Cc` control characters before reaching the model context.
8. **Hardened pure-Go OOXML Office tools (`pkg/tools/office`).** `office_inspect`, `office_read`, `office_create`, and `office_edit` enforce workspace path confinement (rejecting raw `..` traversal, symlink escapes, and leaf-symlink writes), zip-bomb caps (entry count, single/total uncompressed bytes, compression ratio), zip-slip archive/relationship rejection, XXE-safe XML decoding (forbidding `<!DOCTYPE`/`<!ENTITY` directives and capping nesting depth), and atomic temp-file writes.

## Hardening Checklist

- Prefer `--lan`, `--tls`, or `--tunnel tailscale-serve` over public internet tunnels whenever possible.
- Use `--profile balanced` or `--profile readonly` and `denied_paths` / `disabled_tools` when interacting with untrusted content.
- Configure `tool_filter` (`allow` or `block`) on embedded `stdio` MCP Hub servers to restrict exposed downstream tools.
- Run `harmony-mcp revoke` immediately if a device or token is ever lost or compromised.
