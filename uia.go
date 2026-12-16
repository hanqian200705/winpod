package main

// UI Automation tree reading. The platform backend walks the Windows UIA
// tree through COM; this file owns the snapshot shaping, bounding and
// filtering so they can be tested without a Windows desktop. Snapshots are
// inherently ephemeral: UIA elements move and disappear constantly, so
// paths identify nodes only within one response, never across calls.

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// uiNode is one element in the snapshot. Bounds are screen pixels in the
// same [left, top, right, bottom] form pc_list_windows uses, so a click
// target can be derived directly.
type uiNode struct {
	Name          string `json:"name,omitempty"`
	AutomationID  string `json:"automation_id,omitempty"`
	ControlType   string `json:"control_type"`
	ControlTypeID int    `json:"control_type_id"`
	ClassName     string `json:"class_name,omitempty"`
	// Bounds is a pointer so a failed cross-process read omits the field
	// entirely: a zero rect is indistinguishable from a real control parked
	// at the screen origin, and agents click these coordinates.
	Bounds    *[4]int  `json:"bounds,omitempty"`
	Enabled   bool     `json:"enabled"`
	Offscreen bool     `json:"offscreen,omitempty"`
	Focused   bool     `json:"focused,omitempty"`
	Focusable bool     `json:"focusable,omitempty"`
	Password  bool     `json:"password,omitempty"`
	Path      string   `json:"path"`
	Children  []uiNode `json:"children,omitempty"`
}

const (
	defaultUITreeDepth  = 8
	maxUITreeDepth      = 20
	defaultUITreeNodes  = 500
	maxUITreeNodes      = 2000
	maxUINodeTextLength = 300

	// maxUITreeResponseBytes caps the marshaled snapshot size. Node count
	// alone does not bound the payload: 2000 nodes with long names and
	// automation ids still produce a very large response, and the feature
	// exists to save context, not spend it. Callers can lower the bound
	// with max_bytes; the hard ceiling is maxUITreeResponseBytesMax.
	defaultUITreeResponseBytes = 128 * 1024
	maxUITreeResponseBytesMax  = 512 * 1024

	// uiMaxAbandonedWalks caps how many timed-out walks may leak their
	// locked OS threads before new walks are refused. A leaked thread is
	// permanent: Go cannot reclaim a thread blocked inside a foreign COM
	// call, so repeated reads of hung windows would otherwise accumulate
	// blocked threads without bound. The cap keeps the worst case small
	// and honest instead of silently degrading.
	uiMaxAbandonedWalks = 8
)

// uiTreeWalkTimeout bounds one cross-process walk. Normal walks finish in
// milliseconds even for large trees; a hung target can block a COM call
// indefinitely, so the caller gives up after this long and abandons the
// walk goroutine (see walkUITreeBounded for the leak tradeoff). It is a
// variable only so tests can shrink it; production code must not change it.
var uiTreeWalkTimeout = 10 * time.Second

// uiWalksInFlight holds one entry per hwnd currently being walked. The key
// is removed only when the walk truly finishes, not when the caller stops
// waiting: while a walk is abandoned inside a hung target the window must
// not be walked again, or every retry would leak another thread.
var uiWalksInFlight sync.Map

// uiWalksAbandoned counts walks whose caller gave up and whose goroutine is
// still blocked inside COM. A walk that finishes late repays its count.
var uiWalksAbandoned atomic.Int32

