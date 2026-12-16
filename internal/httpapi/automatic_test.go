package httpapi

import (
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentmate/internal/model"
	"agentmate/internal/update"
)

func TestAutoIdleAndRetry(t *testing.T) {
	now := time.Now()
	var c idleClock
	for i := 0; i <= 60; i++ {
		at := now.Add(time.Duration(i) * 10 * time.Second)
		idle := sessionsIdle(at, model.Status{Sessions: []model.Session{{State: model.StateReady, LastEvent: model.EventHeartbeat, LastEventAt: at}}})
		if c.sample(at, idle) != (i == 60) {
			t.Fatalf("idle tick %d", i)
		}
	}
	now = now.Add(idleWindow)
	for _, state := range []string{model.StateInitializing, model.StateWorking, model.StateThinking, model.StatePermissionRequired, model.StateWaitingForInput, model.StateStale, model.StateOffline, "unknown"} {
		if sessionsIdle(now, model.Status{Sessions: []model.Session{{State: state, LastEventAt: now}}}) {
			t.Fatal(state)
		}
	}
	if c.sample(now, false) || c.sample(now, true) || c.sample(now.Add(idleWindow), true) {
		t.Fatal("busy or missing samples counted as idle")
	}
	if !due(now, nil, "") || due(now.Add(time.Hour), &now, "") || !due(now.Add(12*time.Hour), &now, "") || !due(now.Add(30*time.Minute), &now, "timeout") {
		t.Fatal("incorrect check schedule")
	}
}

func TestAutomaticPolicy(t *testing.T) {
	home := t.TempDir()
	open := func() *update.Manager {
		u, err := update.New(home, "1.0.0", "127.0.0.1:8765", slog.Default())
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	u := open()
	if p := u.Cached().Policy; p == nil || !p.Check || p.Service || len(p.Devices) > 0 {
		t.Fatal(p)
	}
	s := &Server{updates: u}
	post := func(addr, target string, want int) {
		r := httptest.NewRequest("POST", "http://127.0.0.1:8765/v1/update/policy", strings.NewReader(`{"target":"`+target+`","enabled":true}`))
		r.RemoteAddr = addr + ":1234"
		r.Header.Set("Origin", "http://127.0.0.1:8765")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.updatePolicy(w, r)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	post("192.0.2.1", "service", 403)
	post("127.0.0.1", "unknown", 404)
	post("127.0.0.1", "service", 200)
	if !open().Cached().Policy.Service {
		t.Fatal("opt-in lost after restart")
	}
}
