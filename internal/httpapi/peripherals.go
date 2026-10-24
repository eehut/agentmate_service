package httpapi

import (
	"net/http"

	"agentmate/internal/peripheral"
)

func (s *Server) peripheralList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.peripherals == nil {
		writeJSON(w, http.StatusOK, peripheral.Snapshot{Devices: []peripheral.Device{}, Interval: int(peripheral.PollInterval.Seconds()), Error: "本节点未启用蓝牙外设采集"})
		return
	}
	writeJSON(w, http.StatusOK, s.peripherals.Snapshot())
}
