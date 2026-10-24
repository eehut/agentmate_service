package peripheral

import (
	"errors"
	"fmt"
	"os"
	"time"

	"agentmate/internal/securestore"
)

var ErrDisplaySelection = errors.New("invalid peripheral display selection")

type displayEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

func (c *Collector) ConfigureDisplay(path string) error {
	var entries []displayEntry
	if err := securestore.Read(path, &entries); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(entries) > 4 {
		return ErrDisplaySelection
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if e.ID == "" || seen[e.ID] || (e.Kind != "keyboard" && e.Kind != "mouse" && e.Kind != "keyboard_mouse") {
			return ErrDisplaySelection
		}
		seen[e.ID] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.displayPath = path
	c.display = entries
	return nil
}

// SetDisplay persists only identities and labels; battery readings remain ephemeral.
func (c *Collector) SetDisplay(ids []string) error {
	if len(ids) > 4 {
		return fmt.Errorf("%w: select at most four devices", ErrDisplaySelection)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.displayPath == "" {
		return errors.New("peripheral display configuration unavailable")
	}
	known := map[string]displayEntry{}
	for _, d := range c.state.Devices {
		known[d.ID] = displayEntry{d.ID, d.Name, d.Kind}
	}
	for _, d := range c.display {
		if _, ok := known[d.ID]; !ok {
			known[d.ID] = d
		}
	}
	entries := make([]displayEntry, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		d, ok := known[id]
		if !ok || seen[id] || (d.Kind != "keyboard" && d.Kind != "mouse" && d.Kind != "keyboard_mouse") {
			return ErrDisplaySelection
		}
		seen[id] = true
		entries = append(entries, d)
	}
	if err := securestore.Write(c.displayPath, entries); err != nil {
		return fmt.Errorf("save peripheral selection: %w", err)
	}
	c.display = entries
	return nil
}

func (c *Collector) DisplaySnapshot() []Device {
	s := c.Snapshot()
	byID := map[string]Device{}
	for _, d := range s.Devices {
		byID[d.ID] = d
	}
	result := make([]Device, 0, len(s.SelectedIDs))
	stale := s.Stale || s.UpdatedAt == nil || time.Since(*s.UpdatedAt) > 3*PollInterval
	for _, id := range s.SelectedIDs {
		d := byID[id]
		if stale || !d.Connected {
			d.BatteryPercent = nil
		}
		result = append(result, d)
	}
	return result
}
