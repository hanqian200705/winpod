package main

// The Toolhelp struct layout is ABI-critical: th32ModuleID is a DWORD,
// and treating it as pointer-sized shifts every later field by four
// bytes on x64 while the total size coincidentally stays 568 - the
// mistake compiles, runs and returns garbage. These checks pin the
// offsets the Windows API actually writes.

import (
	"testing"
	"unsafe"
)

func TestProcessEntry32Layout(t *testing.T) {
	ptrSize := unsafe.Sizeof(uintptr(0))
	var e processEntry32
	// heapID sits at 12 on x86 and 16 on x64; everything after it is
	// pointer-width plus fixed DWORD offsets.
	base := 12 + (ptrSize-4)/4*4 // 12 x86, 16 x64
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"heapID", unsafe.Offsetof(e.heapID), base},
		{"moduleID", unsafe.Offsetof(e.moduleID), base + ptrSize},
		{"threads", unsafe.Offsetof(e.threads), base + ptrSize + 4},
		{"ppid", unsafe.Offsetof(e.ppid), base + ptrSize + 8},
		{"flags", unsafe.Offsetof(e.flags), base + ptrSize + 16},
		{"exeFile", unsafe.Offsetof(e.exeFile), base + ptrSize + 20},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s at %d, want %d", c.name, c.got, c.want)
		}
	}
	wantSize := 556 + (ptrSize-4)/4*12 // 556 x86, 568 x64
	if got := unsafe.Sizeof(e); got != wantSize {
		t.Errorf("sizeof = %d, want %d", got, wantSize)
	}
}
