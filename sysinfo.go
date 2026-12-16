package main

import (
	"net"
	"runtime"
)

// memoryStatusEx mirrors MEMORYSTATUSEX for GlobalMemoryStatusEx.
// The layout test in sysinfo_test.go pins the field offsets against the
// documented Windows ABI; Go alignment reproduces the C layout on both
// architectures.
type memoryStatusEx struct {
	length        uint32
	memoryLoad    uint32
	totalPhys     uint64
	availPhys     uint64
	totalPageFile uint64
	availPageFile uint64
	totalVirtual  uint64
	availVirtual  uint64
	availExtended uint64
}

// monitorInfoEx mirrors MONITORINFOEXW for GetMonitorInfoW: cbSize, two
// RECTs, dwFlags and a 32-WCHAR device name.
type monitorInfoEx struct {
	size    uint32
	monitor [4]int32
	work    [4]int32
	flags   uint32
	device  [32]uint16
}

// coordinateSpaceNote explains how the reported displays relate to the
// coordinate system pc_click/pc_screenshot use, so an agent does not
// assume multi-monitor points are reachable today.
const coordinateSpaceNote = "pc_screenshot captures and pc_click addresses the primary display only, in screen pixels. Secondary monitors are listed so the agent knows they exist and how they are arranged; windows may live outside the reachable coordinate space until per-monitor capture/input lands."

// systemInfo assembles the pc_system_info response. Cheap static fields
// come first; platformSystemInfo adds the OS-specific hardware, memory,
// uptime, drive and display data. Network interfaces are read through the
// Go stdlib, which works identically on every platform.
func systemInfo() map[string]any {
	info := platformSystemInfo()
	cpu := map[string]any{"logical_cores": runtime.NumCPU()}
	if model, ok := info["cpu_model"].(string); ok && model != "" {
		cpu["model"] = model
		delete(info, "cpu_model")
	}
	info["cpu"] = cpu
	if osInfo, ok := info["os"].(map[string]any); ok {
		osInfo["arch"] = runtime.GOARCH
	}
	if ifs := networkInterfaces(); len(ifs) > 0 {
		info["interfaces"] = ifs
	}
	info["coordinate_space"] = coordinateSpaceNote
	return info
}

// networkInterfaces lists active non-loopback interfaces with their
// addresses, plus loopback explicitly marked, so the agent can see more
// than the Tailscale-facing view pc_status reports.
func networkInterfaces() []map[string]any {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, i := range ifs {
		entry := map[string]any{
			"name":     i.Name,
			"up":       i.Flags&net.FlagUp != 0,
			"loopback": i.Flags&net.FlagLoopback != 0,
		}
		addrs, err := i.Addrs()
		if err == nil {
			var list []string
			for _, a := range addrs {
				list = append(list, a.String())
			}
			if len(list) > 0 {
				entry["addresses"] = list
			}
		}
		if entry["up"].(bool) || entry["loopback"].(bool) {
			out = append(out, entry)
		}
	}
	return out
}
