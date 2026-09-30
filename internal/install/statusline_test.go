package install

import (
	"strings"
	"testing"
)

func TestConfigureClaudeStatusLineCreatesWhenAbsent(t *testing.T) {
	root := map[string]any{}
	if err := configureClaudeStatusLine(root, "/opt/agentmate"); err != nil {
		t.Fatal(err)
	}
	status, ok := root["statusLine"].(map[string]any)
	if !ok {
		t.Fatalf("statusLine not created: %#v", root)
	}
	if status["type"] != "command" {
		t.Fatalf("type = %v", status["type"])
	}
	cmd, _ := status["command"].(string)
	if !strings.Contains(cmd, " statusline --original ") {
		t.Fatalf("command not wrapped: %q", cmd)
	}
}

func TestConfigureClaudeStatusLineRejectsUnsupportedType(t *testing.T) {
	root := map[string]any{"statusLine": map[string]any{"type": "module", "command": "foo"}}
	if err := configureClaudeStatusLine(root, "/opt/agentmate"); err == nil {
		t.Fatal("expected error for unsupported type")
	}
}

func TestConfigureClaudeStatusLineRejectsNonMapValue(t *testing.T) {
	root := map[string]any{"statusLine": "not-a-map"}
	if err := configureClaudeStatusLine(root, "/opt/agentmate"); err == nil {
		t.Fatal("expected error for non-map statusLine")
	}
}

func TestConfigureClaudeStatusLineHandlesEmptyCommand(t *testing.T) {
	root := map[string]any{"statusLine": map[string]any{"type": "command", "command": ""}}
	if err := configureClaudeStatusLine(root, "/opt/agentmate"); err != nil {
		t.Fatal(err)
	}
	cmd := root["statusLine"].(map[string]any)["command"].(string)
	if !strings.Contains(cmd, " statusline --original ") {
		t.Fatalf("empty command not wrapped: %q", cmd)
	}
}

func TestConfigureClaudeStatusLinePreservesCommandAndIsIdempotent(t *testing.T) {
	root := map[string]any{"statusLine": map[string]any{
		"type": "command", "command": "printf 'hello world\\n'", "padding": float64(2),
	}}
	if err := configureClaudeStatusLine(root, "/opt/agentmate"); err != nil {
		t.Fatal(err)
	}
	status := root["statusLine"].(map[string]any)
	command := status["command"].(string)
	if !strings.Contains(command, " statusline --original ") || !strings.Contains(command, "hello world") || status["padding"] != float64(2) {
		t.Fatalf("statusLine changed unexpectedly: %#v", status)
	}
	if err := configureClaudeStatusLine(root, "/opt/agentmate"); err != nil {
		t.Fatal(err)
	}
	if status["command"] != command {
		t.Fatalf("statusLine wrapped twice: %q", status["command"])
	}
}
