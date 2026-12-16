package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

var (
	leaseAlice = rpcCaller{ClientID: "client_a", ClientName: "Alice"}
	leaseBob   = rpcCaller{ClientID: "client_b", ClientName: "Bob"}
)

func mustAcquire(t *testing.T, l *screenLease, caller rpcCaller, tool string, use screenUse) (func(), time.Duration) {
	t.Helper()
	release, ttl, conflict := l.acquire(caller, tool, use)
	if conflict != nil {
		t.Fatalf("acquire(%s, %s) conflicted with %+v, want success", caller.ClientID, tool, conflict)
	}
	if release == nil {
		t.Fatalf("acquire(%s, %s) returned a nil release", caller.ClientID, tool)
	}
	return release, ttl
}

func mustConflict(t *testing.T, l *screenLease, caller rpcCaller, tool string, use screenUse) *leaseConflict {
	t.Helper()
	release, _, conflict := l.acquire(caller, tool, use)
	if conflict == nil {
		if release != nil {
			release()
		}
		t.Fatalf("acquire(%s, %s) succeeded, want a conflict", caller.ClientID, tool)
	}
	return conflict
}

// Tools that do not touch the screen, and callers without an identity,
// never take the lease and never conflict with its owner.
func TestScreenLeaseNoScreenUseIsNoop(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	lease := newScreenLease(clock.now)

	release, ttl := mustAcquire(t, lease, leaseAlice, "pc_status", screenNone)
	if ttl != 0 {
		t.Errorf("screenNone ttl = %v, want 0", ttl)
	}
	release()
	if snap := lease.snapshot(""); snap != nil {
		t.Errorf("snapshot after screenNone = %+v, want nil (screen free)", snap)
	}

	release, ttl = mustAcquire(t, lease, rpcCaller{}, "pc_click", screenControl)
	if ttl != 0 {
		t.Errorf("anonymous caller ttl = %v, want 0", ttl)
	}
	release()
	if snap := lease.snapshot(""); snap != nil {
		t.Errorf("snapshot after anonymous acquire = %+v, want nil (screen free)", snap)
	}

	// A screenNone call from another client is not blocked by the owner.
	hold, _ := mustAcquire(t, lease, leaseAlice, "pc_click", screenControl)
	defer hold()
	release, _ = mustAcquire(t, lease, leaseBob, "pc_status", screenNone)
	release()
}

// A second client is rejected immediately while the owner's tool is still
// running, with the active tool named and a full-TTL retry hint.
func TestScreenLeaseConflictWhileInFlight(t *testing.T) {
	cases := []struct {
		name      string
		use       screenUse
		wantTTL   time.Duration
		wantRetry int64
	}{
		{"read hold", screenRead, screenLeaseReadTTL, screenLeaseReadTTL.Milliseconds()},
		{"control hold", screenControl, screenLeaseControlTTL, screenLeaseControlTTL.Milliseconds()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
			lease := newScreenLease(clock.now)

			release, ttl := mustAcquire(t, lease, leaseAlice, "pc_screenshot", tc.use)
			defer release()
			if ttl != tc.wantTTL {
				t.Errorf("acquire ttl = %v, want %v", ttl, tc.wantTTL)
			}

			conflict := mustConflict(t, lease, leaseBob, "pc_click", screenControl)
			if conflict.OwnerID != leaseAlice.ClientID || conflict.OwnerName != "Alice" {
				t.Errorf("conflict owner = %q/%q, want Alice (%s)", conflict.OwnerName, conflict.OwnerID, leaseAlice.ClientID)
			}
			if !conflict.InFlight {
				t.Error("conflict InFlight = false, want true while the tool runs")
			}
			if conflict.ActiveTool != "pc_screenshot" {
				t.Errorf("conflict ActiveTool = %q, want pc_screenshot", conflict.ActiveTool)
			}
			if conflict.RetryAfterMs != tc.wantRetry {
				t.Errorf("conflict RetryAfterMs = %d, want %d", conflict.RetryAfterMs, tc.wantRetry)
			}
		})
	}
}

