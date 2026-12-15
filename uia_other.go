//go:build !windows

package main

func platformUITree(hwnd uintptr, depth, nodeLimit int) (*uiRawNode, int, bool, error) {
	return nil, 0, false, unsupported()
}

func platformHWNDForPID(pid int) (uintptr, bool) { return 0, false }
func platformForegroundHWND() uintptr            { return 0 }
