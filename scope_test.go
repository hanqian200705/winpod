package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestNormalizeScope(t *testing.T) {
	cases := map[string]string{
		"":                          scopeFull,
		"pc:read pc:control":        scopeFull,
		"pc:control":                "pc:control",
		"pc:control pc:read":        scopeFull,
		"pc:read":                   scopeRead,
		"  pc:read  ":               scopeRead,
		"pc:read offline_access":    scopeRead,
		"openid profile":            scopeFull,
		"pc:read <b>phone:root</b>": scopeRead,
		"pc:input":                  "pc:input",
		"pc:input pc:screen":        "pc:screen pc:input",
		"pc:screen pc:screen":       "pc:screen",
		"pc:input bogus pc:files":   "pc:input pc:files",
	}
	for raw, want := range cases {
		if got := normalizeScope(raw); got != want {
			t.Errorf("normalizeScope(%q) = %q, want %q", raw, got, want)
		}
	}
	if scopeAllowsControl(scopeRead) {
		t.Error("a read-only scope allows control")
	}
	for _, stored := range []string{"", scopeFull, scopeControl, "something-else"} {
		if !scopeAllowsControl(stored) {
			t.Errorf("stored scope %q lost control; only an explicit read-only grant may", stored)
		}
	}
}

// A browser-flow request naming only scopes WinPod does not know must be
// rejected, not normalized into full access. Mixed requests keep dropping
// the unknown parts (the grant never exceeds a named scope) and a missing
// scope keeps its legacy behavior.
func TestAuthorizeRejectsUnknownOnlyScope(t *testing.T) {
	_, _, srv := newTestApp(t)
	clientID := registerClient(t, srv, testRedirect)

	form := authorizeForm(clientID, testCode)
	form.Set("scope", "bogus:scope unknown:thing")
	resp, body := postAuthorize(t, srv, form)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown-only scope: status %d, want 400; body %.200s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "does not know") {
		t.Errorf("rejection page does not explain the unknown scope: %.200s", body)
	}

	// A mixed request still drops the unknown parts and grants the known ones.
	form = authorizeForm(clientID, testCode)
	form.Set("scope", "pc:read unknown:thing")
	resp, _ = postAuthorize(t, srv, form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("mixed scope: status %d, want 302 approval", resp.StatusCode)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	_, out := exchange(t, srv, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {loc.Query().Get("code")},
		"code_verifier": {testVerifier},
		"client_id":     {clientID},
		"redirect_uri":  {testRedirect},
	})
	if granted, _ := out["scope"].(string); granted != scopeRead {
		t.Errorf("mixed scope granted %q, want %q (unknown parts dropped)", granted, scopeRead)
	}
}

