//go:build linux

package process

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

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
