package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every advertised tool must have a spec, and vice versa; the read-only
// list must contain exactly the non-mutating tools.
func TestToolListMatchesSpecs(t *testing.T) {
	if len(mcpTools) != len(toolActions) {
		t.Fatalf("mcpTools has %d entries, toolActions %d", len(mcpTools), len(toolActions))
	}
	for _, tool := range mcpTools {
		name, _ := tool["name"].(string)
		if _, ok := toolActions[name]; !ok {
			t.Errorf("tool %q has no spec", name)
		}
		if !strings.HasPrefix(name, "pc_") {
			t.Errorf("tool %q is not pc_-prefixed", name)
		}
	}
	for _, tool := range toolsForScope(scopeRead) {
		name, _ := tool["name"].(string)
		if toolActions[name].capability != scopeScreen {
			t.Errorf("read-only list contains non-screen tool %q", name)
		}
	}
}

// A read-only token must never reach a mutating tool, even by calling it
// directly without listing it first.
func TestReadOnlyTokenCannotControl(t *testing.T) {
	app := newTestOnlyApp(t)
	ctx := withCaller(context.Background(), rpcCaller{ClientID: "c1", Scope: scopeRead})
	resp := app.handleRPC(ctx, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "pc_click", "arguments": map[string]any{"x": 1.0, "y": 2.0}},
	})
	text := resp["result"].(map[string]any)["content"].([]map[string]any)[0]["text"].(string)
	if !strings.Contains(text, "insufficient_scope") || !strings.Contains(text, outcomeNotSent) {
		t.Fatalf("read-only pc_click was not refused as not_sent/insufficient_scope: %s", text)
	}
}

// Invalid arguments are rejected before delivery, on any platform.
func TestBackendRejectsBadArgs(t *testing.T) {
	app := newTestOnlyApp(t)
	cases := []struct {
		action string
		args   map[string]any
	}{
		{"click", map[string]any{}},
		{"type", map[string]any{}},
		{"key", map[string]any{}},
		{"scroll", map[string]any{"x": 1.0}},
		{"scroll", map[string]any{"direction": "diagonal"}},
		{"scroll", map[string]any{"x": -2.0, "y": -2.0}},
		{"open_app", map[string]any{}},
		{"open_url", map[string]any{"url": "file:///etc/passwd"}},
		{"nonsense", nil},
	}
	for _, c := range cases {
		_, err := app.callBackend(context.Background(), c.action, c.args, rpcCaller{})
		be, ok := err.(*backendError)
		if !ok || be.Outcome != outcomeNotSent {
			t.Errorf("%s %v: want not_sent backendError, got %v", c.action, c.args, err)
		}
	}
}

func TestConsoleCaptureExclusionOnlyTrustsClassicConhost(t *testing.T) {
	for class, want := range map[string]bool{
		"ConsoleWindowClass":         true,
		"PseudoConsoleWindow":        false,
		"Windows.UI.Core.CoreWindow": false,
		"":                           false,
	} {
		if got := canExcludeConsoleWindowClass(class); got != want {
			t.Errorf("canExcludeConsoleWindowClass(%q) = %v, want %v", class, got, want)
		}
	}
}

func TestPointInPrimaryScreen(t *testing.T) {
	for _, c := range []struct {
		x, y, w, h int
		want       bool
	}{
		{0, 0, 1920, 1080, true},
		{1919, 1079, 1920, 1080, true},
		{1920, 0, 1920, 1080, false},
		{0, 1080, 1920, 1080, false},
		{-1, 0, 1920, 1080, false},
		{10, 10, 0, 0, false},
	} {
		if got := pointInPrimaryScreen(c.x, c.y, c.w, c.h); got != c.want {
			t.Errorf("pointInPrimaryScreen(%d,%d,%d,%d) = %v, want %v", c.x, c.y, c.w, c.h, got, c.want)
		}
	}
}

