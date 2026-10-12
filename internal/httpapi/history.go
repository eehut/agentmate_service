package httpapi

import (
	"errors"
	"net/http"

	"agentmate/internal/model"
	"agentmate/internal/service"
)

type sessionHistory interface {
	DeleteEnded(model.SessionRef) error
	ClearEnded(string, string) int
}

func (s *Server) history() sessionHistory {
	if s.sources != nil {
		return s.sources
	}
	if s.manager != nil {
		return s.manager
	}
	return nil
}

func (s *Server) deleteEndedSession(w http.ResponseWriter, r *http.Request) {
	if !s.requireWrite(w, r) {
		return
	}
	var input *model.SessionRef
	if decodeDeviceJSON(w, r, &input) != nil {
		return
	}
	if input == nil || input.Provider == "" || input.SessionID == "" {
		http.Error(w, "provider and session_id required", http.StatusBadRequest)
		return
	}
	history := s.history()
	if history == nil {
		http.Error(w, "session history unavailable", http.StatusServiceUnavailable)
		return
	}
	switch err := history.DeleteEnded(*input); {
	case errors.Is(err, service.ErrSessionNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, service.ErrSessionNotEnded):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		http.Error(w, "could not delete ended session", http.StatusInternalServerError)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) clearEndedSessions(w http.ResponseWriter, r *http.Request) {
	if !s.requireWrite(w, r) {
		return
	}
	var input *struct {
		SourceID    string `json:"source_id"`
		SourceEpoch string `json:"source_epoch,omitempty"`
	}
	if decodeDeviceJSON(w, r, &input) != nil {
		return
	}
	if input == nil || input.SourceID == "" && input.SourceEpoch != "" {
		http.Error(w, "session history scope required", http.StatusBadRequest)
		return
	}
	history := s.history()
	if history == nil {
		http.Error(w, "session history unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"deleted": history.ClearEnded(input.SourceID, input.SourceEpoch)})
}
