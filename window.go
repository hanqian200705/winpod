package main

// Window manipulation shared by the MCP dispatch layer and the platform
// backends. The resolver is deliberately conservative: an ambiguous title or
// PID match is safer as an error than as an action on the wrong window.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	windowFocus     = "window_focus"
	windowMaximize  = "window_maximize"
	windowMinimize  = "window_minimize"
	windowMove      = "window_move"
	windowResize    = "window_resize"
	windowClose     = "window_close"
	windowTerminate = "window_terminate"
)

type windowTarget struct {
	HandleText string
	Handle     uintptr
	PID        int
	Title      string
}

func (t windowTarget) describe() string {
	parts := []string{}
	if t.HandleText != "" {
		parts = append(parts, "handle "+t.HandleText)
	} else if t.Handle != 0 {
		parts = append(parts, "handle "+formatWindowHandle(t.Handle))
	}
	if t.PID != 0 {
		parts = append(parts, fmt.Sprintf("pid %d", t.PID))
	}
	if t.Title != "" {
		parts = append(parts, fmt.Sprintf("title containing %q", t.Title))
	}
	return strings.Join(parts, ", ")
}

func integerValue(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if n != float64(int(n)) || n > 1<<30 || n < -(1<<30) {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	case json.Number:
		i, err := strconv.Atoi(n.String())
		return i, err == nil
	}
	return 0, false
}

func parseWindowHandle(text string) (uintptr, error) {
	s := strings.TrimSpace(strings.ToLower(text))
	if s == "" {
		return 0, fmt.Errorf("empty handle")
	}
	base := 10
	if strings.HasPrefix(s, "0x") {
		base = 16
		s = strings.TrimPrefix(s, "0x")
	}
	if s == "" || strings.HasPrefix(s, "-") {
		return 0, fmt.Errorf("invalid handle")
	}
	n, err := strconv.ParseUint(s, base, 64)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("invalid handle")
	}
	return uintptr(n), nil
}

func formatWindowHandle(hwnd uintptr) string {
	return fmt.Sprintf("0x%x", hwnd)
}

func parseWindowTarget(args map[string]any) (windowTarget, error) {
	var t windowTarget
	t.HandleText = strings.TrimSpace(argString(args, "handle"))
	if t.HandleText != "" {
		h, err := parseWindowHandle(t.HandleText)
		if err != nil {
			return t, notSent("invalid_argument", "handle must be the nonzero hexadecimal or decimal window handle returned by pc_list_windows")
		}
		t.Handle = h
	}
	if raw, present := args["pid"]; present {
		pid, ok := integerValue(raw)
		if !ok || pid <= 0 {
			return t, notSent("invalid_argument", "pid must be a positive integer")
		}
		t.PID = pid
	}
	t.Title = strings.TrimSpace(argString(args, "title"))
	if t.Handle == 0 && t.PID == 0 && t.Title == "" {
		return t, notSent("invalid_argument", "target the window with handle from pc_list_windows, or with pid and/or title")
	}
	return t, nil
}

func requiredWindowInt(args map[string]any, key string, minimum, maximum int) (int, error) {
	raw, present := args[key]
	if !present {
		return 0, notSent("invalid_argument", "%s is required", key)
	}
	n, ok := integerValue(raw)
	if !ok || n < minimum || n > maximum {
		return 0, notSent("invalid_argument", "%s must be an integer from %d to %d", key, minimum, maximum)
	}
	return n, nil
}

func validateWindowOperationArgs(action string, args map[string]any) (x, y, width, height int, err error) {
	switch action {
	case windowMove:
		x, err = requiredWindowInt(args, "x", -32000, 32000)
		if err != nil {
			return
		}
		y, err = requiredWindowInt(args, "y", -32000, 32000)
	case windowResize:
		width, err = requiredWindowInt(args, "width", 1, 10000)
		if err != nil {
			return
		}
		height, err = requiredWindowInt(args, "height", 1, 10000)
	}
	return
}

