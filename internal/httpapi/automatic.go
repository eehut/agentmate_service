package httpapi

import (
	"context"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"time"

	"agentmate/internal/device"
	"agentmate/internal/model"
	"agentmate/internal/update"
)

// All lifecycle starts serialize under lifecycleWrites. Background operations
// remain visible through the service journal and device manager after admission.
func (s *Server) maintenanceBusy() bool {
	u, _ := s.updates.(*update.Manager)
	d, _ := s.devices.(*device.Manager)
	return s.restartPending || u != nil && u.Busy() || d != nil && d.MaintenanceBusy()
}

func (s *Server) updatePolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !requireLocal(w, r) {
		return
	}
	u, ok := s.updates.(*update.Manager)
	if !ok {
		http.Error(w, "updates unavailable", 503)
		return
	}
	var input struct {
		Enabled *bool  `json:"enabled"`
		Target  string `json:"target"`
	}
	if decodeDeviceJSON(w, r, &input) != nil {
		return
	}
	s.lifecycleWrites.Lock()
	defer s.lifecycleWrites.Unlock()
	current := u.Cached().Policy
	if current == nil || input.Enabled == nil || input.Target == "" {
		http.Error(w, "invalid or unavailable policy", 400)
		return
	}
	p := *current
	switch input.Target {
	case "check":
		p.Check = *input.Enabled
	case "service":
		p.Service = *input.Enabled
	default:
		p.Devices = slices.Clone(p.Devices)
		if i := slices.Index(p.Devices, input.Target); i >= 0 {
			if !*input.Enabled {
				p.Devices = slices.Delete(p.Devices, i, i+1)
			}
		} else {
			if s.devices == nil || !slices.ContainsFunc(s.devices.List(), func(d device.Status) bool { return d.DeviceID == input.Target }) {
				http.Error(w, "unknown local device", 404)
				return
			}
			if *input.Enabled {
				p.Devices = append(p.Devices, input.Target)
			}
		}
	}
	if err := u.SetPolicy(p); err != nil {
		http.Error(w, "cannot save policy", 500)
		return
	}
	writeJSON(w, 200, p)
}

const idleWindow = 10 * time.Minute

func sessionsIdle(now time.Time, status model.Status) bool {
	for _, session := range status.Sessions {
		switch session.State {
		case model.StateReady, model.StateTaskSuccess, model.StateTaskCanceled, model.StateTaskFailed, model.StateEnded, model.StateOffline:
			if session.LastEvent != model.EventHeartbeat && now.Sub(session.LastEventAt) < 15*time.Second {
				return false
			}
		default:
			return false
		}
	}
	return true
}

type idleClock struct {
	mu          sync.Mutex
	since, last time.Time
}

func (c *idleClock) sample(now time.Time, idle bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !idle || now.Sub(c.last) > 30*time.Second || now.Before(c.last) {
		c.since = time.Time{}
	}
	c.last = now
	if !idle {
		return false
	}
	if c.since.IsZero() {
		c.since = now
	}
	return now.Sub(c.since) >= idleWindow
}

func due(now time.Time, checked *time.Time, failure string) bool {
	interval := 12 * time.Hour
	if failure != "" {
		interval = 30 * time.Minute
	}
	return checked == nil || now.Sub(*checked) >= interval
}

func (s *Server) automaticUpdates(ctx context.Context, u *update.Manager, d *device.Manager) {
	var clock idleClock
	// Sample separately so slow repository requests cannot hide activity.
	go func() {
		tick := time.NewTicker(10 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				now := time.Now()
				clock.sample(now, sessionsIdle(now, s.statusSource.Snapshot()))
			}
		}
	}()
	timer := time.NewTimer(time.Minute + rand.N(4*time.Minute))
	defer timer.Stop()
	retryAfter := map[string]time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.automaticPass(ctx, u, d, &clock, retryAfter)
			timer.Reset(30 * time.Second)
		}
	}
}

func (s *Server) automaticPass(ctx context.Context, u *update.Manager, d *device.Manager, clock *idleClock, retryAfter map[string]time.Time) {
	v := u.Cached()
	if v.Policy == nil || !v.Policy.Check || u.Busy() || ctx.Err() != nil {
		return
	}
	now := time.Now()
	if due(now, v.CheckedAt, v.CheckError) {
		if _, err := u.Check(ctx); err != nil {
			s.logger.Debug("scheduled service check failed", "error", err)
		}
	}
	if d != nil {
		seen := map[string]bool{}
		for _, dev := range d.List() {
			f := dev.FirmwareUpdate
			if dev.State != "online" || f == nil || !f.CanCheck || f.Checking || seen[dev.Model] || !due(now, f.CheckedAt, f.CheckError) {
				continue
			}
			if ctx.Err() != nil || !u.Cached().Policy.Check {
				return
			}
			seen[dev.Model] = true
			if _, err := d.CheckFirmware(ctx, dev.DeviceID); err != nil {
				s.logger.Debug("scheduled firmware check failed", "model", dev.Model, "error", err)
			}
		}
	}
	s.lifecycleWrites.Lock()
	defer s.lifecycleWrites.Unlock()
	if s.maintenanceBusy() {
		clock.sample(time.Now(), false)
		return
	}
	allowed := func(id string) bool {
		p := u.Cached().Policy
		now := time.Now()
		return ctx.Err() == nil && p.Check && (id == "" && p.Service || slices.Contains(p.Devices, id)) && clock.sample(now, sessionsIdle(now, s.statusSource.Snapshot()))
	}
	v = u.Cached()
	if !v.Policy.Service && len(v.Policy.Devices) == 0 {
		return
	}
	if v.Available && v.Latest != nil && v.CheckError == "" && allowed("") && !now.Before(retryAfter[""]) {
		version := v.Latest.Version
		status := u.Snapshot()
		if status.CanUpgrade && (status.Operation == nil || status.Operation.Deferred || status.Operation.TargetVersion != version) {

			_, activate, err := u.StartWhen(ctx, version, func() bool { return allowed("") })
			if err != nil {
				retryAfter[""] = time.Now().Add(30 * time.Minute)
				s.logger.Warn("automatic service upgrade deferred", "error", err)
			} else {
				activate()
			}
			return
		}
	}
	if d == nil {
		return
	}
	for _, dev := range d.List() {
		f, id := dev.FirmwareUpdate, dev.DeviceID
		if f == nil || !f.CanUpgrade || f.Latest == nil || !allowed(id) || now.Before(retryAfter[id]) {
			continue
		}
		if dev.Upgrade != nil && !dev.Upgrade.Deferred && dev.Upgrade.TargetVersion == f.Latest.Version {
			continue
		}
		if _, err := d.UpgradeWhen(id, f.Latest.Version, func() bool { return allowed(id) }); err != nil {
			retryAfter[id] = time.Now().Add(30 * time.Minute)
			s.logger.Warn("automatic firmware upgrade deferred", "error", err)
		}
		return
	}
}
