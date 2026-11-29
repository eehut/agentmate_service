package device

import (
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"agentmate/internal/codexusage"
	"agentmate/internal/model"
	"agentmate/internal/service"
)

func TestProjectNameEncoding(t *testing.T) {
	cases := []struct{ cwd, project, want string }{
		{"/Users/test/智能 助手,+%#", "ignored", "%E6%99%BA%E8%83%BD%20%E5%8A%A9%E6%89%8B%2C%2B%25%23"},
		{"/tmp/agentmate/", "ignored", "agentmate"},
		{`C:\work\My Project`, "", "My%20Project"},
		{"", "fallback", "fallback"}, {"", "", ""}, {"/", "", ""},
		{"/tmp/a\x00\r\n\u0085b", "", "ab"}, {"/tmp/a\xffb", "", "ab"},
		{"/tmp/a-_.~", "", "a-_.~"},
	}
	for _, tc := range cases {
		got := projectName(model.Session{CWD: tc.cwd, Project: tc.project})
		if got != tc.want {
			t.Errorf("project %q: got %q want %q", tc.cwd, got, tc.want)
		}
	}
	encoded := projectName(model.Session{CWD: "/tmp/" + strings.Repeat("智", 30)})
	decoded, err := url.PathUnescape(encoded)
	if err != nil || !utf8.ValidString(decoded) || len(decoded) != 63 {
		t.Fatalf("UTF-8 limit: %q %v", decoded, err)
	}
	s := model.Session{Provider: "codex", State: model.StateWorking, CWD: "/tmp/" + strings.Repeat("智", 30)}
	cmd := sessionCommand(strings.Repeat("a", 32), projected{key: "s1", revision: 1, payload: sessionPayload(s), session: s}, time.Now())
	fields := strings.Split(strings.TrimPrefix(cmd, "AT+SESSION="), ",")
	if len(fields) != 15 || fields[12] != encoded || len(cmd)+2 > maxATLineBytes {
		t.Fatalf("SESSION fields or size: %v", fields)
	}
	p := &fakePort{answer: func(string) string { return "OK\r\n" }}
	if _, err := (&atClient{port: p}).command(cmd, time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestDirectoryChangeIncrementsRevision(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sessions := service.NewManager(time.Minute, logger)
	event := model.AgentEvent{Provider: "codex", SessionID: "same", Event: model.EventWorking, CWD: "/tmp/first"}
	if _, err := sessions.Apply(event); err != nil {
		t.Fatal(err)
	}
	m, _ := New(sessions, codexusage.New(), logger, nil)
	c := &connection{mgr: m, status: Status{MaxSessions: 4}, desired: map[string]projected{}}
	c.desired = c.desiredSessions()
	key := m.sessionKey("codex:same")
	event.Event = model.EventHeartbeat
	event.CWD = "/tmp/second"
	if _, err := sessions.Apply(event); err != nil {
		t.Fatal(err)
	}
	next := c.desiredSessions()[key]
	if next.revision != 2 || !strings.Contains(next.payload, ",second,LOCAL,S1") {
		t.Fatalf("directory update: %+v", next)
	}
}

func TestAgySessionProjectionOmitsUnsupportedContext(t *testing.T) {
	s := model.Session{Provider: "agy", SessionID: "conv-1", State: model.StateWorking, CWD: "/tmp/demo", HostLabel: "LOCAL", SessionShortName: "S3"}
	got := selected(model.Status{Sessions: []model.Session{s}}, 8)
	if len(got) != 1 || got[0].Provider != "agy" {
		t.Fatalf("agy session was not selected for device projection: %+v", got)
	}
	cmd := sessionCommand("epoch", projected{key: "k1", revision: 1, payload: sessionPayload(s), session: s}, time.Now())
	fields := strings.Split(strings.TrimPrefix(cmd, "AT+SESSION="), ",")
	if len(fields) != 15 || fields[3] != "agy" || fields[4] != model.StateWorking ||
		fields[8] != "" || fields[9] != "" || fields[10] != "" || fields[11] != "" ||
		fields[12] != "demo" || fields[13] != "LOCAL" || fields[14] != "S3" {
		t.Fatalf("unexpected AGY AT+SESSION fields: %v", fields)
	}
}

func TestATLineBoundaries(t *testing.T) {
	for _, n := range []int{510, 511} {
		p := &fakePort{answer: func(string) string { return "OK\r\n" }}
		_, err := (&atClient{port: p}).command(strings.Repeat("A", n), time.Second)
		if (err == nil) != (n == 510) {
			t.Fatalf("command length %d: %v", n, err)
		}
	}
	for _, n := range []int{510, 511} {
		p := &fakePort{}
		p.input.WriteString("+" + strings.Repeat("A", n-1) + "\r\n")
		_, err := (&atClient{port: p}).readLine(time.Now().Add(time.Second))
		if (err == nil) != (n == 510) {
			t.Fatalf("response length %d: %v", n, err)
		}
	}
	for _, line := range []string{"AT+X=中文", "AT+X=a\nb", "AT+X=\x00"} {
		if _, err := (&atClient{port: &fakePort{}}).command(line, time.Second); err == nil {
			t.Fatal("accepted invalid command")
		}
	}
}

func TestUsageResetOffsetAndUnknownPercentage(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	reset := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC).Unix()
	duration := 10080
	snapshot := codexusage.Snapshot{Available: true, UpdatedAt: time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC), Limits: []codexusage.Limit{{ID: "quota", Secondary: &codexusage.Window{ResetsAt: &reset, WindowDurationMins: &duration}}}}
	commands := usageCommandsInLocation(strings.Repeat("a", 32), snapshot, 8, location)
	fields := strings.Split(strings.TrimPrefix(commands[0], "AT+USAGE="), ",")
	if len(fields) != 9 || fields[3] != "secondary" || fields[4] != "-" || fields[5] != strconv.FormatInt(reset, 10) || fields[6] != "604800" || fields[8] != "-300" {
		t.Fatalf("future DST offset/unknown percentage: %v", fields)
	}
	if utcOffsetMinutes(snapshot.UpdatedAt, location) != -240 {
		t.Fatal("test must cross DST transition")
	}
	snapshot.Limits[0].Secondary.ResetsAt = nil
	if got := usageCommandsInLocation("epoch", snapshot, 8, location)[0]; !strings.HasSuffix(got, ",-") {
		t.Fatalf("unknown reset offset: %s", got)
	}
}