func windowHandleOf(w windowInfo) uintptr {
	if w.Handle == "" {
		return 0
	}
	h, _ := parseWindowHandle(w.Handle)
	return h
}

func titleMatches(title, needle string) bool {
	return strings.Contains(strings.ToLower(title), strings.ToLower(needle))
}

func resolveWindowTarget(windows []windowInfo, target windowTarget) (windowInfo, error) {
	var matches []windowInfo
	for _, w := range windows {
		if target.Handle != 0 {
			if windowHandleOf(w) != target.Handle {
				continue
			}
		}
		if target.PID != 0 && w.PID != target.PID {
			continue
		}
		if target.Title != "" && !titleMatches(w.Title, target.Title) {
			continue
		}
		matches = append(matches, w)
	}
	if len(matches) == 0 {
		return windowInfo{}, notSent("window_not_found",
			"no visible top-level window matches %s; call pc_list_windows for a fresh handle", target.describe())
	}
	if len(matches) > 1 {
		limit := min(len(matches), 5)
		candidates := make([]map[string]any, 0, limit)
		for _, w := range matches[:limit] {
			candidates = append(candidates, windowStateMap(w))
		}
		be := notSent("ambiguous_window",
			"%d windows match %s; pass the exact handle from pc_list_windows", len(matches), target.describe())
		be.Details = map[string]any{"candidates": candidates, "match_count": len(matches)}
		return windowInfo{}, be
	}
	return matches[0], nil
}

func windowStateMap(w windowInfo) map[string]any {
	m := map[string]any{
		"title":      w.Title,
		"process":    w.Process,
		"pid":        w.PID,
		"bounds":     w.Bounds,
		"minimized":  w.Minimized,
		"maximized":  w.Maximized,
		"foreground": w.Foreground,
	}
	if w.Handle != "" {
		m["handle"] = w.Handle
	}
	return m
}

func windowTargetMap(target windowTarget) map[string]any {
	m := map[string]any{}
	if target.HandleText != "" {
		m["handle"] = target.HandleText
	}
	if target.PID != 0 {
		m["pid"] = target.PID
	}
	if target.Title != "" {
		m["title"] = target.Title
	}
	return m
}

func waitForWindowCondition(timeout time.Duration, condition func() bool) bool {
	if condition() {
		return true
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		time.Sleep(60 * time.Millisecond)
		if condition() {
			return true
		}
	}
	return false
}

func findWindowByHandle(windows []windowInfo, handle uintptr) (windowInfo, bool) {
	for _, w := range windows {
		if windowHandleOf(w) == handle {
			return w, true
		}
	}
	return windowInfo{}, false
}

type windowOpsPlatform interface {
	Supported() bool
	Status() pcInfo
	ConsoleHandles() []uintptr
	ListWindows() []windowInfo
	Focus(hwnd uintptr) error
	Maximize(hwnd uintptr) error
	Minimize(hwnd uintptr) error
	Move(hwnd uintptr, x, y int) error
	Resize(hwnd uintptr, width, height int) error
	Close(hwnd uintptr) error
	Terminate(pid int) error
	IsOpen(hwnd uintptr) bool
	ProcessRunning(pid int) bool
}

type liveWindowOpsPlatform struct{}

