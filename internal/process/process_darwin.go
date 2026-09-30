//go:build darwin

package process

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func discoverByCWD(string, string) (Identity, bool) { return Identity{}, false }

func details(pid int) (int, string, string, error) {
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "ppid=", "-o", "lstart=", "-o", "command=").Output()
	if err != nil {
		if _, ok := err.(*exec.ExitError); ok {
			return 0, "", "", os.ErrNotExist
		}
		return 0, "", "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) < 8 {
		return 0, "", "", fmt.Errorf("invalid ps output for pid %d", pid)
	}
	parent, err := strconv.Atoi(fields[0])
	if err != nil {
		return 0, "", "", err
	}
	return parent, strings.Join(fields[1:6], " "), strings.Join(fields[6:], " "), nil
}
