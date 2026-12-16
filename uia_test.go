package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeUITreeOps struct {
	root       *uiRawNode
	walked     int
	truncated  bool
	err        error
	hwndForPID map[int]uintptr
	fgHWND     uintptr
}

func (f *fakeUITreeOps) Tree(hwnd uintptr, depth, nodeLimit int) (*uiRawNode, int, bool, error) {
	return f.root, f.walked, f.truncated, f.err
}
func (f *fakeUITreeOps) ResolveHWND(pid int) (uintptr, bool) {
	h, ok := f.hwndForPID[pid]
	return h, ok
}
func (f *fakeUITreeOps) ForegroundHWND() uintptr { return f.fgHWND }

func uiFixture() *fakeUITreeOps {
	return &fakeUITreeOps{
		root: &uiRawNode{
			Name: "Editor", ControlTypeID: 50032, Enabled: true,
			Bounds: &[4]int{100, 100, 900, 700},
			Children: []uiRawNode{
				{ControlTypeID: 50037, ClassName: "TitleBar", Enabled: true},
				{
					Name: "File", ControlTypeID: 50009, Enabled: true,
					Children: []uiRawNode{
						{Name: "Save", AutomationID: "cmdSave", ControlTypeID: 50011, Enabled: true, Focusable: true, Bounds: &[4]int{10, 30, 90, 56}},
						{Name: "Print", AutomationID: "cmdPrint", ControlTypeID: 50011, Enabled: false},
					},
				},
				{Name: "Document body with a very long text", ControlTypeID: 50030, Enabled: true, Focusable: true, Offscreen: true},
			},
		},
		walked:     6,
		hwndForPID: map[int]uintptr{1234: 0xbeef},
		fgHWND:     0xcafe,
	}
}

func callUITree(t *testing.T, ops uiTreeOps, args map[string]any) (map[string]any, error) {
	t.Helper()
	res, err := backendUITree(context.Background(), args, ops)
	if err != nil {
		return nil, err
	}
	return decode(t, string(res)), nil
}

