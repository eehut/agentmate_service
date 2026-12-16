package device

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"agentmate/internal/firmware"
)

const bleBlockSize = 512

type bleOTAWriter interface {
	maxOTAWriteLen() int
	writeOTAChunk([]byte) error
}

var errBLETimeout = errors.New("BLE response timeout")
var errAwaitingBoot = errors.New("awaiting boot confirmation")

func bleTarget(version string) bool {
	n, err := firmware.Compare(version, "v3.2")
	return err == nil && n >= 0
}

// Called with the manager lock held.
func (c *connection) bleUpgradeAllowed() bool {
	return c.mgr.bleEnabled && !c.mgr.blePaused[c.status.DeviceID] && c.status.Paired &&
		c.status.OTA != nil && c.status.OTA.BLEBlock == bleBlockSize && c.status.OTA.State != "READY" && c.ctx.Err() == nil
}

func otaFields(lines []string, prefix string, n int) ([]string, error) {
	if len(lines) == 1 && strings.HasPrefix(lines[0], prefix) {
		fields := strings.Split(strings.TrimPrefix(lines[0], prefix), ",")
		if len(fields) == n {
			return fields, nil
		}
	}
	return nil, errors.New("invalid " + prefix + " response")
}

func (o *OTAStatus) parseBLECapability(lines []string) {
	f, err := otaFields(lines, "+OTACAP:", 4)
	if err != nil || f[0] != "BLE1" || f[1] != "512" || f[2] != strconv.Itoa(o.MaxImageSize) {
		return
	}
	mtu, err := strconv.Atoi(f[3])
	if err != nil || mtu < 20 || mtu > 514 {
		return
	}
	o.BLEBlock = bleBlockSize
	o.writeLimit = mtu
}

func (s *bleSession) waitACK(id string, next int, deadline time.Time) error {
	for {
		line, err := s.readLine(deadline)
		if err != nil {
			return err
		}
		if strings.HasPrefix(line, "+ERR:") {
			return atError{strings.TrimPrefix(line, "+ERR:")}
		}
		f, err := otaFields([]string{line}, "+OTAACK:", 2)
		if err != nil || f[0] != id {
			return errors.New("invalid BLE OTA acknowledgement")
		}
		n, err := strconv.ParseUint(f[1], 10, 32)
		if err != nil || n > uint64(next) {
			return errors.New("invalid BLE OTA offset")
		}
		if n == uint64(next) {
			return nil
		}
		// Ignore a delayed acknowledgement of the previous block.
	}
}

func (s *bleSession) uploadBLE(ctx context.Context, id string, image []byte, limit int, progress func(int)) error {
	token, err := strconv.ParseUint(id, 16, 64)
	if err != nil || !validHex(id, 16) || !s.cipher.enabled {
		return errors.New("invalid BLE OTA session")
	}
	write := s.link.WriteChunk
	if fast, ok := s.link.(bleOTAWriter); ok {
		limit = min(limit, fast.maxOTAWriteLen())
		write = fast.writeOTAChunk
	} else {
		limit = min(limit, s.link.MaxWriteLen())
	}
	if limit < 20 {
		return errors.New("invalid BLE write limit")
	}
	var frame [16 + bleBlockSize]byte
	frame[0], frame[1] = 0xa5, 1
	binary.LittleEndian.PutUint64(frame[2:], token)
	for offset := 0; offset < len(image); offset += bleBlockSize {
		count := copy(frame[16:], image[offset:])
		binary.LittleEndian.PutUint32(frame[10:], uint32(offset))
		binary.LittleEndian.PutUint16(frame[14:], uint16(count))
		for attempt := 0; ; attempt++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			// Re-encrypt retries with a fresh counter. Never retry partial writes.
			if err := s.writeFrame(frame[:16+count], limit, time.Now().Add(10*time.Second), write); err != nil {
				return err
			}
			err := s.waitACK(id, offset+count, time.Now().Add(3*time.Second))
			if err == nil {
				break
			}
			// On a missing acknowledgement use acknowledged writes for the rest of the image.
			write = s.link.WriteChunk
			if !errors.Is(err, errBLETimeout) || attempt >= 2 {
				return err
			}
		}
		progress(offset + count)
	}
	return ctx.Err()
}

func (c *connection) performBLEUpgrade(f *Firmware, t *upgradeTask, o OTAStatus) error {
	if o.BLEBlock != bleBlockSize || !bleTarget(f.Version) || c.client.ble == nil {
		return ErrUnsupported
	}
	if o.State != "IDLE" && o.State != "FAILED" {
		return ErrConflict
	}
	if len(f.Image) > o.MaxImageSize {
		return errors.New("firmware exceeds device capacity")
	}
	running, err := c.runningImage()
	if err != nil {
		return err
	}
	if running.state == "PENDING_VERIFY" {
		return errors.New("running image still pending verification")
	}
	if err := t.ctx.Err(); err != nil {
		return err
	}
	c.upgradeProgress(t, "preparing", 0, nil)
	lines, err := c.command(fmt.Sprintf("AT+OTABEGIN=%s,%d,%s", f.Version, len(f.Image), f.SHA256), 30*time.Second)
	if err != nil {
		return err
	}
	fields, err := otaFields(lines, "+OTABEGIN:", 2)
	if err != nil || !validHex(fields[0], 16) || !validSlot(fields[1]) || fields[1] == running.slot {
		return errors.New("invalid BLE OTA destination")
	}
	id := fields[0]
	abort := func() { _, _ = c.send("AT+OTAABORT=" + id) }
	c.upgradeProgress(t, "transferring", 0, nil)
	err = c.client.ble.uploadBLE(t.ctx, id, f.Image, o.writeLimit, func(n int) { c.upgradeProgress(t, "transferring", n, nil) })
	if err != nil {
		if errors.Is(err, context.Canceled) {
			abort()
		}
		return err
	}
	c.upgradeProgress(t, "verifying", len(f.Image), nil)
	lines, err = c.command("AT+OTAEND="+id, 40*time.Second)
	if err != nil {
		return err
	}
	ready, err := parseOTA(lines)
	if err != nil || ready.State != "READY" || ready.Error != "" || ready.Size != len(f.Image) || ready.Received != ready.Size || ready.TargetVersion != f.Version {
		abort()
		return errors.New("BLE firmware did not reach verified READY")
	}
	// app_elf_sha256 is the 32-byte field at offset 144 in esp_app_desc_t.
	p := &pendingBoot{Model: c.status.Model, Slot: fields[1], Digest: hex.EncodeToString(f.Image[176:208]), Version: f.Version, Started: time.Now()}
	if err := c.reserveCommit(t, p); err != nil {
		abort()
		return err
	}
	_, err = c.command("AT+OTACOMMIT="+id, 5*time.Second)
	var at atError
	if errors.As(err, &at) {
		c.mgr.finishBoot(c.status.DeviceID, t, "failed", err.Error())
		return err
	}
	// The device may reboot before the notification arrives.
	c.upgradeProgress(t, "restarting", len(f.Image), nil)
	return errAwaitingBoot
}
