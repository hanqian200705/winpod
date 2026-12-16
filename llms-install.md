# Installing WinPod (for AI agents)

WinPod is an MCP server that runs on a Windows PC and lets an agent see
and drive that PC. It is **not** a stdio server and is **not** installed
by adding a package to the agent's config. The human runs it on the PC;
the agent connects to the URL it prints.

## Steps for the human

1. Download `winpod.zip` from
   https://github.com/shifatmasud/winpod/releases/latest and unzip.
2. Run `winpod.exe` on the Windows PC (no install, no admin; SmartScreen:
   More info → Run anyway). Windows 10 S mode must be switched out first.
3. On first run, open the `https://login.tailscale.com/a/...` link the
   console prints and sign in to Tailscale. Enable Funnel if prompted.
4. When the console prints **WinPod is LIVE** with an MCP URL like
   `https://winpod.<tailnet>.ts.net/mcp`, give that URL to the agent.

## Steps for the agent

1. Add the URL as a Streamable HTTP MCP server, e.g. Claude Code:
   `claude mcp add --transport http winpod <url>`
2. Start pairing; show the human the consent link. The human approves and
   types the 6-digit code from the WinPod console **on the consent page**.
   Never ask the human to send the pairing code in chat.
3. Request `pc:read` for looking only, `pc:control` for click/type/window control.
3. Request `pc:read` for looking only, `pc:control` for click/type and
   filesystem tools.
4. After pairing, call `pc_status`, then `pc_screenshot`. Click
   coordinates are screen pixels; scale image points by
   screen_width / image_width.

## Limits

Primary display only; no UI-automation tree (coordinates only); cannot
drive a locked screen or UAC prompts; PC must stay awake, signed in, and
WinPod running.
