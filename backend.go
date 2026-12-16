package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The outcome contract of every tool that changes something on the PC,
// carried over from WinPod's phone tools.
const (
	outcomeSent    = "sent"     // delivered once
	outcomeNotSent = "not_sent" // rejected before delivery; safe to retry once the cause is fixed
	outcomeUnknown = "unknown"  // may have been delivered; inspect before retrying
)

// backendError is a failed PC action, classified by whether the input could
// have reached the desktop.
type backendError struct {
	Outcome string
	Code    string
	Msg     string
	Details map[string]any
}

func (e *backendError) Error() string { return e.Msg }

// unsupported is the desktop-stub rejection every non-Windows backend
// returns. It lives in shared code (not backend_other.go) because the
// test seam's fake desktop mimics the stub on every platform, so the
// symbol must compile into Windows test binaries too.
func unsupported() error {
	return notSent("unsupported", "WinPod desktop control needs Windows; this build is running on %s", runtime.GOOS)
}

func notSent(code, format string, args ...any) *backendError {
	return &backendError{Outcome: outcomeNotSent, Code: code, Msg: fmt.Sprintf(format, args...)}
}

// desktopOps is the seam between the tool dispatch layer and the real
// desktop backend. The production App uses liveDesktopOps, which routes to
// the platform implementations; tests substitute a deterministic fake so
// the suite never injects real input into the host desktop and does not
// depend on which platform it runs on.
type desktopOps interface {
	status() pcInfo
	listWindows() []windowInfo
	screenshot(maxWidth, quality int) (map[string]any, error)
	consoleWindowState() consoleWindowState
	click(x, y int, button string, double bool) error
	scroll(x, y, delta int, horizontal bool) error
	typeText(text string) error
	key(combo string) error
	openApp(app string) error
	openURL(url string) error
}

type liveDesktopOps struct{}

func (liveDesktopOps) status() pcInfo            { return platformStatus() }
func (liveDesktopOps) listWindows() []windowInfo { return platformListWindows() }
func (liveDesktopOps) consoleWindowState() consoleWindowState {
	return platformConsoleWindowState()
}
func (liveDesktopOps) screenshot(maxWidth, quality int) (map[string]any, error) {
	return platformScreenshot(maxWidth, quality)
}
func (liveDesktopOps) click(x, y int, button string, double bool) error {
	return platformClick(x, y, button, double)
}
func (liveDesktopOps) scroll(x, y, delta int, horizontal bool) error {
	return platformScroll(x, y, delta, horizontal)
}
func (liveDesktopOps) typeText(text string) error { return platformType(text) }
func (liveDesktopOps) key(combo string) error     { return platformKey(combo) }
func (liveDesktopOps) openApp(app string) error   { return platformOpenApp(app) }
func (liveDesktopOps) openURL(url string) error   { return platformOpenURL(url) }

// windowInfo is one top-level window, as pc_list_windows reports it.
type windowInfo struct {
	// Handle is the hexadecimal HWND on Windows. It is valid only while the
	// window exists; Windows may reuse it for another window afterwards.
	Handle     string  `json:"handle,omitempty"`
	Title      string  `json:"title"`
	Process    string  `json:"process"`
	PID        int     `json:"pid"`
	Bounds     [4]int  `json:"bounds"` // left, top, right, bottom in screen pixels
	Foreground bool    `json:"foreground,omitempty"`
	Minimized  bool    `json:"minimized,omitempty"`
	Maximized  bool    `json:"maximized,omitempty"`
	HWND       uintptr `json:"-"`
}

// pcInfo is what the platform backend knows about the machine right now.
type pcInfo struct {
	Hostname   string
	OSVersion  string
	ScreenW    int
	ScreenH    int
	Locked     bool
	CursorX    int
	CursorY    int
	Foreground *windowInfo
}

// pointInPrimaryScreen reports whether a zero-based coordinate is inside the
// primary display. Input is restricted to that display because screenshots
// cover only it; positive coordinates can otherwise land on an invisible
// secondary monitor.
func pointInPrimaryScreen(x, y, width, height int) bool {
	return x >= 0 && y >= 0 && x < width && y < height
}

