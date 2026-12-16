//go:build darwin && cgo

package device

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework CoreBluetooth
#include <stdlib.h>

void *am_ble_central_create(void);
void am_ble_central_destroy(void *handle);
const char *am_ble_central_state(void *handle);
int am_ble_central_set_scan(void *handle, int active);
char *am_ble_central_discoveries_json(void *handle);

void *am_ble_connect(void *central_handle, const char *uuid_str, int timeout_ms, char **err_out);
int am_ble_link_max_write(void *link_handle, int allow_fast);
int am_ble_link_write(void *link_handle, const void *data, int len, int timeout_ms, int allow_fast, char **err_out);
int am_ble_link_read(void *link_handle, void *buf, int buf_cap, int timeout_ms);
void am_ble_link_close(void *link_handle);
void am_ble_link_release(void *link_handle);
*/
import "C"

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"sync"
	"time"
	"unsafe"
)

type darwinBLECentral struct {
	mu     sync.Mutex
	handle unsafe.Pointer
	logger *slog.Logger
}

func NewSystemBLECentral(logger *slog.Logger) BLECentral {
	h := C.am_ble_central_create()
	if h == nil {
		return unsupportedBLECentral{}
	}
	return &darwinBLECentral{handle: h, logger: logger}
}

func (c *darwinBLECentral) Supported() bool {
	c.mu.Lock()
	h := c.handle
	c.mu.Unlock()
	if h == nil {
		return false
	}
	return C.GoString(C.am_ble_central_state(h)) != "unsupported"
}

func (c *darwinBLECentral) AdapterState() string {
	c.mu.Lock()
	h := c.handle
	c.mu.Unlock()
	if h == nil {
		return "unsupported"
	}
	return C.GoString(C.am_ble_central_state(h))
}

func (c *darwinBLECentral) SetScan(active bool) error {
	c.mu.Lock()
	h := c.handle
	c.mu.Unlock()
	if h == nil {
		return ErrUnsupported
	}
	flag := C.int(0)
	if active {
		flag = 1
	}
	if C.am_ble_central_set_scan(h, flag) != 0 {
		return errors.New("could not update CoreBluetooth scan state")
	}
	return nil
}

type rawDarwinDiscovery struct {
	Identifier string  `json:"identifier"`
	Name       string  `json:"name"`
	RSSI       int     `json:"rssi"`
	MfgHex     string  `json:"mfg_hex"`
	SeenAt     float64 `json:"seen_at"`
}

func (c *darwinBLECentral) Discoveries() []BLEAdvertisement {
	c.mu.Lock()
	h := c.handle
	c.mu.Unlock()
	if h == nil {
		return nil
	}
	rawJSON := C.am_ble_central_discoveries_json(h)
	if rawJSON == nil {
		return nil
	}
	defer C.free(unsafe.Pointer(rawJSON))

	var rows []rawDarwinDiscovery
	if err := json.Unmarshal([]byte(C.GoString(rawJSON)), &rows); err != nil {
		return nil
	}
	out := make([]BLEAdvertisement, 0, len(rows))
	for _, r := range rows {
		ad := BLEAdvertisement{
			Identifier: r.Identifier,
			Name:       r.Name,
			RSSI:       r.RSSI,
		}
		if r.SeenAt > 0 {
			sec, frac := math.Modf(r.SeenAt)
			ad.LastSeenAt = time.Unix(int64(sec), int64(frac*1e9))
		}
		if r.MfgHex != "" {
			if rawMfg, err := hex.DecodeString(r.MfgHex); err == nil {
				if hint, paired, pairingOpen, factory, ok := ParseManufacturerData(rawMfg); ok {
					ad.DeviceIDHint = hint
					ad.PairedFlag = paired
					ad.PairingWindowOpen = pairingOpen
					ad.FactoryMode = factory
				}
			}
		}
		out = append(out, ad)
	}
	return out
}

