package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func testWindows() []windowInfo {
	return []windowInfo{
		{Handle: "0x100", Title: "Notes - Notepad", Process: "notepad.exe", PID: 10, Bounds: [4]int{10, 10, 510, 310}},
		{Handle: "0x200", Title: "Scratch - Notepad", Process: "notepad.exe", PID: 10, Bounds: [4]int{520, 10, 1020, 310}},
		{Handle: "0x300", Title: "Example - Browser", Process: "browser.exe", PID: 20, Bounds: [4]int{0, 0, 800, 600}, Maximized: true},
	}
}

func backendErrCode(t *testing.T, err error) string {
	t.Helper()
	be, ok := err.(*backendError)
	if !ok {
		t.Fatalf("got %T %v, want backendError", err, err)
	}
	return be.Code
}

func TestParseWindowHandle(t *testing.T) {
	for _, text := range []string{"0x100", "0X10Ab", "256"} {
		if h, err := parseWindowHandle(text); err != nil || h == 0 {
			t.Errorf("parseWindowHandle(%q) = %x, %v", text, h, err)
		}
	}
	for _, text := range []string{"", "0x", "0", "0x0", "-1", "not-a-handle"} {
		if h, err := parseWindowHandle(text); err == nil || h != 0 {
			t.Errorf("parseWindowHandle(%q) = %x, %v; want rejection", text, h, err)
		}
	}
}

func TestParseWindowTargetValidation(t *testing.T) {
	if _, err := parseWindowTarget(map[string]any{}); backendErrCode(t, err) != "invalid_argument" {
		t.Fatalf("empty target error = %v", err)
	}
	if _, err := parseWindowTarget(map[string]any{"handle": "bad"}); backendErrCode(t, err) != "invalid_argument" {
		t.Fatalf("bad handle error = %v", err)
	}
	if _, err := parseWindowTarget(map[string]any{"pid": 0.0}); backendErrCode(t, err) != "invalid_argument" {
		t.Fatalf("zero pid error = %v", err)
	}
	target, err := parseWindowTarget(map[string]any{"handle": "0x100", "pid": 10.0, "title": "notes"})
	if err != nil || target.Handle != 0x100 || target.PID != 10 || target.Title != "notes" {
		t.Fatalf("valid target = %+v, %v", target, err)
	}
}

func TestResolveWindowTarget(t *testing.T) {
	wins := testWindows()
	w, err := resolveWindowTarget(wins, windowTarget{HandleText: "0x100", Handle: 0x100})
	if err != nil || w.Title != "Notes - Notepad" {
		t.Fatalf("handle resolution = %+v, %v", w, err)
	}

	w, err = resolveWindowTarget(wins, windowTarget{PID: 20})
	if err != nil || w.Handle != "0x300" {
		t.Fatalf("unique pid resolution = %+v, %v", w, err)
	}

	w, err = resolveWindowTarget(wins, windowTarget{PID: 10, Title: "notes"})
	if err != nil || w.Handle != "0x100" {
		t.Fatalf("pid+title resolution = %+v, %v", w, err)
	}

	// Extra criteria are checks, not alternates: a fresh handle for another
	// window must not satisfy a mismatched pid.
	if _, err = resolveWindowTarget(wins, windowTarget{HandleText: "0x100", Handle: 0x100, PID: 20}); backendErrCode(t, err) != "window_not_found" {
		t.Fatalf("mismatched handle+pid error = %v", err)
	}
}

func TestResolveWindowTargetAmbiguousIncludesCandidates(t *testing.T) {
	_, err := resolveWindowTarget(testWindows(), windowTarget{Title: "notepad"})
	be, ok := err.(*backendError)
	if !ok || be.Code != "ambiguous_window" || be.Outcome != outcomeNotSent {
		t.Fatalf("ambiguous error = %v", err)
	}
	candidates, ok := be.Details["candidates"].([]map[string]any)
	if !ok || len(candidates) != 2 {
		t.Fatalf("ambiguous candidates = %#v", be.Details["candidates"])
	}
	if candidates[0]["handle"] == nil || candidates[0]["title"] == nil {
		t.Fatalf("candidate does not identify its window: %#v", candidates[0])
	}

	resp := errorResult(1, true, err)
	result := resp["result"].(map[string]any)
	text := result["content"].([]map[string]any)[0]["text"].(string)
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["error_code"] != "ambiguous_window" || payload["candidates"] == nil || payload["hint"] == nil {
		t.Fatalf("MCP ambiguous error lost details or hint: %s", text)
	}
}

