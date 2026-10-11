package codexusage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"agentmate/internal/adapter"
	"agentmate/internal/model"
	"agentmate/internal/service"
)

// RunSessionContext observes context usage and waiting states of threads already loaded by the shared Codex
// app-server. It never starts a turn or reads Codex credentials or transcripts.
func RunSessionContext(stop <-chan struct{}, manager *service.Manager, logger *slog.Logger) {
	for {
		select {
		case <-stop:
			return
		default:
		}
		if err := watchSessionContext(stop, manager); err != nil {
			logger.Debug("Codex runtime monitor disconnected", "error", err)
		}
		for _, session := range manager.Snapshot().Sessions {
			if session.Provider == "codex" {
				manager.UpdateContext("codex", session.SessionID, nil)
			}
		}
		select {
		case <-stop:
			return
		case <-time.After(10 * time.Second):
		}
	}
}

func watchSessionContext(stop <-chan struct{}, manager *service.Manager) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	conn, err := dialAppServer(ctx)
	cancel()
	if err != nil {
		return fmt.Errorf("connect to Codex app-server: %w", err)
	}
	defer conn.Close()
	defer manager.ClearRuntimeStates("codex")
	_ = conn.SetDeadline(time.Time{})
	observer := &contextObserver{conn: conn, manager: manager, subscribed: map[string]bool{}}
	if _, err := observer.call("initialize", map[string]any{
		"clientInfo": map[string]string{"name": "agentmate-context", "title": "AgentMate context monitor", "version": "1"},
		"capabilities": map[string]any{"experimentalApi": true, "optOutNotificationMethods": []string{
			"item/agentMessage/delta", "item/reasoning/textDelta", "item/reasoning/summaryTextDelta",
			"item/commandExecution/outputDelta", "turn/diff/updated",
		}},
	}); err != nil {
		return fmt.Errorf("initialize Codex runtime monitor: %w", err)
	}
	if err := conn.writeJSON(map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
		return fmt.Errorf("confirm Codex runtime initialization: %w", err)
	}
	for {
		select {
		case <-stop:
			return nil
		default:
		}
		if err := observer.refreshSubscriptions(); err != nil {
			return fmt.Errorf("refresh Codex runtime subscriptions: %w", err)
		}
		until := time.Now().Add(2 * time.Second)
		for time.Now().Before(until) {
			_ = conn.SetReadDeadline(until)
			message, err := conn.readMessage()
			if isTimeout(err) {
				break
			}
			if err != nil {
				return fmt.Errorf("read Codex runtime notification: %w", err)
			}
			observer.handle(message)
		}
	}
}

type contextObserver struct {
	conn       *appServerConn
	manager    contextSessionManager
	nextID     int
	subscribed map[string]bool
	turns      map[string]string
	completed  map[string]string
}

type contextSessionManager interface {
	Snapshot() model.Status
	ResumeRuntimeTurn(provider, sessionID, turnID string, startedAt time.Time) bool
	UpdateRuntimeState(provider, sessionID, turnID, state string) bool
	UpdateContext(provider, sessionID string, usage *model.ContextUsage) bool
	ClearRuntimeState(provider, sessionID string)
}

