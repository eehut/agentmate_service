// Package peripheral collects local Bluetooth keyboard and mouse batteries.
// It is independent of agent sessions and the serial device protocol.
package peripheral

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

const PollInterval = time.Minute

type Device struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	Kind           string     `json:"kind"`
	Connected      bool       `json:"connected"`
	BatteryPercent *int       `json:"battery_percent"`
	BatterySource  string     `json:"battery_source,omitempty"`
	Charging       *bool      `json:"charging,omitempty"`
	ObservedAt     *time.Time `json:"observed_at,omitempty"`
	Note           string     `json:"note,omitempty"`
}

type Snapshot struct {
	SelectedIDs         []string   `json:"selected_ids"`
	DisplayConfigurable bool       `json:"display_configurable"`
	Devices             []Device   `json:"devices"`
	UpdatedAt           *time.Time `json:"updated_at,omitempty"`
	Stale               bool       `json:"stale"`
	Error               string     `json:"error,omitempty"`
	Interval            int        `json:"poll_interval_seconds"`
}

type scanner interface {
	Scan(context.Context) ([]Device, error)
}

type Collector struct {
	displayPath string
	display     []displayEntry
	mu          sync.RWMutex
	state       Snapshot
	scanner     scanner
	logger      *slog.Logger
}

func New(logger *slog.Logger) *Collector {
	return newCollector(newScanner(), logger)
}

func newCollector(s scanner, logger *slog.Logger) *Collector {
	return &Collector{scanner: s, logger: logger, state: Snapshot{Devices: []Device{}, Interval: int(PollInterval / time.Second)}}
}

func (c *Collector) Snapshot() Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s := c.state
	s.Devices = make([]Device, len(c.state.Devices))
	copy(s.Devices, c.state.Devices)
	for i := range s.Devices {
		d := &s.Devices[i]
		if d.BatteryPercent != nil {
			v := *d.BatteryPercent
			d.BatteryPercent = &v
		}
		if d.Charging != nil {
			v := *d.Charging
			d.Charging = &v
		}
		if d.ObservedAt != nil {
			v := *d.ObservedAt
			d.ObservedAt = &v
		}
	}
	if s.UpdatedAt != nil {
		v := *s.UpdatedAt
		s.UpdatedAt = &v
	}
	s.SelectedIDs = make([]string, 0, len(c.display))
	s.DisplayConfigurable = c.displayPath != ""
	for _, entry := range c.display {
		s.SelectedIDs = append(s.SelectedIDs, entry.ID)
		found := false
		for _, d := range s.Devices {
			if d.ID == entry.ID {
				found = true
				break
			}
		}
		if !found {
			s.Devices = append(s.Devices, Device{ID: entry.ID, Name: entry.Name, Kind: entry.Kind, Note: "设备未连接"})
		}
	}
	return s
}

func (c *Collector) Run(ctx context.Context) {
	c.poll(ctx)
	ticker := time.NewTicker(PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.poll(ctx)
		}
	}
}

func (c *Collector) poll(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	devices, err := c.scanner.Scan(ctx)
	if parent.Err() != nil {
		return
	}
	if ctx.Err() != nil && err == nil {
		err = ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		// Keep the last successful snapshot, visibly stale; never renew its timestamp.
		if c.logger != nil && c.state.Error != err.Error() {
			c.logger.Warn("Bluetooth peripheral collection failed", "error", err)
		}
		c.state.Stale, c.state.Error = true, err.Error()
		return
	}
	now := time.Now().UTC()
	clean := make([]Device, 0, len(devices))
	seen := make(map[string]bool)
	for _, d := range devices {
		if !d.Connected || d.ID == "" || seen[d.ID] || !validKind(d.Kind) {
			continue
		}
		seen[d.ID] = true
		if d.Name == "" {
			d.Name = "Bluetooth " + d.Kind
		}
		if d.BatteryPercent != nil && (*d.BatteryPercent < 0 || *d.BatteryPercent > 100) {
			d.BatteryPercent = nil
		}
		if d.BatteryPercent != nil {
			d.ObservedAt = &now
		} else {
			d.ObservedAt = nil
			d.BatterySource = ""
			d.Charging = nil
		}
		clean = append(clean, d)
	}
	sort.Slice(clean, func(i, j int) bool {
		if clean[i].Kind != clean[j].Kind {
			return clean[i].Kind < clean[j].Kind
		}
		if clean[i].Name != clean[j].Name {
			return clean[i].Name < clean[j].Name
		}
		return clean[i].ID < clean[j].ID
	})
	if c.logger != nil {
		previous := make(map[string]bool, len(c.state.Devices))
		for _, d := range c.state.Devices {
			previous[d.ID] = true
		}
		for _, d := range clean {
			if !previous[d.ID] {
				c.logger.Info("Bluetooth peripheral connected", "peripheral_id", d.ID, "kind", d.Kind)
			}
		}
		for _, d := range c.state.Devices {
			if !seen[d.ID] {
				c.logger.Info("Bluetooth peripheral disconnected", "peripheral_id", d.ID, "kind", d.Kind)
			}
		}
		c.logger.Debug("Bluetooth peripheral snapshot collected", "devices", len(clean))
	}
	c.state = Snapshot{Devices: clean, UpdatedAt: &now, Interval: int(PollInterval / time.Second)}
}

func validKind(kind string) bool {
	return kind == "keyboard" || kind == "mouse" || kind == "keyboard_mouse"
}

// deviceID avoids exposing Bluetooth addresses and OS device paths to the panel.
func deviceID(platform, identity string) string {
	h := sha256.Sum256([]byte(platform + ":" + strings.ToLower(identity)))
	return hex.EncodeToString(h[:12])
}

func percent(n int) *int {
	if n < 0 || n > 100 {
		return nil
	}
	return &n
}

func inputKind(icon string, appearance, class uint32) string {
	switch icon {
	case "input-keyboard", "Keyboard":
		return "keyboard"
	case "input-mouse", "Mouse":
		return "mouse"
	}
	switch appearance {
	case 0x3c1:
		return "keyboard"
	case 0x3c2:
		return "mouse"
	}
	// Bluetooth Class of Device: Peripheral major class, keyboard/pointing bits.
	if (class>>8)&0x1f == 5 {
		switch (class >> 6) & 3 {
		case 1:
			return "keyboard"
		case 2:
			return "mouse"
		case 3:
			return "keyboard_mouse"
		}
	}
	return ""
}
