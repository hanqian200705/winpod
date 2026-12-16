package main

import (
	"context"
	"encoding/json"
	"testing"
	"unsafe"
)

// pc_system_info answers on any platform and carries the fields agents
// rely on. Windows-only sections (memory, drives, displays) are absent on
// the stub, which is why this only pins the portable keys.
func TestSystemInfoShape(t *testing.T) {
	app := newApp(t.TempDir())
	raw, err := app.callBackend(context.Background(), "system_info", nil, rpcCaller{})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"hostname", "platform", "os", "cpu", "interfaces", "coordinate_space"} {
		if _, ok := m[key]; !ok {
			t.Errorf("pc_system_info missing %q: %s", key, raw)
		}
	}
	cpu, _ := m["cpu"].(map[string]any)
	if n, _ := cpu["logical_cores"].(float64); n < 1 {
		t.Errorf("cpu.logical_cores = %v", cpu["logical_cores"])
	}
	osInfo, _ := m["os"].(map[string]any)
	if arch, _ := osInfo["arch"].(string); arch == "" {
		t.Errorf("os.arch = %v", osInfo["arch"])
	}
}

// pc_system_info sits behind the pc:system capability: hardware details,
// drive layout and network interfaces are host reconnaissance, so a plain
// pc:read token must not reach it. A pc:system-scoped token - and the
// pc:control umbrella - do.
func TestSystemInfoSystemScope(t *testing.T) {
	app := newApp(t.TempDir())
	reader := withCaller(context.Background(), rpcCaller{ClientID: "client_r", ClientName: "Reader", Scope: scopeRead})
	text, isError := callTool(t, app, reader, "pc_system_info", map[string]any{})
	out := decode(t, text)
	if !isError || out["error_code"] != "insufficient_scope" {
		t.Errorf("pc_system_info with a read-only token: isError=%v %v, want insufficient_scope", isError, out)
	}
	system := withCaller(context.Background(), rpcCaller{ClientID: "client_s", ClientName: "System", Scope: scopeSystem})
	if text, isError := callTool(t, app, system, "pc_system_info", map[string]any{}); isError {
		t.Errorf("pc_system_info with a pc:system token failed: %s", text)
	}
	full := withCaller(context.Background(), rpcCaller{ClientID: "client_f", ClientName: "Full", Scope: scopeFull})
	if text, isError := callTool(t, app, full, "pc_system_info", map[string]any{}); isError {
		t.Errorf("pc_system_info with a full token failed: %s", text)
	}
}

// Interfaces are listed through the stdlib on every platform; at least the
// loopback must appear and be marked.
func TestNetworkInterfacesShape(t *testing.T) {
	ifs := networkInterfaces()
	if len(ifs) == 0 {
		t.Fatal("no interfaces reported at all")
	}
	loop := false
	for _, i := range ifs {
		if lb, _ := i["loopback"].(bool); lb {
			loop = true
		}
		if _, ok := i["name"]; !ok {
			t.Errorf("interface entry without name: %v", i)
		}
	}
	if !loop {
		t.Error("loopback interface not reported")
	}
}

// The ABI structs passed to GlobalMemoryStatusEx and GetMonitorInfoW must
// match the documented Windows layouts byte for byte. Go struct alignment
// is architecture-dependent, not OS-dependent, so the Linux amd64 run
// verifies the exact layout Windows amd64 writes. Offsets below are from
// the SDK headers.
func TestSystemInfoABILayout(t *testing.T) {
	var ms memoryStatusEx
	if got := unsafe.Offsetof(ms.availExtended); got != 56 {
		t.Errorf("memoryStatusEx.availExtended offset = %d, want 56", got)
	}
	if got := unsafe.Sizeof(ms); got != 64 {
		t.Errorf("sizeof(memoryStatusEx) = %d, want 64", got)
	}
	var mi monitorInfoEx
	if got := unsafe.Offsetof(mi.work); got != 20 {
		t.Errorf("monitorInfoEx.work offset = %d, want 20", got)
	}
	if got := unsafe.Offsetof(mi.device); got != 40 {
		t.Errorf("monitorInfoEx.device offset = %d, want 40", got)
	}
	if got := unsafe.Sizeof(mi); got != 104 {
		t.Errorf("sizeof(monitorInfoEx) = %d, want 104", got)
	}
}
