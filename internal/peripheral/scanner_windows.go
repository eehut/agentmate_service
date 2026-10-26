package peripheral

import (
	"context"
	_ "embed"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
)

//go:embed bluetooth_windows_winrt.ps1
var windowsWinRTScript string

//go:embed bluetooth_windows_pnp.ps1
var windowsPnpScript string

type windowsScanner struct{}

func newScanner() scanner { return windowsScanner{} }

func runWindowsScript(ctx context.Context, script string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return cmd.Output()
}

// WinRT (discovery, connection state, live GATT battery) and WMI/PnP (kind
// classification, cached battery) each run several times slower when mixed inside a
// single PowerShell process, so they run as two concurrent processes instead and are
// joined on Bluetooth address. See the comments in each script for measurements.
func (windowsScanner) Scan(ctx context.Context) ([]Device, error) {
	var (
		wg                 sync.WaitGroup
		winrtData, pnpData []byte
		winrtErr, pnpErr   error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		winrtData, winrtErr = runWindowsScript(ctx, windowsWinRTScript)
	}()
	go func() {
		defer wg.Done()
		pnpData, pnpErr = runWindowsScript(ctx, windowsPnpScript)
	}()
	wg.Wait()

	if winrtErr != nil {
		// Do not echo stderr: OS device diagnostics may include raw device addresses.
		return nil, fmt.Errorf("read Windows Bluetooth devices (PowerShell/WinRT required): %w", winrtErr)
	}
	if pnpErr != nil {
		// Kind and cached battery are best-effort enrichment; discovery and connection
		// state already succeeded, so a PnP failure degrades detail, not the scan itself.
		pnpData = nil
	}
	return mergeWindows(winrtData, pnpData)
}
