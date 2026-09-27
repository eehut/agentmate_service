// Package install 把 hook 命令写进当前用户的 Claude Code / Codex 配置。
// 只配置 PATH 里能找到的 provider；已有的 JSON 会先备份再合并，不会整文件覆盖。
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

// LookPath 默认是 exec.LookPath，在 PATH 中查找可执行文件。
// 把它做成变量，是因为函数类型可以在测试里替换，而不必真的安装 claude 或 codex。
var LookPath = exec.LookPath

// ConfigureHooks 为 home 目录下已安装的 provider 写入 hook。
// lookPath 的类型是 func(string) (string, error)，和 exec.LookPath 的签名一致。
// executable 是 hook 里要调用的 agentmate 绝对路径，安装后固定为 /usr/local/bin/agentmate。
func ConfigureHooks(home string, lookPath func(string) (string, error), executable string) error {
	_, claudeErr := lookPath("claude")
	_, codexErr := lookPath("codex")
	hasClaude := claudeErr == nil
	hasCodex := codexErr == nil

	if hasCodex {
		config := filepath.Join(home, ".codex", "config.toml")
		if data, err := os.ReadFile(config); err == nil && strings.Contains(string(data), "[hooks") {
			// Codex 的 config.toml 里若已有内联 hooks，自动合并容易写坏 TOML，所以直接停下来。
			return fmt.Errorf("Codex config.toml already contains hooks; merge the generated hooks into %s manually", config)
		} else if err != nil && !os.IsNotExist(err) {
			// 文件不存在是正常情况；权限错误等其他错误要返回。
			// %w 保留原始错误，调用方可以用 errors.Is 判断。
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

// installJSON 把 additions 里的 hooks 合并进 path。文件已存在时先做带时间戳的备份。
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
		// 时间格式串 20060102-150405 是 Go 的参考时间：必须写成 2006-01-02 15:04:05 这一个时刻的数字。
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

// mergeHooks 按事件名合并 hooks 数组。相同的条目不会重复追加。
func mergeHooks(root, additions map[string]any) {
	// 类型断言 x.(T) 判断接口里的动态值是不是类型 T。
	// 写成 value, ok := x.(T) 时，类型不对只会让 ok 为 false，不会 panic。
	hooks, _ := root["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
		root["hooks"] = hooks
	}
	newHooks, _ := additions["hooks"].(map[string]any)
	for event, value := range newHooks {
		entries, _ := hooks[event].([]any)
		// additions 由本包的 claudeHook / codexHook 构造，value 一定是 []any，
		// 所以这里用会 panic 的单返回值断言：如果类型错了，说明调用方写错了。
		for _, entry := range value.([]any) {
			if !containsJSON(entries, entry) {
				entries = append(entries, entry)
			}
		}
		hooks[event] = entries
	}
}

// containsJSON 用序列化后的文本比较两个 JSON 值。
// map 和 slice 不能用 == 比较，编码成字节后再比字符串可以判断结构是否相同。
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

// shellQuote 用单引号包住路径，避免路径中的空格被 shell 拆开。
// 单引号本身按 POSIX 规则写成 '\'' ：先结束引号，再插入一个转义的单引号。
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

// handler 生成一条异步 command hook。timeout 单位是秒，超时后 agent 不再等待这条命令。
func handler(command string) map[string]any {
	return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command, "async": true, "timeout": 2}}}
}
