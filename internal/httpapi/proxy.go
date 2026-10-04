package httpapi

import (
	"fmt"
	"net/http"
	"strings"

	"agentmate/internal/device"
	"agentmate/internal/proxy"
	"agentmate/internal/remote"
)

type DeviceView struct {
	device.Status
	ConnectionType string `json:"connection_type"`
	ProxyID        string `json:"proxy_id,omitempty"`
	ProxyName      string `json:"proxy_name,omitempty"`
	Active         bool   `json:"active,omitempty"`
	CanConfigure   bool   `json:"can_configure"`
	ActionPath     string `json:"action_path"`
	Key            string `json:"key"`
}

func (s *Server) runtime(w http.ResponseWriter, r *http.Request) {
	if s.proxy != nil {
		writeJSON(w, 200, s.proxy.View())
		return
	}
	proxies := []remote.ProxyStatus{}
	if s.relay != nil {
		proxies = s.relay.List()
	}
	writeJSON(w, 200, map[string]any{"mode": "daemon", "proxy_enabled": s.relay != nil, "proxies": proxies})
}
func requireLocal(w http.ResponseWriter, r *http.Request) bool {
	if !localDeviceWrite(r) {
		http.Error(w, "local same-origin request required", 403)
		return false
	}
	return true
}
func (s *Server) proxyConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		writeJSON(w, 200, s.proxy.View())
		return
	}
	if !requireLocal(w, r) {
		return
	}
	var config proxy.Config
	if err := remote.Decode(w, r, &config); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if err := s.proxy.Update(config); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	writeJSON(w, 200, s.proxy.View())
}
func (s *Server) proxySelection(w http.ResponseWriter, r *http.Request) {
	if !requireLocal(w, r) {
		return
	}
	var input struct {
		ID string `json:"id"`
	}
	if err := remote.Decode(w, r, &input); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if err := s.proxy.Select(input.ID); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	writeJSON(w, 200, s.proxy.View())
}
func (s *Server) exportAccess(w http.ResponseWriter, r *http.Request) {
	if !requireLocal(w, r) {
		return
	}
	writeJSON(w, 200, s.relay.AccessInfo())
}
func (s *Server) deviceOperation(w http.ResponseWriter, r *http.Request) {
	op, ok := s.relay.Operation(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, 200, op)
}
func (s *Server) proxyDeviceAction(w http.ResponseWriter, r *http.Request) {
	if !requireLocal(w, r) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/proxies/"), "/")
	if len(parts) != 4 || parts[1] != "devices" || len(parts[0]) != 64 || len(parts[2]) != 32 {
		http.NotFound(w, r)
		return
	}
	kind, setting, value, err := decodeOperation(w, r, parts[3])
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	op, err := s.relay.Queue(parts[0], parts[2], kind, setting, value)
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	writeJSON(w, 202, op)
}
func decodeOperation(w http.ResponseWriter, r *http.Request, action string) (string, string, int, error) {
	if action == "settings" && r.Method == "PATCH" {
		var input map[string]int
		if err := remote.Decode(w, r, &input); err != nil {
			return "", "", 0, err
		}
		if len(input) != 1 {
			return "", "", 0, fmt.Errorf("exactly one setting required")
		}
		for setting, value := range input {
			valid := setting == "rotation" && (value == 0 || value == 90 || value == 180 || value == 270) || (setting == "tft_brightness" || setting == "led_brightness") && value >= 0 && value <= 100
			if !valid {
				return "", "", 0, fmt.Errorf("invalid device setting")
			}
			return "settings", setting, value, nil
		}
	}
	if action == "show-info" && r.Method == "POST" {
		var input struct {
			Seconds *int `json:"seconds"`
		}
		if err := remote.Decode(w, r, &input); err != nil {
			return "", "", 0, err
		}
		seconds := 10
		if input.Seconds != nil {
			seconds = *input.Seconds
		}
		if seconds < 0 || seconds > 60 {
			return "", "", 0, fmt.Errorf("invalid information display duration")
		}
		return "show_info", "", seconds, nil
	}
	return "", "", 0, fmt.Errorf("unsupported device operation")
}
