package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"agentmate/internal/device"
)

type firmwareController interface {
	Upgrade(string, []byte) (*device.UpgradeOperation, error)
	CancelUpgrade(string) error
}

func (s *Server) deviceUpgrade(w http.ResponseWriter, r *http.Request, id string, cancel bool) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", 405)
		return
	}
	controller, ok := s.devices.(firmwareController)
	if !ok {
		http.Error(w, "device upgrade unavailable", 503)
		return
	}
	var operation *device.UpgradeOperation
	var err error
	if cancel {
		var input *struct{}
		if decodeDeviceJSON(w, r, &input) != nil {
			return
		}
		if input == nil {
			http.Error(w, "JSON object required", 400)
			return
		}
		err = controller.CancelUpgrade(id)
	} else {
		if strings.Split(r.Header.Get("Content-Type"), ";")[0] != "application/octet-stream" {
			http.Error(w, "application/octet-stream required", 400)
			return
		}
		image, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, device.MaxFirmwareBytes))
		if readErr != nil {
			http.Error(w, "firmware upload exceeds limit or is incomplete", 413)
			return
		}
		if _, parseErr := device.ParseFirmware(image); parseErr != nil {
			http.Error(w, parseErr.Error(), 400)
			return
		}
		s.lifecycleWrites.Lock()
		defer s.lifecycleWrites.Unlock()
		if s.maintenanceBusy() {
			http.Error(w, "maintenance in progress", 409)
			return
		}
		operation, err = controller.Upgrade(id, image)
	}
	switch {
	case errors.Is(err, device.ErrOffline):
		http.Error(w, err.Error(), 503)
	case errors.Is(err, device.ErrUnsupported):
		http.Error(w, "OTA unavailable on this connection or image; use USB for older firmware", 422)
	case errors.Is(err, device.ErrConflict):
		http.Error(w, err.Error(), 409)
	case err != nil:
		http.Error(w, err.Error(), 400)
	default:
		if operation != nil {
			writeJSON(w, 202, operation)
		} else {
			w.WriteHeader(202)
		}
	}
}
