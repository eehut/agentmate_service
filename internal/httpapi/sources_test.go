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
	relay := remote.NewServer(local, usage, access, remote.AccessInfo{Token: access.Token, Fingerprint: remote.Fingerprint(cert)}, logger)
	h := NewDaemon(local, logger, usage, nil, relay)
	w := localRequest(h, "GET", "/v1/runtime", nil, "", "127.0.0.1:4000")
	if w.Code != 200 || strings.Contains(w.Body.String(), access.Token) {
		t.Fatal("secret exposed")
	}
	if w := localRequest(h, "POST", "/v1/access/export", nil, "http://evil.example", "127.0.0.1:4000"); w.Code != 403 {
		t.Fatal(w.Code)
	}
	w = localRequest(h, "POST", "/v1/access/export", nil, "http://127.0.0.1:8767", "127.0.0.1:4000")
	if w.Code != 200 || !strings.Contains(w.Body.String(), access.Token) || strings.Contains(w.Body.String(), "PRIVATE KEY") {
		t.Fatal("export failed")
	}
}

func TestConcurrentSourceChangesPreserveAllUpdates(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	path := filepath.Join(t.TempDir(), "config.json")
	manager, err := sources.New(path, service.NewManager(time.Minute, logger), codexusage.New(), logger)
	if err != nil {
		t.Fatal(err)
	}
	h := NewUnified(nil, manager, logger, nil, nil)
	const count = 8
	var workers sync.WaitGroup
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
	if err != nil || len(stored.Sources) != count {
		t.Fatalf("persisted changes: %v %v", stored, err)
	}
}
