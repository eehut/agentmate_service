package codexusage

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"agentmate/internal/model"
	"agentmate/internal/service"
)

func TestContextNotificationUsesLastReadingAndClearsOnCompaction(t *testing.T) {
	manager := service.NewManager(time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "thread-a", Event: model.EventStarted})
	observer := &contextObserver{manager: manager, subscribed: map[string]bool{}}
	observer.handle([]byte(`{"method":"thread/tokenUsage/updated","params":{"threadId":"thread-a","turnId":"turn-a","tokenUsage":{"last":{"totalTokens":50000},"total":{"totalTokens":900000},"modelContextWindow":200000}}}`))
	usage := manager.Snapshot().Sessions[0].ContextUsage
	if usage == nil || usage.UsedPercent != 25 || usage.UsedTokens != 50000 {
		t.Fatalf("unexpected context usage: %+v", usage)
	}
	observer.handle([]byte(`{"method":"item/completed","params":{"threadId":"thread-a","item":{"type":"contextCompaction"}}}`))
	if usage := manager.Snapshot().Sessions[0].ContextUsage; usage != nil {
		t.Fatalf("context usage was not cleared: %+v", usage)
	}
}

func TestRuntimeStatusProtectsWaitAndRestoresWork(t *testing.T) {
	manager := service.NewManager(time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "thread-a", TurnID: "turn-a", Event: model.EventWorking})
	observer := &contextObserver{manager: manager, subscribed: map[string]bool{}}
	observer.handle([]byte(`{"method":"turn/started","params":{"threadId":"thread-a","turn":{"id":"turn-a"}}}`))
	observer.handle([]byte(`{"method":"thread/status/changed","params":{"threadId":"thread-a","status":{"type":"active","activeFlags":["waitingOnUserInput"]}}}`))
	if got := manager.Snapshot().Sessions[0].State; got != model.StateWaitingForInput {
		t.Fatal("input wait not projected", got)
	}
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "thread-a", TurnID: "turn-a", Event: model.EventWorking, SourceHook: "PreToolUse"})
	if got := manager.Snapshot().Sessions[0].State; got != model.StateWaitingForInput {
		t.Fatal("late tool hook overwrote input wait", got)
	}
	observer.handle([]byte(`{"method":"thread/status/changed","params":{"threadId":"thread-a","status":{"type":"active","activeFlags":["waitingOnUserInput","waitingOnApproval"]}}}`))
	if got := manager.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
		t.Fatal("approval wait not projected", got)
	}
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "thread-a", TurnID: "turn-a", Event: model.EventWorking, SourceHook: "PostToolUse"})
	if got := manager.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
		t.Fatal("unrelated tool completion released approval", got)
	}
	observer.handle([]byte(`{"method":"thread/status/changed","params":{"threadId":"thread-a","status":{"type":"active","activeFlags":[]}}}`))
	if got := manager.Snapshot().Sessions[0].State; got != model.StateWorking {
		t.Fatal("cleared flags did not restore work", got)
	}
	observer.handle([]byte(`{"method":"thread/status/changed","params":{"threadId":"thread-a","status":{"type":"active","activeFlags":["waitingOnApproval"]}}}`))
	observer.handle([]byte(`{"method":"turn/completed","params":{"threadId":"thread-a","turn":{"id":"turn-a"}}}`))
	observer.handle([]byte(`{"method":"thread/status/changed","params":{"threadId":"thread-a","status":{"type":"active","activeFlags":["waitingOnApproval"]}}}`))
	if got := manager.Snapshot().Sessions[0].State; got != model.StateReady {
		t.Fatal("late notification reopened completed runtime turn", got)
	}
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "thread-a", TurnID: "turn-a", Event: model.EventCompleted, SourceHook: "Stop"})
	observer.handle([]byte(`{"method":"thread/status/changed","params":{"threadId":"thread-a","status":{"type":"idle"}}}`))
	if got := manager.Snapshot().Sessions[0].State; got != model.StateTaskSuccess {
		t.Fatal("runtime idle replaced task result", got)
	}
}

func TestRuntimeSnapshotRestoresAlreadyPendingWait(t *testing.T) {
	manager := service.NewManager(time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "thread-a", TurnID: "turn-a", Event: model.EventWorking})
	observer := &contextObserver{manager: manager, subscribed: map[string]bool{}}
	observer.observeThread([]byte(`{"thread":{"id":"thread-a","status":{"type":"active","activeFlags":["waitingOnApproval"]},"turns":[{"id":"turn-a","status":"inProgress"}]}}`), "older-turn")
	if got := manager.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
		t.Fatal("initial snapshot missed outstanding approval", got)
	}
	observer.observeThread([]byte(`{"thread":{"id":"thread-a","status":{"type":"active","activeFlags":[]}}}`), "turn-a")
	if got := manager.Snapshot().Sessions[0].State; got != model.StateWorking {
		t.Fatal("reconnect snapshot left stale wait protection", got)
	}
	observer.handle([]byte(`{"method":"thread/status/changed","params":{"threadId":"thread-a","status":{"type":"active","activeFlags":["waitingOnUserInput"]}}}`))
	observer.handle([]byte(`{"method":"thread/closed","params":{"threadId":"thread-a"}}`))
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "thread-a", TurnID: "turn-a", Event: model.EventWorking})
	if got := manager.Snapshot().Sessions[0].State; got != model.StateWorking {
		t.Fatal("closed observer left hooks blocked", got)
	}
}

