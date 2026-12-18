package main

// WinPod: DroidPod for a Windows PC. The OAuth, MCP, Tailscale Funnel and
// pairing machinery is DroidPod's tsfunnel, reused as-is where possible;
// the Android accessibility backend is replaced by an in-process Win32
// backend (backend_windows.go) and the app UI by this console window.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/ipn/localapi"
	"tailscale.com/tsnet"
)

// AuthCodeRecord has no challenge method: S256 is the only one accepted.
type AuthCodeRecord struct {
	ClientID      string
	RedirectURI   string
	CodeChallenge string
	Scope         string
	ExpiresAt     int64
}

const (
	// maxUnlinkedClients bounds the registrations that never finished pairing.
	// Registering is open to anyone who can reach the endpoint, so without a
	// bound the state file would grow for as long as someone keeps posting.
	maxUnlinkedClients = 50
	// maxRegisterBody bounds a single registration for the same reason.
	maxRegisterBody = 16 << 10
	// Registration is rare in normal use, but the endpoint is unauthenticated
	// and every accepted registration is persisted. This bounds disk churn even
	// when the registrations themselves are within the count and size caps.
	defaultRegistrationsPerHour = 10
)

// The ways the MCP endpoint can be served (TS_MODE).
const (
	modeFunnel  = "funnel"  // public internet, through Tailscale Funnel
	modeTailnet = "tailnet" // devices of the user's tailnet only
	modeLan     = "lan"     // local network only, no Tailscale node
)

// defaultLANAddr is where TS_MODE=lan listens when WINPOD_LAN_ADDR is unset.
// All interfaces are bound on purpose: a loopback-only default could not be
// reached by the agent on another machine, which is the point of LAN mode.
const defaultLANAddr = ":8765"

// parseMode reads TS_MODE. An empty value means Funnel, the default; anything
// unknown is an error rather than a guess, since guessing wrong could publish
// a server its owner meant to keep private.
func parseMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", modeFunnel:
		return modeFunnel, nil
	case modeTailnet:
		return modeTailnet, nil
	case modeLan:
		return modeLan, nil
	}
	return "", fmt.Errorf("TS_MODE must be %q, %q or %q, got %q", modeFunnel, modeTailnet, modeLan, raw)
}

type App struct {
	mu        sync.Mutex
	statePath string
	state     PersistedState
	// stateReadOnly is set when the state file exists but could neither be
	// read nor moved aside. Nothing is written over it.
	stateReadOnly bool
	devices       map[string]*deviceGrant
	authCodes     map[string]AuthCodeRecord
	publicBase    string
	mode          string
	funnelReady   atomic.Bool

	// pairingCode returns the 6-digit code currently shown in the console.
	// It is looked up on every approval so rotating it takes effect
	// immediately. Tests substitute their own.
	pairingCode func() (string, error)
	// pairingMu serializes validation, consumption and rotation of the
	// pairing code. codeMu protects only the displayed value itself.
	pairingMu       sync.Mutex
	consumedPairing string
	codeMu          sync.Mutex
	codeValue       string

	// lastActions is the recent-input log pc_status reports.
	lastMu      sync.Mutex
	lastActions []lastAction

	// desktop is the backend the tool dispatch layer drives: liveDesktopOps
	// in production, a fake in tests (see fake_desktop_test.go).
	desktop desktopOps

	now func() time.Time

	// Pairing attempts are limited globally, not per remote address: Funnel
	// traffic arrives through Tailscale's ingress, and a per-IP limit would
	// not slow a distributed guesser anyway.
	pairFailures    int
	pairLastFailure time.Time
	pairLockedUntil time.Time

	// Device-flow starts are rare and owner-interactive, so a small global
	// rate limit keeps an unauthenticated client from filling the pending
	// grant table faster than requests can expire.
	deviceWindowStart time.Time
	deviceWindowCount int

	// Dynamic registration is open to the network. The fixed-window limiter
	// keeps it from forcing a synchronized state-file write at request rate.
	registerWindowStart  time.Time
	registerWindowCount  int
	registrationsPerHour int

	// bodyTimeout is how long a request body may take to arrive.
	bodyTimeout time.Duration

	// protectConsole is on for the networked server, whose console can show
	// the pairing code and reads privileged commands on stdin. Stdio mode has
	// neither, so the console-protection rules would only block legitimate
	// control for no benefit there.
	protectConsole bool

	// paused is the kill switch set from the console: while it is on,
	// /mcp, new authorizations and token requests are all refused.
	paused atomic.Bool

	lease    *screenLease
	watchdog atomic.Pointer[tsWatchdog]
}

