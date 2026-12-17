//go:build windows

package main

// Win32 tray implementation: a hidden message-only window owns the icon and
// runs the message loop on its own locked thread, Shell_NotifyIcon puts the
// glyph in the notification area, and the glyphs themselves are drawn in
// code - geometric shapes, not the proposed branding, because adopting the
// artwork is a separate decision (issue #33). The shapes carry the state
// semantics on their own: hollow ring idle, filled disc connected, both
// outlined to stay readable on light and dark taskbars alike, which is why
// no theme detection is needed.

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

var (
	procShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	procRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	procRegisterClassExW       = user32.NewProc("RegisterClassExW")
	procCreateWindowExW        = user32.NewProc("CreateWindowExW")
	procDefWindowProcW         = user32.NewProc("DefWindowProcW")
	procGetMessageW            = user32.NewProc("GetMessageW")
	procTranslateMessage       = user32.NewProc("TranslateMessage")
	procDispatchMessageW       = user32.NewProc("DispatchMessageW")
	procSetTimer               = user32.NewProc("SetTimer")
	procCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	procAppendMenuW            = user32.NewProc("AppendMenuW")
	procTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	procDestroyMenu            = user32.NewProc("DestroyMenu")
	procCreateIconIndirect     = user32.NewProc("CreateIconIndirect")
	procDestroyIcon            = user32.NewProc("DestroyIcon")
	procCreateBitmap           = gdi32.NewProc("CreateBitmap")
	procGetModuleHandleW       = kernel32.NewProc("GetModuleHandleW")
)

const (
	wmTrayCallback = 0x0400 + 100 // WM_APP + 100: shell callback for the icon
	wmTimer        = 0x0113
	wmLButtonUp    = 0x0202
	wmRButtonUp    = 0x0205
	wmCommand      = 0x0111

	nimAdd    = 0
	nimModify = 1
	nimDelete = 2

	nifMessage = 0x1
	nifIcon    = 0x2
	nifTip     = 0x4

	trayTimerID          = 1
	trayTimerInterval    = 2000 // ms
	trayMenuToggle       = 1
	trayMenuPause        = 2
	trayMenuExit         = 3
	trayMenuShowString   = "Show WinPod console"
	trayMenuHideString   = "Hide WinPod console"
	trayMenuPauseString  = "Pause WinPod"
	trayMenuResumeString = "Resume WinPod"
	trayMenuExitString   = "Exit WinPod"

	mbYesNo       = 0x4
	mbIconWarning = 0x30
	mbDefButton2  = 0x100 // default is the safe answer
	mbTopmost     = 0x40000
	idYes         = 6
)

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	cbClsExtra int32
	cbWndExtra int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	iconSm     uintptr
}

type pointStruct struct {
	x, y int32
}

type msgStruct struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      pointStruct
}

// notifyIconData is the Vista-and-later layout; sized with the full tip
// field, which is what Shell_NotifyIcon expects for current Windows.
type notifyIconData struct {
	size            uint32
	hwnd            uintptr
	uid             uint32
	flags           uint32
	callbackMessage uint32
	icon            uintptr
	tip             [128]uint16
	state           uint32
	stateMask       uint32
	info            [256]uint16
	version         uint32
	infoTitle       [64]uint16
	infoFlags       uint32
	guidItem        [16]byte
	balloonIcon     uintptr
}

type iconInfo struct {
	icon     uint32 // bool
	xHotspot uint32
	yHotspot uint32
	mask     uintptr
	color    uintptr
}

type bitmapInfoHeader struct {
	size          uint32
	width         int32
	height        int32
	planes        uint16
	bitCount      uint16
	compression   uint32
	sizeImage     uint32
	xPelsPerMeter int32
	yPelsPerMeter int32
	clrUsed       uint32
	clrImportant  uint32
}

func utf16Ptr(s string) *uint16 {
	w, _ := syscall.UTF16PtrFromString(s)
	return w
}

