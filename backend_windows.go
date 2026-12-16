//go:build windows

package main

// The Windows desktop backend, pure Go over Win32 syscalls (no cgo, so the
// exe cross-compiles from anywhere). Coordinates are primary-display pixels;
// the process is made DPI-aware at startup so they match the screenshot.

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

const platformOSName = "windows"

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	ntdll    = syscall.NewLazyDLL("ntdll.dll")
	shcore   = syscall.NewLazyDLL("shcore.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
	psapi    = syscall.NewLazyDLL("psapi.dll")

	procGetForegroundWindow    = user32.NewProc("GetForegroundWindow")
	procGetWindowTextW         = user32.NewProc("GetWindowTextW")
	procGetClassNameW          = user32.NewProc("GetClassNameW")
	procGetWindowThreadPID     = user32.NewProc("GetWindowThreadProcessId")
	procGetWindowRect          = user32.NewProc("GetWindowRect")
	procGetAncestor            = user32.NewProc("GetAncestor")
	procEnumWindows            = user32.NewProc("EnumWindows")
	procIsWindowVisible        = user32.NewProc("IsWindowVisible")
	procIsIconic               = user32.NewProc("IsIconic")
	procSetWindowDisplayAff    = user32.NewProc("SetWindowDisplayAffinity")
	procGetWindowDisplayAff    = user32.NewProc("GetWindowDisplayAffinity")
	procGetSystemMetrics       = user32.NewProc("GetSystemMetrics")
	procGetCursorPos           = user32.NewProc("GetCursorPos")
	procSetCursorPos           = user32.NewProc("SetCursorPos")
	procSendInput              = user32.NewProc("SendInput")
	procGetDC                  = user32.NewProc("GetDC")
	procReleaseDC              = user32.NewProc("ReleaseDC")
	procOpenInputDesktop       = user32.NewProc("OpenInputDesktop")
	procCloseDesktop           = user32.NewProc("CloseDesktop")
	procGetUserObjectInfoW     = user32.NewProc("GetUserObjectInformationW")
	procSetProcessDpiAwareCtx  = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware     = user32.NewProc("SetProcessDPIAware")
	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procStretchBlt             = gdi32.NewProc("StretchBlt")
	procSetStretchBltMode      = gdi32.NewProc("SetStretchBltMode")
	procCreateDIBSection       = gdi32.NewProc("CreateDIBSection")
	procGdiFlush               = gdi32.NewProc("GdiFlush")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
	procOpenProcess            = kernel32.NewProc("OpenProcess")
	procCloseHandle            = kernel32.NewProc("CloseHandle")
	procQueryFullProcessImage  = kernel32.NewProc("QueryFullProcessImageNameW")
	procSetConsoleTitleW       = kernel32.NewProc("SetConsoleTitleW")
	procGetConsoleWindow       = kernel32.NewProc("GetConsoleWindow")
	procGetStdHandle           = kernel32.NewProc("GetStdHandle")
	procGetCurrentThreadID     = kernel32.NewProc("GetCurrentThreadId")
	procGetConsoleScreenBuf    = kernel32.NewProc("GetConsoleScreenBufferInfo")
	procFillConsoleChar        = kernel32.NewProc("FillConsoleOutputCharacterW")
	procFillConsoleAttr        = kernel32.NewProc("FillConsoleOutputAttribute")
	procSetConsoleCursorPos    = kernel32.NewProc("SetConsoleCursorPosition")
	procShellExecuteW          = shell32.NewProc("ShellExecuteW")
	procRtlGetVersion          = ntdll.NewProc("RtlGetVersion")
	procIsZoomed               = user32.NewProc("IsZoomed")
	procIsWindow               = user32.NewProc("IsWindow")
	procShowWindowAsync        = user32.NewProc("ShowWindowAsync")
	procSetWindowPos           = user32.NewProc("SetWindowPos")
	procPostMessageW           = user32.NewProc("PostMessageW")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procAttachThreadInput      = user32.NewProc("AttachThreadInput")
	procPeekMessageW           = user32.NewProc("PeekMessageW")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procGetDIBits              = gdi32.NewProc("GetDIBits")
	procTerminateProcess       = kernel32.NewProc("TerminateProcess")
	procGetExitCodeProcess     = kernel32.NewProc("GetExitCodeProcess")
	procGetForegroundWindow    = user32.NewProc("GetForegroundWindow")
	procGetWindowTextW         = user32.NewProc("GetWindowTextW")
	procGetClassNameW          = user32.NewProc("GetClassNameW")
	procGetWindowThreadPID     = user32.NewProc("GetWindowThreadProcessId")
	procGetWindowRect          = user32.NewProc("GetWindowRect")
	procGetAncestor            = user32.NewProc("GetAncestor")
	procEnumWindows            = user32.NewProc("EnumWindows")
	procIsWindowVisible        = user32.NewProc("IsWindowVisible")
	procIsIconic               = user32.NewProc("IsIconic")
	procSetWindowDisplayAff    = user32.NewProc("SetWindowDisplayAffinity")
	procGetWindowDisplayAff    = user32.NewProc("GetWindowDisplayAffinity")
	procGetSystemMetrics       = user32.NewProc("GetSystemMetrics")
	procGetCursorPos           = user32.NewProc("GetCursorPos")
	procSetCursorPos           = user32.NewProc("SetCursorPos")
	procSendInput              = user32.NewProc("SendInput")
	procGetDC                  = user32.NewProc("GetDC")
	procReleaseDC              = user32.NewProc("ReleaseDC")
	procOpenInputDesktop       = user32.NewProc("OpenInputDesktop")
	procCloseDesktop           = user32.NewProc("CloseDesktop")
	procGetUserObjectInfoW     = user32.NewProc("GetUserObjectInformationW")
	procSetProcessDpiAwareCtx  = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware     = user32.NewProc("SetProcessDPIAware")
	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procStretchBlt             = gdi32.NewProc("StretchBlt")
	procSetStretchBltMode      = gdi32.NewProc("SetStretchBltMode")
	procCreateDIBSection       = gdi32.NewProc("CreateDIBSection")
	procGdiFlush               = gdi32.NewProc("GdiFlush")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
	procOpenProcess            = kernel32.NewProc("OpenProcess")
	procCloseHandle            = kernel32.NewProc("CloseHandle")
	procQueryFullProcessImage  = kernel32.NewProc("QueryFullProcessImageNameW")
	procSetConsoleTitleW       = kernel32.NewProc("SetConsoleTitleW")
	procGetConsoleWindow       = kernel32.NewProc("GetConsoleWindow")
	procGetStdHandle           = kernel32.NewProc("GetStdHandle")
	procGetConsoleScreenBuf    = kernel32.NewProc("GetConsoleScreenBufferInfo")
	procFillConsoleChar        = kernel32.NewProc("FillConsoleOutputCharacterW")
	procFillConsoleAttr        = kernel32.NewProc("FillConsoleOutputAttribute")
	procSetConsoleCursorPos    = kernel32.NewProc("SetConsoleCursorPosition")
	procShellExecuteW          = shell32.NewProc("ShellExecuteW")
	procRtlGetVersion          = ntdll.NewProc("RtlGetVersion")

	procOpenClipboard            = user32.NewProc("OpenClipboard")
	procCloseClipboard           = user32.NewProc("CloseClipboard")
	procEmptyClipboard           = user32.NewProc("EmptyClipboard")
	procGetClipboardData         = user32.NewProc("GetClipboardData")
	procSetClipboardData         = user32.NewProc("SetClipboardData")
	procIsClipboardFormatAvail   = user32.NewProc("IsClipboardFormatAvailable")
	procEnumClipboardFormats     = user32.NewProc("EnumClipboardFormats")
	procGetClipboardFormatNameW  = user32.NewProc("GetClipboardFormatNameW")
	procGetClipboardSequenceNum  = user32.NewProc("GetClipboardSequenceNumber")
	procGlobalAlloc              = kernel32.NewProc("GlobalAlloc")
	procGlobalFree               = kernel32.NewProc("GlobalFree")
	procGlobalLock               = kernel32.NewProc("GlobalLock")
	procGlobalUnlock             = kernel32.NewProc("GlobalUnlock")
	procGlobalSize               = kernel32.NewProc("GlobalSize")
	procGetTickCount64           = kernel32.NewProc("GetTickCount64")
	procGlobalMemoryStatusEx     = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetLogicalDrives         = kernel32.NewProc("GetLogicalDrives")
	procGetDriveTypeW            = kernel32.NewProc("GetDriveTypeW")
	procGetDiskFreeSpaceExW      = kernel32.NewProc("GetDiskFreeSpaceExW")
	procEnumDisplayMonitors      = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW          = user32.NewProc("GetMonitorInfoW")
	procGetDpiForMonitor         = shcore.NewProc("GetDpiForMonitor")
	procRegGetValueW             = advapi32.NewProc("RegGetValueW")
	procCreateToolhelp32Snapshot = kernel32.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstW          = kernel32.NewProc("Process32FirstW")
	procProcess32NextW           = kernel32.NewProc("Process32NextW")
	procGetProcessMemoryInfo     = psapi.NewProc("GetProcessMemoryInfo")
)

