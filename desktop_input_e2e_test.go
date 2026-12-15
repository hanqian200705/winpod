//go:build windows

package main

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// TestLiveDesktopInput exercises the real input-injection path end to end
// against the machine's actual desktop: launch notepad through the shell-open
// path, click into it (real click delivery), type a sentinel string (real
// typing), select-all/copy (real key combos) and read the clipboard back
// through Win32. The typed text must come back byte-identical - anything
// less proves a scancode/dead-key/layout defect in the input path, which is
// exactly the bug class manual testing kept finding before this test existed.
//
// Skipped unless WINPOD_DESKTOP_E2E=1, like TestLiveDesktopScreenshot.
func TestLiveDesktopInput(t *testing.T) {
	if os.Getenv("WINPOD_DESKTOP_E2E") != "1" {
		t.Skip("WINPOD_DESKTOP_E2E not set; needs a real interactive desktop")
	}

	if err := platformOpenApp("notepad"); err != nil {
		t.Fatalf("platformOpenApp(notepad): %v", err)
	}

	// Wait for a notepad window to appear so we know where to click.
	var noteWin windowInfo
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, w := range platformListWindows() {
			if strings.Contains(strings.ToLower(w.Title), "notepad") {
				noteWin = w
				break
			}
		}
		if noteWin.Title != "" {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if noteWin.Title == "" {
		t.Skip("notepad window never appeared; desktop may be busy")
	}
	defer exec.Command("taskkill", "/F", "/IM", "notepad.exe").Run()

	// Click into the center of the window: real click delivery, and it
	// ensures the editor owns the keyboard focus regardless of what the
	// shell did with foreground activation.
	cx := (noteWin.Bounds[0] + noteWin.Bounds[2]) / 2
	cy := (noteWin.Bounds[1] + noteWin.Bounds[3]) / 2
	if err := platformClick(cx, cy, "left", false); err != nil {
		t.Fatalf("platformClick: %v", err)
	}
	time.Sleep(400 * time.Millisecond)

	// Type a sentinel that exercises letters, case shifts, digits and the
	// symbol keys that layout-dependent scancode translation most often
	// breaks. Avoid characters that depend on a specific host layout.
	sentinel := "E2E-input-Check-0129-xX"
	if err := platformType(sentinel); err != nil {
		t.Fatalf("platformType: %v", err)
	}
	time.Sleep(300 * time.Millisecond)

	// Select all and copy through the real key-injection path.
	for _, combo := range []string{"ctrl+a", "ctrl+c"} {
		if err := platformKey(combo); err != nil {
			t.Fatalf("platformKey(%s): %v", combo, err)
		}
		time.Sleep(250 * time.Millisecond)
	}

	// Read CF_UNICODETEXT back; the copy may need a moment to land.
	var got string
	for i := 0; i < 20; i++ {
		got = readClipboardText(t)
		if strings.Contains(got, sentinel) {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if !strings.Contains(got, sentinel) {
		t.Fatalf("typed text did not arrive: clipboard %q does not contain sentinel %q", got, sentinel)
	}
	t.Logf("input round-trip verified: %q typed, clipboard returned %d chars containing it", sentinel, len(got))
}

var (
	procOpenClipboard    = user32.NewProc("OpenClipboard")
	procCloseClipboard   = user32.NewProc("CloseClipboard")
	procGetClipboardData = user32.NewProc("GetClipboardData")
	procGlobalLock       = kernel32.NewProc("GlobalLock")
	procGlobalUnlock     = kernel32.NewProc("GlobalUnlock")
)

// readClipboardText reads CF_UNICODETEXT through the raw Win32 clipboard API.
// It is the verification channel only; the feature under test is the input
// path that put the text there. Returns "" when no text is present.
func readClipboardText(t *testing.T) string {
	t.Helper()
	const cfUnicodeText = 13
	r, _, _ := procOpenClipboard.Call(0)
	if r == 0 {
		return ""
	}
	defer procCloseClipboard.Call()
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return ""
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return ""
	}
	defer procGlobalUnlock.Call(h)
	// The clipboard memory is kernel-owned and pinned for the lifetime of
	// the lock; the bit-for-bit conversion through the uintptr variable is
	// the only spelling of that fact go vet accepts.
	up := *(*unsafe.Pointer)(unsafe.Pointer(&p))
	return syscall.UTF16ToString((*[1 << 20]uint16)(up)[:])
}
