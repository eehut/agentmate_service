package device

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.bug.st/serial"
)

const maxATLineBytes = 512 // Includes the CRLF terminator.

type hello struct {
	ID, Model, Firmware, Mode string
	Sessions, Usage           int
}

type atClient struct {
	port      serial.Port
	ble       *bleSession
	logger    *slog.Logger
	closeOnce sync.Once
	closeErr  error
}

type atError struct{ Code string }

func (e atError) Error() string { return "device error: " + e.Code }

func openPort(name string, logger *slog.Logger) (*atClient, error) {
	// Deassert modem lines so CH340 auto-reset wiring cannot hold the MCU in reset.
	port, err := serial.Open(name, &serial.Mode{BaudRate: 115200, DataBits: 8, Parity: serial.NoParity, StopBits: serial.OneStopBit, InitialStatusBits: &serial.ModemOutputBits{DTR: false, RTS: false}})
	if err != nil {
		return nil, fmt.Errorf("open serial port: %w", err)
	}
	if err := port.SetReadTimeout(100 * time.Millisecond); err != nil {
		port.Close()
		return nil, fmt.Errorf("set serial timeout: %w", err)
	}
	return &atClient{port: port, logger: logger}, nil
}
func (c *atClient) close() error {
	c.closeOnce.Do(func() {
		if c.ble != nil {
			c.closeErr = c.ble.close()
		} else if c.port != nil {
			c.closeErr = c.port.Close()
		}
	})
	return c.closeErr
}

func (c *atClient) resetInput() error {
	if c.ble != nil {
		return c.ble.resetInput()
	}
	return c.port.ResetInputBuffer()
}

func (c *atClient) enableEncryption(h2dKey, d2hKey []byte) error {
	if c.ble == nil {
		return nil
	}
	return c.ble.enableEncryption(h2dKey, d2hKey)
}

func (c *atClient) clockToleranceMillis() int64 {
	if c.ble != nil {
		return 250
	}
	return 100
}

func (c *atClient) command(line string, timeout time.Duration) ([]string, error) {
	op := atOp(line)
	start := time.Now()
	lines, err := c.doCommand(line, timeout)
	duration := time.Since(start).Milliseconds()
	if c.logger != nil && c.logger.Enabled(nil, slog.LevelDebug) {
		attrs := []any{"op", op, "duration_ms", duration, "lines", len(lines)}
		if err != nil {
			attrs = append(attrs, "result", "error", "error", err)
			var at atError
			if errors.As(err, &at) {
				attrs = append(attrs, "at_code", at.Code)
			}
		} else {
			attrs = append(attrs, "result", "ok")
		}
		c.logger.Debug("AT command", attrs...)
	}
	return lines, err
}

func (c *atClient) doCommand(line string, timeout time.Duration) ([]string, error) {
	if len(line)+2 > maxATLineBytes || strings.ContainsAny(line, "\r\n") {
		return nil, errors.New("invalid AT command line")
	}
	for _, b := range []byte(line) {
		if b < 32 || b > 126 {
			return nil, errors.New("non-ASCII AT command")
		}
	}
	deadline := time.Now().Add(timeout)
	if c.ble != nil {
		if err := c.ble.writeLine(line, deadline); err != nil {
			return nil, err
		}
	} else {
		data := []byte(line + "\r\n")
		for len(data) > 0 {
			n, err := c.port.Write(data)
			if err != nil {
				return nil, fmt.Errorf("write AT command: %w", err)
			}
			if n == 0 || time.Now().After(deadline) {
				return nil, errors.New("AT write timeout")
			}
			data = data[n:]
		}
	}
	var lines []string
	for time.Now().Before(deadline) {
		var (
			response string
			err      error
		)
		if c.ble != nil {
			response, err = c.ble.readLine(deadline)
		} else {
			response, err = c.readLine(deadline)
		}
		if err != nil {
			return nil, err
		}
		if c.ble != nil && strings.HasPrefix(response, "+OTAACK:") {
			// A retried DATA block may leave a duplicate ACK before END or ABORT.
			continue
		}
		if response == "" || response == line || strings.HasPrefix(response, "+LOG:") {
			continue
		}
		switch response {
		case "OK":
			return lines, nil
		case "ERROR":
			if len(lines) > 0 && strings.HasPrefix(lines[len(lines)-1], "+ERR:") {
				return nil, atError{strings.TrimPrefix(lines[len(lines)-1], "+ERR:")}
			}
			return nil, atError{"UNKNOWN"}
		default:
			if !strings.HasPrefix(response, "+") {
				return nil, errors.New("unexpected AT response")
			}
			lines = append(lines, response)
			if len(lines) > 20 {
				return nil, errors.New("too many AT response lines")
			}
		}
	}
	return nil, errors.New("AT response timeout")
}

