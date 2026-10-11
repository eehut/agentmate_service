package httpapi

import (
	"net/http"

	"agentmate/internal/nodeconfig"
)

type sessionSettings struct {
	SessionTimeout        string  `json:"session_timeout"`
	SessionTimeoutMinutes float64 `json:"session_timeout_minutes"`
}

func (s *Server) settingsView() sessionSettings {
	timeout := s.manager.InactivityTimeout()
	return sessionSettings{SessionTimeout: timeout.String(), SessionTimeoutMinutes: timeout.Minutes()}
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, s.settingsView())
		return
	}
	if !s.requireWrite(w, r) {
		return
	}
	var input struct {
		SessionTimeout string `json:"session_timeout"`
	}
	if err := decodeDeviceJSON(w, r, &input); err != nil {
		return
	}
	if input.SessionTimeout == "" {
		http.Error(w, "session_timeout is required", http.StatusBadRequest)
		return
	}
	timeout, err := (nodeconfig.Config{SessionTimeout: input.SessionTimeout}).InactivityTimeout()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Serialize with source writes so a settings save preserves all source changes.
	s.sourceWrites.Lock()
	defer s.sourceWrites.Unlock()
	config := s.sources.View().Config
	config.SessionTimeout = timeout.String()
	if err := s.sources.Update(config); err != nil {
		s.logger.Warn("session settings save failed", "error", err)
		http.Error(w, "could not save session settings", http.StatusInternalServerError)
		return
	}
	// Validation and persistence succeed before changing the running manager.
	if err := s.manager.SetInactivityTimeout(timeout); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, s.settingsView())
}
