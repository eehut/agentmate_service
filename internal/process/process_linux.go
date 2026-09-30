//go:build linux

package process

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"agentmate/internal/adapter"
)

func discoverByCWD(provider, cwd string) (Identity, bool) {
	if _, ok := adapter.Get(provider); cwd == "" || !ok {
		return Identity{}, false
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return Identity{}, false
	}
	candidates := make([]candidate, 0, 2)
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 1 {
			continue
		}
		parent, start, command, err := details(pid)
		if err != nil || !isCLI(provider, command) {
			continue
		}
		processCWD, err := environmentValue(pid, "PWD")
		if err != nil || filepath.Clean(processCWD) != filepath.Clean(cwd) {
			continue
		}
		candidates = append(candidates, candidate{Identity: Identity{PID: pid, Start: start}, Parent: parent})
	}
	return uniqueRoot(candidates)
}

func environmentValue(pid int, key string) (string, error) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
	if err != nil {
		return "", err
	}
	for _, item := range strings.Split(string(data), "\x00") {
		name, value, ok := strings.Cut(item, "=")
		if ok && name == key {
			return value, nil
		}
	}
	return "", os.ErrNotExist
}

func details(pid int) (int, string, string, error) {
	base := filepath.Join("/proc", strconv.Itoa(pid))
	data, err := os.ReadFile(filepath.Join(base, "stat"))
	if err != nil {
		return 0, "", "", err
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return 0, "", "", fmt.Errorf("invalid process stat for pid %d", pid)
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 {
		return 0, "", "", fmt.Errorf("short process stat for pid %d", pid)
	}
	if fields[0] == "Z" {
		return 0, "", "", os.ErrNotExist
	}
	parent, err := strconv.Atoi(fields[1]) // stat field 4 (ppid)
	if err != nil {
		return 0, "", "", err
	}
	cmdline, err := os.ReadFile(filepath.Join(base, "cmdline"))
	if err != nil {
		return 0, "", "", err
	}
	command := strings.ReplaceAll(string(cmdline), "\x00", " ")
	return parent, fields[19], command, nil // stat field 22 (starttime)
}
