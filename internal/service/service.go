// Package service 在内存中维护会话表：接收事件、汇总状态并检查进程与活动超时。
// 进程退出后这些数据会消失，不会写磁盘。
package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"agentmate/internal/adapter"
	"agentmate/internal/model"
	"agentmate/internal/process"
)

// Manager 是会话表。HTTP 处理和过期扫描会并发访问它，所以用读写锁保护 map。
// Go 的 map 本身不是并发安全的，多个 goroutine 同时读写会 panic。
type Manager struct {
	mu           sync.RWMutex // RLock 允许多个读者；Lock 独占，用于修改。
	nodeID       string
	nextSession  uint32
	sessions     map[string]model.Session
	deleted      map[string]model.Session // minimal ended-session guards, excluded from snapshots
	timeout      time.Duration
	logger       *slog.Logger
	clock        func() time.Time
	closedTurns  map[string]map[string]string
	runtimeWaits map[string]string // session key -> protected turn ID
	isAlive      func(process.Identity) (bool, error)
	discover     func(string, string) (process.Identity, bool)
	changes      map[chan Change]struct{}
}

// Change announces an accepted session mutation without blocking hook delivery.
type Change struct {
	Provider, SessionID, Kind string
	At                        time.Time
	SourceID                  string
}

// SubscribeChanges creates an independent non-blocking subscription.
// Long-lived owners may use this convenience method; transient readers should
// use Subscribe and cancel when they finish.
func (m *Manager) SubscribeChanges() <-chan Change {
	ch, _ := m.Subscribe()
	return ch
}
func (m *Manager) Subscribe() (<-chan Change, func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch := make(chan Change, 256)
	if m.changes == nil {
		m.changes = make(map[chan Change]struct{})
	}
	m.changes[ch] = struct{}{}
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if _, ok := m.changes[ch]; ok {
				delete(m.changes, ch)
				close(ch)
			}
		})
	}
}

// notify is called with the manager lock held. An overflowing subscription is
// closed, forcing consumers to resynchronize rather than silently lose alerts.
func (m *Manager) notify(c Change) {
	for ch := range m.changes {
		select {
		case ch <- c:
		default:
			close(ch)
			delete(m.changes, ch)
		}
	}
}

// NewManager 返回指针。sessions 必须用 make 初始化，对 nil map 写入会 panic。
func NewManager(timeout time.Duration, logger *slog.Logger) *Manager {
	return &Manager{sessions: make(map[string]model.Session), closedTurns: make(map[string]map[string]string), timeout: timeout, logger: logger, clock: time.Now, isAlive: process.Alive, discover: process.Discover}
}

func (m *Manager) InactivityTimeout() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.timeout
}

