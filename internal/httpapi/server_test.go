package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/model"
	"agentmate/internal/service"
	"agentmate/internal/version"
)

func TestHealthReportsVersion(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := New(service.NewManager(time.Minute, logger), logger)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var body map[string]string
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil {
		t.Fatalf("health response: %d %s", response.Code, response.Body.String())
	}
	if body["status"] != "ok" || body["version"] != version.Version {
		t.Fatalf("health body: %s", response.Body.String())
	}
}

func TestDashboardSharesAPIPort(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager := service.NewManager(time.Minute, logger)
	if _, err := manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "session-1", Event: model.EventWorking}); err != nil {
		t.Fatal(err)
	}
	handler := New(manager, logger)
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if page.Code != http.StatusOK || !strings.HasPrefix(page.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("dashboard response: %d %q", page.Code, page.Header().Get("Content-Type"))
	}
	for _, marker := range []string{"会话监视", "id=\"sessions\"", "fetch(\"/v1/status\""} {
		if !strings.Contains(page.Body.String(), marker) {
			t.Errorf("dashboard missing %q", marker)
		}
	}
	status := httptest.NewRecorder()
	handler.ServeHTTP(status, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	var body model.Status
	if status.Code != http.StatusOK || json.Unmarshal(status.Body.Bytes(), &body) != nil || body.Total != 1 {
		t.Fatalf("status API response: %d %s", status.Code, status.Body.String())
	}
}

func TestDashboardRouteDoesNotCatchUnknownPaths(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := New(service.NewManager(time.Minute, logger), logger)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/missing", http.StatusNotFound},
		{http.MethodPost, "/", http.StatusMethodNotAllowed},
		{http.MethodHead, "/", http.StatusOK},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(tc.method, tc.path, nil))
		if response.Code != tc.want {
			t.Errorf("%s %s: status %d, want %d", tc.method, tc.path, response.Code, tc.want)
		}
		if tc.method == http.MethodHead && response.Body.Len() != 0 {
			t.Error("HEAD must not return a body")
		}
	}
}

func TestContextUsageEndpoint(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager := service.NewManager(time.Minute, logger)
	_, _ = manager.Apply(model.AgentEvent{Provider: "claude", SessionID: "s1", Event: model.EventStarted})
	handler := New(manager, logger)

	post := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/v1/context-usage", strings.NewReader(body)))
		return r
	}

	// valid update
	w := post(`{"provider":"claude","session_id":"s1","context_usage":{"used_percent":55,"used_tokens":110000,"window_tokens":200000}}`)
	if w.Code != http.StatusNoContent {
		t.Fatalf("valid update: status %d body %s", w.Code, w.Body.String())
	}
	if got := manager.Snapshot().Sessions[0].ContextUsage; got == nil || got.UsedPercent != 55 {
		t.Fatalf("context not stored: %+v", got)
	}

	// unknown session
	w = post(`{"provider":"claude","session_id":"unknown","context_usage":{"used_percent":10,"used_tokens":100,"window_tokens":200000}}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unknown session: status %d", w.Code)
	}

	// invalid JSON
	w = post(`{invalid`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON: status %d", w.Code)
	}

	// wrong method
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/v1/context-usage", nil))
	if r.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: status %d", r.Code)
	}
}

func TestCodexUsageEndpointWithoutCollector(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := New(service.NewManager(time.Minute, logger), logger)
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/v1/codex-usage", nil))
	if r.Code != http.StatusOK {
		t.Fatalf("status %d", r.Code)
	}
	var snap codexusage.Snapshot
	if err := json.Unmarshal(r.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Available {
		t.Fatal("expected unavailable snapshot without collector")
	}
}

func TestCodexUsageEndpointWithCollector(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	usage := codexusage.New()
	handler := New(service.NewManager(time.Minute, logger), logger, usage)
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/v1/codex-usage", nil))
	if r.Code != http.StatusOK {
		t.Fatalf("status %d", r.Code)
	}
	var snap codexusage.Snapshot
	if err := json.Unmarshal(r.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	// collector has no data yet (no real app-server), so Available must be false
	if snap.Available {
		t.Fatal("expected unavailable snapshot from fresh collector")
	}
}

func TestContextUsageAppearsInStatusAPI(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager := service.NewManager(time.Minute, logger)
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "s1", Event: model.EventStarted})
	manager.UpdateContext("codex", "s1", &model.ContextUsage{UsedPercent: 75, UsedTokens: 150000, WindowTokens: 200000, UpdatedAt: time.Now()})
	handler := New(manager, logger)
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	if !strings.Contains(r.Body.String(), `"used_percent":75`) {
		t.Fatalf("context_usage missing from /v1/status: %s", r.Body.String())
	}
}

func TestTaskResultIsReturnedBySessionAPIs(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager := service.NewManager(time.Minute, logger)
	finishedAt := time.Date(2026, 9, 30, 2, 14, 12, 0, time.UTC)
	if _, err := manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "session-1", Event: model.EventCancelled, TurnID: "turn-1", Timestamp: finishedAt}); err != nil {
		t.Fatal(err)
	}
	handler := New(manager, logger)
	for _, path := range []string{"/v1/status", "/v1/sessions"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"last_task":{"status":"cancelled","turn_id":"turn-1","finished_at":"2026-09-30T02:14:12Z"}`) {
			t.Errorf("%s did not expose task result: %d %s", path, response.Code, response.Body.String())
		}
	}
}
