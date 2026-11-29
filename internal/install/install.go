// Package install 把 hook 命令写进当前用户的 Claude Code / Codex 配置。
// 只配置 PATH 里能找到的 provider；已有 JSON 会先备份，再合并或替换 hooks。
package install

import (
	"agentmate/internal/commandline"
	"agentmate/internal/securestore"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"agentmate/internal/adapter"
	"github.com/pelletier/go-toml/v2"
)

// LookPath 默认是 exec.LookPath，在 PATH 中查找可执行文件。
// 把它做成变量，是因为函数类型可以在测试里替换，而不必真的安装 claude 或 codex。
var LookPath = exec.LookPath

// ConfigureHooks 为 home 目录下已安装的 provider 写入 hook。
// lookPath 的类型是 func(string) (string, error)，和 exec.LookPath 的签名一致。
// executable 是 hook 里要调用的 agentmate 绝对路径。
func ConfigureHooks(home string, lookPath func(string) (string, error), executable string, output io.Writer, replaceHooks bool) error {
	return ConfigureProviders(home, lookPath, executable, output, replaceHooks, nil)
}
func ConfigureProviders(home string, lookPath func(string) (string, error), executable string, output io.Writer, replaceHooks bool, providers []string) error {
	selected := map[string]bool{}
	for _, p := range providers {
		if _, ok := adapter.Get(p); !ok {
			return fmt.Errorf("unknown provider %q", p)
		}
		selected[p] = true
	}
	all := []adapter.Adapter{}
	for _, a := range adapter.All() {
		if len(selected) == 0 || selected[a.Name()] {
			all = append(all, a)
		}
	}
	installed := map[string]bool{}
	for _, a := range all {
		path, err := lookPath(a.CLIName())
		installed[a.Name()] = err == nil
		printProviderCheck(output, a.DisplayName(), path, err == nil)
	}
	// Check legacy configurations before writing any provider's JSON file.
	for _, a := range all {
		if !installed[a.Name()] || a.LegacyTOMLPath(home) == "" {
			continue
		}
		path := a.LegacyTOMLPath(home)
		fmt.Fprintf(output, "检查 %s 配置：%s\n", a.DisplayName(), path)
		if err := configureCodexTOML(path, replaceHooks, output); err != nil {
			return err
		}
	}
	for _, a := range all {
		if !installed[a.Name()] {
			fmt.Fprintf(output, "跳过 %s hooks：PATH 中未找到 %s。\n", a.DisplayName(), a.CLIName())
			continue
		}
		statusLineExecutable := ""
		if a.Name() == "claude" {
			statusLineExecutable = executable
		}
		if err := installJSON(a.ConfigPath(home), a.Hooks(executable), a, output, replaceHooks, statusLineExecutable); err != nil {
			return fmt.Errorf("install %s hooks: %w", a.DisplayName(), err)
		}
	}
	return nil
}

func configureClaudeStatusLine(root map[string]any, executable string) error {
	status, exists := root["statusLine"].(map[string]any)
	if root["statusLine"] != nil && !exists {
		return fmt.Errorf("unsupported Claude Code statusLine configuration")
	}
	if status == nil {
		status = map[string]any{}
	}
	if kind, ok := status["type"].(string); ok && kind != "command" {
		return fmt.Errorf("unsupported Claude Code statusLine type %q", kind)
	}
	original, _ := status["command"].(string)
	if strings.Contains(original, " statusline --original ") || isWindowsStatusLine(original, executable) {
		return nil // AgentMate already wraps this command.
	}
	status["type"] = "command"
	status["command"] = shellQuote(executable) + " statusline --original " + shellQuote(original)
	if runtime.GOOS == "windows" {
		status["command"] = commandline.Invoke(executable, "statusline", "--original", original)
	}
	root["statusLine"] = status
	return nil
}

func configureCodexTOML(path string, replaceHooks bool, output io.Writer) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		fmt.Fprintf(output, "Codex 配置检查通过：未发现内联 hooks（%s）。\n", path)
		return nil
	}
	if err != nil {
		fmt.Fprintf(output, "读取 Codex 配置失败：%s。\n", path)
		return fmt.Errorf("inspect Codex config.toml: %w", err)
	}
	root := map[string]any{}
	if err := toml.Unmarshal(data, &root); err != nil {
		return fmt.Errorf("parse Codex config.toml %s: %w", path, err)
	}
	hooks, exists := root["hooks"].(map[string]any)
	if !exists {
		fmt.Fprintf(output, "Codex 配置检查通过：未发现内联 hooks（%s）。\n", path)
		return nil
	}
	hasInlineHooks := len(hooks) == 0
	for name := range hooks {
		if name != "state" {
			hasInlineHooks = true
			break
		}
	}
	if !hasInlineHooks {
		fmt.Fprintf(output, "Codex 配置检查通过：未发现内联 hooks（%s）。\n", path)
		return nil
	}
	if !replaceHooks {
		fmt.Fprintf(output, "Codex 配置检查失败：%s 已包含内联 hooks。\n", path)
		return fmt.Errorf("Codex config.toml contains inline hooks; merge generated hooks into %s manually", path)
	}
	for name := range hooks {
		if name != "state" {
			delete(hooks, name)
		}
	}
	if len(hooks) == 0 {
		delete(root, "hooks")
	}
	updated, err := toml.Marshal(root)
	if err != nil {
		return fmt.Errorf("encode Codex config.toml %s: %w", path, err)
	}

	if err := writeProviderConfig(path, updated); err != nil {
		return fmt.Errorf("write Codex config.toml %s: %w", path, err)
	}
	fmt.Fprintf(output, "已移除 Codex config.toml 内联 hooks：%s\n", path)
	return nil
}

