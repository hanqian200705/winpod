//go:build windows

package main

// UI Automation through raw COM. WinPod builds without cgo, so the COM
// interfaces are invoked directly through their vtables with syscall.SyscallN,
// the same technique go-ole uses. The vtable indexes below are taken from the
// Windows SDK UIAutomationClient interface definitions in exact declaration
// order; getting one wrong means calling the wrong method, so they are
// written with the interface method list next to them.
//
// Threading: UIA clients belong in the multithreaded apartment, so each tree
// walk locks the OS thread, initializes COM as MTA, walks, and unwinds.
// Elements are cross-process COM proxies: any call can fail because the
// element vanished mid-walk, and that is a normal outcome, not an error.

import (
	"fmt"
	"runtime"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var (
	ole32    = syscall.NewLazyDLL("ole32.dll")
	oleaut32 = syscall.NewLazyDLL("oleaut32.dll")

	procCoInitializeEx   = ole32.NewProc("CoInitializeEx")
	procCoUninitialize   = ole32.NewProc("CoUninitialize")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procSysFreeString    = oleaut32.NewProc("SysFreeString")
)

// guid is a COM GUID in memory order: the first three fields little-endian,
// the last eight bytes as written.
type guid [16]byte

func makeGUID(d1 uint32, d2, d3 uint16, b8 ...byte) guid {
	var g guid
	g[0], g[1], g[2], g[3] = byte(d1), byte(d1>>8), byte(d1>>16), byte(d1>>24)
	g[4], g[5] = byte(d2), byte(d2>>8)
	g[6], g[7] = byte(d3), byte(d3>>8)
	copy(g[8:], b8)
	return g
}

var (
	// {E22AD333-B25F-460C-83D0-0581107395C9}: the free-threaded UIA client
	// object, recommended over the original single-threaded one.
	clsidCUIAutomation8 = makeGUID(0xe22ad333, 0xb25f, 0x460c, 0x83, 0xd0, 0x05, 0x81, 0x10, 0x73, 0x95, 0xc9)
	// {FF48DBA4-60EF-4201-AA87-54103EEF594E}: legacy fallback.
	clsidCUIAutomation = makeGUID(0xff48dba4, 0x60ef, 0x4201, 0xaa, 0x87, 0x54, 0x10, 0x3e, 0xef, 0x59, 0x4e)
	// {30CBE57D-D9D0-452A-AB13-7AC5AC4825EE}
	iidIUIAutomation = makeGUID(0x30cbe57d, 0xd9d0, 0x452a, 0xab, 0x13, 0x7a, 0xc5, 0xac, 0x48, 0x25, 0xee)
)

// uiaPtr launders a foreign memory address into a pointer without tripping
// the unsafeptr vet check. COM allocations are owned by the OLE allocator
// and pinned for the call duration, so dereferencing them is safe here.
func uiaPtr(addr uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&addr))
}

// uiaCall invokes vtable method index on a COM object. The return value is
// the raw eax/rax result; HRESULT readers should truncate to int32.
func uiaCall(obj unsafe.Pointer, index int, args ...uintptr) uintptr {
	vtable := *(*unsafe.Pointer)(obj)
	method := *(*unsafe.Pointer)(unsafe.Add(vtable, uintptr(index)*unsafe.Sizeof(uintptr(0))))
	argv := make([]uintptr, 0, len(args)+1)
	argv = append(argv, uintptr(obj))
	argv = append(argv, args...)
	r, _, _ := syscall.SyscallN(uintptr(method), argv...)
	return r
}

func uiaRelease(obj unsafe.Pointer) {
	if obj != nil {
		uiaCall(obj, 2) // IUnknown::Release
	}
}

func uiaHR(r uintptr) int32 { return int32(uint32(r)) }

// bstrString reads a length-prefixed COM BSTR. The byte length sits in the
// four bytes before the first character.
func bstrString(bstr uintptr) string {
	if bstr == 0 {
		return ""
	}
	p := uiaPtr(bstr)
	n := *(*uint32)(unsafe.Add(p, -4))
	if n == 0 || n > 1<<24 {
		return ""
	}
	units := unsafe.Slice((*uint16)(p), int(n)/2)
	return string(utf16.Decode(units))
}

// ---- IUIAutomation vtable indexes (after IUnknown 0-2) ----------------------

const (
	vUIA_GetRootElement       = 5
	vUIA_ElementFromHandle    = 6
	vUIA_GetControlViewWalker = 14
)

