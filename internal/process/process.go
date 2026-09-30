// Package process associates a local Codex hook with its CLI process.
package process

import (
	"os"
	"path/filepath"
	"strings"
)

type Identity struct {
	PID   int
	Start string
}

// Discover walks the hook's ancestors. A synchronous SessionStart hook keeps
// the CLI in this chain until the lookup completes.
func Discover() (Identity, bool) {
	pid := os.Getppid()
	for range 16 {
		if pid <= 1 {
			break
		}
		parent, start, command, err := details(pid)
		if err != nil {
			break
		}
		if isCodex(command) {
			return Identity{PID: pid, Start: start}, true
		}
		if parent == pid {
			break
		}
		pid = parent
	}
	return Identity{}, false
}

func isCodex(command string) bool {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	name := filepath.Base(fields[0])
	return name == "codex" || name == "codex.exe"
}

// Alive returns false only when the process is gone or its start identity has
// changed. Read errors are returned so callers do not assume an exit.
func Alive(id Identity) (bool, error) {
	if id.PID <= 1 || id.Start == "" {
		return false, nil
	}
	_, start, _, err := details(id.PID)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return start == id.Start, nil
}
