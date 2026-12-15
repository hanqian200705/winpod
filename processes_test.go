package main

import (
	"context"
	"strings"
	"testing"
)

type fakeProcessOps struct {
	procs   []processInfo
	windows []windowInfo
	err     error
}

func (f *fakeProcessOps) Processes() ([]processInfo, error) { return f.procs, f.err }
func (f *fakeProcessOps) Windows() []windowInfo             { return f.windows }

func processListForTest() *fakeProcessOps {
	return &fakeProcessOps{
		procs: []processInfo{
			{PID: 4, PPID: 0, Name: "System", Threads: 100, AccessDenied: true},
			{PID: 1000, PPID: 500, Name: "explorer.exe", Path: `C:\Windows\explorer.exe`, Threads: 40, MemoryBytes: 80 << 20},
			{PID: 2000, PPID: 1000, Name: "notepad.exe", Path: `C:\Windows\notepad.exe`, Threads: 5, MemoryBytes: 12 << 20},
			{PID: 3000, PPID: 1000, Name: "svchost.exe", Threads: 12, MemoryBytes: 8 << 20},
		},
		windows: []windowInfo{
			{Title: "untitled - Notepad", PID: 2000},
			{Title: "README - Notepad", PID: 2000},
			{Title: "", PID: 1000},
		},
	}
}

func callProcessList(t *testing.T, ops processOps, args map[string]any) map[string]any {
	t.Helper()
	res, err := backendProcessList(context.Background(), args, ops)
	if err != nil {
		t.Fatalf("process list failed: %v", err)
	}
	return decode(t, string(res))
}

func processNames(out map[string]any) []string {
	var names []string
	for _, p := range out["processes"].([]any) {
		names = append(names, p.(map[string]any)["name"].(string))
	}
	return names
}

func TestProcessListShapeAndCorrelation(t *testing.T) {
	out := callProcessList(t, processListForTest(), map[string]any{})
	if out["total"] != 4.0 || out["count"] != 4.0 || out["truncated"] != false {
		t.Fatalf("totals: %v", out)
	}
	var notepad, system map[string]any
	for _, p := range out["processes"].([]any) {
		m := p.(map[string]any)
		switch m["name"] {
		case "notepad.exe":
			notepad = m
		case "System":
			system = m
		}
	}
	if notepad == nil || system == nil {
		t.Fatalf("missing entries: %v", out["processes"])
	}
	if notepad["windows"] != 2.0 {
		t.Fatalf("notepad windows = %v", notepad["windows"])
	}
	titles, _ := notepad["window_titles"].([]any)
	if len(titles) != 2 || titles[0] != "untitled - Notepad" {
		t.Fatalf("notepad titles = %v", titles)
	}
	if notepad["memory_bytes"] != float64(12<<20) {
		t.Fatalf("notepad memory = %v", notepad["memory_bytes"])
	}
	if system["access_denied"] != true {
		t.Fatalf("system access_denied = %v", system["access_denied"])
	}
	if _, hasPath := system["path"]; hasPath {
		t.Fatalf("access-denied process must not carry a path: %v", system)
	}
	// Untitled windows still count as windows.
	var explorer map[string]any
	for _, p := range out["processes"].([]any) {
		if m := p.(map[string]any); m["name"] == "explorer.exe" {
			explorer = m
		}
	}
	if explorer["windows"] != 1.0 || explorer["window_titles"].([]any)[0] != "(untitled)" {
		t.Fatalf("explorer = %v", explorer)
	}
}

func TestProcessListFilters(t *testing.T) {
	ops := processListForTest()

	out := callProcessList(t, ops, map[string]any{"name": "NOTE"})
	if names := processNames(out); len(names) != 1 || names[0] != "notepad.exe" {
		t.Fatalf("name filter: %v", names)
	}
	out = callProcessList(t, ops, map[string]any{"pid": 3000.0})
	if names := processNames(out); len(names) != 1 || names[0] != "svchost.exe" {
		t.Fatalf("pid filter: %v", names)
	}
	out = callProcessList(t, ops, map[string]any{"has_windows": true})
	if names := processNames(out); len(names) != 2 {
		t.Fatalf("has_windows:true = %v, want explorer+notepad", names)
	}
	out = callProcessList(t, ops, map[string]any{"has_windows": false})
	if names := processNames(out); len(names) != 2 {
		t.Fatalf("has_windows:false = %v, want System+svchost", names)
	}
}

func TestProcessListTruncationAndValidation(t *testing.T) {
	ops := processListForTest()
	out := callProcessList(t, ops, map[string]any{"max_entries": 2.0})
	if out["count"] != 2.0 || out["truncated"] != true || out["total"] != 4.0 {
		t.Fatalf("truncation: %v", out)
	}
	if _, err := backendProcessList(context.Background(), map[string]any{"max_entries": 0.0}, ops); err == nil {
		t.Fatal("max_entries 0 accepted")
	}
}

func TestProcessListToolClassification(t *testing.T) {
	spec, ok := toolActions["pc_process_list"]
	if !ok || spec.capability != scopeProcesses || spec.mutating {
		t.Fatalf("pc_process_list spec = %+v", spec)
	}
	if capabilityAllowed(scopeRead, spec.capability) {
		t.Fatal("pc:read must not include process inventory")
	}
	if !capabilityAllowed(scopeControl, spec.capability) {
		t.Fatal("pc:control umbrella must include processes")
	}
	if !capabilityAllowed("pc:processes", spec.capability) {
		t.Fatal("pc:processes must allow the process list")
	}
}

func TestProcessListScopeEnforcement(t *testing.T) {
	app := newApp(t.TempDir())
	reader := withCaller(context.Background(), rpcCaller{ClientID: "r", Scope: scopeRead})
	limited := withCaller(context.Background(), rpcCaller{ClientID: "l", Scope: "pc:processes"})

	text, isError := callTool(t, app, reader, "pc_process_list", map[string]any{})
	out := decode(t, text)
	if !isError || out["error_code"] != "insufficient_scope" {
		t.Fatalf("read-only token reached pc_process_list: isError=%v %v", isError, out)
	}
	if !strings.Contains(out["error"].(string), scopeProcesses) {
		t.Fatalf("error should name pc:processes: %v", out["error"])
	}

	// A pc:processes token passes the scope gate; on this non-Windows test
	// platform the backend itself is unsupported, which is the correct
	// post-scope error.
	text, _ = callTool(t, app, limited, "pc_process_list", map[string]any{})
	out = decode(t, text)
	if out["error_code"] == "insufficient_scope" {
		t.Fatalf("pc:processes token was scope-rejected: %v", out)
	}
	if out["error_code"] != "unsupported" {
		t.Fatalf("pc:processes token error = %v, want unsupported", out)
	}
}
