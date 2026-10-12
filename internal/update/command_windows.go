package update

import (
	"context"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func backgroundCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	// The daemon detaches its console. Without CREATE_NO_WINDOW, its console
	// children (including each scheduled-task query) open new terminal windows.
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return cmd
}