func TestUITreeShapeAndMetadata(t *testing.T) {
	out, err := callUITree(t, uiFixture(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if out["target"] != "foreground window" || out["nodes"] != 6.0 || out["truncated"] != false {
		t.Fatalf("metadata: %v", out)
	}
	if _, ok := out["warning"]; !ok {
		t.Fatal("snapshot ephemerality warning missing")
	}
	root := out["root"].(map[string]any)
	if root["control_type"] != "window" || root["path"] != "0" {
		t.Fatalf("root: %v", root)
	}
	children := root["children"].([]any)
	if len(children) != 3 {
		t.Fatalf("children: %d", len(children))
	}
	menu := children[1].(map[string]any)
	if menu["control_type"] != "menu" || menu["path"] != "0/1" {
		t.Fatalf("menu: %v", menu)
	}
	save := menu["children"].([]any)[0].(map[string]any)
	if save["name"] != "Save" || save["automation_id"] != "cmdSave" || save["control_type"] != "menuitem" {
		t.Fatalf("save node: %v", save)
	}
	bounds := save["bounds"].([]any)
	if len(bounds) != 4 || bounds[0] != 10.0 || bounds[3] != 56.0 {
		t.Fatalf("save bounds: %v", bounds)
	}
	if save["focusable"] != true || save["enabled"] != true {
		t.Fatalf("save state: %v", save)
	}
	printer := menu["children"].([]any)[1].(map[string]any)
	if printer["enabled"] != false {
		t.Fatalf("disabled control must report enabled:false: %v", printer)
	}
	doc := children[2].(map[string]any)
	if doc["offscreen"] != true {
		t.Fatalf("offscreen flag: %v", doc)
	}
}

func TestUITreeTargeting(t *testing.T) {
	ops := uiFixture()

	out, err := callUITree(t, ops, map[string]any{"pid": 1234.0})
	if err != nil || out["target"] != "pid 1234" {
		t.Fatalf("pid targeting: %v %v", out, err)
	}
	out, err = callUITree(t, ops, map[string]any{"handle": "0xbeef"})
	if err != nil || !strings.HasPrefix(out["target"].(string), "handle") {
		t.Fatalf("handle targeting: %v %v", out, err)
	}
	if _, err := callUITree(t, ops, map[string]any{"pid": 9999.0}); err == nil {
		t.Fatal("unknown pid accepted")
	}
	if _, err := callUITree(t, ops, map[string]any{"handle": "not-a-handle"}); err == nil {
		t.Fatal("garbage handle accepted")
	}
	if _, err := callUITree(t, ops, map[string]any{"handle": "0x0"}); err == nil {
		t.Fatal("zero handle accepted")
	}
	opsNoFG := uiFixture()
	opsNoFG.fgHWND = 0
	if _, err := callUITree(t, opsNoFG, map[string]any{}); err == nil {
		t.Fatal("missing foreground window accepted")
	}
}

func TestUITreeValidationAndTruncation(t *testing.T) {
	ops := uiFixture()
	if _, err := callUITree(t, ops, map[string]any{"max_depth": 0.0}); err == nil {
		t.Fatal("max_depth 0 accepted")
	}
	if _, err := callUITree(t, ops, map[string]any{"max_nodes": 0.0}); err == nil {
		t.Fatal("max_nodes 0 accepted")
	}
	ops.truncated = true
	out, err := callUITree(t, ops, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if out["truncated"] != true || !strings.Contains(out["warning"].(string), "incomplete") {
		t.Fatalf("truncation warning: %v", out["warning"])
	}
}

func TestUIFindMatching(t *testing.T) {
	ops := uiFixture()
	find := func(args map[string]any) map[string]any {
		res, err := backendUIFind(context.Background(), args, ops)
		if err != nil {
			t.Fatal(err)
		}
		return decode(t, string(res))
	}

	out := find(map[string]any{"name": "save"})
	if out["count"] != 1.0 {
		t.Fatalf("name find: %v", out)
	}
	m := out["matches"].([]any)[0].(map[string]any)
	if m["path"] != "0/1/0" || m["automation_id"] != "cmdSave" {
		t.Fatalf("match: %v", m)
	}
	if _, has := m["children"]; has {
		t.Fatal("flat matches must not carry children")
	}

	out = find(map[string]any{"control_type": "menuitem"})
	if out["count"] != 2.0 {
		t.Fatalf("control_type find: %v", out)
	}
	out = find(map[string]any{"automation_id": "CMDPRINT"})
	if out["count"] != 1.0 {
		t.Fatalf("automation_id is case-insensitive exact: %v", out)
	}
	out = find(map[string]any{"name": "zzz-no-such-control"})
	if out["count"] != 0.0 {
		t.Fatalf("empty result: %v", out)
	}
	if matches := out["matches"].([]any); len(matches) != 0 {
		t.Fatalf("matches must be an empty array, not null: %v", matches)
	}

	if _, err := backendUIFind(context.Background(), map[string]any{}, ops); err == nil {
		t.Fatal("find with no criteria accepted")
	}
}

func TestUIToolClassification(t *testing.T) {
	for _, tool := range []string{"pc_ui_tree", "pc_ui_find"} {
		spec, ok := toolActions[tool]
		if !ok || spec.capability != scopeUI || spec.mutating {
			t.Fatalf("%s spec = %+v", tool, spec)
		}
		if capabilityAllowed(scopeRead, spec.capability) {
			t.Fatalf("legacy pc:read must not reach %s: the tree exposes off-screen content", tool)
		}
		if capabilityAllowed("pc:screen", spec.capability) {
			t.Fatalf("pc:screen alone must not reach %s", tool)
		}
		if !capabilityAllowed("pc:ui", spec.capability) || !capabilityAllowed(scopeControl, spec.capability) {
			t.Fatalf("pc:ui and the control umbrella must reach %s", tool)
		}
	}
}

// --- Gate tests: hung-app bound, response-size cap, password masking ---

// blockingUITreeOps simulates a hung target: the walk never returns.
type blockingUITreeOps struct {
	*fakeUITreeOps
	unblock chan struct{}
	started chan struct{}
}

func (b *blockingUITreeOps) Tree(hwnd uintptr, depth, nodeLimit int) (*uiRawNode, int, bool, error) {
	close(b.started)
	<-b.unblock
	return nil, 0, false, nil
}

func newBlockingOps() *blockingUITreeOps {
	return &blockingUITreeOps{
		fakeUITreeOps: uiFixture(),
		unblock:       make(chan struct{}),
		started:       make(chan struct{}),
	}
}

func withShortUITimeout(t *testing.T) {
	t.Helper()
	old := uiTreeWalkTimeout
	uiTreeWalkTimeout = 50 * time.Millisecond
	t.Cleanup(func() {
		uiTreeWalkTimeout = old
		// Tests share the global walk bookkeeping. Blocking fakes are
		// released by test defers before cleanups run, so their walks
		// repay the leak count by themselves; wait for that instead of
		// zeroing the counter, which would corrupt the invariant when a
		// late repayment lands after the reset.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && uiWalksAbandoned.Load() != 0 {
			time.Sleep(5 * time.Millisecond)
		}
		uiWalksInFlight = sync.Map{}
		uiWalksAbandoned.Store(0)
	})
}

// A hung target produces a bounded uia_timeout error instead of blocking
// the caller forever.
func TestUITreeHungTargetTimesOut(t *testing.T) {
	withShortUITimeout(t)
	ops := newBlockingOps()
	defer close(ops.unblock)
	start := time.Now()
	_, err := backendUITree(context.Background(), map[string]any{}, ops)
	if err == nil {
		t.Fatal("hung target must error")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("call blocked %v despite the walk bound", elapsed)
	}
	be, ok := err.(*backendError)
	if !ok || be.Code != "uia_timeout" {
		t.Fatalf("want uia_timeout, got %v", err)
	}
	if !strings.Contains(be.Msg, "hung") {
		t.Fatalf("timeout message should name the cause: %v", be.Msg)
	}
}

// While a walk is stuck inside a hung window, retrying the same window
// fails fast instead of leaking another thread per retry.
func TestUITreeHungWindowRefusesRetry(t *testing.T) {
	withShortUITimeout(t)
	ops := newBlockingOps()
	defer close(ops.unblock)
	if _, err := backendUITree(context.Background(), map[string]any{}, ops); err == nil {
		t.Fatal("first walk should time out")
	}
	// The first walk is abandoned but still blocked inside the fake. A
	// retry of the same window must fail fast with uia_busy.
	start := time.Now()
	_, err := backendUITree(context.Background(), map[string]any{}, ops)
	if err == nil {
		t.Fatal("retry must error")
	}
	if elapsed := time.Since(start); elapsed >= uiTreeWalkTimeout {
		t.Fatalf("retry waited %v; in-flight guard should fail fast", elapsed)
	}
	if be, ok := err.(*backendError); !ok || be.Code != "uia_busy" {
		t.Fatalf("want uia_busy, got %v", err)
	}
	// Exactly one thread leaked despite two attempts.
	if n := uiWalksAbandoned.Load(); n != 1 {
		t.Fatalf("abandoned count: %d, want 1", n)
	}
}

// A walk that finishes after the caller gave up repays its leak count.
func TestUITreeLateCompletionRepaysLeak(t *testing.T) {
	withShortUITimeout(t)
	ops := newBlockingOps()
	if _, err := backendUITree(context.Background(), map[string]any{}, ops); err == nil {
		t.Fatal("walk should time out")
	}
	if n := uiWalksAbandoned.Load(); n != 1 {
		t.Fatalf("abandoned before completion: %d, want 1", n)
	}
	close(ops.unblock)
	// The walk goroutine repays asynchronously; give it a moment.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if uiWalksAbandoned.Load() == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("late completion did not repay the leak count")
}

// Reaching the leaked-thread cap refuses new walks honestly.
func TestUITreeAbandonedCapRefusesWalks(t *testing.T) {
	withShortUITimeout(t)
	uiWalksAbandoned.Store(uiMaxAbandonedWalks)
	_, err := backendUITree(context.Background(), map[string]any{}, uiFixture())
	if err == nil {
		t.Fatal("walk at the leak cap must error")
	}
	if be, ok := err.(*backendError); !ok || be.Code != "uia_unavailable" {
		t.Fatalf("want uia_unavailable, got %v", err)
	}
}

// Cancellation while a walk is stuck abandons it honestly instead of
// returning a stale result later.
func TestUITreeCancellationAbandons(t *testing.T) {
	withShortUITimeout(t)
	ops := newBlockingOps()
	defer close(ops.unblock)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-ops.started
		cancel()
	}()
	_, err := backendUITree(ctx, map[string]any{}, ops)
	if err == nil {
		t.Fatal("cancelled walk must error")
	}
	if be, ok := err.(*backendError); !ok || be.Code != "request_cancelled" {
		t.Fatalf("want request_cancelled, got %v", err)
	}
}

// Password fields expose existence and bounds but never their name, even
// when an application puts sensitive text into the element Name.
func TestUITreePasswordNameMasked(t *testing.T) {
	ops := uiFixture()
	ops.root.Children[2].Password = true
	ops.root.Children[2].Name = "hunter2-secret"
	out, err := callUITree(t, ops, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%v", out), "hunter2-secret") {
		t.Fatal("password node name leaked into the response")
	}
	doc := out["root"].(map[string]any)["children"].([]any)[2].(map[string]any)
	if doc["password"] != true {
		t.Fatal("password flag missing")
	}
	if _, present := doc["name"]; present {
		t.Fatalf("password node must omit name entirely, got %v", doc["name"])
	}
	if doc["control_type"] != "document" {
		t.Fatal("non-sensitive fields must survive masking")
	}
}

// Automation ids and class names are truncated like names.
func TestUITreeLongFieldsTruncated(t *testing.T) {
	ops := uiFixture()
	long := strings.Repeat("a", maxUINodeTextLength+50)
	ops.root.AutomationID = long
	ops.root.ClassName = long
	out, err := callUITree(t, ops, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	root := out["root"].(map[string]any)
	for _, field := range []string{"automation_id", "class_name"} {
		v, ok := root[field].(string)
		if !ok {
			t.Fatalf("%s missing", field)
		}
		if len([]rune(v)) > maxUINodeTextLength+1 { // +1 for the ellipsis
			t.Fatalf("%s not truncated: %d runes", field, len([]rune(v)))
		}
	}
}

// A response exceeding max_bytes is pruned deepest-first with honest
// metadata instead of shipping an unbounded payload.
func TestUITreeResponseSizeCap(t *testing.T) {
	ops := uiFixture()
	// Build a deep wide tree with long names so it exceeds a small cap.
	deep := ops.root
	for level := 0; level < 6; level++ {
		children := make([]uiRawNode, 4)
		for i := range children {
			children[i] = uiRawNode{
				Name:          strings.Repeat("x", 100),
				AutomationID:  strings.Repeat("y", 100),
				ControlTypeID: 50020,
				Enabled:       true,
			}
		}
		deep.Children = children
		deep = &deep.Children[0]
	}
	out, err := callUITree(t, ops, map[string]any{"max_bytes": 4096.0})
	if err != nil {
		t.Fatal(err)
	}
	if out["truncated"] != true {
		t.Fatal("oversized tree must report truncated")
	}
	pruned, ok := out["pruned_nodes"].(float64)
	if !ok || pruned <= 0 {
		t.Fatalf("pruned_nodes missing or zero: %v", out["pruned_nodes"])
	}
	// The marshaled response must actually fit the cap.
	if size := uiJSONSize(out); size > 4096 {
		t.Fatalf("response still oversized: %d bytes", size)
	}
}

// ui_find truncates oversized match lists with honest metadata.
func TestUIFindMatchSizeCap(t *testing.T) {
	ops := uiFixture()
	many := make([]uiRawNode, 200)
	for i := range many {
		many[i] = uiRawNode{
			Name:          "match-" + strings.Repeat("n", 80),
			ControlTypeID: 50000,
			Enabled:       true,
		}
	}
	ops.root.Children = many
	res, err := backendUIFind(context.Background(), map[string]any{
		"name": "match", "max_bytes": 4096.0,
	}, ops)
	if err != nil {
		t.Fatal(err)
	}
	out := decode(t, string(res))
	if out["truncated"] != true {
		t.Fatal("oversized match list must report truncated")
	}
	if pruned, ok := out["pruned_matches"].(float64); !ok || pruned <= 0 {
		t.Fatalf("pruned_matches missing: %v", out)
	}
	if count := out["count"].(float64); count <= 0 {
		t.Fatal("some matches should survive capping")
	}
}
