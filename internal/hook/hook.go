// Package hook 把 Codex / Claude Code 写到 stdin 的 hook JSON，
// 转换成 AgentEvent，再 POST 给本机 daemon。
// 这个命令由 agent 在生命周期事件时拉起，不能往 stdout 写内容，否则会干扰 agent。
package hook

import (
	"agentmate/internal/nodeconfig"
	"agentmate/internal/securestore"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"agentmate/internal/adapter"
	"agentmate/internal/ipc"
	"agentmate/internal/model"
	"agentmate/internal/process"
)

type Payload = adapter.Payload

// Run 读取一份 hook 载荷并转发给 endpoint。
// input / output / errOut 用 io.Reader、io.Writer 接口，而不是直接用 os.Stdin，
// 这样测试可以传入 strings.NewReader 和 io.Discard。
// 未知事件以及 daemon 连不上时返回 nil：hook 失败不应让 agent 本身失败。
func Run(provider, endpoint string, input io.Reader, output io.Writer, errOut io.Writer) error {
	return run(provider, endpoint, input, output, errOut, process.Discover)
}

func run(provider, endpoint string, input io.Reader, output io.Writer, errOut io.Writer, discover func(string, string) (process.Identity, bool)) error {
	a, found := adapter.Get(provider)
	if !found {
		return fmt.Errorf("unknown provider %q", provider)
	}
	var p Payload
	if responder, ok := a.(adapter.HookResponseAdapter); ok && output != nil {
		defer func() {
			if reply := responder.HookResponse(p); len(reply) > 0 {
				_, _ = output.Write(reply)
			}
		}()
	}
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
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	p.Raw = raw
	if normalizer, ok := a.(adapter.PayloadNormalizer); ok {
		p = normalizer.NormalizePayload(p)
	}
	if p.SessionID == "" || p.HookEventName == "" {
		return fmt.Errorf("hook payload requires session_id and hook_event_name")
	}
	event, ok := a.MapEvent(p)
	if !ok {
		return nil
	}
	event.Payload = raw
	resumer, canResume := a.(adapter.SessionResumeAdapter)
	if event.Event == model.EventStarted || (canResume && resumer.IsResumeEvent(event)) {
		if identity, found := discover(a.Name(), event.CWD); found {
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
	client, requestURL, err := clientForEndpoint(endpoint)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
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

// RunStatusLine forwards Claude's provider-calculated context percentage while
// preserving the user's existing status-line output.
func RunStatusLine(endpoint, original string, input io.Reader, output, errOut io.Writer) error {
	data, err := io.ReadAll(io.LimitReader(input, 1<<20))
	if err != nil {
		return err
	}
	var value struct {
		SessionID string `json:"session_id"`
		Context   struct {
			UsedPercent  *float64 `json:"used_percentage"`
			UsedTokens   int64    `json:"total_input_tokens"`
			WindowTokens int64    `json:"context_window_size"`
		} `json:"context_window"`
	}
	if err := json.Unmarshal(data, &value); err == nil && value.SessionID != "" {
		var usage *model.ContextUsage
		if value.Context.UsedPercent != nil && value.Context.WindowTokens > 0 && value.Context.UsedTokens >= 0 {
			usage = &model.ContextUsage{UsedPercent: *value.Context.UsedPercent,
				UsedTokens: value.Context.UsedTokens, WindowTokens: value.Context.WindowTokens,
				UpdatedAt: time.Now()}
		}
		body, _ := json.Marshal(map[string]any{"provider": "claude", "session_id": value.SessionID, "context_usage": usage})
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		client, requestURL, err := clientForEndpoint(endpoint)
		if err == nil {
			requestURL = strings.TrimSuffix(requestURL, "/v1/events") + "/v1/context-usage"
			if req, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(body)); err == nil {
				req.Header.Set("Content-Type", "application/json")
				if resp, err := client.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}
		}
		cancel()
	}
	if original != "" {
		command := originalCommand(original)
		command.Stdin = bytes.NewReader(data)
		command.Stdout = output
		command.Stderr = errOut
		return command.Run()
	}
	return nil
}

func clientForEndpoint(endpoint string) (*http.Client, string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, "", fmt.Errorf("invalid endpoint: %w", err)
	}
	if u.Scheme != "unix" {
		return &http.Client{Timeout: time.Second}, endpoint, nil
	}
	if u.Host != "" || !filepath.IsAbs(u.Path) || u.RawQuery != "" || u.Fragment != "" {
		return nil, "", fmt.Errorf("invalid Unix socket endpoint %q", endpoint)
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", u.Path)
	}}
	return &http.Client{Timeout: time.Second, Transport: transport}, "http://agentmate/v1/events", nil
}

// EndpointFromEnv uses an explicit endpoint or the local Unix socket.
func EndpointFromEnv() string {
	if v := os.Getenv("AGENTMATE_ENDPOINT"); v != "" {
		return v
	}
	if runtime.GOOS == "windows" {
		address := nodeconfig.DefaultHookListen
		if home, err := os.UserHomeDir(); err == nil {
			var config nodeconfig.Config
			if securestore.Read(nodeconfig.DefaultPath(home), &config) == nil && nodeconfig.LoopbackAddress(config.HookListen) == nil {
				address = config.HookListen
			}
		}
		return "http://" + address + "/v1/events"
	}
	path, err := ipc.DefaultSocketPath()
	if err != nil {
		return "http://127.0.0.1:8765/v1/events"
	}
	return (&url.URL{Scheme: "unix", Path: path}).String()
}
