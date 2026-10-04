package device

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"agentmate/internal/codexusage"
	"agentmate/internal/service"
	"time"
)

func TestGuardedOperationReportsSerialResult(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m, err := New(service.NewManager(time.Minute, logger), codexusage.New(), logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 32)
	port := &fakePort{answer: func(string) string { return "OK\r\n" }}
	c := &connection{mgr: m, status: Status{DeviceID: id, State: "online"}, client: &atClient{port: port}, jobs: make(chan job, 8)}
	m.byID[id] = c
	done, err := m.Execute(id, "show_info", "", 10, func() error { return errors.New("selection changed") })
	if err != nil {
		t.Fatal(err)
	}
	c.handleJob(<-c.jobs)
	if result := <-done; result == nil || len(port.sent) != 0 {
		t.Fatal("rejected operation wrote to serial")
	}
	m.mu.Lock()
	c.jobPending = false
	m.mu.Unlock()
	done, err = m.Execute(id, "show_info", "", 10, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	c.handleJob(<-c.jobs)
	if result := <-done; result != nil || len(port.sent) != 1 {
		t.Fatal("operation result", result, len(port.sent))
	}
}
