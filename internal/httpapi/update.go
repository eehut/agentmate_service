package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"agentmate/internal/update"
)

type updateController interface {
	Snapshot() update.View
	Check(context.Context) (update.View, error)
	Start(context.Context, string) (update.Operation, func(), error)
}

func (s *Server) updateStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !localConnection(r) {
		http.Error(w, "local request required", 403)
		return
	}
	if s.updates == nil {
		http.Error(w, "service updates unavailable", 503)
		return
	}
	writeJSON(w, 200, s.updates.Snapshot())
}

func (s *Server) updateAction(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !requireLocal(w, r) {
		return
	}
	s.lifecycleWrites.Lock()
	defer s.lifecycleWrites.Unlock()
	if s.restartPending {
		http.Error(w, "service restart in progress", 409)
		return
	}
	if s.updates == nil {
		http.Error(w, "service updates unavailable", 503)
		return
	}
	// The panel's default write deadline is shorter than a slow release
	// check followed by a Windows task query. Only extend these two POSTs.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(update.ActionWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.logger.Debug("update response deadline unavailable", "error", err)
	}
	if r.URL.Path == "/v1/update/check" {
		var input *struct{}
		if err := decodeDeviceJSON(w, r, &input); err != nil {
			return
		}
		if input == nil {
			http.Error(w, "JSON object required", 400)
			return
		}
		v, err := s.updates.Check(r.Context())
		if err != nil {
			code := 502
			if v.CheckError == "" {
				v.CheckError = err.Error()
			}
			if errors.Is(err, update.ErrConflict) {
				code = 409
			}
			writeJSON(w, code, v)
			return
		}
		writeJSON(w, 200, v)
		return
	}
	var input *struct {
		TargetVersion string `json:"target_version"`
	}
	if err := decodeDeviceJSON(w, r, &input); err != nil {
		return
	}
	if input == nil {
		http.Error(w, "JSON object required", 400)
		return
	}
	if input.TargetVersion == "" {
		http.Error(w, "target_version is required", 400)
		return
	}
	if s.maintenanceBusy() {
		http.Error(w, "maintenance in progress", 409)
		return
	}
	op, activate, err := s.updates.Start(r.Context(), input.TargetVersion)
	if err != nil {
		code := 502
		if errors.Is(err, update.ErrConflict) {
			code = 409
		}
		if errors.Is(err, update.ErrUnsupported) {
			code = 422
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusAccepted, op)
	if err = http.NewResponseController(w).Flush(); err != nil {
		s.logger.Warn("update response flush failed", "error", err)
		return
	}
	activate()
}
