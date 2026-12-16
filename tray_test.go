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
		supervised, attention, manualShow, want bool
	}{
		{true, false, false, true},   // the core case: supervised, nothing going on
		{true, true, false, false},   // attention always wins
		{true, false, true, false},   // user override wins
		{true, true, true, false},    // both visible reasons agree
		{false, false, false, false}, // manual starts never auto-hide
		{false, true, false, false},
		{false, false, true, false},
	}
	for i, c := range cases {
		if got := desiredHidden(c.supervised, c.attention, c.manualShow); got != c.want {
			t.Errorf("case %d: desiredHidden(%v,%v,%v) = %v, want %v", i, c.supervised, c.attention, c.manualShow, got, c.want)
		}
	}
}

func newTestTray(supervised, neverPaired bool) (*trayController, *fakeTrayPlatform) {
	fp := &fakeTrayPlatform{}
	c := newTrayController(fp, supervised, func() bool { return neverPaired })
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

func TestUserShowSurvivesPairingCompletion(t *testing.T) {
	c, fp := newTestTray(true, false)
	c.startupComplete() // hides
	c.pairingRequest()  // shows
	c.userToggle()      // user hides manually
	c.userToggle()      // user shows again - manualShow set
	c.pairingDone()
	hidden, _ := fp.lastHidden()
	if hidden {
		t.Error("console the user explicitly opened must not auto-hide after pairing")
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
