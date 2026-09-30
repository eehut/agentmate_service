// Package httpapi 把内存中的会话管理器暴露成只监听本机的 HTTP 接口。
package httpapi

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/model"
	"agentmate/internal/service"
	"agentmate/internal/version"
)

//go:embed index.html
var indexHTML []byte

//go:embed images
var imagesFS embed.FS

// Server 保存处理请求所需的依赖。字段名小写，所以包外不能直接读写，
// 只能通过 New 和下面的方法使用。
type Server struct {
	manager *service.Manager
	logger  *slog.Logger
	usage   *codexusage.Collector
}

// New 注册路由并返回 http.Handler。
// 返回接口而不是 *Server，是因为 net/http 只要求 ServeHTTP 这一个方法；
// 调用方不需要知道具体类型。
func New(manager *service.Manager, logger *slog.Logger, usage ...*codexusage.Collector) http.Handler {
	s := &Server{manager: manager, logger: logger}
	if len(usage) > 0 {
		s.usage = usage[0]
	}
	mux := http.NewServeMux() // ServeMux 按 URL 路径把请求分给不同处理函数。
	mux.HandleFunc("/{$}", s.index)
	if images, err := fs.Sub(imagesFS, "images"); err == nil {
		mux.Handle("/images/", http.StripPrefix("/images/", http.FileServer(http.FS(images))))
	}
	mux.HandleFunc("/healthz", s.health)
	mux.HandleFunc("/v1/events", s.events)
	mux.HandleFunc("/v1/context-usage", s.contextUsage)
	mux.HandleFunc("/v1/status", s.status)
	mux.HandleFunc("/v1/codex-usage", s.codexUsage)
	mux.HandleFunc("/v1/sessions", s.sessions)
	return logging(mux, logger)
}

func (s *Server) contextUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var update struct {
		Provider  string              `json:"provider"`
		SessionID string              `json:"session_id"`
		Usage     *model.ContextUsage `json:"context_usage"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&update); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if update.Usage != nil {
		update.Usage.UpdatedAt = time.Now()
	}
	if !s.manager.UpdateContext(update.Provider, update.SessionID, update.Usage) {
		http.Error(w, "unknown session or invalid context usage", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) codexUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.usage == nil {
		writeJSON(w, http.StatusOK, codexusage.Snapshot{})
		return
	}
	writeJSON(w, http.StatusOK, s.usage.Snapshot())
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(indexHTML)
}

// health 的接收者是 (s *Server)。指针接收者表示方法能访问并修改这份 Server，
// 调用时 Go 会自动把 s.health 转成符合 HandleFunc 的函数签名。
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": version.Version})
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var event model.AgentEvent
	// MaxBytesReader 把请求体限制在 1<<20（1 MiB）。超出后 Decode 会失败，避免超大 JSON 占满内存。
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	// Decode 的参数必须是指针，json 包才能把解析结果写回 event。
	if err := dec.Decode(&event); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	updated, err := s.manager.Apply(event)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if s.logger.Enabled(r.Context(), slog.LevelDebug) {
		payload, marshalErr := json.Marshal(event.Payload)
		if marshalErr != nil {
			payload = []byte("<unavailable>")
		}
		s.logger.Debug(fmt.Sprintf("Hook received provider=%s hook=%s session_id=%q event=%s payload=%s",
			event.Provider, event.SourceHook, event.SessionID, event.Event, payload))
	}
	writeJSON(w, http.StatusAccepted, updated)
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	writeJSON(w, 200, s.manager.Snapshot())
}

func (s *Server) sessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	writeJSON(w, 200, s.manager.Snapshot().Sessions)
}

// logging 是一个中间件：接收下一个 Handler，返回包了一层日志的新 Handler。
// HandlerFunc 让一个普通函数实现 http.Handler 接口，不必再声明一个类型。
func logging(next http.Handler, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		logger.Debug("HTTP " + r.Method + " " + r.URL.Path)
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status) // 状态码必须在写 body 之前发出；一旦写出正文，再改头就无效了。
	_ = json.NewEncoder(w).Encode(value)
}

// NormalizeProvider 去掉首尾空白并转成小写，便于比较 provider 名称。
func NormalizeProvider(value string) string { return strings.ToLower(strings.TrimSpace(value)) }
