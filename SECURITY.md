# Security Policy

## Reporting a vulnerability

Because `harmony-mcp` grants remote computer control, security bugs in OAuth handling, `/oauth/pair` rate limiting, LAN TLS pinning, host/loopback isolation, policy enforcement, or input sanitization are treated as top priority.

Please do not open a public GitHub issue for unpatched security vulnerabilities. Instead:

1. Use GitHub's private vulnerability reporting ("Report a vulnerability" under the Security tab of `midhatn/harmony_mcp`), or
2. Contact the maintainer privately via GitHub profile links.

Include steps to reproduce, the version (`harmony-mcp version`), OS, and the affected endpoint or tool.

## Scope

In scope:
- Authentication bypasses in `internal/auth` (OAuth 2.1, PKCE, RFC 8707 resource binding, `/oauth/pair` single-use PIN gate, token revocation)
- Loopback isolation bypasses on `/ui` or `/api/*`
- DNS rebinding or host allowlist bypasses on `/mcp`, `/mcp/s/*`, `/api/v1/*`
- Policy profile, Hub `tool_filter`, or `allowed_paths`/`denied_paths` bypasses in `internal/policy` & `internal/hub`
- Command/argument injection in `internal/platform` helpers

Out of scope:
- Intentional full-control behavior when running under `--profile full` with a valid authorized OAuth token (see [docs/security.md](docs/security.md))