func randomB64(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func sha256B64(s string) string {
	h := sha256.Sum256([]byte(s))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func newApp(stateDir string) *App {
	a := &App{
		statePath:            filepath.Join(stateDir, "mcp-state.json"),
		devices:              make(map[string]*deviceGrant),
		authCodes:            make(map[string]AuthCodeRecord),
		now:                  time.Now,
		bodyTimeout:          publicBodyTimeout,
		protectConsole:       true,
		mode:                 modeFunnel,
		registrationsPerHour: defaultRegistrationsPerHour,
		desktop:              liveDesktopOps{},
	}
	a.pairingCode = a.currentPairingCode
	a.lease = newScreenLease(func() time.Time { return a.now() })
	a.loadState()
	return a
}

func (a *App) baseURL(r *http.Request) string {
	if a.publicBase != "" {
		return a.publicBase
	}
	if r != nullRequest && r.Host != "" {
		return "https://" + r.Host
	}
	return "https://localhost"
}

var nullRequest *http.Request = nil

func setCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, MCP-Protocol-Version, Mcp-Session-Id")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	setCORS(w)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *App) authenticateBearer(r *http.Request) (rpcCaller, bool) {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		return rpcCaller{}, false
	}
	tok := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	if tok == "" {
		return rpcCaller{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.state.Tokens[tokenHash(tok)]
	if !ok {
		return rpcCaller{}, false
	}
	if rec.ExpiresAt > 0 && a.now().UnixMilli() > rec.ExpiresAt {
		return rpcCaller{}, false
	}
	caller := rpcCaller{ClientID: rec.ClientID, Scope: rec.Scope}
	if c, ok := a.state.Clients[rec.ClientID]; ok {
		caller.ClientName = c.ClientName
	}
	// The tray's connected glyph keys off this: any valid bearer request
	// means an agent is actively using the machine right now.
	trayNoteClientActivity()
	return caller, true
}

func (a *App) checkBearer(r *http.Request) bool {
	_, ok := a.authenticateBearer(r)
	return ok
}

func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		setCORS(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	log.Printf("[HTTP] %s %s", methodLabel(r.Method), routeLabel(r.URL.Path))

	switch r.URL.Path {
	case "/", "/health":
		a.handleHealth(w, r)
		return
	case "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp":
		a.handleResourceMetadata(w, r)
		return
	case "/.well-known/oauth-authorization-server", "/.well-known/openid-configuration":
		a.handleServerMetadata(w, r)
		return
	case "/oauth/device":
		a.handleDevice(w, r)
		return
	case "/oauth/verify":
		a.handleVerify(w, r)
		return
	case "/oauth/register":
		a.handleRegister(w, r)
		return
	case "/oauth/authorize":
		a.handleAuthorize(w, r)
		return
	case "/oauth/token":
		a.handleToken(w, r)
		return
	case "/mcp":
		if a.handleMCP(w, r) {
			return
		}
	}

	writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "path": r.URL.Path})
}

// stateDirFor picks where tsnet state and the OAuth state file live:
// WINPOD_STATE_DIR / TS_STATE_DIR if set, else %APPDATA%\WinPod on Windows
// (os.UserConfigDir), else ./winpod-state next to wherever it was launched.
func stateDirFor() string {
	if dir := os.Getenv("WINPOD_STATE_DIR"); dir != "" {
		return dir
	}
	if dir := os.Getenv("TS_STATE_DIR"); dir != "" {
		return dir
	}
	if cfg, err := os.UserConfigDir(); err == nil && cfg != "" {
		return filepath.Join(cfg, "WinPod")
	}
	return "./winpod-state"
}