func TestWindowOperationArgumentValidation(t *testing.T) {
	if _, _, _, _, err := validateWindowOperationArgs(windowMove, map[string]any{"x": 10.0}); backendErrCode(t, err) != "invalid_argument" {
		t.Fatalf("move without y error = %v", err)
	}
	if _, _, _, _, err := validateWindowOperationArgs(windowMove, map[string]any{"x": 10.5, "y": 10.0}); backendErrCode(t, err) != "invalid_argument" {
		t.Fatalf("fractional coordinate error = %v", err)
	}
	if _, _, _, _, err := validateWindowOperationArgs(windowResize, map[string]any{"width": 0.0, "height": 100.0}); backendErrCode(t, err) != "invalid_argument" {
		t.Fatalf("zero width error = %v", err)
	}
	x, y, width, height, err := validateWindowOperationArgs(windowMove, map[string]any{"x": -40.0, "y": 60.0})
	if err != nil || x != -40 || y != 60 || width != 0 || height != 0 {
		t.Fatalf("valid move args = %d,%d,%d,%d err %v", x, y, width, height, err)
	}
}

func TestWindowBackendValidationBeforeUnsupportedPlatform(t *testing.T) {
	app := newApp(t.TempDir())
	_, err := app.callBackend(context.Background(), windowTerminate,
		map[string]any{"handle": "0x1234"}, rpcCaller{})
	if backendErrCode(t, err) != "terminate_confirmation_required" {
		t.Fatalf("terminate without confirm = %v", err)
	}

	_, err = app.callBackend(context.Background(), windowMove,
		map[string]any{"handle": "0x1234", "x": 10.0}, rpcCaller{})
	if backendErrCode(t, err) != "invalid_argument" {
		t.Fatalf("move missing coordinate = %v", err)
	}
}

func TestWindowBackendUnsupportedOutsideWindows(t *testing.T) {
	if platformWindowOperationsSupported() {
		t.Skip("this test is for the non-Windows stub backend")
	}
	app := newApp(t.TempDir())
	_, err := app.callBackend(context.Background(), windowMaximize,
		map[string]any{"handle": "0x1234"}, rpcCaller{})
	be, ok := err.(*backendError)
	if !ok || be.Code != "unsupported" || be.Outcome != outcomeNotSent {
		t.Fatalf("valid window operation on stub = %v, want not_sent unsupported", err)
	}
}

func TestWindowSameWindowPrefersHandle(t *testing.T) {
	a := &windowInfo{Handle: "0x100", PID: 10, Title: "before"}
	b := &windowInfo{Handle: "0x100", PID: 10, Title: "after rename"}
	if !sameWindow(a, b) {
		t.Fatal("same handle was not treated as the same window")
	}
	b.Handle = "0x200"
	if sameWindow(a, b) {
		t.Fatal("different handles were treated as the same window")
	}
}

func TestWindowErrorHintsAndToolSchemas(t *testing.T) {
	for _, code := range []string{"window_not_found", "ambiguous_window", "permission_denied", "focus_denied", "terminate_confirmation_required", "self_preservation", "dangerous_process"} {
		if strings.TrimSpace(errorHints[code]) == "" {
			t.Errorf("missing hint for %s", code)
		}
	}
	for _, tool := range mcpTools {
		name, _ := tool["name"].(string)
		if !strings.HasPrefix(name, "pc_window_") {
			continue
		}
		schemaMap, _ := tool["inputSchema"].(map[string]any)
		props, _ := schemaMap["properties"].(map[string]any)
		if props["handle"] == nil || props["pid"] == nil || props["title"] == nil {
			t.Errorf("%s schema lacks handle/pid/title targeting", name)
		}
	}
}

