package device

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentmate/internal/firmware"
)

// Exercise the real encrypted transport with a deliberately tiny ATT write limit.
type otaPeer struct {
	fastWrites        int
	cipher            *bleCipherState
	frames            bleReassembler
	notify            [][]byte
	image             []byte
	attempts, commits int
	mode              string
	cancel            func()
	aborted           bool
	boot              string
}

func (p *otaPeer) MaxWriteLen() int    { return 182 }
func (p *otaPeer) maxOTAWriteLen() int { return 20 }
func (p *otaPeer) Close() error        { return nil }
func (p *otaPeer) ReadNotification(time.Time) ([]byte, error) {
	if len(p.notify) == 0 {
		if p.commits != 0 {
			return nil, io.EOF
		}
		return nil, errBLETimeout
	}
	b := p.notify[0]
	p.notify = p.notify[1:]
	return b, nil
}
func (p *otaPeer) reply(s string) error {
	chunks, err := p.cipher.packChunks([]byte(s+"\r\n"), 20)
	p.notify = append(p.notify, chunks...)
	return err
}
func (p *otaPeer) writeOTAChunk(chunk []byte) error {
	if len(chunk) > p.maxOTAWriteLen() {
		return errors.New("exceeded fast write limit")
	}
	if p.attempts > 0 {
		return errors.New("fast writes continued after lost ACK")
	}
	p.fastWrites++
	return p.WriteChunk(chunk)
}

func (p *otaPeer) WriteChunk(chunk []byte) error {
	enc, raw, ok, err := p.frames.feed(chunk)
	if err != nil || !ok {
		return err
	}
	data, err := p.cipher.openFrame(enc, raw)
	if err != nil {
		return err
	}
	const id = "0102030405060708"
	if data[0] == 0xa5 {
		if len(chunk) > 20 || len(data) < 17 || data[1] != 1 || binary.LittleEndian.Uint64(data[2:]) != 0x0102030405060708 ||
			int(binary.LittleEndian.Uint16(data[14:])) != len(data)-16 {
			return errors.New("bad block header")
		}
		p.attempts++
		off := int(binary.LittleEndian.Uint32(data[10:]))
		if off == len(p.image) {
			p.image = append(p.image, data[16:]...)
		} else if off != 0 || !bytes.Equal(p.image, data[16:]) {
			return errors.New("bad retry")
		}
		if p.attempts == 1 {
			return nil
		} // lose ACK, demand fresh ciphertext
		if p.cancel != nil {
			p.cancel()
		}
		if p.mode == "bad-offset" {
			return p.reply("+OTAACK:" + id + ",9999")
		}
		ack := fmt.Sprintf("+OTAACK:%s,%d", id, len(p.image))
		if err := p.reply(ack); err != nil {
			return err
		}
		return p.reply(ack) // delayed duplicate, including immediately before END
	}
	cmd := strings.TrimSuffix(string(data), "\r\n")
	switch cmd {
	case "AT+OTA?":
		return p.reply("+OTA:IDLE,0,0,-,-,1703936,XMODEM1K_CRC\r\nOK")
	case "AT+OTACAP?":
		if p.mode == "successful" {
			return p.reply("+OTACAP:BLE1,512,1703936,253\r\nOK")
		}
		return p.reply("+OTACAP:BLE1,512,1703936,20\r\nOK")
	case "AT+OTARUN?":
		return p.reply("+OTARUN:" + p.boot + "," + strings.Repeat("0", 64) + "\r\nOK")
	case "AT+OTAEND=" + id:
		if p.mode == "hash" {
			return p.reply("+ERR:OTA_HASH\r\nERROR")
		}
		return p.reply("+OTA:READY,1037,1037,v3.2,-,1703936,XMODEM1K_CRC\r\nOK")
	case "AT+OTAABORT=" + id:
		p.aborted = true
		return p.reply("OK")
	case "AT+OTACOMMIT=" + id:
		p.commits++
		return nil // lost COMMIT reply
	default:
		if strings.HasPrefix(cmd, "AT+OTABEGIN=v3.2,1037,") {
			return p.reply("+OTABEGIN:" + id + ",ota_1\r\nOK")
		}
		return errors.New("unexpected command")
	}
}

