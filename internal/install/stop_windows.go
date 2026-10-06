package install

import (
	"agentmate/internal/securestore"
	"context"
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"time"
)

func stopWindowsTasks(home string) error {
	dir := filepath.Join(home, ".agentmate", "run")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := securestore.Protect(dir, true); err != nil {
		return err
	}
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
	script := filepath.Join(dir, "stop-tasks.ps1")
	if err = securestore.WriteBytes(script, []byte(windowsStopTasksScript(sid))); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err = runServiceCommandTimeout(ctx, 25*time.Second, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script); err != nil {
		return fmt.Errorf("stop installed task: %w", err)
	}
	return nil
}
