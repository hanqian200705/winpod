package main

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
)

// processInfo is one running process as pc_process_list reports it. Fields
// that need OpenProcess access are absent when the process is protected,
// elevated or owned by another session; access_denied says so explicitly
// rather than failing the whole list.
type processInfo struct {
	PID          int      `json:"pid"`
	PPID         int      `json:"ppid"`
	Name         string   `json:"name"`
	Path         string   `json:"path,omitempty"`
	Threads      int      `json:"threads"`
	MemoryBytes  int64    `json:"memory_bytes,omitempty"`
	AccessDenied bool     `json:"access_denied,omitempty"`
	Windows      int      `json:"windows"`
	WindowTitles []string `json:"window_titles,omitempty"`
}

// processOps abstracts the platform process inventory so filtering and
// window correlation can be tested without a Windows desktop.
type processOps interface {
	Processes() ([]processInfo, error)
	Windows() []windowInfo
}

type liveProcessOps struct{}

func (liveProcessOps) Processes() ([]processInfo, error) { return platformProcessList() }
func (liveProcessOps) Windows() []windowInfo             { return platformListWindows() }

const (
	defaultProcessListEntries = 500
	maxProcessListEntries     = 5000
	maxProcessWindowTitles    = 5
)

// correlateProcessWindows fills in the window count and titles of every
// process from one window enumeration. Only visible top-level windows exist
// in that list, which is exactly what an agent means by "has windows".
func correlateProcessWindows(procs []processInfo, windows []windowInfo) {
	titles := map[int][]string{}
	counts := map[int]int{}
	for _, w := range windows {
		counts[w.PID]++
		if len(titles[w.PID]) < maxProcessWindowTitles {
			title := w.Title
			if title == "" {
				title = "(untitled)"
			}
			titles[w.PID] = append(titles[w.PID], title)
		}
	}
	for i := range procs {
		procs[i].Windows = counts[procs[i].PID]
		if t := titles[procs[i].PID]; len(t) > 0 {
			procs[i].WindowTitles = t
		}
	}
}

func backendProcessList(ctx context.Context, args map[string]any, ops processOps) (json.RawMessage, error) {
	limit := argInt(args, "max_entries", defaultProcessListEntries)
	if limit < 1 {
		return nil, notSent("invalid_argument", "max_entries must be positive")
	}
	if limit > maxProcessListEntries {
		limit = maxProcessListEntries
	}
	nameFilter := strings.ToLower(strings.TrimSpace(argString(args, "name")))
	pidFilter := argInt(args, "pid", 0)
	hasWindows, filterWindows := args["has_windows"].(bool)

	procs, err := ops.Processes()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, notSent("request_cancelled", "request cancelled while listing processes")
	}
	correlateProcessWindows(procs, ops.Windows())
	sort.Slice(procs, func(i, j int) bool { return procs[i].PID < procs[j].PID })

	total := len(procs)
	matched := make([]processInfo, 0, len(procs))
	for _, p := range procs {
		if pidFilter > 0 && p.PID != pidFilter {
			continue
		}
		if nameFilter != "" && !strings.Contains(strings.ToLower(p.Name), nameFilter) {
			continue
		}
		if filterWindows && (p.Windows > 0) != hasWindows {
			continue
		}
		matched = append(matched, p)
	}
	truncated := len(matched) > limit
	if truncated {
		matched = matched[:limit]
	}
	return marshalMap(map[string]any{
		"processes": matched,
		"count":     len(matched),
		"total":     total,
		"truncated": truncated,
	})
}