// uiaControlTypeNames maps the documented UIA control-type ids to stable
// lowercase names. Unknown ids report the numeric id in control_type_id
// with control_type "unknown".
var uiaControlTypeNames = map[int]string{
	50000: "button", 50001: "calendar", 50002: "checkbox", 50003: "combobox",
	50004: "edit", 50005: "hyperlink", 50006: "image", 50007: "listitem",
	50008: "list", 50009: "menu", 50010: "menubar", 50011: "menuitem",
	50012: "progressbar", 50013: "radiobutton", 50014: "scrollbar",
	50015: "slider", 50016: "spinner", 50017: "statusbar", 50018: "tab",
	50019: "tabitem", 50020: "text", 50021: "toolbar", 50022: "tooltip",
	50023: "tree", 50024: "treeitem", 50025: "custom", 50026: "group",
	50027: "thumb", 50028: "datagrid", 50029: "dataitem", 50030: "document",
	50031: "splitbutton", 50032: "window", 50033: "pane", 50034: "header",
	50035: "headeritem", 50036: "table", 50037: "titlebar", 50038: "separator",
	50039: "semanticzoom", 50040: "appbar",
}

// uiRawNode is what the platform layer produces per element before shaping.
type uiRawNode struct {
	Name          string
	AutomationID  string
	ControlTypeID int
	ClassName     string
	Bounds        *[4]int
	Enabled       bool
	Offscreen     bool
	Focused       bool
	Focusable     bool
	Password      bool
	Children      []uiRawNode
}

// uiTreeOps abstracts the platform UIA walk for tests.
type uiTreeOps interface {
	// Tree returns the UIA root for the target. hwnd 0 means the foreground
	// window; depth and nodeLimit are the platform walk bounds.
	Tree(hwnd uintptr, depth, nodeLimit int) (root *uiRawNode, walked int, truncated bool, err error)
	// ResolveHWND maps a pid to its first visible top-level window, for
	// targeting by process. hwnd 0 with false means no such window.
	ResolveHWND(pid int) (uintptr, bool)
	ForegroundHWND() uintptr
}

type liveUITreeOps struct{}

func (liveUITreeOps) Tree(hwnd uintptr, depth, nodeLimit int) (*uiRawNode, int, bool, error) {
	return platformUITree(hwnd, depth, nodeLimit)
}
func (liveUITreeOps) ResolveHWND(pid int) (uintptr, bool) { return platformHWNDForPID(pid) }
func (liveUITreeOps) ForegroundHWND() uintptr             { return platformForegroundHWND() }

func truncateUIText(s string) string {
	runes := []rune(s)
	if len(runes) <= maxUINodeTextLength {
		return s
	}
	return string(runes[:maxUINodeTextLength]) + "…"
}

func shapeUINode(raw *uiRawNode, path string) uiNode {
	ct, ok := uiaControlTypeNames[raw.ControlTypeID]
	if !ok {
		ct = "unknown"
	}
	node := uiNode{
		Name:          truncateUIText(raw.Name),
		AutomationID:  truncateUIText(raw.AutomationID),
		ControlType:   ct,
		ControlTypeID: raw.ControlTypeID,
		ClassName:     truncateUIText(raw.ClassName),
		Bounds:        raw.Bounds,
		Enabled:       raw.Enabled,
		Offscreen:     raw.Offscreen,
		Focused:       raw.Focused,
		Focusable:     raw.Focusable,
		Password:      raw.Password,
		Path:          path,
	}
	if node.Password {
		// The Value pattern is never read, but an application can also put
		// sensitive text into the element Name itself. Defense in depth:
		// a password field exposes its existence and bounds, never a name.
		node.Name = ""
	}
	for i := range raw.Children {
		childPath := path + "/" + strconv.Itoa(i)
		node.Children = append(node.Children, shapeUINode(&raw.Children[i], childPath))
	}
	return node
}