func init() {
	// Per-monitor-v2 DPI awareness: without it Windows virtualizes
	// coordinates and the screenshot would not match click pixels on a
	// scaled display. -4 is DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2.
	if r, _, _ := procSetProcessDpiAwareCtx.Call(^uintptr(3)); r == 0 {
		_, _, _ = procSetProcessDPIAware.Call()
	}
}

func platformSetConsoleTitle(title string) {
	p, err := syscall.UTF16PtrFromString(title)
	if err == nil {
		_, _, _ = procSetConsoleTitleW.Call(uintptr(unsafe.Pointer(p)))
	}
}

// consoleScreenBufferInfo mirrors CONSOLE_SCREEN_BUFFER_INFO: two COORDs,
// the attributes word, the SMALL_RECT window, and the maximum size COORD.
type consoleScreenBufferInfo struct {
	SizeX, SizeY     int16
	CursorX, CursorY int16
	Attributes       uint16
	WindowLeft       int16
	WindowTop        int16
	WindowRight      int16
	WindowBottom     int16
	MaxX, MaxY       int16
}

// platformClearConsole wipes the entire console scrollback buffer, not just
// the visible viewport, and homes the cursor. This is what cls does, and it
// is the only way to make a printed pairing code unreachable by scrolling.
// Returns false when stdout is not a console (redirected, or the host does
// not support buffer operations) so the caller can stay in the conservative
// state instead of trusting a screen that still shows the code.
func platformClearConsole() bool {
	const stdOutputHandle = ^uintptr(10) // (DWORD)-11
	h, _, _ := procGetStdHandle.Call(stdOutputHandle)
	if h == 0 || h == ^uintptr(0) {
		return false
	}
	var info consoleScreenBufferInfo
	if r, _, _ := procGetConsoleScreenBuf.Call(h, uintptr(unsafe.Pointer(&info))); r == 0 {
		return false
	}
	count := uint32(int32(info.SizeX) * int32(info.SizeY))
	if count == 0 {
		return false
	}
	var written uint32
	// coord {0,0} as a single uintptr: X in the low word, Y in the high word.
	home := uintptr(0)
	if r, _, _ := procFillConsoleChar.Call(h, uintptr(' '), uintptr(count), home, uintptr(unsafe.Pointer(&written))); r == 0 {
		return false
	}
	if r, _, _ := procFillConsoleAttr.Call(h, uintptr(info.Attributes), uintptr(count), home, uintptr(unsafe.Pointer(&written))); r == 0 {
		return false
	}
	r, _, _ := procSetConsoleCursorPos.Call(h, home)
	return r != 0
}

// wdaExcludeFromCapture is WDA_EXCLUDEFROMCAPTURE: the window stays fully
// visible locally but is rendered black (or omitted) in screen capture,
// including the GDI BitBlt pc_screenshot uses. It needs Windows 10 version
// 2004 or later; older builds reject the value.
const wdaExcludeFromCapture = 0x11

func windowClassName(hwnd uintptr) string {
	var buf [64]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 || int(n) > len(buf) {
		return ""
	}
	return syscall.UTF16ToString(buf[:int(n)])
}

// platformConsoleWindowState resolves the visible top-level window that owns
// this console. With the classic console host it is the console window itself.
// With ConPTY it is normally the hosting terminal window; the pseudo window in
// between is invisible and must not be used for visibility decisions. Owner
// traversal is optional for terminal hosts, so a pseudo-console whose owner
// cannot be resolved is reported as unresolved and the desktop guard fails
// closed instead of guessing from window titles.
func platformConsoleWindowState() consoleWindowState {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return consoleWindowState{}
	}
	const gaRootOwner = 3
	owner, _, _ := procGetAncestor.Call(hwnd, gaRootOwner)
	if owner == 0 {
		owner = hwnd
	}
	visibility := func(target uintptr) (bool, bool) {
		visible, _, _ := procIsWindowVisible.Call(target)
		minimized, _, _ := procIsIconic.Call(target)
		return visible != 0, minimized != 0
	}
	class := windowClassName(hwnd)
	if canExcludeConsoleWindowClass(class) {
		visible, minimized := visibility(hwnd)
		return consoleWindowState{Owner: hwnd, Visible: visible, Minimized: minimized}
	}
	if class == "PseudoConsoleWindow" && owner != hwnd {
		if visible, minimized := visibility(owner); visible {
			return consoleWindowState{Owner: owner, Visible: true, Minimized: minimized}
		}
	}
	return consoleWindowState{Owner: hwnd, UnresolvedHost: true}
}

// platformExcludeConsoleFromCapture marks the console window - which can
// show the pairing code - as excluded from screen capture, and reports
// whether the exclusion is in effect (verified by reading the affinity
// back, so a silent no-op is not mistaken for protection). A visible
// background console would otherwise be captured by BitBlt and could leak
// the pairing code to a pc:read client. On failure the caller warns the
// owner and checkDesktopGuard refuses captures while the code is visible.
func platformExcludeConsoleFromCapture() bool {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return false
	}
	if !canExcludeConsoleWindowClass(windowClassName(hwnd)) {
		return false
	}
	if r, _, _ := procSetWindowDisplayAff.Call(hwnd, wdaExcludeFromCapture); r == 0 {
		return false
	}
	var affinity uint32
	r, _, _ := procGetWindowDisplayAff.Call(hwnd, uintptr(unsafe.Pointer(&affinity)))
	return r != 0 && affinity == wdaExcludeFromCapture
}

type point struct{ X, Y int32 }
type rect struct{ Left, Top, Right, Bottom int32 }

func screenSize() (int, int) {
	w, _, _ := procGetSystemMetrics.Call(0) // SM_CXSCREEN
	h, _, _ := procGetSystemMetrics.Call(1) // SM_CYSCREEN
	return int(w), int(h)
}