func main() {
	log.SetFlags(log.Ltime)
	if wantsStdio(os.Args[1:], os.Getenv) {
		if err := runStdio(); err != nil {
			log.Fatalf("stdio: %v", err)
		}
		return
	}
	if hasLauncherArg(os.Args[1:]) {
		runLauncher()
		return
	}
	if cmd := autostartCommand(os.Args[1:]); cmd != "" {
		if err := runAutostartCommand(cmd, os.Stdout); err != nil {
			log.Fatalf("%s: %v", cmd, err)
		}
		return
	}
	platformSetConsoleTitle(consoleWindowTitle)
	// Try to exclude the console from screen capture before any pairing
	// code can be printed. This is best-effort hardening rather than the
	// primary protection: console windows can belong to a separate console
	// host and reject the affinity. The desktop guard tracks whether the
	// pairing code is actually visible.
	if platformExcludeConsoleFromCapture() {
		consoleCaptureExcluded.Store(true)
	} else {
		emit("WARNING: this window could not be excluded from screen capture. While a pairing code is shown, screenshots are refused if it is visible; input is refused while it is focused. Minimize it when not pairing.")
	}

	hostname := os.Getenv("TS_HOSTNAME")
	if hostname == "" {
		hostname = "winpod"
	}
	stateDir := stateDirFor()
	stateLock, err := acquireInstanceLock(stateDir)
	if err != nil {
		log.Fatalf("%v", err)
	}
	defer stateLock.Close()

	// Checked before anything is brought up: see parseMode.
	mode, err := parseMode(os.Getenv("TS_MODE"))
	if err != nil {
		log.Fatalf("MODE_ERROR=%v", err)
	}

	app := newApp(stateDir)
	app.mode = mode
	app.setPaused(os.Getenv("WINPOD_PAUSED") == "1")

	emit("WinPod starting (mode=%s). State directory: %s", mode, stateDir)
	app.rotatePairingCode("this run")
	// The first pairing can only be done in person, and before it no client
	// exists that could screenshot the code - so it is safe and necessary to
	// show it. With clients already paired, showing it would hand a read-only
	// client the elevation secret on every restart.
	if app.controlStatus().ClientCount == 0 {
		app.revealPairingCode()
	}
	go app.serveConsole()

	// The tray icon owns console visibility from here on. Supervised agents
	// auto-hide once the startup grace passes (unless pairing attention is
	// required); manual starts only gain the icon and the click toggle.
	launchTray(hasSupervisedArg(os.Args[1:]), func() bool {
		return app.controlStatus().ClientCount == 0
	}, stateDir, app.isPaused, app.setPaused)

	var ln net.Listener
	if mode == modeLan {
		// LAN mode is deliberately self-contained: no tsnet node, no
		// Tailscale sign-in, nothing exposed beyond the local network.
		// OAuth, the pairing code and the desktop guard still apply
		// exactly as they do for the Tailscale modes.
		ln, app.publicBase, err = listenLAN()
		if err != nil {
			log.Fatalf("LAN listener failed: %v", err)
		}
	} else {
		srv := &tsnet.Server{
			Hostname: hostname,
			Dir:      stateDir,
			AuthKey:  os.Getenv("TS_AUTHKEY"),
			UserLogf: userLogf,
		}
		defer srv.Close()

		// Up blocks until the node is logged in. On first run that means waiting
		// for the owner to open the sign-in link userLogf prints; the long
		// timeout just makes sure a stale login URL is eventually reissued.
		emit("Connecting to Tailscale as %q ...", hostname)
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
		st, err := srv.Up(ctx)
		cancel()
		if err != nil {
			log.Fatalf("tsnet.Up failed: %v", err)
		}
		dnsName := strings.TrimSuffix(st.Self.DNSName, ".")
		app.publicBase = "https://" + dnsName

		lc, err := srv.LocalClient()
		if err != nil {
			log.Fatalf("tsnet.LocalClient failed: %v", err)
		}

		if mode == modeTailnet {
			ln = listenTailnet(srv, lc)
		} else {
			ln = listenFunnel(srv, lc)
		}

		// Monitor runtime Tailscale health: detect key expiry / NeedsLogin and
		// try a rebind if stuck offline. Unlike on the phone there is no
		// supervisor to restart this process, so a stuck node is reported in
		// the console instead of exiting.
		watchdogCtx, watchdogCancel := context.WithCancel(context.Background())
		defer watchdogCancel()
		wd := newTSWatchdog(
			app.now,
			nil, // hostOnline: tsnet's own status polling is the signal on a PC
			func(ctx context.Context, reason string) (bool, error) {
				return true, triggerLocalRebind(ctx, lc)
			},
			lc.StartLoginInteractive,
			func(reason string) {
				if hasSupervisedArg(os.Args[1:]) {
					// Running under the launcher: a non-zero exit is
					// what tells it to restart the agent, so a stuck
					// node recovers without anyone reading the console.
					emit("Tailscale looks stuck (%s); exiting so the launcher restarts WinPod.", reason)
					os.Exit(1)
				}
				emit("Tailscale looks stuck (%s). Check this PC's internet connection; if it does not recover, close WinPod and run it again.", reason)
			},
		)
		app.watchdog.Store(wd)
		go wd.run(watchdogCtx, lc, watchdogPollInterval)

		// Provision the Let's Encrypt cert up front so the first client request
		// does not stall on ACME.
		go func() {
			warmCert(lc, dnsName)
			app.printReadyBanner()
		}()
	}
	defer ln.Close()
	app.funnelReady.Store(true)

	serveErr := make(chan error, 2)
	public := limitListener(ln, maxPublicConns)
	go func() { serveErr <- newPublicServer(app).Serve(public) }()

	if mode == modeLan {
		app.printReadyBanner()
	}

	if err := <-serveErr; err != nil {
		log.Fatalf("http.Serve failed: %v", err)
	}
}

