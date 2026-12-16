package device

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

const (
	AgentMateBLEServiceUUID = "fd620001-9c4e-4b3a-8f1a-41474d415445"
	AgentMateBLERXCharUUID  = "fd620002-9c4e-4b3a-8f1a-41474d415445"
	AgentMateBLETXCharUUID  = "fd620003-9c4e-4b3a-8f1a-41474d415445"
)

type TransportKind string

const (
	TransportSerial TransportKind = "serial"
	TransportBLE    TransportKind = "ble"
)

type BLEAdvertisement struct {
	Identifier        string    `json:"identifier"`
	Name              string    `json:"name"`
	RSSI              int       `json:"rssi"`
	DeviceIDHint      string    `json:"device_id_hint,omitempty"`
	PairedFlag        bool      `json:"paired_flag"`
	PairingWindowOpen bool      `json:"pairing_window_open"`
	FactoryMode       bool      `json:"factory_mode"`
	LastSeenAt        time.Time `json:"last_seen_at"`
}

// ParseManufacturerData decodes the 12-byte AgentMate BLE manufacturer payload:
// [0..1]=0xFFFF, [2..3]="AM", [4]=0x02 (proto), [5]=flags, [6..11]=6-byte device_id tail.
func ParseManufacturerData(data []byte) (hint string, paired, pairingOpen, factory, ok bool) {
	if len(data) < 12 {
		return "", false, false, false, false
	}
	if data[0] != 0xff || data[1] != 0xff || data[2] != 'A' || data[3] != 'M' || data[4] != 0x02 {
		return "", false, false, false, false
	}
	flags := data[5]
	return hex.EncodeToString(data[6:12]), flags&0x01 != 0, flags&0x02 != 0, flags&0x04 != 0, true
}

type BLELink interface {
	MaxWriteLen() int
	WriteChunk(chunk []byte) error
	ReadNotification(deadline time.Time) ([]byte, error)
	Close() error
}

type BLECentral interface {
	Supported() bool
	AdapterState() string
	SetScan(active bool) error
	Discoveries() []BLEAdvertisement
	Connect(ctx context.Context, identifier string) (BLELink, error)
	Close() error
}

type unsupportedBLECentral struct{}

func (unsupportedBLECentral) Supported() bool                 { return false }
func (unsupportedBLECentral) AdapterState() string            { return "unsupported" }
func (unsupportedBLECentral) SetScan(bool) error              { return ErrUnsupported }
func (unsupportedBLECentral) Discoveries() []BLEAdvertisement { return nil }
func (unsupportedBLECentral) Connect(context.Context, string) (BLELink, error) {
	return nil, ErrUnsupported
}
func (unsupportedBLECentral) Close() error { return nil }

type bleSession struct {
	link    BLELink
	cipher  *bleCipherState
	reasm   bleReassembler
	rxLines bytes.Buffer
}

func newBLEATClient(link BLELink, logger *slog.Logger) *atClient {
	return &atClient{
		ble: &bleSession{
			link:   link,
			cipher: newBLECipherState(true),
		},
		logger: logger,
	}
}

func (s *bleSession) enableEncryption(h2dKey, d2hKey []byte) error {
	return s.cipher.enable(h2dKey, d2hKey)
}

func (s *bleSession) resetInput() error {
	s.reasm.reset()
	s.rxLines.Reset()
	return nil
}

func (s *bleSession) close() error {
	return s.link.Close()
}

func (s *bleSession) writeLine(line string, deadline time.Time) error {
	if time.Now().After(deadline) {
		return errors.New("AT write timeout")
	}
	return s.writeFrame([]byte(line+"\r\n"), s.link.MaxWriteLen(), deadline, s.link.WriteChunk)
}

func (s *bleSession) writeFrame(plain []byte, limit int, deadline time.Time, write func([]byte) error) error {
	chunks, err := s.cipher.packChunks(plain, limit)
	if err != nil {
		return fmt.Errorf("encode BLE AT frame: %w", err)
	}
	for _, chunk := range chunks {
		if time.Now().After(deadline) {
			return errors.New("AT write timeout")
		}
		if err := write(chunk); err != nil {
			return fmt.Errorf("write BLE AT chunk: %w", err)
		}
	}
	return nil
}

func (s *bleSession) popBufferedLine() (string, bool, error) {
	raw := s.rxLines.Bytes()
	idx := bytes.IndexByte(raw, '\n')
	if idx < 0 {
		if len(raw) > maxATLineBytes {
			s.rxLines.Reset()
			return "", false, errors.New("AT response line too long")
		}
		return "", false, nil
	}
	lineBytes := make([]byte, idx+1)
	_, _ = s.rxLines.Read(lineBytes)
	if len(lineBytes) > maxATLineBytes {
		return "", false, errors.New("AT response line too long")
	}
	for _, b := range lineBytes {
		if b != '\r' && b != '\n' && (b < 32 || b > 126) {
			return "", false, errors.New("non-ASCII AT response")
		}
	}
	text := strings.TrimSuffix(strings.TrimSuffix(string(lineBytes), "\n"), "\r")
	return text, true, nil
}

func (s *bleSession) readLine(deadline time.Time) (string, error) {
	for {
		line, ok, err := s.popBufferedLine()
		if err != nil {
			return "", err
		}
		if ok {
			return line, nil
		}
		if !time.Now().Before(deadline) {
			return "", errBLETimeout
		}
		chunk, err := s.link.ReadNotification(deadline)
		if err != nil {
			return "", fmt.Errorf("read BLE AT response: %w", err)
		}
		if len(chunk) == 0 {
			continue
		}
		enc, frame, complete, err := s.reasm.feed(chunk)
		if err != nil {
			return "", err
		}
		if !complete {
			continue
		}
		plain, err := s.cipher.openFrame(enc, frame)
		if err != nil {
			return "", err
		}
		s.rxLines.Write(plain)
	}
}
