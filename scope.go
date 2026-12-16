package main

import "strings"

// WinPod's scope model has two layers.
//
// The legacy umbrella scopes are what existing clients and tokens know:
// pc:read is frozen in meaning (exactly the screen-reading capability) and
// pc:control is the full-control umbrella, covering every current and
// future capability. Control includes reading: an agent cannot act on a
// screen it cannot see.
//
// The fine-grained capability scopes let new clients request only what they
// need. Each one names a tool family; they are independent of one another,
// so pc:input alone really does mean blind input.
const (
	scopeRead    = "pc:read"
	scopeControl = "pc:control"
	scopeFull    = scopeRead + " " + scopeControl

	scopeScreen    = "pc:screen"
	scopeInput     = "pc:input"
	scopeWindows   = "pc:windows"
	scopeFiles     = "pc:files"
	scopeClipboard = "pc:clipboard"
	scopeProcesses = "pc:processes"
	scopeSystem    = "pc:system"
	scopeUI        = "pc:ui"
)

// capabilityScopes is every fine-grained scope, in canonical display order.
// pc:control expands to all of them, including entries added later: that is
// what makes it an umbrella rather than a fixed list.
var capabilityScopes = []string{
	scopeScreen, scopeInput, scopeWindows, scopeFiles,
	scopeClipboard, scopeProcesses, scopeSystem, scopeUI,
}

// scopeOrder ranks known scopes for a stable normalized form.
func scopeOrder() map[string]int {
	order := map[string]int{scopeRead: 0, scopeControl: 1}
	for i, s := range capabilityScopes {
		order[s] = 2 + i
	}
	return order
}

// normalizeScope turns a requested scope into what WinPod will grant and
// show on the consent page. Values it does not know are dropped. A request
// that names no known scope gets full access, which is what a client that
// sends no scope has always been given.
func normalizeScope(raw string) string {
	order := scopeOrder()
	seen := map[string]bool{}
	var scopes []string
	for _, s := range strings.Fields(raw) {
		if _, known := order[s]; known && !seen[s] {
			seen[s] = true
			scopes = append(scopes, s)
		}
	}
	if len(scopes) == 0 {
		return scopeFull
	}
	for i := 1; i < len(scopes); i++ {
		for j := i; j > 0 && order[scopes[j]] < order[scopes[j-1]]; j-- {
			scopes[j], scopes[j-1] = scopes[j-1], scopes[j]
		}
	}
	return strings.Join(scopes, " ")
}

// scopeCapabilities expands a stored scope into the set of capability
// families it allows. Tokens issued before fine-grained scopes existed
// carry legacy values, so the stored value is normalized the same way a
// new request is; unknown entries never become capabilities.
func scopeCapabilities(stored string) map[string]bool {
	caps := map[string]bool{}
	for _, s := range strings.Fields(normalizeScope(stored)) {
		switch s {
		case scopeControl:
			for _, c := range capabilityScopes {
				caps[c] = true
			}
		case scopeRead:
			caps[scopeScreen] = true
		default:
			caps[s] = true
		}
	}
	return caps
}

// capabilityAllowed reports whether a token with this stored scope may use
// a tool in the given capability family.
func capabilityAllowed(stored, capability string) bool {
	return scopeCapabilities(stored)[capability]
}

// scopeAllowsControl reports whether the token carries the full-control
// umbrella. Granular grants for every current capability do not add up to
// it: the umbrella also covers capabilities added in the future, which is
// exactly what makes it sensitive.
func scopeAllowsControl(stored string) bool {
	for _, s := range strings.Fields(normalizeScope(stored)) {
		if s == scopeControl {
			return true
		}
	}
	return false
}

// capabilityDescriptions names what each scope lets a client do in plain
// words, for the consent page. Keep these honest and specific: they are the
// only thing most users will ever read before approving.
var capabilityDescriptions = map[string]string{
	scopeScreen:    "see the screen, window titles and what you are doing",
	scopeInput:     "type, click, scroll and open apps - anything your mouse and keyboard can do",
	scopeWindows:   "move, resize, focus, minimize, maximize and close windows",
	scopeFiles:     "read, write, copy, move and delete files on this PC",
	scopeClipboard: "read and replace the clipboard, including anything you copy",
	scopeProcesses: "list running processes and what they are doing",
	scopeSystem:    "see hardware and system details like Windows version, CPU, memory, disks and network",
	scopeUI:        "read the accessibility tree: control names, text contents and state, including content scrolled out of view",
}

// scopeSummary says in plain words what a scope lets a client do, for the
// consent page.
func scopeSummary(scope string) string {
	normalized := normalizeScope(scope)
	// A read-only grant deserves the negative framing: what matters to the
	// user is that nothing on the PC can be changed.
	caps := scopeCapabilities(normalized)
	if len(caps) == 1 && caps[scopeScreen] {
		return "it can see the screen, window titles and what you are doing, but cannot click, type or change anything"
	}
	full := scopeAllowsControl(normalized)
	var parts []string
	for _, s := range strings.Fields(normalized) {
		switch s {
		case scopeControl:
			parts = append(parts, "fully control this PC: see the screen, type and click, manage windows, files, clipboard and processes, and read the accessibility tree including content scrolled out of view - plus anything added later")
		case scopeRead:
			if !full {
				parts = append(parts, capabilityDescriptions[scopeScreen])
			}
		default:
			if !full {
				if desc, ok := capabilityDescriptions[s]; ok {
					parts = append(parts, desc)
				}
			}
		}
	}
	// pc:read and pc:screen expand to the same description; a client asking
	// for both should not read it twice.
	deduped := parts[:0]
	for _, p := range parts {
		duplicate := false
		for _, q := range deduped {
			if p == q {
				duplicate = true
				break
			}
		}
		if !duplicate {
			deduped = append(deduped, p)
		}
	}
	parts = deduped
	if len(parts) == 0 {
		return "it cannot do anything"
	}
	if len(parts) == 1 {
		return "it can " + parts[0]
	}
	return "it can " + strings.Join(parts[:len(parts)-1], ", ") + ", and " + parts[len(parts)-1]
}