// canExcludeConsoleWindowClass reports whether a console HWND is the real
// classic conhost window. Under ConPTY, GetConsoleWindow instead returns an
// invisible PseudoConsoleWindow message window; applying capture exclusion to
// that surrogate cannot protect the visible terminal window. Unknown future
// classes deliberately fall back to the conservative visible-console guard.
func canExcludeConsoleWindowClass(class string) bool {
	return class == "ConsoleWindowClass"
}

// consoleWindowState is the platform backend's best identification of the
// visible window hosting the WinPod console. UnresolvedHost means the console
// exists but its visible terminal cannot be identified, in which case the
// desktop guard must fail closed rather than guess.
type consoleWindowState struct {
	Owner          uintptr
	Visible        bool
	Minimized      bool
	UnresolvedHost bool
}

// scaledScreenshotSize fits a display inside a maxWidth square. Bounding the
// long edge rather than only the width also bounds portrait and unusually
// shaped displays, so screenshot memory stays proportional to the returned
// image rather than the physical display.
func scaledScreenshotSize(w, h, maxWidth int) (int, int) {
	if w < 1 || h < 1 {
		return 1, 1
	}
	if maxWidth < 1 {
		maxWidth = 1
	}
	long := w
	if h > long {
		long = h
	}
	if long <= maxWidth {
		return w, h
	}
	dw := int(int64(w) * int64(maxWidth) / int64(long))
	dh := int(int64(h) * int64(maxWidth) / int64(long))
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}
	return dw, dh
}

var screenshotMu sync.Mutex

func captureScreenshot(ops desktopOps, guard func() error, maxWidth, quality int) (map[string]any, error) {
	screenshotMu.Lock()
	defer screenshotMu.Unlock()
	if err := guard(); err != nil {
		return nil, err
	}
	return ops.screenshot(maxWidth, quality)
}

// lastAction is one delivered (or attempted) input, for pc_status. It never
// carries typed text, only its length.
type lastAction struct {
	Tool    string `json:"tool"`
	Summary string `json:"summary"`
	Outcome string `json:"outcome"`
	TookMs  int64  `json:"took_ms"`
	TS      int64  `json:"ts"`
}

func (a *App) recordAction(tool, summary, outcome string, started time.Time) {
	a.lastMu.Lock()
	defer a.lastMu.Unlock()
	a.lastActions = append(a.lastActions, lastAction{
		Tool: tool, Summary: summary, Outcome: outcome,
		TookMs: time.Since(started).Milliseconds(), TS: a.now().UnixMilli(),
	})
	if len(a.lastActions) > 5 {
		a.lastActions = a.lastActions[len(a.lastActions)-5:]
	}
}

func (a *App) lastActionsSnapshot() []lastAction {
	a.lastMu.Lock()
	defer a.lastMu.Unlock()
	out := make([]lastAction, len(a.lastActions))
	copy(out, a.lastActions)
	return out
}

// Argument helpers. MCP arguments arrive as decoded JSON, so numbers are
// float64.
func argInt(args map[string]any, key string, def int) int {
	if v, ok := args[key].(float64); ok {
		return int(v)
	}
	return def
}

func argString(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func argBool(args map[string]any, key string) bool {
	b, _ := args[key].(bool)
	return b
}

func marshalMap(m map[string]any) (json.RawMessage, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, &backendError{Outcome: outcomeUnknown, Code: "backend_error", Msg: err.Error()}
	}
	return b, nil
}

// consoleCaptureExcluded records whether the WinPod console window was
// successfully excluded from screen capture at startup
// (SetWindowDisplayAffinity with WDA_EXCLUDEFROMCAPTURE on Windows; see
// platformExcludeConsoleFromCapture). When it is set, BitBlt renders the
// console black, so a background console cannot leak the pairing code into
// a pc_screenshot. When it is not set, checkDesktopGuard instead refuses
// captures while the pairing code is shown on a visible console.
var consoleCaptureExcluded atomic.Bool

