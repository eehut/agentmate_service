package ipc

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestListenRejectsActiveDaemonAndReplacesStaleSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "agentmate.sock")
	listener, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(path); err == nil {
		t.Fatal("second daemon should not replace an active socket")
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	// Simulate a daemon terminated before it could remove the socket file.
	stale, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	listener, err = Listen(path)
	if err != nil {
		t.Fatalf("stale socket should be replaced: %v", err)
	}
	defer listener.Close()
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0700 {
		t.Fatalf("socket directory permissions = %o", info.Mode().Perm())
	}
}
