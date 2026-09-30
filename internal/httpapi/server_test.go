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

	"agentmate/internal/model"
	"agentmate/internal/service"
)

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
