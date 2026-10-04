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
)

type record struct {
	status     ClientStatus
	lease      string
	stream     chan Envelope
	registered time.Time
	revoked    bool
}
type stored struct {
	message Envelope
	at      time.Time
}
type Server struct {
	mu       sync.Mutex
	source   Source
	usage    Usage
	logger   *slog.Logger
	access   Access
	info     AccessInfo
	epoch    string
	sequence uint64
	records  map[string]*record
	leases   map[string]*record
	history  []stored
}

func NewServer(source Source, usage Usage, access Access, info AccessInfo, logger *slog.Logger) *Server {
	return &Server{source: source, usage: usage, logger: logger, access: access, info: info, epoch: RandomID(), records: map[string]*record{}, leases: map[string]*record{}}
}
func equal(a, b []byte) bool             { return subtle.ConstantTimeCompare(a, b) == 1 }
func (s *Server) AccessInfo() AccessInfo { return s.info }
func (s *Server) snapshot() *Snapshot {
	status := s.source.Snapshot()
	wire := make([]WireSession, 0, len(status.Sessions))
	for i := range status.Sessions {
		status.Sessions[i].SourceID = s.access.ServerID
		status.Sessions[i].SourceEpoch = s.epoch
		status.Sessions[i].HostLabel = "LOCAL"
		session := status.Sessions[i]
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
}
func (s *Server) expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, rec := range s.records {
		if !rec.revoked && now.Sub(rec.status.LastSeen) > OfflineAfter {
			s.disconnectLocked(rec)
			s.logger.Info("subscription offline", "name", rec.status.Name)
		}
	}
}
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v2/subscriptions/register", s.register)
	mux.HandleFunc("GET /v2/subscriptions/stream", s.stream)
	mux.HandleFunc("POST /v2/subscriptions/report", s.report)
	mux.HandleFunc("POST /v2/subscriptions/unregister", s.unregister)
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
	if Decode(w, r, &input) != nil || !validIdentity(input.NodeID) || !validIdentity(input.Generation) || len(input.Name) > 128 {
		http.Error(w, "invalid registration", 400)
		return
	}
	if input.Protocol != Protocol {
		http.Error(w, "unsupported remote protocol; upgrade all nodes", 426)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.records[input.NodeID] == nil && len(s.records) >= 256 {
		http.Error(w, "subscription capacity reached", 503)
		return
	}
	if old := s.records[input.NodeID]; old != nil {
		if !old.revoked && time.Since(old.status.LastSeen) < OfflineAfter && (old.stream != nil || time.Since(old.registered) < 5*time.Second) {
			http.Error(w, "subscription instance already connected", 409)
			return
		}
		s.disconnectLocked(old)
	}
	now := time.Now()
	rec := &record{lease: RandomID(), registered: now, status: ClientStatus{NodeID: input.NodeID, Name: input.Name, LastSeen: now, Active: input.Active, Generation: input.Generation}}
	s.records[input.NodeID] = rec
	s.leases[rec.lease] = rec
	s.logger.Info("subscription registered", "name", input.Name)
	JSON(w, 201, Registered{Protocol: Protocol, NodeID: s.access.ServerID, Lease: rec.lease, Epoch: s.epoch})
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
			s.logger.Info("subscription disconnected", "name", rec.status.Name)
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
		_, err = fmt.Fprintf(w, "id: %s:%d\nevent: %s\ndata: %s\n\n", e.Epoch, e.Sequence, e.Kind, data)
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
	if Decode(w, r, &input) != nil || !validIdentity(input.Generation) {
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
	rec.status.Active = input.Active
	rec.status.Generation = input.Generation
	rec.status.LastSeen = time.Now()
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
func (s *Server) List() []ClientStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ClientStatus, 0, len(s.records))
	for _, rec := range s.records {
		status := rec.status
		status.Online = status.Online && !rec.revoked && time.Since(status.LastSeen) <= OfflineAfter
		out = append(out, status)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeID < out[j].NodeID })
	return out
}