// A token approved for pc:read alone lists and reaches only the reading
// tools. Nothing control-scoped gets as far as the backend.
// tools. Nothing control-scoped — desktop input or filesystem access — gets
// as far as the backend.
func TestReadOnlyScopeCannotControl(t *testing.T) {
	app := newTestOnlyApp(t)
	reader := withCaller(context.Background(), rpcCaller{ClientID: "client_r", ClientName: "Reader", Scope: scopeRead})
	driver := withCaller(context.Background(), rpcCaller{ClientID: "client_d", ClientName: "Driver", Scope: scopeFull})

	list := func(ctx context.Context) map[string]bool {
		resp := app.handleRPC(ctx, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
		names := map[string]bool{}
		for _, tool := range resp["result"].(map[string]any)["tools"].([]map[string]any) {
			names[tool["name"].(string)] = true
		}
		return names
	}
	readerTools, driverTools := list(reader), list(driver)
	if len(driverTools) != len(toolActions) {
		t.Fatalf("a full token lists %d tools, want %d", len(driverTools), len(toolActions))
	}
	for name, spec := range toolActions {
		wantVisible := capabilityAllowed(scopeRead, spec.capability)
		if readerTools[name] != wantVisible {
			t.Errorf("read-only tools/list: %s listed=%v, want %v", name, readerTools[name], wantVisible)
		}
	}

	args := map[string]map[string]any{
		"pc_click":            {"x": 1.0, "y": 2.0},
		"pc_type":             {"text": "hello"},
		"pc_key":              {"key": "enter"},
		"pc_scroll":           {"direction": "down"},
		"pc_open_app":         {"app": "notepad"},
		"pc_open_url":         {"url": "https://example.com"},
		"pc_window_focus":     {"handle": "0x1234"},
		"pc_window_maximize":  {"handle": "0x1234"},
		"pc_window_minimize":  {"handle": "0x1234"},
		"pc_window_move":      {"handle": "0x1234", "x": 20.0, "y": 30.0},
		"pc_window_resize":    {"handle": "0x1234", "width": 800.0, "height": 600.0},
		"pc_window_close":     {"handle": "0x1234"},
		"pc_window_terminate": {"handle": "0x1234", "confirm": true},
		"pc_file_list":        {"path": "/tmp"},
		"pc_file_copy":        {"source_path": "/tmp/a", "destination_path": "/tmp/b"},
		"pc_file_move":        {"source_path": "/tmp/a", "destination_path": "/tmp/b"},
		"pc_file_rename":      {"path": "/tmp/a", "new_name": "b"},
		"pc_file_delete":      {"path": "/tmp/a", "confirm": true},
		"pc_file_upload":      {"destination_path": "/tmp/a", "content_base64": "eA=="},
		"pc_file_download":    {"path": "/tmp/a"},
		"pc_clipboard_get":    {},
		"pc_clipboard_set":    {"text": "hello"},
		"pc_system_info":      {},
		"pc_process_list":     {},
		"pc_ui_tree":          {},
		"pc_ui_find":          {},
	}
	for name, spec := range toolActions {
		if capabilityAllowed(scopeRead, spec.capability) {
			continue
		}
		if _, ok := args[name]; !ok {
			t.Fatalf("no arguments for control tool %s; add them to this test", name)
		}
		text, isError := callTool(t, app, reader, name, args[name])
		out := decode(t, text)
		if !isError || out["error_code"] != "insufficient_scope" {
			t.Errorf("%s with a read-only token: isError=%v %v, want insufficient_scope", name, isError, out)
		}
		if spec.mutating && out["outcome"] != outcomeNotSent {
			t.Errorf("%s with a read-only token: outcome %v, want not_sent", name, out["outcome"])
		}
		if !spec.mutating && out["outcome"] != nil {
			t.Errorf("%s is non-mutating but its scope rejection carries outcome: %v", name, out)
		}
		if msg, _ := out["error"].(string); !strings.Contains(msg, spec.capability) {
			t.Errorf("%s: error %q does not name the missing %s scope", name, msg, spec.capability)
		}
	}
	if len(app.lastActionsSnapshot()) != 0 {
		t.Errorf("read-only calls reached the backend: %v", app.lastActionsSnapshot())
	}

	if text, isError := callTool(t, app, reader, "pc_status", map[string]any{}); isError {
		t.Errorf("pc_status with a read-only token failed: %s", text)
	}
	if text, isError := callTool(t, app, driver, "pc_status", map[string]any{}); isError {
		t.Errorf("pc_status with a full token failed: %s", text)
	}
}

// The scope travels from the consent form to the token and survives a refresh.
func TestScopeIsGrantedShownAndKept(t *testing.T) {
	_, _, srv := newTestApp(t)
	clientID := registerClient(t, srv, testRedirect)

	issue := func(scope string) (access, refresh, granted string) {
		t.Helper()
		form := authorizeForm(clientID, testCode)
		if scope == "" {
			form.Del("scope")
		} else {
			form.Set("scope", scope)
		}
		resp, body := postAuthorize(t, srv, form)
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("approve scope %q: status %d, body %s", scope, resp.StatusCode, body)
		}
		loc, _ := url.Parse(resp.Header.Get("Location"))
		status, out := exchange(t, srv, url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {loc.Query().Get("code")},
			"code_verifier": {testVerifier},
			"client_id":     {clientID},
			"redirect_uri":  {testRedirect},
		})
		if status != http.StatusOK {
			t.Fatalf("exchange scope %q: status %d %v", scope, status, out)
		}
		access, _ = out["access_token"].(string)
		refresh, _ = out["refresh_token"].(string)
		granted, _ = out["scope"].(string)
		return
	}
	click := func(token string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+"/mcp", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pc_click","arguments":{"x":1,"y":2}}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		result, _ := out["result"].(map[string]any)
		content, _ := result["content"].([]any)
		if len(content) == 0 {
			t.Fatalf("no tool result in %v", out)
		}
		var payload map[string]any
		_ = json.Unmarshal([]byte(content[0].(map[string]any)["text"].(string)), &payload)
		return resp.StatusCode, payload
	}

	access, refresh, granted := issue("pc:read unknown:thing")
	if granted != scopeRead {
		t.Fatalf("granted scope = %q, want %q", granted, scopeRead)
	}
	if status, out := click(access); status != http.StatusOK || out["error_code"] != "insufficient_scope" {
		t.Fatalf("read-only token: status %d %v, want insufficient_scope", status, out)
	}
	status, out := exchange(t, srv, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID},
	})
	refreshed, _ := out["access_token"].(string)
	if status != http.StatusOK || refreshed == "" || out["scope"] != scopeRead {
		t.Fatalf("refresh: status %d %v, want the same read-only scope", status, out)
	}
	if _, out := click(refreshed); out["error_code"] != "insufficient_scope" {
		t.Fatalf("refreshed read-only token gained control: %v", out)
	}

	// No scope at all, and the scope every current client sends, both keep
	// full access. The desktop backend is a stub in this test, so a call
	// that is let through fails later, with another code.
	for _, scope := range []string{"", "pc:read pc:control"} {
		access, _, granted := issue(scope)
		if granted != scopeFull {
			t.Errorf("scope %q granted %q, want %q", scope, granted, scopeFull)
		}
		// Let-through means only that the scope layer did not reject the
		// call. What the backend then does with it differs by platform: the
		// unsupported-platform stub always errors, while a real Windows
		// desktop may well deliver the input and report no error at all.
		if _, out := click(access); out["error_code"] == "insufficient_scope" {
			t.Errorf("scope %q: %v, want the call let through to the backend", scope, out)
		}
	}
}

