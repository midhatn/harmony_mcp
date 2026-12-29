<!-- SPDX-License-Identifier: MIT -->
## Summary

<!-- Concise summary of what this PR changes and why. Keep each PR focused on a single issue or feature. -->

- Closes #<!-- issue number, or N/A -->

## AI Assistance & Human Accountability

- [ ] No AI coding tools were used in preparing this PR.
- [ ] AI coding tools were used (disclosed below and via `Assisted-by: <Tool / Model>` trailer; never `Co-authored-by:`).
  - **Tool / Model:** <!-- e.g. Claude Code / Gemini / GitHub Copilot / N/A -->
- [ ] **Human comprehension attestation:** I personally read, tested, and can explain every line of this diff and its trade-offs without asking an AI.
- [ ] **Human-initiated submission:** This PR was explicitly reviewed and submitted by a human (no unsupervised autonomous push/PR creation).

## Verification Commands Run

```bash
# Paste exact commands run and observed pass/fail counts (or state "not run locally" if toolchain unavailable)
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go vet ./...
CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go vet ./...
CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go vet ./...
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go vet ./...
go test -v -race -count=1 ./...
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -buildid=" -o bin/harmony-mcp ./cmd/harmony-mcp
```

## Checklist

- [ ] Pure Go (`CGO_ENABLED=0`) preserved across all 5 targets (`windows/amd64`, `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`).
- [ ] Any new/updated MCP tools use `tools.Register` or `tools.RegisterRaw` with accurate `mcp.ToolAnnotations` and `jsonschema` tags (or N/A).
- [ ] Untrusted OS/UI/clipboard strings are sanitized through `internal/sanitize`, and policy/kill-switch/audit gates remain intact (or N/A).
- [ ] Clean-room MIT-compatible original work only (zero GPL/AGPL/LGPL/BUSL-1.1/MITNC-1.1/OOML/CC-BY-NC/proprietary code), `SPDX-License-Identifier: MIT` header present, and LF line endings (`CRLF = 0`).
- [ ] All commits carry human DCO sign-off (`git commit -s` / `Signed-off-by:`).
- [ ] Zero binaries, secrets, tokens, private RFC1918 IPs, hostnames, or local workstation paths in diffs or PR text.
