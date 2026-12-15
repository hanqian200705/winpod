package main

// mcpInstructions is sent once at initialize; keep it within 150 words.
const mcpInstructions = "WinPod drives a real Windows PC. " +
	"There is no accessibility tree: see the screen with pc_screenshot, then act with pc_click x/y in screen pixels (the screenshot reports screen_width/height and image_width/height, so scale image points back to screen pixels). " +
	"Control tools return `outcome`: `sent` (delivered once), `not_sent` (rejected before delivery; fix the `error_code`/`hint`, then retry) or `unknown` (may have been delivered: check pc_screenshot or pc_status.last_actions first, never blindly resend). " +
	"pc_type types at the current focus and does not replace existing text; select or clear the field first (pc_click, pc_key ctrl+a). " +
	"Use pc_wait and pc_list_windows instead of polling screenshots. " +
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
	"pc_screenshot":    {"screenshot", false, scopeScreen, screenRead},
	"pc_list_windows":  {"list_windows", false, scopeScreen, screenNone},
	"pc_wait":          {"wait", false, scopeScreen, screenRead},
	"pc_click":         {"click", true, scopeInput, screenControl},
	"pc_type":          {"type", true, scopeInput, screenControl},
	"pc_key":           {"key", true, scopeInput, screenControl},
	"pc_scroll":        {"scroll", true, scopeInput, screenControl},
	"pc_open_app":      {"open_app", true, scopeInput, screenControl},
	"pc_open_url":      {"open_url", true, scopeInput, screenControl},
	"pc_file_list":     {"file_list", false, scopeFiles, screenNone},
	"pc_file_copy":     {"file_copy", true, scopeFiles, screenNone},
	"pc_file_move":     {"file_move", true, scopeFiles, screenNone},
	"pc_file_rename":   {"file_rename", true, scopeFiles, screenNone},
	"pc_file_delete":   {"file_delete", true, scopeFiles, screenNone},
	"pc_file_upload":   {"file_upload", true, scopeFiles, screenNone},
	"pc_file_download": {"file_download", false, scopeFiles, screenNone},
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
		"name":        "pc_file_list",
		"description": "List entries in one directory on the PC. Requires pc:control because filesystem access is control-level. Paths must be absolute. Returns name, path, type (file/directory/other), size for files and modified_ms, with truncation past max_entries.",
		"inputSchema": schema([]string{"path"}, map[string]any{
			"path":        prop("string", "Absolute directory path on the remote PC."),
			"max_entries": prop("integer", "Default 500, maximum 5000."),
		}),
	},
	{
		"name":        "pc_file_copy",
		"description": "Copy a file or folder to destination_path, which is the final target path rather than just its parent. overwrite:false (default) fails if the target exists; overwrite:true replaces conflicting files and merges folders without deleting extra destination files. Symlinks/reparse points are not copied. The whole source is validated before copying starts.",
		"inputSchema": schema([]string{"source_path", "destination_path"}, map[string]any{
			"source_path":      prop("string", "Absolute source file or folder path."),
			"destination_path": prop("string", "Absolute final target path."),
			"overwrite":        prop("boolean", "Replace conflicting files / merge folders."),
			"create_parents":   prop("boolean", "Create missing destination parent folders."),
		}),
	},
	{
		"name":        "pc_file_move",
		"description": "Move a file or folder to destination_path, including across drives when needed. overwrite:false (default) fails if the target exists. overwrite:true can replace an existing file, but existing folders are never overwritten or merged. Symlinks/reparse points are not supported by the cross-drive fallback.",
		"inputSchema": schema([]string{"source_path", "destination_path"}, map[string]any{
			"source_path":      prop("string", "Absolute source file or folder path."),
			"destination_path": prop("string", "Absolute final target path."),
			"overwrite":        prop("boolean", "Replace an existing target file."),
			"create_parents":   prop("boolean", "Create missing destination parent folders."),
		}),
	},
	{
		"name":        "pc_file_rename",
		"description": "Rename a file or folder within its current folder. new_name must be only the new base name, not a path. overwrite:false (default) fails if that name already exists; overwrite:true can replace an existing file but not a folder.",
		"inputSchema": schema([]string{"path", "new_name"}, map[string]any{
			"path":      prop("string", "Absolute path of the file or folder to rename."),
			"new_name":  prop("string", "New base name, without slashes."),
			"overwrite": prop("boolean", "Replace an existing target file."),
		}),
	},
	{
		"name":        "pc_file_delete",
		"description": "Delete a file or folder. This is destructive: confirm:true is always required, and a non-empty folder also requires recursive:true. Filesystem roots, the user's home folder and protected operating-system paths are refused. Returns how many entries were removed.",
		"inputSchema": schema([]string{"path", "confirm"}, map[string]any{
			"path":      prop("string", "Absolute file or folder path."),
			"recursive": prop("boolean", "Required when deleting a non-empty folder."),
			"confirm":   prop("boolean", "Must be true; confirms destructive deletion."),
		}),
	},
	{
		"name":        "pc_file_upload",
		"description": "Upload one file or one folder to the PC. Provide exactly one source: content_base64 (raw file bytes) or archive_base64 (a zip archive whose contents become the folder at destination_path) for inline transfers, or source_path / source_archive_path (a file or zip archive already on the PC) to avoid base64 round-trips when the content is local. Maximum decoded transfer size is 64 MiB. overwrite:false (default) conflicts if destination_path exists; overwrite:true replaces files and merges folder contents without deleting extras. Zip extraction rejects traversal paths and symlinks. create_parents defaults to true.",
		"inputSchema": schema([]string{"destination_path"}, map[string]any{
			"destination_path":    prop("string", "Absolute final target path."),
			"content_base64":      prop("string", "Standard base64 bytes for a single file."),
			"archive_base64":      prop("string", "Standard base64 zip archive for a folder."),
			"source_path":         prop("string", "Absolute path of a file already on the PC, uploaded as a single file instead of content_base64."),
			"source_archive_path": prop("string", "Absolute path of a zip archive already on the PC, extracted as a folder instead of archive_base64."),
			"overwrite":           prop("boolean", "Replace files / merge folder contents."),
			"create_parents":      prop("boolean", "Create missing parent folders (default true)."),
		}),
	},
	{
		"name":        "pc_file_download",
		"description": "Download a file or folder from the PC. Files return content_base64; folders are zipped recursively and return archive_base64. With destination_path the file (or zip archive for a folder) is instead written atomically to that path on the PC and no base64 content is returned, which avoids large inline transfers when the MCP client shares the filesystem. The default decoded size limit is 4 MiB; max_bytes can raise it to 64 MiB. Symlinks/reparse points are unsupported. Returns sha256 for integrity verification.",
		"inputSchema": schema([]string{"path"}, map[string]any{
			"path":             prop("string", "Absolute file or folder path."),
			"max_bytes":        prop("integer", "Decoded transfer-size limit: default 4 MiB, maximum 64 MiB."),
			"destination_path": prop("string", "Absolute path on the PC to write the file or zip archive to instead of returning base64."),
			"overwrite":        prop("boolean", "Replace an existing destination file."),
			"create_parents":   prop("boolean", "Create missing destination parent folders (default true)."),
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
