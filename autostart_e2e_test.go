//go:build windows

package main

// End-to-end test of the autostart chain against the real Windows Task
// Scheduler: install registers and starts, the launcher supervises a real
// child, a killed child comes back, uninstall removes everything. This is
// the regression net for the things unit tests cannot see - schtasks XML
// acceptance, interactive-token process spawning, real process exit codes.
//
// Skipped unless WINPOD_AUTOSTART_E2E=1: it needs an interactive Windows
// session (the GitHub-hosted runners have one) and registers a real
// scheduled task for the current user.
//
// The supervised child never completes Tailscale sign-in in CI, which is
// fine: it stays alive waiting, and an alive child is all the supervision
// test needs.

import (
	"bytes"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func autostartE2EBinary(t *testing.T) string {
	t.Helper()
	if b := os.Getenv("WINPOD_BINARY"); b != "" {
		return b
	}
	// CI builds winpod.exe in the repository root, which is also the test
	// working directory.
	if _, err := os.Stat("winpod.exe"); err == nil {
		abs, err := filepath.Abs("winpod.exe")
		if err != nil {
			t.Fatalf("cannot resolve winpod.exe: %v", err)
		}
		return abs
	}
	t.Skip("winpod.exe not found; set WINPOD_BINARY to the built binary")
	return ""
}

func e2eTaskName(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatalf("cannot determine current user: %v", err)
	}
	return taskName(u.Username)
}