// checkDesktopGuard refuses screen reads and inputs that must not happen:
// while the PC is locked, and whenever WinPod's own console could expose
// the pairing code or receive privileged control commands. This is the PC
// counterpart of DroidPod's protected_ui rule: the pairing code must never
// reach a client.
//
// Unlike Android's single-app screen, a visible non-minimized console in
// the background is still captured by BitBlt, so a foreground-only check
// is not enough on Windows. Two layers cover it:
//
//   - Capture exclusion (preferred when available): the console is marked
//     WDA_EXCLUDEFROMCAPTURE at startup and renders black in screenshots
//     wherever it sits. The foreground refusal below stays as defense in
//     depth, so input can never be typed into the console either.
//   - Pairing visibility fallback: while the pairing code is shown, any
//     visible, non-minimized WinPod console refuses screenshots. Input is
//     not refused merely because the console is visible; it is refused
//     while the console is foreground because the console accepts
//     privileged commands. If the hosting terminal cannot even be
//     identified, the guard refuses instead of guessing.
func checkDesktopGuard(info pcInfo, windows []windowInfo, captureExcluded bool, console consoleWindowState, click *clickTarget, screenshot bool, pairingVisible bool) error {
	if info.Locked {
		return notSent("device_locked", "the PC is locked; ask the user to unlock it")
	}
	isConsole := func(w *windowInfo) bool {
		if w == nil {
			return false
		}
		return (console.Owner != 0 && w.HWND == console.Owner) || strings.HasPrefix(w.Title, consoleTitlePrefix)
	}
	// A minimized console is exempt even when it is technically the
	// foreground window: nothing of it is visible, input cannot reach it,
	// and refusing here would deadlock remote control - only local user
	// input could ever move focus elsewhere, while clicks on another
	// window resolve the state immediately.
	//
	// A click outside the console's bounds is exempt for the same reason:
	// it cannot type into, select in, or otherwise touch the console, but
	// it does move focus to another window - which is exactly the action
	// that resolves the foreground state. Keystrokes and clicks inside the
	// console stay refused: the console accepts privileged control commands
	// (unlock, revoke, quit), so input must never reach it.
	if isConsole(info.Foreground) && !info.Foreground.Minimized && !clickOutsideWindow(info.Foreground, click) {
		return notSent("protected_ui", "the WinPod console is in the foreground; it accepts privileged control commands and may show the pairing code, so it is never read or touched")
	}
	if console.UnresolvedHost {
		return notSent("protected_ui", "the terminal hosting the WinPod console cannot be identified, so the pairing code cannot be protected; restart WinPod in the classic console host or a terminal that exposes its owner window")
	}
	// The visibility fallback protects captures only, and only while the
	// pairing code is actually on screen: a wiped console shows nothing a
	// screenshot could leak, so restricting capture then would cost the user
	// for no benefit. Input cannot leak the pairing code either way - it
	// reaches the focused window, which the foreground refusal above already
	// keeps away from the console - and allowing it is what lets the agent
	// minimize a visible console itself instead of deadlocking remote control
	// until the user intervenes.
	if !captureExcluded && screenshot && pairingVisible {
		if console.Owner != 0 && console.Visible && !console.Minimized {
			return notSent("protected_ui", "the pairing code is shown on the visible WinPod console; the owner can wait for it to hide, or an input click can minimize the console first")
		}
		for i := range windows {
			if !windows[i].Minimized && isConsole(&windows[i]) {
				return notSent("protected_ui", "the pairing code is shown on the visible WinPod console; the owner can wait for it to hide, or an input click can minimize the console first")
			}
		}
	}
	return nil
}

// clickTarget is the screen point a mouse click is meant for. It matters
// to the guard because a click outside the console window cannot reach the
// console at all.
type clickTarget struct{ x, y int }

// clickOutsideWindow reports whether the intended click lands outside the
// console window's rectangle. A nil click is not an escape: keyboard input
// has no position and always reaches the focused window.
func clickOutsideWindow(w *windowInfo, click *clickTarget) bool {
	if click == nil || w == nil {
		return false
	}
	l, t, r, b := w.Bounds[0], w.Bounds[1], w.Bounds[2], w.Bounds[3]
	return !(click.x >= l && click.x < r && click.y >= t && click.y < b)
}

