package peripheral

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestDisplaySelectionPersistenceAndFreshness(t *testing.T) {
	c := newCollector(nil, nil)
	now := time.Now()
	c.state = Snapshot{Devices: []Device{{ID: "k", Name: "Keyboard", Kind: "keyboard", Connected: true, BatteryPercent: percent(0)}, {ID: "m", Name: "Mouse", Kind: "mouse", Connected: true, BatteryPercent: percent(60)}}, UpdatedAt: &now}
	path := filepath.Join(t.TempDir(), "display.json")
	if err := c.ConfigureDisplay(path); err != nil {
		t.Fatal(err)
	}
	if err := c.SetDisplay([]string{"m", "k"}); err != nil {
		t.Fatal(err)
	}
	got := c.DisplaySnapshot()
	if len(got) != 2 || got[0].ID != "m" || *got[1].BatteryPercent != 0 {
		t.Fatal(got)
	}
	for _, ids := range [][]string{{"k", "k"}, {"bad"}, {"1", "2", "3", "4", "5"}} {
		if !errors.Is(c.SetDisplay(ids), ErrDisplaySelection) {
			t.Fatal(ids)
		}
	}
	restored := newCollector(nil, nil)
	if err := restored.ConfigureDisplay(path); err != nil {
		t.Fatal(err)
	}
	got = restored.DisplaySnapshot()
	if len(got) != 2 || got[0].Name != "Mouse" || got[0].Connected || got[0].BatteryPercent != nil {
		t.Fatal(got)
	}
	c.state.Stale = true
	if c.DisplaySnapshot()[0].BatteryPercent != nil {
		t.Fatal("stale reading forwarded")
	}
	c.state.Stale = false
	old := now.Add(-4 * PollInterval)
	c.state.UpdatedAt = &old
	if c.DisplaySnapshot()[0].BatteryPercent != nil {
		t.Fatal("expired reading forwarded")
	}
	if err := c.SetDisplay([]string{}); err != nil || len(c.DisplaySnapshot()) != 0 {
		t.Fatal(err)
	}
}
