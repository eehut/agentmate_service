package httpapi

import (
	"net"
	"net/http"

	"agentmate/internal/nodeconfig"
)

type webAccessView struct {
	ExternalAccess  bool   `json:"external_access"`
	Listen          string `json:"listen"`
	ActiveListen    string `json:"active_listen"`
	RestartRequired bool   `json:"restart_required"`
	CanConfigure    bool   `json:"can_configure"`
	CanRestart      bool   `json:"can_restart"`
	InstanceID      string `json:"instance_id"`
}

func (s *Server) webAccessView() webAccessView {
	listen := s.sources.View().Config.Listen
	return webAccessView{ExternalAccess: nodeconfig.ExternalAccess(listen), Listen: listen, ActiveListen: s.listen, RestartRequired: s.listenEditable && listen != s.listen, CanConfigure: s.listenEditable, CanRestart: s.restart != nil, InstanceID: s.instanceID}
}

func (s *Server) webAccess(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, 200, s.webAccessView())
		return
	}
	if !s.requireWrite(w, r) {
		return
	}
	if !s.listenEditable {
		http.Error(w, "listen address is overridden by the command line", 409)
		return
	}
	var input *struct {
		ExternalAccess *bool `json:"external_access"`
	}
	if err := decodeDeviceJSON(w, r, &input); err != nil {
		return
	}
	if input == nil || input.ExternalAccess == nil {
		http.Error(w, "external_access is required", 400)
		return
	}
	if *input.ExternalAccess && !s.access.HasPassword() {
		http.Error(w, "set a password before enabling external access", 409)
		return
	}
	s.sourceWrites.Lock()
	defer s.sourceWrites.Unlock()
	config := s.sources.View().Config
	_, port, err := net.SplitHostPort(config.Listen)
	if err != nil {
		http.Error(w, "invalid configured listen address", 500)
		return
	}
	host := "127.0.0.1"
	if *input.ExternalAccess {
		host = "0.0.0.0"
	}
	config.Listen = net.JoinHostPort(host, port)
	if err := s.sources.Update(config); err != nil {
		s.logger.Warn("web access settings save failed", "error", err)
		http.Error(w, "could not save web access settings", 500)
		return
	}
	s.logger.Info("web access settings saved", "external_access", *input.ExternalAccess)
	writeJSON(w, 200, s.webAccessView())
}

func (s *Server) restartService(w http.ResponseWriter, r *http.Request) {
	if !s.requireWrite(w, r) {
		return
	}
	s.lifecycleWrites.Lock()
	defer s.lifecycleWrites.Unlock()
	if s.restartPending {
		http.Error(w, "service restart in progress", 409)
		return
	}
	var input *struct{}
	if err := decodeDeviceJSON(w, r, &input); err != nil {
		return
	}
	if input == nil {
		http.Error(w, "JSON object required", 400)
		return
	}
	if s.restart == nil {
		http.Error(w, "service restart unavailable", 503)
		return
	}
	if s.maintenanceBusy() {
		http.Error(w, "maintenance in progress", 409)
		return
	}
	if s.updates != nil {
		view := s.updates.Snapshot()
		if view.Operation != nil {
			switch view.Operation.Phase {
			case "downloading", "verifying", "installing", "restarting", "recovering":
				http.Error(w, "service update in progress", 409)
				return
			}
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "restarting", "instance_id": s.instanceID})
	if err := http.NewResponseController(w).Flush(); err != nil {
		s.logger.Warn("restart response flush failed", "error", err)
		return
	}
	s.restartPending = true
	s.logger.Info("service restart requested")
	s.restart()
}
