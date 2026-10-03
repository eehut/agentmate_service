package device

import (
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/model"
	"agentmate/internal/service"
)

func TestUsageRefreshUsesAtomicBatch(t *testing.T) {
	used, mins := 42.0, 300
	source := staticQuota{codexusage.Snapshot{Available: true, UpdatedAt: time.Now(), Limits: []codexusage.Limit{{ID: "quota", Primary: &codexusage.Window{UsedPercent: &used, WindowDurationMins: &mins}}}}}
	m := &Manager{usage: source, epoch: strings.Repeat("a", 32), logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	p := &fakePort{answer: func(string) string { return "OK\r\n" }}
	c := &connection{mgr: m, client: &atClient{port: p}, status: Status{DeviceID: "device", MaxUsageEntries: 8}}
	if err := c.syncUsage(false, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if len(p.sent) != 3 || !strings.HasPrefix(p.sent[0], "AT+USAGEBEGIN=") || !strings.HasPrefix(p.sent[1], "AT+USAGE=") || !strings.HasPrefix(p.sent[2], "AT+USAGEEND=") {
		t.Fatalf("batch: %v", p.sent)
	}
	if strings.TrimPrefix(p.sent[0], "AT+USAGEBEGIN=") != strings.TrimPrefix(p.sent[2], "AT+USAGEEND=") {
		t.Fatal("begin/end mismatch")
	}
	if err := c.syncUsage(false, time.Time{}); err != nil || len(p.sent) != 3 {
		t.Fatalf("unchanged sync: %v", err)
	}
	source.snapshot.UpdatedAt = source.snapshot.UpdatedAt.Add(time.Minute)
	m.usage = source
	p.answer = func(command string) string {
		if strings.HasPrefix(command, "AT+USAGEEND=") {
			return "+ERR:BAD_STATE\r\nERROR\r\n"
		}
		return "OK\r\n"
	}
	old := c.lastUsage
	if err := c.syncUsage(false, time.Time{}); err == nil || c.lastUsage != old {
		t.Fatal("failed batch marked successful")
	}
	p.answer = func(string) string { return "OK\r\n" }
	if err := c.syncUsage(false, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(p.sent[len(p.sent)-1], ",3\r\n") {
		t.Fatalf("batch identifiers not advanced: %v", p.sent)
	}
	m.usage = staticQuota{}
	if err := c.syncUsage(false, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.sent[len(p.sent)-1], "AT+USAGECLEAR=") {
		t.Fatal("unavailable quota not cleared")
	}
}

func TestUsageBatchCommandFailureDoesNotCommit(t *testing.T) {
	mins := 300
	m := &Manager{usage: staticQuota{codexusage.Snapshot{Available: true, UpdatedAt: time.Now(), Limits: []codexusage.Limit{{ID: "quota", Primary: &codexusage.Window{WindowDurationMins: &mins}}}}}, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	p := &fakePort{answer: func(command string) string {
		if strings.HasPrefix(command, "AT+USAGE=") {
			return "+ERR:CAPACITY\r\nERROR\r\n"
		}
		return "OK\r\n"
	}}
	c := &connection{mgr: m, client: &atClient{port: p}, status: Status{MaxUsageEntries: 8}}
	if err := c.syncUsage(false, time.Time{}); err == nil {
		t.Fatal("capacity error ignored")
	}
	if len(p.sent) != 2 || c.lastUsage != "" {
		t.Fatalf("failed update committed: %v", p.sent)
	}
}

func TestHardwareUsageBatch(t *testing.T) {
	port := os.Getenv("AGENTMATE_TEST_PORT")
	if port == "" {
		t.Skip("set AGENTMATE_TEST_PORT for batch integration")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client, err := openPort(port, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()
	time.Sleep(2 * time.Second)
	_ = client.port.ResetInputBuffer()
	h, err := client.probe()
	if err != nil {
		t.Fatal(err)
	}
	if h.Mode != "NORMAL" {
		t.Fatalf("NORMAL required: %s", h.Mode)
	}
	sessions := service.NewManager(time.Minute, logger)
	_, err = sessions.Apply(model.AgentEvent{Provider: "codex", SessionID: "usage-batch-test", Event: model.EventCompleted, Timestamp: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = sessions.Apply(model.AgentEvent{Provider: "codex", SessionID: "usage-batch-test", Event: model.EventStarted, Timestamp: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(sessions, codexusage.New(), logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	used, primaryMins, weekMins, reset := 42.0, 300, 10080, time.Now().Add(5*time.Hour).Unix()
	snapshot := codexusage.Snapshot{Available: true, UpdatedAt: time.Now(), Limits: []codexusage.Limit{{ID: "quota", Primary: &codexusage.Window{UsedPercent: &used, WindowDurationMins: &primaryMins, ResetsAt: &reset}, Secondary: &codexusage.Window{UsedPercent: &used, WindowDurationMins: &weekMins, ResetsAt: &reset}}}}
	m.usage = staticQuota{snapshot}
	c := &connection{mgr: m, client: client, status: Status{DeviceID: h.ID, MaxSessions: h.Sessions, MaxUsageEntries: h.Usage}, desired: map[string]projected{}}
	defer func() {
		for key := range c.desired {
			_, _ = c.send("AT+DELETE=" + m.epoch + "," + key)
		}
		_, _ = c.send("AT+USAGECLEAR=" + m.epoch + ",codex")
	}()
	if err := c.initialize(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		used += .1
		snapshot.UpdatedAt = snapshot.UpdatedAt.Add(time.Minute)
		m.usage = staticQuota{snapshot}
		if err := c.syncUsage(false, time.Time{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Removing a window replaces the provider snapshot through another batch.
	snapshot.Limits[0].Secondary = nil
	snapshot.UpdatedAt = snapshot.UpdatedAt.Add(time.Minute)
	m.usage = staticQuota{snapshot}
	if err := c.syncUsage(false, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := c.ping(); err != nil {
		t.Fatal(err)
	}
	t.Log("initial synchronization, 12 quota batches, window removal and heartbeat passed")
}
