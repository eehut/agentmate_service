package httpapi

import (
	"errors"
	"net/http"

	"agentmate/internal/peripheral"
)

func (s *Server) peripheralList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.peripherals == nil {
		writeJSON(w, http.StatusOK, peripheral.Snapshot{SelectedIDs: []string{}, Devices: []peripheral.Device{}, Interval: int(peripheral.PollInterval.Seconds()), Error: "本节点未启用蓝牙外设采集"})
		return
	}
	writeJSON(w, http.StatusOK, s.peripherals.Snapshot())
}

func (s *Server) peripheralDisplay(w http.ResponseWriter, r *http.Request) {
	if !s.requireWrite(w, r) {
		return
	}
	var input struct {
		SelectedIDs *[]string `json:"selected_ids"`
	}
	if decodeDeviceJSON(w, r, &input) != nil {
		return
	}
	if input.SelectedIDs == nil {
		http.Error(w, "selected_ids is required", 400)
		return
	}
	setter, ok := s.peripherals.(interface{ SetDisplay([]string) error })
	if !ok {
		http.Error(w, "peripheral display unavailable", 503)
		return
	}
	if err := setter.SetDisplay(*input.SelectedIDs); err != nil {
		code := 500
		if errors.Is(err, peripheral.ErrDisplaySelection) {
			code = 400
		}
		http.Error(w, err.Error(), code)
		return
	}
	s.peripheralList(w, r)
}
