package nodeconfig

import (
	"agentmate/internal/remote"
	"agentmate/internal/securestore"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultsMigrationAndDurableReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	c, err := Load(path)
	if err != nil || len(c.Sources) != 0 || !c.DevicesEnabled {
		t.Fatal(c, err)
	}
	reloaded, err := Load(path)
	if err != nil || reloaded.NodeID != c.NodeID {
		t.Fatal("unstable node", err)
	}
	root := t.TempDir()
	access, _, err := remote.LoadAccess(filepath.Join(root, "server.json"))
	if err != nil {
		t.Fatal(err)
	}
	legacy := map[string]any{"selected": "b", "servers": []Source{{ID: "a", Name: "local", URL: "https://first.example"}, {ID: "b", Name: "wsl", URL: "https://second.example", Token: remote.RandomID()}, {ID: "c", Name: "WSL", URL: "https://third.example"}}}
	if err = securestore.Write(filepath.Join(root, "proxy.json"), legacy); err != nil {
		t.Fatal(err)
	}
	c, err = Load(filepath.Join(root, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if c.NodeID != access.ServerID || c.Sources[0].Name != "NODE001" || c.Sources[1].Name != "WSL" || c.Sources[2].Name != "NODE003" || !c.Sources[1].Enabled || c.Sources[0].Enabled {
		t.Fatal(c)
	}
	if strings.Contains(c.Sources[1].Token, " ") || c.Sources[1].Token == "" {
		t.Fatal("credential lost")
	}
}

func TestSessionTimeoutConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", 5 * time.Minute}, // Existing configurations omit this field.
		{"30m", 30 * time.Minute},
		{"1.5m", 90 * time.Second},
		{"2h", 2 * time.Hour},
	} {
		c.SessionTimeout = tc.value
		got, err := c.InactivityTimeout()
		if err != nil || got != tc.want || Validate(c) != nil {
			t.Fatalf("timeout %q = %v, %v; want %v", tc.value, got, err, tc.want)
		}
		if err := securestore.Write(path, c); err != nil {
			t.Fatal(err)
		}
		reloaded, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := reloaded.InactivityTimeout(); err != nil || got != tc.want {
			t.Fatalf("reloaded timeout = %v, %v; want %v", got, err, tc.want)
		}
	}
	for _, value := range []string{"0", "0m", "-5m", "30", "invalid", "999999999999h"} {
		c.SessionTimeout = value
		if Validate(c) == nil {
			t.Fatalf("accepted invalid timeout %q", value)
		}
	}
}
func TestValidation(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"AB", "ABCDEFGHI", "LOCAL", "wsl", "中英文", "A,B", "AB*"} {
		c.Sources = []Source{{ID: "one", Name: name, URL: "https://one.example"}}
		if Validate(c) == nil {
			t.Fatal("accepted", name)
		}
	}
	c.Sources = []Source{{ID: "one", Name: "WSL", URL: "https://one.example"}, {ID: "two", Name: "WSL", URL: "https://two.example"}}
	if Validate(c) == nil {
		t.Fatal("duplicate label")
	}
	c.Sources = nil
	c.HookListen = "0.0.0.0:8768"
	if Validate(c) == nil {
		t.Fatal("public hook listener")
	}
}

func TestExternalWebAccessAddresses(t *testing.T) {
	for _, tc := range []struct {
		address  string
		external bool
	}{
		{"127.0.0.1:8765", false}, {"localhost:8765", false}, {"[::1]:8765", false},
		{"0.0.0.0:8765", true}, {"[::]:8765", true}, {"192.168.1.2:8765", true}, {":8765", true},
	} {
		if got := ExternalAccess(tc.address); got != tc.external {
			t.Errorf("external access for %s = %t, want %t", tc.address, got, tc.external)
		}
	}
}
