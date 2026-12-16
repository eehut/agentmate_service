package httpapi

import (
	"agentmate/internal/update"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeUpdates struct {
	calls, starts, activations int
	err                        error
}

func (f *fakeUpdates) Snapshot() update.View { return update.View{CurrentVersion: "1.0.0"} }
func (f *fakeUpdates) Check(context.Context) (update.View, error) {
	f.calls++
	return update.View{CheckError: "upstream failure"}, f.err
}
func (f *fakeUpdates) Start(_ context.Context, v string) (update.Operation, func(), error) {
	f.starts++
	return update.Operation{ID: "job", TargetVersion: v, HealthURL: "private", OldPID: 99}, func() { f.activations++ }, f.err
}

type updateRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *updateRecorder) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func TestUpdateAPI(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, body, addr, origin, host string
		want                                         int
		err                                          error
	}{{name: "status", method: "GET", path: "/v1/update", want: 200}, {name: "check", method: "POST", path: "/v1/update/check", body: "{}", want: 200}, {name: "upgrade", method: "POST", path: "/v1/update/upgrade", body: `{"target_version":"2.0.0"}`, want: 202}, {name: "remote", method: "POST", path: "/v1/update/upgrade", body: `{"target_version":"2.0.0"}`, addr: "192.0.2.1:4567", want: 403}, {name: "remote read", method: "GET", path: "/v1/update", addr: "192.0.2.1:4567", want: 403}, {name: "cross origin", method: "POST", path: "/v1/update/check", body: "{}", origin: "http://evil.example", want: 403}, {name: "DNS rebinding", method: "GET", path: "/v1/update", host: "evil.example", want: 403}, {name: "target missing", method: "POST", path: "/v1/update/upgrade", body: "{}", want: 400}, {name: "unknown field", method: "POST", path: "/v1/update/upgrade", body: `{"url":"https://evil.example"}`, want: 400}, {name: "null", method: "POST", path: "/v1/update/check", body: "null", want: 400}, {name: "conflict", method: "POST", path: "/v1/update/upgrade", body: `{"target_version":"2.0.0"}`, want: 409, err: fmt.Errorf("%w: busy", update.ErrConflict)}, {name: "unsupported", method: "POST", path: "/v1/update/upgrade", body: `{"target_version":"2.0.0"}`, want: 422, err: update.ErrUnsupported}, {name: "check failure", method: "POST", path: "/v1/update/check", body: "{}", want: 502, err: fmt.Errorf("upstream")}} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeUpdates{err: tc.err}
			s := &Server{updates: f, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			r := httptest.NewRequest(tc.method, "http://127.0.0.1:8765"+tc.path, strings.NewReader(tc.body))
			r.RemoteAddr = "127.0.0.1:1234"
			if tc.addr != "" {
				r.RemoteAddr = tc.addr
			}
			r.Header.Set("Origin", "http://127.0.0.1:8765")
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.host != "" {
				r.Host = tc.host
			}
			r.Header.Set("Content-Type", "application/json")
			w := &updateRecorder{ResponseRecorder: httptest.NewRecorder()}
			start := time.Now()
			s.routes().ServeHTTP(w, r)
			if (tc.name == "check" || tc.name == "upgrade") && w.deadline.Sub(start) < 60*time.Second {
				t.Fatal("update write deadline cannot cover release and login-task checks")
			}
			if (tc.method == "GET" || tc.want == 403) && !w.deadline.IsZero() {
				t.Fatal("extended deadline on a status or unauthorized request")
			}
			if w.Code != tc.want {
				t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("missing cache control")
			}
			if tc.want == 202 {
				if f.activations != 1 || !w.Flushed {
					t.Fatal("handoff was not flushed")
				}
				var data map[string]any
				json.Unmarshal(w.Body.Bytes(), &data)
				if data["old_pid"] != nil || data["health_url"] != nil {
					t.Fatal("private handoff exposed")
				}
			} else if f.activations != 0 {
				t.Fatal("failed request activated task")
			}
			if tc.want == 403 && (f.calls != 0 || f.starts != 0) {
				t.Fatal("unauthorized side effect")
			}
		})
	}
}
