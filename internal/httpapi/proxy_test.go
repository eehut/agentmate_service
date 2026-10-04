package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/proxy"
	"agentmate/internal/remote"
	"agentmate/internal/service"
)

func localRequest(h http.Handler, method, path string, input any, origin, remoteAddr string) *httptest.ResponseRecorder {
	data, _ := json.Marshal(input)
	r := httptest.NewRequest(method, "http://127.0.0.1:8767"+path, bytes.NewReader(data))
	r.RemoteAddr = remoteAddr
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestProxyWebConfigurationAndLocalWriteGuard(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager, err := proxy.New(filepath.Join(t.TempDir(), "proxy.json"), logger)
	if err != nil {
		t.Fatal(err)
	}
	h := NewProxy(manager, logger, nil)
	config := manager.View().Config
	secret := remote.RandomID()
	config.Servers = []proxy.ServerConfig{{ID: "first", Name: "WSL", URL: "https://127.0.0.1:8766", Token: secret, Fingerprint: strings.Repeat("a", 64)}}
	for _, test := range []struct{ origin, addr string }{{"http://evil.example", "127.0.0.1:4000"}, {"http://127.0.0.1:8767", "192.168.1.10:4000"}, {"", "127.0.0.1:4000"}} {
		if w := localRequest(h, "PUT", "/v1/proxy-config", config, test.origin, test.addr); w.Code != 403 {
			t.Fatalf("unsafe write %d", w.Code)
		}
	}
	w := localRequest(h, "PUT", "/v1/proxy-config", config, "http://127.0.0.1:8767", "127.0.0.1:4000")
	if w.Code != 200 {
		t.Fatalf("save %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), secret) || !strings.Contains(w.Body.String(), `"has_token":true`) {
		t.Fatal("credential redaction failed")
	}
	if manager.View().Config.Selected != "first" {
		t.Fatal("singleton not selected")
	}
	for _, path := range []string{"/v1/proxy-config", "/v1/runtime", "/v1/status", "/v1/devices", "/v1/codex-usage"} {
		w := localRequest(h, "GET", path, nil, "", "127.0.0.1:4000")
		if w.Code != 200 || strings.Contains(w.Body.String(), secret) {
			t.Fatalf("view %s %d", path, w.Code)
		}
	}
	for _, path := range []string{"/v1/events", "/v1/context-usage", "/v1/proxy-access/export"} {
		if w := localRequest(h, "POST", path, map[string]string{}, "http://127.0.0.1:8767", "127.0.0.1:4000"); w.Code != 404 {
			t.Fatalf("proxy exposes %s", path)
		}
	}
	config = manager.View().Config
	config.Servers = append(config.Servers, proxy.ServerConfig{ID: "second", Name: "Server", URL: "https://server.example:8766"})
	if err := manager.Update(config); err != nil {
		t.Fatal(err)
	}
	w = localRequest(h, "POST", "/v1/proxy-selection", map[string]string{"id": "second"}, "http://127.0.0.1:8767", "127.0.0.1:4000")
	if w.Code != 200 || manager.View().Config.Selected != "second" {
		t.Fatal("selection failed")
	}
}

func TestAccessExportIsExplicitAndLocal(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	access, cert, err := remote.LoadAccess(filepath.Join(t.TempDir(), "server.json"))
	if err != nil {
		t.Fatal(err)
	}
	manager := service.NewManager(time.Minute, logger)
	usage := codexusage.New()
	relay := remote.NewServer(manager, usage, access, remote.AccessInfo{Token: access.Token, Fingerprint: remote.Fingerprint(cert)}, logger)
	h := NewDaemon(manager, logger, usage, nil, relay)
	w := localRequest(h, "GET", "/v1/runtime", nil, "", "127.0.0.1:4000")
	if w.Code != 200 || strings.Contains(w.Body.String(), access.Token) {
		t.Fatal("ordinary view exposes access token")
	}
	if w := localRequest(h, "POST", "/v1/proxy-access/export", nil, "http://other.example", "127.0.0.1:4000"); w.Code != 403 {
		t.Fatal("unsafe access export")
	}
	w = localRequest(h, "POST", "/v1/proxy-access/export", nil, "http://127.0.0.1:8767", "127.0.0.1:4000")
	if w.Code != 200 || !strings.Contains(w.Body.String(), access.Token) || strings.Contains(w.Body.String(), "PRIVATE KEY") {
		t.Fatal("explicit access export failed")
	}
}
