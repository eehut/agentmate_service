// Package service 在内存中维护会话表：接收事件、汇总状态，并把超时会话标成 offline。
// 进程退出后这些数据会消失，不会写磁盘。
package service

import (
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"agentmate/internal/model"
)

// Manager 是会话表。HTTP 处理和过期扫描会并发访问它，所以用读写锁保护 map。
// Go 的 map 本身不是并发安全的，多个 goroutine 同时读写会 panic。
type Manager struct {
	mu       sync.RWMutex // RLock 允许多个读者；Lock 独占，用于修改。
	sessions map[string]model.Session
	timeout  time.Duration
	logger   *slog.Logger
}

// NewManager 返回指针。sessions 必须用 make 初始化，对 nil map 写入会 panic。
func NewManager(timeout time.Duration, logger *slog.Logger) *Manager {
	return &Manager{sessions: make(map[string]model.Session), timeout: timeout, logger: logger}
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
	now := event.Timestamp
	if now.IsZero() { // time.Time 的零值表示“未设置”，不是 Unix 纪元的某一刻业务时间。
		now = time.Now()
	}
	key := event.Provider + ":" + event.SessionID

	m.mu.Lock()
	defer m.mu.Unlock() // 无论下面从哪一行 return，锁都会被释放。
	s, exists := m.sessions[key] // map 读取返回 (值, 是否存在)。不存在时 s 是 Session 的零值。
	if !exists {
		s = model.Session{Provider: event.Provider, SessionID: event.SessionID, FirstSeenAt: now}
		m.logger.Info("session created", "provider", event.Provider, "session_id", event.SessionID)
	}
	oldState := s.State
	if event.CWD != "" {
		s.CWD = event.CWD
	}
	if event.Project != "" {
		s.Project = event.Project
	}
	if event.Message != "" {
		s.LastMessage = event.Message
	}
	// Go 允许一次给多个字段赋值，顺序与左侧一一对应。
	s.LastEventAt, s.LastEvent, s.LastSourceHook = now, event.Event, event.SourceHook
	if event.Event != model.EventHeartbeat {
		// 心跳只刷新 LastEventAt，不改变当前状态。
		s.State = stateForEvent(event.Event)
	}
	if oldState != s.State {
		m.logger.Info("session state changed", "provider", s.Provider, "session_id", s.SessionID, "from", oldState, "to", s.State)
	}
	// map 里存的是结构体值，不是指针。改完局部变量 s 后必须写回，否则修改会丢失。
	m.sessions[key] = s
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
	// 按严重程度从高到低看：有失败就报失败，否则看权限、等待输入、工作中、离线。
	// 全是 completed / cancelled 时保持 idle。
	for _, state := range []string{model.StateFailed, model.StatePermissionRequired, model.StateWaitingForInput, model.StateWorking, model.StateOffline} {
		if counts[state] > 0 {
			overall = state
			break
		}
	}
	return model.Status{OverallState: overall, Total: len(sessions), Counts: counts, Sessions: sessions}
}

// Expire 把超过 timeout 仍无新事件的活跃会话改成 offline，返回本次改变的数量。
func (m *Manager) Expire(now time.Time) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := 0
	for key, s := range m.sessions {
		if s.State == model.StateWorking || s.State == model.StateWaitingForInput || s.State == model.StatePermissionRequired {
			if now.Sub(s.LastEventAt) >= m.timeout {
				s.State = model.StateOffline
				m.sessions[key] = s // range 拿到的 s 是副本，改状态后要写回 map。
				changed++
				m.logger.Info("session became offline", "provider", s.Provider, "session_id", s.SessionID)
			}
		}
	}
	return changed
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
	case model.EventStarted, model.EventWorking, model.EventWaitingForInput, model.EventPermissionRequired, model.EventCompleted, model.EventFailed, model.EventCancelled, model.EventHeartbeat:
		return true
	}
	return false
}

// stateForEvent 把事件收成会话状态。心跳在 Apply 里被单独处理，不会走到这里改变状态。
func stateForEvent(event string) string {
	switch event {
	case model.EventStarted, model.EventWorking, model.EventHeartbeat:
		return model.StateWorking
	case model.EventWaitingForInput:
		return model.StateWaitingForInput
	case model.EventPermissionRequired:
		return model.StatePermissionRequired
	case model.EventCompleted:
		return model.StateCompleted
	case model.EventFailed:
		return model.StateFailed
	case model.EventCancelled:
		return model.StateCancelled
	default:
		return model.StateOffline
	}
}
