package device

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/service"
)

func testFirmware(size int) []byte {
	image := make([]byte, size)
	image[0] = 0xe9
	binary.LittleEndian.PutUint16(image[12:14], 5)
	binary.LittleEndian.PutUint32(image[32:36], 0xabcd5432)
	copy(image[48:80], "2.2")
	copy(image[80:112], "agentmate_esp32")
	for i := 288; i < size; i++ {
		image[i] = byte(i)
	}
	return image
}

func upgradeFixture(t *testing.T) (*Manager, *connection, *fakePort) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m, err := New(service.NewManager(time.Minute, logger), codexusage.New(), logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p := &fakePort{}
	id := strings.Repeat("a", 32)
	c := &connection{mgr: m, port: "test-port", client: &atClient{port: p}, status: Status{DeviceID: id, Port: "test-port", Model: "AGM-C3", ClockTheme: "AMBER", Firmware: "v2.1", State: "online", MaxSessions: 8, OTA: &OTAStatus{State: "IDLE", MaxImageSize: 1703936}}, jobs: make(chan job, 8), ctx: ctx, cancel: cancel, done: make(chan struct{}), desired: map[string]projected{}, everSelected: map[string]bool{}}
	m.byID[id] = c
	m.byPort[c.port] = c
	return m, c, p
}

func TestFirmwareValidation(t *testing.T) {
	image := testFirmware(1300)
	f, err := ParseFirmware(image)
	if err != nil || f.Version != "v2.2" || len(f.SHA256) != 64 {
		t.Fatalf("%+v %v", f, err)
	}
	image[300] = 0xff
	if f.Image[300] == image[300] {
		t.Fatal("firmware aliases caller memory")
	}
	for _, change := range []func([]byte){
		func(b []byte) { b[0] = 0 }, func(b []byte) { b[12] = 0 }, func(b []byte) { b[32] = 0 },
		func(b []byte) { b[80] = 'x' }, func(b []byte) { b[48] = 'x' }, func(b []byte) {
			for i := 48; i < 80; i++ {
				b[i] = '1'
			}
		},
	} {
		bad := testFirmware(1300)
		change(bad)
		if _, err := ParseFirmware(bad); err == nil {
			t.Fatal("invalid firmware accepted")
		}
	}
	for _, bad := range [][]byte{nil, make([]byte, 287), make([]byte, MaxFirmwareBytes+1)} {
		if _, err := ParseFirmware(bad); err == nil {
			t.Fatal("size accepted")
		}
	}
}

func TestOTAStatusValidation(t *testing.T) {
	valid := "+OTA:READY,1300,1300,v2.2,-,1703936,XMODEM1K_CRC"
	if o, err := parseOTA([]string{valid}); err != nil || o.State != "READY" || o.TargetVersion != "v2.2" {
		t.Fatal(o, err)
	}
	for _, line := range []string{"", strings.Replace(valid, "READY", "BOGUS", 1), strings.Replace(valid, "1300,1300", "1301,1300", 1), strings.Replace(valid, "1703936", "99999999", 1), strings.Replace(valid, "XMODEM1K_CRC", "YMODEM", 1), strings.Replace(valid, "v2.2", "v2.2,extra", 1)} {
		if _, err := parseOTA([]string{line}); err == nil {
			t.Fatal("accepted", line)
		}
	}
}

func TestUpgradeExclusiveAndCancellation(t *testing.T) {
	m, c, _ := upgradeFixture(t)
	id := c.status.DeviceID
	op, err := m.Upgrade(id, testFirmware(1300))
	if err != nil || op.Phase != "queued" {
		t.Fatal(op, err)
	}
	if s := m.List()[0]; s.State != "upgrading" || s.Upgrade == nil {
		t.Fatal(s)
	}
	op.Phase = "succeeded"
	s := m.List()[0]
	s.Upgrade.Phase = "succeeded"
	s.OTA.MaxImageSize = 1
	if !m.upgradeActive(id) || c.status.OTA.MaxImageSize != 1703936 {
		t.Fatal("status aliases manager")
	}
	if err := m.Set(id, "rotation", 90); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err := m.Eject(context.Background(), id); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err := m.Reconnect(id); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := m.Upgrade(id, testFirmware(1300)); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err := m.CancelUpgrade(id); err != nil {
		t.Fatal(err)
	}
	j := <-c.jobs
	c.handleJob(j)
	if m.List()[0].Upgrade.Phase != "cancelled" {
		t.Fatal(m.List())
	}
	c.jobPending = false
	c.status.State = "online"
	c.status.OTA = nil
	if _, err := m.Upgrade(id, testFirmware(1300)); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	c.status.OTA = &OTAStatus{State: "IDLE", MaxImageSize: 1000}
	if _, err := m.Upgrade(id, testFirmware(1300)); err == nil {
		t.Fatal("capacity ignored")
	}
}

