package update

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type fakeReleases struct {
	r         Release
	data      []byte
	err       error
	downloads int
}

func (f *fakeReleases) Latest(context.Context, string, string) (Release, error) { return f.r, f.err }
func (f *fakeReleases) Download(_ context.Context, _ Release, w io.Writer) error {
	f.downloads++
	_, err := w.Write(f.data)
	return err
}

type fakeService struct {
	stops, starts, launches              int
	firstStartErr, stopErr, errorManaged error
	ready                                bool
	root                                 string
	pid                                  int
}

func (f *fakeService) Managed(context.Context, int) error { return f.errorManaged }
func (f *fakeService) Stop(context.Context) error {
	f.stops++
	if f.stopErr != nil {
		return f.stopErr
	}
	f.pid = 0
	return nil
}
func (f *fakeService) Start(context.Context) error {
	f.starts++
	if f.starts == 1 && f.firstStartErr != nil {
		return f.firstStartErr
	}
	f.pid = 12345 + f.starts
	return nil
}
func (f *fakeService) Running(context.Context) (int, error) { return f.pid, nil }
func (f *fakeService) Launch(_ context.Context, _ string, id string) error {
	f.launches++
	if f.ready {
		return os.WriteFile(filepath.Join(f.root, id, "ready"), []byte("ready"), 0600)
	}
	return nil
}
func (f *fakeService) Cleanup(context.Context, string) error { return nil }
func testManager(t *testing.T) (*Manager, *fakeReleases, *fakeService) {
	t.Helper()
	home := t.TempDir()
	root := filepath.Join(home, ".agentmate", "updates")
	if err := privateDir(root); err != nil {
		t.Fatal(err)
	}
	r := &fakeReleases{r: Release{Version: "2.0.0", Archive: "agentmate-v2.0.0-linux-amd64.tar.gz", SHA256: strings.Repeat("a", 64), Commit: strings.Repeat("b", 40)}}
	s := &fakeService{root: root, ready: true, pid: 42}
	m := &Manager{home: home, root: root, version: "1.0.0", osName: runtime.GOOS, arch: runtime.GOARCH, releases: r, service: s, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), view: View{CurrentVersion: "1.0.0"}, managedCheck: func(context.Context) error { return nil }}
	return m, r, s
}
func TestCheckAndReservations(t *testing.T) {
	m, r, _ := testManager(t)
	ctx := context.Background()
	if _, _, err := m.Start(ctx, "2.0.0"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	v, err := m.Check(ctx)
	if err != nil || !v.Available || !v.CanUpgrade {
		t.Fatal(v, err)
	}
	r.err = fmt.Errorf("network down")
	v, err = m.Check(ctx)
	if err == nil || v.Latest == nil || v.CheckError == "" || v.Available {
		t.Fatal(v, err)
	}
	if _, _, err = m.Start(ctx, "2.0.0"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	r.err = nil
	m.Check(ctx)
	r.r.Version = "3.0.0"
	if _, _, err = m.Start(ctx, "2.0.0"); !errors.Is(err, ErrConflict) {
		t.Fatal("changed release", err)
	}
	m.Check(ctx)
	m.managedCheck = func(context.Context) error { return fmt.Errorf("manual daemon") }
	if _, _, err = m.Start(ctx, "3.0.0"); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
}
func TestPreparationFailureDoesNotStopDaemon(t *testing.T) {
	m, r, s := testManager(t)
	m.Check(context.Background())
	job, activate, err := m.Start(context.Background(), "2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = m.Start(context.Background(), "2.0.0"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	// Disconnecting the HTTP request has no bearing on the accepted task.
	activate()
	deadline := time.Now().Add(3 * time.Second)
	for {
		op, e := m.read()
		if e != nil {
			t.Fatal(e)
		}
		if op.Phase == "failed" {
			if op.ID != job.ID || !strings.Contains(op.Error, "SHA256") {
				t.Fatal(op)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("task stalled")
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.tasks.Wait()
	lock, err := acquire(filepath.Join(m.root, "update.lock"))
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
	if s.stops != 0 || s.launches != 0 || r.downloads != 1 {
		t.Fatal("failed preparation changed service")
	}
}

// Exercise extraction, permission protection and actual candidate execution
// together; archive-only tests do not catch a later loss of execute permission.
func TestPreparationRetainsExecutablePermissions(t *testing.T) {
	m, releases, service := testManager(t)
	name, err := archiveName("2.0.0", runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	binary := fixtureBinary(t, "2.0.0")
	root := strings.TrimSuffix(strings.TrimSuffix(name, ".tar.gz"), ".zip")
	var data []byte
	if runtime.GOOS == "windows" {
		var buffer bytes.Buffer
		archive := zip.NewWriter(&buffer)
		file, err := archive.Create(root + "/agentmate.exe")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(binary); err != nil {
			t.Fatal(err)
		}
		if err := archive.Close(); err != nil {
			t.Fatal(err)
		}
		data = buffer.Bytes()
	} else {
		data = tarBytes(t, []archiveEntry{{name: root + "/agentmate", body: string(binary)}})
	}
	releases.data = data
	releases.r = Release{Version: "2.0.0", Archive: name, SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Commit: strings.Repeat("b", 40)}
	id, err := operationID()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(m.root, id)
	if err := privateDir(dir); err != nil {
		t.Fatal(err)
	}
	op := Operation{ID: id, TargetVersion: "2.0.0", PreviousVersion: "1.0.0", Phase: "downloading", Release: releases.r}
	if err := m.prepareFiles(context.Background(), &op); err != nil {
		t.Fatalf("prepare executable candidate: %v", err)
	}
	if op.Phase != "verifying" || !hashPattern.MatchString(op.BinaryHash) {
		t.Fatal("candidate not verified", op.Phase, op.BinaryHash)
	}
	for _, executable := range []string{"candidate", "updater"} {
		path := filepath.Join(dir, executable+exeSuffix(runtime.GOOS))
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0700 {
			t.Fatalf("%s mode = %o; want private executable 0700", executable, info.Mode().Perm())
		}
	}
	if service.stops != 0 || service.starts != 0 || service.launches != 0 {
		t.Fatal("preparation changed the running service")
	}
}
func TestLivePreparePublishedCandidate(t *testing.T) {
	if os.Getenv("AGENTMATE_UPDATE_LIVE") != "1" {
		t.Skip("set AGENTMATE_UPDATE_LIVE=1 for read-only published candidate preparation")
	}
	m, _, runningService := testManager(t)
	m.releases = NewRepositoryClient()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	release, err := m.releases.Latest(ctx, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	id, err := operationID()
	if err != nil {
		t.Fatal(err)
	}
	if err := privateDir(filepath.Join(m.root, id)); err != nil {
		t.Fatal(err)
	}
	op := Operation{ID: id, TargetVersion: release.Version, PreviousVersion: m.version, Phase: "downloading", Release: release}
	if err := m.prepareFiles(ctx, &op); err != nil {
		t.Fatal(err)
	}
	if !hashPattern.MatchString(op.BinaryHash) {
		t.Fatal("candidate hash missing")
	}
	if runningService.stops != 0 || runningService.launches != 0 {
		t.Fatal("read-only preparation changed the service")
	}
	t.Logf("downloaded, extracted and executed published %s candidate", release.Version)
}

func TestInterruptedDownloadRecovery(t *testing.T) {
	m, _, _ := testManager(t)
	id, _ := operationID()
	op := Operation{ID: id, TargetVersion: "2.0.0", Phase: "downloading"}
	m.write(op)
	lock, err := acquire(filepath.Join(m.root, "update.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.reconcile(true); err != nil {
		t.Fatal(err)
	}
	got, _ := m.read()
	if got.Phase != "downloading" {
		t.Fatal("live transaction recovered")
	}
	lock.Close()
	if err = m.reconcile(true); err != nil {
		t.Fatal(err)
	}
	got, _ = m.read()
	if got.Phase != "failed" {
		t.Fatal(got)
	}
}
func TestCrossProcessLock(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "lock")
	a, e := acquire(p)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = acquire(p); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	a.Close()
	b, e := acquire(p)
	if e != nil {
		t.Fatal(e)
	}
	b.Close()
}
func prepared(t *testing.T) (*Manager, *fakeService, Operation, string) {
	t.Helper()
	m, _, s := testManager(t)
	id, _ := operationID()
	dir := filepath.Join(m.root, id)
	privateDir(dir)
	target := installedPath(m.home, m.osName)
	privateDir(filepath.Dir(target))
	old := fixtureBinary(t, "1.0.0")
	candidate := fixtureBinary(t, "2.0.0")
	os.WriteFile(target, old, 0755)
	p := filepath.Join(dir, "candidate"+exeSuffix(m.osName))
	os.WriteFile(p, candidate, 0700)
	h, _ := fileHash(p)
	op := Operation{ID: id, TargetVersion: "2.0.0", PreviousVersion: "1.0.0", Phase: "verifying", BinaryHash: h, OldPID: 42}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := os.ReadFile(target)
		v := fixtureVersion(b)
		fmt.Fprintf(w, `{"status":"ok","version":%q}`, v)
	}))
	t.Cleanup(srv.Close)
	op.HealthURL = srv.URL
	m.write(op)
	return m, s, op, target
}
func TestApplySuccessAndRollback(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run(fmt.Sprint(rollback), func(t *testing.T) {
			m, s, op, target := prepared(t)
			if rollback {
				s.firstStartErr = fmt.Errorf("start failed")
			}
			if err := m.apply(context.Background(), op); err != nil {
				t.Fatal(err)
			}
			got, _ := m.read()
			want := "succeeded"
			version := "2.0.0"
			if rollback {
				want = "rolled_back"
				version = "1.0.0"
			}
			if got.Phase != want {
				t.Fatal(got)
			}
			b, _ := os.ReadFile(target)
			if fixtureVersion(b) != version {
				t.Fatal("wrong installed binary")
			}
			backup, _ := os.ReadFile(filepath.Join(m.root, "previous"+exeSuffix(m.osName)))
			if fixtureVersion(backup) != "1.0.0" {
				t.Fatal("backup missing")
			}
			if rollback && s.starts != 2 {
				t.Fatal("rollback did not restart")
			}
		})
	}
}
func TestChangedCandidateAndFailedRollback(t *testing.T) {
	m, s, op, target := prepared(t)
	os.WriteFile(filepath.Join(m.root, op.ID, "candidate"+exeSuffix(m.osName)), []byte("tampered"), 0700)
	if err := m.apply(context.Background(), op); err == nil || s.stops != 0 {
		t.Fatal("tampered candidate stopped service")
	}
	b, _ := os.ReadFile(target)
	if fixtureVersion(b) != "1.0.0" {
		t.Fatal("old binary changed")
	}
	m, s, op, _ = prepared(t)
	s.stopErr = fmt.Errorf("cannot stop")
	if err := m.apply(context.Background(), op); err == nil {
		t.Fatal("rollback failure accepted")
	}
	got, _ := m.read()
	if got.Phase != "failed" || !strings.Contains(got.Error, "rollback") {
		t.Fatal(got)
	}
}
func TestInterruptedInstallRestoresBackup(t *testing.T) {
	m, _, op, target := prepared(t)
	backup := filepath.Join(m.root, "previous"+exeSuffix(m.osName))
	os.WriteFile(backup, fixtureBinary(t, "1.0.0"), 0700)
	os.WriteFile(target, fixtureBinary(t, "2.0.0"), 0755)
	op.Phase = "recovering"
	if err := m.apply(context.Background(), op); err != nil {
		t.Fatal(err)
	}
	got, _ := m.read()
	if got.Phase != "rolled_back" {
		t.Fatal(got)
	}
}
func TestVersionAndHealthGuards(t *testing.T) {
	if runtime.GOOS != "windows" {
		p := filepath.Join(t.TempDir(), "bad-version")
		os.WriteFile(p, []byte("#!/bin/sh\necho 9.0.0\n"), 0700)
		if verifyVersion(context.Background(), p, "2.0.0") == nil {
			t.Fatal("wrong version accepted")
		}
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"status":"ok","version":"1.0.0"}`) }))
	defer s.Close()
	if healthy(context.Background(), s.URL, "2.0.0") == nil {
		t.Fatal("wrong health accepted")
	}
	for _, tc := range []struct{ in, want string }{{"0.0.0.0:8765", "http://127.0.0.1:8765/healthz"}, {"[::]:8765", "http://[::1]:8765/healthz"}} {
		got, err := healthURL(tc.in)
		if err != nil || got != tc.want {
			t.Fatal(got, err)
		}
	}
}

func TestUpgradePreservesUserConfiguration(t *testing.T) {
	m, _, op, _ := prepared(t)
	files := map[string][]byte{filepath.Join(m.home, ".agentmate", "config.json"): []byte(`{"listen":"127.0.0.1:9000","sources":["keep"]}`), filepath.Join(m.home, ".agentmate", "server.json"): []byte("private access configuration"), filepath.Join(m.home, ".codex", "hooks.json"): []byte("unrelated user hooks")}
	for p, b := range files {
		os.MkdirAll(filepath.Dir(p), 0700)
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.apply(context.Background(), op); err != nil {
		t.Fatal(err)
	}
	for p, b := range files {
		got, err := os.ReadFile(p)
		if err != nil || string(got) != string(b) {
			t.Fatalf("changed user file %s: %v", p, err)
		}
	}
}
func TestRecoveryHandoffAndCleanup(t *testing.T) {
	m, _, s := testManager(t)
	id, _ := operationID()
	dir := filepath.Join(m.root, id)
	privateDir(dir)
	os.WriteFile(filepath.Join(dir, "updater"+exeSuffix(m.osName)), []byte("helper fixture"), 0700)
	op := Operation{ID: id, TargetVersion: "2.0.0", PreviousVersion: "1.0.0", Phase: "restarting"}
	m.write(op)
	if err := m.reconcile(true); err != nil {
		t.Fatal(err)
	}
	got, _ := m.read()
	if got.Phase != "recovering" || s.launches != 1 {
		t.Fatal(got, s.launches)
	}
	op.Phase = "rolled_back"
	m.write(op)
	if err := m.reconcile(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("completed artifacts retained")
	}
	got, _ = m.read()
	if got == nil || got.Phase != "rolled_back" {
		t.Fatal("result removed during cleanup")
	}
}
