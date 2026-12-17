package main

import (
	"testing"
	"time"
)

type fakeTrayPlatform struct {
	hiddenCalls    []bool
	connectedCalls []bool
}

func (f *fakeTrayPlatform) setConsoleHidden(hidden bool) {
	f.hiddenCalls = append(f.hiddenCalls, hidden)
}
func (f *fakeTrayPlatform) setTrayConnected(connected bool) {
	f.connectedCalls = append(f.connectedCalls, connected)
}

func (f *fakeTrayPlatform) lastHidden() (bool, bool) {
	if len(f.hiddenCalls) == 0 {
		return false, false
	}
	return f.hiddenCalls[len(f.hiddenCalls)-1], true
}

func TestDesiredHiddenTruthTable(t *testing.T) {
	cases := []struct {
		name                             string
		supervised, pairing, neverPaired bool
		startupDone                      bool
		override                         trayOverride
		want                             bool
	}{
		{"core case: supervised, settled, paired, auto", true, false, false, true, overrideAuto, true},
		{"pairing beats automatic hide", true, true, false, true, overrideAuto, false},
		{"pairing beats an explicit user hide", true, true, false, true, overrideHidden, false},
		{"pairing beats everything in manual mode too", false, true, false, true, overrideHidden, false},
		{"explicit show wins over automatic hide", true, false, false, true, overrideShown, false},
		{"explicit hide wins in supervised mode", true, false, false, true, overrideHidden, true},
		{"explicit hide wins in manual mode", false, false, false, true, overrideHidden, true},
		{"explicit hide wins before startup completes", true, false, false, false, overrideHidden, true},
		{"manual starts never auto-hide", false, false, false, true, overrideAuto, false},
		{"startup grace: no auto-hide before startupDone", true, false, false, false, overrideAuto, false},
		{"never-paired: no auto-hide even when settled", true, false, true, true, overrideAuto, false},
		{"never-paired does not trap the user: explicit hide still works", true, false, true, true, overrideHidden, true},
	}
	for _, c := range cases {
		got := desiredHidden(c.supervised, c.pairing, c.neverPaired, c.startupDone, c.override)
		if got != c.want {
			t.Errorf("%s: desiredHidden = %v, want %v", c.name, got, c.want)
		}
	}
}

func newTestTray(supervised, neverPaired bool) (*trayController, *fakeTrayPlatform) {
	fp := &fakeTrayPlatform{}
	c := newTrayController(fp, supervised, func() bool { return neverPaired }, nil, nil)
	return c, fp
}

func TestSupervisedAutoHidesAfterStartup(t *testing.T) {
	c, fp := newTestTray(true, false)
	c.startupComplete()
	hidden, called := fp.lastHidden()
	if !called || !hidden {
		t.Error("supervised agent must auto-hide after startup grace")
	}
}

func TestManualStartNeverAutoHides(t *testing.T) {
	c, fp := newTestTray(false, false)
	c.startupComplete()
	if len(fp.hiddenCalls) != 0 {
		t.Error("manual start must not auto-hide")
	}
}

func TestPairingPopsHiddenConsoleAndRehides(t *testing.T) {
	c, fp := newTestTray(true, false)
	c.startupComplete() // hides
	c.pairingRequest()
	hidden, _ := fp.lastHidden()
	if hidden {
		t.Error("pairing request must un-hide the console")
	}
	c.pairingDone()
	hidden, _ = fp.lastHidden()
	if !hidden {
		t.Error("supervised agent must re-hide once pairing resolves")
	}
}

func TestHideDemandDuringPairingOutlivesEpisode(t *testing.T) {
	c, fp := newTestTray(true, false)
	c.startupComplete() // hides
	c.pairingRequest()  // pops visible
	c.userToggle()      // user demands hide - suppressed while the episode runs
	hidden, _ := fp.lastHidden()
	if hidden {
		t.Error("attention must suppress even an explicit hide")
	}
	c.pairingDone()
	hidden, _ = fp.lastHidden()
	if !hidden {
		t.Error("the user's hide demand must take effect once the episode ends")
	}
}