func TestXMODEMCRCAndStopAndWait(t *testing.T) {
	if xmodemCRC([]byte("123456789")) != 0x31c3 {
		t.Fatal("CRC vector")
	}
	image := testFirmware(1024*257 + 17)
	p := &fakePort{}
	p.input.WriteByte(xCRC)
	var assembled []byte
	var previous []byte
	index := 1
	retry := false
	p.answer = func(packet string) string {
		b := []byte(packet)
		if len(b) == 1 && b[0] == xEOT {
			return string([]byte{xACK}) + "\r\n+OTA:READY,1,1,v2.2,-,1703936,XMODEM1K_CRC\r\nOK\r\n"
		}
		if len(b) != 1029 || b[0] != xSTX || b[1] != byte(index) || b[2] != ^byte(index) || binary.BigEndian.Uint16(b[1027:]) != xmodemCRC(b[3:1027]) {
			t.Fatalf("invalid packet %d", index)
		}
		if index == 1 && !retry {
			previous = append([]byte(nil), b...)
			retry = true
			return string([]byte{xNAK})
		}
		if index == 1 && !bytes.Equal(previous, b) {
			t.Fatal("retransmission changed")
		}
		assembled = append(assembled, b[3:1027]...)
		index++
		return string([]byte{xACK})
	}
	c := &atClient{port: p}
	progress := 0
	if err := c.uploadXMODEM(context.Background(), image, func(n int) { progress = n }); err != nil {
		t.Fatal(err)
	}
	if progress != len(image) || !bytes.Equal(assembled[:len(image)], image) {
		t.Fatal("data/progress mismatch")
	}
	for _, b := range assembled[len(image):] {
		if b != 0x1a {
			t.Fatal("padding")
		}
	}
	if lines, err := c.otaTerminal(time.Second); err != nil || len(lines) != 1 {
		t.Fatal("terminal consumed by control parser", lines, err)
	}
}

func TestXMODEMCancellationAndLimits(t *testing.T) {
	for _, mode := range []string{"cancel", "NAK", "CAN", "write-error", "short-write"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p := &fakePort{}
			p.input.WriteByte(xCRC)
			packets := 0
			p.answer = func(string) string {
				packets++
				if mode == "cancel" {
					cancel()
					return string([]byte{xACK})
				}
				if mode == "CAN" {
					return string([]byte{xCAN, xCAN})
				}
				return string([]byte{xNAK})
			}
			client := &atClient{port: p}
			if mode == "write-error" {
				client.port = &writeFailurePort{fakePort: p}
			}
			if mode == "short-write" {
				client.port = &shortWritePort{fakePort: p}
			}
			err := client.uploadXMODEM(ctx, testFirmware(1300), func(int) {})
			if mode == "short-write" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected failure")
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if mode == "NAK" && packets != 10 {
				t.Fatal("retry limit", packets)
			}
		})
	}
}

type writeFailurePort struct{ *fakePort }

func (p *writeFailurePort) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type shortWritePort struct {
	*fakePort
	pending []byte
}

func (p *shortWritePort) Write(b []byte) (int, error) {
	n := len(b)
	if n > 13 {
		n = 13
	}
	p.pending = append(p.pending, b[:n]...)
	if len(p.pending) == 1029 || len(p.pending) == 1 && p.pending[0] == xEOT {
		p.input.WriteByte(xACK)
		p.pending = nil
	}
	return n, nil
}

