package device

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Reload the host zone once a second. time.Local alone caches /etc/localtime
// for the lifetime of the daemon and misses changes made in system settings.
type hostTimezone struct {
	mu      sync.Mutex
	checked time.Time
	source  string
	data    []byte
	zone    *time.Location
}

func newHostTimezone() *hostTimezone             { return &hostTimezone{zone: time.Local} }
func (h *hostTimezone) location() *time.Location { return h.at(time.Now()) }
func (h *hostTimezone) at(now time.Time) *time.Location {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.checked.IsZero() && now.Sub(h.checked) < time.Second {
		return h.zone
	}
	h.checked = now
	source := "Local"
	var data []byte
	var err error
	if env, present := os.LookupEnv("TZ"); present {
		source = strings.TrimPrefix(env, ":")
		if source == "" {
			source = "UTC"
		}
		if filepath.IsAbs(source) {
			data, err = os.ReadFile(source)
		}
	} else {
		data, err = readSystemTimezone()
	}
	if err != nil {
		return h.zone
	}
	if source == h.source && bytes.Equal(data, h.data) {
		return h.zone
	}
	var zone *time.Location
	if len(data) > 0 {
		zone, err = time.LoadLocationFromTZData(source, data)
	} else {
		zone, err = time.LoadLocation(source)
	}
	if err != nil {
		return h.zone
	}
	h.source, h.data, h.zone = source, data, zone
	return h.zone
}

func (m *Manager) hostLocation() *time.Location {
	if m.location != nil {
		return m.location()
	}
	return time.Local
}
func utcOffsetMinutes(at time.Time, location *time.Location) int {
	_, seconds := at.In(location).Zone()
	return seconds / 60
}
