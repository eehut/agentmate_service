package install

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"agentmate/internal/securestore"
	"golang.org/x/sys/windows"
)

func platformService(home, executable string) (serviceSpec, error) {
	return serviceSpec{}, fmt.Errorf("daemon autostart unsupported on Windows; use proxy mode")
}
func configureProxyPlatform(home, executable, config string, output io.Writer) error {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	sid := user.User.Sid.String()
	script := filepath.Join(home, ".agentmate", "run", "configure-proxy-task.ps1")
	logFile := filepath.Join(home, ".agentmate", "logs", "proxy.log")
	name := "AgentMate Proxy-" + sid
	if err := securestore.WriteBytes(script, []byte(windowsTaskScript(executable, config, logFile, name, sid))); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := runServiceCommand(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script); err != nil {
		return fmt.Errorf("configure proxy task: %w", err)
	}
	fmt.Fprintf(output, "用户登录自启动已启用：%s\n日志：%s\n", name, logFile)
	return nil
}
