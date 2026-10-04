//go:build darwin || linux

package install

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBootstrapDelegatesOptions(t *testing.T) {
	root := t.TempDir()
	script, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "install.sh")
	if err = os.WriteFile(path, script, 0700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "agentmate")
	if err = os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", path, "--skip-hooks", "--providers", "claude", "--replace-hooks")
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "install\n--skip-hooks\n--providers\nclaude\n--replace-hooks\n" {
		t.Fatal(string(out), err)
	}
	if strings.Contains(string(script), "--mode") {
		t.Fatal("bootstrap exposes modes")
	}
}