// After the owner's tool finishes, the lease is held idle for its TTL and
// the retry hint counts down to the expiry.
func TestScreenLeaseConflictWhileIdle(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	lease := newScreenLease(clock.now)

	release, _ := mustAcquire(t, lease, leaseAlice, "pc_get_tree", screenRead)
	release()

	clock.t = clock.t.Add(4 * time.Second)
	conflict := mustConflict(t, lease, leaseBob, "pc_click", screenControl)
	if conflict.InFlight {
		t.Error("conflict InFlight = true, want false once the tool finished")
	}
	if conflict.ActiveTool != "" {
		t.Errorf("conflict ActiveTool = %q, want empty while idle", conflict.ActiveTool)
	}
	if want := int64(6000); conflict.RetryAfterMs != want {
		t.Errorf("conflict RetryAfterMs = %d, want %d (10s TTL minus 4s elapsed)", conflict.RetryAfterMs, want)
	}

	// The hint rounds up so a client that waits it out finds the lease free,
	// and never reports zero while the lease is still held.
	clock.t = clock.t.Add(5999*time.Millisecond + 500*time.Microsecond)
	conflict = mustConflict(t, lease, leaseBob, "pc_click", screenControl)
	if conflict.RetryAfterMs != 1 {
		t.Errorf("conflict RetryAfterMs = %d, want 1 in the last half millisecond", conflict.RetryAfterMs)
	}
}

// An idle lease expires exactly at its TTL boundary, not before.
func TestScreenLeaseIdleExpiryBoundary(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	lease := newScreenLease(clock.now)

	release, _ := mustAcquire(t, lease, leaseAlice, "pc_get_tree", screenRead)
	release()

	clock.t = clock.t.Add(screenLeaseReadTTL - time.Millisecond)
	mustConflict(t, lease, leaseBob, "pc_click", screenControl)

	clock.t = clock.t.Add(time.Millisecond)
	release, _ = mustAcquire(t, lease, leaseBob, "pc_click", screenControl)
	release()
	if snap := lease.snapshot(leaseAlice.ClientID); snap == nil || snap.Owner != "Bob" {
		t.Errorf("snapshot after expiry takeover = %+v, want Bob as owner", snap)
	}
}

// A lease with a tool still running never expires, however long it takes.
func TestScreenLeaseInFlightNeverExpires(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	lease := newScreenLease(clock.now)

	release, _ := mustAcquire(t, lease, leaseAlice, "pc_click", screenControl)
	defer release()

	clock.t = clock.t.Add(time.Hour)
	conflict := mustConflict(t, lease, leaseBob, "pc_screenshot", screenRead)
	if !conflict.InFlight {
		t.Error("conflict InFlight = false after an hour, want true while the tool runs")
	}
}

// The owner may run overlapping screen tools; the lease stays in flight
// until every acquire has been released.
func TestScreenLeaseSameClientReacquire(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	lease := newScreenLease(clock.now)

	first, _ := mustAcquire(t, lease, leaseAlice, "pc_screenshot", screenRead)
	second, _ := mustAcquire(t, lease, leaseAlice, "pc_get_tree", screenRead)

	first()
	conflict := mustConflict(t, lease, leaseBob, "pc_click", screenControl)
	if !conflict.InFlight {
		t.Error("lease went idle after one of two releases, want still in flight")
	}
	if conflict.ActiveTool != "pc_get_tree" {
		t.Errorf("conflict ActiveTool = %q, want the latest tool pc_get_tree", conflict.ActiveTool)
	}

	second()
	conflict = mustConflict(t, lease, leaseBob, "pc_click", screenControl)
	if conflict.InFlight {
		t.Error("lease still in flight after both releases, want idle hold")
	}
}

// Releasing twice is harmless: it neither frees another acquire early nor
// resurrects a lease that was cleared underneath it.
func TestScreenLeaseReleaseIdempotent(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	lease := newScreenLease(clock.now)

	first, _ := mustAcquire(t, lease, leaseAlice, "pc_screenshot", screenRead)
	second, _ := mustAcquire(t, lease, leaseAlice, "pc_get_tree", screenRead)
	first()
	first()
	if snap := lease.snapshot(""); snap == nil || !snap.InFlight {
		t.Errorf("snapshot after double release = %+v, want still in flight for the second acquire", snap)
	}
	second()

	// A release that arrives after revocation must not disturb the next owner.
	stale, _ := mustAcquire(t, lease, leaseAlice, "pc_click", screenControl)
	lease.clearOwner(leaseAlice.ClientID)
	hold, _ := mustAcquire(t, lease, leaseBob, "pc_click", screenControl)
	defer hold()
	stale()
	if snap := lease.snapshot(""); snap == nil || snap.Owner != "Bob" || !snap.InFlight {
		t.Errorf("snapshot after stale release = %+v, want Bob still in flight", snap)
	}
}

