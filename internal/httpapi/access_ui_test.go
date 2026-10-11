package httpapi

import (
	"os/exec"
	"testing"
)

func TestPanelAccessBehavior(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable for panel behavior tests")
	}
	if out, err := exec.Command(node, "../../tests/access_ui_test.cjs").CombinedOutput(); err != nil {
		t.Fatalf("panel access behavior: %v\n%s", err, out)
	}
}