func processName(pid int, cache map[int]string) string {
	if pid <= 0 {
		return ""
	}
	if cache != nil {
		if name, ok := cache[pid]; ok {
			return name
		}
	}
	name := ""
	// PROCESS_QUERY_LIMITED_INFORMATION
	h, _, _ := procOpenProcess.Call(0x1000, 0, uintptr(pid))
	if h != 0 {
		buf := make([]uint16, 1024)
		size := uint32(len(buf))
		r, _, _ := procQueryFullProcessImage.Call(h, 0,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
		if r != 0 && size > 0 {
			name = filepath.Base(syscall.UTF16ToString(buf[:size]))
		}
		_, _, _ = procCloseHandle.Call(h)
	}
	if cache != nil {
		cache[pid] = name
	}
	return name
}

func windowInfoFor(hwnd uintptr, cache map[int]string) windowInfo {
	buf := make([]uint16, 512)
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	title := ""
	if n > 0 {
		title = syscall.UTF16ToString(buf[:n])
	}
	var pid uint32
	_, _, _ = procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	var rc rect
	_, _, _ = procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	iconic, _, _ := procIsIconic.Call(hwnd)
	zoomed, _, _ := procIsZoomed.Call(hwnd)
	return windowInfo{
		Handle:    formatWindowHandle(hwnd),
		Title:     title,
		Process:   processName(int(pid), cache),
		PID:       int(pid),
		Bounds:    [4]int{int(rc.Left), int(rc.Top), int(rc.Right), int(rc.Bottom)},
		Minimized: iconic != 0,
		Maximized: zoomed != 0,
		HWND:      hwnd,
	}
}

func foregroundWindow(cache map[int]string) *windowInfo {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return nil
	}
	w := windowInfoFor(hwnd, cache)
	w.Foreground = true
	return &w
}

// isLocked reports whether the input desktop is not the user's Default
// desktop (lock screen, sign-in, UAC secure desktop). WinPod cannot drive
// any of those, and must not try.
func isLocked() bool {
	// DESKTOP_SWITCHDESKTOP
	h, _, _ := procOpenInputDesktop.Call(0, 0, 0x0100)
	if h == 0 {
		return true
	}
	defer procCloseDesktop.Call(h)
	buf := make([]uint16, 256)
	var needed uint32
	// UOI_NAME = 2
	r, _, _ := procGetUserObjectInfoW.Call(h, 2,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2),
		uintptr(unsafe.Pointer(&needed)))
	if r == 0 {
		return true
	}
	return !strings.EqualFold(syscall.UTF16ToString(buf), "Default")
}

// windowsVersionParts reads the real kernel version via RtlGetVersion —
// GetVersionEx lies to unmanifested binaries. Returns the marketing name,
// version triplet and build number separately so both pc_status (a string)
// and pc_system_info (structured fields) can use it.
func windowsVersionParts() (name string, major, minor, build uint32) {
	// OSVERSIONINFOEXW: size, major, minor, build, platform, csd[128], ...
	var info [284]byte
	*(*uint32)(unsafe.Pointer(&info[0])) = 284
	r, _, _ := procRtlGetVersion.Call(uintptr(unsafe.Pointer(&info[0])))
	name = "Windows"
	if r != 0 {
		return name, 0, 0, 0
	}
	major = *(*uint32)(unsafe.Pointer(&info[4]))
	minor = *(*uint32)(unsafe.Pointer(&info[8]))
	build = *(*uint32)(unsafe.Pointer(&info[12]))
	if major == 10 && build >= 22000 {
		name = "Windows 11"
	} else if major == 10 {
		name = "Windows 10"
	}
	return name, major, minor, build
}

func windowsVersion() string {
	name, major, minor, build := windowsVersionParts()
	return fmt.Sprintf("%s %d.%d.%d", name, major, minor, build)
}

func platformStatus() pcInfo {
	host, _ := os.Hostname()
	w, h := screenSize()
	var cur point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&cur)))
	return pcInfo{
		Hostname:   host,
		OSVersion:  windowsVersion(),
		ScreenW:    w,
		ScreenH:    h,
		Locked:     isLocked(),
		CursorX:    int(cur.X),
		CursorY:    int(cur.Y),
		Foreground: foregroundWindow(nil),
	}
}

var (
	enumMu      sync.Mutex
	enumWindows []windowInfo
	enumCache   map[int]string
	enumFG      uintptr
)

var enumCallback = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	if vis == 0 {
		return 1
	}
	w := windowInfoFor(hwnd, enumCache)
	if strings.TrimSpace(w.Title) == "" {
		return 1
	}
	w.Foreground = hwnd == enumFG
	enumWindows = append(enumWindows, w)
	return 1
})

func platformListWindows() []windowInfo {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumWindows = nil
	enumCache = make(map[int]string)
	enumFG, _, _ = procGetForegroundWindow.Call()
	_, _, _ = procEnumWindows.Call(enumCallback, 0)
	out := enumWindows
	enumWindows = nil
	enumCache = nil
	return out
}

// ---- window manipulation ----------------------------------------------------

const (
	swMaximize        = 3
	swMinimize        = 6
	swRestore         = 9
	wmClose           = 0x0010
	swpNoSize         = 0x0001
	swpNoMove         = 0x0002
	swpNoZOrder       = 0x0004
	swpNoActivate     = 0x0010
	swpAsyncWindowPos = 0x4000
	processTerminate  = 0x0001
	processQueryInfo  = 0x1000
	stillActive       = 259
)

func platformWindowOperationsSupported() bool { return true }

func platformConsoleWindowHandles() []uintptr {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return nil
	}
	handles := []uintptr{hwnd}
	// Under Windows Terminal/ConPTY, GetConsoleWindow is a hidden message
	// window rather than the visible terminal window. Since Windows Terminal
	// 1.14 that pseudo-window is parented to the hosting terminal, so the
	// root ancestors identify the visible window whose close would also kill
	// WinPod. In classic conhost these ancestor calls simply return hwnd.
	const (
		gaRoot      = 2
		gaRootOwner = 3
	)
	for _, kind := range []uintptr{gaRoot, gaRootOwner} {
		ancestor, _, _ := procGetAncestor.Call(hwnd, kind)
		if ancestor == 0 {
			continue
		}
		duplicate := false
		for _, existing := range handles {
			if existing == ancestor {
				duplicate = true
				break
			}
		}
		if !duplicate {
			handles = append(handles, ancestor)
		}
	}
	return handles
}

func platformWindowIsOpen(hwnd uintptr) bool {
	r, _, _ := procIsWindow.Call(hwnd)
	return r != 0
}

func windowGoneError() error {
	return notSent("window_not_found", "the target window no longer exists; call pc_list_windows for a fresh handle")
}

func win32Errno(err error) syscall.Errno {
	if e, ok := err.(syscall.Errno); ok {
		return e
	}
	return 0
}

func windowCallError(operation string, errno error) error {
	switch win32Errno(errno) {
	case 5: // ERROR_ACCESS_DENIED
		return notSent("permission_denied",
			"Windows denied access while trying to %s; the application may be elevated or owned by another session", operation)
	case 6, 1400: // ERROR_INVALID_HANDLE, ERROR_INVALID_WINDOW_HANDLE
		return windowGoneError()
	}
	return notSent("window_action_failed", "Windows could not %s: %v", operation, errno)
}

func platformWindowMaximize(hwnd uintptr) error {
	if !platformWindowIsOpen(hwnd) {
		return windowGoneError()
	}
	r, _, errno := procShowWindowAsync.Call(hwnd, swMaximize)
	if r == 0 {
		return windowCallError("start maximizing the window", errno)
	}
	return nil
}

func platformWindowMinimize(hwnd uintptr) error {
	if !platformWindowIsOpen(hwnd) {
		return windowGoneError()
	}
	r, _, errno := procShowWindowAsync.Call(hwnd, swMinimize)
	if r == 0 {
		return windowCallError("start minimizing the window", errno)
	}
	return nil
}

func setForegroundWindowOnce(hwnd uintptr) bool {
	r, _, _ := procSetForegroundWindow.Call(hwnd)
	return r != 0
}