// uiTreeTarget resolves which window's tree to read. An explicit handle
// wins; then pid (resolved to its first visible top-level window); the
// default is the foreground window.
func uiTreeTarget(args map[string]any, ops uiTreeOps) (uintptr, string, error) {
	if text := strings.TrimSpace(argString(args, "handle")); text != "" {
		// Same rule as the window tools: decimal by default, hexadecimal
		// only with an explicit 0x prefix. Trying hex first would silently
		// read decimal input like 12345 as 0x12345.
		s := strings.ToLower(text)
		base := 10
		if strings.HasPrefix(s, "0x") {
			base = 16
			s = strings.TrimPrefix(s, "0x")
		}
		if h, err := strconv.ParseUint(s, base, 64); err == nil && h != 0 {
			return uintptr(h), "handle " + text, nil
		}
		return 0, "", notSent("invalid_argument", "handle must be a nonzero hexadecimal (0x-prefixed) or decimal window handle")
	}
	if raw, present := args["pid"]; present {
		pid, ok := integerValueUI(raw)
		if !ok || pid <= 0 {
			return 0, "", notSent("invalid_argument", "pid must be a positive integer")
		}
		hwnd, found := ops.ResolveHWND(pid)
		if !found {
			return 0, "", notSent("window_not_found", "no visible top-level window belongs to process %d", pid)
		}
		return hwnd, fmt.Sprintf("pid %d", pid), nil
	}
	hwnd := ops.ForegroundHWND()
	if hwnd == 0 {
		return 0, "", notSent("window_not_found", "there is no foreground window; pass handle or pid to target one explicitly")
	}
	return hwnd, "foreground window", nil
}

func integerValueUI(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if n != float64(int(n)) || n > 1<<30 || n < -(1<<30) {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	}
	return 0, false
}

func uiTreeBounds(args map[string]any) (depth, nodes int, err error) {
	depth = argInt(args, "max_depth", defaultUITreeDepth)
	if depth < 1 {
		return 0, 0, notSent("invalid_argument", "max_depth must be positive")
	}
	if depth > maxUITreeDepth {
		depth = maxUITreeDepth
	}
	nodes = argInt(args, "max_nodes", defaultUITreeNodes)
	if nodes < 1 {
		return 0, 0, notSent("invalid_argument", "max_nodes must be positive")
	}
	if nodes > maxUITreeNodes {
		nodes = maxUITreeNodes
	}
	return depth, nodes, nil
}

// uiResponseSizeLimit reads the optional max_bytes argument, bounded by the
// hard ceiling. The default keeps even a node-capped tree context-friendly.
func uiResponseSizeLimit(args map[string]any) (int, error) {
	limit := argInt(args, "max_bytes", defaultUITreeResponseBytes)
	if limit < 1024 {
		return 0, notSent("invalid_argument", "max_bytes must be at least 1024")
	}
	if limit > maxUITreeResponseBytesMax {
		limit = maxUITreeResponseBytesMax
	}
	return limit, nil
}

// uiJSONSize measures the marshaled length of one value.
func uiJSONSize(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(b)
}

// pruneUIDeepestLeaves removes every leaf child at the tree's deepest
// populated level and returns how many nodes were dropped. Deepest-first
// pruning keeps the structurally important upper tree intact longest.
func pruneUIDeepestLeaves(root *uiNode) int {
	maxDepth := -1
	var walk func(n *uiNode, d int)
	walk = func(n *uiNode, d int) {
		if len(n.Children) > 0 {
			if d > maxDepth {
				maxDepth = d
			}
			for i := range n.Children {
				walk(&n.Children[i], d+1)
			}
		}
	}
	walk(root, 0)
	if maxDepth < 0 {
		return 0
	}
	dropped := 0
	var prune func(n *uiNode, d int)
	prune = func(n *uiNode, d int) {
		if d == maxDepth {
			dropped += len(n.Children)
			n.Children = nil
			return
		}
		for i := range n.Children {
			prune(&n.Children[i], d+1)
		}
	}
	prune(root, 0)
	return dropped
}

// uiWalkResult carries one finished walk back to its waiter.
type uiWalkResult struct {
	root      *uiRawNode
	walked    int
	truncated bool
	err       error
}

