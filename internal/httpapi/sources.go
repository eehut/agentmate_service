package httpapi

import (
	"agentmate/internal/adapter"
	"agentmate/internal/device"
	"agentmate/internal/nodeconfig"
	"agentmate/internal/remote"
	"bytes"
	"net/http"
	"os"
	"os/exec"
	"time"
)

type DeviceView struct {
	device.Status
	ConnectionType string `json:"connection_type"`
	CanConfigure   bool   `json:"can_configure"`
	CanEject       bool   `json:"can_eject"`
	CanReconnect   bool   `json:"can_reconnect"`
	CanUnpair      bool   `json:"can_unpair,omitempty"`
	ActionPath     string `json:"action_path"`
	Key            string `json:"key"`
}

func (s *Server) runtime(w http.ResponseWriter, r *http.Request) {
	clients := []remote.ClientStatus{}
	if s.relay != nil {
		clients = s.relay.List()
	}
	out := map[string]any{"clients": clients, "remote_enabled": s.relay != nil, "can_export_access": s.relay != nil && localConnection(r)}
	providers := []map[string]any{}
	home, _ := os.UserHomeDir()
	for _, a := range adapter.All() {
		_, err := exec.LookPath(a.CLIName())
		data, _ := os.ReadFile(a.ConfigPath(home))
		providers = append(providers, map[string]any{"name": a.DisplayName(), "detected": err == nil, "hooks_installed": bytes.Contains(data, []byte(" hook --provider ")) || bytes.Contains(data, []byte("-EncodedCommand "))})
	}
	var last time.Time
	if s.manager != nil {
		for _, session := range s.manager.Snapshot().Sessions {
			if session.LastEventAt.After(last) {
				last = session.LastEventAt
			}
		}
	}
	local := map[string]any{"host_label": "LOCAL", "providers": providers}
	if !last.IsZero() {
		local["last_report_at"] = last
	}
	out["local"] = local
	if s.sources != nil {
		if s.manager != nil {
			out["settings"] = s.settingsView()
		}
		v := s.sources.View()
		out["config"] = v.Config
		out["sources"] = v.Sources
		out["node_id"] = v.Config.NodeID
		out["name"] = v.Config.Name
	}
	writeJSON(w, 200, out)
}
func requireLocal(w http.ResponseWriter, r *http.Request) bool {
	if !localDeviceWrite(r) {
		http.Error(w, "local same-origin request required", 403)
		return false
	}
	return true
}
func (s *Server) sourceList(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		writeJSON(w, 200, s.sources.View())
		return
	}
	if !s.requireWrite(w, r) {
		return
	}
	s.sourceWrites.Lock()
	defer s.sourceWrites.Unlock()
	var input nodeconfig.Source
	if err := remote.Decode(w, r, &input); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if input.ID != "" {
		http.Error(w, "source ID is assigned by the node", 400)
		return
	}
	config := s.sources.View().Config
	config.Sources = append(config.Sources, input)
	if err := s.sources.Update(config); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	writeJSON(w, 201, s.sources.View())
}
func (s *Server) sourceAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireWrite(w, r) {
		return
	}
	s.sourceWrites.Lock()
	defer s.sourceWrites.Unlock()
	config := s.sources.View().Config
	idx := -1
	for i, c := range config.Sources {
		if c.ID == r.PathValue("id") {
			idx = i
			break
		}
	}
	if idx < 0 {
		http.NotFound(w, r)
		return
	}
	if r.Method == "DELETE" {
		config.Sources = append(config.Sources[:idx], config.Sources[idx+1:]...)
	} else {
		var input struct {
			Name        *string `json:"name"`
			URL         *string `json:"url"`
			Enabled     *bool   `json:"enabled"`
			Token       *string `json:"token"`
			Fingerprint *string `json:"fingerprint"`
		}
		if err := remote.Decode(w, r, &input); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		c := &config.Sources[idx]
		if input.Name != nil {
			c.Name = *input.Name
		}
		if input.URL != nil {
			c.URL = *input.URL
		}
		if input.Enabled != nil {
			c.Enabled = *input.Enabled
		}
		if input.Token != nil {
			c.Token = *input.Token
		}
		if input.Fingerprint != nil {
			c.Fingerprint = *input.Fingerprint
		}
	}
	if err := s.sources.Update(config); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	writeJSON(w, 200, s.sources.View())
}
func (s *Server) clients(w http.ResponseWriter, r *http.Request) {
	out := []remote.ClientStatus{}
	if s.relay != nil {
		out = s.relay.List()
	}
	writeJSON(w, 200, out)
}
func (s *Server) exportAccess(w http.ResponseWriter, r *http.Request) {
	allowed := localDeviceWrite(r)
	if r.Method == http.MethodGet && r.Header.Get("Origin") == "" {
		// Command-line clients omit Origin. Browser requests must still be local
		// and must not originate from another site, including another local port.
		site := r.Header.Get("Sec-Fetch-Site")
		allowed = localConnection(r) && (site == "" || site == "none" || site == "same-origin")
	}
	if !allowed {
		http.Error(w, "local same-origin request required", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, s.relay.AccessInfo())
}