func TestSplitAppCommand(t *testing.T) {
	for _, c := range []struct {
		input, exe, params string
	}{
		{`notepad`, `notepad`, ``},
		{`notepad document.exe`, `notepad`, `document.exe`},
		{`chrome.exe --profile-directory=Default`, `chrome.exe`, `--profile-directory=Default`},
		{`code C:\project`, `code`, `C:\project`},
		{`C:\Program Files\App.exe /silent`, `C:\Program Files\App.exe`, `/silent`},
		{`C:\exe\Program Files\App.exe /silent`, `C:\exe\Program Files\App.exe`, `/silent`},
		{`.\my helper.exe /scan`, `.\my helper.exe`, `/scan`},
		{`"C:\Program Files\App.exe" /silent`, `C:\Program Files\App.exe`, `/silent`},
	} {
		exe, params := splitAppCommand(c.input)
		if exe != c.exe || params != c.params {
			t.Errorf("splitAppCommand(%q) = %q, %q; want %q, %q", c.input, exe, params, c.exe, c.params)
		}
	}

	existing := filepath.Join(t.TempDir(), "my app.exe")
	if err := os.WriteFile(existing, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if exe, params := splitAppCommand(existing); exe != existing || params != "" {
		t.Errorf("existing path = %q, %q; want %q, empty params", exe, params, existing)
	}

	// A batch file or extensionless helper whose argument happens to end in
	// .exe must not be swallowed into the executable path: the existing file
	// is the boundary, not the first .exe in the whole string.
	batch := filepath.Join(t.TempDir(), "build.bat")
	if err := os.WriteFile(batch, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if exe, params := splitAppCommand(batch + " target.exe"); exe != batch || params != "target.exe" {
		t.Errorf("batch with .exe argument = %q, %q; want %q, target.exe", exe, params, batch)
	}

	// The same holds when the executable itself lives in a directory with a
	// space in its name: the existing path still wins over the .exe scan.
	spacedDir := filepath.Join(t.TempDir(), "my tools")
	if err := os.MkdirAll(spacedDir, 0700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(spacedDir, "run.cmd")
	if err := os.WriteFile(script, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if exe, params := splitAppCommand(script + " setup.exe"); exe != script || params != "setup.exe" {
		t.Errorf("script in spaced dir with .exe argument = %q, %q; want %q, setup.exe", exe, params, script)
	}

	// A directory sharing a space-terminated prefix with the command line is
	// not an executable: here tmp/tools exists as a directory, but only the
	// longer file path is a valid split point.
	collision := t.TempDir()
	if err := os.MkdirAll(filepath.Join(collision, "tools"), 0700); err != nil {
		t.Fatal(err)
	}
	deeper := filepath.Join(collision, "tools sub")
	if err := os.MkdirAll(deeper, 0700); err != nil {
		t.Fatal(err)
	}
	deepExe := filepath.Join(deeper, "app.exe")
	if err := os.WriteFile(deepExe, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if exe, params := splitAppCommand(deepExe + " /x"); exe != deepExe || params != "/x" {
		t.Errorf("path behind a directory prefix = %q, %q; want %q, /x", exe, params, deepExe)
	}

	// The speculative .exe split is kept for paths that do not exist: there is
	// no filesystem boundary to find, and the spaced-path guess is the best one.
	missing := filepath.Join(t.TempDir(), "no such dir", "app.exe")
	if exe, params := splitAppCommand(missing + " /silent"); exe != missing || params != "/silent" {
		t.Errorf("missing spaced .exe path = %q, %q; want %q, /silent", exe, params, missing)
	}
}

// The networked server protects its console by default; stdio mode opts out
// because it never prints a pairing code nor reads privileged console commands.
func TestConsoleProtectionDefault(t *testing.T) {
	app := newTestOnlyApp(t)
	if !app.protectConsole {
		t.Fatal("networked app must protect the console by default")
	}
}

// pc_status answers on any platform and carries the fields agents rely on.
func TestBackendStatusShape(t *testing.T) {
	app := newTestOnlyApp(t)
	raw, err := app.callBackend(context.Background(), "status", nil, rpcCaller{})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"hostname", "os", "screen_size", "is_locked", "last_actions", "network_mode"} {
		if _, ok := m[key]; !ok {
			t.Errorf("pc_status missing %q: %s", key, raw)
		}
	}
}

// pc_wait times out honestly when nothing matches.
func TestBackendWaitTimeout(t *testing.T) {
	app := newTestOnlyApp(t)
	start := time.Now()
	raw, err := app.callBackend(context.Background(), "wait",
		map[string]any{"text": "no-such-window-title-xyz", "timeout_ms": 300.0}, rpcCaller{})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m["matched"] != false || m["budget_exhausted"] != true {
		t.Fatalf("wait should report unmatched timeout: %s", raw)
	}
	if time.Since(start) < 300*time.Millisecond {
		t.Fatalf("wait returned before its timeout")
	}
}

func TestScaledScreenshotSize(t *testing.T) {
	for _, c := range []struct {
		w, h, maxWidth int
		wantW, wantH   int
	}{
		{1920, 1080, 1280, 1280, 720},
		{3840, 2160, 1280, 1280, 720},
		{2160, 3840, 1280, 720, 1280},
		{800, 600, 1280, 800, 600},
		{100, 10000, 500, 5, 500},
		{0, 0, 1280, 1, 1},
	} {
		if gotW, gotH := scaledScreenshotSize(c.w, c.h, c.maxWidth); gotW != c.wantW || gotH != c.wantH {
			t.Errorf("scaledScreenshotSize(%d, %d, %d) = %dx%d, want %dx%d", c.w, c.h, c.maxWidth, gotW, gotH, c.wantW, c.wantH)
		}
	}
}

// The desktop guard keeps the pairing code out of screenshots and keeps
// input away from the privileged console: a locked PC or foreground
// console refuses, while a visible background console showing the code
// refuses captures only. A minimized console, hidden code, or capture
// exclusion is fine.
func TestDesktopGuard(t *testing.T) {
	console := windowInfo{Title: "WinPod - keep this window open", Process: "winpod.exe", HWND: 41}
	boundedConsole := windowInfo{Title: "WinPod - keep this window open", Process: "winpod.exe", HWND: 43, Bounds: [4]int{100, 100, 500, 400}}
	minimized := console
	minimized.Minimized = true
	terminal := windowInfo{Title: "Windows Terminal", Process: "WindowsTerminal.exe", HWND: 42}
	terminalMinimized := terminal
	terminalMinimized.Minimized = true
	browser := windowInfo{Title: "Example - Browser", Process: "browser.exe"}
	terminalState := consoleWindowState{Owner: 42, Visible: true}
	terminalMinimizedState := consoleWindowState{Owner: 42, Visible: true, Minimized: true}
	unresolvedState := consoleWindowState{Owner: 99, UnresolvedHost: true}
	cases := []struct {
		name           string
		info           pcInfo
		windows        []windowInfo
		excluded       bool
		console        consoleWindowState
		click          *clickTarget
		shot           bool
		pairingVisible bool
		wantCode       string // "" means allowed
	}{
		{"locked", pcInfo{Locked: true}, nil, true, consoleWindowState{}, nil, false, false, "device_locked"},
		{"console foreground, excluded", pcInfo{Foreground: &console}, nil, true, consoleWindowState{}, nil, false, false, "protected_ui"},
		{"console foreground, not excluded", pcInfo{Foreground: &console}, []windowInfo{console}, false, consoleWindowState{}, nil, false, false, "protected_ui"},
		{"console foreground, click inside console", pcInfo{Foreground: &boundedConsole}, nil, true, consoleWindowState{}, &clickTarget{200, 200}, false, false, "protected_ui"},
		{"console foreground, click outside console", pcInfo{Foreground: &boundedConsole}, nil, true, consoleWindowState{}, &clickTarget{20, 20}, false, false, ""},
		{"console foreground, click on edge inside bounds", pcInfo{Foreground: &boundedConsole}, nil, true, consoleWindowState{}, &clickTarget{100, 100}, false, false, "protected_ui"},
		{"console foreground, keyboard input has no escape", pcInfo{Foreground: &boundedConsole}, nil, true, consoleWindowState{}, nil, false, false, "protected_ui"},
		{"console foreground minimized, excluded", pcInfo{Foreground: &minimized}, nil, true, consoleWindowState{}, nil, false, false, ""},
		{"console foreground minimized, not excluded", pcInfo{Foreground: &minimized}, []windowInfo{minimized}, false, consoleWindowState{}, nil, false, false, ""},
		{"console visible in background, input allowed", pcInfo{Foreground: &browser}, []windowInfo{browser, console}, false, consoleWindowState{}, nil, false, false, ""},
		{"console visible in background, capture refused", pcInfo{Foreground: &browser}, []windowInfo{browser, console}, false, consoleWindowState{}, nil, true, true, "protected_ui"},
		{"console visible in background, excluded", pcInfo{Foreground: &browser}, []windowInfo{browser, console}, true, consoleWindowState{}, nil, false, false, ""},
		{"console minimized, not excluded", pcInfo{Foreground: &browser}, []windowInfo{browser, minimized}, false, consoleWindowState{}, nil, false, false, ""},
		{"terminal foreground by hwnd, excluded", pcInfo{Foreground: &terminal}, nil, true, terminalState, nil, false, false, "protected_ui"},
		{"console visible background, code hidden, capture allowed", pcInfo{Foreground: &browser}, []windowInfo{browser, console}, false, consoleWindowState{}, nil, true, false, ""},
		{"terminal visible by hwnd, code hidden, capture allowed", pcInfo{Foreground: &browser}, []windowInfo{browser, terminal}, false, terminalState, nil, true, false, ""},
		{"terminal visible by hwnd, input allowed", pcInfo{Foreground: &browser}, []windowInfo{browser, terminal}, false, terminalState, nil, false, false, ""},
		{"terminal visible by hwnd, capture refused", pcInfo{Foreground: &browser}, []windowInfo{browser, terminal}, false, terminalState, nil, true, true, "protected_ui"},
		{"terminal minimized by hwnd, not excluded", pcInfo{Foreground: &browser}, []windowInfo{browser, terminalMinimized}, false, terminalMinimizedState, nil, false, false, ""},
		{"resolved terminal owner missing, input allowed", pcInfo{Foreground: &browser}, []windowInfo{browser}, false, terminalState, nil, false, false, ""},
		{"resolved terminal owner missing, capture refused", pcInfo{Foreground: &browser}, []windowInfo{browser}, false, terminalState, nil, true, true, "protected_ui"},
		{"unresolved terminal host, excluded", pcInfo{Foreground: &browser}, nil, true, unresolvedState, nil, false, false, "protected_ui"},
		{"unresolved terminal host, minimized guess", pcInfo{Foreground: &browser}, []windowInfo{browser, terminalMinimized}, false, unresolvedState, nil, false, false, "protected_ui"},
		{"no console window, not excluded", pcInfo{Foreground: &browser}, []windowInfo{browser}, false, consoleWindowState{}, nil, false, false, ""},
		{"nothing foreground, excluded", pcInfo{}, nil, true, consoleWindowState{}, nil, false, false, ""},
	}
	for _, c := range cases {
		err := checkDesktopGuard(c.info, c.windows, c.excluded, c.console, c.click, c.shot, c.pairingVisible)
		if c.wantCode == "" {
			if err != nil {
				t.Errorf("%s: want allowed, got %v", c.name, err)
			}
			continue
		}
		be, ok := err.(*backendError)
		if !ok || be.Code != c.wantCode || be.Outcome != outcomeNotSent {
			t.Errorf("%s: want not_sent/%s, got %v", c.name, c.wantCode, err)
		}
	}
}

// The pairing code rotates: the old code stops working immediately.
func TestPairingCodeRotation(t *testing.T) {
	app := newTestOnlyApp(t)
	app.rotatePairingCode("test")
	first, err := app.currentPairingCode()
	if err != nil || !isSixDigits(first) {
		t.Fatalf("bad first code %q err %v", first, err)
	}
	if res, _ := app.checkPairingCode(first); res != pairingOK {
		t.Fatalf("current code rejected: %v", res)
	}
	app.rotatePairingCode("test")
	second, _ := app.currentPairingCode()
	if second == first {
		t.Skip("rotation produced the same code by chance")
	}
	if res, _ := app.checkPairingCode(first); res == pairingOK {
		t.Fatal("old pairing code still works after rotation")
	}
}

// A successful validation consumes the code even before the approval path has
// installed its replacement. This is what keeps overlapping approval requests
// from reusing the code they all read.
func TestPairingCodeConsumedBeforeRotation(t *testing.T) {
	app := newTestOnlyApp(t)
	app.rotatePairingCode("test")
	code, err := app.currentPairingCode()
	if err != nil {
		t.Fatal(err)
	}
	if res, _ := app.checkPairingCode(code); res != pairingOK {
		t.Fatalf("current code rejected: %v", res)
	}
	if res, _ := app.checkPairingCode(code); res != pairingUnavailable {
		t.Fatalf("consumed code before rotation: %v, want pairingUnavailable", res)
	}
	app.rotatePairingCode("test")
	if replacement, _ := app.currentPairingCode(); replacement != code {
		if res, _ := app.checkPairingCode(replacement); res != pairingOK {
			t.Fatalf("replacement code rejected: %v", res)
		}
	}
}

// Revoke-all and pause keep their DroidPod meaning without the app.
func TestRevokeAllAndPause(t *testing.T) {
	app := newTestOnlyApp(t)
	app.mu.Lock()
	app.state.Clients["c1"] = OAuthClient{ClientID: "c1", ClientName: "Agent"}
	app.state.Tokens[tokenHash("secret-token")] = TokenRecord{ClientID: "c1", Scope: scopeFull}
	_ = app.saveStateLocked()
	app.mu.Unlock()

	clients, tokens, err := app.revokeAll()
	if err != nil || clients != 1 || tokens != 1 {
		t.Fatalf("revokeAll = %d clients %d tokens err %v", clients, tokens, err)
	}
	if len(app.state.Tokens) != 0 || len(app.state.Clients) != 0 {
		t.Fatal("revokeAll left state behind")
	}

	app.setPaused(true)
	if !app.isPaused() {
		t.Fatal("pause did not stick")
	}
	app.setPaused(false)
	if app.isPaused() {
		t.Fatal("resume did not stick")
	}
}

// callTool runs one MCP tools/call in-process and returns its text and
// isError flag.
func callTool(t *testing.T, app *App, ctx context.Context, name string, args map[string]any) (string, bool) {
	t.Helper()
	resp := app.handleRPC(ctx, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args},
	})
	result, _ := resp["result"].(map[string]any)
	if result == nil {
		t.Fatalf("%s: no result in %v", name, resp)
	}
	content, _ := result["content"].([]map[string]any)
	if len(content) == 0 {
		t.Fatalf("%s: empty content in %v", name, resp)
	}
	text, _ := content[0]["text"].(string)
	isError, _ := result["isError"].(bool)
	return text, isError
}

func decode(t *testing.T, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("decode %q: %v", text, err)
	}
	return m
}
