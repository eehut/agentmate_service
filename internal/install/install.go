package install

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var LookPath = exec.LookPath

func ConfigureHooks(home string, lookPath func(string) (string, error), executable string) error {
	_, claudeErr := lookPath("claude")
	_, codexErr := lookPath("codex")
	hasClaude := claudeErr == nil
	hasCodex := codexErr == nil

	if hasCodex {
		config := filepath.Join(home, ".codex", "config.toml")
		if data, err := os.ReadFile(config); err == nil && strings.Contains(string(data), "[hooks") {
			return fmt.Errorf("Codex config.toml already contains hooks; merge the generated hooks into %s manually", config)
		} else if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("inspect Codex config.toml: %w", err)
		}
	}

	if hasClaude {
		if err := installJSON(filepath.Join(home, ".claude", "settings.json"), claudeHook(executable)); err != nil {
			return fmt.Errorf("install Claude Code hooks: %w", err)
		}
	}
	if hasCodex {
		if err := installJSON(filepath.Join(home, ".codex", "hooks.json"), codexHook(executable)); err != nil {
			return fmt.Errorf("install Codex hooks: %w", err)
		}
	}
	return nil
}

func installJSON(path string, additions map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	root := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &root); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	mergeHooks(root, additions)
	if _, err := os.Stat(path); err == nil {
		backup := path + ".agentmate-" + time.Now().Format("20060102-150405") + ".bak"
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.WriteFile(backup, data, 0600); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0600)
}

func mergeHooks(root, additions map[string]any) {
	hooks, _ := root["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
		root["hooks"] = hooks
	}
	newHooks, _ := additions["hooks"].(map[string]any)
	for event, value := range newHooks {
		entries, _ := hooks[event].([]any)
		for _, entry := range value.([]any) {
			if !containsJSON(entries, entry) {
				entries = append(entries, entry)
			}
		}
		hooks[event] = entries
	}
}

func containsJSON(entries []any, candidate any) bool {
	a, _ := json.Marshal(candidate)
	for _, e := range entries {
		b, _ := json.Marshal(e)
		if string(a) == string(b) {
			return true
		}
	}
	return false
}

func command(executable, provider string) string {
	return fmt.Sprintf("%s hook --provider %s", shellQuote(executable), provider)
}
func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

func claudeHook(executable string) map[string]any {
	return map[string]any{"hooks": map[string]any{
		"SessionStart": []any{handler(command(executable, "claude"))}, "UserPromptSubmit": []any{handler(command(executable, "claude"))}, "PreToolUse": []any{handler(command(executable, "claude"))}, "PostToolUse": []any{handler(command(executable, "claude"))}, "PermissionRequest": []any{handler(command(executable, "claude"))}, "Notification": []any{handler(command(executable, "claude"))}, "Stop": []any{handler(command(executable, "claude"))}, "StopFailure": []any{handler(command(executable, "claude"))}, "SessionEnd": []any{handler(command(executable, "claude"))},
	}}
}

func codexHook(executable string) map[string]any {
	return map[string]any{"hooks": map[string]any{
		"SessionStart": []any{handler(command(executable, "codex"))}, "UserPromptSubmit": []any{handler(command(executable, "codex"))}, "PreToolUse": []any{handler(command(executable, "codex"))}, "PostToolUse": []any{handler(command(executable, "codex"))}, "PermissionRequest": []any{handler(command(executable, "codex"))}, "Stop": []any{handler(command(executable, "codex"))}, "Interrupt": []any{handler(command(executable, "codex"))}, "SessionEnd": []any{handler(command(executable, "codex"))},
	}}
}

func handler(command string) map[string]any {
	return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command, "async": true, "timeout": 2}}}
}
