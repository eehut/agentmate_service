// Package adapter contains the provider-specific behavior used by AgentMate.
package adapter

import (
	"agentmate/internal/commandline"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"agentmate/internal/model"
)

type Payload struct {
	// Raw lets a new adapter read provider-specific fields without changing
	// the shared payload contract.
	Raw              map[string]any `json:"-"`
	SessionID        string         `json:"session_id"`
	CWD              string         `json:"cwd"`
	Model            string         `json:"model"`
	HookEventName    string         `json:"hook_event_name"`
	TranscriptPath   string         `json:"transcript_path"`
	Message          string         `json:"message"`
	NotificationType string         `json:"notification_type"`
	ToolUseID        string         `json:"tool_use_id"`
	Error            string         `json:"error"`
	ErrorDetails     string         `json:"error_details"`
	Reason           string         `json:"reason"`
	TurnID           string         `json:"turn_id"`
}

// Adapter is the single interface used by hook ingestion, installation and
// process discovery. Adding a provider requires an implementation and a registry entry.
type Adapter interface {
	Name() string
	DisplayName() string
	CLIName() string
	ConfigPath(home string) string
	LegacyTOMLPath(home string) string
	Hooks(executable string) map[string]any
	MapEvent(Payload) (model.AgentEvent, bool)
	IsCLI(command string) bool
	IsProcessBoundary(command string) bool
	IsContextSupported() bool
}

// RuntimeStatusAdapter is optional for providers with an observable live status.
// Hook-only providers keep their existing lifecycle behavior.
type RuntimeStatusAdapter interface {
	MapRuntimeStatus(statusType string, activeFlags []string) (string, bool)
}

// SessionResumeAdapter identifies explicit turn boundaries that can recover a
// resumed session when the provider reuses a thread without a SessionStart hook.
// The manager still verifies the turn and replacement CLI process.
type SessionResumeAdapter interface {
	IsResumeEvent(model.AgentEvent) bool
}

// PayloadNormalizer lets a provider map provider-specific raw JSON keys
// (such as camelCase protojson fields) onto the shared Payload fields.
type PayloadNormalizer interface {
	NormalizePayload(Payload) Payload
}

// HookResponseAdapter is optional for providers whose hook protocol expects a
// JSON response on stdout. Providers without this interface receive no stdout.
type HookResponseAdapter interface {
	HookResponse(Payload) []byte
}

// HookConfigMerger lets a provider customize how its Hooks() map is merged
// into or replaces entries in its JSON configuration file.
type HookConfigMerger interface {
	MergeHookConfig(root, additions map[string]any, replaceHooks bool)
}

var adapters = []Adapter{CodexAdapter{}, ClaudeAdapter{}, AgyAdapter{}}

func All() []Adapter { return append([]Adapter(nil), adapters...) }

func Get(name string) (Adapter, bool) {
	for _, a := range adapters {
		if a.Name() == strings.ToLower(name) {
			return a, true
		}
	}
	return nil, false
}

type CodexAdapter struct{}

func (CodexAdapter) IsResumeEvent(event model.AgentEvent) bool {
	return event.Event == model.EventWorking && event.TurnID != "" &&
		(event.SourceHook == "UserPromptSubmit" || event.SourceHook == "turn/started")
}

func (CodexAdapter) MapRuntimeStatus(statusType string, activeFlags []string) (string, bool) {
	switch statusType {
	case "active":
		state := model.StateWorking
		for _, flag := range activeFlags {
			if flag == "waitingOnApproval" {
				return model.StatePermissionRequired, true
			}
			if flag == "waitingOnUserInput" {
				state = model.StateWaitingForInput
			}
		}
		return state, true
	case "idle":
		return model.StateReady, true
	default:
		return "", false
	}
}

