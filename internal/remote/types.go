// Package remote implements the authenticated AgentMate proxy protocol.
package remote

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/device"
	"agentmate/internal/model"
	"agentmate/internal/service"
)

const Protocol = 1
const Heartbeat = 10 * time.Second
const OfflineAfter = 30 * time.Second

type Source interface {
	Snapshot() model.Status
	Subscribe() (<-chan service.Change, func())
}
type Usage interface{ Snapshot() codexusage.Snapshot }

type WireSession struct {
	model.Session
	TaskSeconds   uint32    `json:"task_seconds"`
	TaskRunningAt time.Time `json:"task_running_at,omitempty"`
}
type Snapshot struct {
	Status   model.Status        `json:"status"`
	Sessions []WireSession       `json:"sessions"`
	Usage    codexusage.Snapshot `json:"usage"`
	At       time.Time           `json:"at"`
}
type Envelope struct {
	Epoch    string    `json:"epoch"`
	Sequence uint64    `json:"sequence"`
	Kind     string    `json:"kind"`
	Snapshot *Snapshot `json:"snapshot,omitempty"`
	Alert    *Alert    `json:"alert,omitempty"`
	Command  *Command  `json:"command,omitempty"`
}
type Alert struct {
	ID        string    `json:"id"`
	Provider  string    `json:"provider"`
	SessionID string    `json:"session_id"`
	Kind      string    `json:"kind"`
	At        time.Time `json:"at"`
}
type Registration struct {
	Protocol   int    `json:"protocol"`
	ProxyID    string `json:"proxy_id"`
	Name       string `json:"name"`
	Active     bool   `json:"active"`
	Generation string `json:"generation"`
}
type Registered struct {
	Protocol int    `json:"protocol"`
	ServerID string `json:"server_id"`
	Lease    string `json:"lease"`
	Epoch    string `json:"epoch"`
}
type Report struct {
	Active     bool            `json:"active"`
	Generation string          `json:"generation"`
	Devices    []device.Status `json:"devices"`
}
type ProxyStatus struct {
	ProxyID    string          `json:"proxy_id"`
	Name       string          `json:"name"`
	Online     bool            `json:"online"`
	Active     bool            `json:"active"`
	Generation string          `json:"generation"`
	LastSeen   time.Time       `json:"last_seen"`
	Devices    []device.Status `json:"devices"`
}
type Command struct {
	ID         string    `json:"id"`
	DeviceID   string    `json:"device_id"`
	Kind       string    `json:"kind"`
	Setting    string    `json:"setting,omitempty"`
	Value      int       `json:"value"`
	Generation string    `json:"generation"`
	ExpiresAt  time.Time `json:"expires_at"`
}
type Operation struct {
	ID        string    `json:"id"`
	ProxyID   string    `json:"proxy_id"`
	State     string    `json:"state"`
	Error     string    `json:"error,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

func RandomID() string {
	data := make([]byte, 32)
	if _, err := rand.Read(data); err != nil {
		panic(fmt.Errorf("generate identity: %w", err))
	}
	return hex.EncodeToString(data)
}
func JSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
func Decode(w http.ResponseWriter, r *http.Request, value any) error {
	if r.Header.Get("Content-Type") != "application/json" {
		return fmt.Errorf("application/json required")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(value); err != nil {
		return fmt.Errorf("invalid JSON")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("exactly one JSON value required")
	}
	return nil
}

func validIdentity(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