func (liveWindowOpsPlatform) Supported() bool           { return platformWindowOperationsSupported() }
func (liveWindowOpsPlatform) Status() pcInfo            { return platformStatus() }
func (liveWindowOpsPlatform) ConsoleHandles() []uintptr { return platformConsoleWindowHandles() }
func (liveWindowOpsPlatform) ListWindows() []windowInfo { return platformListWindows() }
func (liveWindowOpsPlatform) Focus(hwnd uintptr) error  { return platformWindowFocus(hwnd) }
func (liveWindowOpsPlatform) Maximize(hwnd uintptr) error {
	return platformWindowMaximize(hwnd)
}
func (liveWindowOpsPlatform) Minimize(hwnd uintptr) error {
	return platformWindowMinimize(hwnd)
}
func (liveWindowOpsPlatform) Move(hwnd uintptr, x, y int) error {
	return platformWindowMove(hwnd, x, y)
}
func (liveWindowOpsPlatform) Resize(hwnd uintptr, width, height int) error {
	return platformWindowResize(hwnd, width, height)
}
func (liveWindowOpsPlatform) Close(hwnd uintptr) error { return platformWindowClose(hwnd) }
func (liveWindowOpsPlatform) Terminate(pid int) error  { return platformWindowTerminate(pid) }
func (liveWindowOpsPlatform) IsOpen(hwnd uintptr) bool { return platformWindowIsOpen(hwnd) }
func (liveWindowOpsPlatform) ProcessRunning(pid int) bool {
	return platformProcessRunning(pid)
}

func verifyWindowState(platform windowOpsPlatform, handle uintptr, check func(windowInfo) bool) (windowInfo, bool, bool) {
	var after windowInfo
	found := false
	verified := waitForWindowCondition(750*time.Millisecond, func() bool {
		w, ok := findWindowByHandle(platform.ListWindows(), handle)
		after, found = w, ok
		return ok && check(w)
	})
	return after, found, verified
}

func protectedTerminationProcess(name string) bool {
	switch strings.ToLower(name) {
	case "system", "registry", "smss.exe", "csrss.exe", "wininit.exe",
		"winlogon.exe", "services.exe", "lsass.exe", "lsaiso.exe",
		"svchost.exe", "dwm.exe":
		return true
	}
	return false
}

// backendWindowOperation implements the state-changing window tools. Normal
// close and forceful process termination are intentionally separate actions:
// WM_CLOSE is a cooperative request, while terminate kills the whole process
// that owns the selected window.
func backendWindowOperation(ctx context.Context, action string, args map[string]any) (json.RawMessage, string, error) {
	return backendWindowOperationOnPlatform(ctx, action, args, liveWindowOpsPlatform{})
}

