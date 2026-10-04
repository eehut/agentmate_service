//go:build !windows

package hook

import "os/exec"

func originalCommand(command string) *exec.Cmd { return exec.Command("sh", "-c", command) }
