package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"agentmate/internal/device"
)

type serialPortController interface {
	Ports() device.PortSnapshot
	SetPorts(context.Context, []string) error
}

type serialPortsView struct {
	device.PortSnapshot
	Enabled      bool `json:"enabled"`
	Configurable bool `json:"configurable"`
}

func (s *Server) serialPorts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	controller, enabled := s.devices.(serialPortController)
	view := serialPortsView{PortSnapshot: device.PortSnapshot{Ports: []device.SerialPort{}, SelectedPorts: []string{}}, Enabled: enabled, Configurable: enabled && s.sources != nil}
	if r.Method == http.MethodGet {
		if enabled {
			view.PortSnapshot = controller.Ports()
		}
		writeJSON(w, http.StatusOK, view)
		return
	}
	if !s.requireWrite(w, r) {
		return
	}
	if !view.Configurable {
		http.Error(w, "serial port selection unavailable", http.StatusServiceUnavailable)
		return
	}
	var input struct {
		SelectedPorts *[]string `json:"selected_ports"`
	}
	if decodeDeviceJSON(w, r, &input) != nil {
		return
	}
	if input.SelectedPorts == nil || len(*input.SelectedPorts) > 128 {
		http.Error(w, "selected_ports must be an array of at most 128 serial port names", http.StatusBadRequest)
		return
	}
	// Serialize with all other node configuration writes. Preserve unrelated
	// settings and source credentials using the existing backed-up secure store.
	s.sourceWrites.Lock()
	defer s.sourceWrites.Unlock()
	snapshot := controller.Ports()
	selected := []string{}
	for _, name := range *input.SelectedPorts {
		var known *device.SerialPort
		for i := range snapshot.Ports {
			p := &snapshot.Ports[i]
			if p.Name == name || strings.HasPrefix(strings.ToUpper(name), "COM") && strings.EqualFold(p.Name, name) {
				known = p
				break
			}
		}
		if known == nil || (!known.Present && !known.Selected) {
			http.Error(w, "select a listed serial port", http.StatusBadRequest)
			return
		}
		for _, previous := range selected {
			if previous == known.Name {
				http.Error(w, "duplicate serial port selection", http.StatusBadRequest)
				return
			}
		}
		selected = append(selected, known.Name)
	}
	config := s.sources.View().Config
	config.DevicePorts = selected
	if err := s.sources.Update(config); err != nil {
		s.logger.Warn("serial port selection save failed", "error", err)
		http.Error(w, "could not save serial port selection", http.StatusInternalServerError)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := controller.SetPorts(ctx, selected); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			http.Error(w, "selection saved; serial release is still in progress", http.StatusGatewayTimeout)
		} else {
			s.logger.Warn("deselected serial release failed", "error", err)
			http.Error(w, "selection saved; could not close deselected serial port", http.StatusInternalServerError)
		}
		return
	}
	view.PortSnapshot = controller.Ports()
	writeJSON(w, http.StatusOK, view)
}
