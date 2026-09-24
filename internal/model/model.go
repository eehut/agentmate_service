package model

import "time"

const (
	EventStarted            = "started"
	EventWorking            = "working"
	EventWaitingForInput    = "waiting_for_input"
	EventPermissionRequired = "permission_required"
	EventCompleted          = "completed"
	EventFailed             = "failed"
	EventCancelled          = "cancelled"
	EventHeartbeat          = "heartbeat"
)

const (
	StateWorking            = "working"
	StateWaitingForInput    = "waiting_for_input"
	StatePermissionRequired = "permission_required"
	StateCompleted          = "completed"
	StateFailed             = "failed"
	StateCancelled          = "cancelled"
	StateOffline            = "offline"
)

type AgentEvent struct {
	Provider   string         `json:"provider"`
	SessionID  string         `json:"session_id"`
	Event      string         `json:"event"`
	Timestamp  time.Time      `json:"timestamp,omitempty"`
	CWD        string         `json:"cwd,omitempty"`
	Project    string         `json:"project,omitempty"`
	Message    string         `json:"message,omitempty"`
	SourceHook string         `json:"source_hook,omitempty"`
	Payload    map[string]any `json:"payload,omitempty"`
}

type Session struct {
	Provider       string    `json:"provider"`
	SessionID      string    `json:"session_id"`
	CWD            string    `json:"cwd,omitempty"`
	Project        string    `json:"project,omitempty"`
	State          string    `json:"state"`
	FirstSeenAt    time.Time `json:"first_seen_at"`
	LastEventAt    time.Time `json:"last_event_at"`
	LastEvent      string    `json:"last_event"`
	LastSourceHook string    `json:"last_source_hook,omitempty"`
	LastMessage    string    `json:"last_message,omitempty"`
}

type Status struct {
	OverallState string         `json:"overall_state"`
	Total        int            `json:"total"`
	Counts       map[string]int `json:"counts"`
	Sessions     []Session      `json:"sessions,omitempty"`
}