func timeReply(command string) string {
	f := strings.Split(strings.TrimPrefix(command, "AT+TIME="), ",")
	return "+TIME:" + f[0] + ",123," + f[1] + "\r\nOK\r\n"
}

type staticQuota struct{ snapshot codexusage.Snapshot }

func (q staticQuota) Snapshot() codexusage.Snapshot { return q.snapshot }

func TestClockRefreshAndStrictResponse(t *testing.T) {
	location := time.FixedZone("East", 480*60)
	reset := time.Now().Add(7 * 24 * time.Hour).Unix()
	duration := 10080
	snapshot := codexusage.Snapshot{Available: true, UpdatedAt: time.Now(), Limits: []codexusage.Limit{{ID: "quota", Secondary: &codexusage.Window{ResetsAt: &reset, WindowDurationMins: &duration}}}}
	m := &Manager{location: func() *time.Location { return location }, usage: staticQuota{snapshot}, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	p := &fakePort{answer: func(command string) string {
		if strings.HasPrefix(command, "AT+TIME=") {
			return timeReply(command)
		}
		return "OK\r\n"
	}}
	c := &connection{mgr: m, client: &atClient{port: p}, status: Status{MaxUsageEntries: 8}}
	if err := c.syncTime(); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(strings.TrimSpace(p.sent[0]), ",480") {
		t.Fatalf("clock command: %v", p.sent)
	}
	count := len(p.sent)
	if err := c.refreshClock(); err != nil || len(p.sent) != count {
		t.Fatalf("unnecessary refresh: %v", err)
	}
	location = time.FixedZone("West", -300*60)
	if err := c.refreshClock(); err != nil {
		t.Fatal(err)
	}
	if len(p.sent) != count+4 || !strings.HasSuffix(strings.TrimSpace(p.sent[count]), ",-300") || !strings.HasPrefix(p.sent[count+1], "AT+USAGEBEGIN=") {
		t.Fatalf("zone refresh: %v", p.sent)
	}
	if !strings.HasSuffix(strings.TrimSpace(p.sent[count+2]), ",-300") {
		t.Fatalf("quota offset did not refresh: %v", p.sent)
	}
	c.lastOffset = -240 // Same location, but a DST transition changed the offset.
	if err := c.refreshClock(); err != nil || len(p.sent) != count+8 {
		t.Fatalf("DST refresh: %v", err)
	}
	for _, reply := range []string{"+TIME:1,2\r\nOK\r\n", "+TIME:1,2,999\r\nOK\r\n"} {
		p.answer = func(string) string { return reply }
		if err := c.syncTime(); err == nil {
			t.Fatal("accepted old/mismatched TIME response")
		}
	}
}

func TestHostTimezoneReload(t *testing.T) {
	t.Setenv("TZ", "UTC")
	h := newHostTimezone()
	now := time.Now()
	first := h.at(now)
	if utcOffsetMinutes(now, first) != 0 {
		t.Fatal("UTC source")
	}
	t.Setenv("TZ", "Asia/Shanghai")
	next := h.at(now.Add(2 * time.Second))
	if next == first || utcOffsetMinutes(now, next) != 480 {
		t.Fatal("timezone change not reloaded")
	}
	if h.at(now.Add(4*time.Second)) != next {
		t.Fatal("unchanged timezone should retain identity")
	}
	t.Setenv("TZ", filepath.Join(t.TempDir(), "missing-zone"))
	if h.at(now.Add(6*time.Second)) != next {
		t.Fatal("invalid zone must preserve last known zone")
	}
}

func TestShowInfoQueueAndDispatch(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := &Manager{byID: map[string]*connection{}, history: map[string]deviceRecord{}, logger: logger}
	if err := m.ShowInfo("id", 10); err != ErrOffline {
		t.Fatalf("offline: %v", err)
	}
	p := &fakePort{answer: func(string) string { return "OK\r\n" }}
	c := &connection{mgr: m, client: &atClient{port: p}, jobs: make(chan job, 1), status: Status{DeviceID: "id", State: "factory"}}
	m.byID["id"] = c
	if err := m.ShowInfo("id", 10); err != ErrConflict {
		t.Fatalf("factory: %v", err)
	}
	c.status.State = "online"
	if err := m.ShowInfo("id", 61); err == nil {
		t.Fatal("invalid seconds accepted")
	}
	if err := m.ShowInfo("id", 10); err != nil {
		t.Fatal(err)
	}
	if err := m.ShowInfo("id", 0); err != ErrConflict {
		t.Fatalf("pending job: %v", err)
	}
	c.handleJob(<-c.jobs)
	c.jobPending = false
	if err := m.ShowInfo("id", 0); err != nil {
		t.Fatal(err)
	}
	c.handleJob(<-c.jobs)
	if strings.Join(p.sent, "") != "AT+SHOWINFO=10\r\nAT+SHOWINFO=0\r\n" {
		t.Fatalf("SHOWINFO: %v", p.sent)
	}
}

func TestHardwareProtocolOneUI(t *testing.T) {
	port := os.Getenv("AGENTMATE_TEST_PORT")
	if port == "" {
		t.Skip("set AGENTMATE_TEST_PORT for device integration")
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
	for _, provider := range []string{"codex", "claude"} {
		_, err = sessions.Apply(model.AgentEvent{Provider: provider, SessionID: "ui-integration", Event: model.EventWorking, CWD: "/tmp/智能 助手,+%", Timestamp: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
	}
	m, err := New(sessions, codexusage.New(), logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &connection{mgr: m, client: client, status: Status{DeviceID: h.ID, MaxSessions: h.Sessions, MaxUsageEntries: h.Usage}, desired: map[string]projected{}}
	defer func() {
		_, _ = client.command("AT+SHOWINFO=0", time.Second)
		for key := range c.desired {
			_, _ = client.command("AT+DELETE="+m.epoch+","+key, time.Second)
		}
		_, _ = client.command("AT+USAGECLEAR="+m.epoch+",codex", time.Second)
	}()
	if err := c.initialize(); err != nil {
		t.Fatal(err)
	}
	for key, p := range c.desired {
		lines, err := c.send("AT+GET=" + key)
		if err != nil || len(lines) != 1 {
			t.Fatalf("GET: %v %v", lines, err)
		}
		fields := strings.Split(strings.TrimPrefix(lines[0], "+SESSION:"), ",")
		if len(fields) != 15 || fields[4] != model.StateWorking || fields[12] != projectName(p.session) || fields[13] != p.session.HostLabel || fields[14] != p.session.SessionShortName {
			t.Fatalf("device project/state: %v", fields)
		}
	}
	lines, err := c.send("AT+TIME?")
	if err != nil || len(lines) != 1 {
		t.Fatalf("TIME: %v %v", lines, err)
	}
	f := strings.Split(strings.TrimPrefix(lines[0], "+TIME:"), ",")
	if len(f) != 4 || f[3] != strconv.Itoa(c.lastOffset) {
		t.Fatalf("TIME offset: %v", f)
	}
	used := 77.0
	duration := 10080
	reset := time.Now().Add(7 * 24 * time.Hour).Unix()
	snapshot := codexusage.Snapshot{Available: true, UpdatedAt: time.Now(), Limits: []codexusage.Limit{{ID: "test", Secondary: &codexusage.Window{UsedPercent: &used, WindowDurationMins: &duration, ResetsAt: &reset}, Primary: &codexusage.Window{WindowDurationMins: &duration, ResetsAt: &reset}}}}
	for _, command := range usageCommandsInLocation(m.epoch, snapshot, h.Usage, m.hostLocation()) {
		if _, err := c.send(command); err != nil {
			t.Fatal(err)
		}
	}
	c.handleJob(job{kind: "show_info", value: 10})
	lines, err = c.send("AT+SHOWINFO?")
	if err != nil || len(lines) != 1 || lines[0] == "+SHOWINFO:0" {
		t.Fatalf("information page: %v %v", lines, err)
	}
	c.handleJob(job{kind: "show_info", value: 0})
	lines, err = c.send("AT+SHOWINFO?")
	if err != nil || len(lines) != 1 || lines[0] != "+SHOWINFO:0" {
		t.Fatalf("close information page: %v %v", lines, err)
	}
	if err := c.ping(); err != nil {
		t.Fatal(err)
	}
	// A second handshake represents reconnection and must initialize again.
	if _, err := client.handshake(); err != nil {
		t.Fatal(err)
	}
	if err := c.initialize(); err != nil {
		t.Fatal(err)
	}
	t.Logf("protocol 2 UI integration passed: firmware=%s sessions=%d offset=%d", h.Firmware, len(c.desired), c.lastOffset)
}