// winpodTree returns the launcher pid and the supervised child pid (the
// winpod.exe whose parent is the other winpod.exe). Zero values when the
// tree is not up (yet).
func winpodTree() (launcher, child int) {
	procs, err := platformProcessList()
	if err != nil {
		return 0, 0
	}
	var winpods []int
	for _, p := range procs {
		if strings.EqualFold(p.Name, "winpod.exe") {
			winpods = append(winpods, p.PID)
		}
	}
	isWinpod := map[int]bool{}
	for _, pid := range winpods {
		isWinpod[pid] = true
	}
	for _, p := range procs {
		if strings.EqualFold(p.Name, "winpod.exe") && isWinpod[p.PPID] {
			return p.PPID, p.PID
		}
	}
	return 0, 0
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func runAndLog(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	t.Logf("%s %v -> err=%v\n%s", name, args, err, out)
	return string(out), err
}

func TestAutostartEndToEnd(t *testing.T) {
	if os.Getenv("WINPOD_AUTOSTART_E2E") != "1" {
		t.Skip("WINPOD_AUTOSTART_E2E not set; needs a real Windows session and registers a scheduled task")
	}
	binary := autostartE2EBinary(t)
	name := e2eTaskName(t)
	installTarget, err := installPath()
	if err != nil {
		t.Fatalf("installPath: %v", err)
	}

	// Whatever happens, leave no task and no processes behind.
	t.Cleanup(func() {
		exec.Command("schtasks", "/end", "/tn", name).Run()
		exec.Command("schtasks", "/delete", "/tn", name, "/f").Run()
		procs, _ := platformProcessList()
		for _, p := range procs {
			if strings.EqualFold(p.Name, "winpod.exe") {
				exec.Command("taskkill", "/f", "/pid", strconv.Itoa(p.PID)).Run()
			}
		}
		os.Remove(installTarget)
	})

	// Phase A: install registers the task (which also proves schtasks
	// accepts the generated UTF-16 XML), copies the binary and starts it.
	out, err := runAndLog(t, binary, "install")
	if err != nil {
		t.Fatalf("install failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(installTarget); err != nil {
		t.Fatalf("installed binary missing at %s: %v", installTarget, err)
	}
	if _, err := runAndLog(t, "schtasks", "/query", "/tn", name); err != nil {
		t.Fatalf("task %q not registered after install", name)
	}

	// Phase B: the launcher+child tree comes up, and a force-killed child
	// is respawned while the launcher survives untouched.
	var launcher, child int
	waitFor(t, "launcher+child process tree", 90*time.Second, func() bool {
		launcher, child = winpodTree()
		return launcher != 0 && child != 0
	})
	t.Logf("tree up: launcher=%d child=%d", launcher, child)
	treeUpAt := time.Now()

	// The supervised child must have brought its tray infrastructure up:
	// the hidden message window of class WinPodTrayHost exists even though
	// nothing shows on screen for it.
	// The window lookup only works if the test process and the scheduled
	// task share a window station - runners may isolate them. Diagnose
	// instead of guessing when the assertion fails.
	if !trayHostWindowExists() {
		probeTrayWin32Steps(t)
		if chwnd, cvis := winpodConsoleWindow(); cvis {
			t.Logf("probe: child console window IS visible to test (hwnd=0x%x) - same desktop", chwnd)
		} else {
			t.Logf("probe: child console window NOT visible to test (hwnd=0x%x) - likely separate window station/desktop", chwnd)
		}
		// Same binary, same session, no scheduler: if a directly spawned
		// child shows the tray host, the failure lives in the scheduled-task
		// launch context; if not, it is the binary on this architecture.
		// Captured output reveals panics the console path would hide.
		var out bytes.Buffer
		cmd := exec.Command(installTarget, "--supervised")
		cmd.Stdout = &out
		cmd.Stderr = &out
		cmd.Env = append(os.Environ(), "TS_MODE=tailnet",
			"WINPOD_STATE_DIR="+filepath.Join(os.TempDir(), "winpod-tray-probe"))
		if err := cmd.Start(); err != nil {
			t.Logf("probe: direct spawn failed: %v", err)
		} else {
			// Kill-vs-exit ambiguity: TerminateProcess uses exit code 1,
			// same as log.Fatalf. Poll output growth to tell a live
			// blocked child from a dead one.
			deadline := time.Now().Add(90 * time.Second)
			lastLen := 0
			for time.Now().Before(deadline) && !trayHostWindowExists() {
				time.Sleep(2 * time.Second)
				if n := out.Len(); n != lastLen {
					t.Logf("probe: child output grew to %d bytes", n)
					lastLen = n
				}
			}
			t.Logf("probe: direct-spawned child tray host exists=%v", trayHostWindowExists())
			kerr := cmd.Process.Kill()
			werr := cmd.Wait()
			t.Logf("probe: child killErr=%v wait=%v (killedByUs=%v)", kerr, werr, kerr == nil)
			s := out.String()
			if len(s) > 2000 {
				s = s[:2000]
			}
			t.Logf("probe: direct-spawned child output: %s", s)
		}
		testSess := processSessionID(uint32(os.Getpid()))
		childSess := processSessionID(uint32(child))
		tops := countTopLevelWindows()
		alive := false
		if procs, err := platformProcessList(); err == nil {
			for _, p := range procs {
				if p.PID == child {
					alive = true
				}
			}
		}
		t.Logf("tray host missing: testSession=%d childSession=%d topLevelWindowsVisibleToTest=%d childAlive=%v",
			testSess, childSess, tops, alive)
		waitFor(t, "tray host window", 30*time.Second, func() bool {
			return trayHostWindowExists()
		})
	}
	// On a fresh CI runner no client has ever paired, which is the
	// never-paired attention state: the console must stay visible so the
	// first pairing can happen at all. The check only discriminates past
	// the startup grace - inside it the console is visible regardless - so
	// wait out the grace first. The grace starts when the tray does, which
	// is within moments of the tree coming up.
	if remaining := trayStartupGrace + 3*time.Second - time.Since(treeUpAt); remaining > 0 {
		time.Sleep(remaining)
	}
	console, consoleVisible := winpodConsoleWindow()
	if !consoleVisible || console == 0 {
		t.Error("never-paired supervised console must stay visible (attention rule)")
	}

	if _, err := runAndLog(t, "taskkill", "/f", "/pid", strconv.Itoa(child)); err != nil {
		t.Fatalf("taskkill child: %v", err)
	}
	waitFor(t, "respawned child under the same launcher", 60*time.Second, func() bool {
		l, c := winpodTree()
		return l == launcher && c != 0 && c != child
	})
	t.Logf("child respawned under same launcher %d", launcher)

	// Phase C: uninstall invoked from the installed copy cannot delete its
	// own running image and must say so instead of failing mysteriously.
	out, err = runAndLog(t, installTarget, "uninstall")
	if err != nil {
		t.Fatalf("self-uninstall failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "cannot delete itself") {
		t.Errorf("self-uninstall must explain the running image cannot delete itself, got:\n%s", out)
	}
	if _, err := runAndLog(t, "schtasks", "/query", "/tn", name); err == nil {
		t.Errorf("task %q still present after uninstall", name)
	}

	// Phase D: uninstall from an external copy finishes the cleanup.
	out, err = runAndLog(t, binary, "uninstall")
	if err != nil {
		t.Fatalf("uninstall failed: %v\n%s", err, out)
	}
	waitFor(t, "installed binary removal", 15*time.Second, func() bool {
		_, err := os.Stat(installTarget)
		return os.IsNotExist(err)
	})
	waitFor(t, "all winpod processes to exit", 30*time.Second, func() bool {
		l, c := winpodTree()
		return l == 0 && c == 0
	})
}

var procFindWindowExW = user32.NewProc("FindWindowExW")

// trayHostWindowExists looks up the tray's host window directly: an
// invisible top-level window (a regular top-level rather than message-only
// window so the TaskbarCreated broadcast reaches it).
func trayHostWindowExists() bool {
	r, _, _ := procFindWindowExW.Call(
		0, 0,
		uintptr(unsafe.Pointer(utf16Ptr("WinPodTrayHost"))), 0)
	return r != 0
}

// winpodConsoleWindow finds the agent console by its title and reports its
// visibility.
func winpodConsoleWindow() (hwnd uintptr, visible bool) {
	cb := syscall.NewCallback(func(h uintptr, lParam uintptr) uintptr {
		if windowText(h) == consoleWindowTitle {
			hwnd = h
			return 0
		}
		return 1
	})
	procEnumWindows.Call(cb, 0)
	if hwnd == 0 {
		return 0, false
	}
	r, _, _ := procIsWindowVisible.Call(hwnd)
	return hwnd, r != 0
}

// windowText reads a window title.
func windowText(hwnd uintptr) string {
	var buf [256]uint16
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:int(n)])
}

var procProcessIdToSessionId = kernel32.NewProc("ProcessIdToSessionId")

// processSessionID reports which Windows session a process runs in.
func processSessionID(pid uint32) uint32 {
	var sess uint32
	r, _, _ := procProcessIdToSessionId.Call(uintptr(pid), uintptr(unsafe.Pointer(&sess)))
	if r == 0 {
		return 999999
	}
	return sess
}

// countTopLevelWindows counts what this process can see - a rough measure of
// sharing a desktop with the rest of the world.
func countTopLevelWindows() int {
	n := 0
	cb := syscall.NewCallback(func(hwnd uintptr, lParam uintptr) uintptr {
		n++
		return 1
	})
	procEnumWindows.Call(cb, 0)
	return n
}

var (
	procGetLastErr    = kernel32.NewProc("GetLastError")
	procDestroyWindow = user32.NewProc("DestroyWindow")
)

func lastErr() uintptr {
	r, _, _ := procGetLastErr.Call()
	return r
}

// probeTrayWin32Steps replays the tray startup sequence in the test process
// and logs which step fails. Purely diagnostic: never fails the test.
func probeTrayWin32Steps(t *testing.T) {
	t.Helper()

	header := bitmapInfoHeader{
		size:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		width:       32,
		height:      -32,
		planes:      1,
		bitCount:    32,
		compression: 0,
	}
	var bits unsafe.Pointer
	hdc, _, _ := procGetDC.Call(0)
	t.Logf("probe: GetDC(NULL)=0x%x err=%d", hdc, lastErr())
	colorBmp, _, _ := procCreateDIBSection.Call(hdc,
		uintptr(unsafe.Pointer(&header)), 0,
		uintptr(unsafe.Pointer(&bits)), 0, 0)
	t.Logf("probe: CreateDIBSection=0x%x bits=%v err=%d", colorBmp, bits != nil, lastErr())
	if hdc != 0 {
		procReleaseDC.Call(0, hdc)
	}
	if colorBmp != 0 {
		maskBmp, _, _ := procCreateBitmap.Call(32, 32, 1, 1, 0)
		t.Logf("probe: CreateBitmap=0x%x err=%d", maskBmp, lastErr())
		if maskBmp != 0 {
			ii := iconInfo{icon: 1, mask: maskBmp, color: colorBmp}
			hicon, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
			t.Logf("probe: CreateIconIndirect=0x%x err=%d", hicon, lastErr())
			if hicon != 0 {
				procDestroyIcon.Call(hicon)
			}
			procDeleteObject.Call(maskBmp)
		}
		procDeleteObject.Call(colorBmp)
	}

	className := utf16Ptr("WinPodTrayProbe")
	wcb := syscall.NewCallback(func(hwnd, msg, wp, lp uintptr) uintptr {
		r, _, _ := procDefWindowProcW.Call(hwnd, msg, wp, lp)
		return r
	})
	hinst, _, _ := procGetModuleHandleW.Call(0)
	wcx := wndClassEx{
		size:      uint32(unsafe.Sizeof(wndClassEx{})),
		wndProc:   wcb,
		instance:  hinst,
		className: className,
	}
	rc, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcx)))
	t.Logf("probe: RegisterClassEx=0x%x err=%d", rc, lastErr())
	if rc != 0 {
		hwnd, _, _ := procCreateWindowExW.Call(0,
			uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(className)),
			0, 0, 0, 0, 0,
			0, 0, hinst, 0)
		t.Logf("probe: CreateWindowEx(top-level)=0x%x err=%d", hwnd, lastErr())
		if hwnd != 0 {
			procDestroyWindow.Call(hwnd)
		}
	}
}
