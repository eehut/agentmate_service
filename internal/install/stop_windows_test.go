//go:build windows

package install

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStopWindowsTasksWithoutInstalledTasks(t *testing.T) {
	home := t.TempDir()
	if err := stopWindowsTasks(home); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".agentmate", "run", "stop-tasks.ps1")); err != nil {
		t.Fatal(err)
	}
}