// guardDesktop applies checkDesktopGuard to the live desktop. The window
// list is only enumerated when the pairing-code visibility fallback can
// need it.
func (a *App) guardDesktop() error {
	return a.guardDesktopInner(nil, false)
}

func (a *App) guardDesktopClick(click *clickTarget) error {
	return a.guardDesktopInner(click, false)
}

// guardDesktopCapture is the capture-flavoured guard: unlike input, a
// screenshot can leak the pairing code, so the visibility fallback applies.
func (a *App) guardDesktopCapture() error {
	return a.guardDesktopInner(nil, true)
}

func (a *App) guardDesktopInner(click *clickTarget, screenshot bool) error {
	if !a.protectConsole {
		// Stdio mode prints no pairing code and reads no privileged console
		// commands, so the console-protection rules do not apply: in a
		// terminal whose ConPTY owner cannot be resolved they would otherwise
		// refuse every input and capture for no benefit. The locked-desktop
		// rule is not console-specific and still holds.
		if a.desktop.status().Locked {
			return notSent("device_locked", "the PC is locked; ask the user to unlock it")
		}
		return nil
	}
	excluded := consoleCaptureExcluded.Load()
	pairingVisible := consolePairingVisible.Load()
	var windows []windowInfo
	if !excluded && pairingVisible {
		windows = a.desktop.listWindows()
	}
	return checkDesktopGuard(a.desktop.status(), windows, excluded, a.desktop.consoleWindowState(), click, screenshot, pairingVisible)
}

// callBackend runs one tool action against the local desktop. It replaces
// WinPod's sealed loopback RPC to the Android app: on the PC the backend
// is in-process, so there is no bridge to reach or impersonate.
func (a *App) callBackend(ctx context.Context, action string, params map[string]any, caller rpcCaller) (json.RawMessage, error) {
	if params == nil {
		params = map[string]any{}
	}
	started := time.Now()
	res, summary, err := a.dispatchBackend(ctx, action, params)
	if isMutatingAction(action) {
		outcome := outcomeSent
		if err != nil {
			outcome = outcomeUnknown
			if be, ok := err.(*backendError); ok {
				outcome = be.Outcome
			}
		}
		a.recordAction(action, summary, outcome, started)
	}
	return res, err
}

func isMutatingAction(action string) bool {
	switch action {
	case "click", "type", "key", "scroll", "open_app", "open_url", "clipboard_set",
		"file_copy", "file_move", "file_rename", "file_delete", "file_upload", "file_download",
		windowFocus, windowMaximize, windowMinimize, windowMove, windowResize, windowClose, windowTerminate:
		return true
	}
	return false
}

// stateRoot is the directory holding WinPod's pairing and token state.
// Mutating file operations refuse to touch it, the same self-preservation
// the window tools apply to WinPod's process and console.
func (a *App) stateRoot() string {
	return filepath.Dir(a.statePath)
}

