package device

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var errOTAControlTimeout = errors.New("OTA control timeout")
var errOTAResultTimeout = errors.New("OTA result timeout")

const (
	xSTX byte = 2
	xEOT byte = 4
	xACK byte = 6
	xNAK byte = 0x15
	xCAN byte = 0x18
	xCRC byte = 'C'
)

func xmodemCRC(data []byte) uint16 {
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

type binaryWriteError struct{ err error }

func (e binaryWriteError) Error() string { return "write OTA data: " + e.err.Error() }
func (e binaryWriteError) Unwrap() error { return e.err }

func (c *atClient) writeBinary(data []byte) error {
	for len(data) > 0 {
		n, err := c.port.Write(data)
		if err != nil {
			return binaryWriteError{err}
		}
		if n <= 0 || n > len(data) {
			return binaryWriteError{errors.New("invalid OTA write length")}
		}
		data = data[n:]
	}
	return nil
}

// Read one byte at a time so terminal AT text stays buffered after EOT ACK.
func (c *atClient) control(ctx context.Context, timeout time.Duration, handshake bool) (byte, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		var b [1]byte
		n, err := c.port.Read(b[:])
		if err != nil {
			return 0, fmt.Errorf("read OTA control: %w", err)
		}
		if n == 0 {
			continue
		}
		if b[0] == xCAN {
			return 0, errors.New("device cancelled OTA transfer")
		}
		if handshake && b[0] == xCRC || !handshake && (b[0] == xACK || b[0] == xNAK) {
			return b[0], nil
		}
	}
	return 0, errOTAControlTimeout
}

func (c *atClient) sendPacket(ctx context.Context, packet []byte) error {
	for attempt := 0; attempt < 10; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Complete this packet before observing cancellation; CAN is only valid at a packet boundary.
		if err := c.writeBinary(packet); err != nil {
			return err
		}
		answer, err := c.control(ctx, 5*time.Second, false)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil && answer == xACK {
			return nil
		}
		if err != nil && !errors.Is(err, errOTAControlTimeout) {
			return err
		}
	}
	return errors.New("OTA retransmission limit reached")
}

func (c *atClient) uploadXMODEM(ctx context.Context, image []byte, progress func(int)) error {
	if _, err := c.control(ctx, 30*time.Second, true); err != nil {
		return err
	}
	for offset, index := 0, 1; offset < len(image); offset, index = offset+1024, index+1 {
		packet := make([]byte, 1029)
		packet[0], packet[1], packet[2] = xSTX, byte(index), ^byte(index)
		for i := 3; i < 1027; i++ {
			packet[i] = 0x1a
		}
		count := copy(packet[3:1027], image[offset:])
		crc := xmodemCRC(packet[3:1027])
		packet[1027], packet[1028] = byte(crc>>8), byte(crc)
		if err := c.sendPacket(ctx, packet); err != nil {
			return err
		}
		progress(offset + count)
	}
	return c.sendPacket(ctx, []byte{xEOT})
}

// OTA terminal responses can start with leftover CAN/ACK bytes followed by CRLF.
// No writes are allowed while waiting for the device to restore its AT parser.
func (c *atClient) otaTerminal(timeout time.Duration) ([]string, error) {
	deadline := time.Now().Add(timeout)
	var line []byte
	var lines []string
	for time.Now().Before(deadline) {
		var b [1]byte
		n, err := c.port.Read(b[:])
		if err != nil {
			return nil, fmt.Errorf("read OTA result: %w", err)
		}
		if n == 0 {
			continue
		}
		if b[0] == '\n' {
			response := string(line)
			line = nil
			switch response {
			case "OK":
				return lines, nil
			case "ERROR":
				for _, l := range lines {
					if len(l) > 5 && l[:5] == "+ERR:" {
						return nil, atError{l[5:]}
					}
				}
				return nil, errors.New("OTA failed")
			default:
				if len(response) > 0 && response[0] == '+' && !(len(response) >= 5 && response[:5] == "+LOG:") {
					lines = append(lines, response)
				}
			}
			if len(lines) > 20 {
				return nil, errors.New("too many OTA result lines")
			}
		} else if b[0] >= 32 && b[0] <= 126 {
			line = append(line, b[0])
			if len(line) > maxATLineBytes {
				return nil, errors.New("OTA result line too long")
			}
		}
	}
	return nil, errOTAResultTimeout
}
