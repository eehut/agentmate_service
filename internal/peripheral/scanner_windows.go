package peripheral

import (
	"context"
	_ "embed"
	"fmt"
	"os/exec"
	"syscall"
)

//go:embed bluetooth_windows.ps1
var windowsScript string

type windowsScanner struct{}

func newScanner() scanner { return windowsScanner{} }

func (windowsScanner) Scan(ctx context.Context) ([]Device, error) {
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", windowsScript)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	data, err := cmd.Output()
	if err != nil {
		// Do not echo stderr: OS device diagnostics may include raw device addresses.
		return nil, fmt.Errorf("read Windows Bluetooth devices (PowerShell/WinRT required): %w", err)
	}
	return parseWindows(data)
}
