package device

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"
)

// Each scan and connection owns its native resources until the method returns.
// This also lets the Windows backend keep a WinRT apartment on one OS thread.
type nativeBLERadio interface {
	state(context.Context) string
	scan(ctx context.Context, started func(), report func(BLEAdvertisement)) error
	connect(link *nativeBLELink, address string) error
}

type nativeBLECentral struct {
	radio      nativeBLERadio
	logger     *slog.Logger
	ctx        context.Context
	cancel     context.CancelFunc
	mu         sync.Mutex
	workers    sync.WaitGroup
	scanCancel context.CancelFunc
	scanDone   chan struct{}

	stateMu      sync.Mutex
	state        string
	stateChecked time.Time

	adMu sync.Mutex
	ads  map[string]BLEAdvertisement
}

func newNativeBLECentral(radio nativeBLERadio, logger *slog.Logger) *nativeBLECentral {
	ctx, cancel := context.WithCancel(context.Background())
	return &nativeBLECentral{radio: radio, logger: logger, ctx: ctx, cancel: cancel, ads: make(map[string]BLEAdvertisement)}
}

func (c *nativeBLECentral) Supported() bool { return c.ctx.Err() == nil }

func (c *nativeBLECentral) AdapterState() string {
	if !c.Supported() {
		return "unsupported"
	}
	// Multiple panels poll the snapshot. Share a short-lived radio query.
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if time.Since(c.stateChecked) >= 3*time.Second {
		ctx, cancel := context.WithTimeout(c.ctx, 1500*time.Millisecond)
		defer cancel()
		c.state = c.radio.state(ctx)
		c.stateChecked = time.Now()
	}
	return c.state
}

func (c *nativeBLECentral) SetScan(active bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.Supported() {
		return ErrUnsupported
	}
	if c.scanCancel != nil {
		if active {
			select {
			case <-c.scanDone:
			default:
				return nil
			}
		}
		c.scanCancel()
		<-c.scanDone
		c.scanCancel = nil
	}
	if !active {
		return nil
	}
	ctx, cancel := context.WithCancel(c.ctx)
	started, done := make(chan struct{}), make(chan struct{})
	c.scanCancel, c.scanDone = cancel, done
	var scanErr error
	c.workers.Go(func() {
		defer close(done)
		scanErr = c.radio.scan(ctx, func() { close(started) }, c.report)
		if scanErr != nil && ctx.Err() == nil && c.logger != nil {
			c.logger.Debug("Bluetooth discovery stopped", "error", scanErr)
		}
	})
	select {
	case <-started:
		return nil
	case <-done:
		cancel()
		return scanErr
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(3 * time.Second):
		cancel()
		return context.DeadlineExceeded
	}
}

// BlueZ and WinRT expose the company ID separately from the manufacturer payload.
func manufacturerAdvertisement(data []byte) BLEAdvertisement {
	var ad BLEAdvertisement
	ad.DeviceIDHint, ad.PairedFlag, ad.PairingWindowOpen, ad.FactoryMode, _ = ParseManufacturerData(append([]byte{0xff, 0xff}, data...))
	return ad
}

func (c *nativeBLECentral) report(ad BLEAdvertisement) {
	c.adMu.Lock()
	defer c.adMu.Unlock()
	// Windows delivers the service advertisement and scan response separately.
	// A later service-only packet must not clear the name or pairing flags.
	if old, ok := c.ads[ad.Identifier]; ok && time.Since(old.LastSeenAt) < 45*time.Second {
		if ad.Name == "" {
			ad.Name = old.Name
		}
		if ad.DeviceIDHint == "" {
			ad.DeviceIDHint, ad.PairedFlag, ad.PairingWindowOpen, ad.FactoryMode = old.DeviceIDHint, old.PairedFlag, old.PairingWindowOpen, old.FactoryMode
		}
	}
	ad.LastSeenAt = time.Now()
	c.ads[ad.Identifier] = ad
}

