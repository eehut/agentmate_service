// Package httpapi exposes the in-memory manager and embedded Web panel.
package httpapi

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/device"
	"agentmate/internal/model"
	"agentmate/internal/peripheral"
	"agentmate/internal/remote"
	"agentmate/internal/service"
	"agentmate/internal/sources"
	"agentmate/internal/update"
	"agentmate/internal/version"
)

//go:embed index.html
var indexHTML []byte

//go:embed images
var imagesFS embed.FS

type deviceController interface {
	List() []device.Status
	Set(string, string, int) error
	ShowInfo(string, int) error
	Eject(context.Context, string) error
	Reconnect(string) error
}

// Server 保存处理请求所需的依赖。字段名小写，所以包外不能直接读写，
// 只能通过 New 和下面的方法使用。
type Server struct {
	manager         *service.Manager
	logger          *slog.Logger
	usage           interface{ Snapshot() codexusage.Snapshot }
	statusSource    interface{ Snapshot() model.Status }
	relay           *remote.Server
	sources         *sources.Manager
	devices         deviceController
	peripherals     interface{ Snapshot() peripheral.Snapshot }
	updates         updateController
	sourceWrites    sync.Mutex
	access          *PanelAccess
	restart         func()
	listen          string
	listenEditable  bool
	instanceID      string
	lifecycleWrites sync.Mutex
	restartPending  bool
}

// New 注册路由并返回 http.Handler。
// 返回接口而不是 *Server，是因为 net/http 只要求 ServeHTTP 这一个方法；
// 调用方不需要知道具体类型。
func New(manager *service.Manager, logger *slog.Logger, usage ...*codexusage.Collector) http.Handler {
	s := &Server{manager: manager, statusSource: manager, logger: logger}
	if len(usage) > 0 {
		s.usage = usage[0]
	}
	return s.routes()
}

func NewWithDevices(manager *service.Manager, logger *slog.Logger, usage *codexusage.Collector, devices *device.Manager) http.Handler {
	s := &Server{manager: manager, statusSource: manager, logger: logger, usage: usage}
	if devices != nil {
		s.devices = devices
	}
	return s.routes()
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux() // ServeMux 按 URL 路径把请求分给不同处理函数。
	mux.HandleFunc("/{$}", s.index)
	if images, err := fs.Sub(imagesFS, "images"); err == nil {
		mux.Handle("/images/", http.StripPrefix("/images/", http.FileServer(http.FS(images))))
	}
	mux.HandleFunc("/healthz", s.health)
	mux.HandleFunc("GET /v1/update", s.updateStatus)
	mux.HandleFunc("POST /v1/update/policy", s.updatePolicy)
	mux.HandleFunc("POST /v1/update/check", s.updateAction)
	mux.HandleFunc("POST /v1/update/upgrade", s.updateAction)
	if s.manager != nil {
		mux.HandleFunc("/v1/events", s.panelHook(s.events))
		mux.HandleFunc("/v1/context-usage", s.panelHook(s.contextUsage))
	}
	mux.HandleFunc("GET /v1/runtime", s.runtime)
	if s.sources != nil {
		if s.manager != nil {
			mux.HandleFunc("GET /v1/settings", s.settings)
			mux.HandleFunc("PATCH /v1/settings", s.settings)
		}
		mux.HandleFunc("GET /v1/sources", s.sourceList)
		mux.HandleFunc("POST /v1/sources", s.sourceList)
		mux.HandleFunc("PATCH /v1/sources/{id}", s.sourceAction)
		mux.HandleFunc("DELETE /v1/sources/{id}", s.sourceAction)
	}
	mux.HandleFunc("GET /v1/clients", s.clients)
	if s.relay != nil {
		mux.HandleFunc("GET /v1/access/export", s.exportAccess)
		mux.HandleFunc("POST /v1/access/export", s.exportAccess)
	}
	mux.HandleFunc("/v1/status", s.status)
	mux.HandleFunc("/v1/codex-usage", s.codexUsage)
	mux.HandleFunc("GET /v1/sessions", s.sessions)
	mux.HandleFunc("DELETE /v1/sessions", s.deleteEndedSession)
	mux.HandleFunc("POST /v1/sessions/clear-ended", s.clearEndedSessions)
	mux.HandleFunc("/v1/devices", s.deviceList)
	mux.HandleFunc("/v1/devices/", s.deviceAction)
	mux.HandleFunc("GET /v1/serial-ports", s.serialPorts)
	mux.HandleFunc("PATCH /v1/serial-ports", s.serialPorts)
	mux.HandleFunc("GET /v1/bluetooth", s.bluetooth)
	mux.HandleFunc("PATCH /v1/bluetooth", s.bluetooth)
	mux.HandleFunc("POST /v1/bluetooth/scan", s.bluetoothScan)
	mux.HandleFunc("POST /v1/bluetooth/pair/start", s.bluetoothPairStart)
	mux.HandleFunc("POST /v1/bluetooth/pair/confirm", s.bluetoothPairConfirm)
	mux.HandleFunc("POST /v1/bluetooth/pair/cancel", s.bluetoothPairCancel)
	mux.HandleFunc("GET /v1/peripherals", s.peripheralList)
	mux.HandleFunc("PATCH /v1/peripherals/display", s.peripheralDisplay)
	if s.access != nil {
		mux.HandleFunc("GET /v1/auth", s.authStatus)
		mux.HandleFunc("POST /v1/auth/{action}", s.authAction)
		mux.HandleFunc("GET /v1/web-access", s.webAccess)
		mux.HandleFunc("PATCH /v1/web-access", s.webAccess)
		mux.HandleFunc("POST /v1/restart", s.restartService)
		return logging(s.protectPanel(mux), s.logger)
	}
	return logging(mux, s.logger)
}

