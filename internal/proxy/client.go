package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentmate/internal/remote"
)

func (m *Manager) connect(ctx context.Context, c *connection) {
	if c.config.Token == "" || c.config.Fingerprint == "" {
		m.setState(c, "unconfigured", "Access token and certificate fingerprint required")
		return
	}
	tlsConfig, err := remote.PinnedTLS(c.config.Fingerprint)
	if err != nil {
		m.setState(c, "error", err.Error())
		return
	}
	transport := &http.Transport{TLSClientConfig: tlsConfig, DialContext: (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 10 * time.Second, MaxIdleConnsPerHost: 4}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	delay := time.Second
	for ctx.Err() == nil {
		m.setState(c, "connecting", "")
		started := time.Now()
		err := m.session(ctx, c, client)
		if ctx.Err() != nil {
			return
		}
		message := "Connection lost"
		if err != nil {
			message = err.Error()
		}
		m.setState(c, "offline", message)
		if time.Since(started) > 30*time.Second {
			delay = time.Second
		}
		wait := delay + time.Duration(rand.Int64N(int64(delay/4)+1))
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay *= 2
		if delay > 30*time.Second {
			delay = 30 * time.Second
		}
	}
}
func post(ctx context.Context, client *http.Client, base, path, token string, value any, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(base, "/")+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("server request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		return fmt.Errorf("server returned HTTP %d", response.StatusCode)
	}
	if result != nil {
		return json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(result)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	return nil
}
func (m *Manager) session(parent context.Context, c *connection, client *http.Client) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	report := m.report(c)
	m.mu.Lock()
	name := m.config.Name
	proxyID := m.config.ProxyID
	m.mu.Unlock()
	registration := remote.Registration{Protocol: remote.Protocol, ProxyID: proxyID, Name: name, Active: report.Active, Generation: report.Generation}
	var registered remote.Registered
	if err := post(ctx, client, c.config.URL, "/v1/proxy/register", c.config.Token, registration, &registered); err != nil {
		return err
	}
	if registered.Protocol != remote.Protocol || len(registered.Lease) != 64 || len(registered.ServerID) != 64 {
		return fmt.Errorf("unsupported registration response")
	}
	// Only reconnects within this process may resume. New processes and source
	// switches always begin with a fresh snapshot, never historical alerts.
	lastID := ""
	m.mu.Lock()
	if c.epoch == registered.Epoch {
		lastID = c.lastID
	} else {
		c.lastID = ""
		c.seen = map[string]time.Time{}
		c.snapshot = nil
		if m.config.Selected == c.config.ID {
			m.source.apply(nil, c.config.ID+":"+registered.Epoch+":"+m.generation)
		}
	}
	c.epoch = registered.Epoch
	c.lease = registered.Lease
	c.serverID = registered.ServerID
	m.mu.Unlock()
	defer func() {
		cleanup, cancelCleanup := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelCleanup()
		_ = post(cleanup, client, c.config.URL, "/v1/proxy/unregister", registered.Lease, struct{}{}, nil)
	}()
	if err := post(ctx, client, c.config.URL, "/v1/proxy/report", registered.Lease, m.report(c), nil); err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(c.config.URL, "/")+"/v1/proxy/stream", nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+registered.Lease)
	request.Header.Set("Accept", "text/event-stream")
	if lastID != "" {
		request.Header.Set("Last-Event-ID", lastID)
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("stream connection failed")
	}
	defer response.Body.Close()
	if response.StatusCode != 200 || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		return fmt.Errorf("stream returned HTTP %d", response.StatusCode)
	}
	m.setState(c, "online", "")
	var lastRead atomic.Int64
	lastRead.Store(time.Now().UnixNano())
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if time.Since(time.Unix(0, lastRead.Load())) >= remote.OfflineAfter {
					cancel()
					return
				}
			}
		}
	}()
	go func() {
		defer workers.Done()
		tick := time.NewTicker(remote.Heartbeat)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.signal:
				if post(ctx, client, c.config.URL, "/v1/proxy/report", registered.Lease, m.report(c), nil) != nil {
					cancel()
					return
				}
			case <-tick.C:
				if post(ctx, client, c.config.URL, "/v1/proxy/report", registered.Lease, m.report(c), nil) != nil {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); workers.Wait() }()
	defer m.setState(c, "offline", "Connection lost")
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	var data strings.Builder
	id := ""
	var sequence uint64
	haveSequence := false
	if lastID != "" {
		_, raw, _ := strings.Cut(lastID, ":")
		sequence, err = strconv.ParseUint(raw, 10, 64)
		haveSequence = err == nil
	}
	for scanner.Scan() {
		lastRead.Store(time.Now().UnixNano())
		line := scanner.Text()
		if line == "" {
			if data.Len() > 0 {
				var envelope remote.Envelope
				if err := json.Unmarshal([]byte(data.String()), &envelope); err != nil {
					return fmt.Errorf("invalid stream message")
				}
				if envelope.Epoch != registered.Epoch {
					return fmt.Errorf("stream epoch changed")
				}
				if envelope.Kind == "command" && envelope.Command != nil {
					command := *envelope.Command
					workers.Add(1)
					go func() { defer workers.Done(); m.execute(ctx, c, client, registered.Lease, command) }()
				} else {
					if envelope.Kind != "snapshot" && envelope.Kind != "alert" {
						return fmt.Errorf("unsupported stream message")
					}
					if id != fmt.Sprintf("%s:%d", envelope.Epoch, envelope.Sequence) {
						return fmt.Errorf("invalid stream sequence")
					}
					// A full snapshot repairs a missing replay window. Alerts
					// cannot bridge gaps; restart without a resume position.
					if haveSequence && envelope.Sequence <= sequence {
						data.Reset()
						id = ""
						continue
					}
					if (!haveSequence || envelope.Sequence != sequence+1) && envelope.Kind != "snapshot" {
						m.mu.Lock()
						c.lastID = ""
						m.mu.Unlock()
						return fmt.Errorf("stream sequence gap")
					}
					sequence = envelope.Sequence
					haveSequence = true
					m.receive(c, envelope)
					if id != "" {
						m.mu.Lock()
						c.lastID = id
						m.mu.Unlock()
					}
				}
			}
			data.Reset()
			id = ""
			continue
		}
		if strings.HasPrefix(line, "id:") {
			id = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		}
		if strings.HasPrefix(line, "data:") {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			if data.Len() > 4<<20 {
				return fmt.Errorf("stream message too large")
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("stream interrupted")
	}
	return fmt.Errorf("stream closed")
}
func (m *Manager) execute(ctx context.Context, c *connection, client *http.Client, lease string, command remote.Command) {
	result := remote.Operation{ID: command.ID, State: "failed"}
	err := m.guard(ctx, c, command)
	m.mu.Lock()
	devices := m.devices
	if _, duplicate := c.seen["command:"+command.ID]; duplicate {
		m.mu.Unlock()
		return
	}
	c.seen["command:"+command.ID] = time.Now()
	m.mu.Unlock()
	if err == nil && devices == nil {
		err = fmt.Errorf("device manager unavailable")
	}
	if err == nil {
		done, queueErr := devices.Execute(command.DeviceID, command.Kind, command.Setting, command.Value, func() error {
			err := m.guard(ctx, c, command)
			if err == nil {
				go func() {
					_ = post(ctx, client, c.config.URL, "/v1/proxy/results", lease, remote.Operation{ID: command.ID, State: "applying"}, nil)
				}()
			}
			return err
		})
		err = queueErr
		if err == nil {
			timer := time.NewTimer(time.Until(command.ExpiresAt))
			select {
			case err = <-done:
			case <-ctx.Done():
				err = fmt.Errorf("connection closed")
			case <-timer.C:
				err = fmt.Errorf("operation timed out")
			}
			timer.Stop()
		}
	}
	if err == nil {
		result.State = "succeeded"
	} else {
		result.Error = err.Error()
	}
	_ = post(ctx, client, c.config.URL, "/v1/proxy/results", lease, result, nil)
	select {
	case c.signal <- struct{}{}:
	default:
	}
}