func atOp(line string) string {
	line = strings.TrimPrefix(line, "AT+")
	if i := strings.IndexAny(line, "=?"); i >= 0 {
		return line[:i]
	}
	return line
}

func (c *atClient) readLine(deadline time.Time) (string, error) {
	var data []byte
	for time.Now().Before(deadline) {
		var one [1]byte
		n, err := c.port.Read(one[:])
		if err != nil {
			return "", fmt.Errorf("read AT response: %w", err)
		}
		if n == 0 {
			continue
		}
		b := one[0]
		if b != '\r' && b != '\n' && (b < 32 || b > 126) {
			return "", errors.New("non-ASCII AT response")
		}
		data = append(data, b)
		if len(data) > maxATLineBytes {
			return "", errors.New("AT response line too long")
		}
		if b == '\n' {
			return strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"), nil
		}
	}
	return "", errors.New("AT response timeout")
}

func randomHex(bytes int) (string, error) {
	data := make([]byte, bytes)
	if _, err := rand.Read(data); err != nil {
		return "", fmt.Errorf("random bytes: %w", err)
	}
	return hex.EncodeToString(data), nil
}
func validHex(s string, n int) bool {
	if len(s) != n || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func validLabel(s string, max int) bool {
	if len(s) == 0 || len(s) > max {
		return false
	}
	for _, b := range []byte(s) {
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '.' || b == '-' {
			continue
		}
		return false
	}
	return true
}
func parseHello(lines []string, serverNonce string) (hello, error) {
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "+HELLO:") {
		return hello{}, errors.New("missing HELLO response")
	}
	f := strings.Split(strings.TrimPrefix(lines[0], "+HELLO:"), ",")
	if len(f) != 9 || f[0] != "2" || f[1] != "agentmate" || f[2] != serverNonce || !validHex(f[3], 32) {
		return hello{}, errors.New("invalid HELLO identity")
	}
	for _, s := range f[4:6] {
		if !validLabel(s, 32) {
			return hello{}, errors.New("invalid HELLO metadata")
		}
	}
	sessions, err := strconv.Atoi(f[6])
	if err != nil || sessions < 1 || sessions > 16 {
		return hello{}, errors.New("invalid session capacity")
	}
	usage, err := strconv.Atoi(f[7])
	if err != nil || usage < 0 || usage > 64 {
		return hello{}, errors.New("invalid usage capacity")
	}
	if f[8] != "NORMAL" && f[8] != "FACTORY" {
		return hello{}, errors.New("invalid device mode")
	}
	return hello{ID: f[3], Model: f[4], Firmware: f[5], Sessions: sessions, Usage: usage, Mode: f[8]}, nil
}

func (c *atClient) handshakeWithNonce() (hello, string, error) {
	nonce, err := randomHex(16)
	if err != nil {
		return hello{}, "", err
	}
	lines, err := c.command("AT+HELLO=2,"+nonce, 2*time.Second)
	if err != nil {
		return hello{}, "", err
	}
	h, err := parseHello(lines, nonce)
	if err != nil {
		return hello{}, "", err
	}
	return h, nonce, nil
}

func (c *atClient) handshake() (hello, error) {
	h, _, err := c.handshakeWithNonce()
	return h, err
}

func (c *atClient) probe() (hello, error) {
	h, err := c.handshake()
	if err == nil {
		return h, nil
	}
	time.Sleep(200 * time.Millisecond)
	if resetErr := c.resetInput(); resetErr != nil {
		return hello{}, fmt.Errorf("reset serial input after HELLO failure: %w", resetErr)
	}
	h, err = c.handshake()
	if err != nil {
		return hello{}, fmt.Errorf("handshake requires device protocol 2: %w", err)
	}
	return h, nil
}