// SetInactivityTimeout applies to subsequent expiry checks without reopening
// stale or closed sessions or changing their last event timestamps.
func (m *Manager) SetInactivityTimeout(timeout time.Duration) error {
	if timeout <= 0 {
		return fmt.Errorf("session timeout must be positive")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.timeout != timeout {
		m.logger.Info("session inactivity timeout changed", "from", m.timeout, "to", timeout)
		m.timeout = timeout
	}
	return nil
}

// Apply 把一条事件合并进会话表，并返回更新后的会话。
// 返回 (Session, error) 是 Go 的惯用写法：失败时第一个结果是零值，调用方先看 err。
func (m *Manager) Apply(event model.AgentEvent) (model.Session, error) {
	if event.Provider == "" || event.SessionID == "" || event.Event == "" {
		return model.Session{}, fmt.Errorf("provider, session_id and event are required")
	}
	if !validEvent(event.Event) {
		// %q 会给字符串加上引号并转义，日志里更容易看清空字符串等边界值。
		return model.Session{}, fmt.Errorf("unknown event %q", event.Event)
	}
	receivedAt := m.clock()
	now := event.Timestamp
	if now.IsZero() { // time.Time 的零值表示“未设置”，不是 Unix 纪元的某一刻业务时间。
		now = receivedAt
	}
	key := event.Provider + ":" + event.SessionID

	m.mu.Lock()
	defer m.mu.Unlock() // 无论下面从哪一行 return，锁都会被释放。
	return m.applyLocked(event, key, now, receivedAt)
}

func (m *Manager) applyLocked(event model.AgentEvent, key string, now, receivedAt time.Time) (model.Session, error) {
	s, exists := m.sessions[key] // map 读取返回 (值, 是否存在)。不存在时 s 是 Session 的零值。
	if !exists {
		s, exists = m.deleted[key]
	}
	if !exists {
		if m.nextSession == ^uint32(0) {
			return model.Session{}, fmt.Errorf("session short-name capacity reached")
		}
		m.nextSession++
		s = model.Session{SourceID: m.nodeID, HostLabel: "LOCAL", SessionShortName: fmt.Sprintf("S%d", m.nextSession), Provider: event.Provider, SessionID: event.SessionID, FirstSeenAt: now, State: model.StateInitializing}
	}
	if s.State == model.StateEnded && event.Event != model.EventStarted {
		identity, resumed := m.resumeProcess(s, event, now)
		if !resumed {
			m.logger.Debug("session event ignored", append(sessionAttrs(s), "event", event.Event, "reason", "session_ended")...)
			return s, nil
		}
		event.ProcessPID, event.ProcessStart = identity.PID, identity.Start
		// Timing and diagnostics belong to the replacement CLI's new work.
		s.TaskRunningAt = time.Time{}
		s.LastMessage = ""
	}
	// Claude Code 的 hook 不带 turn_id，且主 agent 与 Task 子代理触发的工具事件共用
	// 同一个 session_id；加上所有 hook 都是 async 下发，到达顺序会乱。没有 turn 时，
	// 迟到的子代理工具事件（working）会把已 Stop（ready/completed）的会话打回 working，
	// 造成状态来回跳或卡住直到超时。这里以 UserPromptSubmit（及会话首个事件）为边界为
	// Claude 合成一个 turn，其余事件继承当前 turn，让下面的 closedTurns 守卫对 Claude 同样生效。
	if event.Provider == "claude" && event.TurnID == "" {
		if event.SourceHook == "UserPromptSubmit" || s.LastTurnID == "" {
			event.TurnID = fmt.Sprintf("c%d", now.UnixNano())
		} else {
			event.TurnID = s.LastTurnID
		}
	}
	if isTaskResult(event.Event) && event.TurnID != "" && s.LastTurnID != "" && s.LastTurnID != event.TurnID {
		m.logger.Debug("session event ignored", append(sessionAttrs(s), "event", event.Event, "turn_id", event.TurnID, "reason", "stale_turn")...)
		return s, nil
	}
	if event.TurnID != "" {
		if previous, closed := m.closedTurns[key][event.TurnID]; closed {
			// A late tool event cannot reopen a finished turn. An Interrupt or
			// failure may still correct a Stop for the same, most recent turn.
			if !isTaskResult(event.Event) || previous != model.EventCompleted ||
				event.Event == model.EventCompleted || s.LastTurnID != event.TurnID {
				m.logger.Debug("session event ignored", append(sessionAttrs(s), "event", event.Event, "turn_id", event.TurnID, "reason", "closed_turn", "previous", previous)...)
				return s, nil
			}
		}
	}
	// PreToolUse precedes an approval/input request. Its async delivery cannot
	// mean that a request has been answered, even before the runtime observer attaches.
	// tool_use_id refines the check: an ID captured when the wait began is the
	// reordered pre-prompt event and stays ignored, while a different ID is a new
	// tool call — the pending prompt was resolved and the agent moved on. Approval
	// completes via PostToolUse, but a manual denial emits no event at all, so this
	// is the only hook-side signal that can release the wait in between. Without IDs
	// on either side the guard keeps its original behavior of ignoring every call.
	preToolSignature := ""
	if event.SourceHook == "PreToolUse" {
		preToolSignature = toolSignature(event.Payload)
	}
	if event.Event == model.EventWorking && event.SourceHook == "PreToolUse" &&
		(s.State == model.StatePermissionRequired || s.State == model.StateWaitingForInput) &&
		(event.TurnID == "" || event.TurnID == s.LastTurnID) &&
		m.runtimeWaits[key] == "" &&
		shouldIgnorePreToolUse(s.WaitToolIDs, event.ToolUseID, s.WaitToolSignature, preToolSignature) {
		if event.ToolUseID != "" &&
			((len(s.WaitToolIDs) == 0 && (s.WaitToolSignature == "" || preToolSignature == s.WaitToolSignature)) ||
				(s.WaitToolSignature != "" && preToolSignature == s.WaitToolSignature && !containsToolID(s.WaitToolIDs, event.ToolUseID))) {
			// The wait was captured before any PreToolUse was observed (async reorder).
			// Adopt a matching ID as the waited-on call. PermissionRequest's tool
			// signature prevents a late parallel sibling from being mistaken for it.
			s.WaitToolIDs = append(append([]string(nil), s.WaitToolIDs...), event.ToolUseID)
			s.RecentToolIDs = appendToolID(s.RecentToolIDs, event.ToolUseID)
			s.ToolSignatures = withToolSignature(s.ToolSignatures, s.RecentToolIDs, event.ToolUseID, preToolSignature)
			m.sessions[key] = s
		}
		m.logger.Debug("session event ignored", append(sessionAttrs(s), "event", event.Event, "reason", "waiting_pre_tool")...)
		return s, nil
	}
	if waitingTurn, ok := m.runtimeWaits[key]; ok {
		if event.Event == model.EventStarted || event.Event == model.EventEnded || isTaskResult(event.Event) ||
			(event.TurnID != "" && event.TurnID != waitingTurn) {
			delete(m.runtimeWaits, key)
		} else if event.Event == model.EventWorking || event.Event == model.EventWaitingForInput || event.Event == model.EventPermissionRequired {
			m.logger.Debug("session event ignored", append(sessionAttrs(s), "event", event.Event, "reason", "runtime_wait")...)
			return s, nil
		}
	}
	oldState := s.State
	oldPID, oldProcessStart := s.ProcessPID, s.ProcessStart
	if _, known := adapter.Get(event.Provider); known && event.ProcessPID > 1 && event.ProcessStart != "" {
		s.ProcessPID, s.ProcessStart = event.ProcessPID, event.ProcessStart
	}
	if event.TurnID != "" {
		s.LastTurnID = event.TurnID
		if isTaskResult(event.Event) {
			if m.closedTurns[key] == nil {
				m.closedTurns[key] = make(map[string]string)
			}
			m.closedTurns[key][event.TurnID] = event.Event
			if len(m.closedTurns[key]) > 32 {
				m.closedTurns[key] = map[string]string{event.TurnID: event.Event}
			}
		}
	}
	if isTaskResult(event.Event) {
		s.LastTask = &model.TaskResult{Status: event.Event, TurnID: event.TurnID, FinishedAt: now, Message: event.Message}
	}
	if event.CWD != "" {
		s.CWD = event.CWD
	}
	if event.Project != "" {
		s.Project = event.Project
	}
	if event.Model != "" {
		s.Model = event.Model
	}
	if event.Event == model.EventStarted || event.Event == model.EventEnded {
		s.ContextUsage = nil
	}
	if event.Event == model.EventEnded {
		m.closeEndedTurn(key, s.LastTurnID)
	}
	if event.Message != "" {
		s.LastMessage = event.Message
	}
	// Go 允许一次给多个字段赋值，顺序与左侧一一对应。
	s.LastEventAt, s.LastEvent, s.LastSourceHook = now, event.Event, event.SourceHook
	if event.Event == model.EventStarted || event.SourceHook == "UserPromptSubmit" || isTaskResult(event.Event) || event.Event == model.EventEnded {
		s.RecentToolIDs = nil
		s.ToolSignatures = nil
	}
	if event.SourceHook == "PreToolUse" && event.ToolUseID != "" {
		s.RecentToolIDs = appendToolID(s.RecentToolIDs, event.ToolUseID)
		s.ToolSignatures = withToolSignature(s.ToolSignatures, s.RecentToolIDs, event.ToolUseID, preToolSignature)
	} else if event.SourceHook == "PostToolUse" && event.ToolUseID != "" {
		s.RecentToolIDs = removeToolID(s.RecentToolIDs, event.ToolUseID)
		s.ToolSignatures = withoutToolSignature(s.ToolSignatures, event.ToolUseID)
	}
	compactStart := exists && event.Event == model.EventStarted && event.Payload["source"] == "compact"
	if event.Event != model.EventHeartbeat && !compactStart {
		// 心跳只刷新 LastEventAt，不改变当前状态。
		s.State = stateForEvent(event.Event)
	}
	// 进入等待状态时快照尚未完成的 tool_use_id 集合（并行工具调用会连续触发多个
	// PreToolUse，提示可能对应其中任何一个）；离开等待状态时清空快照。
	if isWaitState(s.State) {
		if !isWaitState(oldState) {
			s.WaitToolSignature = toolSignature(event.Payload)
			for _, id := range s.RecentToolIDs {
				if s.WaitToolSignature == "" || s.ToolSignatures[id] == s.WaitToolSignature {
					s.WaitToolIDs = append(s.WaitToolIDs, id)
				}
			}
		}
	} else {
		if isWaitState(oldState) {
			// A denied tool has no PostToolUse. Once the wait is resolved, its ID
			// must not be mistaken for an in-flight call at the next prompt.
			for _, id := range s.WaitToolIDs {
				s.RecentToolIDs = removeToolID(s.RecentToolIDs, id)
				s.ToolSignatures = withoutToolSignature(s.ToolSignatures, id)
			}
		}
		s.WaitToolIDs = nil
		s.WaitToolSignature = ""
	}
	if isTaskResult(event.Event) {
		s.TaskStateAt = receivedAt
	} else if !isTaskState(s.State) {
		s.TaskStateAt = time.Time{}
	}
	wasActive := isActiveState(oldState)
	isActive := isActiveState(s.State)
	if isActive && !wasActive {
		if oldState != model.StateStale {
			s.TaskSeconds = 0
		}
		s.TaskRunningAt = now
	} else if !isActive && wasActive && !s.TaskRunningAt.IsZero() {
		if seconds := now.Sub(s.TaskRunningAt) / time.Second; seconds > 0 {
			if uint64(s.TaskSeconds)+uint64(seconds) > uint64(^uint32(0)) {
				s.TaskSeconds = ^uint32(0)
			} else {
				s.TaskSeconds += uint32(seconds)
			}
		}
		s.TaskRunningAt = time.Time{}
	}
	if !exists {
		m.logger.Info("session created", sessionAttrs(s)...)
	}
	if s.ProcessPID > 1 && (s.ProcessPID != oldPID || s.ProcessStart != oldProcessStart) {
		m.logger.Info("session process PID detected", sessionAttrs(s)...)
	}
	if oldState != s.State {
		attrs := append(sessionAttrs(s), "from", oldState, "to", s.State)
		if s.LastTask != nil {
			attrs = append(attrs, "last_task", s.LastTask.Status)
			if s.LastTask.Message != "" {
				attrs = append(attrs, "task_message", s.LastTask.Message)
			}
		}
		m.logger.Info("session state changed", attrs...)
	}
	// map 里存的是结构体值，不是指针。改完局部变量 s 后必须写回，否则修改会丢失。
	m.sessions[key] = s
	delete(m.deleted, key)
	m.notify(Change{Provider: s.Provider, SessionID: s.SessionID, Kind: event.Event, At: now})
	return s, nil
}

// Snapshot 复制当前汇总。持有的是读锁，所以不会挡住另一次 Snapshot，但会等到 Apply 结束。
func (m *Manager) Snapshot() model.Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	counts := map[string]int{}
	sessions := make([]model.Session, 0, len(m.sessions)) // 第三个参数是容量，避免 append 时反复扩容。
	for _, s := range m.sessions {
		sessions = append(sessions, s)
		counts[s.State]++
	}
	// map 的遍历顺序是随机的。排序后每次返回的会话列表稳定，方便测试和人工查看。
	sort.Slice(sessions, func(i, j int) bool {
		return sessions[i].Provider+sessions[i].SessionID < sessions[j].Provider+sessions[j].SessionID
	})
	overall := "idle"
	// 展示时优先呈现需要处理或有异常的会话。
	for _, state := range []string{model.StatePermissionRequired, model.StateWaitingForInput, model.StateThinking, model.StateWorking, model.StateStale, model.StateTaskFailed, model.StateTaskCanceled, model.StateTaskSuccess, model.StateReady, model.StateInitializing, model.StateOffline} {
		if counts[state] > 0 {
			overall = state
			break
		}
	}
	return model.Status{OverallState: overall, Total: len(sessions), Counts: counts, Sessions: sessions}
}

