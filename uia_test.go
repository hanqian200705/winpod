package main

import (
	"context"
	"strings"
	"testing"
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