// ---- IUIAutomationElement vtable indexes ------------------------------------

const (
	vElem_CurrentProcessId           = 20
	vElem_CurrentControlType         = 21
	vElem_CurrentName                = 23
	vElem_CurrentHasKeyboardFocus    = 26
	vElem_CurrentIsKeyboardFocusable = 27
	vElem_CurrentIsEnabled           = 28
	vElem_CurrentAutomationId        = 29
	vElem_CurrentClassName           = 30
	vElem_CurrentIsControlElement    = 33
	vElem_CurrentIsPassword          = 35
	vElem_CurrentIsOffscreen         = 38
	vElem_CurrentBoundingRectangle   = 43
)

// ---- IUIAutomationTreeWalker vtable indexes ---------------------------------

const (
	vWalker_GetFirstChildElement  = 4
	vWalker_GetNextSiblingElement = 6
)

type uiaClient struct {
	automation unsafe.Pointer
	walker     unsafe.Pointer
}

// uiaStart initializes COM on the calling thread (which the caller must have
// locked) and creates the automation object plus its control-view walker.
func uiaStart() (*uiaClient, func(), error) {
	r, _, _ := procCoInitializeEx.Call(0, 0) // COINIT_MULTITHREADED
	hr := int32(uint32(r))
	if hr < 0 {
		return nil, nil, fmt.Errorf("could not initialize COM: HRESULT %#x", uint32(hr))
	}
	// COM initialization is reference counted per thread and every
	// successful CoInitializeEx must be balanced, including ones that
	// return S_FALSE because the thread was already initialized.
	cleanup := func() {
		procCoUninitialize.Call()
	}

	var automation uintptr
	created := false
	for _, clsid := range []guid{clsidCUIAutomation8, clsidCUIAutomation} {
		r, _, _ = procCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsid)), 0, 1, // CLSCTX_INPROC_SERVER
			uintptr(unsafe.Pointer(&iidIUIAutomation)),
			uintptr(unsafe.Pointer(&automation)),
		)
		if int32(uint32(r)) >= 0 && automation != 0 {
			created = true
			break
		}
	}
	if !created {
		cleanup()
		return nil, nil, fmt.Errorf("could not create the UI Automation client object")
	}
	client := &uiaClient{automation: uiaPtr(automation)}

	var walker uintptr
	r = uiaCall(client.automation, vUIA_GetControlViewWalker, uintptr(unsafe.Pointer(&walker)))
	if uiaHR(r) < 0 || walker == 0 {
		uiaRelease(client.automation)
		cleanup()
		return nil, nil, fmt.Errorf("could not get the UIA control-view walker")
	}
	client.walker = uiaPtr(walker)

	done := func() {
		uiaRelease(client.walker)
		uiaRelease(client.automation)
		cleanup()
	}
	return client, done, nil
}

func uiaGetBSTR(el unsafe.Pointer, index int) string {
	var bstr uintptr
	r := uiaCall(el, index, uintptr(unsafe.Pointer(&bstr)))
	if uiaHR(r) < 0 {
		return ""
	}
	if bstr == 0 {
		return ""
	}
	s := bstrString(bstr)
	procSysFreeString.Call(bstr)
	return s
}

func uiaGetInt(el unsafe.Pointer, index int) (int, bool) {
	var v int32
	r := uiaCall(el, index, uintptr(unsafe.Pointer(&v)))
	if uiaHR(r) < 0 {
		return 0, false
	}
	return int(v), true
}

func uiaGetBool(el unsafe.Pointer, index int) bool {
	var v int32
	r := uiaCall(el, index, uintptr(unsafe.Pointer(&v)))
	return uiaHR(r) >= 0 && v != 0
}

