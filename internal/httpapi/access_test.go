package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentmate/internal/nodeconfig"
	"agentmate/internal/service"
	"agentmate/internal/sources"
	"agentmate/internal/update"
)

func panelFixture(t *testing.T) (*Server, string) {
	t.Helper()
	root := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	local := service.NewManager(time.Minute, logger)
	manager, err := sources.New(filepath.Join(root, "config.json"), local, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	access, err := LoadPanelAccess(filepath.Join(root, "web-access.json"))
	if err != nil {
		t.Fatal(err)
	}
	return &Server{manager: local, statusSource: manager, sources: manager, logger: logger, access: access, listen: manager.View().Config.Listen, listenEditable: true, instanceID: "first-runtime"}, root
}

func panelRequest(s *Server, method, path, body, origin, addr string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
	r.RemoteAddr = addr
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	return w
}

func setupPanel(t *testing.T, s *Server) *http.Cookie {
	t.Helper()
	w := panelRequest(s, "POST", "/v1/auth/setup", `{"password":"first-password"}`, "http://127.0.0.1:8765", "127.0.0.1:4000", nil)
	if w.Code != 200 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("setup: %d %s", w.Code, w.Body.String())
	}
	return w.Result().Cookies()[0]
}

func TestPanelPasswordLifecycle(t *testing.T) {
	s, root := panelFixture(t)
	local, addr := "http://127.0.0.1:8765", "127.0.0.1:4000"
	for _, path := range []string{"/v1/status", "/v1/sessions", "/v1/runtime", "/v1/codex-usage", "/v1/devices", "/v1/peripherals", "/v1/sources", "/v1/settings", "/v1/web-access", "/v1/access/export", "/v1/update", "/v1/restart"} {
		if w := panelRequest(s, "GET", path, "", local, addr, nil); w.Code != 401 {
			t.Fatalf("unprotected %s: %d", path, w.Code)
		}
	}
	for _, tc := range []struct{ origin, addr string }{
		{"http://192.168.1.2:8765", "192.168.1.5:4000"},
		{"http://evil.example:8765", addr}, // Loopback client with a rebinding Host.
	} {
		w := panelRequest(s, "POST", "/v1/auth/setup", `{"password":"first-password"}`, tc.origin, tc.addr, nil)
		if w.Code != 403 || s.access.HasPassword() {
			t.Fatal("unsafe setup accepted", w.Code)
		}
	}
	for _, body := range []string{`null`, `{}`, `{"password":"short"}`, `{"password":"first-password","other":true}`, `{"password":"first-password"} {}`} {
		if w := panelRequest(s, "POST", "/v1/auth/setup", body, local, addr, nil); w.Code != 400 {
			t.Fatal("invalid setup", w.Code, w.Body.String())
		}
	}
	cookie := setupPanel(t, s)
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Secure || cookie.MaxAge != 86400 || cookie.Path != "/" {
		t.Fatal("unsafe cookie", cookie)
	}
	path := filepath.Join(root, "web-access.json")
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "first-password") {
		t.Fatal("password not safely stored", err)
	}
	info, err := os.Stat(path)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatal("unsafe credential permissions", err)
	}
	if w := panelRequest(s, "GET", "/v1/status", "", local, addr, cookie); w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("login did not unlock panel", w.Code)
	}
	if w := panelRequest(s, "POST", "/v1/auth/setup", `{"password":"another-password"}`, local, addr, nil); w.Code != 409 {
		t.Fatal("initial password overwritten", w.Code)
	}
	lan := "http://192.168.1.2:8765"
	w := panelRequest(s, "POST", "/v1/auth/login", `{"password":"first-password"}`, lan, "192.168.1.5:4000", nil)
	if w.Code != 200 {
		t.Fatal("LAN login", w.Code, w.Body.String())
	}
	other := w.Result().Cookies()[0]
	// A valid session never authorizes a cross-origin mutation.
	r := httptest.NewRequest("PATCH", local+"/v1/settings", strings.NewReader(`{"session_timeout":"30m"}`))
	r.RemoteAddr = addr
	r.AddCookie(cookie)
	r.Header.Set("Origin", "http://evil.example")
	r.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin write accepted", w.Code)
	}
	w = panelRequest(s, "POST", "/v1/auth/password", `{"current_password":"wrong","password":"second-password"}`, local, addr, cookie)
	if w.Code != 401 {
		t.Fatal("password changed without old password", w.Code)
	}
	w = panelRequest(s, "POST", "/v1/auth/password", `{"current_password":"first-password","password":"second-password"}`, local, addr, cookie)
	if w.Code != 200 {
		t.Fatal("password change", w.Code, w.Body.String())
	}
	newCookie := w.Result().Cookies()[0]
	for _, old := range []*http.Cookie{cookie, other} {
		if w := panelRequest(s, "GET", "/v1/status", "", local, addr, old); w.Code != 401 {
			t.Fatal("old session survived password change", w.Code)
		}
	}
	backups, _ := filepath.Glob(path + ".agentmate-*.bak")
	if len(backups) != 1 {
		t.Fatal("password change not backed up", backups)
	}
	reloaded, err := LoadPanelAccess(path)
	if err != nil || !reloaded.HasPassword() {
		t.Fatal("password reload", err)
	}
	s.access = reloaded
	if w := panelRequest(s, "GET", "/v1/status", "", local, addr, newCookie); w.Code != 401 {
		t.Fatal("login sessions persisted")
	}
	w = panelRequest(s, "POST", "/v1/auth/login", `{"password":"second-password"}`, local, addr, nil)
	if w.Code != 200 {
		t.Fatal("durable password login", w.Code)
	}
	newCookie = w.Result().Cookies()[0]
	w = panelRequest(s, "POST", "/v1/auth/logout", `{}`, local, addr, newCookie)
	if w.Code != 200 || w.Result().Cookies()[0].MaxAge != -1 {
		t.Fatal("logout failed", w.Code)
	}
	if w := panelRequest(s, "GET", "/v1/status", "", local, addr, newCookie); w.Code != 401 {
		t.Fatal("logged-out cookie accepted", w.Code)
	}
}

