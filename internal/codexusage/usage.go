// Package codexusage reads account quota windows from the local Codex app-server.
package codexusage

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type Window struct {
	UsedPercent        *float64 `json:"usedPercent"`
	WindowDurationMins *int     `json:"windowDurationMins"`
	ResetsAt           *int64   `json:"resetsAt"`
}

type Limit struct {
	ID        string  `json:"id"`
	Name      string  `json:"name,omitempty"`
	Primary   *Window `json:"primary,omitempty"`
	Secondary *Window `json:"secondary,omitempty"`
}

type Snapshot struct {
	Available bool      `json:"available"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	Limits    []Limit   `json:"limits,omitempty"`
}

type Collector struct {
	mu       sync.RWMutex
	snapshot Snapshot
}

func New() *Collector { return &Collector{} }

func (c *Collector) Snapshot() Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.snapshot
}

// Run refreshes the account quota once per minute. A failed read clears the
// previous data so an expired quota value is never presented as current.
func (c *Collector) Run(stop <-chan struct{}) {
	c.refresh()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			c.refresh()
		case <-stop:
			return
		}
	}
}

func (c *Collector) refresh() {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	limits, err := readLimits(ctx)
	updated := Snapshot{}
	if err == nil {
		updated = Snapshot{Available: true, UpdatedAt: time.Now(), Limits: limits}
	}
	c.mu.Lock()
	c.snapshot = updated
	c.mu.Unlock()
}

type response struct {
	ID     *int            `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func readLimits(ctx context.Context) ([]Limit, error) {
	conn, err := dialAppServer(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := send(conn, 1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "agentmate", "title": "AgentMate", "version": "1"}}); err != nil {
		return nil, err
	}
	if _, err := receive(conn, 1); err != nil {
		return nil, err
	}
	if err := conn.writeJSON(map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
		return nil, err
	}
	if err := send(conn, 2, "account/rateLimits/read", nil); err != nil {
		return nil, err
	}
	result, err := receive(conn, 2)
	if err != nil {
		return nil, err
	}
	var payload struct {
		RateLimits          *rawLimit           `json:"rateLimits"`
		RateLimitsByLimitID map[string]rawLimit `json:"rateLimitsByLimitId"`
	}
	if err := json.Unmarshal(result, &payload); err != nil {
		return nil, err
	}
	if len(payload.RateLimitsByLimitID) == 0 && payload.RateLimits != nil {
		payload.RateLimitsByLimitID = map[string]rawLimit{payload.RateLimits.LimitID: *payload.RateLimits}
	}
	if len(payload.RateLimitsByLimitID) == 0 {
		return nil, errors.New("no rate limit data")
	}
	limits := make([]Limit, 0, len(payload.RateLimitsByLimitID))
	for id, raw := range payload.RateLimitsByLimitID {
		limits = append(limits, Limit{ID: id, Name: raw.LimitName, Primary: raw.Primary, Secondary: raw.Secondary})
	}
	sort.Slice(limits, func(i, j int) bool { return limits[i].ID < limits[j].ID })
	return limits, nil
}

type rawLimit struct {
	LimitID   string  `json:"limitId"`
	LimitName string  `json:"limitName"`
	Primary   *Window `json:"primary"`
	Secondary *Window `json:"secondary"`
}

func send(conn *appServerConn, id int, method string, params any) error {
	request := map[string]any{"id": id, "method": method}
	if params != nil {
		request["params"] = params
	}
	return conn.writeJSON(request)
}

func receive(conn *appServerConn, id int) (json.RawMessage, error) {
	for {
		messageBytes, err := conn.readMessage()
		if err != nil {
			return nil, err
		}
		var message response
		if err := json.Unmarshal(messageBytes, &message); err != nil {
			return nil, err
		}
		if message.ID == nil || *message.ID != id {
			continue
		}
		if message.Error != nil {
			return nil, fmt.Errorf("Codex app-server: %s", message.Error.Message)
		}
		if len(message.Result) == 0 {
			return nil, errors.New("empty Codex app-server response")
		}
		return message.Result, nil
	}
}

type appServerConn struct {
	net.Conn
	reader *bufio.Reader
}

func dialAppServer(ctx context.Context) (*appServerConn, error) {
	base := os.Getenv("CODEX_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		base = filepath.Join(home, ".codex")
	}
	path := filepath.Join(base, "app-server-control", "app-server-control.sock")
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		conn.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(nonce[:])
	if _, err := fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", key); err != nil {
		conn.Close()
		return nil, err
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		conn.Close()
		return nil, err
	}
	accept := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(accept[:]) {
		conn.Close()
		return nil, fmt.Errorf("Codex app-server WebSocket upgrade failed: %s", resp.Status)
	}
	return &appServerConn{Conn: conn, reader: reader}, nil
}

func (c *appServerConn) writeJSON(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return c.writeFrame(1, data)
}

func (c *appServerConn) writeFrame(opcode byte, payload []byte) error {
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	header := []byte{0x80 | opcode, 0x80}
	switch {
	case len(payload) < 126:
		header[1] |= byte(len(payload))
	case len(payload) <= 65535:
		header[1] |= 126
		header = binary.BigEndian.AppendUint16(header, uint16(len(payload)))
	default:
		header[1] |= 127
		header = binary.BigEndian.AppendUint64(header, uint64(len(payload)))
	}
	header = append(header, mask[:]...)
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	frame := append(header, payload...)
	for len(frame) > 0 {
		n, err := c.Write(frame)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		frame = frame[n:]
	}
	return nil
}

func (c *appServerConn) readMessage() ([]byte, error) {
	var message bytes.Buffer
	for {
		var header [2]byte
		if _, err := io.ReadFull(c.reader, header[:]); err != nil {
			return nil, err
		}
		if header[1]&0x80 != 0 {
			return nil, errors.New("masked server WebSocket frame")
		}
		length := uint64(header[1] & 0x7f)
		if length == 126 {
			var b [2]byte
			if _, err := io.ReadFull(c.reader, b[:]); err != nil {
				return nil, err
			}
			length = uint64(binary.BigEndian.Uint16(b[:]))
		} else if length == 127 {
			var b [8]byte
			if _, err := io.ReadFull(c.reader, b[:]); err != nil {
				return nil, err
			}
			length = binary.BigEndian.Uint64(b[:])
		}
		if length > 2<<20 {
			return nil, errors.New("Codex app-server message too large")
		}
		data := make([]byte, int(length))
		if _, err := io.ReadFull(c.reader, data); err != nil {
			return nil, err
		}
		switch header[0] & 0x0f {
		case 1, 0: // text or continuation
			message.Write(data)
			if message.Len() > 2<<20 {
				return nil, errors.New("Codex app-server message too large")
			}
			if header[0]&0x80 != 0 {
				return message.Bytes(), nil
			}
		case 9: // ping
			if err := c.writeFrame(10, data); err != nil {
				return nil, err
			}
		case 8: // close
			return nil, io.EOF
		}
	}
}