// uiaReadElement extracts one node's properties. A vanished element fails
// every property call; failure here means the node is skipped, not that the
// walk fails.
func uiaReadElement(el unsafe.Pointer) (uiRawNode, bool) {
	var node uiRawNode
	ct, ok := uiaGetInt(el, vElem_CurrentControlType)
	if !ok {
		return node, false
	}
	node.ControlTypeID = ct
	node.Name = uiaGetBSTR(el, vElem_CurrentName)
	node.AutomationID = uiaGetBSTR(el, vElem_CurrentAutomationId)
	node.ClassName = uiaGetBSTR(el, vElem_CurrentClassName)
	var rc rect
	r := uiaCall(el, vElem_CurrentBoundingRectangle, uintptr(unsafe.Pointer(&rc)))
	if uiaHR(r) >= 0 {
		node.Bounds = &[4]int{int(rc.Left), int(rc.Top), int(rc.Right), int(rc.Bottom)}
	}
	node.Enabled = uiaGetBool(el, vElem_CurrentIsEnabled)
	node.Offscreen = uiaGetBool(el, vElem_CurrentIsOffscreen)
	node.Focused = uiaGetBool(el, vElem_CurrentHasKeyboardFocus)
	node.Focusable = uiaGetBool(el, vElem_CurrentIsKeyboardFocusable)
	node.Password = uiaGetBool(el, vElem_CurrentIsPassword)
	return node, true
}

// uiaWalkBudget bounds one tree walk in depth and total nodes.
type uiaWalkBudget struct {
	depth     int
	remaining int
	truncated bool
}

// uiaWalkChildren recursively reads the children of parent into out. The
// parent's own node is already counted by the caller.
func uiaWalkChildren(client *uiaClient, parent unsafe.Pointer, depth int, budget *uiaWalkBudget, out *[]uiRawNode) {
	if depth >= budget.depth || budget.remaining <= 0 {
		// Giving up on a branch is truncation only if the branch exists at
		// all, so probe for one child before returning.
		var probe uintptr
		r := uiaCall(client.walker, vWalker_GetFirstChildElement, uintptr(parent), uintptr(unsafe.Pointer(&probe)))
		if uiaHR(r) >= 0 && probe != 0 {
			uiaRelease(uiaPtr(probe))
			budget.truncated = true
		}
		return
	}
	var child uintptr
	r := uiaCall(client.walker, vWalker_GetFirstChildElement, uintptr(parent), uintptr(unsafe.Pointer(&child)))
	if uiaHR(r) < 0 {
		return
	}
	for child != 0 && budget.remaining > 0 {
		childEl := uiaPtr(child)
		if node, ok := uiaReadElement(childEl); ok {
			budget.remaining--
			var grandkids []uiRawNode
			uiaWalkChildren(client, childEl, depth+1, budget, &grandkids)
			node.Children = grandkids
			*out = append(*out, node)
		}
		var next uintptr
		r = uiaCall(client.walker, vWalker_GetNextSiblingElement, uintptr(childEl), uintptr(unsafe.Pointer(&next)))
		uiaRelease(childEl)
		if uiaHR(r) < 0 {
			break
		}
		child = next
	}
	if child != 0 && budget.remaining <= 0 {
		// The loop stopped because the budget ran out, not because the
		// siblings did. Release the sibling already fetched but uncounted.
		uiaRelease(uiaPtr(child))
		budget.truncated = true
	}
}

// platformUITree walks the UIA control-view tree of one window. hwnd 0 is
// impossible here because targeting resolution always produces a concrete
// window first.
func platformUITree(hwnd uintptr, depth, nodeLimit int) (*uiRawNode, int, bool, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	client, done, err := uiaStart()
	if err != nil {
		return nil, 0, false, &backendError{Outcome: outcomeNotSent, Code: "uia_unavailable", Msg: err.Error()}
	}
	defer done()

	var root uintptr
	r := uiaCall(client.automation, vUIA_ElementFromHandle, hwnd, uintptr(unsafe.Pointer(&root)))
	if uiaHR(r) < 0 || root == 0 {
		return nil, 0, false, nil
	}
	defer uiaRelease(uiaPtr(root))

	budget := &uiaWalkBudget{depth: depth, remaining: nodeLimit}
	rootNode, ok := uiaReadElement(uiaPtr(root))
	if !ok {
		return nil, 0, false, nil
	}
	budget.remaining--
	var children []uiRawNode
	uiaWalkChildren(client, uiaPtr(root), 1, budget, &children)
	rootNode.Children = children

	// Depth limiting cuts branches silently; surface it as truncation too.
	truncated := budget.truncated
	walked := nodeLimit - budget.remaining
	if walked < 0 {
		walked = 0
	}
	return &rootNode, walked, truncated, nil
}

func platformHWNDForPID(pid int) (uintptr, bool) {
	for _, w := range platformListWindows() {
		if w.PID == pid && w.HWND != 0 {
			return w.HWND, true
		}
	}
	return 0, false
}

func platformForegroundHWND() uintptr {
	hwnd, _, _ := procGetForegroundWindow.Call()
	return hwnd
}
