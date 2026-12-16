package main

import (
	"strings"
	"testing"
	"time"
)

type fakeChild struct {
	code    int
	runtime time.Duration
}

func (f fakeChild) run() (int, time.Duration) { return f.code, f.runtime }

func TestLauncherBackoffShape(t *testing.T) {
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second}
	for i, w := range want {
		if got := launcherBackoff(i + 1); got != w {
			t.Errorf("launcherBackoff(%d) = %s, want %s", i+1, got, w)
		}
	}
	for _, n := range []int{6, 7, 100} {
		if got := launcherBackoff(n); got != launcherMaxBackoff {
			t.Errorf("launcherBackoff(%d) = %s, want cap %s", n, got, launcherMaxBackoff)
		}
	}
}

func TestLauncherRestartsFailuresAndStopsOnClean(t *testing.T) {
	// Sequence: two crashes, then a clean exit - the launcher must restart
	// exactly twice and then end supervision.
	outcomes := []fakeChild{{1, time.Second}, {1, time.Second}, {0, time.Second}}
	spawns := 0
	var sleeps []time.Duration
	var logs []string
	runLauncherLoop(
		func() childProcess { spawns++; return outcomes[spawns-1] },
		func(d time.Duration) { sleeps = append(sleeps, d) },
		func(f string, a ...any) { logs = append(logs, f) },
	)
	if spawns != 3 {
		t.Errorf("expected 3 spawns (2 failures + final clean), got %d", spawns)
	}
	if len(sleeps) != 2 {
		t.Fatalf("expected 2 backoff sleeps, got %d", len(sleeps))
	}
	if sleeps[0] != 2*time.Second || sleeps[1] != 4*time.Second {
		t.Errorf("backoff progression wrong: %v", sleeps)
	}
	if !strings.Contains(strings.Join(logs, " "), "deliberately") {
		t.Error("deliberate stop must end supervision")
	}
}

func TestLauncherBackoffResetsAfterHealthyChild(t *testing.T) {
	// A child surviving the healthy threshold resets the failure count, so
	// the next crash starts at the minimum backoff again.
	outcomes := []fakeChild{
		{1, time.Second},                        // failure 1 -> 2s
		{1, time.Second},                        // failure 2 -> 4s
		{1, launcherHealthyAfter + time.Second}, // long-lived then crash -> resets -> 2s
		{0, time.Second},
	}
	spawns := 0
	var sleeps []time.Duration
	runLauncherLoop(
		func() childProcess { spawns++; return outcomes[spawns-1] },
		func(d time.Duration) { sleeps = append(sleeps, d) },
		func(string, ...any) {},
	)
	want := []time.Duration{2 * time.Second, 4 * time.Second, 2 * time.Second}
	if len(sleeps) != 3 {
		t.Fatalf("expected 3 sleeps, got %v", sleeps)
	}
	for i := range want {
		if sleeps[i] != want[i] {
			t.Errorf("sleep %d = %s, want %s (reset after healthy child)", i, sleeps[i], want[i])
		}
	}
}

func TestIsIntentionalStop(t *testing.T) {
	for _, code := range []int{0, int(0xC000013A), int(uint32(0xC000013A)), -1073741510} {
		if !isIntentionalStop(code) {
			t.Errorf("code %d (%#x) must count as deliberate stop", code, uint32(code))
		}
	}
	for _, code := range []int{1, -1, 2, 255} {
		if isIntentionalStop(code) {
			t.Errorf("code %d must count as failure", code)
		}
	}
}

func TestLauncherStopsOnConsoleCloseCode(t *testing.T) {
	// A child dying with STATUS_CONTROL_C_EXIT (console window closed) must
	// end supervision rather than trigger a respawn.
	outcomes := []fakeChild{{int(0xC000013A), 30 * time.Second}}
	spawns := 0
	runLauncherLoop(
		func() childProcess { spawns++; return outcomes[min(spawns-1, len(outcomes)-1)] },
		func(d time.Duration) {},
		func(string, ...any) {},
	)
	if spawns != 1 {
		t.Errorf("console-close exit must end supervision, spawns = %d", spawns)
	}
}