func TestUpgradeNeverCommitsWithoutREADY(t *testing.T) {
	for _, mode := range []string{"begin-error", "hash", "wrong-version", "wrong-size", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			m, c, p := upgradeFixture(t)
			p.answer = func(cmd string) string {
				switch {
				case cmd == "AT+OTA?":
					return "+OTA:IDLE,0,0,-,-,1703936,XMODEM1K_CRC\r\nOK\r\n"
				case strings.HasPrefix(cmd, "AT+OTABEGIN="):
					if mode == "begin-error" {
						return "+ERR:OTA_PREPARE\r\nERROR\r\n"
					}
					return "OK\r\nC"
				case len(cmd) == 1029:
					if mode == "cancel" {
						m.CancelUpgrade(c.status.DeviceID)
					}
					return string([]byte{xACK})
				case cmd == string([]byte{xCAN, xCAN}):
					return "\r\n+ERR:OTA_CANCELLED\r\nERROR\r\n"
				case cmd == string([]byte{xEOT}):
					if mode == "hash" {
						return string([]byte{xACK}) + "\r\n+ERR:OTA_HASH\r\nERROR\r\n"
					}
					version, size := "v2.2", 1300
					if mode == "wrong-version" {
						version = "v2.3"
					}
					if mode == "wrong-size" {
						size = 1299
					}
					return string([]byte{xACK}) + fmt.Sprintf("\r\n+OTA:READY,%d,%d,%s,-,1703936,XMODEM1K_CRC\r\nOK\r\n", size, size, version)
				default:
					return "OK\r\n"
				}
			}
			if _, err := m.Upgrade(c.status.DeviceID, testFirmware(1300)); err != nil {
				t.Fatal(err)
			}
			c.handleJob(<-c.jobs)
			for _, command := range p.sent {
				if strings.HasPrefix(command, "AT+OTACOMMIT") {
					t.Fatal("unverified firmware committed")
				}
			}
			phase := m.List()[0].Upgrade.Phase
			if phase != "failed" && phase != "cancelled" {
				t.Fatal(phase)
			}
		})
	}
}

func TestVerifyUpgradeDetectsRollbackAndIdentity(t *testing.T) {
	for _, mode := range []string{"success", "rollback", "identity"} {
		t.Run(mode, func(t *testing.T) {
			_, c, p := upgradeFixture(t)
			p.answer = func(cmd string) string {
				if strings.HasPrefix(cmd, "AT+HELLO=") {
					id, version := c.status.DeviceID, "v2.2"
					if mode == "rollback" {
						version = "v2.1"
					}
					if mode == "identity" {
						id = strings.Repeat("b", 32)
					}
					return fmt.Sprintf("+HELLO:2,agentmate,%s,%s,AGM-C3,%s,8,4,NORMAL\r\nOK\r\n", strings.TrimPrefix(cmd, "AT+HELLO=2,"), id, version)
				}
				if strings.HasPrefix(cmd, "AT+TIME=") {
					f := strings.Split(strings.TrimPrefix(cmd, "AT+TIME="), ",")
					return "+TIME:" + f[0] + ",0," + f[1] + "\r\nOK\r\n"
				}
				if cmd == "AT+LIST?" {
					return "+LIST:" + c.mgr.epoch + ",0,8\r\nOK\r\n"
				}
				return "OK\r\n"
			}
			err := c.verifyUpgrade("v2.2", 0)
			if (err == nil) != (mode == "success") {
				t.Fatal(mode, err)
			}
		})
	}
}

