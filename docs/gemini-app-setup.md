# Connecting to Gemini Web / Mobile App

`harmony-mcp` maintains full backward compatibility with OAuth 2.1 + PKCE S256 + RFC 9728 / 8414 / 7591 / 8707 / 9207 / CIMD for cloud MCP clients like the Gemini web and mobile apps.

1. Start `harmony-mcp` with a public HTTPS tunnel (such as Tailscale Funnel, ngrok, or Cloudflare Tunnel):
   ```powershell
   .\bin\harmony-mcp.exe start --tunnel tailscale --tray
   ```
2. Open **Settings -> Connectors -> + Custom** in Gemini and paste `https://<your-host>/mcp`.
3. Approve the OAuth consent page using the 6-digit Pairing PIN shown in your terminal or `/ui`.
4. To revoke access at any time, click **Pause** in the tray/`/ui` or run `.\bin\harmony-mcp.exe revoke`.
