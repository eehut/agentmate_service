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
	script := "$ErrorActionPreference='Stop'; foreach ($name in @(" + powershellQuoted("AgentMate-"+sid) + "," + powershellQuoted("AgentMate Proxy-"+sid) + ")) { $task=Get-ScheduledTask -TaskName $name -ErrorAction SilentlyContinue; if ($task) { Export-ScheduledTask -TaskName $name | Set-Content -LiteralPath (" + powershellQuoted(filepath.Join(dir, "task-")) + "+[DateTime]::UtcNow.Ticks+'.bak'); Stop-ScheduledTask -TaskName $name; for ($i=0;$i -lt 100;$i++) {if ((Get-ScheduledTask -TaskName $name).State -ne 'Running'){break};Start-Sleep -Milliseconds 100}; if ((Get-ScheduledTask -TaskName $name).State -eq 'Running'){throw 'AgentMate did not stop'}; Disable-ScheduledTask -TaskName $name | Out-Null }}"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err = runServiceCommand(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script); err != nil {
		return fmt.Errorf("stop installed task: %w", err)
	}
	return nil
}
