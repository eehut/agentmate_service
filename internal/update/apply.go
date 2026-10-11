package update

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// Apply runs only from a copied binary in a private transaction directory.
func Apply(home, id string, logger *slog.Logger) error {
	if !filepath.IsAbs(home) || !idPattern.MatchString(id) {
		return fmt.Errorf("invalid update handoff")
	}
	root := filepath.Join(home, ".agentmate", "updates")
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if !samePath(self, filepath.Join(root, id, "updater"+exeSuffix(runtime.GOOS))) {
		return fmt.Errorf("updater must run from its transaction directory")
	}
	m := &Manager{home: home, root: root, osName: runtime.GOOS, logger: logger, service: newPlatform(home, installedPath(home, runtime.GOOS))}
	if err = atomicFile(filepath.Join(root, id, "ready"), []byte("ready\n"), 0600); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var lock *fileLock
	for {
		lock, err = acquire(filepath.Join(root, "update.lock"))
		if err == nil {
			break
		}
		if !errors.Is(err, ErrConflict) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	defer lock.Close()
	op, err := m.read()
	if err != nil {
		return err
	}
	if op == nil || op.ID != id || !active(op.Phase) {
		return fmt.Errorf("update transaction is no longer active")
	}
	return m.apply(ctx, *op)
}
func (m *Manager) phase(op *Operation, p string) error {
	op.Phase = p
	m.logger.Info("service update phase changed", "version", op.TargetVersion, "phase", p)
	return m.write(*op)
}
func (m *Manager) apply(ctx context.Context, op Operation) (err error) {
	defer func() {
		if err != nil {
			op.Phase = "failed"
			op.Error = err.Error()
			if e := m.write(op); e != nil {
				m.logger.Error("update result save failed", "error", e)
			}
		}
	}()
	dir := filepath.Join(m.root, op.ID)
	target := installedPath(m.home, m.osName)
	backup := filepath.Join(m.root, "previous"+exeSuffix(m.osName))
	if op.Phase == "recovering" {
		return m.rollback(ctx, &op, target, backup, fmt.Errorf("previous updater interrupted"))
	}
	if op.Phase != "verifying" || !hashPattern.MatchString(op.BinaryHash) {
		return fmt.Errorf("invalid prepared transaction")
	}
	candidate := filepath.Join(dir, "candidate"+exeSuffix(m.osName))
	s, err := os.Lstat(candidate)
	if err != nil || !s.Mode().IsRegular() || s.Size() > maxBinary {
		return fmt.Errorf("invalid candidate file")
	}
	hash, err := fileHash(candidate)
	if err != nil {
		return err
	}
	if hash != op.BinaryHash {
		return fmt.Errorf("prepared binary changed")
	}
	if err = verifyVersion(ctx, candidate, op.TargetVersion); err != nil {
		return err
	}
	if err = m.service.Managed(ctx, op.OldPID); err != nil {
		return fmt.Errorf("original service changed: %w", err)
	}
	s, err = os.Lstat(target)
	if err != nil || !s.Mode().IsRegular() {
		return fmt.Errorf("installed binary is not a regular file")
	}
	if err = verifyVersion(ctx, target, op.PreviousVersion); err != nil {
		return fmt.Errorf("installed version changed: %w", err)
	}
	old, err := os.ReadFile(target)
	if err != nil {
		return err
	}
	if err = atomicFile(backup, old, 0700); err != nil {
		return fmt.Errorf("backup service: %w", err)
	}
	if err = m.phase(&op, "installing"); err != nil {
		return err
	}
	if err = m.service.Stop(ctx); err != nil {
		return m.rollback(ctx, &op, target, backup, err)
	}
	data, err := os.ReadFile(candidate)
	if err == nil {
		err = atomicFile(target, data, 0755)
	}
	if err == nil {
		err = m.phase(&op, "restarting")
	}
	if err == nil {
		err = m.service.Start(ctx)
	}
	if err == nil {
		err = m.waitHealthy(ctx, op.HealthURL, op.TargetVersion, op.OldPID)
	}
	if err != nil {
		return m.rollback(ctx, &op, target, backup, err)
	}
	op.Error = ""
	return m.phase(&op, "succeeded")
}
func (m *Manager) waitHealthy(ctx context.Context, endpoint, version string, oldPID int) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var last error
	for {
		pid, err := m.service.Running(ctx)
		if err == nil && pid > 0 && pid != oldPID {
			err = m.service.Managed(ctx, pid)
			if err == nil {
				err = healthy(ctx, endpoint, version)
			}
		} else if err == nil {
			err = fmt.Errorf("new service process not running")
		}
		if err == nil {
			return nil
		}
		last = err
		select {
		case <-ctx.Done():
			return fmt.Errorf("service startup verification: %w", last)
		case <-time.After(250 * time.Millisecond):
		}
	}
}
func (m *Manager) rollback(ctx context.Context, op *Operation, target, backup string, cause error) error {
	// Use a fresh deadline even if installation exhausted its context.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	op.Error = cause.Error()
	if err := m.phase(op, "recovering"); err != nil {
		return err
	}
	s, err := os.Lstat(backup)
	if err != nil || !s.Mode().IsRegular() {
		return fmt.Errorf("rollback backup unavailable")
	}
	if err = verifyVersion(ctx, backup, op.PreviousVersion); err != nil {
		return fmt.Errorf("invalid rollback binary: %w", err)
	}
	b, err := os.ReadFile(backup)
	if err != nil {
		return err
	}
	if err := m.service.Stop(ctx); err != nil {
		return fmt.Errorf("update failed (%v); rollback stop failed: %w", cause, err)
	}
	if err = atomicFile(target, b, 0755); err != nil {
		return fmt.Errorf("restore backup: %w", err)
	}
	if err = m.service.Start(ctx); err != nil {
		return fmt.Errorf("restart previous service: %w", err)
	}
	if err = m.waitHealthy(ctx, op.HealthURL, op.PreviousVersion, 0); err != nil {
		return fmt.Errorf("verify rollback: %w", err)
	}
	return m.phase(op, "rolled_back")
}