func (a *App) dispatchBackend(ctx context.Context, action string, args map[string]any) (json.RawMessage, string, error) {
	switch action {
	case "status":
		res, err := a.backendStatus()
		return res, "", err
	case "system_info":
		res, err := marshalMap(systemInfo())
		return res, "", err
	case "screenshot":
		shot, err := captureScreenshot(a.desktop, a.guardDesktopCapture, argInt(args, "max_width", 1280), argInt(args, "quality", 75))
		if err != nil {
			return nil, "", err
		}
		res, err := marshalMap(shot)
		return res, "", err
	case "list_windows":
		wins := a.desktop.listWindows()
		if wins == nil {
			wins = []windowInfo{}
		}
		res, err := marshalMap(map[string]any{"windows": wins, "count": len(wins)})
		return res, "", err
	case "wait":
		res, err := a.backendWait(ctx, args)
		return res, "", err
	case "file_copy":
		return backendFileCopy(ctx, args, a.stateRoot())
	case "file_move":
		return backendFileMove(ctx, args, a.stateRoot())
	case "file_rename":
		return backendFileRename(ctx, args, a.stateRoot())
	case "file_delete":
		return backendFileDelete(ctx, args, a.stateRoot())
	case "file_list":
		res, err := backendFileList(ctx, args)
		return res, "", err
	case "file_upload":
		return backendFileUpload(ctx, args, a.stateRoot())
	case "file_download":
		res, err := backendFileDownload(ctx, args, a.stateRoot())
		return res, "", err
	case "clipboard_get":
		res, err := backendClipboardGet(ctx, args, liveClipboardOps{})
		return res, "", err
	case "clipboard_set":
		return backendClipboardSet(ctx, args, liveClipboardOps{})
	case "process_list":
		res, err := backendProcessList(ctx, args, liveProcessOps{})
		return res, "", err
	case "ui_tree":
		res, err := backendUITree(ctx, args, liveUITreeOps{})
		return res, "", err
	case "ui_find":
		res, err := backendUIFind(ctx, args, liveUITreeOps{})
		return res, "", err
	case "click":
		x, y := argInt(args, "x", -1), argInt(args, "y", -1)
		button := strings.ToLower(argString(args, "button"))
		if button == "" {
			button = "left"
		}
		double := argBool(args, "double_click")
		summary := fmt.Sprintf("click %s %d,%d", button, x, y)
		if x < 0 || y < 0 {
			return nil, summary, notSent("invalid_argument", "pc_click needs x and y in screen pixels")
		}
		if err := a.guardDesktopClick(&clickTarget{x, y}); err != nil {
			return nil, summary, err
		}
		if err := a.desktop.click(x, y, button, double); err != nil {
			return nil, summary, err
		}
		res, err := marshalMap(map[string]any{
			"outcome": outcomeSent, "x": x, "y": y, "button": button,
			"double_click": double, "foreground": a.foregroundSummary(),
		})
		return res, summary, err
	case "type":
		text := argString(args, "text")
		submit := argBool(args, "submit")
		summary := fmt.Sprintf("type %d chars", len([]rune(text)))
		if text == "" && !submit {
			return nil, summary, notSent("invalid_argument", "pc_type needs text, or submit:true")
		}
		if err := a.guardDesktop(); err != nil {
			return nil, summary, err
		}
		if text != "" {
			if err := a.desktop.typeText(text); err != nil {
				return nil, summary, err
			}
		}
		if submit {
			if err := a.desktop.key("enter"); err != nil {
				return nil, summary, err
			}
		}
		res, err := marshalMap(map[string]any{
			"outcome": outcomeSent, "chars": len([]rune(text)), "submit": submit,
			"foreground": a.foregroundSummary(),
		})
		return res, summary, err
	case "key":
		combo := strings.TrimSpace(argString(args, "key"))
		summary := "key " + combo
		if combo == "" {
			return nil, summary, notSent("invalid_argument", "pc_key needs a key or combo like \"ctrl+c\"")
		}
		if err := a.guardDesktop(); err != nil {
			return nil, summary, err
		}
		if err := a.desktop.key(combo); err != nil {
			return nil, summary, err
		}
		res, err := marshalMap(map[string]any{
			"outcome": outcomeSent, "key": combo, "foreground": a.foregroundSummary(),
		})
		return res, summary, err
	case "scroll":
		x, y := argInt(args, "x", -1), argInt(args, "y", -1)
		direction := strings.ToLower(strings.TrimSpace(argString(args, "direction")))
		delta := argInt(args, "delta", 0)
		summary := fmt.Sprintf("scroll %d", delta)
		if x < -1 || y < -1 || (x < 0) != (y < 0) {
			return nil, summary, notSent("invalid_argument", "pc_scroll needs both x and y, or neither, in screen pixels")
		}
		switch direction {
		case "", "down", "up", "left", "right":
		default:
			return nil, summary, notSent("invalid_argument", "direction must be down, up, left or right")
		}
		if delta == 0 {
			// Direction form: down scrolls content up (wheel towards user).
			switch direction {
			case "up", "right":
				delta = 3
			case "left":
				delta = -3
			default: // down
				delta = -3
			}
		}
		horizontal := argBool(args, "horizontal") || direction == "left" || direction == "right"
		summary = fmt.Sprintf("scroll %d", delta)
		if err := a.guardDesktop(); err != nil {
			return nil, summary, err
		}
		if err := a.desktop.scroll(x, y, delta, horizontal); err != nil {
			return nil, summary, err
		}
		res, err := marshalMap(map[string]any{"outcome": outcomeSent, "delta": delta, "horizontal": horizontal})
		return res, summary, err
	case "open_app":
		app := strings.TrimSpace(argString(args, "app"))
		summary := "open_app " + app
		if app == "" {
			return nil, summary, notSent("invalid_argument", "pc_open_app needs an app name or path")
		}
		if err := a.guardDesktop(); err != nil {
			return nil, summary, err
		}
		before := a.desktop.status().Foreground
		if err := a.desktop.openApp(app); err != nil {
			return nil, summary, err
		}
		after := a.waitForegroundChange(before, 3*time.Second)
		res, err := marshalMap(map[string]any{
			"outcome": outcomeSent, "app": app, "launched": true,
			"app_changed": !sameWindow(before, after), "foreground": windowSummary(after),
		})
		return res, summary, err
	case "open_url":
		rawURL := strings.TrimSpace(argString(args, "url"))
		summary := "open_url"
		if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
			return nil, summary, notSent("invalid_argument", "pc_open_url only opens http(s) URLs")
		}
		if err := a.guardDesktop(); err != nil {
			return nil, summary, err
		}
		before := a.desktop.status().Foreground
		if err := a.desktop.openURL(rawURL); err != nil {
			return nil, summary, err
		}
		after := a.waitForegroundChange(before, 3*time.Second)
		res, err := marshalMap(map[string]any{
			"outcome": outcomeSent, "launched": true,
			"app_changed": !sameWindow(before, after), "foreground": windowSummary(after),
		})
		return res, summary, err
	case windowFocus, windowMaximize, windowMinimize, windowMove, windowResize, windowClose, windowTerminate:
		res, summary, err := backendWindowOperation(ctx, action, args)
		return res, summary, err
	}
	return nil, "", notSent("unknown_action", "unknown action %q", action)
}

