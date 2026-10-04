package remote

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentmate/internal/device"
)

type record struct {
	status     ProxyStatus
	lease      string
	stream     chan Envelope
	registered time.Time
	revoked    bool
}
type stored struct {
	message Envelope
	at      time.Time
}
type operation struct {
	deviceID string
	Operation
	generation string
	expires    time.Time
}

type Server struct {
	mu         sync.Mutex
	source     Source
	usage      Usage
	logger     *slog.Logger
	access     Access
	info       AccessInfo
	epoch      string
	sequence   uint64
	records    map[string]*record
	leases     map[string]*record
	history    []stored
	operations map[string]*operation
}

func NewServer(source Source, usage Usage, access Access, info AccessInfo, logger *slog.Logger) *Server {
	return &Server{source: source, usage: usage, logger: logger, access: access, info: info, epoch: RandomID(), records: map[string]*record{}, leases: map[string]*record{}, operations: map[string]*operation{}}
}
func equal(a, b []byte) bool             { return subtle.ConstantTimeCompare(a, b) == 1 }
func (s *Server) AccessInfo() AccessInfo { return s.info }
func (s *Server) snapshot() *Snapshot {
	status := s.source.Snapshot()
	wire := make([]WireSession, 0, len(status.Sessions))
	for _, session := range status.Sessions {
		wire = append(wire, WireSession{Session: session, TaskSeconds: session.TaskSeconds, TaskRunningAt: session.TaskRunningAt})
	}
	return &Snapshot{Status: status, Sessions: wire, Usage: s.usage.Snapshot(), At: time.Now()}
}
func (s *Server) Run(ctx context.Context) {
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, rec := range s.records {
			s.disconnectLocked(rec)
		}
	}()
	changes, cancel := s.source.Subscribe()
	defer func() { cancel() }()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	// All state publications contain full snapshots. Subscription happens before
	// the first publication, so a concurrent update cannot disappear at startup.
	s.publish(Envelope{Kind: "snapshot", Snapshot: s.snapshot()})
	for {
		select {
		case <-ctx.Done():
			return
		case change, ok := <-changes:
			if !ok {
				cancel()
				changes, cancel = s.source.Subscribe()
			}
			s.publish(Envelope{Kind: "snapshot", Snapshot: s.snapshot()})
			if ok && alertable(change.Kind) {
				s.publish(Envelope{Kind: "alert", Alert: &Alert{ID: RandomID(), Provider: change.Provider, SessionID: change.SessionID, Kind: change.Kind, At: change.At}})
			}
		case <-tick.C:
			s.publish(Envelope{Kind: "snapshot", Snapshot: s.snapshot()})
			s.expire()
		}
	}
}
func alertable(kind string) bool {
	return kind == "permission_required" || kind == "completed" || kind == "failed" || kind == "cancelled"
}
func (s *Server) publish(message Envelope) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sequence++
	message.Sequence = s.sequence
	message.Epoch = s.epoch
	s.history = append(s.history, stored{message: message, at: time.Now()})
	for len(s.history) > 1024 || len(s.history) > 0 && time.Since(s.history[0].at) > time.Minute {
		s.history = s.history[1:]
	}
	for _, rec := range s.records {
		if rec.stream != nil {
			select {
			case rec.stream <- message:
			default:
				s.disconnectLocked(rec)
			}
		}
	}
}
func (s *Server) disconnectLocked(rec *record) {
	if rec.stream != nil {
		close(rec.stream)
		rec.stream = nil
	}
	rec.revoked = true
	delete(s.leases, rec.lease)
	rec.status.Online = false
	rec.status.Active = false
	for _, op := range s.operations {
		if op.ProxyID == rec.status.ProxyID && (op.State == "queued" || op.State == "applying") {
			op.State = "failed"
			op.Error = "proxy disconnected"
			op.UpdatedAt = time.Now()
		}
	}
}
func (s *Server) expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, rec := range s.records {
		if !rec.revoked && now.Sub(rec.status.LastSeen) > OfflineAfter {
			s.disconnectLocked(rec)
			s.logger.Info("proxy offline", "name", rec.status.Name)
		}
	}
	for id, op := range s.operations {
		if (op.State == "queued" || op.State == "applying") && now.After(op.expires) {
			op.State = "failed"
			op.Error = "operation timed out"
			op.UpdatedAt = now
		}
		if now.Sub(op.UpdatedAt) > 10*time.Minute {
			delete(s.operations, id)
		}
	}
}
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/proxy/register", s.register)
	mux.HandleFunc("GET /v1/proxy/stream", s.stream)
	mux.HandleFunc("POST /v1/proxy/report", s.report)
	mux.HandleFunc("POST /v1/proxy/results", s.result)
	mux.HandleFunc("POST /v1/proxy/unregister", s.unregister)
	return mux
}
func bearer(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}
func (s *Server) authenticate(r *http.Request) *record {
	rec := s.leases[bearer(r)]
	if rec == nil || rec.revoked || time.Since(rec.status.LastSeen) > OfflineAfter {
		return nil
	}
	return rec
}
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if !equal([]byte(bearer(r)), []byte(s.access.Token)) {
		http.Error(w, "unauthorized", 401)
		return
	}
	var input Registration
	if Decode(w, r, &input) != nil || input.Protocol != Protocol || !validIdentity(input.ProxyID) || !validIdentity(input.Generation) || len(input.Name) > 128 {
		http.Error(w, "invalid registration", 400)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.records[input.ProxyID] == nil && len(s.records) >= 256 {
		http.Error(w, "proxy capacity reached", 503)
		return
	}
	if old := s.records[input.ProxyID]; old != nil {
		if !old.revoked && time.Since(old.status.LastSeen) < OfflineAfter && (old.stream != nil || time.Since(old.registered) < 5*time.Second) {
			http.Error(w, "proxy instance already connected", 409)
			return
		}
		s.disconnectLocked(old)
	}
	now := time.Now()
	rec := &record{lease: RandomID(), registered: now, status: ProxyStatus{ProxyID: input.ProxyID, Name: input.Name, LastSeen: now, Active: input.Active, Generation: input.Generation}}
	s.records[input.ProxyID] = rec
	s.leases[rec.lease] = rec
	s.logger.Info("proxy registered", "name", input.Name)
	JSON(w, 201, Registered{Protocol: Protocol, ServerID: s.access.ServerID, Lease: rec.lease, Epoch: s.epoch})
}
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	controller := http.NewResponseController(w)
	s.mu.Lock()
	rec := s.authenticate(r)
	if rec == nil {
		s.mu.Unlock()
		http.Error(w, "unauthorized", 401)
		return
	}
	if rec.stream != nil {
		s.mu.Unlock()
		http.Error(w, "stream already connected", 409)
		return
	}
	queue := make(chan Envelope, 256)
	rec.stream = queue
	rec.status.Online = true
	var initial []Envelope
	last := r.Header.Get("Last-Event-ID")
	parts := strings.Split(last, ":")
	valid := false
	if len(parts) == 2 && parts[0] == s.epoch {
		seq, err := strconv.ParseUint(parts[1], 10, 64)
		if err == nil && seq <= s.sequence && len(s.history) > 0 && seq >= s.history[0].message.Sequence-1 {
			valid = true
			for _, item := range s.history {
				if item.message.Sequence > seq {
					initial = append(initial, item.message)
				}
			}
		}
	}
	if !valid {
		initial = []Envelope{{Epoch: s.epoch, Sequence: s.sequence, Kind: "snapshot", Snapshot: s.snapshot()}}
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if rec.stream == queue {
			s.disconnectLocked(rec)
			s.logger.Info("proxy disconnected", "name", rec.status.Name)
		}
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(e Envelope) error {
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if e.Kind == "command" {
			_, err = fmt.Fprintf(w, "event: command\ndata: %s\n\n", data)
		} else {
			_, err = fmt.Fprintf(w, "id: %s:%d\nevent: %s\ndata: %s\n\n", e.Epoch, e.Sequence, e.Kind, data)
		}
		if err != nil {
			return err
		}
		return controller.Flush()
	}
	for _, e := range initial {
		if err := send(e); err != nil {
			return
		}
	}
	tick := time.NewTicker(Heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case e, ok := <-queue:
			if !ok {
				return
			}
			if send(e) != nil {
				return
			}
		case <-tick.C:
			_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			if controller.Flush() != nil {
				return
			}
		}
	}
}
func (s *Server) report(w http.ResponseWriter, r *http.Request) {
	var input Report
	if Decode(w, r, &input) != nil || !validIdentity(input.Generation) || len(input.Devices) > 64 {
		http.Error(w, "invalid report", 400)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.authenticate(r)
	if rec == nil {
		http.Error(w, "unauthorized", 401)
		return
	}
	if rec.status.Generation != input.Generation || !input.Active {
		for _, op := range s.operations {
			if op.ProxyID == rec.status.ProxyID && (op.State == "queued" || op.State == "applying") {
				op.State = "failed"
				op.Error = "selection changed"
				op.UpdatedAt = time.Now()
			}
		}
	}
	rec.status.Active = input.Active
	rec.status.Generation = input.Generation
	rec.status.Devices = input.Devices
	rec.status.LastSeen = time.Now()
	w.WriteHeader(204)
}
func (s *Server) result(w http.ResponseWriter, r *http.Request) {
	var input Operation
	if Decode(w, r, &input) != nil || (input.State != "succeeded" && input.State != "failed" && input.State != "applying") || len(input.Error) > 1024 {
		http.Error(w, "invalid result", 400)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.authenticate(r)
	if rec == nil {
		http.Error(w, "unauthorized", 401)
		return
	}
	op := s.operations[input.ID]
	if op == nil || op.ProxyID != rec.status.ProxyID {
		http.Error(w, "operation not found", 404)
		return
	}
	if op.State == "queued" || op.State == "applying" {
		if !rec.status.Active || op.generation != rec.status.Generation {
			op.State, op.Error = "failed", "selection changed"
		} else if time.Now().After(op.expires) {
			op.State, op.Error = "failed", "operation timed out"
		} else {
			op.State = input.State
			op.Error = input.Error
		}
		op.UpdatedAt = time.Now()
	}
	w.WriteHeader(204)
}
func (s *Server) unregister(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.authenticate(r)
	if rec == nil {
		http.Error(w, "unauthorized", 401)
		return
	}
	s.disconnectLocked(rec)
	w.WriteHeader(204)
}
func (s *Server) List() []ProxyStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ProxyStatus, 0, len(s.records))
	for _, rec := range s.records {
		status := rec.status
		status.Online = status.Online && !rec.revoked && time.Since(status.LastSeen) <= OfflineAfter
		status.Devices = append([]device.Status(nil), status.Devices...)
		out = append(out, status)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProxyID < out[j].ProxyID })
	return out
}
func (s *Server) Queue(proxyID, deviceID, kind, setting string, value int) (Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.records[proxyID]
	if rec == nil || rec.stream == nil || rec.revoked || time.Since(rec.status.LastSeen) > OfflineAfter {
		return Operation{}, fmt.Errorf("proxy offline")
	}
	if !rec.status.Active {
		return Operation{}, fmt.Errorf("proxy is using another server")
	}
	found := false
	for _, d := range rec.status.Devices {
		if d.DeviceID == deviceID && d.State == "online" {
			found = true
		}
	}
	if !found {
		return Operation{}, fmt.Errorf("device offline")
	}
	if len(s.operations) >= 4096 {
		return Operation{}, fmt.Errorf("operation capacity reached")
	}
	for _, op := range s.operations {
		if op.ProxyID == proxyID && op.deviceID == deviceID && (op.State == "queued" || op.State == "applying") {
			return Operation{}, fmt.Errorf("another operation is pending")
		}
	}
	id := RandomID()
	expires := time.Now().Add(10 * time.Second)
	cmd := Command{ID: id, DeviceID: deviceID, Kind: kind, Setting: setting, Value: value, Generation: rec.status.Generation, ExpiresAt: expires}
	op := &operation{deviceID: deviceID, Operation: Operation{ID: id, ProxyID: proxyID, State: "queued", UpdatedAt: time.Now()}, generation: cmd.Generation, expires: expires}
	select {
	case rec.stream <- Envelope{Kind: "command", Command: &cmd, Epoch: s.epoch}:
		s.operations[id] = op
		return op.Operation, nil
	default:
		s.disconnectLocked(rec)
		return Operation{}, fmt.Errorf("proxy connection overloaded")
	}
}
func (s *Server) Operation(id string) (Operation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.operations[id]
	if !ok {
		return Operation{}, false
	}
	if (op.State == "queued" || op.State == "applying") && time.Now().After(op.expires) {
		op.State, op.Error = "failed", "operation timed out"
		op.UpdatedAt = time.Now()
	}
	return op.Operation, true
}
