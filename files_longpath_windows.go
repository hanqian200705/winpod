//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

var procGetLongPathName = kernel32.NewProc("GetLongPathNameW")

// platformLongPath expands 8.3 short names (PROGRA~1 and friends) to their
// long form. NTFS accepts short aliases in every file operation, so a
// lexical protection that only knows the long spelling is no protection at
// all. The path must exist for the expansion; callers fall back to the
// longest existing prefix, which is exactly where the aliasing matters.
func platformLongPath(path string) string {
	in, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return path
	}
	buf := make([]uint16, 4096)
	n, _, _ := procGetLongPathName.Call(
		uintptr(unsafe.Pointer(in)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if n == 0 || int(n) >= len(buf) {
		return path
	}
	return syscall.UTF16ToString(buf[:n])
}