func TestPanelLoginLimitsAndExpiry(t *testing.T) {
	s, _ := panelFixture(t)
	cookie := setupPanel(t, s)
	// Password hashing is slower with -race; test attempts at one logical instant.
	now := time.Now()
	s.access.now = func() time.Time { return now }
	s.access.refilled = now
	for i := 0; i < 5; i++ {
		w := panelRequest(s, "POST", "/v1/auth/login", `{"password":"wrong"}`, "http://127.0.0.1:8765", "127.0.0.1:4000", nil)
		if w.Code != 401 {
			t.Fatal("wrong password", w.Code)
		}
	}
	w := panelRequest(s, "POST", "/v1/auth/login", `{"password":"wrong"}`, "http://127.0.0.1:8765", "127.0.0.1:4000", nil)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatal("unbounded password guesses", w.Code)
	}
	s.access.mu.Lock()
	for key := range s.access.sessions {
		s.access.sessions[key] = now.Add(-time.Second)
	}
	s.access.mu.Unlock()
	if w := panelRequest(s, "GET", "/v1/status", "", "http://127.0.0.1:8765", "127.0.0.1:4000", cookie); w.Code != 401 {
		t.Fatal("expired session accepted")
	}
}

func TestPanelPersistenceFailureAndInvalidCredentials(t *testing.T) {
	s, root := panelFixture(t)
	path := filepath.Join(root, "web-access.json")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	w := panelRequest(s, "POST", "/v1/auth/setup", `{"password":"first-password"}`, "http://127.0.0.1:8765", "127.0.0.1:4000", nil)
	if w.Code != 500 || s.access.HasPassword() || len(w.Result().Cookies()) != 0 {
		t.Fatal("failed save changed auth state", w.Code)
	}
	if _, err := LoadPanelAccess(path); err == nil {
		t.Fatal("credential directory accepted")
	}
	bad := filepath.Join(root, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"salt":"00","hash":"00"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPanelAccess(bad); err == nil {
		t.Fatal("invalid stored hash accepted")
	}
}

func TestWebAccessSettingsAndLocalHookIsolation(t *testing.T) {
	s, root := panelFixture(t)
	cookie := setupPanel(t, s)
	lan, addr := "http://192.168.1.2:8765", "192.168.1.5:4000"
	before := s.sources.View().Config
	for _, enabled := range []bool{true, false} {
		body, _ := json.Marshal(map[string]bool{"external_access": enabled})
		w := panelRequest(s, "PATCH", "/v1/web-access", string(body), lan, addr, cookie)
		if w.Code != 200 {
			t.Fatal("LAN settings save", w.Code, w.Body.String())
		}
		cfg, err := nodeconfig.Load(filepath.Join(root, "config.json"))
		if err != nil || nodeconfig.ExternalAccess(cfg.Listen) != enabled || cfg.HookListen != before.HookListen || cfg.RemoteListen != before.RemoteListen {
			t.Fatal("listener independence lost", cfg, err)
		}
		var view webAccessView
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.RestartRequired != enabled || view.ActiveListen != before.Listen {
			t.Fatal("wrong active listener", view, err)
		}
	}
	// Authenticated LAN users can configure sessions, but cannot inject hook events.
	if w := panelRequest(s, "PATCH", "/v1/settings", `{"session_timeout":"30m"}`, lan, addr, cookie); w.Code != 200 {
		t.Fatal("LAN session settings", w.Code)
	}
	for _, path := range []string{"/v1/events", "/v1/context-usage"} {
		if w := panelRequest(s, "POST", path, `{}`, lan, addr, cookie); w.Code != 403 {
			t.Fatal("LAN hook accepted", w.Code)
		}
	}
	r := httptest.NewRequest("POST", "http://127.0.0.1:8765/v1/events", strings.NewReader(`{"provider":"codex","session_id":"one","event":"working"}`))
	r.RemoteAddr = "127.0.0.1:4000"
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != 202 {
		t.Fatal("local HTTP hook requires panel password", w.Code, w.Body.String())
	}
	if w := panelRequest(s, "POST", "/v1/events", `{}`, "http://127.0.0.1:8765", "127.0.0.1:4000", nil); w.Code != 403 {
		t.Fatal("browser hook accepted", w.Code)
	}
	for _, body := range []string{`{}`, `null`, `{"external_access":null}`, `{"external_access":"true"}`, `{"external_access":true,"listen":"0.0.0.0:1"}`, `{"external_access":true} {}`} {
		if w := panelRequest(s, "PATCH", "/v1/web-access", body, lan, addr, cookie); w.Code != 400 {
			t.Fatal("invalid access settings accepted", w.Code, w.Body.String())
		}
	}
	configPath := filepath.Join(root, "config.json")
	if err := os.Rename(configPath, configPath+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(configPath, 0700); err != nil {
		t.Fatal(err)
	}
	if w := panelRequest(s, "PATCH", "/v1/web-access", `{"external_access":true}`, lan, addr, cookie); w.Code != 500 || s.sources.View().Config.Listen != before.Listen {
		t.Fatal("failed access save changed configuration", w.Code)
	}
	s.listenEditable = false
	if w := panelRequest(s, "PATCH", "/v1/web-access", `{"external_access":true}`, lan, addr, cookie); w.Code != 409 {
		t.Fatal("CLI override lost", w.Code)
	}
	if w := panelRequest(s, "PATCH", "/v1/web-access", `{"listen":"0.0.0.0:1"}`, lan, addr, cookie); w.Code != 409 {
		t.Fatal("override writable")
	}
}

func TestPanelSecureCookie(t *testing.T) {
	s, _ := panelFixture(t)
	w := panelRequest(s, "POST", "/v1/auth/setup", `{"password":"first-password"}`, "https://127.0.0.1:8765", "127.0.0.1:4000", nil)
	if w.Code != 200 || !w.Result().Cookies()[0].Secure {
		t.Fatal("TLS login cookie is not secure", w.Code)
	}
}

type busyUpdates struct{ fakeUpdates }

func (busyUpdates) Snapshot() update.View {
	return update.View{Operation: &update.Operation{Phase: "installing"}}
}

func TestWebRestartAuthorizationAndHandoff(t *testing.T) {
	s, _ := panelFixture(t)
	cookie := setupPanel(t, s)
	calls := 0
	s.restart = func() { calls++ }
	lan, addr := "http://192.168.1.2:8765", "192.168.1.5:4000"
	if w := panelRequest(s, "POST", "/v1/restart", `{}`, lan, addr, nil); w.Code != 401 || calls != 0 {
		t.Fatal("anonymous restart")
	}
	for _, body := range []string{`null`, `{"command":"anything"}`, `{} {}`} {
		if w := panelRequest(s, "POST", "/v1/restart", body, lan, addr, cookie); w.Code != 400 || calls != 0 {
			t.Fatal("invalid restart", w.Code)
		}
	}
	s.updates = &busyUpdates{}
	if w := panelRequest(s, "POST", "/v1/restart", `{}`, lan, addr, cookie); w.Code != 409 || calls != 0 {
		t.Fatal("restart interrupted update", w.Code)
	}
	s.updates = nil
	w := panelRequest(s, "POST", "/v1/restart", `{}`, lan, addr, cookie)
	if w.Code != 202 || !w.Flushed || calls != 1 {
		t.Fatal("restart not accepted and flushed", w.Code, calls)
	}
	if w := panelRequest(s, "POST", "/v1/restart", `{}`, lan, addr, cookie); w.Code != 409 || calls != 1 {
		t.Fatal("duplicate restart accepted", w.Code, calls)
	}
}
