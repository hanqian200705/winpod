//go:build !windows

package main

// No tray on other platforms yet; the hooks in tray.go degrade to no-ops
// because no controller is ever registered.
func launchTray(supervised bool, neverPaired func() bool, stateDir string, isPaused func() bool, setPaused func(bool)) {
}