// setForegroundWithAttachedInput is the documented input-queue sharing
// fallback used by desktop automation when a background process does not
// currently have foreground rights. The attachment is deliberately very
// short-lived. runtime.LockOSThread is required because the Win32 calls use
// thread IDs: without it a goroutine migration could detach the wrong input
// queue or leave the original one attached.
func setForegroundWithAttachedInput(hwnd uintptr) bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// AttachThreadInput fails unless both threads already have a message
	// queue, and these calls run on arbitrary non-GUI goroutine threads.
	// PeekMessage is one of the few functions guaranteed to create the
	// calling thread's queue; the query calls below cannot be relied on
	// for that. PM_NOREMOVE is 0, so nothing is consumed.
	var msg [64]byte // scratch MSG buffer, deliberately oversized and never read
	_, _, _ = procPeekMessageW.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0, 0)

	foreground, _, _ := procGetForegroundWindow.Call()
	if foreground == 0 {
		return false
	}
	if foreground == hwnd {
		return true
	}
	foregroundThread, _, _ := procGetWindowThreadPID.Call(foreground, 0)
	currentThread, _, _ := procGetCurrentThreadID.Call()
	if foregroundThread == 0 || currentThread == 0 || foregroundThread == currentThread {
		return false
	}
	attached, _, _ := procAttachThreadInput.Call(currentThread, foregroundThread, 1)
	if attached == 0 {
		return false
	}
	ok := setForegroundWindowOnce(hwnd)
	if detached, _, _ := procAttachThreadInput.Call(currentThread, foregroundThread, 0); detached == 0 {
		// Detach rarely fails, but leaving the queues attached would share
		// keyboard and focus state beyond this call, so retry once before
		// giving up.
		time.Sleep(15 * time.Millisecond)
		if detached, _, _ := procAttachThreadInput.Call(currentThread, foregroundThread, 0); detached == 0 {
			log.Printf("winpod: could not detach input queue from foreground thread %d; input state may remain shared", foregroundThread)
		}
	}
	return ok
}

// waitForWindowRestored polls until a posted SW_RESTORE has been processed
// by the target thread, or the timeout elapses. ShowWindowAsync only queues
// the request, so acting on the window immediately can race a busy or
// slowly responding application.
func waitForWindowRestored(hwnd uintptr, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		iconic, _, _ := procIsIconic.Call(hwnd)
		zoomed, _, _ := procIsZoomed.Call(hwnd)
		if iconic == 0 && zoomed == 0 {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func platformWindowFocus(hwnd uintptr) error {
	if !platformWindowIsOpen(hwnd) {
		return windowGoneError()
	}
	restored := false
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		r, _, errno := procShowWindowAsync.Call(hwnd, swRestore)
		if r == 0 {
			return windowCallError("restore the window before focusing it", errno)
		}
		restored = true
	}
	// ShowWindowAsync only posts SW_RESTORE to the target thread, so a busy
	// UI thread can process the unminimize long after the call returns, and
	// activating a still-minimized window is unreliable. Activation can
	// also complete asynchronously or race the user or another application.
	// Retry over a short bounded window: attempt activation only once the
	// restore has been processed, and treat any observed foreground change
	// as success whichever call caused it.
	deadline := time.Now().Add(800 * time.Millisecond)
	for {
		if foreground, _, _ := procGetForegroundWindow.Call(); foreground == hwnd {
			return nil
		}
		if iconic, _, _ := procIsIconic.Call(hwnd); iconic == 0 {
			if setForegroundWindowOnce(hwnd) || setForegroundWithAttachedInput(hwnd) {
				return nil
			}
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	be := notSent("focus_denied",
		"Windows refused to bring the window to the foreground; an active menu, foreground-lock protection, or an elevated/protected application may be preventing activation")
	if restored {
		be.Outcome = outcomeUnknown
		be.Msg += "; the window may already have been restored from its minimized state"
	}
	return be
}

// platformWindowSetBounds restores minimized/maximized windows first: Windows
// ignores normal-position writes while those states are active. It uses
// SetWindowPos rather than mouse dragging, so one call changes the frame
// without activating it or changing z-order.
func platformWindowSetBounds(hwnd uintptr, x, y, width, height int, setPosition, setSize bool) error {
	if !platformWindowIsOpen(hwnd) {
		return windowGoneError()
	}
	iconic, _, _ := procIsIconic.Call(hwnd)
	zoomed, _, _ := procIsZoomed.Call(hwnd)
	restored := iconic != 0 || zoomed != 0
	if restored {
		r, _, errno := procShowWindowAsync.Call(hwnd, swRestore)
		if r == 0 {
			return windowCallError("restore the window before moving or resizing it", errno)
		}
		// The restore is only posted to the target thread; geometry writes
		// are ignored while the minimized/maximized state is still active,
		// so wait for the state to clear instead of a fixed delay.
		waitForWindowRestored(hwnd, 700*time.Millisecond)
	}
	placementErr := func(err error) error {
		if !restored {
			return err
		}
		if be, ok := err.(*backendError); ok && be.Outcome == outcomeNotSent {
			be.Outcome = outcomeUnknown
			be.Msg += "; the window may already have been restored from its minimized or maximized state"
		}
		return err
	}
	flags := uintptr(swpNoZOrder | swpNoActivate | swpAsyncWindowPos)
	if !setPosition {
		flags |= swpNoMove
	}
	if !setSize {
		flags |= swpNoSize
	}
	r, _, errno := procSetWindowPos.Call(hwnd, 0,
		uintptr(int32(x)), uintptr(int32(y)), uintptr(int32(width)), uintptr(int32(height)), flags)
	if r == 0 {
		return placementErr(windowCallError("move or resize the window", errno))
	}
	return nil
}

func platformWindowMove(hwnd uintptr, x, y int) error {
	return platformWindowSetBounds(hwnd, x, y, 0, 0, true, false)
}

func platformWindowResize(hwnd uintptr, width, height int) error {
	return platformWindowSetBounds(hwnd, 0, 0, width, height, false, true)
}

func platformWindowClose(hwnd uintptr) error {
	if !platformWindowIsOpen(hwnd) {
		return windowGoneError()
	}
	r, _, errno := procPostMessageW.Call(hwnd, wmClose, 0, 0)
	if r == 0 {
		return windowCallError("post the close request", errno)
	}
	return nil
}

func platformProcessRunning(pid int) bool {
	h, _, _ := procOpenProcess.Call(processQueryInfo, 0, uintptr(pid))
	if h == 0 {
		return false
	}
	defer procCloseHandle.Call(h)
	var exitCode uint32
	r, _, _ := procGetExitCodeProcess.Call(h, uintptr(unsafe.Pointer(&exitCode)))
	return r != 0 && exitCode == stillActive
}

func processAccessError(pid int, errno error) error {
	switch win32Errno(errno) {
	case 5: // ERROR_ACCESS_DENIED
		return notSent("permission_denied",
			"Windows denied access to process %d; it may be elevated or protected, so WinPod cannot terminate it", pid)
	case 87: // ERROR_INVALID_PARAMETER
		return notSent("process_not_found", "process %d no longer exists", pid)
	}
	return notSent("process_termination_failed", "Windows could not terminate process %d: %v", pid, errno)
}

func platformWindowTerminate(pid int) error {
	h, _, errno := procOpenProcess.Call(processTerminate|processQueryInfo, 0, uintptr(pid))
	if h == 0 {
		return processAccessError(pid, errno)
	}
	defer procCloseHandle.Call(h)
	r, _, errno := procTerminateProcess.Call(h, 1)
	if r == 0 {
		return processAccessError(pid, errno)
	}
	return nil
}

// ---- input -----------------------------------------------------------------

// input is one Win32 INPUT record (40 bytes on amd64). Fields are written at
// their documented offsets rather than mirroring the union in Go.
type input [40]byte

func mouseInput(flags uint32, data int32) input {
	var in input
	*(*uint32)(unsafe.Pointer(&in[0])) = 0 // INPUT_MOUSE
	*(*int32)(unsafe.Pointer(&in[16])) = data
	*(*uint32)(unsafe.Pointer(&in[20])) = flags
	return in
}

func keyInput(vk, scan uint16, flags uint32) input {
	var in input
	*(*uint32)(unsafe.Pointer(&in[0])) = 1 // INPUT_KEYBOARD
	*(*uint16)(unsafe.Pointer(&in[8])) = vk
	*(*uint16)(unsafe.Pointer(&in[10])) = scan
	*(*uint32)(unsafe.Pointer(&in[12])) = flags
	return in
}

func sendInputs(inputs []input) error {
	if len(inputs) == 0 {
		return nil
	}
	r, _, errno := procSendInput.Call(uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])), uintptr(unsafe.Sizeof(inputs[0])))
	if int(r) != len(inputs) {
		return &backendError{Outcome: outcomeUnknown, Code: "input_failed",
			Msg: fmt.Sprintf("SendInput delivered %d of %d inputs: %v", r, len(inputs), errno)}
	}
	return nil
}