func TestObserverCallIgnoresOwnersApprovalRequestWithMatchingID(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	manager := service.NewManager(time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	observer := &contextObserver{conn: &appServerConn{Conn: client, reader: bufio.NewReader(client)}, manager: manager}
	done := make(chan error, 1)
	go func() {
		data, err := readClientFrame(server)
		if err != nil {
			done <- err
			return
		}
		var request map[string]json.RawMessage
		if err := json.Unmarshal(data, &request); err != nil {
			done <- err
			return
		}
		if string(request["params"]) != "{}" {
			t.Errorf("parameterless requests must include params: %s", data)
		}
		if err := writeServerJSON(server, map[string]any{"id": 1, "method": "item/commandExecution/requestApproval", "params": map[string]string{"threadId": "owned-thread"}}); err != nil {
			done <- err
			return
		}
		done <- writeServerJSON(server, map[string]any{"id": 1, "result": map[string]any{"data": []string{"owned-thread"}}})
	}()
	result, err := observer.call("thread/loaded/list", nil)
	if err != nil || string(result) != `{"data":["owned-thread"]}` {
		t.Fatalf("approval request consumed as RPC reply: %s, %v", result, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeStatusFallbackForNonResumableThread(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	manager := service.NewManager(time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "ephemeral", TurnID: "turn-a", Event: model.EventWorking})
	observer := &contextObserver{conn: &appServerConn{Conn: client, reader: bufio.NewReader(client)}, manager: manager, subscribed: map[string]bool{}}
	done := make(chan error, 1)
	go func() {
		for _, method := range []string{"thread/loaded/list", "thread/resume", "thread/read"} {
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
				t.Errorf("method %s; want %s", request.Method, method)
			}
			response := map[string]any{"id": request.ID}
			switch method {
			case "thread/loaded/list":
				response["result"] = map[string]any{"data": []string{"ephemeral"}}
			case "thread/resume":
				if request.Params["excludeTurns"] != true {
					t.Error("runtime subscription should not read turn history")
				}
				response["error"] = map[string]any{"code": -32600, "message": "cannot resume ephemeral thread"}
			case "thread/read":
				if request.Params["includeTurns"] != false {
					t.Error("status fallback should not read turn history")
				}
				response["result"] = map[string]any{"thread": map[string]any{"id": "ephemeral", "status": map[string]any{"type": "active", "activeFlags": []string{"waitingOnUserInput"}}}}
			}
			if err := writeServerJSON(server, response); err != nil {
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
	if got := manager.Snapshot().Sessions[0].State; got != model.StateWaitingForInput {
		t.Fatal("non-resumable thread status was not observed", got)
	}
}

func TestSubscribedThreadReconcilesMissedStatusNotifications(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	manager := service.NewManager(time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "thread-a", TurnID: "turn-a", Event: model.EventWorking})
	observer := &contextObserver{conn: &appServerConn{Conn: client, reader: bufio.NewReader(client)}, manager: manager, subscribed: map[string]bool{}}
	done := make(chan error, 1)
	go func() {
		for i, method := range []string{"thread/loaded/list", "thread/resume", "thread/read", "thread/loaded/list", "thread/read"} {
			data, err := readClientFrame(server)
			if err != nil {
				done <- err
				return
			}
			var request struct {
				ID     int    `json:"id"`
				Method string `json:"method"`
			}
			if err := json.Unmarshal(data, &request); err != nil {
				done <- err
				return
			}
			if request.Method != method {
				t.Errorf("method %s; want %s", request.Method, method)
			}
			var result any = map[string]any{"data": []string{"thread-a"}}
			if method != "thread/loaded/list" {
				flags := []string{"waitingOnUserInput"}
				if i == 4 {
					flags = []string{}
				}
				result = map[string]any{"thread": map[string]any{"id": "thread-a", "status": map[string]any{"type": "active", "activeFlags": flags}}}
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
	if got := manager.Snapshot().Sessions[0].State; got != model.StateWaitingForInput {
		t.Fatal("attach missed outstanding request", got)
	}
	if err := observer.refreshSubscriptions(); err != nil {
		t.Fatal(err)
	}
	if got := manager.Snapshot().Sessions[0].State; got != model.StateWorking {
		t.Fatal("missed notification left resolved request pending", got)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// The mock server reads masked client frames and sends unmasked server frames.
func readClientFrame(conn net.Conn) ([]byte, error) {
	var header [2]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return nil, err
	}
	length := int(header[1] & 0x7f)
	if length == 126 {
		var extended [2]byte
		if _, err := io.ReadFull(conn, extended[:]); err != nil {
			return nil, err
		}
		length = int(binary.BigEndian.Uint16(extended[:]))
	}
	var mask [4]byte
	if _, err := io.ReadFull(conn, mask[:]); err != nil {
		return nil, err
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(conn, data); err != nil {
		return nil, err
	}
	for i := range data {
		data[i] ^= mask[i%4]
	}
	return data, nil
}

func writeServerJSON(conn net.Conn, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	header := []byte{0x81, byte(len(data))}
	if len(data) >= 126 {
		header = binary.BigEndian.AppendUint16([]byte{0x81, 126}, uint16(len(data)))
	}
	_, err = conn.Write(append(header, data...))
	return err
}
