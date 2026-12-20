# Local MCP Clients (`stdio` mode)

When running locally with Gemini CLI, Claude Desktop, Cursor, or Antigravity, you do not need TLS, mDNS, or OAuth. Run `harmony-mcp` with `--transport stdio`:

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

## Headless Linux / macOS

```json
{
  "mcpServers": {
    "harmony-server": {
      "command": "/usr/local/bin/harmony-mcp",
      "args": ["start", "--transport", "stdio", "--headless"]
    }
  }
}
```

## Stricter Profiles

Pass `--profile balanced` or `--profile readonly` in `args` to restrict write/exec actions. All calls in `stdio` mode are still audited to `audit.jsonl`.