func TestUpgradeValidatedCommitAndRediscovery(t *testing.T) {
	for _, mode := range []string{"ack", "lost-response", "rolled-back"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			m, c, p := upgradeFixture(t)
			committed := false
			binaryMode := false
			p.answer = func(cmd string) string {
				if binaryMode {
					if len(cmd) == 1029 {
						return string([]byte{xACK})
					}
					if cmd == string([]byte{xEOT}) {
						binaryMode = false
						return string([]byte{xACK}) + "\r\n+OTA:READY,1300,1300,v2.2,-,1703936,XMODEM1K_CRC\r\nOK\r\n"
					}
					t.Fatal("AT command interleaved with binary upload", cmd)
					return ""
				}
				switch {
				case cmd == "AT+OTA?":
					return "+OTA:IDLE,0,0,-,-,1703936,XMODEM1K_CRC\r\nOK\r\n"
				case strings.HasPrefix(cmd, "AT+OTABEGIN="):
					binaryMode = true
					return "OK\r\nC"
				case cmd == "AT+OTACOMMIT":
					committed = true
					if mode == "lost-response" {
						return "rebooting\r\n"
					}
					return "OK\r\n"
				case strings.HasPrefix(cmd, "AT+HELLO="):
					version := "v2.2"
					if mode == "rolled-back" {
						version = "v2.1"
					}
					return fmt.Sprintf("+HELLO:2,agentmate,%s,%s,AGM-C3,%s,8,4,NORMAL\r\nOK\r\n", strings.TrimPrefix(cmd, "AT+HELLO=2,"), c.status.DeviceID, version)
				case strings.HasPrefix(cmd, "AT+TIME="):
					f := strings.Split(strings.TrimPrefix(cmd, "AT+TIME="), ",")
					return "+TIME:" + f[0] + ",0," + f[1] + "\r\nOK\r\n"
				case cmd == "AT+LIST?":
					return "+LIST:" + m.epoch + ",0,8\r\nOK\r\n"
				case cmd == "AT+CLOCKTHEME?":
					return "+CLOCKTHEME:MINT\r\nOK\r\n"
				default:
					return "OK\r\n"
				}
			}
			if _, err := m.Upgrade(c.status.DeviceID, testFirmware(1300)); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			j := <-c.jobs
			go func() { c.handleJob(j); close(done) }()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
		wait:
			for {
				select {
				case <-done:
					break wait
				case <-ticker.C:
					view := m.List()[0]
					if view.Upgrade == nil {
						t.Fatal("lost concurrent operation snapshot")
					}
				}
			}
			view := m.List()[0]
			if mode == "rolled-back" {
				if view.Upgrade.Phase != "failed" || !strings.Contains(view.Upgrade.Error, "possible rollback") {
					t.Fatalf("rollback not detected: %+v", view)
				}
				return
			}
			if !committed || view.Upgrade.Phase != "succeeded" || view.Firmware != "v2.2" || view.ClockTheme != "MINT" || view.State != "online" {
				t.Fatalf("upgrade incomplete: %+v", view)
			}
			// Commit is an irreversible boundary for the cancellation API.
			m.upgrades[c.status.DeviceID].operation.Phase = "committing"
			if err := m.CancelUpgrade(c.status.DeviceID); !errors.Is(err, ErrConflict) {
				t.Fatal(err)
			}

		})
	}
}
func TestShutdownCancelsQueuedUpgrade(t *testing.T) {
	m, c, _ := upgradeFixture(t)
	if _, err := m.Upgrade(c.status.DeviceID, testFirmware(1300)); err != nil {
		t.Fatal(err)
	}
	c.finish()
	if m.upgradeActive(c.status.DeviceID) || m.List()[0].Upgrade.Phase != "cancelled" {
		t.Fatal("queued upgrade stuck after shutdown")
	}
}

// A write interrupted inside a packet cannot safely be followed by CAN CAN.
// Ambiguous BEGIN failures also cannot be retried or followed by AT commands.
func TestUpgradeQuarantinesAmbiguousBinaryFailures(t *testing.T) {
	for _, mode := range []string{"begin-read-error", "partial-packet"} {
		t.Run(mode, func(t *testing.T) {
			m, c, p := upgradeFixture(t)
			broken := &interruptedUploadPort{fakePort: p, mode: mode}
			c.client.port = broken
			p.answer = func(cmd string) string {
				if cmd == "AT+OTA?" {
					return "+OTA:IDLE,0,0,-,-,1703936,XMODEM1K_CRC\r\nOK\r\n"
				}
				if strings.HasPrefix(cmd, "AT+OTABEGIN=") {
					return "OK\r\nC"
				}
				return ""
			}
			if _, err := m.Upgrade(c.status.DeviceID, testFirmware(1300)); err != nil {
				t.Fatal(err)
			}
			c.handleJob(<-c.jobs)
			if time.Until(c.retryAfter) < 39*time.Second {
				t.Fatal("binary failure was not quarantined")
			}
			for _, cmd := range p.sent {
				if cmd == string([]byte{xCAN, xCAN}) || strings.HasPrefix(cmd, "AT+OTACOMMIT") {
					t.Fatal("wrote after ambiguous failure")
				}
			}
			c.finish()
			if time.Until(m.nextAttempt[c.port]) < 39*time.Second {
				t.Fatal("finish discarded quarantine")
			}
		})
	}
}

type interruptedUploadPort struct {
	*fakePort
	mode         string
	readBroken   bool
	packetBroken bool
}

func (p *interruptedUploadPort) Write(b []byte) (int, error) {
	if strings.HasPrefix(string(b), "AT+OTABEGIN=") && p.mode == "begin-read-error" {
		p.readBroken = true
		p.sent = append(p.sent, string(b))
		return len(b), nil
	}
	if len(b) == 1029 {
		p.packetBroken = true
		return 13, io.ErrClosedPipe
	}
	return p.fakePort.Write(b)
}
func (p *interruptedUploadPort) Read(b []byte) (int, error) {
	if p.readBroken {
		return 0, io.ErrClosedPipe
	}
	return p.fakePort.Read(b)
}