// Once a client has driven the screen, its later read-only steps keep the
// longer control TTL so think time between steps stays covered.
func TestScreenLeaseControlUpgradesTTL(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	lease := newScreenLease(clock.now)

	release, ttl := mustAcquire(t, lease, leaseAlice, "pc_screenshot", screenRead)
	if ttl != screenLeaseReadTTL {
		t.Errorf("read ttl = %v, want %v", ttl, screenLeaseReadTTL)
	}
	release()

	release, ttl = mustAcquire(t, lease, leaseAlice, "pc_click", screenControl)
	if ttl != screenLeaseControlTTL {
		t.Errorf("control ttl = %v, want %v", ttl, screenLeaseControlTTL)
	}
	release()

	release, ttl = mustAcquire(t, lease, leaseAlice, "pc_screenshot", screenRead)
	if ttl != screenLeaseControlTTL {
		t.Errorf("read ttl after control = %v, want upgraded %v", ttl, screenLeaseControlTTL)
	}
	release()

	// The idle hold really lasts the control TTL, not the read TTL.
	clock.t = clock.t.Add(screenLeaseReadTTL + time.Second)
	mustConflict(t, lease, leaseBob, "pc_click", screenControl)
	clock.t = clock.t.Add(screenLeaseControlTTL - screenLeaseReadTTL)
	release, _ = mustAcquire(t, lease, leaseBob, "pc_screenshot", screenRead)
	release()
}

// Each finish pushes the idle expiry out by the current TTL, so the
// expiry only ever moves later while the owner keeps working.
func TestScreenLeaseExpiryOnlyExtends(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	lease := newScreenLease(clock.now)

	control, _ := mustAcquire(t, lease, leaseAlice, "pc_click", screenControl)
	read, _ := mustAcquire(t, lease, leaseAlice, "pc_screenshot", screenRead)
	control() // expiry: start + 30s
	clock.t = clock.t.Add(25 * time.Second)
	read() // hasControl keeps the 30s TTL, so expiry moves to start + 55s

	snap := lease.snapshot("")
	if snap == nil || snap.ExpiresInMs == nil {
		t.Fatalf("snapshot = %+v, want an idle lease with an expiry", snap)
	}
	// The second finish landed 25s in with the control TTL, so the expiry
	// is the later of the two: 30s from the second finish.
	if want := screenLeaseControlTTL.Milliseconds(); *snap.ExpiresInMs != want {
		t.Errorf("ExpiresInMs = %d, want %d", *snap.ExpiresInMs, want)
	}
}

// clear drops the lease outright; clearOwner only drops its owner's.
func TestScreenLeaseClearAndClearOwner(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	lease := newScreenLease(clock.now)

	hold, _ := mustAcquire(t, lease, leaseAlice, "pc_click", screenControl)
	lease.clearOwner(leaseBob.ClientID)
	lease.clearOwner("")
	mustConflict(t, lease, leaseBob, "pc_screenshot", screenRead)

	lease.clearOwner(leaseAlice.ClientID)
	release, _ := mustAcquire(t, lease, leaseBob, "pc_screenshot", screenRead)
	release()
	hold() // stale release after clearOwner: must not resurrect Alice

	lease.clear()
	if snap := lease.snapshot(""); snap != nil {
		t.Errorf("snapshot after clear = %+v, want nil (screen free)", snap)
	}
	release, _ = mustAcquire(t, lease, leaseAlice, "pc_click", screenControl)
	release()
}

// Snapshots describe the owner, the viewer's relationship to it, and
// whether the lease is in flight or counting down.
func TestScreenLeaseSnapshot(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	lease := newScreenLease(clock.now)

	if snap := lease.snapshot(leaseAlice.ClientID); snap != nil {
		t.Errorf("snapshot of a free screen = %+v, want nil", snap)
	}

	release, _ := mustAcquire(t, lease, leaseAlice, "pc_click", screenControl)
	snap := lease.snapshot(leaseAlice.ClientID)
	if snap == nil {
		t.Fatal("snapshot while in flight = nil, want the active lease")
	}
	if snap.Owner != "Alice" || !snap.InFlight || snap.ActiveTool != "pc_click" {
		t.Errorf("in-flight snapshot = %+v, want Alice running pc_click", snap)
	}
	if snap.Mine == nil || !*snap.Mine {
		t.Errorf("snapshot Mine for the owner = %v, want true", snap.Mine)
	}
	if snap.ExpiresInMs != nil {
		t.Errorf("in-flight ExpiresInMs = %d, want nil", *snap.ExpiresInMs)
	}

	snap = lease.snapshot(leaseBob.ClientID)
	if snap == nil || snap.Mine == nil || *snap.Mine {
		t.Errorf("snapshot Mine for another client = %+v, want false", snap)
	}
	snap = lease.snapshot("")
	if snap == nil || snap.Mine != nil {
		t.Errorf("snapshot Mine for an anonymous viewer = %+v, want nil", snap)
	}

	release()
	clock.t = clock.t.Add(10 * time.Second)
	snap = lease.snapshot(leaseBob.ClientID)
	if snap == nil {
		t.Fatal("idle snapshot = nil, want the held lease")
	}
	if snap.InFlight || snap.ActiveTool != "" {
		t.Errorf("idle snapshot = %+v, want not in flight with no active tool", snap)
	}
	if snap.ExpiresInMs == nil || *snap.ExpiresInMs != 20000 {
		t.Errorf("idle ExpiresInMs = %v, want 20000 (30s control TTL minus 10s)", snap.ExpiresInMs)
	}

	clock.t = clock.t.Add(20 * time.Second)
	if snap := lease.snapshot(""); snap != nil {
		t.Errorf("snapshot after idle expiry = %+v, want nil (screen free)", snap)
	}
}