type fakeWindowPlatform struct {
	windows        []windowInfo
	locked         bool
	consoleHandle  uintptr
	consoleHost    uintptr
	unsupported    bool
	focusNoEffect  bool
	closeRemoves   bool
	terminateExits bool
	calls          []string
}

func newFakeWindowPlatform() *fakeWindowPlatform {
	return &fakeWindowPlatform{
		windows:        testWindows(),
		closeRemoves:   true,
		terminateExits: true,
	}
}

func (f *fakeWindowPlatform) Supported() bool { return !f.unsupported }
func (f *fakeWindowPlatform) Status() pcInfo  { return pcInfo{Locked: f.locked} }
func (f *fakeWindowPlatform) ConsoleHandles() []uintptr {
	var out []uintptr
	for _, h := range []uintptr{f.consoleHandle, f.consoleHost} {
		if h != 0 {
			out = append(out, h)
		}
	}
	return out
}
func (f *fakeWindowPlatform) ListWindows() []windowInfo {
	return append([]windowInfo(nil), f.windows...)
}
func (f *fakeWindowPlatform) find(hwnd uintptr) int {
	for i, w := range f.windows {
		if windowHandleOf(w) == hwnd {
			return i
		}
	}
	return -1
}
func (f *fakeWindowPlatform) Focus(hwnd uintptr) error {
	f.calls = append(f.calls, "focus")
	if f.focusNoEffect {
		return nil
	}
	if i := f.find(hwnd); i >= 0 {
		for j := range f.windows {
			f.windows[j].Foreground = false
		}
		f.windows[i].Foreground = true
		f.windows[i].Minimized = false
	}
	return nil
}
func (f *fakeWindowPlatform) Maximize(hwnd uintptr) error {
	f.calls = append(f.calls, "maximize")
	if i := f.find(hwnd); i >= 0 {
		f.windows[i].Maximized = true
		f.windows[i].Minimized = false
	}
	return nil
}
func (f *fakeWindowPlatform) Minimize(hwnd uintptr) error {
	f.calls = append(f.calls, "minimize")
	if i := f.find(hwnd); i >= 0 {
		f.windows[i].Minimized = true
	}
	return nil
}
func (f *fakeWindowPlatform) Move(hwnd uintptr, x, y int) error {
	f.calls = append(f.calls, "move")
	if i := f.find(hwnd); i >= 0 {
		w := &f.windows[i]
		width, height := w.Bounds[2]-w.Bounds[0], w.Bounds[3]-w.Bounds[1]
		w.Bounds = [4]int{x, y, x + width, y + height}
		w.Minimized, w.Maximized = false, false
	}
	return nil
}
func (f *fakeWindowPlatform) Resize(hwnd uintptr, width, height int) error {
	f.calls = append(f.calls, "resize")
	if i := f.find(hwnd); i >= 0 {
		w := &f.windows[i]
		w.Bounds[2] = w.Bounds[0] + width
		w.Bounds[3] = w.Bounds[1] + height
		w.Minimized, w.Maximized = false, false
	}
	return nil
}
func (f *fakeWindowPlatform) Close(hwnd uintptr) error {
	f.calls = append(f.calls, "close")
	if f.closeRemoves {
		if i := f.find(hwnd); i >= 0 {
			f.windows = append(f.windows[:i], f.windows[i+1:]...)
		}
	}
	return nil
}
func (f *fakeWindowPlatform) Terminate(pid int) error {
	f.calls = append(f.calls, "terminate")
	if f.terminateExits {
		kept := f.windows[:0]
		for _, w := range f.windows {
			if w.PID != pid {
				kept = append(kept, w)
			}
		}
		f.windows = kept
	}
	return nil
}
func (f *fakeWindowPlatform) IsOpen(hwnd uintptr) bool { return f.find(hwnd) >= 0 }
func (f *fakeWindowPlatform) ProcessRunning(pid int) bool {
	for _, w := range f.windows {
		if w.PID == pid {
			return true
		}
	}
	return false
}

func decodeWindowResult(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode result %s: %v", raw, err)
	}
	return m
}

