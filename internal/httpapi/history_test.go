package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"agentmate/internal/model"
)

func TestPanelEndedHistoryActions(t *testing.T) {
	s, _ := panelFixture(t)
	s.manager.SetNodeID(s.sources.View().Config.NodeID)
	cookie := setupPanel(t, s)
	const origin = "http://127.0.0.1:8765"
	for _, item := range []struct{ id, event string }{{"ended", model.EventEnded}, {"done", model.EventCompleted}, {"live", model.EventWorking}} {
		if _, err := s.manager.Apply(model.AgentEvent{Provider: "codex", SessionID: item.id, Event: item.event}); err != nil {
			t.Fatal(err)
		}
	}
	request := func(method, path, body, requestOrigin string, auth bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		r.RemoteAddr = "192.168.1.10:5000" // authenticated LAN writes are supported
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", requestOrigin)
		if auth {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		return w
	}
	body := func(id string) string {
		b, _ := json.Marshal(model.SessionRef{SourceID: s.sources.View().Config.NodeID, Provider: "codex", SessionID: id})
		return string(b)
	}
	for _, tc := range []struct {
		method, path, body string
	}{
		{"DELETE", "/v1/sessions", body("ended")},
		{"POST", "/v1/sessions/clear-ended", `{}`},
	} {
		if w := request(tc.method, tc.path, tc.body, origin, false); w.Code != 401 {
			t.Fatalf("unauthenticated write: %d", w.Code)
		}
		for _, badOrigin := range []string{"", "http://evil.example"} {
			if w := request(tc.method, tc.path, tc.body, badOrigin, true); w.Code != 403 {
				t.Fatalf("cross-origin write: %d", w.Code)
			}
		}
		for _, badJSON := range []string{`null`, `[]`, `{"unknown":true}`, `{}`, `{} {}`, strings.Repeat("x", 1100)} {
			if tc.method == "POST" && badJSON == `{}` {
				continue
			}
			if w := request(tc.method, tc.path, badJSON, origin, true); w.Code != 400 {
				t.Fatalf("invalid %s %q: %d", tc.path, badJSON, w.Code)
			}
		}
	}
	for _, id := range []string{"done", "live"} {
		if w := request("DELETE", "/v1/sessions", body(id), origin, true); w.Code != 409 {
			t.Fatalf("live session %s deletable: %d", id, w.Code)
		}
	}
	foreign := model.SessionRef{SourceID: "remote", Provider: "codex", SessionID: "ended"}
	b, _ := json.Marshal(foreign)
	if w := request("DELETE", "/v1/sessions", string(b), origin, true); w.Code != 404 {
		t.Fatalf("foreign deletion: %d", w.Code)
	}
	if w := request("DELETE", "/v1/sessions", body("ended"), origin, true); w.Code != 204 {
		t.Fatalf("ended deletion: %d %s", w.Code, w.Body.String())
	}
	if w := request("DELETE", "/v1/sessions", body("ended"), origin, true); w.Code != 404 {
		t.Fatalf("repeated deletion: %d", w.Code)
	}
	_, _ = s.manager.Apply(model.AgentEvent{Provider: "claude", SessionID: "more", Event: model.EventEnded})
	w := request("POST", "/v1/sessions/clear-ended", `{}`, origin, true)
	var cleared map[string]int
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &cleared) != nil || cleared["deleted"] != 1 {
		t.Fatalf("bulk deletion: %d %s", w.Code, w.Body.String())
	}
	w = request("GET", "/v1/status", "", origin, true)
	var status model.Status
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil || status.Total != 2 || status.Counts[model.StateEnded] != 0 {
		t.Fatalf("unexpected remaining history: %d %s", w.Code, w.Body.String())
	}
	if w := request("POST", "/v1/sessions/clear-ended", `{"source_epoch":"old"}`, origin, true); w.Code != 400 {
		t.Fatalf("epoch without source: %d", w.Code)
	}
}
