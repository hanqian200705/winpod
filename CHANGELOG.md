# Changelog

## Unreleased

- Fixed a scope-widening hole in the browser authorization flow: a request
  naming only unknown scopes was silently normalized to full access, so a
  client that believed it had narrowed its grant held the widest one. Such
  requests are now rejected like the device flow already rejects them.
  Mixed requests keep dropping unknown values (the grant never exceeds a
  named scope) and a missing scope keeps its legacy behavior.

- Added `pc_process_list`: process inventory with pid/parent, exe path,
  memory, thread count and per-process window correlation, filtered by
  name/pid/window presence. Requires the new `pc:processes` scope.
- Added `pc_ui_tree` and `pc_ui_find`: read-only UI Automation tree
  access with names, automation ids, control types, exact screen-pixel
  bounds and control state, bounded in depth and node count. Implemented
  as raw COM vtable calls so the no-cgo single-binary build is unchanged.
  Uses a new `pc:ui` scope because the tree can expose content that is
  scrolled out of view.
- Added fine-grained capability scopes (`pc:screen`, `pc:input`,
  `pc:windows`, `pc:files`, `pc:clipboard`, `pc:processes`, `pc:system`) so
  clients can request only the tool families they need. Enforcement is
  server-side at dispatch time, the consent page describes each grant in
  plain words, and the legacy scopes keep their meaning: `pc:read` remains
  exactly screen reading, `pc:control` remains the full-control umbrella
  covering everything added later.
- Add explicit window-manipulation tools: `pc_window_maximize`,
  `pc_window_minimize`, `pc_window_move`, `pc_window_resize`,
  `pc_window_close`, and `pc_window_terminate`.
- Add explicit window-manipulation tools: `pc_window_focus`,
  `pc_window_maximize`, `pc_window_minimize`, `pc_window_move`,
  `pc_window_resize`, `pc_window_close`, and `pc_window_terminate`.
- `pc_list_windows` and foreground-window summaries now expose a hexadecimal
  window handle plus maximized state. Window tools prefer exact handles and
  reject ambiguous PID/title matches with candidates.
- Normal close is a cooperative `WM_CLOSE`; forceful termination is separate,
  requires `confirm:true`, is explicitly process-wide, and refuses
  WinPod itself or critical Windows processes.
- Window focus and placement results include before/after state and
  verification so fixed-size, foreground-locked, or uncooperative applications
  are visible instead of silently assumed successful.
- Added remote filesystem tools under the new `pc:files` capability scope: directory listing,
  copy/move/rename/delete, and file/folder upload/download. Folder transfer
  uses zip+base64 archives; destructive deletes require explicit confirmation
  and recursive opt-in, and core filesystem paths are protected.
- Uploads can alternatively read from `source_path`/`source_archive_path`
  and downloads can write to `destination_path` on the PC, so transfers
  involving content already local to the machine avoid base64 round-trips
  through the MCP channel.
- Added clipboard tools behind the `pc:clipboard` capability: `pc_clipboard_get` reads clipboard
  text with length/SHA-256 metadata, format listing and the clipboard
  sequence number; `pc_clipboard_set` replaces the clipboard with Unicode
  text, making long or complex input a set-plus-paste workflow instead of
  keystroke typing.
- Added `pc_system_info` behind the reserved `pc:system` capability: Windows name/build/display_version,
  CPU model and core count, memory total/available/in-use, uptime,
  per-fixed-drive free space, network interfaces, and monitor topology
  (bounds, work area, DPI scale) with a note on how displays map to the
  input coordinate space.

## v0.1.0 — 2026-12-13

First public release.

- Single `winpod.exe` (no install, no admin) embedding Tailscale Funnel.
- MCP (Streamable HTTP) server with OAuth device-flow pairing; 6-digit
  console pairing code, rotating every run and after each pairing.
- Tools: `pc_status`, `pc_screenshot`, `pc_list_windows`, `pc_wait`,
  `pc_click`, `pc_type`, `pc_key`, `pc_scroll`, `pc_open_app`,
  `pc_open_url`.
- `pc:read` / `pc:control` scopes enforced server-side.
- Console excluded from screen capture (`WDA_EXCLUDEFROMCAPTURE`) so the
  pairing code cannot leak via screenshot — fix for an issue caught in
  review by HyunSeob (DroidPod maintainer).
- Verified live on an ASUS E410, Windows 10 Home (build 19045).