func TestWindowMaximizeResultIsVerified(t *testing.T) {
	platform := newFakeWindowPlatform()
	raw, _, err := backendWindowOperationOnPlatform(context.Background(), windowMaximize,
		map[string]any{"handle": "0x100"}, platform)
	if err != nil {
		t.Fatal(err)
	}
	out := decodeWindowResult(t, raw)
	if out["outcome"] != outcomeSent || out["verified"] != true {
		t.Fatalf("maximize outcome = %v", out)
	}
	after, _ := out["after"].(map[string]any)
	if after["maximized"] != true || after["minimized"] != false {
		t.Fatalf("maximize after state = %v", after)
	}
	if len(platform.calls) != 1 || platform.calls[0] != "maximize" {
		t.Fatalf("platform calls = %v", platform.calls)
	}
}

func TestWindowFocusActivatesTargetAndVerifies(t *testing.T) {
	platform := newFakeWindowPlatform()
	platform.windows[1].Minimized = true
	raw, _, err := backendWindowOperationOnPlatform(context.Background(), windowFocus,
		map[string]any{"handle": "0x200"}, platform)
	if err != nil {
		t.Fatal(err)
	}
	out := decodeWindowResult(t, raw)
	if out["outcome"] != outcomeSent || out["operation"] != "focus" || out["verified"] != true {
		t.Fatalf("focus result = %v", out)
	}
	after, _ := out["after"].(map[string]any)
	if after["foreground"] != true || after["minimized"] != false {
		t.Fatalf("focus after state = %v", after)
	}
	for i, w := range platform.windows {
		wantForeground := i == 1
		if w.Foreground != wantForeground {
			t.Fatalf("window %d foreground=%v, want %v: %+v", i, w.Foreground, wantForeground, platform.windows)
		}
	}
	if len(platform.calls) != 1 || platform.calls[0] != "focus" {
		t.Fatalf("platform calls = %v", platform.calls)
	}
}

func TestWindowFocusUnverifiedUsesFocusSpecificWarning(t *testing.T) {
	platform := newFakeWindowPlatform()
	platform.focusNoEffect = true
	raw, _, err := backendWindowOperationOnPlatform(context.Background(), windowFocus,
		map[string]any{"handle": "0x100"}, platform)
	if err != nil {
		t.Fatal(err)
	}
	out := decodeWindowResult(t, raw)
	if out["outcome"] != outcomeSent || out["verified"] != false {
		t.Fatalf("unverified focus result = %v", out)
	}
	warning, _ := out["warning"].(string)
	if !strings.Contains(warning, "not foreground") || strings.Contains(warning, "size or placement") {
		t.Fatalf("unverified focus warning is wrong: %q", warning)
	}
}

func TestWindowMoveAndResizeVerifyRequestedGeometry(t *testing.T) {
	platform := newFakeWindowPlatform()
	raw, _, err := backendWindowOperationOnPlatform(context.Background(), windowMove,
		map[string]any{"handle": "0x100", "x": -20.0, "y": 70.0}, platform)
	if err != nil {
		t.Fatal(err)
	}
	out := decodeWindowResult(t, raw)
	after, _ := out["after"].(map[string]any)
	if out["verified"] != true || out["x"] != -20.0 || out["y"] != 70.0 || after["bounds"].([]any)[0] != -20.0 || after["bounds"].([]any)[1] != 70.0 {
		t.Fatalf("move result = %v", out)
	}

	raw, _, err = backendWindowOperationOnPlatform(context.Background(), windowResize,
		map[string]any{"handle": "0x100", "width": 640.0, "height": 480.0}, platform)
	if err != nil {
		t.Fatal(err)
	}
	out = decodeWindowResult(t, raw)
	after, _ = out["after"].(map[string]any)
	bounds, _ := after["bounds"].([]any)
	if out["verified"] != true || out["width"] != 640.0 || out["height"] != 480.0 || bounds[2].(float64)-bounds[0].(float64) != 640 || bounds[3].(float64)-bounds[1].(float64) != 480 {
		t.Fatalf("resize result = %v", out)
	}
}

