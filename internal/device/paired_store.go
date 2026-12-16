package device

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"agentmate/internal/securestore"
)

const pairedStoreSchema = 1

type PairedDevice struct {
	DeviceID      string    `json:"device_id"`
	Model         string    `json:"model,omitempty"`
	Name          string    `json:"name,omitempty"`
	BLEIdentifier string    `json:"ble_identifier,omitempty"`
	AutoConnect   bool      `json:"ble_auto_connect"`
	LTKHex        string    `json:"ltk,omitempty"`
	PendingLTKHex string    `json:"pending_ltk,omitempty"`
	PairedAt      time.Time `json:"paired_at,omitempty"`
	LastSeenAt    time.Time `json:"last_seen_at,omitempty"`
}

func (d PairedDevice) LTKBytes() ([]byte, bool) {
	if !validHex(d.LTKHex, 64) {
		return nil, false
	}
	raw, err := hex.DecodeString(d.LTKHex)
	return raw, err == nil && len(raw) == 32
}

func (d PairedDevice) PendingLTKBytes() ([]byte, bool) {
	if !validHex(d.PendingLTKHex, 64) {
		return nil, false
	}
	raw, err := hex.DecodeString(d.PendingLTKHex)
	return raw, err == nil && len(raw) == 32
}

type pairedStoreFile struct {
	Schema  int            `json:"schema"`
	Devices []PairedDevice `json:"devices"`
}

type PairedStore struct {
	mu   sync.Mutex
	path string
	byID map[string]PairedDevice
}

func NewPairedStore(path string) (*PairedStore, error) {
	s := &PairedStore{
		path: path,
		byID: make(map[string]PairedDevice),
	}
	if path == "" {
		return s, nil
	}
	var disk pairedStoreFile
	err := securestore.Read(path, &disk)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load paired devices: %w", err)
	}
	if disk.Schema != pairedStoreSchema {
		return nil, fmt.Errorf("unsupported paired devices schema %d", disk.Schema)
	}
	for _, item := range disk.Devices {
		if !validHex(item.DeviceID, 32) {
			return nil, errors.New("invalid device_id in paired devices store")
		}
		if item.LTKHex != "" && !validHex(item.LTKHex, 64) {
			return nil, errors.New("invalid ltk in paired devices store")
		}
		if item.PendingLTKHex != "" && !validHex(item.PendingLTKHex, 64) {
			return nil, errors.New("invalid pending_ltk in paired devices store")
		}
		s.byID[item.DeviceID] = item
	}
	return s, nil
}

func (s *PairedStore) Get(deviceID string) (PairedDevice, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.byID[deviceID]
	return d, ok
}

func (s *PairedStore) FindByBLEIdentifier(bleID string) (PairedDevice, bool) {
	if bleID == "" {
		return PairedDevice{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.byID {
		if strings.EqualFold(d.BLEIdentifier, bleID) {
			return d, true
		}
	}
	return PairedDevice{}, false
}

func (s *PairedStore) List() []PairedDevice {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PairedDevice, 0, len(s.byID))
	for _, d := range s.byID {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DeviceID < out[j].DeviceID })
	return out
}

// StagePendingLTK persists a candidate LTK before AT+PAIRCOMMIT is transmitted,
// ensuring crash recovery if the commit response is lost over the air.
func (s *PairedStore) StagePendingLTK(deviceID, bleID, name, model, pendingLTKHex string) error {
	if !validHex(deviceID, 32) || !validHex(pendingLTKHex, 64) {
		return errors.New("invalid pending pairing record")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.byID[deviceID]
	rec.DeviceID = deviceID
	if bleID != "" {
		rec.BLEIdentifier = bleID
	}
	if name != "" {
		rec.Name = name
	}
	if model != "" {
		rec.Model = model
	}
	rec.PendingLTKHex = pendingLTKHex
	s.byID[deviceID] = rec
	return s.saveLocked()
}

// CommitPairing promotes a verified LTK (or PendingLTK) to active paired status.
func (s *PairedStore) CommitPairing(deviceID, bleID, name, model, ltkHex string, now time.Time) error {
	if !validHex(deviceID, 32) || !validHex(ltkHex, 64) {
		return errors.New("invalid committed pairing record")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Clear any stale BLEIdentifier collision on another device record.
	if bleID != "" {
		for id, other := range s.byID {
			if id != deviceID && strings.EqualFold(other.BLEIdentifier, bleID) {
				other.BLEIdentifier = ""
				s.byID[id] = other
			}
		}
	}
	rec := s.byID[deviceID]
	rec.DeviceID = deviceID
	if bleID != "" {
		rec.BLEIdentifier = bleID
	}
	if name != "" {
		rec.Name = name
	}
	if model != "" {
		rec.Model = model
	}
	rec.LTKHex = ltkHex
	rec.PendingLTKHex = ""
	rec.AutoConnect = true
	if rec.PairedAt.IsZero() {
		rec.PairedAt = now.UTC()
	}
	rec.LastSeenAt = now.UTC()
	s.byID[deviceID] = rec
	return s.saveLocked()
}

func (s *PairedStore) ClearPendingLTK(deviceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.byID[deviceID]
	if !ok {
		return nil
	}
	rec.PendingLTKHex = ""
	if rec.LTKHex == "" {
		delete(s.byID, deviceID)
	} else {
		s.byID[deviceID] = rec
	}
	return s.saveLocked()
}

func (s *PairedStore) SetAutoConnect(deviceID string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.byID[deviceID]
	if !ok || rec.LTKHex == "" {
		return ErrNotFound
	}
	rec.AutoConnect = enabled
	s.byID[deviceID] = rec
	return s.saveLocked()
}

func (s *PairedStore) UpdateBLEEndpoint(deviceID, bleID, name string, seenAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.byID[deviceID]
	if !ok || rec.LTKHex == "" {
		return
	}
	changed := false
	if bleID != "" && rec.BLEIdentifier != bleID {
		rec.BLEIdentifier = bleID
		changed = true
	}
	if name != "" && rec.Name != name {
		rec.Name = name
		changed = true
	}
	rec.LastSeenAt = seenAt.UTC()
	s.byID[deviceID] = rec
	if changed {
		_ = s.saveLocked()
	}
}

func (s *PairedStore) Remove(deviceID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byID[deviceID]; !ok {
		return false, nil
	}
	delete(s.byID, deviceID)
	if err := s.saveLocked(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *PairedStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	items := make([]PairedDevice, 0, len(s.byID))
	for _, d := range s.byID {
		items = append(items, d)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].DeviceID < items[j].DeviceID })
	return securestore.Write(s.path, pairedStoreFile{
		Schema:  pairedStoreSchema,
		Devices: items,
	})
}