func (c *darwinBLECentral) Connect(ctx context.Context, identifier string) (BLELink, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	h := c.handle
	c.mu.Unlock()
	if h == nil {
		return nil, ErrUnsupported
	}

	timeoutMs := 6000
	if deadline, ok := ctx.Deadline(); ok {
		if rem := int(time.Until(deadline).Milliseconds()); rem > 0 && rem < timeoutMs {
			timeoutMs = rem
		}
	}

	cUUID := C.CString(identifier)
	defer C.free(unsafe.Pointer(cUUID))
	var cErr *C.char
	linkHandle := C.am_ble_connect(h, cUUID, C.int(timeoutMs), &cErr)
	if linkHandle == nil {
		msg := "Bluetooth connect failed"
		if cErr != nil {
			msg = C.GoString(cErr)
			C.free(unsafe.Pointer(cErr))
		}
		return nil, errors.New(msg)
	}
	link := &darwinBLELink{handle: linkHandle}
	if ctx.Err() != nil {
		_ = link.Close()
		return nil, ctx.Err()
	}
	return link, nil
}

func (c *darwinBLECentral) Close() error {
	c.mu.Lock()
	h := c.handle
	c.handle = nil
	c.mu.Unlock()
	if h != nil {
		C.am_ble_central_destroy(h)
	}
	return nil
}

type darwinBLELink struct {
	mu        sync.Mutex
	handle    unsafe.Pointer
	releaseWg sync.WaitGroup
	closed    bool
}

func (l *darwinBLELink) MaxWriteLen() int {
	return l.maxWriteLen(0)
}

func (l *darwinBLELink) maxOTAWriteLen() int {
	return l.maxWriteLen(1)
}

func (l *darwinBLELink) maxWriteLen(fast C.int) int {
	l.mu.Lock()
	if l.closed || l.handle == nil {
		l.mu.Unlock()
		return 20
	}
	h := l.handle
	l.releaseWg.Add(1)
	l.mu.Unlock()
	defer l.releaseWg.Done()
	return int(C.am_ble_link_max_write(h, fast))
}

func (l *darwinBLELink) WriteChunk(chunk []byte) error {
	return l.writeChunk(chunk, 0)
}

func (l *darwinBLELink) writeOTAChunk(chunk []byte) error {
	return l.writeChunk(chunk, 1)
}

func (l *darwinBLELink) writeChunk(chunk []byte, fast C.int) error {
	if len(chunk) == 0 {
		return nil
	}
	l.mu.Lock()
	if l.closed || l.handle == nil {
		l.mu.Unlock()
		return io.ErrClosedPipe
	}
	h := l.handle
	l.releaseWg.Add(1)
	l.mu.Unlock()
	defer l.releaseWg.Done()

	var cErr *C.char
	rc := C.am_ble_link_write(h, unsafe.Pointer(&chunk[0]), C.int(len(chunk)), 3000, fast, &cErr)
	if rc != 0 {
		msg := "BLE GATT write failed"
		if cErr != nil {
			msg = C.GoString(cErr)
			C.free(unsafe.Pointer(cErr))
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func (l *darwinBLELink) ReadNotification(deadline time.Time) ([]byte, error) {
	waitMs := int(time.Until(deadline).Milliseconds())
	if waitMs <= 0 {
		return nil, nil
	}
	if waitMs > 500 {
		waitMs = 500
	}
	l.mu.Lock()
	if l.closed || l.handle == nil {
		l.mu.Unlock()
		return nil, io.EOF
	}
	h := l.handle
	l.releaseWg.Add(1)
	l.mu.Unlock()
	defer l.releaseWg.Done()

	var buf [660]byte
	n := int(C.am_ble_link_read(h, unsafe.Pointer(&buf[0]), C.int(len(buf)), C.int(waitMs)))
	if n < 0 {
		return nil, io.EOF
	}
	if n == 0 {
		return nil, nil
	}
	out := make([]byte, n)
	copy(out, buf[:n])
	return out, nil
}

func (l *darwinBLELink) Close() error {
	l.mu.Lock()
	if l.closed || l.handle == nil {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	h := l.handle
	l.mu.Unlock()

	// Unblock any in-flight ReadNotification/WriteChunk immediately before releasing the handle.
	C.am_ble_link_close(h)
	l.releaseWg.Wait()

	l.mu.Lock()
	l.handle = nil
	l.mu.Unlock()
	C.am_ble_link_release(h)
	return nil
}