func backendWindowOperationOnPlatform(ctx context.Context, action string, args map[string]any, platform windowOpsPlatform) (json.RawMessage, string, error) {
	operation := strings.TrimPrefix(action, "window_")
	summary := "window_" + operation
	target, err := parseWindowTarget(args)
	if err != nil {
		return nil, summary, err
	}
	summary += " " + target.describe()
	x, y, width, height, err := validateWindowOperationArgs(action, args)
	if err != nil {
		return nil, summary, err
	}
	if action == windowTerminate && !argBool(args, "confirm") {
		return nil, summary, notSent("terminate_confirmation_required",
			"forceful termination requires confirm:true; it kills the entire process and can discard unsaved data")
	}
	if !platform.Supported() {
		return nil, summary, unsupported()
	}
	// Unlike screenshots and input, these operations neither read the screen
	// nor type into the WinPod console, so the console-foreground guard does
	// not apply. They still require the control scope and screen lease, and
	// closing or terminating WinPod itself is refused below.
	if platform.Status().Locked {
		return nil, summary, notSent("device_locked", "the PC is locked; ask the user to unlock it")
	}
	if err := ctx.Err(); err != nil {
		return nil, summary, notSent("request_cancelled", "request cancelled before the window operation")
	}

	match, err := resolveWindowTarget(platform.ListWindows(), target)
	if err != nil {
		return nil, summary, err
	}
	if action == windowClose || action == windowTerminate {
		// Console windows may be owned by conhost.exe rather than by the
		// winpod.exe process. Under Windows Terminal, the visible terminal is
		// yet another window around a hidden ConPTY console. Check every
		// console-related handle and the protected title as well as the PID.
		consoleHandleMatch := false
		for _, consoleHandle := range platform.ConsoleHandles() {
			if consoleHandle != 0 && windowHandleOf(match) == consoleHandle {
				consoleHandleMatch = true
				break
			}
		}
		isWinPodConsole := match.Title == consoleWindowTitle || consoleHandleMatch
		if match.PID == os.Getpid() || isWinPodConsole {
			return nil, summary, notSent("self_preservation",
				"refusing to close or terminate WinPod itself, because that would stop this MCP server")
		}
	}
	if action == windowTerminate && protectedTerminationProcess(match.Process) {
		return nil, summary, notSent("dangerous_process",
			"refusing to forcefully terminate critical Windows process %q", match.Process)
	}

	handle := target.Handle
	if handle == 0 {
		handle = windowHandleOf(match)
	}
	if handle == 0 {
		return nil, summary, notSent("window_not_found", "the matching window does not expose a usable handle")
	}
	before := match

	switch action {
	case windowFocus:
		err = platform.Focus(handle)
	case windowMaximize:
		err = platform.Maximize(handle)
	case windowMinimize:
		err = platform.Minimize(handle)
	case windowMove:
		err = platform.Move(handle, x, y)
	case windowResize:
		err = platform.Resize(handle, width, height)
	case windowClose:
		err = platform.Close(handle)
	case windowTerminate:
		err = platform.Terminate(match.PID)
	default:
		return nil, summary, notSent("unknown_action", "unknown window action %q", action)
	}
	if err != nil {
		return nil, summary, err
	}

	result := map[string]any{
		"outcome":   outcomeSent,
		"operation": operation,
		"target":    windowTargetMap(target),
		"handle":    formatWindowHandle(handle),
		"before":    windowStateMap(before),
	}
	switch action {
	case windowMove:
		result["x"], result["y"] = x, y
	case windowResize:
		result["width"], result["height"] = width, height
	}

	switch action {
	case windowClose:
		closed := waitForWindowCondition(900*time.Millisecond, func() bool {
			return !platform.IsOpen(handle)
		})
		result["close_requested"] = true
		result["closed"] = closed
		if !closed {
			result["warning"] = "The close request was delivered, but the window still exists. The application may be showing an unsaved-work prompt or may have ignored the request; inspect the screen before using pc_window_terminate."
		}
	case windowTerminate:
		exited := waitForWindowCondition(1200*time.Millisecond, func() bool {
			return !platform.ProcessRunning(match.PID)
		})
		result["termination_requested"] = true
		result["process_wide"] = true
		result["pid"] = match.PID
		result["process_exited"] = exited
		if !exited {
			result["warning"] = "Windows accepted the termination request, but the process still appears to be running; inspect pc_list_windows or pc_status before retrying."
		}
	default:
		var check func(windowInfo) bool
		switch action {
		case windowFocus:
			check = func(w windowInfo) bool { return w.Foreground }
		case windowMaximize:
			check = func(w windowInfo) bool { return w.Maximized && !w.Minimized }
		case windowMinimize:
			check = func(w windowInfo) bool { return w.Minimized }
		case windowMove:
			check = func(w windowInfo) bool { return w.Bounds[0] == x && w.Bounds[1] == y }
		case windowResize:
			check = func(w windowInfo) bool {
				return w.Bounds[2]-w.Bounds[0] == width && w.Bounds[3]-w.Bounds[1] == height
			}
		}
		after, found, verified := verifyWindowState(platform, handle, check)
		result["verified"] = verified
		if found {
			result["after"] = windowStateMap(after)
		}
		if !verified {
			if action == windowFocus {
				result["warning"] = "The activation request was sent, but the target is not foreground in a fresh snapshot. Another application may have taken focus; inspect pc_list_windows before typing into the target."
			} else {
				result["warning"] = "The window command was sent, but the requested state could not be verified. The application may enforce its own size or placement; inspect pc_list_windows before retrying."
			}
		}
	}
	res, err := marshalMap(result)
	return res, summary, err
}