func (CodexAdapter) Name() string             { return "codex" }
func (CodexAdapter) DisplayName() string      { return "Codex" }
func (CodexAdapter) CLIName() string          { return "codex" }
func (CodexAdapter) IsContextSupported() bool { return true }
func (CodexAdapter) ConfigPath(home string) string {
	return filepath.Join(home, ".codex", "hooks.json")
}
func (CodexAdapter) LegacyTOMLPath(home string) string {
	return filepath.Join(home, ".codex", "config.toml")
}
func (CodexAdapter) MapEvent(p Payload) (model.AgentEvent, bool) {
	if p.HookEventName == "Interrupt" {
		e := baseEvent("codex", p)
		e.Event = model.EventCancelled
		return e, true
	}
	return mapCommonEvent("codex", p)
}
func (CodexAdapter) IsCLI(command string) bool {
	fields := codexCommand(command)
	return len(fields) > 0 && (len(fields) == 1 || fields[1] != "app-server")
}
func (CodexAdapter) IsProcessBoundary(command string) bool {
	fields := codexCommand(command)
	return len(fields) > 1 && fields[1] == "app-server"
}
func (CodexAdapter) Hooks(executable string) map[string]any {
	return hookConfig(executable, "codex", map[string]bool{
		"SessionStart": false, "UserPromptSubmit": false, "PreToolUse": true,
		"PostToolUse": true, "PermissionRequest": false, "Stop": false,
		"Interrupt": false, "SessionEnd": false,
	})
}

type ClaudeAdapter struct{}

func (ClaudeAdapter) Name() string             { return "claude" }
func (ClaudeAdapter) DisplayName() string      { return "Claude Code" }
func (ClaudeAdapter) CLIName() string          { return "claude" }
func (ClaudeAdapter) IsContextSupported() bool { return true }
func (ClaudeAdapter) ConfigPath(home string) string {
	return filepath.Join(home, ".claude", "settings.json")
}
func (ClaudeAdapter) LegacyTOMLPath(string) string { return "" }
func (ClaudeAdapter) MapEvent(p Payload) (model.AgentEvent, bool) {
	switch p.HookEventName {
	case "Notification":
		if p.NotificationType != "permission_prompt" {
			return model.AgentEvent{}, false
		}
		e := baseEvent("claude", p)
		e.Event = model.EventPermissionRequired
		return e, true
	case "StopFailure":
		e := baseEvent("claude", p)
		e.Event, e.Message = model.EventFailed, p.ErrorDetails
		if e.Message == "" {
			e.Message = p.Error
		}
		return e, true
	}
	return mapCommonEvent("claude", p)
}
func (ClaudeAdapter) IsCLI(command string) bool {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	name := filepath.Base(fields[0])
	if name == "claude" || name == "claude.exe" {
		return true
	}
	for _, field := range fields[1:] {
		if strings.Contains(filepath.ToSlash(field), "/@anthropic-ai/claude-code/") && strings.HasSuffix(field, "cli.js") {
			return true
		}
	}
	return false
}
func (ClaudeAdapter) IsProcessBoundary(string) bool { return false }
func (ClaudeAdapter) Hooks(executable string) map[string]any {
	return hookConfig(executable, "claude", map[string]bool{
		"SessionStart": true, "UserPromptSubmit": true, "PreToolUse": true,
		"PostToolUse": true, "PermissionRequest": true, "Notification": true,
		"Stop": true, "StopFailure": true, "SessionEnd": true,
	})
}

type AgyAdapter struct{}

func (AgyAdapter) Name() string             { return "agy" }
func (AgyAdapter) DisplayName() string      { return "Antigravity" }
func (AgyAdapter) CLIName() string          { return "agy" }
func (AgyAdapter) IsContextSupported() bool { return false }
func (AgyAdapter) ConfigPath(home string) string {
	return filepath.Join(home, ".gemini", "config", "hooks.json")
}
func (AgyAdapter) LegacyTOMLPath(string) string { return "" }

func (AgyAdapter) NormalizePayload(p Payload) Payload {
	if len(p.Raw) == 0 {
		return p
	}
	if p.SessionID == "" {
		p.SessionID = rawString(p.Raw, "conversationId")
	}
	if p.HookEventName == "" {
		p.HookEventName = rawString(p.Raw, "hookEventName")
	}
	if p.CWD == "" {
		p.CWD = rawString(p.Raw, "cwd")
		if p.CWD == "" {
			if paths, ok := p.Raw["workspacePaths"].([]any); ok {
				for _, item := range paths {
					if s, ok := item.(string); ok && s != "" {
						p.CWD = s
						break
					}
				}
			}
		}
	}
	if p.Model == "" {
		p.Model = rawString(p.Raw, "modelName")
	}
	if p.TranscriptPath == "" {
		p.TranscriptPath = rawString(p.Raw, "transcriptPath")
	}
	if p.Error == "" {
		p.Error = rawString(p.Raw, "error")
	}
	if p.Reason == "" {
		p.Reason = rawString(p.Raw, "terminationReason")
	}
	if p.ToolUseID == "" {
		if call, ok := p.Raw["toolCall"].(map[string]any); ok {
			p.ToolUseID = rawString(call, "id")
		}
	}
	return p
}

