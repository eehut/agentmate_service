package httpapi

import (
	"os/exec"
	"testing"
)

func TestUpdatePanelBehavior(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable for panel behavior tests")
	}
	cmd := exec.Command(node, "../../tests/update_ui_test.cjs")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("panel behavior: %v\n%s", err, out)
	}
}
