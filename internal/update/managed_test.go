package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Run on every host. A cold Windows PowerShell can take longer than the
// original three-second parent deadline even before CIM returns a result.
func TestSlowWindowsManagedCheckDoesNotBlockStatus(t *testing.T) {
	m, releases, _ := testManager(t)
	m.osName = "windows"
	var calls atomic.Int32
	started := make(chan struct{})
	m.managedCheck = func(ctx context.Context) error {
		if calls.Add(1) != 1 {
			return errors.New("unexpected second query")
		}
		close(started)
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) < 14*time.Second || time.Until(deadline) > 15*time.Second {
			return fmt.Errorf("unexpected probe deadline %v", deadline)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3200 * time.Millisecond):
			return nil
		}
	}
	done := make(chan View, 1)
	go func() {
		view, err := m.Check(t.Context())
		if err != nil {
			t.Errorf("check: %v", err)
		}
		done <- view
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("probe did not start")
	}
	start := time.Now()
	for range 3 {
		v := m.Snapshot()
		if !v.ManagedPending || v.CanUpgrade || v.UnsupportedReason != "" || !v.Available {
			t.Fatalf("status during slow probe: %+v", v)
		}
	}
	if time.Since(start) > time.Second {
		t.Fatal("poll waited for the service query")
	}
	v := <-done
	if !v.CanUpgrade || v.ManagedPending || v.UnsupportedReason != "" {
		t.Fatalf("after slow probe: %+v", v)
	}
	if !m.Snapshot().CanUpgrade || calls.Load() != 1 {
		t.Fatal("poll did not reuse the successful query")
	}

	// A new process may have replaced the daemon since the cached result.
	changed := errors.New("login task PID changed")
	m.managedCheck = func(context.Context) error { return changed }
	if _, _, err := m.Start(t.Context(), releases.r.Version); !errors.Is(err, ErrUnsupported) || !errors.Is(err, changed) {
		t.Fatalf("upgrade used a stale check: %v", err)
	}
	if v := m.Snapshot(); v.CanUpgrade || v.Operation != nil || v.UnsupportedReason != changed.Error() {
		t.Fatalf("unsafe upgrade result: %+v", v)
	}
}

func TestWindowsStatusProbeSingleFlightAndExpiry(t *testing.T) {
	m, _, _ := testManager(t)
	m.osName = "windows"
	release := make(chan struct{})
	var calls atomic.Int32
	m.managedCheck = func(ctx context.Context) error {
		if calls.Add(1) == 1 {
			select {
			case <-release:
				return errors.New("task unavailable")
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	for range 3 {
		if v := m.Snapshot(); !v.ManagedPending || v.UnsupportedReason != "" {
			t.Fatalf("cold poll: %+v", v)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.managedStatus(ctx, probeCheck); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait did not cancel: %v", err)
	}
	close(release)
	<-m.probe.done
	if v := m.Snapshot(); v.UnsupportedReason != "task unavailable" || calls.Load() != 1 {
		t.Fatalf("cached failure: %+v, calls=%d", v, calls.Load())
	}
	m.probe.expires = time.Now().Add(-time.Second)
	if v := m.Snapshot(); !v.ManagedPending {
		t.Fatalf("expired result: %+v", v)
	}
	<-m.probe.done
	if v := m.Snapshot(); v.UnsupportedReason != "" || v.ManagedPending || calls.Load() != 2 {
		t.Fatalf("failed to recover: %+v", v)
	}
}

func TestWindowsLateProbeCannotAuthorizeUpgrade(t *testing.T) {
	m, r, _ := testManager(t)
	m.osName = "windows"
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	m.managedCheck = func(ctx context.Context) error {
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return errors.New("not managed")
	}
	if err := m.check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !m.Snapshot().ManagedPending {
		t.Fatal("missing pending state")
	}
	<-started
	old := m.probe
	_, _, err := m.Start(t.Context(), r.r.Version)
	close(release)
	<-old.done
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("upgrade error: %v", err)
	}
	if v := m.Snapshot(); v.CanUpgrade || v.UnsupportedReason != "not managed" {
		t.Fatalf("stale probe changed authorization: %+v", v)
	}
}

func TestRunReportsDeadlineAndChildStatus(t *testing.T) {
	const marker = "agentmate-timeout-test"
	if os.Args[len(os.Args)-1] == marker {
		fmt.Fprintln(os.Stderr, "scheduled task query started")
		time.Sleep(time.Minute)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = run(ctx, exe, "-test.run=^TestRunReportsDeadlineAndChildStatus$", marker)
	var exit *exec.ExitError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &exit) || !strings.Contains(err.Error(), "timeout 1s") || !strings.Contains(err.Error(), "scheduled task query started") {
		t.Fatalf("missing deadline, exit status, or child diagnostic: %v", err)
	}
	ctx, cancel = context.WithCancel(t.Context())
	cancel()
	_, err = run(ctx, exe, "version")
	if !errors.Is(err, context.Canceled) || strings.HasSuffix(strings.TrimSpace(err.Error()), ":") {
		t.Fatalf("cancellation: %v", err)
	}
}
