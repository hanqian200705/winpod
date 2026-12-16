package main

import (
	"bufio"
	"crypto/rand"
	"fmt"
	"log"
	"math/big"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The console window is WinPod's screen: it shows the MCP URL and, only
// when needed, the 6-digit pairing code, the way the DroidPod app shows
// them on the phone. The pairing code is generated per run and rotated
// after every successful approval, so a code that was ever visible cannot
// pair a second client.
//
// The code is not kept on screen: it is printed for the first pairing
// (when no client exists that could screenshot it) and on demand via the
// "code" command, and the console buffer is wiped as soon as an approval
// consumes it or a short display timeout passes. While the code is shown,
// screenshots refuse whenever the console window is visible; input always
// refuses while the console is in the foreground because the console
// accepts privileged control commands (see checkDesktopGuard).

const consoleTitlePrefix = "WinPod"
const consoleWindowTitle = consoleTitlePrefix + " - keep this window open"

func generatePairingCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		// crypto/rand failing is not recoverable in any useful way here;
		// a fixed code would be worse than crashing before serving.
		panic(err)
	}
	return fmt.Sprintf("%06d", n.Int64())
}

// currentPairingCode is the code the consent page checks against. It is
// looked up on every approval, so rotating it takes effect immediately.
func (a *App) currentPairingCode() (string, error) {
	a.codeMu.Lock()
	defer a.codeMu.Unlock()
	if !isSixDigits(a.codeValue) {
		return "", fmt.Errorf("no pairing code is set")
	}
	return a.codeValue, nil
}

// consolePairingVisible records whether the pairing code is currently
// printed in the console. Screenshots refuse while it is set and the
// console window is visible (see checkDesktopGuard); it is the display
// state that matters, not the window state alone.
var consolePairingVisible atomic.Bool

// pairingConsoleMu serializes reveal and wipe operations themselves. Without
// it an approval wipe could interleave with an owner-initiated reveal and
// clear the visible flag before the reveal finished printing the secret.
var pairingConsoleMu sync.Mutex

// pairingHide serializes the auto-hide timer: every reveal starts a new
// generation, and a timer fires only if no newer reveal or hide happened.
var pairingHide struct {
	sync.Mutex
	gen int
}

// pairingDisplayTimeout is how long an on-demand shown code stays on
// screen before the console wipes it. Short enough that an owner walking
// away mid-pairing does not leave a valid code exposed.
const pairingDisplayTimeout = 2 * time.Minute

// rotatePairingCode picks a fresh code. It does not print it: a valid
// code left on screen could be screenshotted by an already-paired read-only
// client and reused to approve its own elevation before rotation. Use
// revealPairingCode when the owner actually needs to see it.
func (a *App) rotatePairingCode(reason string) {
	a.pairingMu.Lock()
	a.codeMu.Lock()
	var code string
	for {
		code = generatePairingCode()
		if code != a.codeValue && code != a.consumedPairing {
			break
		}
	}
	a.consumedPairing = ""
	a.codeValue = code
	a.codeMu.Unlock()
	a.pairingMu.Unlock()
	emit("Pairing code rotated (%s). Type \"code\" to show it.", reason)
}

// revealPairingCode prints the current code for the owner and arms the
// auto-hide timer. While it is on screen, consolePairingVisible makes the
// capture guard refuse screenshots of the visible console.
func (a *App) revealPairingCode() {
	pairingConsoleMu.Lock()
	defer pairingConsoleMu.Unlock()

	code, err := a.currentPairingCode()
	if err != nil {
		return
	}
	// Mark the code as exposed before printing it. A read-only client polling
	// screenshots must never be able to slip into the gap between the secret
	// reaching the screen and the guard learning that it is there.
	consolePairingVisible.Store(true)
	emit("Pairing code: %s %s", code[:3], code[3:])
	emit("Enter it only on the WinPod consent page when pairing a client. Never send it to the agent.")
	pairingHide.Lock()
	pairingHide.gen++
	gen := pairingHide.gen
	pairingHide.Unlock()
	time.AfterFunc(pairingDisplayTimeout, func() {
		pairingHide.Lock()
		current := pairingHide.gen
		pairingHide.Unlock()
		if gen == current && consolePairingVisible.Load() {
			a.hidePairingCode("display timeout")
		}
	})
}

// wipeConsoleScreen is the console buffer wipe, indirected so tests can
// substitute it: a test process owns no real console on Windows, where the
// Win32 buffer operation then always fails even though the logic around it
// is platform-independent.
var wipeConsoleScreen = platformClearConsole

