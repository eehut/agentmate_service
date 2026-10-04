package install

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

func removeLegacyService(home string, output io.Writer) error {
	var path string
	var cmd serviceCommand
	switch runtime.GOOS {
	case "darwin":
		path = filepath.Join(home, "Library", "LaunchAgents", "com.agentmate.proxy.plist")
		cmd = serviceCommand{"launchctl", []string{"bootout", "gui/" + strconv.Itoa(os.Getuid()) + "/com.agentmate.proxy"}}
	case "linux":
		base := os.Getenv("XDG_CONFIG_HOME")
		if base == "" {
			base = filepath.Join(home, ".config")
		}
		path = filepath.Join(base, "systemd", "user", "agentmate-proxy.service")
		cmd = serviceCommand{"systemctl", []string{"--user", "disable", "--now", "agentmate-proxy.service"}}
	default:
		return nil
	}
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// An installed but inactive legacy item may fail to unload. Verify it is no longer running.
	if _, err := runServiceCommand(ctx, cmd.name, cmd.args...); err != nil {
		args := []string{"--user", "is-active", "agentmate-proxy.service"}
		if runtime.GOOS == "darwin" {
			args = []string{"print", "gui/" + strconv.Itoa(os.Getuid()) + "/com.agentmate.proxy"}
		}
		status, checkErr := runServiceCommand(ctx, cmd.name, args...)
		if checkErr == nil && ((runtime.GOOS == "darwin") || status == "active\n") {
			return fmt.Errorf("stop legacy service: %w", err)
		}
	}
	backup := path + ".agentmate-" + time.Now().UTC().Format("20060102T150405.000000000") + ".bak"
	if err := os.Rename(path, backup); err != nil {
		return err
	}
	fmt.Fprintln(output, "旧代理自启动项已停用并备份：", backup)
	return nil
}
