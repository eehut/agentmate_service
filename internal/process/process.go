// Package process associates local agent hooks with their CLI process.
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

// Discover first walks the hook's ancestors, then on Linux looks for a unique
// CLI process whose PWD matches the session cwd. The latter handles hooks
// dispatched by a shared app-server.
func Discover(provider, cwd string) (Identity, bool) {
	if id, ok := discoverFrom(provider, os.Getppid(), details); ok {
		return id, true
	}
	return discoverByCWD(provider, cwd)
}

func discoverFrom(provider string, pid int, lookup func(int) (int, string, string, error)) (Identity, bool) {
	for range 16 {
		if pid <= 1 {
			break
		}
		parent, start, command, err := lookup(pid)
		if err != nil {
			break
		}
		// The app-server serves multiple clients. Its parent may be the CLI that
		// launched it, which still does not identify this hook's session.
		if provider == "codex" && isAppServer(command) {
			break
		}
		if isCLI(provider, command) {
			return Identity{PID: pid, Start: start}, true
		}
		if parent == pid {
			break
		}
		pid = parent
	}
	return Identity{}, false
}

func isCLI(provider, command string) bool {
	switch provider {
	case "codex":
		return isCodex(command)
	case "claude":
		return isClaude(command)
	default:
		return false
	}
}

func isCodex(command string) bool {
	fields := codexCommand(command)
	return len(fields) > 0 && (len(fields) == 1 || fields[1] != "app-server")
}

func isAppServer(command string) bool {
	fields := codexCommand(command)
	return len(fields) > 1 && fields[1] == "app-server"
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

func isClaude(command string) bool {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	name := filepath.Base(fields[0])
	if name == "claude" || name == "claude.exe" {
		return true
	}
	// npm installs Claude Code as a Node CLI under this package path.
	for _, field := range fields[1:] {
		if strings.Contains(filepath.ToSlash(field), "/@anthropic-ai/claude-code/") && strings.HasSuffix(field, "cli.js") {
			return true
		}
	}
	return false
}

type candidate struct {
	Identity
	Parent int
}

// uniqueRoot collapses launcher/worker pairs into their top-level CLI process.
// Two unrelated CLI roots in the same cwd are ambiguous and must not be used.
func uniqueRoot(candidates []candidate) (Identity, bool) {
	byPID := make(map[int]candidate, len(candidates))
	for _, c := range candidates {
		byPID[c.PID] = c
	}
	roots := make([]candidate, 0, len(candidates))
	for _, c := range candidates {
		parent := c.Parent
		childOfCandidate := false
		for range 16 {
			ancestor, ok := byPID[parent]
			if !ok {
				break
			}
			childOfCandidate = true
			if ancestor.Parent == parent {
				break
			}
			parent = ancestor.Parent
		}
		if !childOfCandidate {
			roots = append(roots, c)
		}
	}
	if len(roots) != 1 {
		return Identity{}, false
	}
	return roots[0].Identity, true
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
