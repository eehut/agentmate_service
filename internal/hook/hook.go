// Package hook 把 Codex / Claude Code 写到 stdin 的 hook JSON，
// 转换成 AgentEvent，再 POST 给本机 daemon。
// 这个命令由 agent 在生命周期事件时拉起，不能往 stdout 写内容，否则会干扰 agent。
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
	"agentmate/internal/process"
)

// Payload 是两种 provider 共用的 hook 字段。JSON 里多出来的键会被忽略。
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
	TurnID           string `json:"turn_id"`
}

// Run 读取一份 hook 载荷并转发给 endpoint。
// input / output / errOut 用 io.Reader、io.Writer 接口，而不是直接用 os.Stdin，
// 这样测试可以传入 strings.NewReader 和 io.Discard。
// 未知事件以及 daemon 连不上时返回 nil：hook 失败不应让 agent 本身失败。
func Run(provider, endpoint string, input io.Reader, output io.Writer, errOut io.Writer) error {
	// LimitReader 最多读 1 MiB，防止异常输入把进程撑满。
	data, err := io.ReadAll(io.LimitReader(input, 1<<20))
	if err != nil {
		return err
	}
	// 同一份 JSON 解析两次：raw 保留原始对象，稍后放进 AgentEvent.Payload；
	// p 只取出本包关心的固定字段。
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		// %w 包装底层错误。调用方可以用 errors.Is / errors.Unwrap 取出原始错误。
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
	if (provider == "codex" || provider == "claude") && p.HookEventName == "SessionStart" {
		if identity, found := process.Discover(provider, p.CWD); found {
			event.ProcessPID, event.ProcessStart = identity.PID, identity.Start
		}
	}
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	// context 用来给这一次 HTTP 调用设置截止时间。cancel 必须调用，否则计时器会泄漏。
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
	defer resp.Body.Close() // 读完或丢弃 body 后必须关闭，连接才能回到连接池。
	// output 参数故意不写。hook 的 stdout 会被 agent 读取，这里只把响应体丢掉。
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 300 {
		fmt.Fprintf(errOut, "agentmate hook: daemon returned HTTP %d\n", resp.StatusCode)
	}
	return nil
}

// mapEvent 把 provider 的 hook 名映射成统一事件。
// 第二个返回值 ok 为 false 表示这个 hook 不需要上报，调用方应直接忽略。
func mapEvent(provider string, p Payload) (model.AgentEvent, bool) {
	h := p.HookEventName
	e := model.AgentEvent{Provider: strings.ToLower(provider), SessionID: p.SessionID, CWD: p.CWD, SourceHook: h, Message: p.Message, TurnID: p.TurnID}
	switch h {
	case "SessionStart":
		e.Event = model.EventStarted
	case "UserPromptSubmit", "PreToolUse", "PostToolUse":
		e.Event = model.EventWorking
	case "PermissionRequest":
		e.Event = model.EventPermissionRequired
	case "Notification":
		// 只有权限提示才上报；其他通知（例如普通消息）直接丢弃。
		if p.NotificationType != "permission_prompt" {
			return e, false
		}
		e.Event = model.EventPermissionRequired
	case "Stop":
		e.Event = model.EventCompleted
	case "StopFailure":
		// 多返回值可以同时赋值。消息优先用更详细的 error_details。
		e.Event, e.Message = model.EventFailed, firstNonEmpty(p.ErrorDetails, p.Error)
	case "Interrupt":
		e.Event = model.EventCompleted
	case "SessionEnd":
		e.Event = model.EventEnded
		e.Message = p.Reason
	default:
		return e, false
	}
	return e, true
}

// firstNonEmpty 的参数 values ...string 是可变参数，调用时可以传任意个字符串。
// 在函数体内，values 的类型就是 []string。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// EndpointFromEnv 读取上报地址。环境变量为空时用本机默认端口。
func EndpointFromEnv() string {
	if v := os.Getenv("AGENTMATE_ENDPOINT"); v != "" {
		return v
	}
	return "http://127.0.0.1:8765/v1/events"
}
