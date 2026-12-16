package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"agentmate/internal/device"
)

type bluetoothController interface {
	Bluetooth() device.BluetoothSnapshot
	SetBluetoothEnabled(ctx context.Context, enabled bool) error
	SetBluetoothScan(active bool, duration time.Duration) error
	StartBLEPairing(ctx context.Context, bleIdentifier string) (*device.PairingSessionView, error)
	ConfirmBLEPairing(ctx context.Context, bleIdentifier, code string) (string, error)
	CancelBLEPairing()
	Unpair(ctx context.Context, deviceID string) error
}

type bluetoothView struct {
	device.BluetoothSnapshot
	Configurable bool `json:"configurable"`
	CanPair      bool `json:"can_pair"`
}

func (s *Server) currentBluetoothView(r *http.Request, controller bluetoothController, ok bool) bluetoothView {
	view := bluetoothView{
		BluetoothSnapshot: device.BluetoothSnapshot{
			AdapterState: "unsupported",
			Devices:      []device.BluetoothCandidate{},
		},
		Configurable: ok && s.sources != nil,
		CanPair:      ok && localConnection(r),
	}
	if ok {
		view.BluetoothSnapshot = controller.Bluetooth()
	}
	return view
}

func (s *Server) bluetooth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	controller, ok := s.devices.(bluetoothController)
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, s.currentBluetoothView(r, controller, ok))
		return
	}
	if !s.requireWrite(w, r) {
		return
	}
	if !ok || s.sources == nil {
		http.Error(w, "Bluetooth configuration unavailable", http.StatusServiceUnavailable)
		return
	}
	var input struct {
		Enabled *bool `json:"enabled"`
	}
	if decodeDeviceJSON(w, r, &input) != nil {
		return
	}
	if input.Enabled == nil {
		http.Error(w, "enabled boolean is required", http.StatusBadRequest)
		return
	}
	s.sourceWrites.Lock()
	defer s.sourceWrites.Unlock()
	config := s.sources.View().Config
	enabled := *input.Enabled
	oldEnabled := config.BluetoothEnabled
	config.BluetoothEnabled = &enabled
	if err := s.sources.Update(config); err != nil {
		s.logger.Warn("Bluetooth setting save failed", "error", err)
		http.Error(w, "could not save Bluetooth setting", http.StatusInternalServerError)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := controller.SetBluetoothEnabled(ctx, enabled); err != nil {
		if errors.Is(err, device.ErrConflict) {
			config.BluetoothEnabled = oldEnabled
			if err := s.sources.Update(config); err != nil {
				http.Error(w, "could not restore Bluetooth setting", http.StatusInternalServerError)
				return
			}
			http.Error(w, "Bluetooth firmware update in progress", http.StatusConflict)
			return
		}
		http.Error(w, "setting saved; Bluetooth shutdown still in progress", http.StatusGatewayTimeout)
		return
	}
	writeJSON(w, http.StatusOK, s.currentBluetoothView(r, controller, ok))
}

func (s *Server) bluetoothScan(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.requireWrite(w, r) {
		return
	}
	controller, ok := s.devices.(bluetoothController)
	if !ok {
		http.Error(w, "Bluetooth unavailable", http.StatusServiceUnavailable)
		return
	}
	var input struct {
		Active *bool `json:"active"`
	}
	if decodeDeviceJSON(w, r, &input) != nil {
		return
	}
	active := true
	if input.Active != nil {
		active = *input.Active
	}
	if err := controller.SetBluetoothScan(active, 30*time.Second); err != nil {
		switch {
		case errors.Is(err, device.ErrUnsupported):
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		case errors.Is(err, device.ErrBLEDisabled):
			http.Error(w, err.Error(), http.StatusConflict)
		default:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	writeJSON(w, http.StatusOK, s.currentBluetoothView(r, controller, ok))
}

func (s *Server) bluetoothPairStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.requireWrite(w, r) || !requireLocal(w, r) {
		return
	}
	s.lifecycleWrites.Lock()
	defer s.lifecycleWrites.Unlock()
	if s.maintenanceBusy() {
		http.Error(w, "maintenance in progress", 409)
		return
	}
	controller, ok := s.devices.(bluetoothController)
	if !ok {
		http.Error(w, "Bluetooth pairing unavailable", http.StatusServiceUnavailable)
		return
	}
	var input struct {
		BLEIdentifier string `json:"ble_identifier"`
	}
	if decodeDeviceJSON(w, r, &input) != nil {
		return
	}
	bleID := strings.TrimSpace(input.BLEIdentifier)
	if bleID == "" || len(bleID) > 128 {
		http.Error(w, "ble_identifier is required", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	session, err := controller.StartBLEPairing(ctx, bleID)
	if err != nil {
		switch {
		case errors.Is(err, device.ErrUnsupported):
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		case errors.Is(err, device.ErrBLEDisabled), errors.Is(err, device.ErrPairLocked), errors.Is(err, device.ErrConflict):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			http.Error(w, "Bluetooth connection timed out", http.StatusGatewayTimeout)
		default:
			http.Error(w, err.Error(), http.StatusBadGateway)
		}
		return
	}
	writeJSON(w, http.StatusOK, session)
}

func (s *Server) bluetoothPairConfirm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.requireWrite(w, r) || !requireLocal(w, r) {
		return
	}
	controller, ok := s.devices.(bluetoothController)
	if !ok {
		http.Error(w, "Bluetooth pairing unavailable", http.StatusServiceUnavailable)
		return
	}
	var input struct {
		BLEIdentifier string `json:"ble_identifier"`
		Code          string `json:"code"`
	}
	if decodeDeviceJSON(w, r, &input) != nil {
		return
	}
	code := strings.TrimSpace(input.Code)
	if !device.ValidPinCode(code) {
		http.Error(w, "code must be an exact 6-digit verification number", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	deviceID, err := controller.ConfirmBLEPairing(ctx, strings.TrimSpace(input.BLEIdentifier), code)
	if err != nil {
		var mismatch device.PairMismatchError
		switch {
		case errors.As(err, &mismatch):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":              mismatch.Error(),
				"attempts_remaining": mismatch.AttemptsRemaining,
			})
		case errors.Is(err, device.ErrPairLocked), errors.Is(err, device.ErrPairExpired):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, device.ErrAuthFailed):
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		default:
			http.Error(w, err.Error(), http.StatusBadGateway)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"device_id": deviceID})
}

func (s *Server) bluetoothPairCancel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.requireWrite(w, r) || !requireLocal(w, r) {
		return
	}
	if controller, ok := s.devices.(bluetoothController); ok {
		controller.CancelBLEPairing()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deviceUnpair(w http.ResponseWriter, r *http.Request, id string) {
	if !requireLocal(w, r) {
		return
	}
	controller, ok := s.devices.(bluetoothController)
	if !ok {
		http.Error(w, "Bluetooth pairing unavailable", http.StatusUnprocessableEntity)
		return
	}
	if r.Method == http.MethodPost {
		var input struct{}
		if decodeDeviceJSON(w, r, &input) != nil {
			return
		}
	} else if r.Method != http.MethodDelete {
		w.Header().Set("Allow", "DELETE, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	err := controller.Unpair(ctx, id)
	switch {
	case errors.Is(err, device.ErrNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, device.ErrConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		http.Error(w, "Bluetooth disconnect still in progress", http.StatusGatewayTimeout)
	case err != nil:
		http.Error(w, "could not remove Bluetooth pairing", http.StatusInternalServerError)
	default:
		w.WriteHeader(http.StatusOK)
	}
}