func (s *Server) deviceList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	items := []DeviceView{}
	if s.devices != nil {
		localReq := localConnection(r)
		for _, d := range s.devices.List() {
			canEject := (d.Port != "" || d.Transport == string(device.TransportBLE)) && d.State != "released" && d.State != "offline" && d.State != "upgrading"
			items = append(items, DeviceView{
				Status:         d,
				ConnectionType: "local",
				CanConfigure:   d.State == "online",
				CanEject:       canEject,
				CanReconnect:   d.State == "released",
				CanUnpair:      d.Paired && localReq && d.State != "upgrading" && (d.Upgrade == nil || !d.Upgrade.Pending),
				ActionPath:     "/v1/devices/" + d.DeviceID,
				Key:            d.DeviceID,
			})
		}
	}
	writeJSON(w, 200, items)
}

func localConnection(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	requestHost := (&url.URL{Host: r.Host}).Hostname()
	if parsed := net.ParseIP(requestHost); parsed == nil || !parsed.IsLoopback() {
		if requestHost != "localhost" {
			return false
		}
	}
	return true
}

func localDeviceWrite(r *http.Request) bool {
	if !localConnection(r) {
		return false
	}
	origin, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || origin.Scheme != "http" || !strings.EqualFold(origin.Host, r.Host) {
		return false
	}
	return true
}
func (s *Server) deviceAction(w http.ResponseWriter, r *http.Request) {
	if s.devices == nil {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/devices/"), "/")
	if len(parts) < 2 || len(parts) > 3 || len(parts[0]) != 32 {
		http.NotFound(w, r)
		return
	}
	id := parts[0]
	if len(parts) == 2 && parts[1] == "update" && r.Method == http.MethodGet {
		s.deviceFirmwareUpdate(w, r, id, "")
		return
	}
	if !s.requireWrite(w, r) {
		return
	}
	var err error
	switch {
	case len(parts) == 2 && parts[1] == "update":
		s.deviceFirmwareUpdate(w, r, id, "")
		return
	case len(parts) == 3 && parts[1] == "update" && (parts[2] == "check" || parts[2] == "upgrade"):
		s.deviceFirmwareUpdate(w, r, id, parts[2])
		return
	case len(parts) == 2 && parts[1] == "dismiss-verification" && r.Method == http.MethodPost:
		controller, ok := s.devices.(interface{ DismissVerification(string) error })
		if !ok || controller.DismissVerification(id) != nil {
			http.Error(w, "no outstanding verification", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	case len(parts) == 2 && (parts[1] == "upgrade" || parts[1] == "cancel-upgrade"):
		s.deviceUpgrade(w, r, id, parts[1] == "cancel-upgrade")
		return
	case len(parts) == 2 && ((parts[1] == "pair" && r.Method == http.MethodDelete) || parts[1] == "unpair"):
		s.deviceUnpair(w, r, id)
		return
	case len(parts) == 2 && (parts[1] == "eject" || parts[1] == "reconnect"):
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var input struct{}
		if decodeDeviceJSON(w, r, &input) != nil {
			return
		}
		code := http.StatusAccepted
		if parts[1] == "eject" {
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			err = s.devices.Eject(ctx, id)
			code = http.StatusOK
		} else {
			err = s.devices.Reconnect(id)
		}
		switch {
		case errors.Is(err, device.ErrNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, device.ErrOffline):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, device.ErrConflict):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			http.Error(w, "serial release is still in progress", http.StatusGatewayTimeout)
		case err != nil:
			s.logger.Warn("device connection action failed", "device_id", id, "action", parts[1], "error", err)
			http.Error(w, "could not release serial port", http.StatusInternalServerError)
		default:
			w.WriteHeader(code)
		}
		return
	case len(parts) == 2 && parts[1] == "settings" && r.Method == http.MethodPatch:
		var input map[string]json.RawMessage
		if decodeDeviceJSON(w, r, &input) != nil {
			return
		}
		if len(input) != 1 {
			http.Error(w, "exactly one setting required", 400)
			return
		}
		for setting, raw := range input {
			if setting == "clock_rgb" {
				var channels map[string]*int
				if json.Unmarshal(raw, &channels) != nil || len(channels) != 3 || channels["r"] == nil || channels["g"] == nil || channels["b"] == nil {
					http.Error(w, "clock RGB requires integer r, g and b channels", 400)
					return
				}
				rgb := device.ClockRGB{R: *channels["r"], G: *channels["g"], B: *channels["b"]}
				if !rgb.Valid() {
					http.Error(w, "clock RGB channels must be between 0 and 255", 400)
					return
				}
				controller, ok := s.devices.(interface {
					SetClockRGB(string, device.ClockRGB) error
				})
				if !ok {
					http.Error(w, "clock RGB unavailable", 422)
					return
				}
				err = controller.SetClockRGB(id, rgb)
				continue
			}
			if setting == "clock_theme" {
				var theme string
				if json.Unmarshal(raw, &theme) != nil || !device.ValidClockTheme(theme) {
					http.Error(w, "invalid clock theme", 400)
					return
				}
				controller, ok := s.devices.(interface{ SetClockTheme(string, string) error })
				if !ok {
					http.Error(w, "clock theme unavailable", 422)
					return
				}
				err = controller.SetClockTheme(id, theme)
				continue
			}
			var value int
			if string(raw) == "null" || json.Unmarshal(raw, &value) != nil {
				http.Error(w, "integer setting required", 400)
				return
			}
			if setting != "tft_brightness" && setting != "led_brightness" && setting != "rotation" {
				http.Error(w, "unknown setting", 400)
				return
			}
			if setting == "rotation" {
				if value != 0 && value != 90 && value != 180 && value != 270 {
					http.Error(w, "invalid rotation", 400)
					return
				}
			} else if value < 0 || value > 100 {
				http.Error(w, "brightness must be between 0 and 100 percent", 400)
				return
			}
			s.logger.Info("device setting update requested", "device_id", id, "setting", setting, "value", value)
			err = s.devices.Set(id, setting, value)
		}
	case len(parts) == 2 && parts[1] == "show-info" && r.Method == http.MethodPost:
		var input struct {
			Seconds *int `json:"seconds"`
		}
		if decodeDeviceJSON(w, r, &input) != nil {
			return
		}
		seconds := 10
		if input.Seconds != nil {
			seconds = *input.Seconds
		}
		if seconds < 0 || seconds > 60 {
			http.Error(w, "seconds must be between 0 and 60", 400)
			return
		}
		s.logger.Info("device information display requested", "device_id", id, "seconds", seconds)
		err = s.devices.ShowInfo(id, seconds)
	default:
		http.NotFound(w, r)
		return
	}
	if errors.Is(err, device.ErrUnsupported) {
		http.Error(w, err.Error(), 422)
		return
	}
	if errors.Is(err, device.ErrOffline) {
		http.Error(w, err.Error(), 503)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
func decodeDeviceJSON(w http.ResponseWriter, r *http.Request, v any) error {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "application/json required", 400)
		return errors.New("content type")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		http.Error(w, "invalid JSON", 400)
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		http.Error(w, "exactly one JSON value required", 400)
		return errors.New("trailing JSON value")
	}
	return nil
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
	if s.sources != nil {
		writeJSON(w, 200, struct {
			codexusage.Snapshot
			Sources []sources.UsageSnapshot `json:"sources"`
		}{s.usage.Snapshot(), s.sources.UsageSources()})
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
		s.logger.Debug("hook received",
			"provider", event.Provider,
			"hook", event.SourceHook,
			"session_id", event.SessionID,
			"event", event.Event,
			"payload", string(payload),
		)
	}
	writeJSON(w, http.StatusAccepted, updated)
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	writeJSON(w, 200, s.statusSource.Snapshot())
}

func (s *Server) sessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	writeJSON(w, 200, s.statusSource.Snapshot().Sessions)
}

// logging 是一个中间件：接收下一个 Handler，返回包了一层日志的新 Handler。
// HandlerFunc 让一个普通函数实现 http.Handler 接口，不必再声明一个类型。
func logging(next http.Handler, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		logger.Debug("HTTP request", "method", r.Method, "path", r.URL.Path)
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status) // 状态码必须在写 body 之前发出；一旦写出正文，再改头就无效了。
	_ = json.NewEncoder(w).Encode(value)
}

