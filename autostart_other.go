//go:build !windows

package main

import "os"

func installAutostart(stdout *os.File) error   { return errAutostartUnsupported }
func uninstallAutostart(stdout *os.File) error { return errAutostartUnsupported }