const (
	mouseLeftDown   = 0x0002
	mouseLeftUp     = 0x0004
	mouseRightDown  = 0x0008
	mouseRightUp    = 0x0010
	mouseMiddleDown = 0x0020
	mouseMiddleUp   = 0x0040
	mouseWheel      = 0x0800
	mouseHWheel     = 0x1000

	keyUpFlag     = 0x0002
	keyUnicode    = 0x0004
	keyExtended   = 0x0001
	vkReturn      = 0x0D
	vkTab         = 0x09
	wheelDeltaOne = 120
)

func platformClick(x, y int, button string, double bool) error {
	w, h := screenSize()
	if !pointInPrimaryScreen(x, y, w, h) {
		return notSent("invalid_argument", "click coordinates %d,%d are outside the primary display (%dx%d)", x, y, w, h)
	}
	var down, up uint32
	switch button {
	case "left":
		down, up = mouseLeftDown, mouseLeftUp
	case "right":
		down, up = mouseRightDown, mouseRightUp
	case "middle":
		down, up = mouseMiddleDown, mouseMiddleUp
	default:
		return notSent("invalid_argument", "button must be left, right or middle")
	}
	if r, _, errno := procSetCursorPos.Call(uintptr(int32(x)), uintptr(int32(y))); r == 0 {
		return notSent("input_failed", "SetCursorPos(%d,%d) failed: %v", x, y, errno)
	}
	time.Sleep(30 * time.Millisecond)
	clicks := 1
	if double {
		clicks = 2
	}
	for i := 0; i < clicks; i++ {
		if err := sendInputs([]input{mouseInput(down, 0), mouseInput(up, 0)}); err != nil {
			return err
		}
		if i+1 < clicks {
			time.Sleep(80 * time.Millisecond)
		}
	}
	return nil
}

func platformScroll(x, y, delta int, horizontal bool) error {
	if (x < 0) != (y < 0) {
		return notSent("invalid_argument", "scroll needs both x and y, or neither")
	}
	if x >= 0 {
		w, h := screenSize()
		if !pointInPrimaryScreen(x, y, w, h) {
			return notSent("invalid_argument", "scroll coordinates %d,%d are outside the primary display (%dx%d)", x, y, w, h)
		}
		if r, _, errno := procSetCursorPos.Call(uintptr(int32(x)), uintptr(int32(y))); r == 0 {
			return notSent("input_failed", "SetCursorPos(%d,%d) failed: %v", x, y, errno)
		}
		time.Sleep(30 * time.Millisecond)
	}
	flags := uint32(mouseWheel)
	if horizontal {
		flags = mouseHWheel
	}
	return sendInputs([]input{mouseInput(flags, int32(delta*wheelDeltaOne))})
}

// platformType sends text as Unicode key events, which works for any layout
// and any script. Newlines become Enter and tabs become Tab, since a literal
// control character is not what a text field expects.
func platformType(text string) error {
	const chunkSize = 512
	inputs := make([]input, 0, chunkSize)
	flush := func() error {
		if len(inputs) == 0 {
			return nil
		}
		if err := sendInputs(inputs); err != nil {
			return err
		}
		inputs = inputs[:0]
		return nil
	}
	queue := func(events ...input) error {
		// Flush before appending so memory use stays bounded no matter how
		// long the pasted text is. One rune produces at most four events.
		if len(inputs)+len(events) > chunkSize {
			if err := flush(); err != nil {
				return err
			}
		}
		inputs = append(inputs, events...)
		return nil
	}
	for _, r := range text {
		switch r {
		case '\r':
			continue
		case '\n':
			if err := queue(keyInput(vkReturn, 0, 0), keyInput(vkReturn, 0, keyUpFlag)); err != nil {
				return err
			}
		case '\t':
			if err := queue(keyInput(vkTab, 0, 0), keyInput(vkTab, 0, keyUpFlag)); err != nil {
				return err
			}
		default:
			for _, unit := range utf16.Encode([]rune{r}) {
				if err := queue(
					keyInput(0, unit, keyUnicode),
					keyInput(0, unit, keyUnicode|keyUpFlag)); err != nil {
					return err
				}
			}
		}
	}
	return flush()
}

var vkNames = map[string]uint16{
	"esc": 0x1B, "escape": 0x1B, "enter": 0x0D, "return": 0x0D,
	"tab": 0x09, "space": 0x20, "backspace": 0x08, "delete": 0x2E,
	"del": 0x2E, "insert": 0x2D, "ins": 0x2D, "home": 0x24, "end": 0x23,
	"pageup": 0x21, "pgup": 0x21, "pagedown": 0x22, "pgdn": 0x22,
	"up": 0x26, "down": 0x28, "left": 0x25, "right": 0x27,
	"win": 0x5B, "lwin": 0x5B, "rwin": 0x5C, "ctrl": 0x11, "control": 0x11,
	"shift": 0x10, "alt": 0x12, "capslock": 0x14, "numlock": 0x90,
	"printscreen": 0x2C, "pause": 0x13, "menu": 0x5D, "apps": 0x5D,
	"minus": 0xBD, "plus": 0xBB, "equals": 0xBB,
	"f1": 0x70, "f2": 0x71, "f3": 0x72, "f4": 0x73, "f5": 0x74, "f6": 0x75,
	"f7": 0x76, "f8": 0x77, "f9": 0x78, "f10": 0x79, "f11": 0x7A, "f12": 0x7B,
}

var vkExtended = map[uint16]bool{
	0x2E: true, 0x2D: true, 0x24: true, 0x23: true, 0x21: true, 0x22: true,
	0x26: true, 0x28: true, 0x25: true, 0x27: true, 0x5C: true, 0x5D: true,
}

func vkFor(name string) (uint16, bool) {
	if vk, ok := vkNames[name]; ok {
		return vk, true
	}
	if len(name) == 1 {
		c := name[0]
		switch {
		case c >= 'a' && c <= 'z':
			return uint16(c - 'a' + 'A'), true
		case c >= '0' && c <= '9':
			return uint16(c), true
		}
		switch c {
		case '-':
			return 0xBD, true
		case '=':
			return 0xBB, true
		case '[':
			return 0xDB, true
		case ']':
			return 0xDD, true
		case '\\':
			return 0xDC, true
		case ';':
			return 0xBA, true
		case '\'':
			return 0xDE, true
		case ',':
			return 0xBC, true
		case '.':
			return 0xBE, true
		case '/':
			return 0xBF, true
		case '`':
			return 0xC0, true
		}
	}
	return 0, false
}

