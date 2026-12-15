package main

// mcpInstructions is sent once at initialize; keep it within 150 words.
const mcpInstructions = "WinPod drives a real Windows PC. " +
	"There is no accessibility tree: see the screen with pc_screenshot, then act with pc_click x/y in screen pixels (the screenshot reports screen_width/height and image_width/height, so scale image points back to screen pixels). " +
	"Control tools return `outcome`: `sent` (delivered once), `not_sent` (rejected before delivery; fix the `error_code`/`hint`, then retry) or `unknown` (may have been delivered: check pc_screenshot or pc_status.last_actions first, never blindly resend). " +
	"pc_type types at the current focus and does not replace existing text; select or clear the field first (pc_click, pc_key ctrl+a). " +
	"Use pc_wait and pc_list_windows instead of polling screenshots. " +
	"Use pc_window_* tools with window handles for state and placement instead of dragging title bars. " +
	"Use pc_window_focus before typing into a specific background window. " +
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
	"pc_status":       {"status", false, scopeScreen, screenNone},
	"pc_screenshot":   {"screenshot", false, scopeScreen, screenRead},
	"pc_list_windows": {"list_windows", false, scopeScreen, screenNone},
	"pc_wait":         {"wait", false, scopeScreen, screenRead},
	"pc_click":        {"click", true, scopeInput, screenControl},
	"pc_type":         {"type", true, scopeInput, screenControl},
	"pc_key":          {"key", true, scopeInput, screenControl},
	"pc_scroll":       {"scroll", true, scopeInput, screenControl},
	"pc_open_app":     {"open_app", true, scopeInput, screenControl},
	"pc_open_url":     {"open_url", true, scopeInput, screenControl},
        "pc_window_maximize":  {windowMaximize, true, scopeWindows, screenControl},
        "pc_window_minimize":  {windowMinimize, true, scopeWindows, screenControl},
        "pc_window_move":      {windowMove, true, scopeWindows, screenControl},
        "pc_window_resize":    {windowResize, true, scopeWindows, screenControl},
        "pc_window_close":     {windowClose, true, scopeWindows, screenControl},
        "pc_window_terminate": {windowTerminate, true, scopeWindows, screenControl},
        "pc_window_focus":     {windowFocus, true, scopeWindows, screenControl},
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

func windowTargetProps(extra map[string]any) map[string]any {
	props := map[string]any{
		"handle": prop("string", "Exact window handle returned by pc_list_windows (preferred, for example \"0x120af\"). Handles are stable only while that window exists. May be combined with pid/title as an extra check, especially before close or terminate."),
		"pid":    prop("integer", "Process ID from pc_list_windows. With no handle, pid alone or pid plus title may be used; a unique match is required."),
		"title":  prop("string", "Case-insensitive window title substring from pc_list_windows. Ambiguous matches are rejected; use handle for exact targeting."),
	}
	for k, v := range extra {
		props[k] = v
	}
	return props
}

var mcpTools = []map[string]any{
	{
		"name":        "pc_status",
		"description": "PC state: hostname, os_version, screen_size, is_locked, cursor position, foreground window (handle, title, process, pid), network_mode, funnel_ready, tailscale_online, screen_lease (present while a client holds the screen lease), issues[] when something needs the user (e.g. the PC is locked), and last_actions (the 5 most recent inputs with their outcome). Read last_actions after an `unknown` outcome before retrying.",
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
		"description": "Visible top-level windows: handle, title, process name, pid, bounds [left,top,right,bottom] in screen pixels, minimized/maximized state, and which one is in the foreground. Use handle with the pc_window_* tools; it is stable only while that window exists.",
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
	{
		"name":        "pc_window_focus",
		"description": "Activate one visible top-level window and bring it to the foreground before keyboard or mouse input. Target it with handle (preferred), or uniquely with pid and/or title. Minimized windows are restored first. Windows can refuse foreground activation while menus are active or a protected/elevated app has focus; the result reports verified focus state.",
		"inputSchema": schema(nil, windowTargetProps(nil)),
	},
	{
		"name":        "pc_window_maximize",
		"description": "Maximize one visible top-level window. Target it with the exact handle from pc_list_windows (preferred), or uniquely with pid and/or title. Returns the before/after state and verified:false if the application does not reach the requested state.",
		"inputSchema": schema(nil, windowTargetProps(nil)),
	},
	{
		"name":        "pc_window_minimize",
		"description": "Minimize one visible top-level window. Target it with the exact handle from pc_list_windows (preferred), or uniquely with pid and/or title. This can minimize the WinPod console safely, but cannot close or terminate WinPod itself.",
		"inputSchema": schema(nil, windowTargetProps(nil)),
	},
	{
		"name":        "pc_window_move",
		"description": "Move one visible top-level window to x/y screen coordinates, keeping its current size. Minimized or maximized windows are restored first because Windows cannot otherwise reposition them. Target with handle (preferred), or uniquely with pid and/or title.",
		"inputSchema": schema([]string{"x", "y"}, windowTargetProps(map[string]any{
			"x": prop("integer", "New left edge in screen pixels (-32000 to 32000; negative values are valid on multi-monitor systems)."),
			"y": prop("integer", "New top edge in screen pixels (-32000 to 32000)."),
		})),
	},
	{
		"name":        "pc_window_resize",
		"description": "Resize one visible top-level window to width/height in screen pixels, keeping its current position. Minimized or maximized windows are restored first. Applications may enforce minimum, maximum, or fixed sizes; verified:false means the requested size did not stick.",
		"inputSchema": schema([]string{"width", "height"}, windowTargetProps(map[string]any{
			"width":  prop("integer", "New width in screen pixels (1-10000)."),
			"height": prop("integer", "New height in screen pixels (1-10000)."),
		})),
	},
	{
		"name":        "pc_window_close",
		"description": "Ask one window to close normally by sending WM_CLOSE. This is cooperative: the application may save, show an unsaved-work prompt, or ignore it. closed:true means the window was gone shortly after the request. This is never a forceful kill; use pc_window_terminate only when process termination is intended.",
		"inputSchema": schema(nil, windowTargetProps(nil)),
	},
	{
		"name":        "pc_window_terminate",
		"description": "Forcefully terminate the entire process that owns the target window. This is separate from pc_window_close, can discard unsaved data in every window of that process, and requires confirm:true. Critical Windows processes and WinPod itself are refused.",
		"inputSchema": schema([]string{"confirm"}, windowTargetProps(map[string]any{
			"confirm": prop("boolean", "Must be true to confirm forceful process termination and possible data loss."),
		})),
	},
}
