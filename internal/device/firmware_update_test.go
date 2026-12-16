package device

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"agentmate/internal/firmware"
)

type firmwareStub struct {
	latest   func(context.Context, string) (firmware.Release, error)
	download func(context.Context, firmware.Release, func(int)) ([]byte, error)
}

func (s firmwareStub) Latest(ctx context.Context, model string) (firmware.Release, error) {
	return s.latest(ctx, model)
}
func (s firmwareStub) Download(ctx context.Context, r firmware.Release, p func(int)) ([]byte, error) {
	return s.download(ctx, r, p)
}

func firmwareFixture(t *testing.T) (*Manager, *connection, *fakePort, firmware.Release, []byte) {
	t.Helper()
	m, c, p := upgradeFixture(t)
	image := testFirmware(1300)
	parsed, err := ParseFirmware(image)
	if err != nil {
		t.Fatal(err)
	}
	r := firmware.Release{Model: "AGM-C3", Version: parsed.Version, Commit: strings.Repeat("a", 40), Filename: "agentmate-AGM-C3-" + parsed.Version + ".bin", SHA256: parsed.SHA256, Size: len(image), NotesURL: "https://git.eehut.com/notes"}
	m.firmwareReleases = firmwareStub{latest: func(context.Context, string) (firmware.Release, error) { return r, nil }, download: func(_ context.Context, _ firmware.Release, progress func(int)) ([]byte, error) {
		progress(len(image))
		return image, nil
	}}
	return m, c, p, r, image
}

