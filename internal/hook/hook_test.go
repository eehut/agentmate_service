package hook

import (
	"agentmate/internal/adapter"
	"agentmate/internal/ipc"
	"agentmate/internal/model"
	"agentmate/internal/process"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestMapEvent(t *testing.T) {
	event, ok := adapter.CodexAdapter{}.MapEvent(Payload{SessionID: "s1", CWD: "/tmp/project", HookEventName: "PreToolUse"})
	if !ok || event.Event != "working" || event.SessionID != "s1" || event.CWD != "/tmp/project" {
		t.Fatalf("unexpected event: %+v, ok=%v", event, ok)
	}
}

func TestCodexLifecycleMapping(t *testing.T) {
	for hook, want := range map[string]string{"SessionStart": "started", "Stop": "completed", "Interrupt": "cancelled", "SessionEnd": "ended", "PermissionRequest": "permission_required"} {
		event, ok := adapter.CodexAdapter{}.MapEvent(Payload{SessionID: "s1", HookEventName: hook, TurnID: "t1"})
		if !ok || event.Event != want || event.TurnID != "t1" {
			t.Fatalf("hook %s: event=%+v ok=%v", hook, event, ok)
		}
	}
}

func TestRunIgnoresUnknownHook(t *testing.T) {
	if err := Run("claude", "http://127.0.0.1:1", strings.NewReader(`{"session_id":"s1","hook_event_name":"MessageDisplay"}`), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestPromptHookCarriesResumeProcessIdentitySilently(t *testing.T) {
	for _, tc := range []struct {
		provider, hook string
		wantDiscovery  bool
	}{
		{"codex", "UserPromptSubmit", true},
		{"codex", "SessionStart", true},
		{"codex", "PostToolUse", false},
		{"claude", "UserPromptSubmit", false},
	} {
		t.Run(tc.provider+"/"+tc.hook, func(t *testing.T) {
			received := make(chan model.AgentEvent, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var event model.AgentEvent
				if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
					t.Error(err)
				}
				received <- event
				w.WriteHeader(http.StatusAccepted)
			}))
			defer server.Close()
			called := false
			discover := func(provider, cwd string) (process.Identity, bool) {
				called = true
				if provider != tc.provider || cwd != "/project" {
					t.Fatalf("unexpected discovery %s %s", provider, cwd)
				}
				return process.Identity{PID: 456, Start: "replacement"}, true
			}
			payload, _ := json.Marshal(map[string]string{"session_id": "s", "cwd": "/project", "hook_event_name": tc.hook, "turn_id": "new-turn"})
			var stdout, stderr strings.Builder
			err := run(tc.provider, server.URL, strings.NewReader(string(payload)), &stdout, &stderr, discover)
			if err != nil || called != tc.wantDiscovery || stdout.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf("hook failed or produced output: %v, discovery=%v stdout=%q stderr=%q", err, called, stdout.String(), stderr.String())
			}
			event := <-received
			if tc.wantDiscovery && (event.ProcessPID != 456 || event.ProcessStart != "replacement") {
				t.Fatalf("missing resume identity: %+v", event)
			}
			if !tc.wantDiscovery && (event.ProcessPID != 0 || event.ProcessStart != "") {
				t.Fatalf("unexpected process identity: %+v", event)
			}
		})
	}
}