// makeIcon turns a BGRA pixel buffer into an HICON. The AND mask is all
// zero: the alpha channel carries the transparency.
func makeIcon(pixels []byte, size int) uintptr {
	header := bitmapInfoHeader{
		size:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		width:       int32(size),
		height:      int32(-size), // top-down rows
		planes:      1,
		bitCount:    32,
		compression: 0, // BI_RGB
	}
	var bits unsafe.Pointer
	hdc, _, _ := procGetDC.Call(0)
	colorBmp, _, _ := procCreateDIBSection.Call(hdc,
		uintptr(unsafe.Pointer(&header)), 0,
		uintptr(unsafe.Pointer(&bits)), 0, 0)
	procReleaseDC.Call(0, hdc)
	if colorBmp == 0 || bits == nil {
		return 0
	}
	// DIB is BGRX bottom-up by default, but the negative height made it
	// top-down, matching the buffer as-is.
	dst := unsafe.Slice((*byte)(bits), len(pixels))
	copy(dst, pixels)

	maskBmp, _, _ := procCreateBitmap.Call(uintptr(size), uintptr(size), 1, 1, 0)
	if maskBmp == 0 {
		procDeleteObject.Call(colorBmp)
		return 0
	}
	ii := iconInfo{icon: 1, mask: maskBmp, color: colorBmp}
	hicon, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	procDeleteObject.Call(maskBmp)
	procDeleteObject.Call(colorBmp)
	return hicon
}

// winTrayPlatform implements trayPlatform against the real desktop.
type winTrayPlatform struct {
	hwnd             atomic.Uintptr // hidden host window, once created
	uid              uint32         // random per process; see the corpse cleanup below
	keyPath          string         // where the (hwnd, uid) pair is published
	iconIdle         uintptr
	iconConn         uintptr
	connected        atomic.Bool
	iconAdded        atomic.Bool
	taskbarCreated   uint32 // RegisterWindowMessage("TaskbarCreated") id
	addFailureLogged bool
}

func (p *winTrayPlatform) setConsoleHidden(hidden bool) {
	sw := uintptr(5) // SW_SHOW
	if hidden {
		sw = 0 // SW_HIDE
	}
	for _, hwnd := range platformConsoleWindowHandles() {
		procShowWindowAsync.Call(hwnd, sw)
	}
}

