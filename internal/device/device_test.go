package device

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/model"
	"agentmate/internal/service"
	"go.bug.st/serial"
)

type fakePort struct {
	serial.Port
	input  bytes.Buffer
	sent   []string
	answer func(string) string
}

func (p *fakePort) Read(b []byte) (int, error) {
	if p.input.Len() == 0 {
		return 0, nil
	}
	return p.input.Read(b)
}
func (p *fakePort) Write(b []byte) (int, error) {
	s := string(b)
	p.sent = append(p.sent, s)
	if p.answer != nil {
		p.input.WriteString(p.answer(strings.TrimSuffix(s, "\r\n")))
	}
	return len(b), nil
}
func (p *fakePort) Close() error { return nil }
func (p *fakePort) ResetInputBuffer() error {
	p.input.Reset()
	return nil
}

func TestATCommandAndHandshake(t *testing.T) {
	deviceID := strings.Repeat("2", 32)
	p := &fakePort{answer: func(command string) string {
		if strings.HasPrefix(command, "AT+HELLO=") {
			nonce := strings.TrimPrefix(command, "AT+HELLO=2,")
			return "+HELLO:2,agentmate," + nonce + "," + deviceID + ",agentmate_esp32c3,v1.0,8,4,NORMAL\r\nOK\r\n"
		}
		return "+ERR:CAPACITY\r\nERROR\r\n"
	}}
	c := &atClient{port: p}
	h, err := c.handshake()
	if err != nil || h.ID != deviceID || h.Sessions != 8 || h.Usage != 4 || h.Mode != "NORMAL" {
		t.Fatalf("handshake: %+v %v", h, err)
	}
	if len(p.sent) != 1 || strings.Count(p.sent[0], ",") != 1 {
		t.Fatalf("commands: %v", p.sent)
	}
	if _, err := c.command("AT+SESSION=x", time.Second); err == nil || err.Error() != "device error: CAPACITY" {
		t.Fatalf("error response: %v", err)
	}
}

func TestRejectsNonAgentMateAndMalformedList(t *testing.T) {
	nonce := strings.Repeat("1", 32)
	id := strings.Repeat("2", 32)
	bad := []string{
		"+HELLO:2,other," + nonce + "," + id + ",device,v1.0,8,4,NORMAL",
		"+HELLO:2,agentmate," + strings.Repeat("9", 32) + "," + id + ",device,v1.0,8,4,NORMAL",
		"+HELLO:2,agentmate," + nonce + "," + id + ",device,v1.0,8,4,UNKNOWN",
	}
	for _, line := range bad {
		if _, err := parseHello([]string{line}, nonce); err == nil {
			t.Fatalf("accepted malformed HELLO: %s", line)
		}
	}
	h, err := parseHello([]string{"+HELLO:2,agentmate," + nonce + "," + id + ",device,v1.0,8,4,FACTORY"}, nonce)
	if err != nil || h.Mode != "FACTORY" {
		t.Fatalf("factory HELLO: %+v %v", h, err)
	}
	if _, _, err := parseList([]string{"+LIST:-,1,4", "+ITEM:s1,1"}); err == nil {
		t.Fatal("accepted item without epoch")
	}
	if _, _, err := parseList([]string{"+LIST:" + nonce + ",2,4", "+ITEM:s1,1", "+ITEM:s1,2"}); err == nil {
		t.Fatal("accepted duplicate item")
	}
}

func TestHandshakeIgnoresFactoryEchoAndLogs(t *testing.T) {
	p := &fakePort{answer: func(command string) string {
		nonce := strings.TrimPrefix(command, "AT+HELLO=2,")
		return command + "\r\n\r\n+LOG:1,INFO,agentmate,hello\r\n+HELLO:2,agentmate," + nonce + "," + strings.Repeat("2", 32) + ",agentmate_esp32c3,v1.0,8,4,FACTORY\r\nOK\r\n"
	}}
	h, err := (&atClient{port: p}).handshake()
	if err != nil || h.Mode != "FACTORY" {
		t.Fatalf("handshake with echo: %+v %v", h, err)
	}
}