// listenFunnel blocks until the Funnel listener is up. Funnel being disabled
// for the tailnet is a state the user fixes in the Tailscale admin console,
// so it is reported with the help link and retried in place instead of
// exiting, which would tear the tsnet node down every few seconds.
func listenFunnel(srv *tsnet.Server, lc *local.Client) net.Listener {
	lastMsg := ""
	for {
		ln, err := srv.ListenFunnel("tcp", ":443")
		if err == nil {
			emit("Funnel listening.")
			return ln
		}
		if msg := err.Error(); msg != lastMsg {
			lastMsg = msg
			emit("Funnel is not available yet: %s", msg)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			if resp, qerr := lc.QueryFeature(ctx, "funnel"); qerr == nil && resp != nil && resp.URL != "" {
				emit("ACTION NEEDED: open this link to enable Funnel for your tailnet, then WinPod will continue on its own:")
				emit("  %s", resp.URL)
			}
			cancel()
		}
		time.Sleep(5 * time.Second)
	}
}

// listenTailnet blocks until the tailnet-only HTTPS listener is up. It serves
// the same handler with the same Let's Encrypt certificate as Funnel mode,
// but only devices of the tailnet can connect. HTTPS being disabled for the
// tailnet is reported and retried, like a missing Funnel.
func listenTailnet(srv *tsnet.Server, lc *local.Client) net.Listener {
	lastMsg := ""
	for {
		// An earlier run in Funnel mode leaves its Funnel switch in the node's
		// stored serve config. Clear it first, so the node stops accepting
		// public traffic before the private listener comes up.
		err := disableFunnel(lc)
		if err != nil {
			err = fmt.Errorf("could not switch Funnel off: %w", err)
		} else {
			var ln net.Listener
			if ln, err = srv.ListenTLS("tcp", ":443"); err == nil {
				emit("Tailnet-only listening.")
				return ln
			}
		}
		if msg := err.Error(); msg != lastMsg {
			lastMsg = msg
			emit("Tailnet HTTPS is not available yet: %s", msg)
			emit("Enable HTTPS certificates for your tailnet in the Tailscale admin console (DNS page); WinPod keeps retrying.")
		}
		time.Sleep(5 * time.Second)
	}
}

