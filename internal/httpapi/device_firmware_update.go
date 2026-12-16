package httpapi

import (
	"context"
	"errors"
	"net/http"

	"agentmate/internal/device"
)

type firmwareUpdateController interface {
	FirmwareUpdate(string) (device.FirmwareUpdateView, error)
	CheckFirmware(context.Context, string) (device.FirmwareUpdateView, error)
	UpgradeLatest(string, string) (*device.UpgradeOperation, error)
}

func (s *Server) deviceFirmwareUpdate(w http.ResponseWriter, r *http.Request, id, action string) {
	w.Header().Set("Cache-Control", "no-store")
	method := http.MethodPost
	if action == "" {
		method = http.MethodGet
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		http.Error(w, "method not allowed", 405)
		return
	}
	controller, ok := s.devices.(firmwareUpdateController)
	if !ok {
		http.Error(w, "online firmware updates unavailable", 503)
		return
	}
	if action == "" {
		view, err := controller.FirmwareUpdate(id)
		if err != nil {
			writeFirmwareError(w, err)
			return
		}
		writeJSON(w, 200, view)
		return
	}
	var input *struct {
		TargetVersion string `json:"target_version"`
	}
	// Check accepts only an empty object; upgrade requires the previously checked version.
	if action == "check" {
		var empty *struct{}
		if decodeDeviceJSON(w, r, &empty) != nil {
			return
		}
		if empty == nil {
			http.Error(w, "JSON object required", 400)
			return
		}
		view, err := controller.CheckFirmware(r.Context(), id)
		if err != nil {
			code := firmwareErrorCode(err)
			if code == 502 {
				writeJSON(w, code, view)
			} else {
				http.Error(w, err.Error(), code)
			}
			return
		}
		writeJSON(w, 200, view)
		return
	}
	if decodeDeviceJSON(w, r, &input) != nil {
		return
	}
	if input == nil || input.TargetVersion == "" {
		http.Error(w, "target_version is required", 400)
		return
	}
	s.lifecycleWrites.Lock()
	defer s.lifecycleWrites.Unlock()
	if s.maintenanceBusy() {
		http.Error(w, "maintenance in progress", 409)
		return
	}
	op, err := controller.UpgradeLatest(id, input.TargetVersion)
	if err != nil {
		writeFirmwareError(w, err)
		return
	}
	writeJSON(w, 202, op)
}

func firmwareErrorCode(err error) int {
	switch {
	case errors.Is(err, device.ErrNotFound):
		return 404
	case errors.Is(err, device.ErrOffline):
		return 503
	case errors.Is(err, device.ErrConflict):
		return 409
	case errors.Is(err, device.ErrUnsupported):
		return 422
	default:
		return 502
	}
}
func writeFirmwareError(w http.ResponseWriter, err error) {
	http.Error(w, err.Error(), firmwareErrorCode(err))
}
