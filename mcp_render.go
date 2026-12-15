package main

import (
	"bytes"
	"encoding/json"
	"sort"
)

// errorHints tell the agent what to do next for each error_code.
var errorHints = map[string]string{
	"busy":               "Another client or input is using the PC. Wait briefly (see retry_after_ms or pc_status), then retry.",
	"device_locked":      "WinPod cannot unlock the PC. Ask the user to unlock it.",
	"screen_off":         "No primary display was found. Ask the user to check the PC's display is on.",
	"app_not_found":      "Check the app name, or pass a full path to the .exe. pc_list_windows shows what is already open.",
	"invalid_argument":   "Fix the arguments named in the error and retry; nothing was sent.",
	"insufficient_scope": "Nothing was sent. This connection was not approved for the named capability scope. To widen it, the user has to remove the WinPod server from this client, add it again and approve it with the missing scope (or pc:control for full access).",
	"protected_ui":       "The WinPod console is protected: it accepts privileged control commands and may show the pairing code. While it is in the foreground, click another window first - clicks outside the console are allowed - or ask the user to minimize it. While it is only visible with the code shown, wait for the code to hide or minimize the console.",
	"paused":             "WinPod is paused on the PC. Ask the user to type \"resume\" in the WinPod console window.",
	"unsupported":        "This WinPod build is not running on Windows, so it cannot drive a desktop.",
	"input_failed":       "The input may not have been delivered. Check pc_screenshot and pc_status.last_actions before retrying.",
	"screenshot_failed":  "Retry once; if it keeps failing, check pc_status for a locked screen or missing display.",

	"window_not_found":                "The window is missing or the handle is stale. Call pc_list_windows and target a fresh handle.",
	"ambiguous_window":                "More than one window matches. Choose the exact handle from candidates or a fresh pc_list_windows result.",
	"permission_denied":               "Windows denied access. The target application may be elevated or protected; ask the user to close or arrange it manually.",
	"window_action_failed":            "Windows rejected the window operation. Refresh pc_list_windows and inspect the target state before retrying.",
	"focus_denied":                    "Windows refused foreground activation. Wait for active menus or user input to finish, refresh pc_list_windows, then retry; a protected or elevated app may need user action.",
	"process_not_found":               "The process exited before termination. Refresh pc_list_windows rather than retrying the stale target.",
	"process_termination_failed":      "Windows rejected forceful termination. The process may be protected or already exiting; inspect pc_list_windows before retrying.",
	"terminate_confirmation_required": "Nothing was terminated. Set confirm:true only when forcefully killing the whole process and possible data loss are intended.",
	"self_preservation":               "WinPod refuses to close or terminate itself because that would stop remote control. Target another window.",
	"dangerous_process":               "WinPod refuses to forcefully terminate critical Windows processes. Use a normal close request where applicable, or ask the user.",
}

const unknownHint = "The input may have been delivered. Check pc_screenshot and pc_status.last_actions before retrying."

func addHint(m map[string]any, code string) {
	if _, has := m["hint"]; has {
		return
	}
	if h, ok := errorHints[code]; ok {
		m["hint"] = h
	} else if m["outcome"] == outcomeUnknown {
		m["hint"] = unknownHint
	}
}

// compactJSON marshals without indentation or HTML escaping: tool results are
// read by a model, where every byte of padding is paid for in tokens.
func compactJSON(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte("null")
	}
	return bytes.TrimRight(b.Bytes(), "\n")
}

var (
	leadKeys = []string{"outcome", "error_code", "error", "hint"}
	tailKeys = []string{"candidates", "windows", "last_actions"}
)

// marshalResult writes the verdict first and the bulky parts last.
func marshalResult(m map[string]any) string {
	placed := map[string]bool{}
	for _, k := range leadKeys {
		placed[k] = true
	}
	for _, k := range tailKeys {
		placed[k] = true
	}
	var middle []string
	for k := range m {
		if !placed[k] {
			middle = append(middle, k)
		}
	}
	sort.Strings(middle)

	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	for _, group := range [][]string{leadKeys, middle, tailKeys} {
		for _, k := range group {
			v, ok := m[k]
			if !ok {
				continue
			}
			if !first {
				b.WriteByte(',')
			}
			first = false
			b.Write(compactJSON(k))
			b.WriteByte(':')
			b.Write(compactJSON(v))
		}
	}
	b.WriteByte('}')
	return b.String()
}

// renderToolResult turns a backend result into the tool's text. A result
// that carries an error_code is a tool error.
func renderToolResult(raw json.RawMessage) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		var buf bytes.Buffer
		if json.Compact(&buf, raw) == nil {
			return buf.String(), false
		}
		return string(raw), false
	}
	isError := false
	if code, _ := m["error_code"].(string); code != "" {
		isError = true
		addHint(m, code)
	}
	return marshalResult(m), isError
}