// NormalizeProvider 去掉首尾空白并转成小写，便于比较 provider 名称。
func NormalizeProvider(value string) string { return strings.ToLower(strings.TrimSpace(value)) }

// NewDaemon attaches the remote proxy registry without changing hook transport.
func NewDaemon(manager *service.Manager, logger *slog.Logger, usage *codexusage.Collector, devices *device.Manager, relay *remote.Server) http.Handler {
	s := &Server{manager: manager, statusSource: manager, logger: logger, usage: usage, relay: relay}
	if devices != nil {
		s.devices = devices
	}
	return s.routes()
}
func NewUnified(local *service.Manager, manager *sources.Manager, logger *slog.Logger, devices *device.Manager, relay *remote.Server, updates ...updateController) http.Handler {
	s := &Server{manager: local, statusSource: manager, sources: manager, logger: logger, usage: manager.Usage(), relay: relay}
	if len(updates) > 0 {
		s.updates = updates[0]
	}
	if devices != nil {
		s.devices = devices
	}
	return s.routes()
}

// NewPanel secures browser APIs; hooks use the separate private handler.
func NewPanel(local *service.Manager, manager *sources.Manager, logger *slog.Logger, devices *device.Manager, relay *remote.Server, access *PanelAccess, restart func(), listen string, listenEditable bool, updates ...updateController) http.Handler {
	return NewPanelWithPeripherals(nil, local, manager, logger, devices, nil, relay, access, restart, listen, listenEditable, updates...)
}