func (p *winTrayPlatform) setTrayConnected(connected bool) {
	if p.connected.Load() == connected {
		return
	}
	p.connected.Store(connected)
	hwnd := p.hwnd.Load()
	if hwnd == 0 {
		return
	}
	icon := p.iconIdle
	tip := "WinPod"
	if connected {
		icon = p.iconConn
		tip = "WinPod - agent connected"
	}
	var nid notifyIconData
	nid.size = uint32(unsafe.Sizeof(nid))
	nid.hwnd = hwnd
	nid.uid = p.uid
	nid.flags = nifIcon | nifTip
	nid.icon = icon
	copy(nid.tip[:], utf16.Encode([]rune(tip)))
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

// trayWndProc handles the icon callbacks and the periodic timer.
func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	trayCtlMu.Lock()
	platform := trayPlatformForProc
	trayCtlMu.Unlock()
	if platform != nil && platform.taskbarCreated != 0 && msg == platform.taskbarCreated {
		// The taskbar (re)appeared: every icon in the area was dropped,
		// so ours must be re-added even if it was added before.
		platform.iconAdded.Store(false)
		platform.tryAddIcon()
		return 0
	}
	switch msg {
	case wmTrayCallback:
		switch lParam {
		case wmLButtonUp:
			trayCtlMu.Lock()
			c := trayCtl
			trayCtlMu.Unlock()
			if c != nil {
				c.userToggle()
			}
		case wmRButtonUp:
			trayShowMenu(hwnd)
		}
		return 0
	case wmTimer:
		trayCtlMu.Lock()
		c := trayCtl
		platform := trayPlatformForProc
		trayCtlMu.Unlock()
		if platform != nil {
			platform.tryAddIcon()
		}
		if c != nil {
			c.syncIcon()
		}
		return 0
	case wmCommand:
		if wParam == trayMenuToggle {
			trayCtlMu.Lock()
			c := trayCtl
			trayCtlMu.Unlock()
			if c != nil {
				c.userToggle()
			}
			return 0
		}
		if wParam == trayMenuPause {
			trayCtlMu.Lock()
			c := trayCtl
			trayCtlMu.Unlock()
			if c != nil {
				c.userPauseToggle()
			}
			return 0
		}
		if wParam == trayMenuExit {
			// Exit is the one irreversible item in the menu, and the tray
			// is exactly the place a stray click happens - so it asks
			// first, with the default on No. The dialog carries no
			// secrets, so it needs no capture protection.
			r, _, _ := procMessageBoxW.Call(hwnd,
				uintptr(unsafe.Pointer(utf16Ptr("Exit WinPod? The agent on this PC stops until the next sign-in or manual start, and any connected session is cut."))),
				uintptr(unsafe.Pointer(utf16Ptr("WinPod"))),
				mbYesNo|mbIconWarning|mbDefButton2|mbTopmost)
			if r != idYes {
				return 0
			}
			// Exiting with code 0 is the deliberate-stop signal the whole
			// design already keys on: the console "quit" command does the
			// same, and under the launcher it means supervision ends rather
			// than a respawn. The icon must be dropped first because
			// os.Exit runs no defers.
			trayCtlMu.Lock()
			platform := trayPlatformForProc
			trayCtlMu.Unlock()
			if platform != nil {
				platform.removeIcon()
			}
			os.Exit(0)
		}
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

// trayShowMenu pops the (single-purpose) menu: console visibility.
func trayShowMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	label := trayMenuHideString
	trayCtlMu.Lock()
	c := trayCtl
	trayCtlMu.Unlock()
	if c != nil {
		c.mu.Lock()
		if c.hidden {
			label = trayMenuShowString
		}
		c.mu.Unlock()
	}
	procAppendMenuW.Call(menu, 0, trayMenuToggle, uintptr(unsafe.Pointer(utf16Ptr(label))))
	pauseLabel := trayMenuPauseString
	if c != nil && c.paused() {
		pauseLabel = trayMenuResumeString
	}
	procAppendMenuW.Call(menu, 0, trayMenuPause, uintptr(unsafe.Pointer(utf16Ptr(pauseLabel))))
	procAppendMenuW.Call(menu, 0, trayMenuExit, uintptr(unsafe.Pointer(utf16Ptr(trayMenuExitString))))
	var pt pointStruct
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	// The foreground-window dance is the documented trick: without it the
	// menu does not dismiss when the user clicks elsewhere.
	procSetForegroundWindow.Call(hwnd)
	const tpmBottomAlign = 0x0020
	const tpmRightButton = 0x0002
	procTrackPopupMenu.Call(menu, tpmBottomAlign|tpmRightButton,
		uintptr(pt.x), uintptr(pt.y), 0, hwnd, 0)
}

// Tray corpses: Shell_NotifyIcon entries outlive the process that made
// them. A violent death - taskkill, a crash, the launcher restarting a broken
// child - leaves the icon in the notification area as a corpse that only
// vanishes when the mouse happens to cross it. Nobody can clean up at death
// time (the dead process cannot act, and the kernel does not tell the
// shell), so the cleanup duty falls to the next generation: before adding
// its own icon, each child deletes the entry its predecessor published in
// the key file. The pair carries a random uid so a recycled window handle
// can never match some other application's icon by accident. Crashes
// therefore heal within the respawn second, and even a full-tree kill heals
// on the next start. NIM_DELETE with a dead hwnd works because the shell
// treats the handle as an opaque key, not as a window to validate.
func trayKeyPath(stateDir string) string {
	return filepath.Join(stateDir, "tray-icon.key")
}

// cleanPredecessorIcon removes the corpse the previous generation left, if
// any. Best-effort: a missing or corrupt file just means nothing to clean.
func cleanPredecessorIcon(keyPath string) {
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		return
	}
	var hwnd, uid uint64
	if _, err := fmt.Sscanf(string(raw), "%x %x", &hwnd, &uid); err != nil || hwnd == 0 {
		return
	}
	var nid notifyIconData
	nid.size = uint32(unsafe.Sizeof(nid))
	nid.hwnd = uintptr(hwnd)
	nid.uid = uint32(uid)
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

// publishTrayKey records this generation's (hwnd, uid) pair for the next
// one. Written before the first NIM_ADD, so a violent death any time after
// the icon exists always has its key on disk.
func publishTrayKey(keyPath string, hwnd uintptr, uid uint32) {
	if keyPath == "" {
		return
	}
	_ = os.WriteFile(keyPath, []byte(fmt.Sprintf("%x %x", hwnd, uid)), 0600)
}

// trayUID generates the per-process icon uid. Randomized so the pair in the
// key file is collision-proof even against window-handle reuse.
func trayUID() uint32 {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return uint32(time.Now().UnixNano())
	}
	return binary.LittleEndian.Uint32(b[:])
}