// platformKey presses a combo like "ctrl+shift+esc": modifiers down in
// order, the key, then everything up in reverse.
func platformKey(combo string) error {
	parts := strings.Split(strings.ToLower(combo), "+")
	var vks []uint16
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		vk, ok := vkFor(p)
		if !ok {
			return notSent("invalid_argument", "unknown key %q in combo %q", p, combo)
		}
		vks = append(vks, vk)
	}
	if len(vks) == 0 {
		return notSent("invalid_argument", "empty key combo")
	}
	var inputs []input
	for _, vk := range vks {
		flags := uint32(0)
		if vkExtended[vk] {
			flags |= keyExtended
		}
		inputs = append(inputs, keyInput(vk, 0, flags))
	}
	for i := len(vks) - 1; i >= 0; i-- {
		flags := uint32(keyUpFlag)
		if vkExtended[vks[i]] {
			flags |= keyExtended
		}
		inputs = append(inputs, keyInput(vks[i], 0, flags))
	}
	return sendInputs(inputs)
}

// ---- launch ----------------------------------------------------------------

func shellOpen(target, params string) error {
	verb, _ := syscall.UTF16PtrFromString("open")
	file, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return notSent("invalid_argument", "invalid target: %v", err)
	}
	var paramsPtr *uint16
	if params != "" {
		paramsPtr, _ = syscall.UTF16PtrFromString(params)
	}
	// SW_SHOWNORMAL = 1. ShellExecuteW returns >32 on success.
	r, _, _ := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)), uintptr(unsafe.Pointer(paramsPtr)), 0, 1)
	if r <= 32 {
		return notSent("app_not_found",
			"Windows could not open %q (ShellExecute code %d); check the name or pass a full path", target, r)
	}
	return nil
}

func platformOpenApp(app string) error {
	// "notepad", "chrome" and full paths all resolve through the shell.
	exe, params := splitAppCommand(app)
	err := shellOpen(exe, params)
	if err == nil || exe == app {
		return err
	}
	// Keep the old fallback for unusual executables that do not end in .exe:
	// a no-argument path containing spaces may still be a real shell target.
	return shellOpen(app, "")
}

func platformOpenURL(url string) error {
	return shellOpen(url, "")
}

// ---- screenshot --------------------------------------------------------------

// platformScreenshot captures the primary display with GDI and returns the
// same shape phone_screenshot does, so mcp.go can hand it over as an image.
// The bitmap is captured at the returned image size rather than materializing
// full-resolution pixel buffers and resizing them afterwards.
func platformScreenshot(maxWidth, quality int) (map[string]any, error) {
	w, h := screenSize()
	if w <= 0 || h <= 0 {
		return nil, notSent("screen_off", "no primary display was found")
	}
	if maxWidth < 320 {
		maxWidth = 320
	}
	if maxWidth > 1920 {
		maxWidth = 1920
	}
	if quality < 30 {
		quality = 30
	}
	if quality > 95 {
		quality = 95
	}
	dw, dh := scaledScreenshotSize(w, h, maxWidth)

	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, &backendError{Outcome: outcomeUnknown, Code: "screenshot_failed", Msg: "GetDC failed"}
	}
	defer procReleaseDC.Call(0, screenDC)
	memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return nil, &backendError{Outcome: outcomeUnknown, Code: "screenshot_failed", Msg: "CreateCompatibleDC failed"}
	}
	defer procDeleteDC.Call(memDC)

	// Capture into a DIB section rather than a device-dependent bitmap:
	// BitBlt then writes into section memory the display driver itself mediates,
	// and no GetDIBits copy into a caller-provided buffer is needed. That copy
	// is not just overhead - VM display drivers (reproduced with the VirtualBox
	// WDDM driver) silently fail GetDIBits when the target buffer sits high in
	// the 64-bit address space, which Go heap allocations regularly do.
	var bmi [40]byte // BITMAPINFOHEADER, top-down 32bpp
	*(*uint32)(unsafe.Pointer(&bmi[0])) = 40
	*(*int32)(unsafe.Pointer(&bmi[4])) = int32(dw)
	*(*int32)(unsafe.Pointer(&bmi[8])) = int32(-dh)
	*(*uint16)(unsafe.Pointer(&bmi[12])) = 1
	*(*uint16)(unsafe.Pointer(&bmi[14])) = 32
	var bits unsafe.Pointer
	bmp, _, _ := procCreateDIBSection.Call(memDC, uintptr(unsafe.Pointer(&bmi[0])), 0,
		uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		return nil, &backendError{Outcome: outcomeUnknown, Code: "screenshot_failed", Msg: "CreateDIBSection failed"}
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(memDC, bmp)
	if old == 0 {
		return nil, &backendError{Outcome: outcomeUnknown, Code: "screenshot_failed", Msg: "SelectObject failed"}
	}
	restoreBitmap := func() {
		if old != 0 {
			_, _, _ = procSelectObject.Call(memDC, old)
			old = 0
		}
	}

	// SRCCOPY | CAPTUREBLT: include layered windows.
	const copyBits = 0x00CC0020 | 0x40000000
	var r uintptr
	if dw == w && dh == h {
		r, _, _ = procBitBlt.Call(memDC, 0, 0, uintptr(dw), uintptr(dh), screenDC, 0, 0, copyBits)
	} else {
		const halftone = 4
		if oldMode, _, _ := procSetStretchBltMode.Call(memDC, halftone); oldMode == 0 {
			restoreBitmap()
			return nil, &backendError{Outcome: outcomeUnknown, Code: "screenshot_failed", Msg: "SetStretchBltMode failed"}
		}
		r, _, _ = procStretchBlt.Call(memDC, 0, 0, uintptr(dw), uintptr(dh), screenDC, 0, 0, uintptr(w), uintptr(h), copyBits)
	}
	// BitBlt and StretchBlt can be batched. Flush before reading the DIB memory
	// directly, and use the flush result because errors from a batch flushed
	// incidentally by another GDI call would not be reported.
	flushed, _, _ := procGdiFlush.Call()
	// Restore the original bitmap before every branch, including the capture
	// failure path, so the deferred DeleteObject can actually delete the bitmap.
	restoreBitmap()
	if r == 0 || flushed == 0 {
		return nil, &backendError{Outcome: outcomeUnknown, Code: "screenshot_failed", Msg: "screen capture failed"}
	}

	// At 32bpp the rows are packed with no padding, so the section memory is
	// exactly dw*dh*4 bytes of BGRA pixels in row order.
	pixels := unsafe.Slice((*byte)(bits), dw*dh*4)
	img := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for i := 0; i < len(pixels); i += 4 {
		img.Pix[i+0] = pixels[i+2] // BGR(A) -> RGB
		img.Pix[i+1] = pixels[i+1]
		img.Pix[i+2] = pixels[i+0]
		img.Pix[i+3] = 0xFF
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, &backendError{Outcome: outcomeUnknown, Code: "screenshot_failed", Msg: "JPEG encode failed: " + err.Error()}
	}
	return map[string]any{
		"mime_type":     "image/jpeg",
		"base64":        base64.StdEncoding.EncodeToString(buf.Bytes()),
		"screen_width":  w,
		"screen_height": h,
		"image_width":   dw,
		"image_height":  dh,
	}, nil
}

// ---- clipboard --------------------------------------------------------------

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

// ptrFromPinnedAddr reinterprets a memory address returned by the kernel
// (GlobalLock and friends) as a pointer. The memory is allocated outside Go's
// heap and pinned for the lifetime of the lock, so the conversion is safe;
// going through the uintptr variable bit-for-bit is the only way to express
// it that go vet accepts, because vet cannot know the memory is unmanaged.
func ptrFromPinnedAddr(addr uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&addr))
}

