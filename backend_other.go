//go:build !windows

package main

// Non-Windows stub backend. WinPod's desktop control is Windows-only, but
// the OAuth/MCP machinery is platform-neutral; this stub lets the server
// build and run its tests (and a local smoke test of pairing) on Linux.

import (
	"os"
	"runtime"
)

var platformOSName = runtime.GOOS

func platformSetConsoleTitle(string) {}

// There is no desktop console display concern on this platform; report the
// wipe as done so the visible flag tracks intent rather than platform.
func platformClearConsole() bool { return true }

func platformConsoleWindowState() consoleWindowState { return consoleWindowState{} }

// No desktop capture exists on this platform (screenshot is unsupported),
// so there is nothing to exclude the console from.
func platformExcludeConsoleFromCapture() bool { return true }

func platformStatus() pcInfo {
	host, _ := os.Hostname()
	return pcInfo{Hostname: host, OSVersion: runtime.GOOS}
}

// platformSystemInfo reports what the stub can honestly know: identity,
// CPU count and (via the shared helper) network interfaces. Memory,
// drives, uptime and monitor topology are Windows-only and stay absent.
func platformSystemInfo() map[string]any {
	host, _ := os.Hostname()
	return map[string]any{
		"hostname": host,
		"platform": platformOSName,
		"os":       map[string]any{"name": runtime.GOOS},
		"note":     "memory, drives, uptime and display topology are only reported on Windows",
	}
}

func platformListWindows() []windowInfo { return nil }

func platformScreenshot(maxWidth, quality int) (map[string]any, error) {
	return nil, unsupported()
}

func platformClick(x, y int, button string, double bool) error { return unsupported() }
func platformScroll(x, y, delta int, horizontal bool) error    { return unsupported() }
func platformType(text string) error                           { return unsupported() }
func platformKey(combo string) error                           { return unsupported() }
func platformOpenApp(app string) error                         { return unsupported() }
func platformOpenURL(url string) error                         { return unsupported() }

func platformWindowOperationsSupported() bool         { return false }
func platformConsoleWindowHandles() []uintptr         { return nil }
func platformWindowIsOpen(hwnd uintptr) bool          { return false }
func platformWindowFocus(hwnd uintptr) error          { return unsupported() }
func platformWindowMaximize(hwnd uintptr) error       { return unsupported() }
func platformWindowMinimize(hwnd uintptr) error       { return unsupported() }
func platformWindowMove(hwnd uintptr, x, y int) error { return unsupported() }
func platformWindowResize(hwnd uintptr, width, height int) error {
	return unsupported()
}
func platformWindowClose(hwnd uintptr) error        { return unsupported() }
func platformWindowTerminate(pid int) error         { return unsupported() }
func platformProcessRunning(pid int) bool           { return false }
func platformClipboardRead() (clipboardData, error) { return clipboardData{}, unsupported() }

func platformClipboardWrite(text string) (uint32, error) { return 0, unsupported() }
func platformProcessList() ([]processInfo, error)        { return nil, unsupported() }
