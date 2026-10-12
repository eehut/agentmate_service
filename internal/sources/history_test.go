package sources

import (
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"agentmate/internal/model"
	"agentmate/internal/nodeconfig"
	"agentmate/internal/remote"
	"agentmate/internal/service"
)

func TestRemoteHistoryScopeAndSnapshotReplay(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	local := service.NewManager(time.Minute, logger)
	local.SetNodeID("local")
	_, _ = local.Apply(model.AgentEvent{Provider: "codex", SessionID: "same", Event: model.EventEnded})
	m := &Manager{local: local, logger: logger, source: newSource(), config: nodeconfig.Config{NodeID: "local", Sources: []nodeconfig.Source{{ID: "a", Name: "WSL", Enabled: true}, {ID: "b", Name: "SRV", Enabled: true}}}, connections: map[string]*connection{}}
	base := time.Now()
	for _, id := range []string{"a", "b"} {
		c := &connection{serverID: id, epoch: "epoch", projected: newSource()}
		m.connections[id] = c
		c.projected.apply(&remote.Snapshot{Sessions: []remote.WireSession{{Session: model.Session{Provider: "codex", SessionID: "same", State: model.StateEnded, LastEventAt: base}}}}, id+":epoch")
	}
	ref := model.SessionRef{SourceID: "a", SourceEpoch: "epoch", Provider: "codex", SessionID: "same"}
	old := ref
	old.SourceEpoch = "old"
	if err := m.DeleteEnded(old); !errors.Is(err, service.ErrSessionNotFound) {
		t.Fatalf("old epoch accepted: %v", err)
	}
	changes, cancel := m.Subscribe()
	defer cancel()
	if err := m.DeleteEnded(ref); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changes:
	default:
		t.Fatal("remote history deletion was not published")
	}
	if m.Snapshot().Total != 2 || local.Snapshot().Total != 1 {
		t.Fatal("deletion affected a different source")
	}
	c := m.connections["a"]
	apply := func(state string, at time.Time) {
		c.projected.apply(&remote.Snapshot{Sessions: []remote.WireSession{{Session: model.Session{Provider: "codex", SessionID: "same", State: state, LastEventAt: at}}}}, c.serverID+":"+c.epoch)
	}
	apply(model.StateEnded, base)
	c.projected.offline()
	if m.Snapshot().Total != 2 || m.ClearEnded("a", "epoch") != 0 || len(c.projected.Snapshot().Sessions) != 1 {
		t.Fatal("snapshot replay restored history or changed the remote source")
	}
	apply(model.StateWorking, base.Add(time.Second))
	if m.Snapshot().Total != 3 || m.ClearEnded("a", "epoch") != 0 || !errors.Is(m.DeleteEnded(ref), service.ErrSessionNotEnded) {
		t.Fatal("resumed session was hidden or deletable")
	}
	apply(model.StateEnded, base.Add(2*time.Second))
	if m.ClearEnded("a", "epoch") != 1 || m.Snapshot().Total != 2 {
		t.Fatal("source-scoped cleanup failed")
	}
	c.epoch = "new"
	apply(model.StateEnded, base.Add(2*time.Second))
	if m.Snapshot().Total != 3 {
		t.Fatal("deletion leaked into a restarted source")
	}
	if m.ClearEnded("", "") != 3 || m.Snapshot().Total != 0 || local.Snapshot().Total != 0 {
		t.Fatal("bulk cleanup did not include local and remote ended sessions")
	}
	if len(c.projected.Snapshot().Sessions) != 1 {
		t.Fatal("remote history deletion modified the source snapshot")
	}
}