func TestProbeRetriesAfterStaleSerialInput(t *testing.T) {
	attempts := 0
	p := &fakePort{answer: func(command string) string {
		attempts++
		if attempts == 1 {
			return "+ERR:UNKNOWN_COMMAND\r\nERROR\r\n"
		}
		nonce := strings.TrimPrefix(command, "AT+HELLO=2,")
		return "+HELLO:2,agentmate," + nonce + "," + strings.Repeat("2", 32) + ",agentmate_esp32c3,v1.0,8,4,NORMAL\r\nOK\r\n"
	}}
	h, err := (&atClient{port: p}).probe()
	if err != nil || h.Mode != "NORMAL" || attempts != 2 {
		t.Fatalf("probe: %+v %v, attempts=%d", h, err, attempts)
	}
}

func TestReportedDefaultCapacities(t *testing.T) {
	nonce := strings.Repeat("a", 32)
	response := "+HELLO:2,agentmate," + nonce + "," + strings.Repeat("b", 32) + ",AGM-C3,v1.1,8,4,NORMAL"
	h, err := parseHello([]string{response}, nonce)
	if err != nil {
		t.Fatal(err)
	}
	status := model.Status{}
	for i := 0; i < 9; i++ {
		status.Sessions = append(status.Sessions, model.Session{Provider: "codex", SessionID: string(rune('a' + i)), State: "working"})
	}
	if got := selected(status, h.Sessions); len(got) != 8 {
		t.Fatalf("reported session capacity not honored: %d", len(got))
	}
	quota := codexusage.Snapshot{Available: true, UpdatedAt: time.Unix(1000, 0)}
	for _, id := range []string{"a", "b", "c"} {
		quota.Limits = append(quota.Limits, codexusage.Limit{ID: id, Primary: &codexusage.Window{}, Secondary: &codexusage.Window{}})
	}
	if commands := usageCommands(nonce, quota, h.Usage); len(commands) != 4 {
		t.Fatalf("reported usage capacity not honored: %d", len(commands))
	}
}

func TestProjectionAndCapacity(t *testing.T) {
	now := time.Unix(1000, 0)
	s := model.Session{Provider: "codex", SessionID: "a", State: "working", TaskRunningAt: now.Add(-15 * time.Second)}
	p := projected{key: "s1", revision: 2, payload: sessionPayload(s), session: s}
	got := sessionCommand(strings.Repeat("a", 32), p, now)
	if !strings.HasSuffix(got, ",15,?,?,?,?,,LOCAL,S1") {
		t.Fatalf("Codex context fields: %q", got)
	}
	s.Provider = "claude"
	s.ContextUsage = nil
	p.payload = sessionPayload(s)
	p.session = s
	got = sessionCommand(strings.Repeat("a", 32), p, now)
	if !strings.HasSuffix(got, ",15,?,?,?,?,,LOCAL,S1") {
		t.Fatalf("Claude unknown context: %q", got)
	}
	status := model.Status{Sessions: []model.Session{{Provider: "codex", SessionID: "z", State: "ready"}, {Provider: "claude", SessionID: "p", State: "permission_required"}, {Provider: "codex", SessionID: "x", State: "ended"}}}
	chosen := selected(status, 1)
	if len(chosen) != 1 || chosen[0].SessionID != "p" {
		t.Fatalf("capacity selection: %+v", chosen)
	}
	u := codexusage.Snapshot{Available: true, UpdatedAt: now, Limits: []codexusage.Limit{{ID: "b", Primary: &codexusage.Window{}}, {ID: "a", Primary: &codexusage.Window{}, Secondary: &codexusage.Window{}}}}
	commands := usageCommands(strings.Repeat("a", 32), u, 2)
	if len(commands) != 2 || !strings.Contains(commands[0], ",l1,primary,-,0,0,") || !strings.Contains(commands[1], ",l1,secondary,-,0,0,") {
		t.Fatalf("usage capacity: %v", commands)
	}
	used := 77.0
	reset := int64(1791081577)
	duration := 10080
	u.Limits[1].Secondary = &codexusage.Window{UsedPercent: &used, ResetsAt: &reset, WindowDurationMins: &duration}
	commands = usageCommands(strings.Repeat("a", 32), u, 8)
	if len(commands) != 3 || !strings.Contains(commands[1], ",l1,secondary,7700,1791081577,604800,") {
		t.Fatalf("secondary usage command: %v", commands)
	}
}

