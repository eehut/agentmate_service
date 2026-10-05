package httpapi

import (
	"agentmate/internal/codexusage"
	"agentmate/internal/nodeconfig"
	"agentmate/internal/remote"
	"agentmate/internal/service"
	"agentmate/internal/sources"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func localRequest(h http.Handler, method, path string, input any, origin, addr string) *httptest.ResponseRecorder {
	data, _ := json.Marshal(input)
	r := httptest.NewRequest(method, "http://127.0.0.1:8767"+path, bytes.NewReader(data))
	r.RemoteAddr = addr
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestUnifiedSourcesAndLocalWriteGuard(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	local := service.NewManager(time.Minute, logger)
	usage := codexusage.New()
	manager, err := sources.New(filepath.Join(t.TempDir(), "config.json"), local, usage, logger)
	if err != nil {
		t.Fatal(err)
	}
	h := NewUnified(local, manager, logger, nil, nil)
	secret := remote.RandomID()
	input := nodeconfig.Source{Name: "wsl", URL: "https://localhost:8766", Token: secret, Enabled: true, Fingerprint: strings.Repeat("a", 64)}
	for _, test := range []struct{ o, a string }{{"http://evil.example", "127.0.0.1:4000"}, {"http://127.0.0.1:8767", "192.168.1.10:4000"}, {"", "127.0.0.1:4000"}} {
		if w := localRequest(h, "POST", "/v1/sources", input, test.o, test.a); w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	w := localRequest(h, "POST", "/v1/sources", input, "http://127.0.0.1:8767", "127.0.0.1:4000")
	if w.Code != 201 || strings.Contains(w.Body.String(), secret) {
		t.Fatal(w.Code, w.Body.String())
	}
	cfg := manager.View().Config
	if cfg.Sources[0].Name != "WSL" || !cfg.Sources[0].HasToken {
		t.Fatal(cfg)
	}
	id := cfg.Sources[0].ID
	w = localRequest(h, "PATCH", "/v1/sources/"+id, map[string]any{"enabled": false}, "http://127.0.0.1:8767", "127.0.0.1:4000")
	if w.Code != 200 || manager.View().Config.Sources[0].Enabled {
		t.Fatal(w.Code)
	}
	for _, path := range []string{"/v1/sources", "/v1/runtime", "/v1/status", "/v1/devices", "/v1/clients", "/v1/codex-usage"} {
		w := localRequest(h, "GET", path, nil, "", "127.0.0.1:4000")
		if w.Code != 200 || strings.Contains(w.Body.String(), secret) {
			t.Fatal(path, w.Code)
		}
	}
	for _, path := range []string{"/v1/proxy-config", "/v1/proxy-selection", "/v1/proxy-access/export", "/v1/proxies/test/devices/test/settings"} {
		if w := localRequest(h, "POST", path, map[string]any{}, "http://127.0.0.1:8767", "127.0.0.1:4000"); w.Code != 404 {
			t.Fatal(path, w.Code)
		}
	}
	if w := localRequest(h, "POST", "/v1/events", map[string]string{"provider": "codex", "session_id": "one", "event": "started"}, "", "127.0.0.1:4000"); w.Code != 202 {
		t.Fatal("local hooks absent", w.Code, w.Body.String())
	}
	w = localRequest(h, "DELETE", "/v1/sources/"+id, nil, "http://127.0.0.1:8767", "127.0.0.1:4000")
	if w.Code != 200 || len(manager.View().Config.Sources) != 0 {
		t.Fatal(w.Code)
	}
}
func TestAccessExportIsExplicitAndLocal(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	access, cert, err := remote.LoadAccess(filepath.Join(t.TempDir(), "server.json"))
	if err != nil {
		t.Fatal(err)
	}
	local := service.NewManager(time.Minute, logger)
	usage := codexusage.New()
	info := remote.AccessInfo{Port: "0.0.0.0:8766", Token: access.Token, Fingerprint: remote.Fingerprint(cert)}
	relay := remote.NewServer(local, usage, access, info, logger)
	h := NewDaemon(local, logger, usage, nil, relay)
	w := localRequest(h, "GET", "/v1/runtime", nil, "", "127.0.0.1:4000")
	if w.Code != 200 || strings.Contains(w.Body.String(), access.Token) {
		t.Fatal("secret exposed")
	}
	for _, tc := range []struct {
		name, method, host, addr, origin, site string
		want                                   int
	}{
		{"CLI GET", "GET", "127.0.0.1:8767", "127.0.0.1:4000", "", "", 200},
		{"IPv6 CLI GET", "GET", "[::1]:8767", "[::1]:4001", "", "", 200},
		{"localhost CLI GET", "GET", "localhost:8767", "127.0.0.1:4002", "", "", 200},
		{"browser GET", "GET", "127.0.0.1:8767", "127.0.0.1:4000", "", "same-origin", 200},
		{"direct browser GET", "GET", "127.0.0.1:8767", "127.0.0.1:4000", "", "none", 200},
		{"same-origin GET", "GET", "127.0.0.1:8767", "127.0.0.1:4000", "http://127.0.0.1:8767", "same-origin", 200},
		{"same-origin POST", "POST", "127.0.0.1:8767", "127.0.0.1:4000", "http://127.0.0.1:8767", "", 200},
		{"POST without Origin", "POST", "127.0.0.1:8767", "127.0.0.1:4000", "", "", 403},
		{"cross-origin POST", "POST", "127.0.0.1:8767", "127.0.0.1:4000", "http://evil.example", "", 403},
		{"cross-origin GET", "GET", "127.0.0.1:8767", "127.0.0.1:4000", "http://evil.example", "", 403},
		{"different port GET", "GET", "127.0.0.1:8767", "127.0.0.1:4000", "http://127.0.0.1:9000", "", 403},
		{"malformed Origin GET", "GET", "127.0.0.1:8767", "127.0.0.1:4000", "://", "", 403},
		{"cross-site GET without Origin", "GET", "127.0.0.1:8767", "127.0.0.1:4000", "", "cross-site", 403},
		{"same-site GET without Origin", "GET", "127.0.0.1:8767", "127.0.0.1:4000", "", "same-site", 403},
		{"remote GET", "GET", "127.0.0.1:8767", "192.168.1.10:4000", "", "", 403},
		{"remote POST", "POST", "127.0.0.1:8767", "192.168.1.10:4000", "http://127.0.0.1:8767", "", 403},
		{"nonlocal Host GET", "GET", "evil.example:8767", "127.0.0.1:4000", "", "", 403},
		{"malformed address GET", "GET", "127.0.0.1:8767", "invalid", "", "", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "http://"+tc.host+"/v1/access/export", nil)
			r.RemoteAddr = tc.addr
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Sec-Fetch-Site", tc.site)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d", w.Code, tc.want)
			}
			if tc.want != http.StatusOK {
				if strings.Contains(w.Body.String(), access.Token) {
					t.Fatal("rejected request exposed token")
				}
				return
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("export response must not be cached")
			}
			var got remote.AccessInfo
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got != info || strings.Contains(w.Body.String(), "private_key") || strings.Contains(w.Body.String(), "PRIVATE KEY") {
				t.Fatal("export must return existing public access information and token only")
			}
		})
	}
	for _, handler := range []http.Handler{NewDaemon(local, logger, usage, nil, nil), relay.Handler()} {
		w := localRequest(handler, "GET", "/v1/access/export", nil, "", "127.0.0.1:4000")
		if w.Code != http.StatusNotFound {
			t.Fatalf("export without relay or on remote listener = %d, want 404", w.Code)
		}
	}
}

