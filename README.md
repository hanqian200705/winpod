# WinPod — DroidPod for your Windows PC

**Your AI agent can now control your Windows PC.** WinPod is an MCP server
that lets an agent see and drive a spare Windows PC — screenshot, click,
type, scroll, open apps, arrange and close windows — from a single `.exe`.
No install, no admin.

[![Download WinPod](https://img.shields.io/badge/Download-WinPod%20v0.1.0-1581e6?style=for-the-badge&logo=windows&logoColor=white)](https://github.com/shifatmasud/winpod/releases/latest/download/winpod.zip)
[![Latest release](https://img.shields.io/github/v/release/shifatmasud/winpod?style=for-the-badge&label=release&color=121315)](https://github.com/shifatmasud/winpod/releases/latest)
[![WinPod on Glama](https://glama.ai/mcp/servers/shifatmasud/winpod/badges/score.svg)](https://glama.ai/mcp/servers/shifatmasud/winpod)
[![License: MIT](https://img.shields.io/badge/license-MIT-121315?style=for-the-badge)](LICENSE)

https://github.com/user-attachments/assets/0bcb831d-5626-461a-9991-c3bdd7efa5ac

WinPod is a single Windows `.exe` that does for a PC what
[DroidPod](https://github.com/HyunSeob/droidpod) does for an Android phone:
it embeds Tailscale (`tsnet`), serves an MCP (Streamable HTTP) server over
Tailscale Funnel, gates it with OAuth 2.0 (Device Flow RFC 8628 and
authorization-code + PKCE S256, dynamic client registration), and lets a
paired agent see and drive the desktop. The OAuth / MCP / Funnel / pairing
machinery is DroidPod's `tsfunnel` Go code, reused; the Android
accessibility backend is replaced by an in-process Win32 backend, and the
phone app UI by the console window.

Scopes are renamed for the PC: `pc:read` (screenshot, window list, status,
wait) and `pc:control` (everything: click, type, keys, scroll, open
apps/URLs, and whatever control tools are added later). Control includes
reading. Clients that need less can request fine-grained capability scopes
instead: `pc:screen` (see the screen and windows), `pc:input` (type, click,
scroll, open apps), `pc:windows`, `pc:files`, `pc:clipboard`,
`pc:processes` and `pc:system` as those tool families land. The scopes are
independent of one another, enforced server-side at dispatch time, and the
consent page spells out exactly what each grant allows.
wait) and `pc:control` (click, type, keys, scroll, open apps/URLs, and
window manipulation). Control includes reading.
wait) and `pc:control` (click, type, keys, scroll, open apps/URLs,
file management). Control includes reading.

## Run it

1. Copy `winpod.exe` to the PC (any folder; it does not need admin rights).
2. **Windows 10 in S mode will not run it.** If Settings → System → About
   says "Windows 10 Home in S mode", switch out of S mode first (free,
   one-way, in the Microsoft Store). Regular Windows 10 Home is fine.
3. Double-click `winpod.exe`. It is unsigned, so SmartScreen may warn:
   click **More info → Run anyway**.
4. A console window opens and prints a 6-digit **pairing code**. On first
   run it then prints an **ACTION NEEDED** line with a
   `https://login.tailscale.com/a/...` link: open it in your browser and
   sign in to the same Tailscale account you use for DroidPod. WinPod
   waits in the console until you finish. (No separate Tailscale install
   is needed on the PC; it is embedded.)
5. When it prints **WinPod is LIVE** with an MCP URL like
   `https://winpod.<your-tailnet>.ts.net/mcp`, give that URL to your agent.
   The agent starts pairing; you open the consent link it shows you, check
   the request code and permissions, and type the 6-digit pairing code
   from the console **only on that consent page** — never send it to the
   agent in chat.
6. After pairing, minimize the console window so the agent sees your
   desktop. Keep WinPod running and stay signed in to Windows; closing
   the window or locking the PC stops control (status still answers).

Later runs reuse the saved state: no Tailscale sign-in, just a fresh
pairing code and the same MCP URL. The pairing code changes every run and
after every successful pairing, so an old code is useless.

If Funnel is not enabled for your tailnet, WinPod prints an
**ACTION NEEDED** link to enable it and continues on its own once you do.
(If DroidPod's Funnel already works, this is already enabled.)

## Autostart (optional)

WinPod normally stops when the PC reboots, the user logs off, or the
process crashes. `winpod install` registers it with Windows so it comes
back on its own:

```
winpod install
winpod uninstall
```

Install copies the binary to a stable per-user location
(`%LOCALAPPDATA%\Programs\WinPod`) and registers an at-logon scheduled
task for the current user - no admin rights needed. The task starts a
lightweight **launcher** which supervises the real agent: crashes and
forced kills are restarted with capped backoff, while closing the
console window deliberately still means "stop" and stays stopped. The
agent itself runs unelevated in your session exactly as a manual start
does - same console window, same pairing flow, same permissions.

Supervision uses the launcher rather than the scheduler's own
restart-on-failure because the latter does not fire for interactive
per-user tasks (verified empirically; it is a documented dead end other
projects have hit too).

## State

Everything lives in `%APPDATA%\WinPod` (override with `WINPOD_STATE_DIR`):
the Tailscale node state and `mcp-state.json` (paired clients and hashed
tokens — no usable secrets are stored). Delete the folder to forget the
tailnet node and all pairings. Only one networked WinPod instance may use
a state directory at a time; this keeps revocation and pairing state from
being overwritten by a stale second process. `TS_HOSTNAME` changes the
node name (default `winpod`), `TS_MODE=tailnet` serves only inside your
tailnet instead of public Funnel, `TS_AUTHKEY` can pre-authorize the node.

## Local network mode (`TS_MODE=lan`)

Set `TS_MODE=lan` to serve only on the local network, with no Tailscale node
and no Tailscale sign-in. WinPod listens on TCP `:8765` by default and prints
the LAN MCP URL (e.g. `http://192.168.1.20:8765/mcp`) in the console. OAuth,
the pairing code, scopes and the desktop guard work exactly as in the
Tailscale modes.

- `WINPOD_LAN_ADDR` changes the listen address (default `:8765`; use
  `127.0.0.1:8765` for loopback-only).
- `WINPOD_LAN_CERT` + `WINPOD_LAN_KEY` wrap the listener in TLS (PEM cert and
  key). Without them LAN mode is plain HTTP; use it only on a trusted
  network, since tokens and OAuth redirects are not encrypted on the wire.
- `WINPOD_LAN_URL` overrides the advertised base URL, e.g. when a reverse
  proxy terminates TLS or the auto-detected LAN IP is not the one clients
  should use.

On Windows the first run may prompt to allow `winpod.exe` through the
firewall for private networks; allow it or add a rule for the chosen port.
LAN mode needs no `TS_HOSTNAME`, `TS_AUTHKEY` or Funnel configuration.

## Console commands

Type in the WinPod window: `status`, `clients`, `code`, `rotate`,
`pause` / `resume` (kill switch: refuses `/mcp`, new authorizations and
token requests), `unlock` (lift the wrong-pairing-code lockout),
`revoke <client_id>`, `revoke-all`, `quit`, `help`.

## Tools

| Tool | Scope | What it does |
|---|---|---|
| `pc_status` | read | hostname, Windows version, screen size, locked?, cursor, foreground window, Funnel/Tailscale health, recent inputs |
| `pc_system_info` | `pc:system` | Windows build/display version, CPU, memory, uptime, drive free space, network interfaces, monitor topology + DPI |
| `pc_screenshot` | read | JPEG of the primary display (`max_width`, `quality`) |
| `pc_list_windows` | read | visible windows: handle, title, process, pid, bounds, state, foreground |
| `pc_wait` | read | wait until a window title contains text |
| `pc_file_list` | control | list a directory (filesystem access is control-level) |
| `pc_file_copy` | control | copy a file or folder, with overwrite/merge controls |
| `pc_file_move` | control | move a file or folder, including across drives |
| `pc_file_rename` | control | rename a file or folder in place |
| `pc_file_delete` | control | delete with explicit confirmation and recursion safeguards |
| `pc_file_upload` | control | upload one file or zipped folder, inline base64 or from a local path |
| `pc_file_download` | control | download one file or folder as base64, or write it to a local path |
| `pc_click` | control | click at screen x/y (left/right/middle, double) |
| `pc_type` | control | type Unicode text at the current focus; optional Enter |
| `pc_key` | control | key/combo, e.g. `ctrl+c`, `alt+tab`, `win`, `esc` |
| `pc_scroll` | control | mouse-wheel scroll at x/y |
| `pc_open_app` | control | launch by name or path (`notepad`, `chrome`, full `.exe` path) |
| `pc_open_url` | control | open an http(s) URL in the default browser |
| `pc_window_focus` | control | activate a target window and bring it to the foreground |
| `pc_window_maximize` | control | maximize a target window |
| `pc_window_minimize` | control | minimize a target window |
| `pc_window_move` | control | move a target window to screen x/y, preserving size |
| `pc_window_resize` | control | resize a target window, preserving position |
| `pc_window_close` | control | request a normal cooperative close (`WM_CLOSE`) |
| `pc_window_terminate` | control | forcefully kill the process owning a target window; requires `confirm:true` |
| `pc_clipboard_get` | control | read clipboard text, formats and sequence number |
| `pc_clipboard_set` | control | replace the clipboard with Unicode text |
| `pc_process_list` | processes | running processes: pid/ppid, exe, memory, windows |
| `pc_ui_tree` | ui | UI Automation tree of a window: controls, bounds, state |
| `pc_ui_find` | ui | find controls by name, automation id, type or class |

### Window manipulation

`pc_list_windows` returns a hexadecimal `handle` for every window. Pass that
handle to the `pc_window_*` tools for exact targeting. Handles are stable
only while the window exists; call `pc_list_windows` again after windows are
opened or closed. For a close or terminate operation, including the `pid`
or `title` from the same row as an extra check protects against a stale,
reused handle. Without a handle, `pid` and/or a case-insensitive `title`
substring must match exactly one window. Ambiguous matches fail as
`ambiguous_window` and return candidate handles instead of guessing.

Focus restores a minimized window and then asks Windows to activate it. The
result is verified against a fresh window snapshot. Windows can refuse
foreground activation while menus are active, while the user is actively
working in another window, or across elevated/protected application
boundaries; that is reported as `focus_denied` rather than silent success.

Move and resize use direct Win32 placement rather than mouse dragging.
Minimized or maximized windows are restored first because Windows cannot
otherwise reposition them. Applications can enforce fixed or minimum sizes;
the result's `verified:false` plus before/after state means the command was
sent but the requested geometry did not stick.

`pc_window_close` and `pc_window_terminate` are deliberately different. Close
sends a normal `WM_CLOSE` request: the application may close, prompt about
unsaved work, or ignore it; `closed` reports whether the window actually
disappeared. Terminate is a separate explicit operation, requires
`confirm:true`, and forcefully kills the **entire process** that owns the
selected window, including its other windows and unsaved data. WinPod refuses
to terminate itself or critical Windows processes. Elevated or protected
applications can fail with `permission_denied` because WinPod does not need
or request admin rights.

Control tools report `outcome`: `sent` / `not_sent` / `unknown`, same
contract as DroidPod.

### File tools

File paths must be absolute on the Windows PC; WinPod never resolves a
relative path against its own startup directory. `destination_path` is the
final target path, not merely a parent folder. Copy/move/upload default to
`overwrite:false`: existing targets produce `destination_exists` rather than
being changed. With `overwrite:true`, conflicting files are replaced and
folder copies/uploads merge into an existing folder without deleting extra
files. Folder moves never overwrite or merge an existing folder.
`create_parents` is available for copy/move/upload and download-to-path writes,
and defaults to true only for upload and download.

`pc_file_upload` takes exactly one source: `content_base64` (raw bytes for
one file) or `archive_base64` (a zip archive whose contents become the
folder at `destination_path`) for inline transfers, or `source_path` /
`source_archive_path` for a file or zip archive already present on the PC.
The local-path forms avoid base64 round-trips when the content is already
staged on the machine — for example in local stdio mode, where the MCP
client shares the filesystem. `pc_file_download` returns `content_base64`
for a file; for a folder it recursively builds a zip and returns
`archive_base64`, so a folder downloaded through WinPod can be uploaded back
to the exact target folder. With `destination_path` the download is instead
written atomically to that path on the PC (the zip, for a folder) and no
inline content is returned; `overwrite` and `create_parents` apply to that
write. Transfer sizes are capped at 64 MiB decoded, including local-path
transfers — use `pc_file_copy` for larger local-to-local copies. Downloads
default to a 4 MiB cap that callers can raise with `max_bytes`. Results
include SHA-256 hashes for integrity checking. Zip extraction rejects
absolute paths, `..` traversal, Windows device names/alternate-stream
names, duplicate entries and symlinks.

Delete always requires `confirm:true`; a non-empty folder also requires
`recursive:true`. Filesystem roots, the signed-in user's home folder and
protected operating-system folder trees are refused outright. Copying or transferring symlinks and
other special filesystem entries is unsupported (a same-volume move can
rename a link itself). All file tools require `pc:control`, including
list/download, because direct filesystem access is control-level even when
it does not mutate anything.
### Moving files between your agent and the PC

Two paths, depending on how your agent connects:

**Remote (HTTPS / Tailscale Funnel).** Use `pc_file_upload` to send a file to the PC and `pc_file_download` to fetch one back. Content travels base64-encoded inside the MCP call, capped at **64 MiB** per file, and every transfer is verified with a SHA-256 checksum before it is accepted. Uploads default to `overwrite: false`, so an existing file is never clobbered unless you explicitly allow it.

**Local stdio bridge.** When the agent runs on the same machine (or another machine you fully trust) and talks to WinPod over the stdio bridge, pass `source_path` / `destination_path` instead of base64 content — the file is copied directly on disk, no encoding overhead.

Honest limits: there is no streaming or resume. A file either fits in one call (64 MiB remote cap) or it does not transfer; split larger files yourself. The local-path mode trusts the caller completely, so only use it with agents you would trust with your filesystem.

### Clipboard

`pc_clipboard_set` followed by `pc_key ctrl+v` is the reliable way to enter
long, multiline or non-keyboard Unicode text that `pc_type` handles slowly.
Clipboard tools are Unicode-text only for now; non-text clipboards report
`has_text:false` along with the formats actually present. Both directions
report the clipboard sequence number, which changes on every clipboard
update and can detect copy/paste progress. Both directions sit behind the `pc:clipboard`
capability because clipboards routinely carry secrets, truncate content at `max_bytes`
(default 256 KiB) with a SHA-256 of the full text, and can return metadata
only with `include_content:false`. Writes replace the whole clipboard and
join the screen-control lease, since pasting is part of interactive
control; a write that fails after emptying the clipboard reports
`unknown`. A clipboard that advertises text but whose owner fails to
render it (busy or exited copy source) comes back with a warning rather
than content.
`pc_process_list` needs the `pc:processes` scope (or the `pc:control`
umbrella): process inventory reveals user activity, so it is deliberately
not part of screen reading. Entries include pid, parent pid, exe name and
path, thread count, working-set memory and the visible windows each
process owns — enough to tell whether an app launched, is still alive or
spawned multiple processes. Protected or elevated processes appear with
`access_denied:true` and reduced fields rather than failing the list.
`pc_ui_tree` and `pc_ui_find` read the Windows UI Automation tree instead
of screenshots: control names, automation ids, types, exact bounding
rectangles in screen pixels, and enabled/focused/offscreen state. Bounds
are direct click targets and survive occlusion, themes, localization and
scaling, which makes tree-driven automation far less brittle than pixel
hunting. The tree is deliberately a separate `pc:ui` scope rather than
part of screen reading, because unlike a screenshot it can expose content
scrolled out of view or sitting in background tabs.
The `pc:control` umbrella includes `pc:ui`, consistent with its documented
all-capabilities-including-future meaning: an existing control token can
therefore read off-screen and background-tab content it could not see
before. That is intentional - the umbrella is explicitly the widest grant
and its consent text says so - but it is stated here plainly because the
widening is easy to miss. Snapshots are
explicitly ephemeral — paths are valid only within one response, so
re-read before acting. Known limits: because the tree is read cross-process through COM, a hung
application cannot answer its walk, so reads are time-boxed (10 seconds)
and then fail with `uia_timeout` rather than blocking; retries of a
still-hung window fail fast instead of piling up blocked threads.
Elevated applications yield reduced or no trees, and multi-DPI behavior
is validated on real desktops (see SECURITY.md).

## Limitations (v1)

- **UI Automation tree is read-only.** `pc_ui_tree` / `pc_ui_find` (scope `pc:ui`) expose the accessibility tree with mandatory password masking, but there is no UIA invoke/pattern action yet — clicking still goes through coordinates. 125%/150% DPI validation is still owed.
- **Primary display only for screenshots and mouse input.** Window
  coordinates use the Windows virtual desktop, so negative coordinates can
  be valid on multi-monitor systems, but the agent can only see and click
  the main monitor.
- **Locked screen = no control.** WinPod cannot unlock Windows, drive the
  lock screen, or click through UAC secure-desktop prompts. It reports
  `device_locked` instead.
- **The console is protected.** The pairing code is not kept on screen:
  it is shown only when needed for pairing and is wiped after use or a
  short timeout. While it is shown, screenshots refuse (`protected_ui`)
  if the console window is visible. Input always refuses while the
  console is in the foreground because the console accepts privileged
  control commands; clicks outside the console remain allowed so focus
  can be moved away. WinPod also attempts `WDA_EXCLUDEFROMCAPTURE` as
  extra hardening, but terminal/console-host ownership can make that
  unavailable, so keeping the code hidden is the primary protection.
- **Elevated/protected apps may refuse window operations.** WinPod runs
  without admin rights, so arranging or terminating an elevated app can
  fail with `permission_denied`.
- **Must stay running and logged in.** No Windows service, no auto-start
  (add a shortcut to `shell:startup` if you want it at sign-in). Sleep /
  hibernate pauses reachability until the PC wakes.
- **Unsigned exe.** SmartScreen warning on first run; some antivirus may
  ask. It is built from the source in this folder.
- No notifications or multi-monitor support. Clipboard is text-only (`pc_clipboard_get` / `pc_clipboard_set`); image and file clipboard formats are not supported.

## Build

```sh
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags="-s -w" -o winpod.exe .
```

Pure Go, no cgo: the Win32 backend is `syscall` + `unsafe` over
user32/gdi32/kernel32/shell32. A non-Windows build runs the same
OAuth/MCP server with a stub backend (`unsupported` tool errors), which is
how the test suite runs on Linux: `go vet ./... && go test ./...`.

## Connect your agent

WinPod prints your MCP URL when it goes LIVE, like
`https://winpod.<your-tailnet>.ts.net/mcp`. Point any MCP client that
supports Streamable HTTP + OAuth at it:

**Claude Code**

```bash
claude mcp add --transport http winpod https://winpod.<your-tailnet>.ts.net/mcp
```

**Cursor / VS Code / other JSON-config clients**

```json
{
  "mcpServers": {
    "winpod": {
      "url": "https://winpod.<your-tailnet>.ts.net/mcp"
    }
  }
}
```

The client opens a consent page; approve it there with the 6-digit pairing
code from the WinPod console. `pc:read` lets the agent look (screenshot,
windows, status); `pc:control` also lets it click, type, and open apps.
Clients can instead ask for only the fine-grained scopes they need (say
`pc:screen` + `pc:input` rather than the full umbrella); the consent page
shows precisely what each requested scope allows before you approve.
windows, status); `pc:control` also lets it click, type, open apps, arrange or close
windows, and explicitly terminate app processes.
windows, status); `pc:control` also lets it click, type, open apps, and
manage files.

## Local stdio mode (Claude Desktop / registries)

`winpod.exe --stdio` serves MCP over stdin/stdout instead of Tailscale
Funnel: no pairing code, no OAuth — the client that launches the process
is trusted with `pc:read` + `pc:control` (including filesystem access),
so only point a client you trust at it. Example client config:

```json
{
  "mcpServers": {
    "winpod": { "command": "C:\\path\\to\\winpod.exe", "args": ["--stdio"] }
  }
}
```

Logs go to stderr; stdout carries only JSON-RPC. Stdio does not use the
persistent OAuth state; it keeps its unused bookkeeping in a temporary
directory, so it can run alongside the networked server without affecting
pairing or revocation state. The repo `Dockerfile` builds a Linux stdio
binary for registry introspection (Glama); desktop tools report
`unsupported` off Windows.

## Security model

- The MCP endpoint is reachable over Tailscale Funnel, but every request
  needs an OAuth token. Pairing requires the 6-digit code shown only in
  the WinPod console on the PC itself — an agent cannot pair itself.
- Tokens are stored hashed; the pairing code rotates every run and after
  every successful pairing.
- Scopes are enforced server-side at tool dispatch: a token can only ever
  reach the capability families it was approved for — `pc:read` expands to
  screen reading only, and fine-grained scopes like `pc:input` or
  `pc:files` never imply one another.
- Scopes are enforced server-side: a `pc:read` token cannot click, type, or
  manipulate windows.
- Scopes are enforced server-side: a `pc:read` token cannot click, type,
  or use the filesystem tools.
- The pairing code is hidden by default, shown only when needed, and
  wiped from the console after approval or a short timeout. While it is
  visible, screenshots refuse if the console is visible; input refuses
  while the console is focused because it accepts privileged commands.
  WinPod also attempts `WDA_EXCLUDEFROMCAPTURE` as defense in depth, but
  does not rely on it because terminal/console-host ownership can make it
  unavailable. (This hole was caught in review by
  [HyunSeob](https://github.com/HyunSeob), DroidPod's maintainer — thank
  you.)
- WinPod cannot drive a locked screen or UAC prompts, by design.

Found a security issue? See [SECURITY.md](SECURITY.md).

## Contributing

Issues and PRs welcome — see [CONTRIBUTING.md](CONTRIBUTING.md). If WinPod
gave a spare laptop a second life, a star helps other agent builders
find it. ⭐

## License / attribution

MIT, same as DroidPod. This is a port of
[HyunSeob/droidpod](https://github.com/HyunSeob/droidpod)'s `tsfunnel`
(© 2026 HyunSeob; see `LICENSE`). Not an official DroidPod release.