func TestTaskStateProjection(t *testing.T) {
	s := model.Session{Provider: "codex", State: model.StateTaskFailed, LastTask: &model.TaskResult{Status: model.EventFailed, FinishedAt: time.Unix(100, 0)}}
	if got := sessionPayload(s); !strings.Contains(got, ",task_failed,failed,100,") {
		t.Fatalf("task state: %s", got)
	}
	s.State = model.StateThinking
	if got := sessionPayload(s); !strings.Contains(got, ",thinking,") {
		t.Fatalf("thinking state: %s", got)
	}
	status := model.Status{Sessions: []model.Session{
		{Provider: "codex", SessionID: "ready", State: model.StateReady},
		{Provider: "codex", SessionID: "success", State: model.StateTaskSuccess},
		{Provider: "codex", SessionID: "failed", State: model.StateTaskFailed},
		{Provider: "codex", SessionID: "working", State: model.StateWorking},
		{Provider: "codex", SessionID: "permission", State: model.StatePermissionRequired},
	}}
	chosen := selected(status, 4)
	for i, want := range []string{"permission", "failed", "success", "working"} {
		if chosen[i].SessionID != want {
			t.Fatalf("selected order: %+v", chosen)
		}
	}
}
func TestReconcileDeletesBeforeAdding(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sessions := service.NewManager(time.Minute, logger)
	_, _ = sessions.Apply(model.AgentEvent{Provider: "claude", SessionID: "new", Event: model.EventPermissionRequired, Timestamp: time.Now()})
	m, err := New(sessions, codexusage.New(), logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakePort{answer: func(string) string { return "OK\r\n" }}
	c := &connection{mgr: m, client: &atClient{port: p}, status: Status{MaxSessions: 1}, desired: map[string]projected{"old": {key: "old", revision: 1, payload: "codex,ready,-,0,0,,,,"}}}
	if err := c.reconcile(); err != nil {
		t.Fatal(err)
	}
	if len(p.sent) < 2 || !strings.HasPrefix(p.sent[0], "AT+DELETE=") || !strings.HasPrefix(p.sent[1], "AT+SESSION=") {
		t.Fatalf("commands: %v", p.sent)
	}
}

func TestFullSyncAdvancesExistingDeviceRevision(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sessions := service.NewManager(time.Minute, logger)
	_, _ = sessions.Apply(model.AgentEvent{Provider: "codex", SessionID: "existing", Event: model.EventWorking, Timestamp: time.Now()})
	m, err := New(sessions, codexusage.New(), logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := m.sessionKey("codex:existing")
	rev := uint64(5)
	p := &fakePort{answer: func(command string) string {
		switch {
		case command == "AT+LIST?":
			return "+LIST:" + m.epoch + ",1,1\r\n+ITEM:" + key + "," + strconv.FormatUint(rev, 10) + "\r\nOK\r\n"
		case strings.HasPrefix(command, "AT+SESSION="):
			fields := strings.Split(strings.TrimPrefix(command, "AT+SESSION="), ",")
			rev, _ = strconv.ParseUint(fields[2], 10, 64)
			return "OK\r\n"
		default:
			return "OK\r\n"
		}
	}}
	c := &connection{mgr: m, client: &atClient{port: p}, status: Status{DeviceID: strings.Repeat("a", 32), MaxSessions: 1}, desired: map[string]projected{}, everSelected: map[string]bool{}}
	if err := c.fullSync(); err != nil {
		t.Fatal(err)
	}
	if rev != 6 || len(p.sent) < 5 || !strings.HasPrefix(p.sent[1], "AT+SYNCBEGIN=") || !strings.HasPrefix(p.sent[2], "AT+SESSION=") || !strings.HasPrefix(p.sent[3], "AT+SYNCEND=") {
		t.Fatalf("full sync commands: %v rev=%d", p.sent, rev)
	}
}

func TestATCommandDebugLogsOmitPayload(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p := &fakePort{answer: func(string) string { return "OK\r\n" }}
	c := &atClient{port: p, logger: logger}
	command := "AT+SESSION=" + strings.Repeat("ab", 16) + ",s1,1,codex,ready,-,0,0,,,,"
	if _, err := c.command(command, time.Second); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, `op=SESSION`) || !strings.Contains(out, `result=ok`) {
		t.Fatalf("missing AT debug summary: %s", out)
	}
	if strings.Contains(out, command) || strings.Contains(out, "AT+SESSION=") {
		t.Fatalf("debug log leaked AT payload: %s", out)
	}
}

func TestSetStateLogsTransitions(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	m := &Manager{logger: logger, byID: map[string]*connection{}, history: map[string]deviceRecord{}}
	c := &connection{mgr: m, port: "/dev/cu.test", status: Status{DeviceID: strings.Repeat("a", 32), Port: "/dev/cu.test", State: "probing"}}
	c.setState("factory", "")
	c.setState("online", "")
	out := buf.String()
	if !strings.Contains(out, "device state changed") || !strings.Contains(out, "from=probing") || !strings.Contains(out, "to=factory") || !strings.Contains(out, "to=online") {
		t.Fatalf("missing state transition logs: %s", out)
	}
}

func TestHardwareHello(t *testing.T) {
	port := os.Getenv("AGENTMATE_TEST_PORT")
	if port == "" {
		t.Skip("set AGENTMATE_TEST_PORT to probe a connected device")
	}
	ports, err := discoverPorts(nil)
	t.Logf("automatic ports: %v (error: %v)", ports, err)
	c, err := openPort(port, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	time.Sleep(2 * time.Second)
	h, err := c.probe()
	if err != nil {
		t.Fatal(err)
	}
	if h.ID == "" || h.Sessions < 1 {
		t.Fatalf("unexpected HELLO result: %+v", h)
	}
	t.Logf("device %s model=%s firmware=%s sessions=%d usage=%d", h.ID, h.Model, h.Firmware, h.Sessions, h.Usage)
}

func TestSelectionPriorityGroupsAtCapacity(t *testing.T) {
	states := []string{model.StatePermissionRequired, model.StateWaitingForInput,
		model.StateTaskSuccess, model.StateTaskFailed, model.StateTaskCanceled,
		model.StateWorking, model.StateThinking, model.StateStale, model.StateReady}
	ids := []string{"b", "a", "c", "e", "d", "h", "g", "f", "i"}
	status := model.Status{}
	for i, state := range states {
		status.Sessions = append(status.Sessions, model.Session{Provider: "codex", SessionID: ids[i], State: state})
	}
	chosen := selected(status, 8)
	for i, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		if len(chosen) != 8 || chosen[i].SessionID != id {
			t.Fatalf("priority groups and stable tie order: %+v", chosen)
		}
	}
	for i, want := range []string{"a", "b", "c"} {
		if got := selected(status, 3); got[i].SessionID != want {
			t.Fatalf("attention and results must survive capacity trimming: %+v", got)
		}
	}
}

func TestCodexContextReconcile(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sessions := service.NewManager(time.Minute, logger)
	now := time.Now()
	_, _ = sessions.Apply(model.AgentEvent{Provider: "codex", SessionID: "context", Event: model.EventStarted, Timestamp: now})
	m, err := New(sessions, codexusage.New(), logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	port := &fakePort{answer: func(string) string { return "OK\r\n" }}
	c := &connection{mgr: m, client: &atClient{port: port}, status: Status{MaxSessions: 1}, desired: map[string]projected{}, everSelected: map[string]bool{}}
	for i, usage := range []*model.ContextUsage{
		{UsedTokens: 50000, WindowTokens: 200000, UsedPercent: 25, UpdatedAt: now},
		nil,
	} {
		if !sessions.UpdateContext("codex", "context", usage) {
			t.Fatal("context update rejected")
		}
		port.sent = nil
		if err := c.reconcile(); err != nil {
			t.Fatal(err)
		}
		var command string
		for _, sent := range port.sent {
			if strings.HasPrefix(sent, "AT+SESSION=") {
				command = sent
			}
		}
		fields := strings.Split(strings.TrimSpace(strings.TrimPrefix(command, "AT+SESSION=")), ",")
		if len(fields) != 15 {
			t.Fatalf("missing context SESSION: %v", port.sent)
		}
		if fields[2] != strconv.Itoa(i+1) {
			t.Fatalf("revision: %v", fields)
		}
		want := "?,?,?,?"
		if usage != nil {
			want = fmt.Sprintf("50000,200000,2500,%d", now.Unix())
		}
		if strings.Join(fields[8:12], ",") != want {
			t.Fatalf("context: %v", fields)
		}
		port.sent = nil
		if err := c.reconcile(); err != nil {
			t.Fatal(err)
		}
		for _, sent := range port.sent {
			if strings.HasPrefix(sent, "AT+SESSION=") {
				t.Fatal("unchanged context resent")
			}
		}
	}
}
