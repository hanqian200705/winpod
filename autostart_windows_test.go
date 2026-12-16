//go:build windows

package main

// Unit tests for the install-time file mechanics. They use only temp
// directories, so they run in the regular windows CI test step.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopySelfCreatesAndRefreshes(t *testing.T) {
	target := filepath.Join(t.TempDir(), "nested", "winpod.exe")
	if err := copySelf(target); err != nil {
		t.Fatalf("copySelf: %v", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("target missing after copySelf: %v", err)
	}
	self, _ := os.Executable()
	selfInfo, _ := os.Stat(self)
	if info.Size() != selfInfo.Size() {
		t.Errorf("copied size %d != own size %d", info.Size(), selfInfo.Size())
	}
	// A second copy over an existing, unlocked target must succeed - that
	// is the upgrade path.
	if err := copySelf(target); err != nil {
		t.Fatalf("copySelf over existing target: %v", err)
	}
	// No temp file may be left behind.
	if _, err := os.Stat(target + ".new"); !os.IsNotExist(err) {
		t.Error("copySelf left the .new temp file behind")
	}
}

func TestSameFile(t *testing.T) {
	self, _ := os.Executable()
	self, _ = filepath.EvalSymlinks(self)
	if !sameFile(self, self) {
		t.Error("sameFile must match identical paths")
	}
	other := filepath.Join(t.TempDir(), "other.exe")
	if err := copySelf(other); err != nil {
		t.Fatalf("copySelf: %v", err)
	}
	if sameFile(self, other) {
		t.Error("sameFile must distinguish different files")
	}
	if sameFile(self, filepath.Join(t.TempDir(), "missing.exe")) {
		t.Error("sameFile must be false for missing files")
	}
}