func (c *nativeBLECentral) Discoveries() []BLEAdvertisement {
	c.adMu.Lock()
	defer c.adMu.Unlock()
	var out []BLEAdvertisement
	for key, ad := range c.ads {
		if time.Since(ad.LastSeenAt) > 45*time.Second {
			delete(c.ads, key)
			continue
		}
		out = append(out, ad)
	}
	return out
}

func (c *nativeBLECentral) Connect(ctx context.Context, identifier string) (BLELink, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	address, err := net.ParseMAC(identifier)
	if err != nil || len(address) != 6 {
		return nil, errors.New("invalid Bluetooth address")
	}
	c.mu.Lock()
	if !c.Supported() {
		c.mu.Unlock()
		return nil, ErrUnsupported
	}
	linkCtx, cancel := context.WithCancel(c.ctx)
	l := &nativeBLELink{
		ctx: linkCtx, cancel: cancel,
		ready: make(chan struct{}), done: make(chan struct{}),
		writes: make(chan bleWrite), notifications: make(chan []byte, 256),
	}
	var connectErr error
	c.workers.Go(func() {
		defer close(l.done)
		defer cancel()
		connectErr = c.radio.connect(l, strings.ToUpper(address.String()))
	})
	c.mu.Unlock()
	select {
	case <-l.ready:
		if ctx.Err() == nil && l.ctx.Err() == nil {
			return l, nil
		}
		cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, io.ErrClosedPipe
	case <-l.done:
		if connectErr == nil {
			connectErr = io.ErrClosedPipe
		}
		return nil, connectErr
	case <-ctx.Done():
		cancel()
		return nil, ctx.Err()
	case <-time.After(7 * time.Second):
		cancel()
		return nil, context.DeadlineExceeded
	}
}

func (c *nativeBLECentral) Close() error {
	c.cancel()
	// No new workers can start once the current SetScan or Connect exits.
	c.mu.Lock()
	defer c.mu.Unlock()
	c.workers.Wait()
	return nil
}

type bleWrite struct {
	data   []byte
	result chan error
}

type nativeBLELink struct {
	ctx           context.Context
	cancel        context.CancelFunc
	ready, done   chan struct{}
	writes        chan bleWrite
	notifications chan []byte
	maxWrite      int
}

func (l *nativeBLELink) serve(mtu uint16, write func(context.Context, []byte) error) error {
	l.maxWrite = min(512, max(20, int(mtu)-3))
	close(l.ready)
	for {
		select {
		case <-l.ctx.Done():
			return nil
		case req := <-l.writes:
			ctx, cancel := context.WithTimeout(l.ctx, 3*time.Second)
			err := write(ctx, req.data)
			cancel()
			req.result <- err
			if err != nil {
				return err
			}
		}
	}
}

func (l *nativeBLELink) notify(data []byte) {
	if len(data) == 0 {
		return
	}
	select {
	case l.notifications <- data:
	default:
		// Dropping a fragment silently would corrupt the encrypted stream.
		l.cancel()
	}
}

func (l *nativeBLELink) MaxWriteLen() int { return l.maxWrite }

func (l *nativeBLELink) WriteChunk(chunk []byte) error {
	if len(chunk) == 0 {
		return nil
	}
	req := bleWrite{append([]byte(nil), chunk...), make(chan error, 1)}
	select {
	case l.writes <- req:
	case <-l.ctx.Done():
		return io.ErrClosedPipe
	}
	select {
	case err := <-req.result:
		return err
	case <-l.ctx.Done():
		return io.ErrClosedPipe
	}
}

func (l *nativeBLELink) ReadNotification(deadline time.Time) ([]byte, error) {
	if l.ctx.Err() != nil {
		return nil, io.EOF
	}
	if !time.Now().Before(deadline) {
		return nil, nil
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-l.ctx.Done():
		return nil, io.EOF
	case data := <-l.notifications:
		return data, nil
	case <-timer.C:
		return nil, nil
	}
}

func (l *nativeBLELink) Close() error {
	l.cancel()
	<-l.done
	return nil
}