func TestRunCarriesToolUseID(t *testing.T) {
	received := make(chan model.AgentEvent, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event model.AgentEvent
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
			t.Error(err)
		}
		received <- event
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	payload := `{"session_id":"s","cwd":"/project","hook_event_name":"PreToolUse","tool_use_id":"call_42","tool_name":"Bash"}`
	var stdout, stderr strings.Builder
	err := run("claude", server.URL, strings.NewReader(payload), &stdout, &stderr, func(string, string) (process.Identity, bool) {
		return process.Identity{}, false
	})
	if err != nil || stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("hook failed or produced output: %v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	event := <-received
	if event.ToolUseID != "call_42" || event.SourceHook != "PreToolUse" || event.Event != model.EventWorking {
		t.Fatalf("tool_use_id did not survive the hook pipeline: %+v", event)
	}
}

func TestRunSendsCodexEventOverUnixSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "agentmate.sock")
	listener, err := ipc.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	received := make(chan map[string]any, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/events" || r.Method != http.MethodPost {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		var event map[string]any
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		received <- event
		w.WriteHeader(http.StatusAccepted)
	})}
	go server.Serve(listener)
	defer server.Close()
	endpoint := (&url.URL{Scheme: "unix", Path: path}).String()
	var errors strings.Builder
	err = Run("codex", endpoint, strings.NewReader(`{"session_id":"s1","cwd":"/tmp/project","hook_event_name":"SessionStart"}`), io.Discard, &errors)
	if err != nil || errors.Len() != 0 {
		t.Fatalf("hook delivery failed: %v, stderr=%q", err, errors.String())
	}
	select {
	case event := <-received:
		if event["provider"] != "codex" || event["session_id"] != "s1" || event["event"] != "started" {
			t.Fatalf("unexpected event: %#v", event)
		}
	default:
		t.Fatal("daemon did not receive the event")
	}
}

func TestEndpointFromEnvUsesSocketUnlessOverridden(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENTMATE_ENDPOINT", "")
	want := (&url.URL{Scheme: "unix", Path: filepath.Join(home, ".agentmate", "run", "agentmate.sock")}).String()
	if got := EndpointFromEnv(); got != want {
		t.Fatalf("default endpoint = %q, want %q", got, want)
	}
	t.Setenv("AGENTMATE_ENDPOINT", "http://127.0.0.1:8000/v1/events")
	if got := EndpointFromEnv(); got != "http://127.0.0.1:8000/v1/events" {
		t.Fatalf("explicit endpoint was ignored: %q", got)
	}
}

func TestRunAgyCamelCasePayloadAndJSONStdout(t *testing.T) {
	received := make(chan model.AgentEvent, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event model.AgentEvent
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
			t.Error(err)
		}
		received <- event
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	payload := `{"conversationId":"conv-9","hookEventName":"SessionStart","cwd":"/tmp/agy-proj","modelName":"gemini-3-pro"}`
	var stdout, stderr strings.Builder
	err := run("agy", server.URL, strings.NewReader(payload), &stdout, &stderr, func(provider, cwd string) (process.Identity, bool) {
		if provider != "agy" || cwd != "/tmp/agy-proj" {
			t.Fatalf("unexpected discovery: %s %s", provider, cwd)
		}
		return process.Identity{PID: 789, Start: "agy-start"}, true
	})
	if err != nil || stdout.String() != "{}\n" || stderr.Len() != 0 {
		t.Fatalf("agy hook failed: err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	ev := <-received
	if ev.Provider != "agy" || ev.SessionID != "conv-9" || ev.Event != model.EventStarted ||
		ev.CWD != "/tmp/agy-proj" || ev.Model != "gemini-3-pro" || ev.ProcessPID != 789 || ev.ProcessStart != "agy-start" {
		t.Fatalf("unexpected agy event: %+v", ev)
	}
}

func TestRunAgyWritesEmptyJSONStdoutOnUnknownEventOrDaemonError(t *testing.T) {
	var stdout, stderr strings.Builder
	err := run("agy", "http://127.0.0.1:1", strings.NewReader(`{"conversationId":"c1","hookEventName":"UnknownEvent"}`), &stdout, &stderr, func(string, string) (process.Identity, bool) {
		return process.Identity{}, false
	})
	if err != nil || stdout.String() != "{}\n" {
		t.Fatalf("unknown AGY event should still emit {} on stdout: err=%v stdout=%q", err, stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	err = run("agy", "http://127.0.0.1:1", strings.NewReader(`{"conversationId":"c1","hookEventName":"Stop","terminationReason":"USER_CANCELED"}`), &stdout, &stderr, func(string, string) (process.Identity, bool) {
		return process.Identity{}, false
	})
	if err != nil || stdout.String() != "{}\n" || !strings.Contains(stderr.String(), "daemon unavailable") {
		t.Fatalf("daemon error should remain non-fatal and emit {}: err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
}