func TestConsentPageSaysWhatTheScopeAllows(t *testing.T) {
	_, _, srv := newTestApp(t)
	clientID := registerClient(t, srv, testRedirect)
	page := func(scope string) string {
		form := authorizeForm(clientID, "")
		form.Del("pairing_code")
		form.Set("scope", scope)
		resp, err := http.Get(srv.URL + "/oauth/authorize?" + form.Encode())
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		return b.String()
	}
	readOnly := page("pc:read")
	if !strings.Contains(readOnly, "cannot click") || strings.Contains(readOnly, "pc:control") {
		t.Errorf("read-only consent page does not describe a read-only grant:\n%s", readOnly)
	}
	full := page("pc:read pc:control <script>")
	if !strings.Contains(full, "fully control this PC") || strings.Contains(full, "script") {
		t.Errorf("full consent page is wrong or shows an unknown scope:\n%s", full)
	}
	narrow := page("pc:files pc:clipboard")
	if !strings.Contains(narrow, "files") || !strings.Contains(narrow, "clipboard") || strings.Contains(narrow, "fully control") {
		t.Errorf("narrow consent page does not name the granted families:\n%s", narrow)
	}
}

// Fine-grained scopes hide and block exactly the families they do not name,
// independent of one another, while pc:control remains the full umbrella.
func TestGranularScopeEnforcement(t *testing.T) {
	app := newApp(t.TempDir())
	caller := func(scope string) context.Context {
		return withCaller(context.Background(), rpcCaller{ClientID: "c_" + scope, Scope: scope})
	}
	listNames := func(ctx context.Context) map[string]bool {
		resp := app.handleRPC(ctx, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
		names := map[string]bool{}
		for _, tool := range resp["result"].(map[string]any)["tools"].([]map[string]any) {
			names[tool["name"].(string)] = true
		}
		return names
	}

	// A pc:input-only client is blind by choice: input tools are listed and
	// reachable, but screen tools are neither listed nor callable.
	inputOnly := listNames(caller("pc:input"))
	for name, spec := range toolActions {
		wantVisible := spec.capability == scopeInput
		if inputOnly[name] != wantVisible {
			t.Errorf("pc:input tools/list: %s listed=%v, want %v", name, inputOnly[name], wantVisible)
		}
	}
	text, isError := callTool(t, app, caller("pc:input"), "pc_screenshot", map[string]any{})
	out := decode(t, text)
	if !isError || out["error_code"] != "insufficient_scope" {
		t.Errorf("pc:input calling pc_screenshot: isError=%v %v, want insufficient_scope", isError, out)
	}
	errMsg, _ := out["error"].(string)
	if !strings.Contains(errMsg, scopeScreen) {
		t.Errorf("error should name the missing scope, got %q", errMsg)
	}

	// A pc:screen-only client can read but not type.
	text, isError = callTool(t, app, caller("pc:screen"), "pc_type", map[string]any{"text": "x"})
	out = decode(t, text)
	if !isError || out["error_code"] != "insufficient_scope" {
		t.Errorf("pc:screen calling pc_type: isError=%v %v, want insufficient_scope", isError, out)
	}
	if text, isError := callTool(t, app, caller("pc:screen"), "pc_status", map[string]any{}); isError {
		t.Errorf("pc:screen calling pc_status failed: %s", text)
	}

	// Input tools called with pc:input fail on this non-Windows test platform,
	// but never with insufficient_scope: the capability check passed.
	text, _ = callTool(t, app, caller("pc:input"), "pc_key", map[string]any{"key": "enter"})
	out = decode(t, text)
	if out["error_code"] == "insufficient_scope" {
		t.Errorf("pc:input calling pc_key was scope-rejected: %v", out)
	}

	// The umbrella still reaches every family, and a legacy read-only token
	// expands to exactly the screen capability.
	if !capabilityAllowed(scopeControl, scopeInput) || !capabilityAllowed(scopeControl, scopeSystem) {
		t.Error("pc:control must cover every current and future capability")
	}
	if capabilityAllowed(scopeRead, scopeInput) {
		t.Error("pc:read must not allow input")
	}
	if capabilityAllowed("pc:input", scopeScreen) {
		t.Error("pc:input must not imply screen reading")
	}
}
