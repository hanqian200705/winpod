//go:build windows

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// installDir is the stable per-user home of the installed binary. Registering
// the task against wherever the user happened to run `winpod install` from
// (Downloads, a USB stick, the desktop) would break the install the moment
// that location is cleaned up, so install copies the binary here first -
// the same per-user program layout Chrome and VS Code use.
func installDir() (string, error) {
	local, err := os.UserCacheDir() // %LOCALAPPDATA% on Windows
	if err != nil || local == "" {
		return "", fmt.Errorf("cannot resolve per-user install location: %w", err)
	}
	return filepath.Join(local, "Programs", "WinPod"), nil
}

func installPath() (string, error) {
	dir, err := installDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "winpod.exe"), nil
}

// schtasks runs the system task scheduler CLI. Exit codes are the contract -
// the textual output is localized and must never be parsed.
func schtasks(args ...string) error {
	cmd := exec.Command("schtasks", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("schtasks %v failed: %w (%s)", args, err, string(out))
	}
	return nil
}

// copySelf installs (or refreshes) the binary at the stable install location.
// If the process already runs from there this is a no-op, which is what makes
// `winpod install` safe to re-run as an upgrade step.
func copySelf(target string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot resolve own executable path: %w", err)
	}
	self, _ = filepath.EvalSymlinks(self)
	if sameFile(self, target) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	src, err := os.Open(self)
	if err != nil {
		return err
	}
	defer src.Close()
	// Write to a sibling temp file and rename: a half-copied binary must
	// never be what the scheduler finds.
	tmp := target + ".new"
	dst, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(tmp)
		return err
	}
	if err := dst.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	// Rename cannot replace a running executable on Windows; if the target
	// is locked because an installed instance is live, say so plainly.
	if err := os.Rename(tmp, target); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("cannot replace %s - is an installed WinPod instance still running? Close it and retry: %w", target, err)
	}
	return nil
}

func sameFile(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi)
}

func currentUserPrincipal() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("cannot determine current user: %w", err)
	}
	// user.Current on Windows yields DOMAIN\name or MACHINE\name, which is
	// the form the task XML expects.
	if u.Username == "" {
		return "", fmt.Errorf("cannot determine current user name")
	}
	return u.Username, nil
}

func installAutostart(stdout *os.File) error {
	target, err := installPath()
	if err != nil {
		return err
	}
	principal, err := currentUserPrincipal()
	if err != nil {
		return err
	}
	if err := copySelf(target); err != nil {
		return err
	}
	xmlBytes, err := buildTaskXML(principal, target, filepath.Dir(target))
	if err != nil {
		return err
	}
	xmlFile, err := os.CreateTemp("", "winpod-task-*.xml")
	if err != nil {
		return err
	}
	xmlPath := xmlFile.Name()
	defer os.Remove(xmlPath)
	if _, err := xmlFile.Write(xmlBytes); err != nil {
		xmlFile.Close()
		return err
	}
	if err := xmlFile.Close(); err != nil {
		return err
	}
	// /f overwrites an existing registration, which makes re-install after
	// an upgrade idempotent.
	name := taskName(principal)
	if err := schtasks("/create", "/tn", name, "/xml", xmlPath, "/f"); err != nil {
		return err
	}
	// Start immediately so install takes effect without a logoff/logon
	// cycle. If an instance is already running the instance lock refuses
	// the second one - harmless, and the message below says so.
	runErr := schtasks("/run", "/tn", name)
	fmt.Fprintf(stdout, "WinPod installed: %s\n", target)
	fmt.Fprintf(stdout, "Scheduled task %q registered: starts at your logon, restarts the agent on failure.\n", name)
	if runErr == nil {
		fmt.Fprintln(stdout, "The agent has been started. If one was already running, the new instance exits by itself (single-instance lock).")
	} else {
		fmt.Fprintln(stdout, "Could not start the task immediately; it will start at your next logon.")
	}
	fmt.Fprintln(stdout, "Uninstall with: winpod uninstall")
	return nil
}

// killInstalledProcesses terminates every process running the installed
// image, except the caller itself. `schtasks /end` is asynchronous and its
// propagation time varies wildly by environment (sub-second on Windows 10
// client, many seconds observed on Windows Server CI runners), so uninstall
// cannot rely on it: the image stays locked - and the agent stays alive -
// for as long as the scheduler takes. Uninstall is an explicit destructive
// action, so ending the installation's own processes is exactly what the
// user asked for. The launcher is killed alongside its child; once it is
// gone nothing respawns, so the loop converges.
func killInstalledProcesses(target string, selfPid int) {
	cleanTarget := filepath.Clean(target)
	for pass := 0; pass < 10; pass++ {
		procs, err := platformProcessList()
		if err != nil {
			return
		}
		victims := 0
		for _, p := range procs {
			if p.PID == selfPid || p.Path == "" {
				continue
			}
			if strings.EqualFold(filepath.Clean(p.Path), cleanTarget) {
				_ = exec.Command("taskkill", "/f", "/pid", strconv.Itoa(p.PID)).Run()
				victims++
			}
		}
		if victims == 0 {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func uninstallAutostart(stdout *os.File) error {
	// Best-effort stop of a running supervised instance before removal;
	// a missing task is not an error here.
	principal, perr := currentUserPrincipal()
	if perr == nil {
		name := taskName(principal)
		_ = schtasks("/end", "/tn", name)
		if err := schtasks("/delete", "/tn", name, "/f"); err != nil {
			fmt.Fprintln(stdout, "Note: no scheduled task found or removal failed; continuing with file cleanup.")
		}
	} else {
		fmt.Fprintln(stdout, "Note: cannot determine current user for task removal; continuing with file cleanup.")
	}
	target, err := installPath()
	if err == nil {
		// Stop whatever is still running the installed image. Self is
		// excluded: the self-uninstall case is handled below.
		selfPid := os.Getpid()
		killInstalledProcesses(target, selfPid)
		// A process cannot delete its own running image: when uninstall runs
		// from the installed copy itself, the remove below is guaranteed to
		// fail. Say so plainly instead of burning the retry loop and blaming
		// a hypothetical other instance.
		if self, serr := os.Executable(); serr == nil {
			self, _ = filepath.EvalSymlinks(self)
			if sameFile(self, target) {
				fmt.Fprintf(stdout, "The task is removed and will not start again.\n")
				fmt.Fprintf(stdout, "%s is the copy currently running this command and cannot delete itself - close it and remove the file manually.\n", target)
				fmt.Fprintln(stdout, "WinPod autostart uninstalled. Pairing state in the state directory is kept.")
				return nil
			}
		}
		// Even with the processes above actively terminated, the file lock
		// can outlive process death by a moment (kernel teardown, real-time
		// AV scanning the image). Give it a few seconds before concluding
		// the file cannot go.
		var rmErr error
		for attempt := 0; attempt < 20; attempt++ {
			rmErr = os.Remove(target)
			if rmErr == nil || os.IsNotExist(rmErr) {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		if rmErr != nil && !os.IsNotExist(rmErr) {
			fmt.Fprintf(stdout, "Could not remove %s (still running?): %v\n", target, rmErr)
			fmt.Fprintln(stdout, "The task is gone, so it will not start again - remove the file manually once closed.")
		} else {
			fmt.Fprintf(stdout, "Removed %s\n", target)
		}
	}
	fmt.Fprintln(stdout, "WinPod autostart uninstalled. Pairing state in the state directory is kept.")
	return nil
}