func (a AgyAdapter) MapEvent(p Payload) (model.AgentEvent, bool) {
	p = a.NormalizePayload(p)
	e := baseEvent("agy", p)
	switch p.HookEventName {
	case "SessionStart":
		e.Event = model.EventStarted
	case "PreInvocation", "PostInvocation", "PreToolUse", "PostToolUse":
		e.Event = model.EventWorking
	case "Stop":
		switch p.Reason {
		case "USER_CANCELED":
			e.Event = model.EventCancelled
		case "ERROR", "MAX_INVOCATIONS", "MAX_FORCED_INVOCATIONS", "MAX_TOKEN_BUDGET_EXCEEDED", "TERMINAL_CUSTOM_HOOK":
			e.Event = model.EventFailed
			if p.Error != "" {
				e.Message = p.Error
			} else {
				e.Message = p.Reason
			}
		default:
			if p.Error != "" {
				e.Event, e.Message = model.EventFailed, p.Error
			} else {
				e.Event = model.EventCompleted
			}
		}
	default:
		return e, false
	}
	return e, true
}

func (AgyAdapter) HookResponse(Payload) []byte { return []byte("{}\n") }

func (AgyAdapter) IsCLI(command string) bool {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	name := filepath.Base(fields[0])
	return name == "agy" || name == "agy.exe"
}

func (AgyAdapter) IsProcessBoundary(string) bool { return false }

func (AgyAdapter) Hooks(executable string) map[string]any {
	command := hookCommand(executable, "agy")
	entry := func() map[string]any {
		return map[string]any{"type": "command", "command": command, "timeout": 2}
	}
	// PreToolUse is intentionally omitted because AGY requires an explicit
	// permission decision ("allow"/"deny"/"ask"/"force_ask") on stdout.
	return map[string]any{
		"agentmate": map[string]any{
			"SessionStart":   []any{entry()},
			"PreInvocation":  []any{entry()},
			"PostToolUse":    []any{map[string]any{"matcher": "*", "hooks": []any{entry()}}},
			"PostInvocation": []any{entry()},
			"Stop":           []any{entry()},
		},
	}
}

func (AgyAdapter) MergeHookConfig(root, additions map[string]any, replaceHooks bool) {
	if replaceHooks {
		for k := range root {
			delete(root, k)
		}
	}
	for k, v := range additions {
		root[k] = v
	}
}

func rawString(raw map[string]any, key string) string {
	s, _ := raw[key].(string)
	return s
}

func codexCommand(command string) []string {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return nil
	}
	name := filepath.Base(fields[0])
	if name != "codex" && name != "codex.exe" {
		return nil
	}
	return fields
}

func baseEvent(name string, p Payload) model.AgentEvent {
	return model.AgentEvent{Provider: name, SessionID: p.SessionID, CWD: p.CWD, Model: p.Model, SourceHook: p.HookEventName, Message: p.Message, ToolUseID: p.ToolUseID, TurnID: p.TurnID}
}

func mapCommonEvent(name string, p Payload) (model.AgentEvent, bool) {
	e := baseEvent(name, p)
	switch p.HookEventName {
	case "SessionStart":
		e.Event = model.EventStarted
	case "UserPromptSubmit", "PreToolUse", "PostToolUse":
		e.Event = model.EventWorking
	case "PermissionRequest":
		e.Event = model.EventPermissionRequired
	case "Stop":
		e.Event = model.EventCompleted
	case "SessionEnd":
		e.Event, e.Message = model.EventEnded, p.Reason
	default:
		return e, false
	}
	return e, true
}

func hookCommand(executable, name string) string {
	if runtime.GOOS == "windows" {
		return commandline.Invoke(executable, "hook", "--provider", name)
	}
	return fmt.Sprintf("%s hook --provider %s", shellQuote(executable), name)
}

func hookConfig(executable, name string, events map[string]bool) map[string]any {
	command := hookCommand(executable, name)
	hooks := make(map[string]any, len(events))
	for event, async := range events {
		entry := map[string]any{"type": "command", "command": command, "timeout": 2}
		if runtime.GOOS == "windows" && name == "codex" {
			entry["commandWindows"] = command
		}
		if async {
			entry["async"] = true
		}
		hooks[event] = []any{map[string]any{"hooks": []any{entry}}}
	}
	return map[string]any{"hooks": hooks}
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