func TestWindowCloseReportsUncooperativeApplicationWithoutFailure(t *testing.T) {
	platform := newFakeWindowPlatform()
	platform.closeRemoves = false
	raw, _, err := backendWindowOperationOnPlatform(context.Background(), windowClose,
		map[string]any{"handle": "0x100"}, platform)
	if err != nil {
		t.Fatal(err)
	}
	out := decodeWindowResult(t, raw)
	if out["outcome"] != outcomeSent || out["close_requested"] != true || out["closed"] != false {
		t.Fatalf("uncooperative close result = %v", out)
	}
	if warning, _ := out["warning"].(string); !strings.Contains(warning, "unsaved-work prompt") {
		t.Fatalf("uncooperative close lacks a useful warning: %v", out)
	}
}

func TestWindowTerminateKillsOwningProcessOnlyWithConfirmation(t *testing.T) {
	platform := newFakeWindowPlatform()
	_, _, err := backendWindowOperationOnPlatform(context.Background(), windowTerminate,
		map[string]any{"handle": "0x100"}, platform)
	if backendErrCode(t, err) != "terminate_confirmation_required" {
		t.Fatalf("unconfirmed terminate = %v", err)
	}
	if len(platform.calls) != 0 {
		t.Fatalf("unconfirmed terminate reached platform: %v", platform.calls)
	}

	raw, _, err := backendWindowOperationOnPlatform(context.Background(), windowTerminate,
		map[string]any{"handle": "0x100", "confirm": true}, platform)
	if err != nil {
		t.Fatal(err)
	}
	out := decodeWindowResult(t, raw)
	if out["outcome"] != outcomeSent || out["termination_requested"] != true || out["process_wide"] != true || out["process_exited"] != true {
		t.Fatalf("terminate result = %v", out)
	}
	for _, w := range platform.windows {
		if w.PID == 10 {
			t.Fatalf("other windows of terminated process remain: %+v", platform.windows)
		}
	}
}

func TestWindowSafetyRefusals(t *testing.T) {
	platform := newFakeWindowPlatform()
	platform.windows[0].PID = os.Getpid()
	_, _, err := backendWindowOperationOnPlatform(context.Background(), windowClose,
		map[string]any{"handle": "0x100"}, platform)
	if backendErrCode(t, err) != "self_preservation" {
		t.Fatalf("closing WinPod itself = %v", err)
	}

	platform = newFakeWindowPlatform()
	platform.windows[0].Process = "csrss.exe"
	_, _, err = backendWindowOperationOnPlatform(context.Background(), windowTerminate,
		map[string]any{"handle": "0x100", "confirm": true}, platform)
	if backendErrCode(t, err) != "dangerous_process" {
		t.Fatalf("terminating critical process = %v", err)
	}

	platform = newFakeWindowPlatform()
	platform.windows[0].Title = "WinPod - keep this window open"
	platform.windows[0].PID = 9999 // a console window can be owned by conhost.exe
	platform.consoleHandle = 0x100
	_, _, err = backendWindowOperationOnPlatform(context.Background(), windowTerminate,
		map[string]any{"handle": "0x100", "confirm": true}, platform)
	if backendErrCode(t, err) != "self_preservation" {
		t.Fatalf("terminating the WinPod console through conhost = %v", err)
	}

	// Windows Terminal/ConPTY uses a hidden console helper window. The
	// visible terminal host is protected through the ancestor handle even
	// when its title differs and it belongs to WindowsTerminal.exe.
	platform = newFakeWindowPlatform()
	platform.windows[0].Title = "Windows Terminal"
	platform.windows[0].Process = "WindowsTerminal.exe"
	platform.windows[0].PID = 8888
	platform.consoleHandle = 0x999 // hidden ConPTY helper, not the visible target
	platform.consoleHost = 0x100
	_, _, err = backendWindowOperationOnPlatform(context.Background(), windowClose,
		map[string]any{"handle": "0x100"}, platform)
	if backendErrCode(t, err) != "self_preservation" {
		t.Fatalf("closing the terminal hosting WinPod = %v", err)
	}

	platform = newFakeWindowPlatform()
	platform.locked = true
	_, _, err = backendWindowOperationOnPlatform(context.Background(), windowMinimize,
		map[string]any{"handle": "0x100"}, platform)
	if backendErrCode(t, err) != "device_locked" {
		t.Fatalf("locked desktop = %v", err)
	}
}