func printProviderCheck(output io.Writer, name, path string, found bool) {
	if found {
		fmt.Fprintf(output, "Provider 检查通过：%s（%s）。\n", name, path)
	} else {
		fmt.Fprintf(output, "Provider 未检测到：%s（PATH 中不可用）。\n", name)
	}
}

// installJSON 把 additions 里的 hooks 合并进 path。文件已存在时先做带时间戳的备份。
func installJSON(path string, additions map[string]any, provider adapter.Adapter, output io.Writer, replaceHooks bool, statusLineExecutable string) error {
	displayName := provider.DisplayName()
	fmt.Fprintf(output, "准备 %s hooks 配置：%s\n", displayName, path)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		fmt.Fprintf(output, "创建配置目录失败：%s。\n", filepath.Dir(path))
		return err
	}
	root := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		if replaceHooks {
			fmt.Fprintf(output, "发现已有配置：%s，将替换 hooks。\n", path)
		} else {
			fmt.Fprintf(output, "发现已有配置：%s，将合并 hooks。\n", path)
		}
		if err := json.Unmarshal(data, &root); err != nil {
			fmt.Fprintf(output, "配置解析失败：%s。\n", path)
			return fmt.Errorf("parse %s: %w", path, err)
		}
		if root == nil {
			root = map[string]any{}
		}
	} else if !os.IsNotExist(err) {
		fmt.Fprintf(output, "读取配置失败：%s。\n", path)
		return err
	} else {
		fmt.Fprintf(output, "未发现已有配置，将创建：%s。\n", path)
	}
	if merger, ok := provider.(adapter.HookConfigMerger); ok {
		merger.MergeHookConfig(root, additions, replaceHooks)
	} else if replaceHooks {
		root["hooks"] = additions["hooks"]
	} else {
		mergeHooks(root, additions)
	}
	if statusLineExecutable != "" {
		if err := configureClaudeStatusLine(root, statusLineExecutable); err != nil {
			return err
		}
	}

	data, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		fmt.Fprintf(output, "生成 %s 配置失败。\n", displayName)
		return err
	}
	data = append(data, '\n')
	if err := writeProviderConfig(path, data); err != nil {
		fmt.Fprintf(output, "写入配置失败：%s。\n", path)
		return err
	}
	fmt.Fprintf(output, "%s hooks 配置已写入：%s\n", displayName, path)
	return nil
}

func backupExisting(path string, output io.Writer) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	backup := path + ".agentmate-" + time.Now().Format("20060102-150405.000000000") + ".bak"
	if err := securestore.WriteBytes(backup, data); err != nil {
		fmt.Fprintf(output, "创建配置备份失败：%s。\n", backup)
		return err
	}
	fmt.Fprintf(output, "已创建配置备份：%s\n", backup)
	return nil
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
		// Replace an older AgentMate handler even if its async setting changed.
		for _, candidate := range value.([]any) {
			command := hookCommand(candidate)
			filtered := entries[:0]
			for _, existing := range entries {
				if command == "" || hookCommand(existing) != command {
					filtered = append(filtered, existing)
				}
			}
			entries = filtered
		}
		// additions 由 adapter.Hooks 构造，value 一定是 []any，
		// 所以这里用会 panic 的单返回值断言：如果类型错了，说明调用方写错了。
		for _, entry := range value.([]any) {
			if !containsJSON(entries, entry) {
				entries = append(entries, entry)
			}
		}
		hooks[event] = entries
	}
}

func hookCommand(entry any) string {
	group, _ := entry.(map[string]any)
	handlers, _ := group["hooks"].([]any)
	if len(handlers) != 1 {
		return ""
	}
	handler, _ := handlers[0].(map[string]any)
	command, _ := handler["command"].(string)
	return command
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
// 单引号本身使用 POSIX shell 的闭引号、转义、重开引号写法。
func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

// handler 生成一条异步 command hook。timeout 单位是秒，超时后 agent 不再等待这条命令。
func handler(command string) map[string]any {
	return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command, "async": true, "timeout": 2}}}
}

func isWindowsStatusLine(command, executable string) bool {
	return runtime.GOOS == "windows" && commandline.IsInvocation(command, executable, "statusline")
}

func writeProviderConfig(path string, data []byte) error {
	// securestore writes a protected backup and commits a synced sibling temporary file.
	dir := filepath.Dir(path)
	if err := securestore.Protect(dir, true); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		if err = securestore.Check(path); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return securestore.WriteBytes(path, data)
}
