package install

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestConfigureHooksOnlyConfiguresDetectedProviders(t *testing.T) {
	home := t.TempDir()
	lookPath := func(name string) (string, error) {
		if name == "codex" {
			return "/usr/bin/codex", nil
		}
		return "", errors.New("not found")
	}

	if err := ConfigureHooks(home, lookPath, "/usr/local/bin/agentmate"); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("Claude configuration should not be created, err=%v", err)
	}

	data, err := os.ReadFile(filepath.Join(home, ".codex", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	if config["hooks"] == nil {
		t.Fatal("Codex hooks are missing")
	}
	hooks, ok := config["hooks"].(map[string]any)
	if !ok {
		t.Fatalf("hooks has unexpected type %T", config["hooks"])
	}
	entries, ok := hooks["SessionStart"].([]any)
	if !ok || len(entries) != 1 {
		t.Fatalf("unexpected SessionStart hooks: %#v", hooks["SessionStart"])
	}
	entry := entries[0].(map[string]any)
	handlers := entry["hooks"].([]any)
	command := handlers[0].(map[string]any)["command"]
	if command != "'/usr/local/bin/agentmate' hook --provider codex" {
		t.Fatalf("unexpected hook command: %v", command)
	}
}

func TestConfigureHooksRejectsInlineCodexHooksBeforeChanges(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "config.toml")
	if err := os.WriteFile(configPath, []byte("[hooks]\n"), 0600); err != nil {
		t.Fatal(err)
	}

	lookPath := func(name string) (string, error) {
		return "/usr/bin/" + name, nil
	}
	if err := ConfigureHooks(home, lookPath, "/usr/local/bin/agentmate"); err == nil {
		t.Fatal("expected inline Codex hooks error")
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("Claude configuration should not be changed, err=%v", err)
	}
}
