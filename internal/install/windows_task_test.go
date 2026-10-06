package install

import (
	"strings"
	"testing"
)

func TestWindowsLoginTaskFormat(t *testing.T) {
	script := windowsTaskScript(`C:\User's space\agentmate.exe`, `C:\User's space\config.json`, `C:\User's space\daemon.log`, "AgentMate-user", "S-1-5-21")
	for _, expected := range []string{"User''s space", "-LogonType Interactive -RunLevel Limited", "-AtLogOn", "-MultipleInstances IgnoreNew", "-background", "Export-ScheduledTask", "daemon -config"} {
		if !strings.Contains(script, expected) {
			t.Fatalf("missing %q", expected)
		}
	}
	if strings.Contains(script, "proxy -config") {
		t.Fatal("obsolete mode")
	}
	if got := windowsArgument(`C:\path\`); got != `"C:\path\\"` {
		t.Fatal(got)
	}
}

func TestWindowsStopTasksScript(t *testing.T) {
	script := windowsStopTasksScript("S-1-5-21")
	for _, expected := range []string{
		"AgentMate-S-1-5-21",
		"AgentMate Proxy-S-1-5-21",
		"$PSScriptRoot",
		"Export-ScheduledTask",
		"Stop-ScheduledTask",
		"Disable-ScheduledTask",
	} {
		if !strings.Contains(script, expected) {
			t.Fatalf("missing %q", expected)
		}
	}
}