// UpdateContext accepts only provider-reported usage. A nil value invalidates
// the last reading, for example immediately after compaction.
func (m *Manager) UpdateContext(provider, sessionID string, usage *model.ContextUsage) bool {
	a, known := adapter.Get(provider)
	if !known || !a.IsContextSupported() || sessionID == "" {
		return false
	}
	if usage != nil && (usage.WindowTokens <= 0 || usage.UsedTokens < 0 ||
		usage.UsedPercent < 0 || usage.UsedPercent > 100) {
		return false
	}
	key := provider + ":" + sessionID
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[key]
	if !ok {
		return false // A status-line update cannot manufacture a lifecycle session.
	}
	if s.State == model.StateEnded {
		return false
	}
	if usage != nil {
		copy := *usage
		if copy.UpdatedAt.IsZero() {
			copy.UpdatedAt = time.Now()
		}
		if s.ContextUsage != nil && copy.UpdatedAt.Before(s.ContextUsage.UpdatedAt) {
			return false
		}
		s.ContextUsage = &copy
	} else {
		s.ContextUsage = nil
	}
	m.sessions[key] = s
	m.notify(Change{Provider: provider, SessionID: sessionID})
	return true
}

// Expire checks associated CLI processes and marks quiet working sessions stale.
func (m *Manager) Expire(now time.Time) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := 0
	for key, s := range m.sessions {
		if s.State == model.StateEnded {
			continue
		}
		if s.ProcessPID <= 1 && s.CWD != "" {
			if id, found := m.discover(s.Provider, s.CWD); found && id.PID > 1 && id.Start != "" {
				s.ProcessPID, s.ProcessStart = id.PID, id.Start
				m.sessions[key] = s
				m.logger.Info("session process PID detected", sessionAttrs(s)...)
			}
		}
		if s.ProcessPID > 1 {
			alive, err := m.isAlive(process.Identity{PID: s.ProcessPID, Start: s.ProcessStart})
			if err == nil && !alive {
				oldState := s.State
				s.State = model.StateEnded
				s.LastEvent = model.EventEnded
				s.LastSourceHook = ""
				s.LastMessage = "Agent process exited"
				s.LastEventAt = now
				s.ContextUsage = nil
				s.TaskStateAt = time.Time{}
				delete(m.runtimeWaits, key)
				m.closeEndedTurn(key, s.LastTurnID)
				m.sessions[key] = s
				changed++
				m.notify(Change{Provider: s.Provider, SessionID: s.SessionID})
				m.logger.Info("session state changed", append(sessionAttrs(s), "from", oldState, "to", model.StateEnded, "reason", "process_exited")...)
				continue
			}
		}
		if isTaskState(s.State) && !s.TaskStateAt.IsZero() && now.Sub(s.TaskStateAt) >= time.Minute {
			oldState := s.State
			s.State = model.StateReady
			s.TaskStateAt = time.Time{}
			m.sessions[key] = s
			changed++
			m.notify(Change{Provider: s.Provider, SessionID: s.SessionID})
			m.logger.Info("session state changed", append(sessionAttrs(s), "from", oldState, "to", model.StateReady, "reason", "task_display_timeout")...)
			continue
		}
		if (s.State == model.StateWorking || s.State == model.StateThinking) && now.Sub(s.LastEventAt) >= m.timeout {
			oldState := s.State
			s.State = model.StateStale
			if !s.TaskRunningAt.IsZero() {
				if seconds := now.Sub(s.TaskRunningAt) / time.Second; seconds > 0 {
					if uint64(s.TaskSeconds)+uint64(seconds) > uint64(^uint32(0)) {
						s.TaskSeconds = ^uint32(0)
					} else {
						s.TaskSeconds += uint32(seconds)
					}
				}
				s.TaskRunningAt = time.Time{}
			}
			m.sessions[key] = s
			changed++
			m.notify(Change{Provider: s.Provider, SessionID: s.SessionID})
			m.logger.Info("session state changed", append(sessionAttrs(s), "from", oldState, "to", model.StateStale, "reason", "timeout")...)
		}
	}
	return changed
}