// splitAppCommand separates an executable from its arguments. Quoted paths are
// honored. For unquoted input the filesystem is the only reliable boundary:
// the longest space-terminated prefix that exists as a file is the executable,
// whatever extension it has - without it, "c:\tools\build.bat target.exe"
// would be misread as one executable because the .exe sits in the argument.
// When no prefix exists (the path may simply be wrong), a path separator
// before the first space means a space-containing full path is likely, so the
// first .exe boundary is preferred; simple command names such as "notepad
// document.exe" still split at the first space as users expect.
func splitAppCommand(app string) (exe, params string) {
	app = strings.TrimSpace(app)
	if app == "" {
		return "", ""
	}
	if app[0] == '"' {
		if rel := strings.IndexByte(app[1:], '"'); rel >= 0 {
			end := rel + 1 // absolute index of the closing quote
			return app[1:end], strings.TrimSpace(app[end+1:])
		}
	}
	if existingFile(app) {
		return app, ""
	}
	first, rest, hadSpace := strings.Cut(app, " ")
	if !hadSpace {
		return app, ""
	}
	rest = strings.TrimSpace(rest)
	if strings.HasSuffix(strings.ToLower(first), ".exe") {
		return first, rest
	}
	best := ""
	for i := 0; i < len(app); i++ {
		if app[i] != ' ' {
			continue
		}
		if prefix := app[:i]; existingFile(prefix) {
			best = prefix
		}
	}
	if best != "" {
		return best, strings.TrimSpace(app[len(best):])
	}
	if strings.ContainsAny(first, `\/`) {
		lower := strings.ToLower(app)
		for start := 0; start < len(lower); {
			idx := strings.Index(lower[start:], ".exe")
			if idx < 0 {
				break
			}
			idx += start
			end := idx + len(".exe")
			if end == len(app) || app[end] == ' ' || app[end] == '\t' {
				return app[:end], strings.TrimSpace(app[end:])
			}
			start = end
		}
	}
	return first, rest
}

