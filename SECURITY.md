# Security Policy

WinPod gives a paired AI agent the ability to see and drive a Windows PC,
so security reports are taken seriously.

## Reporting a vulnerability

Please report privately via GitHub: **Security → Report a vulnerability**
on this repository. Do not open a public issue for security problems.

Include: WinPod version, Windows version, what an attacker/agent can do,
and steps to reproduce. You should get a response within a few days.

## Security model (summary)

- MCP endpoint over Tailscale Funnel; every request requires an OAuth token.
- Pairing requires a 6-digit code displayed only in the WinPod console on
  the PC; codes rotate every run and after every pairing.
- Tokens stored hashed in `%APPDATA%\WinPod`.
- `pc:read` / `pc:control` scopes enforced server-side, with fine-grained
  capability scopes for the tool families; window manipulation and process
  termination require `pc:windows` (or the `pc:control` umbrella).
  capability scopes for the tool families; filesystem list/transfer/mutation
  tools require `pc:files` (or the `pc:control` umbrella).
- Pairing codes are hidden by default, shown only when needed, and wiped
  after approval or a short timeout. While a code is visible, captures
  refuse if the console is visible; input refuses while the console is
  focused. `WDA_EXCLUDEFROMCAPTURE` is attempted as defense in depth but
  is not the primary protection because terminal/console-host ownership
  can make it unavailable.
- Locked screens and UAC prompts cannot be driven. WinPod refuses to close
  or terminate itself and refuses to forcefully terminate critical Windows
  processes.

Only the latest release is supported with security fixes.
