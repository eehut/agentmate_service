package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentmate/internal/model"
	"agentmate/internal/nodeconfig"
	"agentmate/internal/remote"
	"agentmate/internal/service"
	"agentmate/internal/sources"
)

func TestSessionSettingsSaveAndReload(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	path := filepath.Join(t.TempDir(), "config.json")
	local := service.NewManager(5*time.Minute, logger)
	manager, err := sources.New(path, local, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	config := manager.View().Config
	secret := remote.RandomID()
	config.Sources = []nodeconfig.Source{{ID: "remote", Name: "WSL", URL: "https://remote.example", Token: secret}}
	if err := manager.Update(config); err != nil {
		t.Fatal(err)
	}
	h := NewUnified(local, manager, logger, nil, nil)
	// Reads show the active value, including an invocation-only CLI override.
	if err := local.SetInactivityTimeout(15 * time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"/v1/settings", "/v1/runtime"} {
		w := localRequest(h, "GET", route, nil, "", "127.0.0.1:4000")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"session_timeout_minutes":15`) || strings.Contains(w.Body.String(), secret) {
			t.Fatalf("active settings %s: %d %s", route, w.Code, w.Body.String())
		}
	}
	base := time.Now()
	if _, err := local.Apply(model.AgentEvent{Provider: "codex", SessionID: "long", Event: model.EventWorking, Timestamp: base}); err != nil {
		t.Fatal(err)
	}
	w := localRequest(h, "PATCH", "/v1/settings", map[string]string{"session_timeout": "30m"}, "http://127.0.0.1:8767", "127.0.0.1:4000")
	var got sessionSettings
	if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != 200 || err != nil || got.SessionTimeoutMinutes != 30 {
		t.Fatalf("save: %d %s, %v", w.Code, w.Body.String(), err)
	}
	if local.InactivityTimeout() != 30*time.Minute || local.Expire(base.Add(6*time.Minute)) != 0 {
		t.Fatal("saved timeout did not protect existing long task")
	}
	reloaded, err := nodeconfig.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	timeout, err := reloaded.InactivityTimeout()
	if err != nil || timeout != 30*time.Minute || reloaded.Sources[0].Token != secret || reloaded.Listen != config.Listen || reloaded.HookListen != config.HookListen {
		t.Fatal("saved timeout or unrelated configuration lost", err)
	}
	if fresh := service.NewManager(timeout, logger); fresh.InactivityTimeout() != 30*time.Minute {
		t.Fatal("restart lost timeout")
	}
	backups, err := filepath.Glob(path + ".agentmate-*.bak")
	if err != nil || len(backups) == 0 {
		t.Fatal("settings save did not back up configuration", err)
	}
	// Saving a source must retain the timeout setting and active value.
	w = localRequest(h, "PATCH", "/v1/sources/remote", map[string]string{"name": "SERVER"}, "http://127.0.0.1:8767", "127.0.0.1:4000")
	if w.Code != 200 || manager.View().Config.SessionTimeout != "30m0s" || local.InactivityTimeout() != timeout {
		t.Fatal("source save lost timeout", w.Code, w.Body.String())
	}
}

func TestSessionSettingsRejectInvalidAndUnsafeWrites(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	path := filepath.Join(t.TempDir(), "config.json")
	local := service.NewManager(5*time.Minute, logger)
	manager, err := sources.New(path, local, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	h := NewUnified(local, manager, logger, nil, nil)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ origin, addr string }{
		{"http://evil.example", "127.0.0.1:4000"},
		{"http://127.0.0.1:8767", "192.168.1.10:4000"},
		{"", "127.0.0.1:4000"},
		{"http://127.0.0.1:9999", "127.0.0.1:4000"},
	} {
		w := localRequest(h, "PATCH", "/v1/settings", map[string]string{"session_timeout": "30m"}, tc.origin, tc.addr)
		if w.Code != 403 {
			t.Fatalf("unsafe write: %d", w.Code)
		}
	}
	for _, body := range []string{`{}`, `{"session_timeout":null}`, `{"session_timeout":""}`, `{"session_timeout":"0m"}`, `{"session_timeout":"-1m"}`, `{"session_timeout":"bad"}`, `{"session_timeout":30}`, `{"session_timeout":"999999999999h"}`, `{"session_timeout":"30m","listen":"0.0.0.0:8765"}`, `{"session_timeout":"30m"} {}`, `{"session_timeout":"` + strings.Repeat("1", 1024) + `m"}`} {
		r := httptest.NewRequest("PATCH", "http://127.0.0.1:8767/v1/settings", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:4000"
		r.Header.Set("Origin", "http://127.0.0.1:8767")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatalf("invalid write: %d %s", w.Code, w.Body.String())
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) || local.InactivityTimeout() != 5*time.Minute {
		t.Fatal("rejected writes changed settings", err)
	}
	if w := localRequest(h, "POST", "/v1/settings", nil, "http://127.0.0.1:8767", "127.0.0.1:4000"); w.Code != http.StatusMethodNotAllowed {
		t.Fatal("unexpected method allowed", w.Code)
	}
	if w := localRequest(LocalHooks(local, logger), "PATCH", "/v1/settings", nil, "http://127.0.0.1:8767", "127.0.0.1:4000"); w.Code != 404 {
		t.Fatal("settings exposed on hook transport", w.Code)
	}
	// A failed durable write must leave the live value unchanged.
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	w := localRequest(h, "PATCH", "/v1/settings", map[string]string{"session_timeout": "30m"}, "http://127.0.0.1:8767", "127.0.0.1:4000")
	if w.Code != 500 || local.InactivityTimeout() != 5*time.Minute || manager.View().Config.SessionTimeout != "" {
		t.Fatalf("failed save changed live settings: %d %s", w.Code, w.Body.String())
	}
}