// walkUITreeBounded runs one cross-process tree walk with a hard time
// bound. A hung target can block a COM call forever, and the walking
// goroutine holds a locked OS thread inside that call: when the bound
// expires the caller gives up, but the goroutine cannot be killed, so the
// thread leaks. That tradeoff is accepted deliberately and bounded three
// ways:
//
//   - one in-flight walk per window: while a walk is stuck inside a hung
//     target, retries of the same window fail fast instead of leaking one
//     thread per retry;
//   - uiMaxAbandonedWalks caps total leaked threads, after which new walks
//     fail honestly instead of degrading the process silently;
//   - a walk that finishes after all repays its abandonment count.
//
// Cancellation abandons the walk exactly like the timeout does: neither
// can reach the blocked COM call.
func walkUITreeBounded(ctx context.Context, ops uiTreeOps, hwnd uintptr, depth, nodeLimit int) (*uiRawNode, int, bool, error) {
	if uiWalksAbandoned.Load() >= uiMaxAbandonedWalks {
		return nil, 0, false, notSent("uia_unavailable",
			"too many UI tree walks are stuck inside hung windows (%d threads leaked); close the hung applications or restart winpod",
			uiMaxAbandonedWalks)
	}
	if _, loaded := uiWalksInFlight.LoadOrStore(hwnd, struct{}{}); loaded {
		return nil, 0, false, notSent("uia_busy",
			"a UI tree read of this window is already in progress; the window may be hung - retrying cannot help until the first read returns")
	}
	type state struct{ givenUp atomic.Bool }
	st := &state{}
	done := make(chan uiWalkResult, 1)
	go func() {
		root, walked, truncated, err := ops.Tree(hwnd, depth, nodeLimit)
		uiWalksInFlight.Delete(hwnd)
		if st.givenUp.Load() {
			// The caller abandoned this walk but it finished after
			// all, so the thread is back: repay the leak count.
			uiWalksAbandoned.Add(-1)
		}
		done <- uiWalkResult{root, walked, truncated, err}
	}()
	abandon := func() {
		st.givenUp.Store(true)
		uiWalksAbandoned.Add(1)
	}
	select {
	case r := <-done:
		return r.root, r.walked, r.truncated, r.err
	case <-time.After(uiTreeWalkTimeout):
		abandon()
		return nil, 0, false, notSent("uia_timeout",
			"the target window did not answer the UI tree read within %s; it is probably hung. The walk cannot be cancelled inside COM and its thread stays blocked, so repeated attempts against hung windows are refused",
			uiTreeWalkTimeout)
	case <-ctx.Done():
		abandon()
		return nil, 0, false, notSent("request_cancelled", "request cancelled while reading the UI tree")
	}
}

func backendUITree(ctx context.Context, args map[string]any, ops uiTreeOps) (json.RawMessage, error) {
	depth, nodeLimit, err := uiTreeBounds(args)
	if err != nil {
		return nil, err
	}
	hwnd, targetDesc, err := uiTreeTarget(args, ops)
	if err != nil {
		return nil, err
	}
	raw, walked, truncated, err := walkUITreeBounded(ctx, ops, hwnd, depth, nodeLimit)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, notSent("window_not_found", "the target window exposes no UI Automation tree; it may have closed or may not implement accessibility")
	}
	sizeLimit, err := uiResponseSizeLimit(args)
	if err != nil {
		return nil, err
	}
	root := shapeUINode(raw, "0")
	pruned := 0
	// The cap applies to the whole marshaled response, envelope included:
	// prune deepest-first until the result actually fits. Depth is capped
	// at 20, so the loop terminates; if even a bare root exceeds the limit
	// the response goes out oversized but honestly counted.
	var result map[string]any
	for passes := 0; passes <= maxUITreeDepth+1; passes++ {
		truncatedNow := truncated || pruned > 0
		result = map[string]any{
			"operation": "ui_tree",
			"target":    targetDesc,
			"root":      root,
			"nodes":     walked,
			"truncated": truncatedNow,
			"snapshot":  true,
		}
		if pruned > 0 {
			result["pruned_nodes"] = pruned
		}
		if truncatedNow {
			result["warning"] = "The tree exceeded the depth, node or response-size cap and is incomplete; narrow the target window or raise max_depth/max_nodes/max_bytes. Paths are valid only within this snapshot: elements move and disappear, so re-read before acting."
		} else {
			result["warning"] = "Paths are valid only within this snapshot: elements move and disappear, so re-read the tree before acting on positions derived from it."
		}
		if uiJSONSize(result) <= sizeLimit {
			break
		}
		n := pruneUIDeepestLeaves(&root)
		if n == 0 {
			break
		}
		pruned += n
	}
	return marshalMap(result)
}