// existingFile reports whether path names an existing non-directory, so a
// directory that happens to share a prefix with the command line is not
// mistaken for the executable.
func existingFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func sameWindow(a, b *windowInfo) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Handle != "" && b.Handle != "" {
		return strings.EqualFold(a.Handle, b.Handle)
	}
	return a.PID == b.PID && a.Title == b.Title
}

func windowSummary(w *windowInfo) map[string]any {
	if w == nil {
		return nil
	}
	m := map[string]any{"title": w.Title, "process": w.Process, "pid": w.PID}
	if w.Handle != "" {
		m["handle"] = w.Handle
	}
	return m
}

// foregroundSummary reports the foreground window after a short settle, so
// an input result says what it led to.
func (a *App) foregroundSummary() map[string]any {
	time.Sleep(300 * time.Millisecond)
	return windowSummary(a.desktop.status().Foreground)
}

func (a *App) waitForegroundChange(before *windowInfo, budget time.Duration) *windowInfo {
	deadline := time.Now().Add(budget)
	for {
		now := a.desktop.status().Foreground
		if !sameWindow(before, now) || time.Now().After(deadline) {
			return now
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// backendWait mirrors phone_wait's basics: wait until a window whose title
// contains the text exists (or is in the foreground), or the timeout runs
// out. It never polls faster than the desktop changes.
func (a *App) backendWait(ctx context.Context, args map[string]any) (json.RawMessage, error) {
	text := argString(args, "text")
	timeoutMs := argInt(args, "timeout_ms", 5000)
	if timeoutMs < 0 {
		timeoutMs = 0
	}
	if timeoutMs > 10000 {
		timeoutMs = 10000
	}
	started := time.Now()
	deadline := started.Add(time.Duration(timeoutMs) * time.Millisecond)
	for {
		matched := false
		if text == "" {
			matched = true
		} else {
			for _, w := range a.desktop.listWindows() {
				if strings.Contains(strings.ToLower(w.Title), strings.ToLower(text)) {
					matched = true
					break
				}
			}
		}
		if matched || time.Now().After(deadline) {
			return marshalMap(map[string]any{
				"matched":          matched,
				"budget_exhausted": !matched,
				"waited_ms":        time.Since(started).Milliseconds(),
				"foreground":       windowSummary(a.desktop.status().Foreground),
			})
		}
		select {
		case <-ctx.Done():
			return nil, &backendError{Outcome: outcomeUnknown, Code: "request_cancelled", Msg: "request cancelled while waiting"}
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// backendStatus is pc_status: machine, screen, foreground window, network
// mode and the recent inputs, in the shape phone_status established.
func (a *App) backendStatus() (json.RawMessage, error) {
	info := a.desktop.status()
	m := map[string]any{
		"hostname":     info.Hostname,
		"os":           platformOSName,
		"os_version":   info.OSVersion,
		"screen_size":  []int{info.ScreenW, info.ScreenH},
		"screen_on":    true,
		"is_locked":    info.Locked,
		"cursor":       []int{info.CursorX, info.CursorY},
		"foreground":   windowSummary(info.Foreground),
		"last_actions": a.lastActionsSnapshot(),
	}
	if a.publicBase != "" {
		m["mcp_url"] = a.publicBase + "/mcp"
	}
	m["network_mode"] = a.mode
	m["funnel_ready"] = a.funnelReady.Load()
	if wd := a.watchdog.Load(); wd != nil {
		if h := wd.snapshot(); h != nil {
			m["tailscale_online"] = h.Online
			m["tailscale_key_expired"] = h.KeyExpired
			if h.KeyExpiryAt > 0 {
				m["tailscale_key_expiry_at"] = h.KeyExpiryAt
			}
		}
	}
	if info.Locked {
		m["issues"] = []map[string]any{{
			"code":        "screen_locked",
			"user_action": "Unlock the PC; WinPod cannot unlock it or drive the lock screen.",
		}}
	}
	return marshalMap(m)
}
