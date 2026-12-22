# Connecting Cloud OAuth 2.1 MCP Clients (Gemini, Claude & Web Apps)

`harmony-mcp` maintains full compatibility with OAuth 2.1 + PKCE S256 + RFC 9728 / 8414 / 7591 / 8707 / 9207 / CIMD for cloud-hosted MCP clients such as Gemini Web/Mobile, Claude, and other remote MCP connectors.

> For private, zero-cloud pairing with **Harmony Android (`@me`)**, prefer `--lan` or `--tunnel tailscale-serve` instead of a public tunnel (see [docs/tunnels.md](tunnels.md)).

1. Start `harmony-mcp` with a public HTTPS tunnel (such as Tailscale Funnel, ngrok, or Cloudflare Tunnel):
   ```powershell
   .\bin\harmony-mcp.exe start --tunnel tailscale --tray
   ```
2. In your cloud MCP client (for example, **Settings -> Connectors -> + Custom** in Gemini), paste `https://<your-host>/mcp`.
3. Approve the OAuth consent page using the single-use 6-digit Pairing PIN shown in your terminal or `/ui`.
4. To revoke access at any time, click **Pause** in the tray/`/ui` or run `.\bin\harmony-mcp.exe revoke`.