func TestConcurrentSourceChangesPreserveAllUpdates(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	path := filepath.Join(t.TempDir(), "config.json")
	local := service.NewManager(time.Minute, logger)
	manager, err := sources.New(path, local, codexusage.New(), logger)
	if err != nil {
		t.Fatal(err)
	}
	h := NewUnified(local, manager, logger, nil, nil)
	const count = 8
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		if w := localRequest(h, "PATCH", "/v1/settings", map[string]string{"session_timeout": "30m"}, "http://127.0.0.1:8767", "127.0.0.1:4000"); w.Code != 200 {
			t.Errorf("save settings: %d %s", w.Code, w.Body.String())
		}
	}()
	workers.Add(1)
	go func() {
		defer workers.Done()
		for i := 0; i < count; i++ {
			local.Expire(time.Now())
			if w := localRequest(h, "GET", "/v1/settings", nil, "", "127.0.0.1:4000"); w.Code != 200 {
				t.Errorf("read settings: %d", w.Code)
			}
		}
	}()
	for i := 0; i < count; i++ {
		workers.Add(1)
		go func(i int) {
			defer workers.Done()
			input := nodeconfig.Source{Name: fmt.Sprintf("NODE%d", i), URL: fmt.Sprintf("https://localhost:%d", 8800+i), Token: remote.RandomID(), Fingerprint: strings.Repeat("a", 64)}
			if w := localRequest(h, "POST", "/v1/sources", input, "http://127.0.0.1:8767", "127.0.0.1:4000"); w.Code != 201 {
				t.Errorf("add source: %d %s", w.Code, w.Body.String())
			}
		}(i)
	}
	workers.Wait()
	config := manager.View().Config
	if len(config.Sources) != count {
		t.Fatalf("lost source additions: %d", len(config.Sources))
	}
	for _, source := range config.Sources {
		workers.Add(1)
		go func(id string) {
			defer workers.Done()
			if w := localRequest(h, "PATCH", "/v1/sources/"+id, map[string]bool{"enabled": true}, "http://127.0.0.1:8767", "127.0.0.1:4000"); w.Code != 200 {
				t.Errorf("enable source: %d", w.Code)
			}
		}(source.ID)
	}
	workers.Wait()
	for _, source := range manager.View().Config.Sources {
		if !source.Enabled {
			t.Errorf("lost enable update: %s", source.Name)
		}
	}
	stored, err := nodeconfig.Load(path)
	if err != nil || len(stored.Sources) != count || stored.SessionTimeout != "30m0s" || local.InactivityTimeout() != 30*time.Minute {
		t.Fatalf("persisted changes: %v %v", stored, err)
	}
}