func sessionAttrs(s model.Session) []any {
	id := s.SessionID
	if len(id) > 8 {
		id = id[len(id)-8:]
	}
	attrs := []any{"session_id", id, "provider", s.Provider}
	if s.ProcessPID > 1 {
		attrs = append(attrs, "pid", s.ProcessPID)
	}
	if s.CWD != "" {
		attrs = append(attrs, "cwd", s.CWD)
	}
	if s.Model != "" {
		attrs = append(attrs, "model", s.Model)
	}
	return attrs
}

// RunExpiry 每隔 interval 扫描一次，直到 stop 被关闭。
// 参数类型是 <-chan struct{}：只接收、不能发送。调用方保留发送和关闭的权利。
func (m *Manager) RunExpiry(stop <-chan struct{}, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop() // 不 Stop 的话，ticker 的内部 goroutine 会一直存在。
	for {
		// select 同时等待多个 channel。哪个先就绪就走哪个分支；都就绪时随机选一个。
		select {
		case now := <-ticker.C:
			m.Expire(now)
		case <-stop:
			return
		}
	}
}

func validEvent(event string) bool {
	switch event {
	case model.EventStarted, model.EventWorking, model.EventWaitingForInput, model.EventPermissionRequired, model.EventCompleted, model.EventFailed, model.EventCancelled, model.EventHeartbeat, model.EventEnded:
		return true
	}
	return false
}