// hidePairingCode wipes the console buffer - scrollback included, so the
// code cannot be scrolled back into view - and reprints the non-secret
// status line. If the wipe fails (redirected output, uncooperative host)
// the visible flag stays set, so the capture guard keeps refusing instead
// of trusting a screen that still shows the code.
func (a *App) hidePairingCode(reason string) {
	if !consolePairingVisible.Load() {
		return
	}
	pairingConsoleMu.Lock()
	defer pairingConsoleMu.Unlock()
	if !consolePairingVisible.Load() {
		return
	}
	if !wipeConsoleScreen() {
		log.Printf("[console] could not wipe pairing code (%s); treating it as still visible", reason)
		return
	}
	pairingHide.Lock()
	pairingHide.gen++
	pairingHide.Unlock()
	consolePairingVisible.Store(false)
	emit("Pairing code hidden (%s). Type \"code\" to show it again.", reason)
	if a.publicBase != "" {
		emit("MCP URL: %s/mcp", a.publicBase)
	} else if u, _ := lastLoginURL.Load().(string); u != "" {
		// The wipe erases the whole scrollback, and first-run sign-in easily
		// outlasts the display timeout. Without the link reprint the owner
		// would be left with a blank console and no way to finish the setup.
		emit("ACTION NEEDED: open this link in your browser and sign in to Tailscale:")
		emit("  %s", u)
		emit("WinPod keeps waiting here until you finish.")
	}
}

// printReadyBanner is the block the owner copies from: MCP URL plus code.
func (a *App) printReadyBanner() {
	emit("")
	emit("WinPod is LIVE.")
	if a.publicBase != "" {
		emit("MCP URL: %s/mcp", a.publicBase)
	}
	// The visible check and the print must be atomic with a hide: without the
	// mutex an approval wipe could clear the screen and the flag in between,
	// and this emit would then put the (possibly freshly rotated, still valid)
	// code back on screen with the capture guard disabled.
	pairingConsoleMu.Lock()
	if consolePairingVisible.Load() {
		if code, err := a.currentPairingCode(); err == nil {
			emit("Pairing code: %s %s", code[:3], code[3:])
		}
	} else {
		emit("Pairing code hidden. Type \"code\" to show it when pairing a client.")
	}
	pairingConsoleMu.Unlock()
	emit("Keep this window open. Type \"help\" for commands (pause, revoke-all, code, ...).")
	emit("")
}

// serveConsole reads owner commands from stdin for the life of the process.
// This replaces DroidPod's in-app controls; nothing remote can reach it.
func (a *App) serveConsole() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		fields := strings.Fields(strings.TrimSpace(scanner.Text()))
		if len(fields) == 0 {
			continue
		}
		switch strings.ToLower(fields[0]) {
		case "help":
			emit("Commands: status | clients | code | rotate | pause | resume | unlock | revoke <client_id> | revoke-all | quit")
		case "status":
			st := a.controlStatus()
			emit("paused=%v clients=%d tokens=%d registered=%d pairing_failures=%d pairing_locked_ms=%d",
				st.Paused, st.ClientCount, st.TokenCount, st.RegisteredCount,
				st.Pairing.Failures, st.Pairing.LockedForMS)
			if a.publicBase != "" {
				emit("MCP URL: %s/mcp", a.publicBase)
			}
			if st.Tailscale != nil {
				emit("tailscale: state=%s online=%v key_expired=%v",
					st.Tailscale.BackendState, st.Tailscale.Online, st.Tailscale.KeyExpired)
			}
		case "clients":
			st := a.controlStatus()
			if len(st.Clients) == 0 {
				emit("No paired clients.")
			}
			for _, c := range st.Clients {
				emit("  %s  %q", c.ClientID, c.ClientName)
			}
		case "code":
			a.revealPairingCode()
		case "rotate":
			a.rotatePairingCode("rotated by owner")
			a.revealPairingCode()
		case "pause":
			a.setPaused(true)
			emit("Paused: /mcp, new authorizations and token requests are refused until \"resume\".")
		case "resume":
			a.setPaused(false)
			emit("Resumed.")
		case "unlock":
			emit("Pairing lock lifted; cleared %d wrong-code count.", a.unlockPairing())
		case "revoke":
			if len(fields) < 2 {
				emit("Usage: revoke <client_id>  (see \"clients\")")
				continue
			}
			found, tokens, err := a.revokeClient(fields[1])
			emit("revoke %s: found=%v tokens=%d err=%v", fields[1], found, tokens, err)
		case "revoke-all":
			clients, tokens, err := a.revokeAll()
			emit("Revoked everything: %d clients, %d tokens, err=%v. Pair again to reconnect.", clients, tokens, err)
		case "quit", "exit":
			emit("Bye.")
			os.Exit(0)
		default:
			emit("Unknown command %q. Type \"help\".", fields[0])
		}
	}
}