// openClipboardWithRetry opens the clipboard of the calling thread's desktop.
// The clipboard is a single shared resource: another application holding it
// open (even briefly, while copying) makes OpenClipboard fail, so short
// retry is the documented and only correct response. The caller must hold
// the OS thread locked and must close the clipboard on success.
func openClipboardWithRetry() error {
	deadline := time.Now().Add(600 * time.Millisecond)
	for {
		if r, _, _ := procOpenClipboard.Call(0); r != 0 {
			return nil
		}
		if !time.Now().Before(deadline) {
			return notSent("clipboard_busy",
				"another application is holding the clipboard open; retry shortly")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func clipboardSequenceNumber() uint32 {
	r, _, _ := procGetClipboardSequenceNum.Call()
	return uint32(r)
}

// clipboardFormatNames enumerates the formats currently on the clipboard.
// Well-known formats are reported by their constant names, registered formats
// (RTF, HTML, PNG, ...) by the name the owning application registered.
func clipboardFormatNames() []string {
	wellKnown := map[uint32]string{
		1: "CF_TEXT", 2: "CF_BITMAP", 3: "CF_METAFILEPICT", 4: "CF_SYLK",
		5: "CF_DIF", 6: "CF_TIFF", 7: "CF_OEMTEXT", 8: "CF_DIB",
		9: "CF_PALETTE", 10: "CF_PENDATA", 11: "CF_RIFF", 12: "CF_WAVE",
		13: "CF_UNICODETEXT", 14: "CF_ENHMETAFILE", 15: "CF_HDROP",
		16: "CF_LOCALE", 17: "CF_DIBV5",
	}
	var out []string
	format := uintptr(0)
	// The cap is defensive: a broken clipboard owner chain should not be
	// able to spin this loop forever.
	for i := 0; i < 256; i++ {
		r, _, _ := procEnumClipboardFormats.Call(format)
		if r == 0 {
			break
		}
		format = r
		id := uint32(r)
		if name, ok := wellKnown[id]; ok {
			out = append(out, name)
			continue
		}
		var buf [128]uint16
		n, _, _ := procGetClipboardFormatNameW.Call(r, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n > 0 {
			out = append(out, string(utf16.Decode(buf[:n])))
		} else {
			out = append(out, fmt.Sprintf("format_%d", id))
		}
	}
	return out
}

// platformClipboardRead reads the clipboard in one open/close cycle. The OS
// thread is locked because the open clipboard is associated with the calling
// thread: a goroutine migration between open and close would unbalance the
// clipboard for every other application on the desktop.
func platformClipboardRead() (clipboardData, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := openClipboardWithRetry(); err != nil {
		return clipboardData{}, err
	}
	defer procCloseClipboard.Call()

	data := clipboardData{
		Formats:  clipboardFormatNames(),
		Sequence: clipboardSequenceNumber(),
	}
	if r, _, _ := procIsClipboardFormatAvail.Call(cfUnicodeText); r == 0 {
		return data, nil
	}
	// Format availability is what the clipboard advertises; treat it as the
	// source of truth for has_text. Owners using delayed rendering only
	// produce the data when GetClipboardData asks for it, and a busy or
	// dying owner can fail that render, so a NULL handle is not the same as
	// "no text".
	data.HasText = true
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		data.TextUnavailable = true
		return data, nil
	}
	size, _, _ := procGlobalSize.Call(h)
	if size == 0 {
		// A zero-length allocation is genuinely empty clipboard text, not a
		// render failure.
		return data, nil
	}
	if size > maxClipboardReadBytes {
		size = maxClipboardReadBytes
		data.ReadCapped = true
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return clipboardData{}, notSent("clipboard_failed", "could not lock the clipboard data handle")
	}
	units := unsafe.Slice((*uint16)(ptrFromPinnedAddr(p)), int(size)/2)
	end := len(units)
	for i, u := range units {
		if u == 0 {
			end = i
			break
		}
	}
	text := string(utf16.Decode(units[:end]))
	procGlobalUnlock.Call(h)
	data.HasText = true
	data.Text = text
	return data, nil
}

// platformClipboardWrite replaces the clipboard contents with Unicode text.
// Memory ownership follows the Win32 contract: the backing store is allocated
// with GlobalAlloc, and a successful SetClipboardData hands it to the system,
// so it is deliberately never freed on the success path.
func platformClipboardWrite(text string) (uint32, error) {
	units := utf16.Encode([]rune(text))
	byteLen := (len(units) + 1) * 2 // trailing NUL terminator

	h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(byteLen))
	if h == 0 {
		return 0, notSent("clipboard_failed", "could not allocate memory for the clipboard text")
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		procGlobalFree.Call(h)
		return 0, notSent("clipboard_failed", "could not lock memory for the clipboard text")
	}
	dst := unsafe.Slice((*uint16)(ptrFromPinnedAddr(p)), len(units)+1)
	copy(dst, units)
	dst[len(units)] = 0
	procGlobalUnlock.Call(h)

	// From here the clipboard itself is involved. EmptyClipboard clearing
	// the previous contents is a real mutation, so a failure after it is
	// outcome unknown rather than not_sent.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := openClipboardWithRetry(); err != nil {
		procGlobalFree.Call(h)
		return 0, err
	}
	defer procCloseClipboard.Call()

	if r, _, errno := procEmptyClipboard.Call(); r == 0 {
		procGlobalFree.Call(h)
		return 0, notSent("clipboard_failed", "could not empty the clipboard: %v", errno)
	}
	if r, _, errno := procSetClipboardData.Call(cfUnicodeText, h); r == 0 {
		procGlobalFree.Call(h)
		return 0, &backendError{outcomeUnknown, "clipboard_failed",
			fmt.Sprintf("the clipboard was emptied but setting the new text failed: %v; the previous clipboard contents are gone", errno)}
	}
	return clipboardSequenceNumber(), nil
}

// ---- system information -----------------------------------------------------

// regStringHKLM reads a REG_SZ value from HKLM via RegGetValueW. Returns ""
// when the value is absent (older Windows without DisplayVersion, wine).
func regStringHKLM(subkey, value string) string {
	sub, err1 := syscall.UTF16PtrFromString(subkey)
	val, err2 := syscall.UTF16PtrFromString(value)
	if err1 != nil || err2 != nil {
		return ""
	}
	// HKEY_LOCAL_MACHINE, RRF_RT_REG_SZ
	const hklm = 0x80000002
	const rrfRegSZ = 0x00000002
	var size uint32
	r, _, _ := procRegGetValueW.Call(hklm, uintptr(unsafe.Pointer(sub)),
		uintptr(unsafe.Pointer(val)), rrfRegSZ, 0, 0, uintptr(unsafe.Pointer(&size)))
	if r != 0 || size < 2 {
		return ""
	}
	buf := make([]uint16, int(size)/2+1)
	r, _, _ = procRegGetValueW.Call(hklm, uintptr(unsafe.Pointer(sub)),
		uintptr(unsafe.Pointer(val)), rrfRegSZ, 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r != 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

// displayEnumOnce creates the EnumDisplayMonitors callback thunk exactly
// once: every NewCallback allocates a permanent, never-freed thunk, so
// creating one per call would leak a few hundred bytes each time.
var (
	displayEnumOnce sync.Once
	displayEnumCB   uintptr
	displayEnumMu   sync.Mutex
	displayEnumOut  []map[string]any
)

func displayEnumThunk() uintptr {
	displayEnumOnce.Do(func() {
		displayEnumCB = syscall.NewCallback(func(hmon, hdc, lprc, lparam uintptr) uintptr {
			var mi monitorInfoEx
			mi.size = uint32(unsafe.Sizeof(mi))
			if r, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&mi))); r != 0 {
				d := map[string]any{
					"device":    syscall.UTF16ToString(mi.device[:]),
					"primary":   mi.flags&1 != 0, // MONITORINFOF_PRIMARY
					"bounds":    [4]int{int(mi.monitor[0]), int(mi.monitor[1]), int(mi.monitor[2]), int(mi.monitor[3])},
					"work_area": [4]int{int(mi.work[0]), int(mi.work[1]), int(mi.work[2]), int(mi.work[3])},
				}
				// MDT_EFFECTIVE_DPI = 0; GetDpiForMonitor needs Windows 8.1+.
				// Find() guards against a missing shcore/proc — LazyProc.Call
				// panics when the symbol cannot be resolved.
				var dpiX, dpiY uint32
				if procGetDpiForMonitor.Find() == nil {
					if hr, _, _ := procGetDpiForMonitor.Call(hmon, 0,
						uintptr(unsafe.Pointer(&dpiX)), uintptr(unsafe.Pointer(&dpiY))); hr == 0 {
						d["dpi_x"] = int(dpiX)
						d["dpi_y"] = int(dpiY)
						d["scale_percent"] = int(dpiX) * 100 / 96
					}
				}
				displayEnumOut = append(displayEnumOut, d)
			}
			return 1 // continue enumeration
		})
	})
	return displayEnumCB
}