func isTaskResult(event string) bool {
	return event == model.EventCompleted || event == model.EventCancelled || event == model.EventFailed
}

func isTaskState(state string) bool {
	return state == model.StateTaskSuccess || state == model.StateTaskCanceled || state == model.StateTaskFailed
}

func isActiveState(state string) bool {
	return state == model.StateWorking || state == model.StateThinking || state == model.StateWaitingForInput || state == model.StatePermissionRequired
}

func isWaitState(state string) bool {
	return state == model.StatePermissionRequired || state == model.StateWaitingForInput
}

// isNewToolCall reports whether a PreToolUse tool_use_id proves the agent moved
// past the calls the current wait was captured for. An unknown ID on either side
// keeps the conservative behavior of treating the event as a reordered delivery.
func isNewToolCall(waitIDs []string, id string) bool {
	if id == "" || len(waitIDs) == 0 {
		return false
	}
	for _, wait := range waitIDs {
		if wait == id {
			return false
		}
	}
	return true
}

func shouldIgnorePreToolUse(waitIDs []string, id, waitSignature, signature string) bool {
	if waitSignature == "" {
		return !isNewToolCall(waitIDs, id)
	}
	// PermissionRequest identifies the requested tool by name and input, not ID.
	// Until that call's PreToolUse arrives, another parallel call cannot prove
	// the prompt was answered. Missing signature data is equally inconclusive.
	return id == "" || signature == "" || signature == waitSignature ||
		len(waitIDs) == 0 || containsToolID(waitIDs, id)
}

