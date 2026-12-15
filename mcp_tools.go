package main

// mcpInstructions is sent once at initialize; keep it within 150 words.
const mcpInstructions = "WinPod drives a real Windows PC. " +
	"There is no accessibility tree: see the screen with pc_screenshot, then act with pc_click x/y in screen pixels (the screenshot reports screen_width/height and image_width/height, so scale image points back to screen pixels). " +
	"Input tools return `outcome`: `sent` (delivered once), `not_sent` (rejected before delivery; fix the `error_code`/`hint`, then retry) or `unknown` (may have been delivered: check pc_screenshot or pc_status.last_actions first, never blindly resend). " +
	"pc_type types at the current focus and does not replace existing text; select or clear the field first (pc_click, pc_key ctrl+a). " +
	"Use pc_wait and pc_list_windows instead of polling screenshots. " +
	"For long or multiline text prefer pc_clipboard_set followed by pc_key ctrl+v over pc_type. " +
	"A locked PC cannot be driven; ask the user to unlock it."

type toolSpec struct {
	action   string
	mutating bool
	// capability is the fine-grained scope family the tool belongs to.
	// Server-side enforcement checks it against the token's scope, so a
	// client approved for one family cannot reach another family's tools
	// even though it can see them in code or documentation.
	capability string
	screen     screenUse
}

var toolActions = map[string]toolSpec{
	"pc_status":        {"status", false, scopeScreen, screenNone},
	"pc_system_info":   {"system_info", false, scopeSystem, screenNone},
	"pc_screenshot":    {"screenshot", false, scopeScreen, screenRead},
	"pc_list_windows":  {"list_windows", false, scopeScreen, screenNone},
	"pc_wait":          {"wait", false, scopeScreen, screenRead},
	"pc_click":         {"click", true, scopeInput, screenControl},
	"pc_type":          {"type", true, scopeInput, screenControl},
	"pc_key":           {"key", true, scopeInput, screenControl},
	"pc_scroll":        {"scroll", true, scopeInput, screenControl},
	"pc_open_app":      {"open_app", true, scopeInput, screenControl},
	"pc_open_url":      {"open_url", true, scopeInput, screenControl},
	"pc_clipboard_get": {"clipboard_get", false, scopeClipboard, screenNone},
	"pc_clipboard_set": {"clipboard_set", true, scopeClipboard, screenControl},
	"pc_process_list":  {"process_list", false, scopeProcesses, screenNone},
}

// toolsForScope is the tool list for a token: exactly the families its
// scope allows, nothing more. Hiding what a token cannot call is what
// keeps narrow-scope clients honest, but the list is only a convenience -
// the same check runs again at dispatch time.
func toolsForScope(storedScope string) []map[string]any {
	var out []map[string]any
	for _, tool := range mcpTools {
		name, _ := tool["name"].(string)
		if spec, ok := toolActions[name]; ok && capabilityAllowed(storedScope, spec.capability) {
			out = append(out, tool)
		}
	}
	return out
}

func schema(required []string, props map[string]any) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func prop(typ, desc string) map[string]any {
	p := map[string]any{"type": typ}
	if desc != "" {
		p["description"] = desc
	}
	return p
}

func enumProp(desc string, values ...string) map[string]any {
	p := prop("string", desc)
	p["enum"] = values
	return p
}

