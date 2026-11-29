package install

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentmate/internal/adapter"
	"github.com/pelletier/go-toml/v2"
)

func TestConfigureHooksOnlyConfiguresDetectedProviders(t *testing.T) {
	home := t.TempDir()
	lookPath := func(name string) (string, error) {
		if name == "codex" {
			return "/usr/bin/codex", nil
		}
		return "", errors.New("not found")
	}

	executable := filepath.Join(home, ".agentmate", "bin", "agentmate")
	var output strings.Builder
	if err := ConfigureHooks(home, lookPath, executable, &output, false); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Provider 检查通过：Codex", "Provider 未检测到：Claude Code", "Codex hooks 配置已写入"} {
		if !strings.Contains(output.String(), expected) {
			t.Errorf("progress output missing %q:\n%s", expected, output.String())
		}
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
	if command != "'"+executable+"' hook --provider codex" {
		t.Fatalf("unexpected hook command: %v", command)
	}
}

func TestMergeHooksUpdatesOwnEntryWithoutDuplicatingOthers(t *testing.T) {
	cmd := command("/tmp/agentmate", "codex")
	custom := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "custom-hook"}}}
	root := map[string]any{"hooks": map[string]any{"SessionStart": []any{handler(cmd), custom}}}
	additions := adapter.CodexAdapter{}.Hooks("/tmp/agentmate")
	mergeHooks(root, additions)
	mergeHooks(root, additions)
	entries := root["hooks"].(map[string]any)["SessionStart"].([]any)
	if len(entries) != 2 || hookCommand(entries[0]) != "custom-hook" || hookCommand(entries[1]) != cmd {
		t.Fatalf("unexpected entries: %#v", entries)
	}
	updated := entries[1].(map[string]any)["hooks"].([]any)[0].(map[string]any)
	if updated["async"] != nil {
		t.Fatalf("SessionStart should be synchronous: %#v", updated)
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
	var output strings.Builder
	if err := ConfigureHooks(home, lookPath, filepath.Join(home, ".agentmate", "bin", "agentmate"), &output, false); err == nil {
		t.Fatal("expected inline Codex hooks error")
	}
	if !strings.Contains(output.String(), "Codex 配置检查失败") {
		t.Fatalf("expected inline hooks failure in progress output, got:\n%s", output.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("Claude configuration should not be changed, err=%v", err)
	}
}

func TestConfigureCodexTOMLPreservesHookTrustState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	state := "[hooks.state.\"/tmp/hooks.json:session_start:0:0\"]\ntrusted_hash = \"sha256:abc\"\n"
	if err := os.WriteFile(path, []byte(state), 0600); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	if err := configureCodexTOML(path, false, &output); err != nil {
		t.Fatalf("trust state alone should not count as inline hooks: %v", err)
	}
	if err := os.WriteFile(path, []byte("[[hooks.SessionStart]]\nmatcher = \"startup\"\n\n"+state), 0600); err != nil {
		t.Fatal(err)
	}
	if err := configureCodexTOML(path, true, &output); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := toml.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	hooks := config["hooks"].(map[string]any)
	if _, ok := hooks["SessionStart"]; ok {
		t.Fatal("inline hook was not removed")
	}
	if _, ok := hooks["state"]; !ok {
		t.Fatal("hook trust state was removed")
	}
}