// platformDisplays enumerates monitors via EnumDisplayMonitors. Coordinates
// are virtual-screen pixels (the same space GetCursorPos reports); the
// primary monitor is the one pc_screenshot/pc_click actually reach.
func platformDisplays() []map[string]any {
	displayEnumMu.Lock()
	defer displayEnumMu.Unlock()
	displayEnumOut = nil
	procEnumDisplayMonitors.Call(0, 0, displayEnumThunk(), 0)
	displays := displayEnumOut
	displayEnumOut = nil
	sort.Slice(displays, func(i, j int) bool {
		return displays[i]["device"].(string) < displays[j]["device"].(string)
	})
	return displays
}

// platformDrives lists fixed drives with free and total bytes. Removable,
// network and CD-ROM drives are skipped: an agent uploading a file only
// cares about real disks.
func platformDrives() []map[string]any {
	mask, _, _ := procGetLogicalDrives.Call()
	var drives []map[string]any
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		path := string(rune('A'+i)) + `:\`
		p, err := syscall.UTF16PtrFromString(path)
		if err != nil {
			continue
		}
		const driveFixed = 3
		if t, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(p))); t != driveFixed {
			continue
		}
		var freeForCaller, total, totalFree uint64
		d := map[string]any{"path": path}
		if r, _, _ := procGetDiskFreeSpaceExW.Call(uintptr(unsafe.Pointer(p)),
			uintptr(unsafe.Pointer(&freeForCaller)), uintptr(unsafe.Pointer(&total)),
			uintptr(unsafe.Pointer(&totalFree))); r != 0 {
			d["total_bytes"] = total
			// free-for-caller, not raw free space: quotas can leave the
			// caller less room than the disk physically has.
			d["free_bytes"] = freeForCaller
		}
		drives = append(drives, d)
	}
	return drives
}

// platformSystemInfo gathers the Windows half of pc_system_info: build and
// display version, CPU name, memory pressure, uptime, fixed drives and the
// monitor topology. Every piece degrades to an absent field rather than
// failing the tool — a Registry or shcore miss must not hide the rest.
func platformSystemInfo() map[string]any {
	host, _ := os.Hostname()
	info := map[string]any{"hostname": host, "platform": platformOSName}

	name, major, minor, build := windowsVersionParts()
	osInfo := map[string]any{
		"name":    name,
		"version": fmt.Sprintf("%d.%d.%d", major, minor, build),
		"build":   int(build),
	}
	const ntVersionKey = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`
	if dv := regStringHKLM(ntVersionKey, "DisplayVersion"); dv != "" {
		osInfo["display_version"] = dv
	} else if dv := regStringHKLM(ntVersionKey, "ReleaseId"); dv != "" {
		osInfo["display_version"] = dv
	}
	if pn := regStringHKLM(ntVersionKey, "ProductName"); pn != "" {
		osInfo["product_name"] = pn
	}
	info["os"] = osInfo

	if model := regStringHKLM(
		`HARDWARE\DESCRIPTION\System\CentralProcessor\0`, "ProcessorNameString"); model != "" {
		info["cpu_model"] = model
	}

	var ms memoryStatusEx
	ms.length = uint32(unsafe.Sizeof(ms))
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms))); r != 0 {
		info["memory"] = map[string]any{
			"total_bytes":     ms.totalPhys,
			"available_bytes": ms.availPhys,
			"in_use_percent":  int(ms.memoryLoad),
		}
	}

	ticks, _, _ := procGetTickCount64.Call()
	info["uptime_seconds"] = int64(ticks) / 1000

	if drives := platformDrives(); len(drives) > 0 {
		info["drives"] = drives
	}
	if displays := platformDisplays(); len(displays) > 0 {
		info["displays"] = displays
		// SM_CMONITORS + virtual screen bounds: the coordinate space all
		// desktop HWNDs live in, of which only the primary display is
		// reachable by capture/input today.
		count, _, _ := procGetSystemMetrics.Call(80) // SM_CMONITORS
		info["monitor_count"] = int(count)
		if count > 1 {
			x, _, _ := procGetSystemMetrics.Call(76) // SM_XVIRTUALSCREEN
			y, _, _ := procGetSystemMetrics.Call(77) // SM_YVIRTUALSCREEN
			w, _, _ := procGetSystemMetrics.Call(78) // SM_CXVIRTUALSCREEN
			h, _, _ := procGetSystemMetrics.Call(79) // SM_CYVIRTUALSCREEN
			info["virtual_screen"] = [4]int{int(x), int(y), int(x) + int(w), int(y) + int(h)}
		}
	}
	return info
}

// ---- process inventory ------------------------------------------------------

const (
	th32csSnapProcess = 0x00000002
	processQueryLtd   = 0x1000 // PROCESS_QUERY_LIMITED_INFORMATION
)

// processDetails fills in what OpenProcess can reach for one pid. Protected,
// elevated or cross-session processes refuse the open; that is normal, not
// an error, and the caller marks it access_denied instead.
func processDetails(pid int) (path string, memoryBytes int64, denied bool) {
	h, _, _ := procOpenProcess.Call(processQueryLtd, 0, uintptr(pid))
	if h == 0 {
		return "", 0, true
	}
	defer procCloseHandle.Call(h)

	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	r, _, _ := procQueryFullProcessImage.Call(h, 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r != 0 && size > 0 {
		path = syscall.UTF16ToString(buf[:size])
	}

	var mem processMemoryCounters
	mem.cb = uint32(unsafe.Sizeof(mem))
	r, _, _ = procGetProcessMemoryInfo.Call(h,
		uintptr(unsafe.Pointer(&mem)), uintptr(mem.cb))
	if r != 0 {
		memoryBytes = int64(mem.workingSet)
	}
	return path, memoryBytes, false
}

// platformProcessList enumerates processes through a Toolhelp snapshot,
// which yields pid, parent, thread count and the exe name even for
// processes that refuse OpenProcess.
func platformProcessList() ([]processInfo, error) {
	snap, _, _ := procCreateToolhelp32Snapshot.Call(th32csSnapProcess, 0)
	if snap == 0 || snap == ^uintptr(0) {
		return nil, notSent("operation_failed", "could not snapshot the process list")
	}
	defer procCloseHandle.Call(snap)

	var entry processEntry32
	entry.size = uint32(unsafe.Sizeof(entry))
	r, _, _ := procProcess32FirstW.Call(snap, uintptr(unsafe.Pointer(&entry)))
	var out []processInfo
	for r != 0 {
		name := syscall.UTF16ToString(entry.exeFile[:])
		p := processInfo{
			PID:     int(entry.pid),
			PPID:    int(entry.ppid),
			Name:    name,
			Threads: int(entry.threads),
		}
		path, mem, denied := processDetails(p.PID)
		p.Path = path
		p.MemoryBytes = mem
		p.AccessDenied = denied
		out = append(out, p)
		entry.size = uint32(unsafe.Sizeof(entry))
		r, _, _ = procProcess32NextW.Call(snap, uintptr(unsafe.Pointer(&entry)))
	}
	return out, nil
}