// uiNodeMatches applies the pc_ui_find filters to one shaped node.
func uiNodeMatches(node uiNode, name, automationID, controlType, className string) bool {
	if name != "" && !strings.Contains(strings.ToLower(node.Name), name) {
		return false
	}
	if automationID != "" && !strings.EqualFold(node.AutomationID, automationID) {
		return false
	}
	if controlType != "" && node.ControlType != controlType {
		return false
	}
	if className != "" && !strings.Contains(strings.ToLower(node.ClassName), className) {
		return false
	}
	return true
}

func collectUIMatches(node uiNode, name, automationID, controlType, className string, out *[]uiNode) {
	if uiNodeMatches(node, name, automationID, controlType, className) {
		flat := node
		flat.Children = nil
		*out = append(*out, flat)
	}
	for i := range node.Children {
		collectUIMatches(node.Children[i], name, automationID, controlType, className, out)
	}
}

func backendUIFind(ctx context.Context, args map[string]any, ops uiTreeOps) (json.RawMessage, error) {
	name := strings.ToLower(strings.TrimSpace(argString(args, "name")))
	automationID := strings.TrimSpace(argString(args, "automation_id"))
	controlType := strings.ToLower(strings.TrimSpace(argString(args, "control_type")))
	className := strings.ToLower(strings.TrimSpace(argString(args, "class_name")))
	if name == "" && automationID == "" && controlType == "" && className == "" {
		return nil, notSent("invalid_argument", "pc_ui_find needs at least one of name, automation_id, control_type or class_name")
	}
	depth, nodeLimit, err := uiTreeBounds(args)
	if err != nil {
		return nil, err
	}
	hwnd, targetDesc, err := uiTreeTarget(args, ops)
	if err != nil {
		return nil, err
	}
	raw, walked, truncated, err := walkUITreeBounded(ctx, ops, hwnd, depth, nodeLimit)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, notSent("window_not_found", "the target window exposes no UI Automation tree")
	}
	sizeLimit, err := uiResponseSizeLimit(args)
	if err != nil {
		return nil, err
	}
	root := shapeUINode(raw, "0")
	var matches []uiNode
	collectUIMatches(root, name, automationID, controlType, className, &matches)
	if matches == nil {
		matches = []uiNode{}
	}
	// Matches are flat, so byte-capping drops trailing matches in chunks
	// rather than pruning a tree. Dropping half the remainder per pass
	// converges in a handful of marshals even for pathological inputs. The
	// cap applies to the whole marshaled response, envelope included.
	prunedMatches := 0
	var result map[string]any
	for passes := 0; passes < 32; passes++ {
		truncatedNow := truncated || prunedMatches > 0
		result = map[string]any{
			"operation":     "ui_find",
			"target":        targetDesc,
			"matches":       matches,
			"count":         len(matches),
			"nodes_scanned": walked,
			"truncated":     truncatedNow,
			"snapshot":      true,
		}
		if prunedMatches > 0 {
			result["pruned_matches"] = prunedMatches
		}
		if uiJSONSize(result) <= sizeLimit || len(matches) == 0 {
			break
		}
		drop := len(matches) / 2
		if drop == 0 {
			drop = 1
		}
		matches = matches[:len(matches)-drop]
		prunedMatches += drop
	}
	return marshalMap(result)
}
