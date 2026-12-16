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
  termination require `pc:windows` (or the `pc:control` umbrella), filesystem
  tools require `pc:files`, clipboard tools `pc:clipboard`, process inventory
  `pc:processes`, system details `pc:system`, and the UI Automation tree
  `pc:ui`.

### UI Automation tree (`pc:ui`)

- `pc_ui_tree` / `pc_ui_find` expose control names, automation ids, types,
  exact bounds and state. Unlike a screenshot, the tree can expose content
  scrolled out of view or sitting in background tabs, which is why it is a
  separate scope rather than part of screen reading.
- The `pc:control` umbrella includes `pc:ui`. This is intentional and
  consistent with the umbrella's documented all-capabilities meaning, but
  it is a real widening: existing control tokens can read off-screen
  content they could not see before. Grant the umbrella with that in mind;
  `pc:ui` alone is the narrower choice for automation that should not
  control input.
- Password fields: the Value pattern is never read, and password nodes
  omit their element name entirely, so a password tree exposes existence
  and bounds but no content.
- Hung applications: UIA walks are cross-process COM calls and a hung
  target cannot answer. Walks are time-boxed (10 seconds) and fail with
  `uia_timeout`; the abandoned walk cannot be cancelled inside COM, so its
  thread stays blocked. Retries of a still-hung window fail fast rather
  than leaking one thread per attempt, and after 8 leaked threads new
  walks are refused (`uia_unavailable`) until hung applications are closed
  or WinPod is restarted. This is a deliberate, bounded leak accepted over
  unbounded blocking.
- Elevated applications yield reduced or empty trees when WinPod runs
  unelevated; UAC secure-desktop prompts cannot be read at all.
- Responses are bounded in depth, node count and total bytes, and
  snapshots are ephemeral: element paths are valid only within one
  response.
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
