package main

// The launcher is the actual supervisor. It exists because empirically the
// Task Scheduler's RestartOnFailure does not restart per-user interactive
// tasks at all - not for crashes, not for non-zero exits, not for kills. The
// task therefore starts `winpod --launcher`, and the launcher runs the real
// agent (`winpod --supervised`), waits for it, and restarts it with backoff
// whenever it exits abnormally.
//
// Exit semantics:
//   - child exits 0, or dies with STATUS_CONTROL_C_EXIT (0xC000013A - the
//     code every console process gets when the user closes the console
//     window or presses Ctrl+C): supervision ends. Intentional stops stay
//     stopped. Treating the control-exit code as intentional also closes a
//     race: console-close termination is non-zero, so without it the
//     launcher would respawn the child in its own death window and orphan
//     an agent the user explicitly stopped.
//   - child exits any other non-zero code (crash, watchdog give-up, forced
//     kill): restarted after a backoff that doubles from 2s up to a 60s
//     cap. The backoff resets once a child has survived two minutes, so a
//     crash-looping agent costs one cheap relaunch per minute rather than
//     a hot loop.
//   - the instance-lock exit is just another non-zero exit: if the user
//     started an agent manually, the supervised child keeps losing the lock
//     and retrying - and takes over automatically when the manual one
//     closes. Self-healing rather than a failure mode.
//
// Because the launcher re-invokes the binary by path for every child, a
// binary replaced in place (update) is picked up by the next restart
// naturally.

import (
	"fmt"
	"os"
	"os/exec"
	"time"
)

const (
	launcherArg          = "--launcher"
	launcherMinBackoff   = 2 * time.Second
	launcherMaxBackoff   = 60 * time.Second
	launcherHealthyAfter = 2 * time.Minute
)

// statusControlCExit is the exit code Windows gives a process terminated by
// a console control event (window close, Ctrl+C, Ctrl+Break). Exit codes are
// uint32 on the wire; comparing after uint32 conversion covers both the
// zero-extended and the sign-extended representation.
const statusControlCExit = 0xC000013A

// isIntentionalStop reports whether the child's exit means the user stopped
// it deliberately rather than the agent failing.
func isIntentionalStop(exitCode int) bool {
	return exitCode == 0 || uint32(exitCode) == statusControlCExit
}

func hasLauncherArg(args []string) bool {
	for _, a := range args {
		if a == launcherArg {
			return true
		}
	}
	return false
}

// childProcess is the seam the tests drive: start a child, report how long it
// lived and its exit code (0 for clean).
type childProcess interface {
	run() (exitCode int, runtime time.Duration)
}

type realChild struct {
	self string
}

func (c realChild) run() (int, time.Duration) {
	cmd := exec.Command(c.self, supervisedArg)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	start := time.Now()
	err := cmd.Run()
	runtime := time.Since(start)
	if err == nil {
		return 0, runtime
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		return exitErr.ExitCode(), runtime
	}
	// Could not even start the child (binary missing, permissions):
	// treat as a failure worth backing off for.
	fmt.Fprintf(os.Stderr, "launcher: cannot start agent: %v\n", err)
	return -1, runtime
}

// launcherBackoff computes the next wait, exported shape for tests.
func launcherBackoff(consecutiveFailures int) time.Duration {
	wait := launcherMinBackoff
	for i := 1; i < consecutiveFailures; i++ {
		wait *= 2
		if wait >= launcherMaxBackoff {
			return launcherMaxBackoff
		}
	}
	if wait > launcherMaxBackoff {
		return launcherMaxBackoff
	}
	return wait
}

// runLauncherLoop is the testable core: it consumes children from spawn until
// one exits cleanly, sleeping via the injected sleeper.
func runLauncherLoop(spawn func() childProcess, sleep func(time.Duration), logf func(string, ...any)) {
	consecutiveFailures := 0
	for {
		child := spawn()
		code, runtime := child.run()
		if isIntentionalStop(code) {
			logf("launcher: agent stopped deliberately (code %d), supervision ends", code)
			return
		}
		if runtime >= launcherHealthyAfter {
			consecutiveFailures = 0
		}
		consecutiveFailures++
		wait := launcherBackoff(consecutiveFailures)
		logf("launcher: agent exited with code %d after %s; restarting in %s", code, runtime.Round(time.Second), wait)
		sleep(wait)
	}
}

func runLauncher() {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "launcher: cannot resolve own path: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("WinPod launcher: supervising the agent (close this window to stop both)")
	runLauncherLoop(
		func() childProcess { return realChild{self: self} },
		time.Sleep,
		func(format string, args ...any) { fmt.Printf(format+"\n", args...) },
	)
}
