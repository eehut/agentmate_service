package codexusage

import (
	"bufio"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"agentmate/internal/model"
	"agentmate/internal/service"
)

type resumeRecordingManager struct {
	*service.Manager
	provider, session, turn string
	startedAt               time.Time
	accept                  bool
}

func (m *resumeRecordingManager) ResumeRuntimeTurn(provider, session, turn string, at time.Time) bool {
	m.provider, m.session, m.turn, m.startedAt = provider, session, turn, at
	if m.accept {
		_, _ = m.Apply(model.AgentEvent{Provider: provider, SessionID: session, Event: model.EventStarted})
		_, _ = m.Apply(model.AgentEvent{Provider: provider, SessionID: session, Event: model.EventWorking, TurnID: turn})
	}
	return m.accept
}

func TestEndedLoadedThreadRecoversFromActiveTurnMetadata(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	manager := &resumeRecordingManager{Manager: service.NewManager(time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil))), accept: true}
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "resumed", Event: model.EventStarted})
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "resumed", Event: model.EventEnded})
	observer := &contextObserver{conn: &appServerConn{Conn: client, reader: bufio.NewReader(client)}, manager: manager,
		subscribed: map[string]bool{}, completed: map[string]string{"resumed": "old-turn"}}
	done := make(chan error, 1)
	go func() {
		for _, method := range []string{"thread/loaded/list", "thread/resume", "thread/read", "thread/turns/list"} {
			data, err := readClientFrame(server)
			if err != nil {
				done <- err
				return
			}
			var request struct {
				ID     int            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := json.Unmarshal(data, &request); err != nil {
				done <- err
				return
			}
			if request.Method != method {
				t.Errorf("requested %s; want %s", request.Method, method)
			}
			var result any
			switch method {
			case "thread/loaded/list":
				result = map[string]any{"data": []string{"unrelated", "resumed"}}
			case "thread/resume", "thread/read":
				if request.Params["threadId"] != "resumed" ||
					(method == "thread/resume" && request.Params["excludeTurns"] != true) ||
					(method == "thread/read" && request.Params["includeTurns"] != false) {
					t.Error("subscription read history or targeted unknown thread")
				}
				result = map[string]any{"thread": map[string]any{"id": "resumed", "status": map[string]any{"type": "active", "activeFlags": []string{"waitingOnApproval"}}}}
			case "thread/turns/list":
				if request.Params["threadId"] != "resumed" || request.Params["itemsView"] != "notLoaded" ||
					request.Params["limit"] != float64(1) || request.Params["sortDirection"] != "desc" {
					t.Error("recovery did not request only newest turn metadata")
				}
				result = map[string]any{"data": []map[string]any{{"id": "new-turn", "status": "inProgress", "startedAt": 2000}}}
			}
			if err := writeServerJSON(server, map[string]any{"id": request.ID, "result": result}); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	if err := observer.refreshSubscriptions(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if manager.provider != "codex" || manager.session != "resumed" || manager.turn != "new-turn" || !manager.startedAt.Equal(time.Unix(2000, 0)) {
		t.Fatalf("wrong recovery evidence: %+v", manager)
	}
	if got := manager.Snapshot().Sessions[0]; got.State != model.StatePermissionRequired || got.LastTurnID != "new-turn" {
		t.Fatalf("recovery did not restore current wait: %+v", got)
	}
	if observer.turns["resumed"] != "new-turn" || observer.completed["resumed"] != "" || observer.subscribed["unrelated"] {
		t.Fatal("observer retained old turn or subscribed to unrelated thread")
	}
}

func TestRuntimeRecoveryRejectsInactiveOrUnverifiedTurn(t *testing.T) {
	for _, name := range []string{"idle", "wrong_thread", "completed", "missing_timestamp", "bad_metadata", "unsupported", "manager_rejected"} {
		t.Run(name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			manager := &resumeRecordingManager{Manager: service.NewManager(time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))}
			observer := &contextObserver{conn: &appServerConn{Conn: client, reader: bufio.NewReader(client)}, manager: manager}
			snapshot := `{"thread":{"id":"s","status":{"type":"active"}}}`
			if name == "idle" {
				snapshot = `{"thread":{"id":"s","status":{"type":"idle"}}}`
			} else if name == "wrong_thread" {
				snapshot = `{"thread":{"id":"other","status":{"type":"active"}}}`
			}
			done := make(chan error, 1)
			if name != "idle" && name != "wrong_thread" {
				go func() {
					if _, err := readClientFrame(server); err != nil {
						done <- err
						return
					}
					turn := map[string]any{"id": "new", "status": "inProgress", "startedAt": 2000}
					response := map[string]any{"id": 1}
					switch name {
					case "completed":
						turn["status"] = "completed"
					case "missing_timestamp":
						delete(turn, "startedAt")
					case "bad_metadata":
						turn["startedAt"] = "invalid"
					case "unsupported":
						response["error"] = map[string]any{"code": -32601}
					}
					if response["error"] == nil {
						response["result"] = map[string]any{"data": []map[string]any{turn}}
					}
					done <- writeServerJSON(server, response)
				}()
			}
			if turn := observer.recoverActiveTurn("s", []byte(snapshot)); turn != "" {
				t.Fatal("unverified recovery accepted", turn)
			}
			if name != "idle" && name != "wrong_thread" {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			if (manager.turn != "") != (name == "manager_rejected") {
				t.Fatal("manager consulted without valid active turn metadata")
			}
		})
	}
}

func TestTurnStartedNotificationRecoversEndedSession(t *testing.T) {
	manager := &resumeRecordingManager{Manager: service.NewManager(time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil))), accept: true}
	observer := &contextObserver{manager: manager}
	observer.handle([]byte(`{"method":"turn/started","params":{"threadId":"resumed","turn":{"id":"new-turn","startedAt":2000}}}`))
	if manager.session != "resumed" || manager.turn != "new-turn" || !manager.startedAt.Equal(time.Unix(2000, 0)) || observer.turns["resumed"] != "new-turn" {
		t.Fatal("turn/started did not provide recovery evidence")
	}
}