var mcpTools = []map[string]any{
	{
		"name":        "pc_status",
		"description": "PC state: hostname, os_version, screen_size, is_locked, cursor position, foreground window (title, process, pid), network_mode, funnel_ready, tailscale_online, screen_lease (present while a client holds the screen lease), issues[] when something needs the user (e.g. the PC is locked), and last_actions (the 5 most recent inputs with their outcome). Read last_actions after an `unknown` outcome before retrying.",
		"inputSchema": schema(nil, map[string]any{}),
	},
	{
		"name":        "pc_system_info",
		"description": "Detailed host information: Windows name/build/display_version, CPU model and logical cores, memory total/available/in-use, uptime, per-fixed-drive free space, network interfaces with addresses, and the monitor topology (count, per-monitor bounds/work area in screen pixels, DPI scale). Also explains how displays map to the coordinate space pc_click/pc_screenshot use. Requires the pc:system scope: hardware details, drive layout and network interfaces are host reconnaissance, so pc:read alone does not reach it.",
		"inputSchema": schema(nil, map[string]any{}),
	},
	{
		"name":        "pc_screenshot",
		"description": "JPEG of the primary display. This is how you see the screen: there is no accessibility tree. The result reports screen_width/height and image_width/height; pc_click x/y are screen pixels, so scale a point seen in the image by screen/image size. Refused while the PC is locked or the WinPod console is in the foreground.",
		"inputSchema": schema(nil, map[string]any{
			"max_width": prop("integer", "Max width in pixels (default 1280, 320-1920)."),
			"quality":   prop("integer", "JPEG quality 30-95 (default 75)."),
		}),
	},
	{
		"name":        "pc_list_windows",
		"description": "Visible top-level windows: title, process name, pid, bounds [left,top,right,bottom] in screen pixels, and which one is in the foreground.",
		"inputSchema": schema(nil, map[string]any{}),
	},
	{
		"name":        "pc_wait",
		"description": "Wait up to timeout_ms until a window whose title contains text exists, then report matched and the foreground window. matched:false with budget_exhausted:true means it timed out. Use this instead of polling pc_list_windows or pc_screenshot.",
		"inputSchema": schema(nil, map[string]any{
			"text":       prop("string", "Window title substring that must exist."),
			"timeout_ms": prop("integer", "Default 5000, max 10000."),
		}),
	},
	{
		"name":        "pc_clipboard_get",
		"description": "Read the PC clipboard. Requires the pc:clipboard scope because clipboard contents often hold secrets. Returns has_text, the present clipboard formats, the clipboard sequence number (changes on every clipboard update, useful for detecting copy/paste progress), and for text the full length in chars/bytes plus a SHA-256. Content is included by default up to max_bytes with a truncated flag; include_content:false returns metadata only. Non-text clipboards report has_text:false with the format list.",
		"inputSchema": schema(nil, map[string]any{
			"max_bytes":       prop("integer", "Returned-text limit in UTF-8 bytes: default 256 KiB, maximum 4 MiB."),
			"include_content": prop("boolean", "Include the clipboard text (default true). Set false for a metadata-only check."),
		}),
	},
	{
		"name":        "pc_clipboard_set",
		"description": "Replace the PC clipboard with Unicode text. This is how you paste long or complex text: set the clipboard, click the target field, then pc_key ctrl+v. Takes part in the screen-control lease because pasting is part of interactive control. Maximum text size is 4 MiB. Returns the new clipboard sequence number.",
		"inputSchema": schema([]string{"text"}, map[string]any{
			"text": prop("string", "Unicode text to place on the clipboard; may be empty."),
		}),
	},
	{
		"name":        "pc_process_list",
		"description": "List running processes on the PC: pid, parent pid, exe name and path, thread count, working-set memory, plus the count and titles of their visible windows. Use it to tell whether an app launched, is still alive, hung or spawned multiple processes. Protected or elevated processes show access_denied:true with reduced fields instead of failing the list. Requires the pc:processes scope (or pc:control).",
		"inputSchema": schema(nil, map[string]any{
			"name":        prop("string", "Case-insensitive exe name substring filter."),
			"pid":         prop("integer", "Only this process id."),
			"has_windows": prop("boolean", "Keep only processes with (true) or without (false) visible windows."),
			"max_entries": prop("integer", "Default 500, maximum 5000."),
		}),
	},
	{
		"name":        "pc_click",
		"description": "Move the mouse to x/y (screen pixels, as reported by pc_status.screen_size) and click, delivered exactly once. Returns the foreground window after a short settle.",
		"inputSchema": schema([]string{"x", "y"}, map[string]any{
			"x":            prop("integer", ""),
			"y":            prop("integer", ""),
			"button":       enumProp("Default left.", "left", "right", "middle"),
			"double_click": prop("boolean", ""),
		}),
	},
	{
		"name":        "pc_type",
		"description": "Type text at the current keyboard focus (any Unicode text, sent as Unicode key events). Existing text is NOT replaced: click the field first, and clear it with pc_key ctrl+a then Backspace if needed. submit:true presses Enter after typing; text may be omitted to submit only.",
		"inputSchema": schema(nil, map[string]any{
			"text":   prop("string", "Text to enter. Optional when submit is true."),
			"submit": prop("boolean", "Press Enter after typing."),
		}),
	},
	{
		"name":        "pc_key",
		"description": "Press a key or combo, e.g. \"enter\", \"esc\", \"ctrl+c\", \"alt+tab\", \"win\", \"ctrl+shift+esc\", \"f5\". Letters, digits and punctuation work as single keys; named keys include tab, space, backspace, delete, home, end, pageup, pagedown, arrows and f1-f12.",
		"inputSchema": schema([]string{"key"}, map[string]any{
			"key": prop("string", ""),
		}),
	},
	{
		"name":        "pc_scroll",
		"description": "Mouse-wheel scroll at x/y (default: current cursor position). delta is in wheel notches: negative scrolls down (content up), positive scrolls up; or use direction. horizontal:true scrolls sideways.",
		"inputSchema": schema(nil, map[string]any{
			"x":          prop("integer", "Default: cursor position."),
			"y":          prop("integer", ""),
			"delta":      prop("integer", "Wheel notches, e.g. -3 for three notches down. Overrides direction."),
			"direction":  enumProp("Default down (3 notches).", "down", "up", "left", "right"),
			"horizontal": prop("boolean", ""),
		}),
	},
	{
		"name":        "pc_open_app",
		"description": "Launch an app by name or path through the Windows shell (e.g. \"notepad\", \"chrome\", \"C:\\\\Program Files\\\\...\\\\app.exe\", optionally with arguments after the program name) and report the foreground window once it settles. A locked PC gives not_sent / device_locked.",
		"inputSchema": schema([]string{"app"}, map[string]any{
			"app": prop("string", ""),
		}),
	},
	{
		"name":        "pc_open_url",
		"description": "Open an http(s) URL in the PC's default browser and report the foreground window once it settles.",
		"inputSchema": schema([]string{"url"}, map[string]any{
			"url": prop("string", ""),
		}),
	},
}