func (o *contextObserver) call(method string, params any) (json.RawMessage, error) {
	o.nextID++
	id := o.nextID
	if err := send(o.conn, id, method, params); err != nil {
		return nil, err
	}
	_ = o.conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	for {
		data, err := o.conn.readMessage()
		if err != nil {
			return nil, err
		}
		var envelope struct {
			Method string          `json:"method"`
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(data, &envelope) != nil {
			continue
		}
		if envelope.Method != "" || envelope.ID == nil {
			o.handle(data)
			continue
		}
		if *envelope.ID == id {
			if len(envelope.Error) != 0 && string(envelope.Error) != "null" {
				var failure struct {
					Code int `json:"code"`
				}
				_ = json.Unmarshal(envelope.Error, &failure)
				return nil, fmt.Errorf("Codex app-server %s request failed (code %d)", method, failure.Code)
			}
			return envelope.Result, nil
		}
	}
}

func (o *contextObserver) refreshSubscriptions() error {
	result, err := o.call("thread/loaded/list", nil)
	if err != nil {
		return err
	}
	var loaded struct {
		Data []string `json:"data"`
	}
	if err := json.Unmarshal(result, &loaded); err != nil {
		return err
	}
	known := map[string]model.Session{}
	for _, session := range o.manager.Snapshot().Sessions {
		if session.Provider == "codex" {
			known[session.SessionID] = session
		}
	}
	for _, id := range loaded.Data {
		session, exists := known[id]
		if !exists {
			continue
		}
		turnID := session.LastTurnID
		if !o.subscribed[id] {
			if result, err := o.call("thread/resume", map[string]any{"threadId": id, "excludeTurns": true}); err == nil {
				o.subscribed[id] = true
				o.observeThread(result, turnID)
			}
		}
		// Reconcile current flags after attaching and on later refreshes. This
		// also recovers missed notifications without refreshing inactivity timers.
		if result, err := o.call("thread/read", map[string]any{"threadId": id, "includeTurns": false}); err == nil {
			if session.State == model.StateEnded {
				// A retained thread alone does not prove that its CLI resumed.
				// Read only the newest active turn's metadata, without items.
				if resumedTurn := o.recoverActiveTurn(id, result); resumedTurn != "" {
					turnID = resumedTurn
				}
			}
			o.observeThread(result, turnID)
		}
	}
	return nil
}

func (o *contextObserver) recoverActiveTurn(id string, data []byte) string {
	var snapshot struct {
		Thread struct {
			ID     string `json:"id"`
			Status struct {
				Type string `json:"type"`
			} `json:"status"`
		} `json:"thread"`
	}
	if json.Unmarshal(data, &snapshot) != nil || snapshot.Thread.ID != id || snapshot.Thread.Status.Type != "active" {
		return ""
	}
	result, err := o.call("thread/turns/list", map[string]any{
		"threadId": id, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded",
	})
	if err != nil {
		return "" // Older app-servers still recover on a new prompt/turn notification.
	}
	var turns struct {
		Data []struct {
			ID        string `json:"id"`
			Status    string `json:"status"`
			StartedAt *int64 `json:"startedAt"`
		} `json:"data"`
	}
	if json.Unmarshal(result, &turns) != nil || len(turns.Data) != 1 {
		return ""
	}
	turn := turns.Data[0]
	if turn.Status != "inProgress" || turn.StartedAt == nil {
		return ""
	}
	if o.manager.ResumeRuntimeTurn("codex", id, turn.ID, time.Unix(*turn.StartedAt, 0)) {
		delete(o.completed, id)
		return turn.ID
	}
	return ""
}

func (o *contextObserver) handle(data []byte) {
	var event struct {
		Method string `json:"method"`
		Params struct {
			ThreadID string `json:"threadId"`
			Status   struct {
				Type        string   `json:"type"`
				ActiveFlags []string `json:"activeFlags"`
			} `json:"status"`
			Turn struct {
				ID        string `json:"id"`
				StartedAt *int64 `json:"startedAt"`
			} `json:"turn"`
			Item struct {
				Type string `json:"type"`
			} `json:"item"`
			TokenUsage struct {
				Last struct {
					TotalTokens int64 `json:"totalTokens"`
				} `json:"last"`
				ModelContextWindow *int64 `json:"modelContextWindow"`
			} `json:"tokenUsage"`
		} `json:"params"`
	}
	if json.Unmarshal(data, &event) != nil || event.Params.ThreadID == "" {
		return
	}
	id := event.Params.ThreadID
	switch event.Method {
	case "turn/started":
		startedAt := time.Now()
		if event.Params.Turn.StartedAt != nil {
			startedAt = time.Unix(*event.Params.Turn.StartedAt, 0)
		}
		o.manager.ResumeRuntimeTurn("codex", id, event.Params.Turn.ID, startedAt)
		if o.turns == nil {
			o.turns = make(map[string]string)
		}
		o.turns[id] = event.Params.Turn.ID
		delete(o.completed, id)
	case "turn/completed":
		o.observeStatus(id, event.Params.Turn.ID, "idle", nil)
		if o.completed == nil {
			o.completed = make(map[string]string)
		}
		o.completed[id] = event.Params.Turn.ID
	case "thread/status/changed":
		o.observeStatus(id, o.turns[id], event.Params.Status.Type, event.Params.Status.ActiveFlags)
	case "thread/tokenUsage/updated":
		window := event.Params.TokenUsage.ModelContextWindow
		used := event.Params.TokenUsage.Last.TotalTokens
		if window == nil || *window <= 0 || used < 0 {
			o.manager.UpdateContext("codex", id, nil)
			return
		}
		percent := float64(used) * 100 / float64(*window)
		if percent > 100 {
			percent = 100
		}
		o.manager.UpdateContext("codex", id, &model.ContextUsage{
			UsedPercent: percent, UsedTokens: used, WindowTokens: *window, UpdatedAt: time.Now(),
		})
	case "thread/compacted", "thread/closed":
		o.manager.UpdateContext("codex", id, nil)
		if event.Method == "thread/closed" {
			delete(o.subscribed, id)
			delete(o.turns, id)
			delete(o.completed, id)
			o.manager.ClearRuntimeState("codex", id)
		}
	case "item/completed":
		if event.Params.Item.Type == "contextCompaction" {
			o.manager.UpdateContext("codex", id, nil)
		}
	}
}

func (o *contextObserver) observeThread(data []byte, hookTurnID string) {
	var response struct {
		Thread struct {
			ID     string `json:"id"`
			Status struct {
				Type        string   `json:"type"`
				ActiveFlags []string `json:"activeFlags"`
			} `json:"status"`
			Turns []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"turns"`
		} `json:"thread"`
	}
	if json.Unmarshal(data, &response) != nil || response.Thread.ID == "" {
		return
	}
	turnID := hookTurnID
	for _, turn := range response.Thread.Turns {
		if turn.Status == "inProgress" {
			turnID = turn.ID
		}
	}
	if o.turns == nil {
		o.turns = make(map[string]string)
	}
	o.turns[response.Thread.ID] = turnID
	o.observeStatus(response.Thread.ID, turnID, response.Thread.Status.Type, response.Thread.Status.ActiveFlags)
}

func (o *contextObserver) observeStatus(id, turnID, statusType string, flags []string) {
	if turnID == "" {
		for _, session := range o.manager.Snapshot().Sessions {
			if session.Provider == "codex" && session.SessionID == id {
				turnID = session.LastTurnID
				break
			}
		}
	}
	if turnID != "" && o.completed[id] == turnID {
		return
	}
	a, ok := adapter.Get("codex")
	if !ok {
		return
	}
	mapper, ok := a.(adapter.RuntimeStatusAdapter)
	if !ok {
		return
	}
	if state, ok := mapper.MapRuntimeStatus(statusType, flags); ok {
		o.manager.UpdateRuntimeState(a.Name(), id, turnID, state)
	}
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