func TestScreenLeaseDisplayName(t *testing.T) {
	long := strings.Repeat("a", maxOwnerNameRunes+1)
	exact := strings.Repeat("b", maxOwnerNameRunes)
	wide := strings.Repeat("界", maxOwnerNameRunes+5)
	cases := []struct {
		name   string
		caller rpcCaller
		want   string
	}{
		{"plain name", rpcCaller{ClientID: "id", ClientName: "Alice"}, "Alice"},
		{"name is trimmed", rpcCaller{ClientID: "id", ClientName: "  Alice  "}, "Alice"},
		{"blank name falls back to id", rpcCaller{ClientID: "client_x", ClientName: "   "}, "client_x"},
		{"empty name falls back to id", rpcCaller{ClientID: "client_x"}, "client_x"},
		{"exactly at the limit", rpcCaller{ClientID: "id", ClientName: exact}, exact},
		{"one rune over truncates", rpcCaller{ClientID: "id", ClientName: long}, strings.Repeat("a", maxOwnerNameRunes) + "…"},
		{"truncation counts runes not bytes", rpcCaller{ClientID: "id", ClientName: wide}, strings.Repeat("界", maxOwnerNameRunes) + "…"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.caller.displayName(); got != tc.want {
				t.Errorf("displayName() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestScreenLeaseFormatConflictMessage(t *testing.T) {
	cases := []struct {
		name     string
		conflict leaseConflict
		want     string
	}{
		{
			"in flight with tool",
			leaseConflict{OwnerName: "Alice", InFlight: true, ActiveTool: "pc_click"},
			"Another client (Alice) is currently using the PC screen (pc_click).",
		},
		{
			"in flight without tool",
			leaseConflict{OwnerName: "Alice", InFlight: true},
			"Another client (Alice) is currently using the PC screen.",
		},
		{
			"idle under a second rounds up",
			leaseConflict{OwnerName: "Alice", RetryAfterMs: 1},
			"Another client (Alice) holds the PC screen lease for 1s more.",
		},
		{
			"idle exactly one second",
			leaseConflict{OwnerName: "Alice", RetryAfterMs: 1000},
			"Another client (Alice) holds the PC screen lease for 1s more.",
		},
		{
			"idle just over a second rounds up",
			leaseConflict{OwnerName: "Alice", RetryAfterMs: 1001},
			"Another client (Alice) holds the PC screen lease for 2s more.",
		},
		{
			"idle full control TTL",
			leaseConflict{OwnerName: "Alice", RetryAfterMs: 30000},
			"Another client (Alice) holds the PC screen lease for 30s more.",
		},
		{
			"idle zero still says a second",
			leaseConflict{OwnerName: "Alice", RetryAfterMs: 0},
			"Another client (Alice) holds the PC screen lease for 1s more.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatConflictMessage(&tc.conflict); got != tc.want {
				t.Errorf("formatConflictMessage() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestScreenLeaseCallerContext(t *testing.T) {
	if _, ok := callerFromContext(context.Background()); ok {
		t.Error("callerFromContext on a bare context reported a caller")
	}
	ctx := withCaller(context.Background(), leaseAlice)
	got, ok := callerFromContext(ctx)
	if !ok || got != leaseAlice {
		t.Errorf("callerFromContext = %+v, %v; want Alice, true", got, ok)
	}
	ctx = withCaller(context.Background(), rpcCaller{ClientName: "No ID"})
	if _, ok := callerFromContext(ctx); ok {
		t.Error("callerFromContext accepted a caller with no client ID")
	}
}
