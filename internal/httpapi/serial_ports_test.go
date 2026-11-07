package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"agentmate/internal/device"
	"agentmate/internal/nodeconfig"
	"agentmate/internal/remote"
	"agentmate/internal/service"
	"agentmate/internal/sources"
)

type serialDevices struct {
	infoDevices
	selected []string
	calls    int
	err      error
}

func (d *serialDevices) Ports() device.PortSnapshot {
	ports := []device.SerialPort{{Name: "port-a", Present: true, State: "idle"}, {Name: "COM3", Present: true, State: "idle"}}
	for i := range ports {
		for _, name := range d.selected {
			ports[i].Selected = ports[i].Selected || name == ports[i].Name
		}
	}
	return device.PortSnapshot{Ports: ports, SelectedPorts: append([]string{}, d.selected...)}
}

func (d *serialDevices) SetPorts(_ context.Context, ports []string) error {
	d.calls++
	d.selected = append([]string{}, ports...)
	return d.err
}

func serialFixture(t *testing.T) (*Server, *serialDevices, string) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	local := service.NewManager(time.Minute, logger)
	path := filepath.Join(t.TempDir(), "config.json")
	sources, err := sources.New(path, local, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	d := &serialDevices{}
	return &Server{manager: local, statusSource: local, sources: sources, devices: d, logger: logger}, d, path
}

func TestSerialPortSelectionSavesReloadsAndPreservesConfig(t *testing.T) {
	s, d, path := serialFixture(t)
	config := s.sources.View().Config
	secret := remote.RandomID()
	config.Sources = []nodeconfig.Source{{ID: "remote", Name: "WSL", URL: "https://remote.example", Token: secret}}
	config.SessionTimeout = "30m"
	if err := s.sources.Update(config); err != nil {
		t.Fatal(err)
	}
	h := s.routes()
	w := localRequest(h, "GET", "/v1/serial-ports", nil, "", "127.0.0.1:4000")
	var got serialPortsView
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || !got.Enabled || !got.Configurable || len(got.Ports) != 2 || d.calls != 0 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("read-only inventory: %d %s", w.Code, w.Body.String())
	}
	for _, selection := range [][]string{{"port-a", "com3"}, {}} {
		w = localRequest(h, "PATCH", "/v1/serial-ports", map[string]any{"selected_ports": selection}, "http://127.0.0.1:8767", "127.0.0.1:4000")
		if w.Code != 200 || strings.Contains(w.Body.String(), secret) {
			t.Fatalf("selection: %d %s", w.Code, w.Body.String())
		}
		reloaded, err := nodeconfig.Load(path)
		if err != nil || !reflect.DeepEqual(reloaded.DevicePorts, d.selected) || reloaded.SessionTimeout != "30m" || reloaded.Sources[0].Token != secret || reloaded.Listen != config.Listen || reloaded.HookListen != config.HookListen {
			t.Fatal("selection lost unrelated settings or was not saved", err)
		}
		if len(selection) != len(d.selected) || len(selection) > 0 && d.selected[1] != "COM3" {
			t.Fatal("selection did not reach manager or normalize Windows names", d.selected)
		}
	}
	backups, err := filepath.Glob(path + ".agentmate-*.bak")
	if err != nil || len(backups) == 0 {
		t.Fatal("selection save did not back up configuration", err)
	}
}

func TestSerialPortSelectionRejectsUnsafeAndInvalidWrites(t *testing.T) {
	s, d, path := serialFixture(t)
	h := s.routes()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ origin, addr string }{
		{"http://evil.example", "127.0.0.1:4000"}, {"", "127.0.0.1:4000"}, {"http://127.0.0.1:8767", "192.168.1.10:4000"},
	} {
		w := localRequest(h, "PATCH", "/v1/serial-ports", map[string]any{"selected_ports": []string{"port-a"}}, tc.origin, tc.addr)
		if w.Code != 403 {
			t.Fatal("unsafe write allowed", w.Code)
		}
	}
	for _, body := range []string{`{}`, `{"selected_ports":null}`, `{"selected_ports":[""]}`, `{"selected_ports":["/etc/passwd"]}`, `{"selected_ports":["port-a","port-a"]}`, `{"selected_ports":["com3","COM3"]}`, `{"selected_ports":[],"extra":true}`, `{"selected_ports":[]} {}`, `{"selected_ports":true}`} {
		r := httptest.NewRequest("PATCH", "http://127.0.0.1:8767/v1/serial-ports", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:4000"
		r.Header.Set("Origin", "http://127.0.0.1:8767")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatalf("invalid selection %s: %d %s", body, w.Code, w.Body.String())
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) || d.calls != 0 {
		t.Fatal("rejected selection changed config or manager", err)
	}
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	w := localRequest(h, "PATCH", "/v1/serial-ports", map[string]any{"selected_ports": []string{"port-a"}}, "http://127.0.0.1:8767", "127.0.0.1:4000")
	if w.Code != 500 || d.calls != 0 || len(s.sources.View().Config.DevicePorts) != 0 {
		t.Fatalf("failed save changed live selection: %d %s", w.Code, w.Body.String())
	}
}

func TestSerialPortReleaseErrorsKeepSavedSelection(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
	}{{context.DeadlineExceeded, 504}, {errors.New("close failed"), 500}} {
		s, d, path := serialFixture(t)
		d.err = tc.err
		w := localRequest(s.routes(), "PATCH", "/v1/serial-ports", map[string]any{"selected_ports": []string{}}, "http://127.0.0.1:8767", "127.0.0.1:4000")
		reloaded, err := nodeconfig.Load(path)
		if w.Code != tc.code || err != nil || len(reloaded.DevicePorts) != 0 || d.calls != 1 || !strings.Contains(w.Body.String(), "selection saved") {
			t.Fatalf("release error lost selection: %d %s, %v", w.Code, w.Body.String(), err)
		}
	}
}

func TestSerialPortAPIRequiresPanelAuthentication(t *testing.T) {
	s, _ := panelFixture(t)
	d := &serialDevices{}
	s.devices = d
	origin, addr := "http://127.0.0.1:8765", "127.0.0.1:4000"
	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		w := panelRequest(s, method, "/v1/serial-ports", `{"selected_ports":[]}`, origin, addr, nil)
		if w.Code != http.StatusUnauthorized || d.calls != 0 {
			t.Fatal("unauthenticated serial port access", w.Code)
		}
	}
	cookie := setupPanel(t, s)
	if w := panelRequest(s, "GET", "/v1/serial-ports", "", origin, addr, cookie); w.Code != 200 {
		t.Fatal("authenticated inventory unavailable", w.Code)
	}
	s.devices = nil
	w := panelRequest(s, "GET", "/v1/serial-ports", "", origin, addr, cookie)
	var got serialPortsView
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Enabled || got.Configurable || got.Ports == nil || got.SelectedPorts == nil {
		t.Fatal("disabled inventory", w.Code, w.Body.String())
	}
	if w := localRequest(LocalHooks(s.manager, s.logger), "GET", "/v1/serial-ports", nil, "", addr); w.Code != 404 {
		t.Fatal("serial port API exposed on hook transport", w.Code)
	}
}
