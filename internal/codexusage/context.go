package codexusage

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"agentmate/internal/model"
	"agentmate/internal/service"
)

// RunSessionContext observes only threads already loaded by the shared Codex
// app-server. It never starts a turn or reads Codex credentials or transcripts.
func RunSessionContext(stop <-chan struct{}, manager *service.Manager) {
	for {
		select {
		case <-stop:
			return
		default:
		}
		watchSessionContext(stop, manager)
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

func watchSessionContext(stop <-chan struct{}, manager *service.Manager) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	conn, err := dialAppServer(ctx)
	cancel()
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Time{})
	observer := &contextObserver{conn: conn, manager: manager, subscribed: map[string]bool{}}
	if _, err := observer.call("initialize", map[string]any{
		"clientInfo": map[string]string{"name": "agentmate-context", "title": "AgentMate context monitor", "version": "1"},
		"capabilities": map[string]any{"optOutNotificationMethods": []string{
			"item/agentMessage/delta", "item/reasoning/textDelta", "item/reasoning/summaryTextDelta",
			"item/commandExecution/outputDelta", "turn/diff/updated",
		}},
	}); err != nil {
		return
	}
	if err := conn.writeJSON(map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
		return
	}
	for {
		select {
		case <-stop:
			return
		default:
		}
		if err := observer.refreshSubscriptions(); err != nil {
			return
		}
		until := time.Now().Add(10 * time.Second)
		for time.Now().Before(until) {
			_ = conn.SetReadDeadline(until)
			message, err := conn.readMessage()
			if isTimeout(err) {
				break
			}
			if err != nil {
				return
			}
			observer.handle(message)
		}
	}
}

type contextObserver struct {
	conn       *appServerConn
	manager    *service.Manager
	nextID     int
	subscribed map[string]bool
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
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(data, &envelope) != nil {
			continue
		}
		if envelope.ID == nil {
			o.handle(data)
			continue
		}
		if *envelope.ID == id {
			if len(envelope.Error) != 0 && string(envelope.Error) != "null" {
				return nil, errors.New("Codex app-server request failed")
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
	active := map[string]bool{}
	for _, session := range o.manager.Snapshot().Sessions {
		if session.Provider == "codex" && session.State != model.StateEnded {
			active[session.SessionID] = true
		}
	}
	for _, id := range loaded.Data {
		if active[id] && !o.subscribed[id] {
			if _, err := o.call("thread/resume", map[string]string{"threadId": id}); err == nil {
				o.subscribed[id] = true
			}
		}
	}
	return nil
}

func (o *contextObserver) handle(data []byte) {
	var event struct {
		Method string `json:"method"`
		Params struct {
			ThreadID string `json:"threadId"`
			Item     struct {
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
		}
	case "item/completed":
		if event.Params.Item.Type == "contextCompaction" {
			o.manager.UpdateContext("codex", id, nil)
		}
	}
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
