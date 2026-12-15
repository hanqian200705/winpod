//go:build windows

package main

import (
	"errors"
	"syscall"
)

// ERROR_NOT_SAME_DEVICE (17): MoveFileEx without COPY_ALLOWED cannot move
// across volumes, so the file backend falls back to copy-then-remove there.
func isCrossDeviceError(err error) bool {
	return errors.Is(err, syscall.Errno(17))
}
