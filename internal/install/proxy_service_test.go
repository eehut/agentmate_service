package install

import (
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

func TestProxyAutostartFormats(t *testing.T) {
	home := `/tmp/user space&<>"'%$\home`
	exe := home + "/.agentmate/bin/agentmate"
	config := home + "/.agentmate/proxy.json"
	spec := darwinServiceMode(home, exe, 501, "proxy", config)
	if !strings.Contains(spec.path, "com.agentmate.proxy.plist") || !strings.Contains(spec.contents, "<string>proxy</string><string>-config</string>") {
		t.Fatal("proxy launchd mode missing")
	}
	// Check complete XML tokenization, including special paths.
	decoder := xml.NewDecoder(strings.NewReader(spec.contents))
	for {
		_, err := decoder.Token()
		if err != nil {
			if err != io.EOF {
				t.Fatal(err)
			}
			break
		}
	}
	linux, err := linuxServiceMode(home, exe, "", "proxy", config)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(linux.path, "agentmate-proxy.service") || !strings.Contains(linux.contents, " proxy -config ") || strings.Contains(linux.logHint, "-u agentmate.service") {
		t.Fatal("proxy systemd mode missing")
	}
	script := windowsTaskScript(`C:\User's space\agentmate.exe`, `C:\User's space\proxy.json`, `C:\User's space\proxy.log`, "AgentMate Proxy-user", "S-1-5-21")
	for _, expected := range []string{"User''s space", "-LogonType Interactive -RunLevel Limited", "-AtLogOn", "-MultipleInstances IgnoreNew", "-background", "Export-ScheduledTask"} {
		if !strings.Contains(script, expected) {
			t.Fatalf("missing %q", expected)
		}
	}
	if got := windowsArgument(`C:\path\`); got != `"C:\path\\"` {
		t.Fatalf("incorrect trailing backslash quoting %s", got)
	}
}
