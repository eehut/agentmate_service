// Package model 定义 daemon 在进程内交换的数据结构。
// 这里没有业务逻辑，只有事件名、会话状态，以及和 JSON 互转的字段。
package model

import "time"

// 事件名是 hook 或 HTTP 客户端上报的动作。
// 同一组 const 里未写类型的常量，会沿用第一个常量的类型推断；
// 这里每个都显式写成字符串字面量，类型就是 untyped string，赋给 string 字段即可。
const (
	EventStarted            = "started"
	EventWorking            = "working"
	EventWaitingForInput    = "waiting_for_input"
	EventPermissionRequired = "permission_required"
	EventCompleted          = "completed"
	EventFailed             = "failed"
	EventCancelled          = "cancelled"
	EventHeartbeat          = "heartbeat"
	EventEnded              = "ended"
)

// 会话状态描述当前展示阶段；一轮任务的结果由 Session.LastTask 单独记录。
const (
	StateWorking            = "working"
	StateThinking           = "thinking"
	StateWaitingForInput    = "waiting_for_input"
	StatePermissionRequired = "permission_required"
	StateTaskSuccess        = "task_success"
	StateTaskCanceled       = "task_canceled"
	StateTaskFailed         = "task_failed"
	StateOffline            = "offline"
	StateInitializing       = "initializing"
	StateReady              = "ready"
	StateStale              = "stale"
	StateEnded              = "ended"
)

// AgentEvent 是一次上报。首字母大写表示导出：其他 package 可以引用 model.AgentEvent。
// 反引号里的 `json:"..."` 是结构体标签，encoding/json 用它决定 JSON 字段名。
// omitempty 表示该字段为零值（空字符串、nil、时间零值）时，编码时省略这个键。
type AgentEvent struct {
	Provider     string         `json:"provider"`
	SessionID    string         `json:"session_id"`
	Event        string         `json:"event"`
	Timestamp    time.Time      `json:"timestamp,omitempty"`
	CWD          string         `json:"cwd,omitempty"`
	Project      string         `json:"project,omitempty"`
	Model        string         `json:"model,omitempty"`
	Message      string         `json:"message,omitempty"`
	SourceHook   string         `json:"source_hook,omitempty"`
	ToolUseID    string         `json:"tool_use_id,omitempty"`
	Payload      map[string]any `json:"payload,omitempty"` // any 是 interface{} 的别名，这里表示任意 JSON 值。
	TurnID       string         `json:"turn_id,omitempty"`
	ProcessPID   int            `json:"process_pid,omitempty"`
	ProcessStart string         `json:"process_start,omitempty"`
}

// TaskResult 是最近一轮已结束任务的结果，与会话当前状态相互独立。
type TaskResult struct {
	Status     string    `json:"status"`
	TurnID     string    `json:"turn_id,omitempty"`
	FinishedAt time.Time `json:"finished_at"`
	Message    string    `json:"message,omitempty"`
}

// ContextUsage describes the latest known occupancy of one model context window.
// It is separate from account quota and cumulative session token usage.
type ContextUsage struct {
	UsedPercent  float64   `json:"used_percent"`
	UsedTokens   int64     `json:"used_tokens"`
	WindowTokens int64     `json:"window_tokens"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Session 是某个 provider 下一次会话的当前快照。
type Session struct {
	// SourceID namespaces remote projection identities; it is not a hook field.
	SourceID         string        `json:"source_id"`
	SourceEpoch      string        `json:"source_epoch,omitempty"`
	HostLabel        string        `json:"host_label"`
	SessionShortName string        `json:"session_short_name"`
	Provider         string        `json:"provider"`
	SessionID        string        `json:"session_id"`
	CWD              string        `json:"cwd,omitempty"`
	Project          string        `json:"project,omitempty"`
	Model            string        `json:"model,omitempty"`
	State            string        `json:"state"`
	FirstSeenAt      time.Time     `json:"first_seen_at"`
	LastEventAt      time.Time     `json:"last_event_at"`
	LastEvent        string        `json:"last_event"`
	LastSourceHook   string        `json:"last_source_hook,omitempty"`
	LastMessage      string        `json:"last_message,omitempty"`
	LastTurnID       string        `json:"last_turn_id,omitempty"`
	LastTask         *TaskResult   `json:"last_task,omitempty"`
	ContextUsage     *ContextUsage `json:"context_usage,omitempty"`
	ProcessPID       int           `json:"process_pid,omitempty"`
	ProcessStart     string        `json:"process_start,omitempty"`
	TaskSeconds      uint32        `json:"-"`
	TaskRunningAt    time.Time     `json:"-"`
	TaskStateAt      time.Time     `json:"-"`
	// RecentToolIDs 记录尚未收到 PostToolUse 的最近若干 tool_use_id，进入等待状态时
	// 快照到 WaitToolIDs，用于区分“乱序迟到的同一次调用”和“已越过提示的新调用”。
	// 仅本机 hook 采集使用，不参与序列化与远程投影。
	RecentToolIDs []string `json:"-"`
	WaitToolIDs   []string `json:"-"`
	// ToolSignatures stores hashes of pending tool names and inputs. PermissionRequest
	// has no tool_use_id, so its signature identifies late PreToolUse deliveries.
	ToolSignatures    map[string]string `json:"-"`
	WaitToolSignature string            `json:"-"`
}

// Status 是全部会话的汇总，供 /v1/status 返回。
type Status struct {
	OverallState string         `json:"overall_state"`
	Total        int            `json:"total"`
	Counts       map[string]int `json:"counts"`
	Sessions     []Session      `json:"sessions,omitempty"`
}
