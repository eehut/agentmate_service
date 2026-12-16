package device

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

type testNativeRadio struct {
	scans   atomic.Int32
	scanErr error
	open    func(*nativeBLELink, string) error
}

func (*testNativeRadio) state(context.Context) string { return "powered_on" }
func (r *testNativeRadio) scan(ctx context.Context, started func(), report func(BLEAdvertisement)) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	r.scans.Add(1)
	defer r.scans.Add(-1)
	started()
	<-ctx.Done()
	return nil
}
func (r *testNativeRadio) connect(link *nativeBLELink, address string) error {
	return r.open(link, address)
}

func TestNativeBLEDiscovery(t *testing.T) {
	r := &testNativeRadio{scanErr: errors.New("scan unavailable")}
	c := newNativeBLECentral(r, nil)
	defer c.Close()
	if err := c.SetScan(true); !errors.Is(err, r.scanErr) {
		t.Fatalf("scan failure: %v", err)
	}
	r.scanErr = nil
	for range 2 {
		if err := c.SetScan(true); err != nil {
			t.Fatal(err)
		}
	}
	if r.scans.Load() != 1 {
		t.Fatal("expected exactly one scan")
	}
	ad := manufacturerAdvertisement([]byte{'A', 'M', 2, 7, 1, 2, 3, 4, 5, 6})
	ad.Identifier = "AA:BB:CC:DD:EE:FF"
	ad.Name = "AGM-C3-0506"
	c.report(ad)
	c.report(BLEAdvertisement{Identifier: ad.Identifier, RSSI: -50})
	ads := c.Discoveries()
	if len(ads) != 1 || ads[0].Name != ad.Name || ads[0].RSSI != -50 || ads[0].DeviceIDHint != "010203040506" || !ads[0].PairedFlag || !ads[0].PairingWindowOpen || !ads[0].FactoryMode {
		t.Fatalf("merged discovery: %+v", ads)
	}
	ad.FactoryMode = false
	c.report(ad)
	if c.Discoveries()[0].FactoryMode {
		t.Fatal("stale manufacturer flags")
	}
	ad.LastSeenAt = time.Now().Add(-time.Minute)
	c.ads[ad.Identifier] = ad
	if len(c.Discoveries()) != 0 {
		t.Fatal("stale advertisement retained")
	}
	if err := c.SetScan(false); err != nil || r.scans.Load() != 0 {
		t.Fatalf("stop scan: %v", err)
	}
}

func TestNativeBLELink(t *testing.T) {
	r := &testNativeRadio{open: func(l *nativeBLELink, addr string) error {
		if addr != "AA:BB:CC:DD:EE:FF" {
			return errors.New("unexpected address")
		}
		return l.serve(0, func(_ context.Context, chunk []byte) error { l.notify(chunk); return nil })
	}}
	c := newNativeBLECentral(r, nil)
	defer c.Close()
	if _, err := c.Connect(t.Context(), "invalid"); err == nil {
		t.Fatal("accepted invalid address")
	}
	ctx, cancel := context.WithCancel(t.Context())
	link, err := c.Connect(ctx, "aa:bb:cc:dd:ee:ff")
	cancel() // A connected link outlives the HTTP request that created it.
	if err != nil {
		t.Fatal(err)
	}
	if link.MaxWriteLen() != 20 {
		t.Fatalf("fallback length: %d", link.MaxWriteLen())
	}
	chunk := []byte{0xc0, 1, 2}
	if err := link.WriteChunk(chunk); err != nil {
		t.Fatal(err)
	}
	got, err := link.ReadNotification(time.Now().Add(time.Second))
	if err != nil || !bytes.Equal(got, chunk) {
		t.Fatalf("notification: %v %v", got, err)
	}
	if got, err := link.ReadNotification(time.Now().Add(time.Millisecond)); err != nil || got != nil {
		t.Fatalf("timeout: %v %v", got, err)
	}
	result := make(chan error, 1)
	go func() { _, err := link.ReadNotification(time.Now().Add(time.Minute)); result <- err }()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, io.EOF) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("close did not unblock reader")
	}
	if err := link.WriteChunk(chunk); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write after close: %v", err)
	}
	if err := link.Close(); err != nil {
		t.Fatal(err)
	}
	if c.Supported() || c.AdapterState() != "unsupported" {
		t.Fatal("closed central still available")
	}
}

func TestNativeBLECancelConnect(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := &testNativeRadio{open: func(l *nativeBLELink, _ string) error {
		cancel()
		<-l.ctx.Done()
		return l.ctx.Err()
	}}
	c := newNativeBLECentral(r, nil)
	defer c.Close()
	if _, err := c.Connect(ctx, "AA:BB:CC:DD:EE:FF"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
