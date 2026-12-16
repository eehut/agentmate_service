package update

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"agentmate/internal/securestore"
)

var ErrConflict = errors.New("update conflict")
var ErrUnsupported = errors.New("automatic update unsupported")

const releaseCheckTimeout = 45 * time.Second

// ActionWriteTimeout allows for sequential release resolution, local service
// verification, and writing the response before the updater is activated.
const ActionWriteTimeout = releaseCheckTimeout + commandTimeout + 10*time.Second

type Operation struct {
	Deferred        bool      `json:"deferred,omitempty"`
	ID              string    `json:"id"`
	TargetVersion   string    `json:"target_version"`
	PreviousVersion string    `json:"previous_version"`
	Phase           string    `json:"phase"`
	StartedAt       time.Time `json:"started_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	Error           string    `json:"error,omitempty"`
	Release         Release   `json:"release"`
	BinaryHash      string    `json:"binary_hash,omitempty"`
	HealthURL       string    `json:"-"`
	OldPID          int       `json:"-"`
}

// journal includes private handoff fields, which never appear in API responses.
type journal struct {
	Operation
	Health string `json:"health_url"`
	PID    int    `json:"old_pid"`
}

type View struct {
	Policy            *Policy    `json:"policy,omitempty"`
	CurrentVersion    string     `json:"current_version"`
	Platform          string     `json:"platform"`
	CheckedAt         *time.Time `json:"checked_at,omitempty"`
	Latest            *Release   `json:"latest,omitempty"`
	Available         bool       `json:"available"`
	CanUpgrade        bool       `json:"can_upgrade"`
	ManagedPending    bool       `json:"managed_check_pending,omitempty"`
	UnsupportedReason string     `json:"unsupported_reason,omitempty"`
	CheckError        string     `json:"check_error,omitempty"`
	Operation         *Operation `json:"operation,omitempty"`
}

type Service interface {
	Managed(context.Context, int) error
	Stop(context.Context) error
	Start(context.Context) error
	Running(context.Context) (int, error)
	Launch(context.Context, string, string) error
	Cleanup(context.Context, string) error
}

type Manager struct {
	// Transactions and recovery are exclusive. Status readers only need
	// mu, which is never held for network requests or service commands.
	transaction                               sync.Mutex
	mu                                        sync.Mutex
	probe                                     *managedProbe
	tasks                                     sync.WaitGroup
	home, root, version, osName, arch, health string
	releases                                  Releases
	service                                   Service
	logger                                    *slog.Logger
	view                                      View
	cleanedID                                 string
	managedCheck                              func(context.Context) error
}

func New(home, current, listen string, logger *slog.Logger) (*Manager, error) {
	if !filepath.IsAbs(home) {
		return nil, fmt.Errorf("update home must be absolute")
	}
	health, err := healthURL(listen)
	if err != nil {
		return nil, err
	}
	target := installedPath(home, runtime.GOOS)
	m := &Manager{home: home, root: filepath.Join(home, ".agentmate", "updates"), version: current, osName: runtime.GOOS, arch: runtime.GOARCH, health: health, releases: NewRepositoryClient(), service: newPlatform(home, target), logger: logger}
	m.view = View{CurrentVersion: current, Platform: runtime.GOOS + "/" + runtime.GOARCH}
	if err = privateDir(m.root); err != nil {
		return nil, err
	}
	if err = m.reconcile(true); err != nil {
		return nil, err
	}
	m.loadPolicy()
	return m, nil
}

func samePath(a, b string) bool {
	x, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	y, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(x, y)
	}
	return x == y
}
func installedPath(home, osName string) string {
	p := filepath.Join(home, ".agentmate", "bin", "agentmate")
	if osName == "windows" {
		p += ".exe"
	}
	return p
}
func healthURL(listen string) (string, error) {
	u, err := url.Parse("http://" + listen)
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("invalid update health address")
	}
	host := u.Hostname()
	if host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
		if u.Hostname() == "::" {
			host = "[::1]"
		}
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "http://" + host + ":" + u.Port() + "/healthz", nil
}
func privateDir(p string) error {
	if err := os.MkdirAll(p, 0700); err != nil {
		return err
	}
	s, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !s.IsDir() || s.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("update directory must not be a symlink")
	}
	return securestore.Protect(p, true)
}
func active(p string) bool { return p != "succeeded" && p != "rolled_back" && p != "failed" }

var idPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func operationID() (string, error) {
	var b [16]byte
	_, err := rand.Read(b[:])
	return hex.EncodeToString(b[:]), err
}

func (m *Manager) read() (*Operation, error) {
	p := filepath.Join(m.root, "state.json")
	s, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !s.Mode().IsRegular() || s.Size() > 64<<10 {
		return nil, fmt.Errorf("invalid update journal")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var j journal
	if err = json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("read update journal: %w", err)
	}
	if !idPattern.MatchString(j.ID) || !stable.MatchString(j.TargetVersion) {
		return nil, fmt.Errorf("invalid update journal identity")
	}
	j.HealthURL = j.Health
	j.OldPID = j.PID
	return &j.Operation, nil
}
func (m *Manager) write(op Operation) error {
	op.UpdatedAt = time.Now()
	b, err := json.Marshal(journal{Operation: op, Health: op.HealthURL, PID: op.OldPID})
	if err != nil {
		return err
	}
	return atomicFile(filepath.Join(m.root, "state.json"), b, 0600)
}
func atomicFile(p string, b []byte, mode os.FileMode) error {
	if s, e := os.Lstat(p); e == nil && !s.Mode().IsRegular() {
		return fmt.Errorf("destination is not a regular file")
	} else if e != nil && !os.IsNotExist(e) {
		return e
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".update-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = securestore.Protect(tmp, false); err == nil && runtime.GOOS != "windows" {
		err = f.Chmod(mode)
	}
	if err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err != nil {
		return err
	}
	if ce != nil {
		return ce
	}
	if err = replace(tmp, p); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		dir, err := os.Open(filepath.Dir(p))
		if err != nil {
			return err
		}
		defer dir.Close()
		return dir.Sync()
	}
	return nil
}
func (m *Manager) managed(ctx context.Context) error {
	if m.managedCheck != nil {
		return m.managedCheck(ctx)
	}
	exe, err := os.Executable()
	target := installedPath(m.home, m.osName)
	info, statErr := os.Lstat(target)
	if err != nil || statErr != nil || !info.Mode().IsRegular() || !samePath(exe, target) {
		return fmt.Errorf("run the official user-installed service to enable automatic upgrades")
	}
	return m.service.Managed(ctx, os.Getpid())
}

// Reconcile only when no preparation or updater owns the cross-process lock.
func (m *Manager) reconcile(startup bool) error {
	lock, err := acquire(filepath.Join(m.root, "update.lock"))
	if errors.Is(err, ErrConflict) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	op, err := m.read()
	if err != nil || op == nil {
		return err
	}
	if active(op.Phase) {
		if !startup && time.Since(op.UpdatedAt) < 20*time.Second {
			return nil
		}
		if op.Phase == "installing" || op.Phase == "restarting" || op.Phase == "recovering" {
			op.Phase = "recovering"
			if err = m.write(*op); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err = m.service.Cleanup(ctx, op.ID); err != nil {
				return err
			}
			return m.launch(ctx, *op)
		}
		op.Phase = "failed"
		op.Error = "update interrupted before completion"
		if err = m.write(*op); err != nil {
			return err
		}
	}
	if m.cleanedID == op.ID {
		return nil
	}
	timeout := 5 * time.Second
	if m.osName == "windows" {
		timeout = commandTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err = m.service.Cleanup(ctx, op.ID); err != nil {
		return err
	}
	if err = os.RemoveAll(filepath.Join(m.root, op.ID)); err != nil {
		return err
	}
	m.cleanedID = op.ID
	return nil
}
func (m *Manager) launch(ctx context.Context, op Operation) error {
	dir := filepath.Join(m.root, op.ID)
	// Remove an obsolete readiness marker when resuming a crashed updater.
	if err := os.Remove(filepath.Join(dir, "ready")); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := m.service.Launch(ctx, filepath.Join(dir, "updater"+exeSuffix(m.osName)), op.ID); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		if s, err := os.Lstat(filepath.Join(dir, "ready")); err == nil && s.Mode().IsRegular() {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("updater did not acknowledge handoff")
		case <-time.After(100 * time.Millisecond):
		}
	}
}
func (m *Manager) currentView() View {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.view
}

func (m *Manager) snapshot(ctx context.Context, mode probeMode) View {
	v := m.currentView()
	op, err := m.read()
	if err != nil {
		v.UnsupportedReason = err.Error()
		return v
	}
	v.Operation = op
	if op != nil && active(op.Phase) {
		return v
	}
	v.ManagedPending, err = m.managedStatus(ctx, mode)
	if err != nil {
		v.UnsupportedReason = err.Error()
	}
	v.CanUpgrade = v.Available && v.CheckError == "" && err == nil && !v.ManagedPending
	return v
}

func (m *Manager) Snapshot() View {
	// A busy transaction already owns the journal. Pollers can still read
	// its last atomic replacement without waiting for the writer.
	if m.transaction.TryLock() {
		err := m.reconcile(false)
		m.transaction.Unlock()
		if err != nil {
			m.logger.Debug("update recovery deferred", "error", err)
		}
	}
	return m.snapshot(context.Background(), probePoll)
}

func (m *Manager) Check(ctx context.Context) (View, error) {
	m.transaction.Lock()
	defer m.transaction.Unlock()
	lock, err := acquire(filepath.Join(m.root, "update.lock"))
	if err != nil {
		return m.currentView(), err
	}
	defer lock.Close()
	op, err := m.read()
	if err != nil {
		return m.currentView(), err
	}
	if op != nil && active(op.Phase) {
		return m.currentView(), fmt.Errorf("%w: upgrade recovery required", ErrConflict)
	}
	err = m.check(ctx)
	return m.snapshot(ctx, probeCheck), err
}

func (m *Manager) check(ctx context.Context) error {
	// Resolving a release requires four sequential metadata requests. Allow
	// enough time for a slow but healthy origin while honoring caller cancellation.
	ctx, cancel := context.WithTimeout(ctx, releaseCheckTimeout)
	defer cancel()
	r, err := m.releases.Latest(ctx, m.osName, m.arch)
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.view.CheckedAt = &now
	if err == nil {
		var n int
		n, err = CompareStable(r.Version, m.version)
		if err == nil {
			m.view.Latest = &r
			m.view.Available = n > 0
			m.view.CheckError = ""
			return nil
		}
	}
	m.view.CheckError = err.Error()
	m.view.Available = false
	return err
}

// Start reserves the transaction. The caller must invoke activate only after flushing HTTP 202.
func (m *Manager) Start(ctx context.Context, target string) (Operation, func(), error) {
	return m.StartWhen(ctx, target, nil)
}

func (m *Manager) StartWhen(ctx context.Context, target string, allowed func() bool) (Operation, func(), error) {
	m.transaction.Lock()
	defer m.transaction.Unlock()
	lock, err := acquire(filepath.Join(m.root, "update.lock"))
	if err != nil {
		return Operation{}, nil, err
	}
	fail := func(e error) (Operation, func(), error) { lock.Close(); return Operation{}, nil, e }
	op, err := m.read()
	if err != nil {
		return fail(err)
	}
	if op != nil && active(op.Phase) {
		return fail(fmt.Errorf("%w: upgrade recovery required", ErrConflict))
	}
	v := m.currentView()
	if v.CheckError != "" || v.Latest == nil || v.Latest.Version != target || !v.Available {
		return fail(fmt.Errorf("%w: check the latest stable release first", ErrConflict))
	}
	previous := *v.Latest
	if err = m.check(ctx); err != nil {
		return fail(err)
	}
	v = m.currentView()
	if !v.Available || *v.Latest != previous {
		return fail(fmt.Errorf("%w: release changed; check again", ErrConflict))
	}
	// Never authorize an upgrade using the panel's cached result.
	if _, err = m.managedStatus(ctx, probeUpgrade); err != nil {
		return fail(fmt.Errorf("%w: %w", ErrUnsupported, err))
	}
	if err = ctx.Err(); err != nil {
		return fail(err)
	}
	id, err := operationID()
	if err != nil {
		return fail(err)
	}
	job := Operation{ID: id, TargetVersion: target, PreviousVersion: m.version, Phase: "downloading", StartedAt: time.Now(), UpdatedAt: time.Now(), Release: previous, HealthURL: m.health, OldPID: os.Getpid()}
	if err = privateDir(filepath.Join(m.root, id)); err != nil {
		return fail(err)
	}
	if err = m.write(job); err != nil {
		return fail(err)
	}
	m.logger.Info("service update accepted", "version", target, "phase", job.Phase)
	gate := make(chan struct{})
	var once sync.Once
	m.tasks.Add(1)
	go func() {
		defer m.tasks.Done()
		defer lock.Close()
		select {
		case <-gate:
		case <-time.After(10 * time.Second):
			job.Phase = "failed"
			job.Error = "upgrade response was not acknowledged"
			_ = m.write(job)
			return
		}
		m.prepare(job, allowed)
	}()
	return job, func() { once.Do(func() { close(gate) }) }, nil
}
func (m *Manager) prepare(op Operation, allowed func() bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	err := m.prepareFiles(ctx, &op)
	if err == nil && allowed != nil && !allowed() {
		op.Deferred = true
		err = errors.New("automatic upgrade deferred: no longer idle or enabled")
	}
	if err == nil {
		err = m.launch(ctx, op)
	}
	if err != nil {
		op.Phase = "failed"
		op.Error = err.Error()
		if e := m.write(op); e != nil {
			m.logger.Error("update result save failed", "error", e)
		}
		m.logger.Warn("service update failed", "version", op.TargetVersion, "error", err)
	}
}
func exeSuffix(osName string) string {
	if osName == "windows" {
		return ".exe"
	}
	return ""
}
func (m *Manager) prepareFiles(ctx context.Context, op *Operation) error {
	dir := filepath.Join(m.root, op.ID)
	archive := filepath.Join(dir, "package")
	f, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = securestore.Protect(archive, false); err == nil {
		err = m.releases.Download(ctx, op.Release, f)
	}
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err != nil {
		return err
	}
	if ce != nil {
		return ce
	}
	op.Phase = "verifying"
	if err = m.write(*op); err != nil {
		return err
	}
	candidate := filepath.Join(dir, "candidate"+exeSuffix(m.osName))
	if err = extract(archive, candidate, op.Release, m.osName); err != nil {
		return err
	}
	if err = securestore.ProtectExecutable(candidate); err != nil {
		return err
	}
	if err = verifyVersion(ctx, candidate, op.TargetVersion); err != nil {
		return err
	}
	op.BinaryHash, err = fileHash(candidate)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	if err = atomicFile(filepath.Join(dir, "updater"+exeSuffix(m.osName)), b, 0700); err != nil {
		return err
	}
	return m.write(*op)
}
func verifyVersion(ctx context.Context, exe, v string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := backgroundCommand(ctx, exe, "version").Output()
	if err != nil {
		return fmt.Errorf("candidate version check: %w", err)
	}
	if strings.TrimSpace(string(out)) != v {
		return fmt.Errorf("candidate version mismatch")
	}
	return nil
}
func healthy(ctx context.Context, endpoint, version string) error {
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return fmt.Errorf("health redirect rejected") }}
	defer client.CloseIdleConnections()
	r, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var body struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("health HTTP %d", resp.StatusCode)
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body); err != nil {
		return err
	}
	if body.Status != "ok" || body.Version != version {
		return fmt.Errorf("unexpected running version")
	}
	return nil
}