func containsToolID(ids []string, id string) bool {
	for _, current := range ids {
		if current == id {
			return true
		}
	}
	return false
}

func toolSignature(payload map[string]any) string {
	name, ok := payload["tool_name"].(string)
	input, hasInput := payload["tool_input"]
	if !ok || name == "" || !hasInput {
		return ""
	}
	data, err := json.Marshal([]any{name, input})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func withToolSignature(signatures map[string]string, ids []string, id, signature string) map[string]string {
	next := make(map[string]string, len(ids))
	for _, key := range ids {
		if value, ok := signatures[key]; ok {
			next[key] = value
		}
	}
	next[id] = signature
	return next
}

func withoutToolSignature(signatures map[string]string, id string) map[string]string {
	if len(signatures) == 0 {
		return nil
	}
	next := make(map[string]string, len(signatures))
	for key, value := range signatures {
		if key != id {
			next[key] = value
		}
	}
	if len(next) == 0 {
		return nil
	}
	return next
}

// appendToolID keeps a bounded rolling window of recent tool_use_ids. It always
// copies, so snapshots handed out by Snapshot never share a backing array with
// live session state.
func appendToolID(ids []string, id string) []string {
	const maxToolIDs = 16
	next := make([]string, 0, len(ids)+1)
	next = append(next, ids...)
	next = append(next, id)
	if len(next) > maxToolIDs {
		next = next[len(next)-maxToolIDs:]
	}
	return next
}

func removeToolID(ids []string, id string) []string {
	var next []string
	for _, current := range ids {
		if current != id {
			next = append(next, current)
		}
	}
	return next
}

// stateForEvent 把事件收成会话状态。心跳在 Apply 里被单独处理，不会走到这里改变状态。
func stateForEvent(event string) string {
	switch event {
	case model.EventStarted:
		return model.StateReady
	case model.EventCompleted:
		return model.StateTaskSuccess
	case model.EventFailed:
		return model.StateTaskFailed
	case model.EventCancelled:
		return model.StateTaskCanceled
	case model.EventWorking, model.EventHeartbeat:
		return model.StateWorking
	case model.EventWaitingForInput:
		return model.StateWaitingForInput
	case model.EventPermissionRequired:
		return model.StatePermissionRequired
	case model.EventEnded:
		return model.StateEnded
	default:
		return model.StateOffline
	}
}

// SetNodeID binds locally collected sessions to the durable node identity.
func (m *Manager) SetNodeID(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodeID = id
	for key, s := range m.sessions {
		s.SourceID = id
		m.sessions[key] = s
	}
}