// NewPanelWithPeripherals adds local, read-only keyboard/mouse battery snapshots.
func NewPanelWithPeripherals(ctx context.Context, local *service.Manager, manager *sources.Manager, logger *slog.Logger, devices *device.Manager, peripherals *peripheral.Collector, relay *remote.Server, access *PanelAccess, restart func(), listen string, listenEditable bool, updates ...updateController) http.Handler {
	if access == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "panel authentication unavailable", 503) })
	}
	s := &Server{manager: local, statusSource: manager, sources: manager, logger: logger, usage: manager.Usage(), relay: relay, access: access, restart: restart, listen: listen, listenEditable: listenEditable, instanceID: remote.RandomID()}
	if devices != nil {
		s.devices = devices
	}
	if peripherals != nil {
		s.peripherals = peripherals
	}
	if len(updates) > 0 {
		s.updates = updates[0]
	}
	if u, ok := s.updates.(*update.Manager); ok && ctx != nil {
		go s.automaticUpdates(ctx, u, devices)
	}
	return s.routes()
}

// LocalHooks exposes only ingestion on the platform-specific private transport.
func LocalHooks(manager *service.Manager, logger *slog.Logger) http.Handler {
	s := &Server{manager: manager, logger: logger}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/events", s.events)
	mux.HandleFunc("/v1/context-usage", s.contextUsage)
	return mux
}