func TestEncryptedBLEUpgrade(t *testing.T) {
	for _, mode := range []string{"successful", "online", "rollback", "cancel", "bad-offset", "hash", "unconfirmed", "wrong-build"} {
		t.Run(mode, func(t *testing.T) {
			m, c, _ := upgradeFixture(t)
			id := c.status.DeviceID
			p := &otaPeer{cipher: newBLECipherState(false), mode: mode, boot: "ota_0,VALID"}
			c.client = newBLEATClient(p, m.logger)
			key := make([]byte, 16)
			if err := p.cipher.enable(key, key); err != nil {
				t.Fatal(err)
			}
			if err := c.client.enableEncryption(key, key); err != nil {
				t.Fatal(err)
			}
			c.status.Transport = "ble"
			c.status.Paired = true
			c.status.Firmware = "v3.2"
			c.transport = TransportBLE
			m.bleEnabled = true
			path := filepath.Join(t.TempDir(), "devices.json")
			if err := m.loadBoots(path); err != nil {
				t.Fatal(err)
			}
			image := testFirmware(1037)
			copy(image[48:], "3.2")
			image[1035], image[1036] = 13, 10
			if _, err := m.Upgrade(id, image); !errors.Is(err, ErrUnsupported) {
				t.Fatal("legacy status enabled BLE OTA")
			}
			if err := c.queryOTA(); err != nil {
				t.Fatal(err)
			}
			if mode == "online" {
				c.status.Firmware = "v3.1"
				parsed, err := ParseFirmware(image)
				if err != nil {
					t.Fatal(err)
				}
				release := firmware.Release{Model: c.status.Model, Version: parsed.Version, SHA256: parsed.SHA256, Size: len(image)}
				m.firmwareReleases = firmwareStub{
					latest: func(context.Context, string) (firmware.Release, error) { return release, nil },
					download: func(_ context.Context, _ firmware.Release, report func(int)) ([]byte, error) {
						report(len(image))
						return image, nil
					},
				}
				if view, err := m.CheckFirmware(context.Background(), id); err != nil || !view.CanUpgrade {
					t.Fatal(view, err)
				}
				if _, err := m.UpgradeLatest(id, release.Version); err != nil {
					t.Fatal(err)
				}
				m.downloads.Wait()
				if len(c.jobs) != 1 {
					t.Fatalf("online upgrade not queued: %+v", m.List()[0].Upgrade)
				}
			} else if _, err := m.Upgrade(id, image); err != nil {
				t.Fatal(err)
			}
			if err := m.SetBluetoothEnabled(context.Background(), false); !errors.Is(err, ErrConflict) {
				t.Fatal("allowed Bluetooth shutdown")
			}
			if err := m.Unpair(context.Background(), id); !errors.Is(err, ErrConflict) {
				t.Fatal("allowed unpair")
			}
			if mode == "cancel" {
				p.cancel = func() {
					if err := m.CancelUpgrade(id); err != nil {
						t.Fatal(err)
					}
				}
			}
			c.handleJob(<-c.jobs)
			op := m.List()[0].Upgrade
			if mode == "cancel" {
				if !p.aborted || op.Phase != "cancelled" || p.commits != 0 {
					t.Fatalf("%+v", op)
				}
				return
			}
			if mode == "hash" || mode == "bad-offset" {
				if op.Phase != "failed" || p.commits != 0 {
					t.Fatalf("%+v", op)
				}
				return
			}
			if op.Phase != "restarting" || !bytes.Equal(image, p.image) || p.attempts != 4 || p.commits != 1 || p.fastWrites != 30 {
				t.Fatalf("%+v attempts=%d", op, p.attempts)
			}
			restored, worker, _ := upgradeFixture(t)
			if err := restored.loadBoots(path); err != nil {
				t.Fatal(err)
			}
			worker.status.Firmware = "v3.2"
			worker.client = c.client
			p.boot = "ota_1,PENDING_VERIFY"
			worker.verifyPendingBoot()
			if restored.pendingBoot(id) == nil {
				t.Fatal("accepted unconfirmed boot")
			}
			if mode == "unconfirmed" {
				restored.pendingBoot(id).Started = time.Now().Add(-2 * time.Minute)
				restored.expireBoots()
				if got := restored.List()[0].Upgrade; got.Phase != "unconfirmed" || !got.Pending {
					t.Fatal(got)
				}
				if err := restored.DismissVerification(id); err != nil {
					t.Fatal(err)
				}
				if restored.pendingBoot(id) != nil {
					t.Fatal("dismissed verification still active")
				}
				return
			}
			worker.nextBootCheck = time.Time{}
			p.boot = "ota_1,VALID"
			want := "succeeded"
			if mode == "wrong-build" {
				restored.pendingBoot(id).Digest = strings.Repeat("a", 64)
				want = "failed"
			}
			if mode == "rollback" {
				p.boot = "ota_0,VALID"
				restored.pendingBoot(id).Started = time.Now().Add(-time.Minute)
				want = "failed"
			}
			worker.verifyPendingBoot()
			if got := restored.List()[0].Upgrade; got.Phase != want || got.Pending {
				t.Fatalf("%+v", got)
			}
		})
	}
}