func TestFirmwareCheckCachingAndVersionPolicy(t *testing.T) {
	m, c, _, release, _ := firmwareFixture(t)
	id := c.status.DeviceID
	initial, err := m.FirmwareUpdate(id)
	if err != nil || !initial.CanCheck || initial.CanUpgrade || initial.CheckedAt != nil {
		t.Fatal(initial, err)
	}
	for _, version := range []string{"v2.1", "v2.2", "v2.3"} {
		c.status.Firmware = version
		view, err := m.CheckFirmware(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		newer := version == "v2.1"
		if view.Available != newer || view.CanUpgrade != newer || view.Latest.Version != release.Version {
			t.Fatal(view)
		}
		if !newer {
			if _, err := m.UpgradeLatest(id, release.Version); !errors.Is(err, ErrConflict) {
				t.Fatal("allowed same version or downgrade", err)
			}
		}
	}
	c.status.Firmware = "v2.1"
	view, _ := m.CheckFirmware(context.Background(), id)
	view.Latest.Version = "v99.0"
	*view.CheckedAt = time.Time{}
	cached, _ := m.FirmwareUpdate(id)
	if cached.Latest.Version != release.Version || cached.CheckedAt.IsZero() {
		t.Fatal("mutable snapshot aliases cache")
	}
	c.status.OTA = nil
	cached, _ = m.FirmwareUpdate(id)
	if cached.CanUpgrade || !cached.Available || cached.UnsupportedReason == "" {
		t.Fatal("legacy firmware enabled OTA", cached)
	}
	c.status.OTA = &OTAStatus{State: "IDLE", MaxImageSize: 1000}
	cached, _ = m.FirmwareUpdate(id)
	if cached.CanUpgrade || !cached.Available || cached.UnsupportedReason != "published firmware exceeds device capacity" {
		t.Fatal("capacity guard missing", cached)
	}
	c.status.OTA.MaxImageSize = 1703936
	c.status.State = "offline"
	cached, _ = m.FirmwareUpdate(id)
	if cached.CanUpgrade || !cached.Available {
		t.Fatal("offline upgrade enabled", cached)
	}
	c.status.State = "online"
	m.firmwareReleases = firmwareStub{latest: func(context.Context, string) (firmware.Release, error) {
		return firmware.Release{}, errors.New("network unavailable")
	}}
	view, err = m.CheckFirmware(context.Background(), id)
	if err == nil || view.Latest != nil || view.CanUpgrade || view.CheckError == "" {
		t.Fatal("stale release remained usable", view, err)
	}
	m.firmwareReleases = firmwareStub{latest: func(context.Context, string) (firmware.Release, error) {
		return firmware.Release{}, firmware.ErrNoRelease
	}}
	view, err = m.CheckFirmware(context.Background(), id)
	if err != nil || !view.NoRelease || view.Latest != nil {
		t.Fatal(view, err)
	}
}

func TestOnlineFirmwareDownloadKeepsWorkerAliveAndQueuesVerifiedImage(t *testing.T) {
	m, c, p, release, image := firmwareFixture(t)
	id := c.status.DeviceID
	started, finish := make(chan struct{}), make(chan struct{})
	m.firmwareReleases = firmwareStub{latest: func(context.Context, string) (firmware.Release, error) { return release, nil }, download: func(ctx context.Context, _ firmware.Release, progress func(int)) ([]byte, error) {
		close(started)
		select {
		case <-finish:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		progress(len(image))
		return image, nil
	}}
	if _, err := m.UpgradeLatest(id, release.Version); !errors.Is(err, ErrConflict) {
		t.Fatal("unchecked release accepted", err)
	}
	if _, err := m.CheckFirmware(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := m.UpgradeLatest(id, "v2.3"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	op, err := m.UpgradeLatest(id, release.Version)
	if err != nil || op.Phase != "checking_release" {
		t.Fatal(op, err)
	}
	<-started
	if c.status.State != "online" || m.List()[0].State != "upgrading" {
		t.Fatal("download stopped worker or missing task")
	}
	p.answer = func(cmd string) string {
		if strings.HasPrefix(cmd, "AT+PING=") {
			return "+PONG:" + strings.TrimPrefix(cmd, "AT+PING=") + ",0\r\nOK\r\n"
		}
		return "OK\r\n"
	}
	if err := c.ping(); err != nil {
		t.Fatal("heartbeat unavailable during download", err)
	}
	if err := m.Set(id, "rotation", 90); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := m.UpgradeLatest(id, release.Version); !errors.Is(err, ErrConflict) {
		t.Fatal("duplicate download", err)
	}
	close(finish)
	m.downloads.Wait()
	select {
	case j := <-c.jobs:
		if j.firmware == nil || j.firmware.SHA256 != release.SHA256 || j.upgrade.operation.Phase != "queued" {
			t.Fatal("unverified image queued")
		}
		if err := m.CancelUpgrade(id); err != nil {
			t.Fatal(err)
		}
		c.handleJob(j)
	default:
		t.Fatal("verified download was not queued")
	}
	if m.List()[0].Upgrade.Phase != "cancelled" {
		t.Fatal("queued download not cancellable")
	}
}

func TestOnlineFirmwarePreparationFailuresNeverTouchSerial(t *testing.T) {
	for _, mode := range []string{"changed-release", "bad-hash", "bad-version", "download-error", "cancel", "disconnected"} {
		t.Run(mode, func(t *testing.T) {
			m, c, p, r, image := firmwareFixture(t)
			id := c.status.DeviceID
			if _, err := m.CheckFirmware(context.Background(), id); err != nil {
				t.Fatal(err)
			}
			bad := append([]byte(nil), image...)
			m.firmwareReleases = firmwareStub{latest: func(context.Context, string) (firmware.Release, error) {
				copy := r
				if mode == "changed-release" {
					copy.Commit = strings.Repeat("b", 40)
				}
				return copy, nil
			}, download: func(ctx context.Context, _ firmware.Release, progress func(int)) ([]byte, error) {
				switch mode {
				case "cancel":
					m.CancelUpgrade(id)
					return nil, context.Canceled
				case "download-error":
					return nil, errors.New("download interrupted")
				case "bad-hash":
					bad[500] ^= 1
				case "bad-version":
					bad[50] = '3'
				case "disconnected":
					c.cancel()
				}
				progress(len(bad))
				return bad, nil
			}}
			if _, err := m.UpgradeLatest(id, r.Version); err != nil {
				t.Fatal(err)
			}
			m.downloads.Wait()
			view := m.List()[0]
			if view.Upgrade.Phase != "failed" && view.Upgrade.Phase != "cancelled" {
				t.Fatal("failed preparation was queued", view)
			}
			if len(c.jobs) != 0 || len(p.sent) != 0 || c.jobPending {
				t.Fatal("failed download affected serial worker")
			}
			if mode == "changed-release" && view.FirmwareUpdate.CanUpgrade {
				t.Fatal("changed release remained actionable")
			}
		})
	}
}

func TestConcurrentFirmwareChecksAndShutdownDuringDownload(t *testing.T) {
	m, c, _, r, _ := firmwareFixture(t)
	id := c.status.DeviceID
	checking, continueCheck := make(chan struct{}), make(chan struct{})
	m.firmwareReleases = firmwareStub{latest: func(ctx context.Context, _ string) (firmware.Release, error) {
		close(checking)
		select {
		case <-continueCheck:
			return r, nil
		case <-ctx.Done():
			return firmware.Release{}, ctx.Err()
		}
	}}
	doneCheck := make(chan error, 1)
	go func() { _, err := m.CheckFirmware(context.Background(), id); doneCheck <- err }()
	<-checking
	if _, err := m.CheckFirmware(context.Background(), id); !errors.Is(err, ErrConflict) {
		t.Fatal("concurrent check allowed", err)
	}
	close(continueCheck)
	if err := <-doneCheck; err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	m.firmwareReleases = firmwareStub{latest: func(context.Context, string) (firmware.Release, error) { return r, nil }, download: func(ctx context.Context, _ firmware.Release, _ func(int)) ([]byte, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	if _, err := m.UpgradeLatest(id, r.Version); err != nil {
		t.Fatal(err)
	}
	<-started
	m.discover = func([]string) ([]string, error) { return []string{c.port}, nil }
	m.present = m.discover
	ctx, cancel := context.WithCancel(context.Background())
	doneRun := make(chan struct{})
	go func() { defer close(doneRun); m.Run(ctx) }()
	go func() { <-c.ctx.Done(); c.finish() }()
	cancel()
	select {
	case <-doneRun:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not wait for cancelled download")
	}
	if m.List()[0].Upgrade.Phase != "cancelled" {
		t.Fatal("download stuck after shutdown")
	}
}

func TestLivePublishedFirmwareImage(t *testing.T) {
	if os.Getenv("AGENTMATE_FIRMWARE_LIVE") != "1" {
		t.Skip("set AGENTMATE_FIRMWARE_LIVE=1 for read-only published application validation")
	}
	ctx, cancel := context.WithTimeout(context.Background(), firmware.DownloadTimeout)
	defer cancel()
	releases := firmware.NewRepositoryClient()
	r, err := releases.Latest(ctx, "AGM-C3")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("downloading published firmware: version=%s bytes=%d", r.Version, r.Size)
	image, err := releases.Download(ctx, r, nil)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseFirmware(image)
	if err != nil || parsed.Version != r.Version || parsed.SHA256 != r.SHA256 {
		t.Fatalf("published application mismatch: release=%+v error=%v", r, err)
	}
	t.Logf("published application validated without serial access: model=%s version=%s bytes=%d", r.Model, r.Version, len(image))
}

func TestAutoFirmwareNoticeAndIdleGuard(t *testing.T) {
	m, c, _, release, _ := firmwareFixture(t)
	id := c.status.DeviceID
	v, err := m.CheckFirmware(context.Background(), id)
	if err != nil || firmwareNotice(v) != "" {
		t.Fatal("legacy firmware notice", v, err)
	}
	second := c.status
	second.DeviceID = "other"
	second.Firmware = "v3.3"
	shared := m.firmwareView(second)
	if shared.Latest == nil || shared.Available || firmwareNotice(shared) != "-" {
		t.Fatal("model cache", shared)
	}
	shared.Latest.Version = "v3.4"
	shared.Available = true
	if firmwareNotice(shared) != "v3.4" {
		t.Fatal("missing notice")
	}
	if _, err = m.UpgradeWhen(id, release.Version, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	m.downloads.Wait()
	if len(c.jobs) != 0 || c.jobPending || m.MaintenanceBusy() {
		t.Fatal("busy session allowed transfer")
	}
}
