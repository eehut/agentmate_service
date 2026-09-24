package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"agentmate/internal/model"
)

type Payload struct {
	SessionID        string `json:"session_id"`
	CWD              string `json:"cwd"`
	HookEventName    string `json:"hook_event_name"`
	TranscriptPath   string `json:"transcript_path"`
	Message          string `json:"message"`
	NotificationType string `json:"notification_type"`
	Error            string `json:"error"`
	ErrorDetails     string `json:"error_details"`
	Reason           string `json:"reason"`
}

func Run(provider, endpoint string, input io.Reader, output io.Writer, errOut io.Writer) error {
	data, err := io.ReadAll(io.LimitReader(input, 1<<20))
	if err != nil {
		return err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("invalid hook JSON: %w", err)
	}
	var p Payload
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	if p.SessionID == "" || p.HookEventName == "" {
		return fmt.Errorf("hook payload requires session_id and hook_event_name")
	}
	event, ok := mapEvent(provider, p)
	if !ok {
		return nil
	}
	event.Payload = raw
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: time.Second}).Do(req)
	if err != nil {
		fmt.Fprintf(errOut, "agentmate hook: daemon unavailable: %v\n", err)
		return nil
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 300 {
		fmt.Fprintf(errOut, "agentmate hook: daemon returned HTTP %d\n", resp.StatusCode)
	}
	return nil
}

func mapEvent(provider string, p Payload) (model.AgentEvent, bool) {
	h := p.HookEventName
	e := model.AgentEvent{Provider: strings.ToLower(provider), SessionID: p.SessionID, CWD: p.CWD, SourceHook: h, Message: p.Message}
	switch h {
	case "SessionStart":
		e.Event = model.EventStarted
	case "UserPromptSubmit", "PreToolUse", "PostToolUse":
		e.Event = model.EventWorking
	case "PermissionRequest":
		e.Event = model.EventPermissionRequired
	case "Notification":
		if p.NotificationType != "permission_prompt" {
			return e, false
		}
		e.Event = model.EventPermissionRequired
	case "Stop":
		e.Event = model.EventWaitingForInput
	case "StopFailure":
		e.Event, e.Message = model.EventFailed, firstNonEmpty(p.ErrorDetails, p.Error)
	case "Interrupt":
		e.Event = model.EventWaitingForInput
	case "SessionEnd":
		e.Event = model.EventCancelled
		e.Message = p.Reason
	default:
		return e, false
	}
	return e, true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func EndpointFromEnv() string {
	if v := os.Getenv("AGENTMATE_ENDPOINT"); v != "" {
		return v
	}
	return "http://127.0.0.1:8765/v1/events"
}