// listenLAN brings up the local-network listener: plain TCP on
// WINPOD_LAN_ADDR (default :8765), optionally wrapped in TLS when
// WINPOD_LAN_CERT and WINPOD_LAN_KEY point at a PEM certificate and key.
// It returns the listener and the base URL clients should use. No Tailscale
// node is started in this mode; OAuth, pairing, scopes and the desktop guard
// still protect every request.
func listenLAN() (net.Listener, string, error) {
	addr := strings.TrimSpace(os.Getenv("WINPOD_LAN_ADDR"))
	if addr == "" {
		addr = defaultLANAddr
	}
	certFile := strings.TrimSpace(os.Getenv("WINPOD_LAN_CERT"))
	keyFile := strings.TrimSpace(os.Getenv("WINPOD_LAN_KEY"))
	if (certFile == "") != (keyFile == "") {
		return nil, "", fmt.Errorf("WINPOD_LAN_CERT and WINPOD_LAN_KEY must be set together")
	}
	override := strings.TrimSpace(os.Getenv("WINPOD_LAN_URL"))
	if override != "" {
		lower := strings.ToLower(override)
		if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
			return nil, "", fmt.Errorf("WINPOD_LAN_URL must start with http:// or https://, got %q", override)
		}
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, "", fmt.Errorf("cannot listen on %s: %w", addr, err)
	}
	scheme := "http"
	if certFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			_ = ln.Close()
			return nil, "", fmt.Errorf("cannot load WINPOD_LAN_CERT/WINPOD_LAN_KEY: %w", err)
		}
		ln = tls.NewListener(ln, &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		})
		scheme = "https"
	}

	base := lanBaseURL(scheme, ln.Addr(), override)
	emit("LAN listening on %s.", ln.Addr())
	if scheme == "http" {
		emit("Note: LAN mode without WINPOD_LAN_CERT uses plain HTTP; agents still need OAuth and the pairing code. Use it only on a network you trust.")
	}
	return ln, base, nil
}

// lanBaseURL picks the URL printed in the console and used in OAuth metadata.
// An explicit WINPOD_LAN_URL wins; otherwise the listener address is used,
// substituting a detected LAN address when the listener is bound to all
// interfaces so the printed URL is copy-pasteable from another machine.
func lanBaseURL(scheme string, addr net.Addr, override string) string {
	if override != "" {
		return strings.TrimRight(override, "/")
	}
	host, port := "", "8765"
	if addr != nil {
		if h, p, err := net.SplitHostPort(addr.String()); err == nil {
			host, port = h, p
		}
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		if ip := detectLANIP(); ip != "" {
			host = ip
		} else {
			host = "localhost"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// detectLANIP returns the first private IPv4 address of an up, non-loopback
// interface, falling back to any non-loopback IPv4. It only shapes the
// printed/advertised URL; binding is governed by WINPOD_LAN_ADDR.
func detectLANIP() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	fallback := ""
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			if ip4.IsPrivate() {
				return ip4.String()
			}
			if fallback == "" {
				fallback = ip4.String()
			}
		}
	}
	return fallback
}

// disableFunnel removes every Funnel permission from the node's serve config.
func disableFunnel(lc *local.Client) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sc, err := lc.GetServeConfig(ctx)
	if err != nil {
		return err
	}
	if !clearFunnel(sc) {
		return nil
	}
	if err := lc.SetServeConfig(ctx, sc); err != nil {
		return err
	}
	emit("Funnel switched off for tailnet-only mode.")
	return nil
}

// clearFunnel strips the Funnel permissions from sc and reports whether
// there were any.
func clearFunnel(sc *ipn.ServeConfig) bool {
	if sc == nil || len(sc.AllowFunnel) == 0 {
		return false
	}
	sc.AllowFunnel = nil
	return true
}

func warmCert(lc *local.Client, domain string) {
	backoff := 15 * time.Second
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		_, _, err := lc.CertPair(ctx, domain)
		cancel()
		if err == nil {
			return
		}
		emit("Waiting for the TLS certificate for %s (%v); retrying...", domain, err)
		time.Sleep(backoff)
		// Stay well under Let's Encrypt's failed-validation limits.
		if backoff *= 2; backoff > 10*time.Minute {
			backoff = 10 * time.Minute
		}
	}
}

// The watchdog's rebind hook: a localapi endpoint only this process can
// reach (tsnet's local API is in-process), asking the backend to poll its
// interfaces and rebind magicsock sockets.
const localRebindPath = "winpod-rebind"

func init() {
	localapi.Register(localRebindPath, func(h *localapi.Handler, w http.ResponseWriter, r *http.Request) {
		if !h.PermitWrite {
			http.Error(w, "rebind denied", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		lb := h.LocalBackend()
		if lb == nil {
			http.Error(w, "backend unavailable", http.StatusServiceUnavailable)
			return
		}
		if nm := lb.NetMon(); nm != nil {
			nm.InjectEvent()
		}
		if lb.MagicConn() != nil {
			if err := lb.DebugRebind(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	})
}

func triggerLocalRebind(ctx context.Context, lc *local.Client) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://local-tailscaled.sock/localapi/v0/"+localRebindPath, nil)
	if err != nil {
		return err
	}
	resp, err := lc.DoLocalRequest(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("localapi rebind status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