func TestNeverPairedStaysVisible(t *testing.T) {
	c, fp := newTestTray(true, true) // zero clients paired
	c.startupComplete()
	if len(fp.hiddenCalls) != 0 {
		t.Error("never-paired agent must not hide - the first pairing needs the console")
	}
}

func TestAttentionWindowDecays(t *testing.T) {
	c, fp := newTestTray(true, false)
	c.startupComplete()
	now := time.Now()
	c.now = func() time.Time { return now }
	c.pairingRequest()
	// Abandoned pairing: the window passes without approval.
	now = now.Add(trayPairingAttention + time.Minute)
	c.syncIcon() // periodic sync re-evaluates
	hidden, _ := fp.lastHidden()
	if !hidden {
		t.Error("decayed attention window must release the console in supervised mode")
	}
}

func TestConnectedFollowsActivity(t *testing.T) {
	c, fp := newTestTray(true, false)
	c.syncIcon()
	if len(fp.connectedCalls) == 0 || fp.connectedCalls[len(fp.connectedCalls)-1] {
		t.Error("no activity yet - must read idle")
	}
	c.noteClientActivity()
	c.syncIcon()
	if !fp.connectedCalls[len(fp.connectedCalls)-1] {
		t.Error("recent activity must read connected")
	}
	// Activity older than the window decays to idle.
	c.connectedHint.Store(time.Now().Add(-trayConnectedWindow - time.Minute).UnixNano())
	if c.trayConnected() {
		t.Error("stale activity must not count as connected")
	}
}

func TestUserShowBeforePairingSurvivesCompletion(t *testing.T) {
	c, fp := newTestTray(true, false)
	c.startupComplete() // hides
	c.userToggle()      // user shows - before any pairing arrives
	c.pairingRequest()  // attention arrives while the console is already up
	c.pairingDone()
	hidden, _ := fp.lastHidden()
	if hidden {
		t.Error("console the user showed before pairing must not re-hide on completion")
	}
}

// The 2s sync tick must not defeat the startup grace: before startupComplete
// fires, no amount of ticking may hide even a supervised, paired console.
func TestStartupGraceSurvivesTicks(t *testing.T) {
	c, fp := newTestTray(true, false)
	for i := 0; i < 10; i++ {
		c.syncIcon()
	}
	if len(fp.hiddenCalls) != 0 {
		t.Error("sync ticks during the startup grace must not hide the console")
	}
	c.startupComplete()
	hidden, called := fp.lastHidden()
	if !called || !hidden {
		t.Error("once the grace elapses the supervised console must hide")
	}
}

// A manual-mode hide is a user decision: the periodic sync must not revert
// it, even though manual starts never auto-hide.
func TestManualToggleHideSurvivesSync(t *testing.T) {
	c, fp := newTestTray(false, false) // manual start, visible
	c.userToggle()                     // user hides it
	hidden, called := fp.lastHidden()
	if !called || !hidden {
		t.Fatal("the toggle itself must hide the console")
	}
	for i := 0; i < 5; i++ {
		c.syncIcon()
	}
	hidden, _ = fp.lastHidden()
	if !hidden {
		t.Error("periodic sync must not undo a user's explicit hide")
	}
	c.userToggle() // and back
	hidden, _ = fp.lastHidden()
	if hidden {
		t.Error("toggling again must bring the console back")
	}
}

// Even an explicit user hide loses to a live pairing request: hiding must
// never conceal a consent decision.
func TestPairingForcesVisibleOverUserHide(t *testing.T) {
	c, fp := newTestTray(false, false)
	c.userToggle() // explicit hide in manual mode
	c.pairingRequest()
	hidden, _ := fp.lastHidden()
	if hidden {
		t.Error("pairing must force even an explicitly hidden console visible")
	}
	c.pairingDone()
	hidden, _ = fp.lastHidden()
	if !hidden {
		t.Error("once the episode ends the user's hide decision is restored")
	}
}