func TestConfigureHooksReplaceReplacesJSONAndRemovesInlineCodexHooks(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	tomlPath := filepath.Join(configDir, "config.toml")
	tomlOriginal := []byte("model = \"gpt-5\"\n\n[hooks]\n[hooks.SessionStart]\ncommand = \"old\"\n")
	if err := os.WriteFile(tomlPath, tomlOriginal, 0600); err != nil {
		t.Fatal(err)
	}

	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0700); err != nil {
		t.Fatal(err)
	}
	claudePath := filepath.Join(claudeDir, "settings.json")
	claudeOriginal := []byte(`{"other":"keep","hooks":{"CustomEvent":[{"old":true}]}}`)
	if err := os.WriteFile(claudePath, claudeOriginal, 0600); err != nil {
		t.Fatal(err)
	}
	codexHooksPath := filepath.Join(configDir, "hooks.json")
	codexOriginal := []byte(`{"other":"keep","hooks":{"CustomEvent":[{"old":true}]}}`)
	if err := os.WriteFile(codexHooksPath, codexOriginal, 0600); err != nil {
		t.Fatal(err)
	}

	lookPath := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	var output strings.Builder
	executable := filepath.Join(home, ".agentmate", "bin", "agentmate")
	if err := ConfigureHooks(home, lookPath, executable, &output, true); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{claudePath, codexHooksPath} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var config map[string]any
		if err := json.Unmarshal(data, &config); err != nil {
			t.Fatal(err)
		}
		if config["other"] != "keep" {
			t.Errorf("non-hook JSON setting was not preserved in %s: %#v", path, config)
		}
		hooks := config["hooks"].(map[string]any)
		if _, exists := hooks["CustomEvent"]; exists {
			t.Errorf("custom hooks were not replaced in %s", path)
		}
		if hooks["SessionStart"] == nil {
			t.Errorf("AgentMate hooks missing in %s", path)
		}
		matches, err := filepath.Glob(path + ".agentmate-*.bak")
		if err != nil || len(matches) != 1 {
			t.Errorf("expected a timestamped backup for %s, matches=%v err=%v", path, matches, err)
		}
	}

	tomlData, err := os.ReadFile(tomlPath)
	if err != nil {
		t.Fatal(err)
	}
	var tomlConfig map[string]any
	if err := toml.Unmarshal(tomlData, &tomlConfig); err != nil {
		t.Fatalf("rewritten TOML is invalid: %v", err)
	}
	if _, exists := tomlConfig["hooks"]; exists {
		t.Fatalf("inline Codex hooks were not removed: %#v", tomlConfig)
	}
	if tomlConfig["model"] != "gpt-5" {
		t.Fatalf("non-hook TOML setting was not preserved: %#v", tomlConfig)
	}
	matches, err := filepath.Glob(tomlPath + ".agentmate-*.bak")
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected a timestamped TOML backup, matches=%v err=%v", matches, err)
	}
	backup, err := os.ReadFile(matches[0])
	if err != nil || string(backup) != string(tomlOriginal) {
		t.Fatalf("TOML backup did not preserve original bytes: %q err=%v", backup, err)
	}
}

func TestConfigureAgyHooksMergesAndReplacesNamedGroups(t *testing.T) {
	home := t.TempDir()
	hooksDir := filepath.Join(home, ".gemini", "config")
	if err := os.MkdirAll(hooksDir, 0700); err != nil {
		t.Fatal(err)
	}
	hooksPath := filepath.Join(hooksDir, "hooks.json")
	original := []byte(`{"lint-checker":{"PostToolUse":[{"matcher":"run_command","hooks":[{"type":"command","command":"./lint.sh"}]}]}}`)
	if err := os.WriteFile(hooksPath, original, 0600); err != nil {
		t.Fatal(err)
	}

	lookPath := func(name string) (string, error) {
		if name == "agy" {
			return "/usr/local/bin/agy", nil
		}
		return "", errors.New("not found")
	}
	executable := filepath.Join(home, ".agentmate", "bin", "agentmate")
	var output strings.Builder
	if err := ConfigureProviders(home, lookPath, executable, &output, false, []string{"agy"}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatal(err)
	}
	var merged map[string]any
	if err := json.Unmarshal(data, &merged); err != nil {
		t.Fatal(err)
	}
	if merged["lint-checker"] == nil {
		t.Fatalf("existing user hook group was lost during merge: %#v", merged)
	}
	group, ok := merged["agentmate"].(map[string]any)
	if !ok {
		t.Fatalf("missing agentmate hook group: %#v", merged)
	}
	if group["SessionStart"] == nil || group["PreInvocation"] == nil || group["PostToolUse"] == nil || group["PostInvocation"] == nil || group["Stop"] == nil {
		t.Fatalf("incomplete agentmate AGY hooks: %#v", group)
	}
	if _, hasPreTool := group["PreToolUse"]; hasPreTool {
		t.Fatalf("PreToolUse must not be installed for AGY: %#v", group)
	}

	// Replace mode should drop other groups while keeping a timestamped backup.
	if err := ConfigureProviders(home, lookPath, executable, &output, true, []string{"agy"}); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(hooksPath)
	if err != nil {
		t.Fatal(err)
	}
	var replaced map[string]any
	if err := json.Unmarshal(data, &replaced); err != nil {
		t.Fatal(err)
	}
	if _, exists := replaced["lint-checker"]; exists {
		t.Fatalf("replace mode did not replace existing AGY hooks: %#v", replaced)
	}
	if replaced["agentmate"] == nil {
		t.Fatalf("agentmate group missing after replace: %#v", replaced)
	}
	matches, err := filepath.Glob(hooksPath + ".agentmate-*.bak")
	if err != nil || len(matches) < 1 {
		t.Fatalf("expected backup for AGY hooks.json, matches=%v err=%v", matches, err)
	}
}