// startTray runs the tray on its own locked thread and never returns. It is
// launched as a goroutine; failures degrade to a tray-less but otherwise
// normal agent.
func startTray(ctl *trayController, platform *winTrayPlatform) {
	runtime.LockOSThread()
	log.Printf("[tray] starting")

	platform.iconIdle = makeIcon(renderIconPixels(false, 32), 32)
	platform.iconConn = makeIcon(renderIconPixels(true, 32), 32)
	if platform.iconIdle == 0 || platform.iconConn == 0 {
		log.Printf("[tray] disabled: icon creation failed")
		return
	}

	className := utf16Ptr("WinPodTrayHost")
	wcb := syscall.NewCallback(trayWndProc)
	hinst, _, _ := procGetModuleHandleW.Call(0)
	wcx := wndClassEx{
		size:      uint32(unsafe.Sizeof(wndClassEx{})),
		wndProc:   wcb,
		instance:  hinst,
		className: className,
	}
	if r, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcx))); r == 0 {
		log.Printf("[tray] disabled: window class registration failed")
		return
	}
	hwnd, _, _ := procCreateWindowExW.Call(0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(utf16Ptr("WinPodTrayHost"))),
		0, 0, 0, 0, 0,
		0, 0, hinst, 0)
	if hwnd == 0 {
		log.Printf("[tray] disabled: host window creation failed")
		return
	}
	platform.hwnd.Store(hwnd)
	platform.uid = trayUID()
	cleanPredecessorIcon(platform.keyPath)
	publishTrayKey(platform.keyPath, hwnd, platform.uid)

	// Explorer broadcasts TaskbarCreated when the taskbar (re)appears - the
	// canonical "your icon is gone, re-add it" signal. This only reaches
	// real top-level windows, which is why the host is not message-only.
	platform.taskbarCreated = registerTaskbarCreated()
	platform.tryAddIcon()

	defer platform.removeIcon()

	procSetTimer.Call(hwnd, trayTimerID, trayTimerInterval, 0)

	// The grace timer for the supervised auto-hide.
	time.AfterFunc(trayStartupGrace, ctl.startupComplete)

	var m msgStruct
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if r == 0 || r == ^uintptr(0) {
			return
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// launchTray wires the controller and starts the tray thread. Supervised
// agents auto-hide; manual starts only gain the icon and the manual toggle.
func launchTray(supervised bool, neverPaired func() bool, stateDir string, isPaused func() bool, setPaused func(bool)) {
	platform := &winTrayPlatform{keyPath: trayKeyPath(stateDir)}
	trayCtlMu.Lock()
	trayPlatformForProc = platform
	trayCtlMu.Unlock()
	ctl := newTrayController(platform, supervised, neverPaired, isPaused, setPaused)
	registerTrayController(ctl)
	go startTray(ctl, platform)
}

// trayPlatformForProc lets the window procedure reach the platform without a
// second global of its own. Set once in startTray before the window exists.
var trayPlatformForProc *winTrayPlatform

func registerTaskbarCreated() uint32 {
	r, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(utf16Ptr("TaskbarCreated"))))
	return uint32(r)
}

func (p *winTrayPlatform) removeIcon() {
	hwnd := p.hwnd.Load()
	if hwnd == 0 {
		return
	}
	var del notifyIconData
	del.size = uint32(unsafe.Sizeof(del))
	del.hwnd = hwnd
	del.uid = p.uid
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&del)))
	p.iconAdded.Store(false)
}

// tryAddIcon registers the icon with the taskbar. Retries are cheap and the
// failure is logged once - a runner without a shell would otherwise spam the
// console every timer tick.
func (p *winTrayPlatform) tryAddIcon() {
	if p.iconAdded.Load() {
		return
	}
	hwnd := p.hwnd.Load()
	if hwnd == 0 {
		return
	}
	icon := p.iconIdle
	if p.connected.Load() {
		icon = p.iconConn
	}
	var nid notifyIconData
	nid.size = uint32(unsafe.Sizeof(nid))
	nid.hwnd = hwnd
	nid.uid = p.uid
	nid.flags = nifMessage | nifIcon | nifTip
	nid.callbackMessage = wmTrayCallback
	nid.icon = icon
	tip := "WinPod"
	if p.connected.Load() {
		tip = "WinPod - agent connected"
	}
	copy(nid.tip[:], utf16.Encode([]rune(tip)))
	r, _, _ := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	if r == 0 {
		if !p.addFailureLogged {
			p.addFailureLogged = true
			log.Printf("[tray] notification icon not registered yet (no taskbar?); will keep retrying")
		}
		return
	}
	if p.addFailureLogged {
		log.Printf("[tray] notification icon registered")
	}
	p.addFailureLogged = false
	p.iconAdded.Store(true)
}
