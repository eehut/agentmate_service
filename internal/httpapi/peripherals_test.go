package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentmate/internal/peripheral"
)

type peripheralFixture struct {
	state peripheral.Snapshot
	reads int
}

func (f *peripheralFixture) Snapshot() peripheral.Snapshot { f.reads++; return f.state }

func TestPeripheralAPIProtectedAndReadOnly(t *testing.T) {
	s, _ := panelFixture(t)
	now := time.Now().UTC()
	zero := 0
	f := &peripheralFixture{state: peripheral.Snapshot{Devices: []peripheral.Device{{ID: "opaque", Name: "Mouse", Kind: "mouse", Connected: true, BatteryPercent: &zero, ObservedAt: &now}}, UpdatedAt: &now, Stale: true, Error: "collection unavailable", Interval: 60}}
	s.peripherals = f
	origin, addr := "http://127.0.0.1:8765", "127.0.0.1:4000"
	w := panelRequest(s, http.MethodGet, "/v1/peripherals", "", origin, addr, nil)
	if w.Code != http.StatusUnauthorized || f.reads != 0 {
		t.Fatal("unauthenticated snapshot access", w.Code, f.reads)
	}
	cookie := setupPanel(t, s)
	w = panelRequest(s, http.MethodGet, "/v1/peripherals", "", origin, addr, cookie)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || f.reads != 1 {
		t.Fatal("snapshot response", w.Code, w.Body.String())
	}
	var got peripheral.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Stale || got.Error == "" || got.UpdatedAt == nil || len(got.Devices) != 1 || got.Devices[0].BatteryPercent == nil || *got.Devices[0].BatteryPercent != 0 {
		t.Fatalf("snapshot semantics: %+v", got)
	}
	for _, method := range []string{http.MethodPost, http.MethodPatch, http.MethodDelete} {
		w = panelRequest(s, method, "/v1/peripherals", "{}", origin, addr, cookie)
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatal("write allowed", method, w.Code)
		}
	}
	if f.reads != 1 {
		t.Fatal("write triggered collector")
	}
	s.peripherals = nil
	w = panelRequest(s, http.MethodGet, "/v1/peripherals", "", origin, addr, cookie)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Devices == nil || len(got.Devices) != 0 {
		t.Fatal("disabled response", w.Body.String())
	}
}

type displayFixture struct {
	peripheralFixture
	selected []string
}

func (f *displayFixture) SetDisplay(ids []string) error {
	f.selected = append([]string{}, ids...)
	return nil
}
func TestPeripheralDisplayProtected(t *testing.T) {
	s, _ := panelFixture(t)
	f := &displayFixture{}
	s.peripherals = f
	origin, addr := "http://127.0.0.1:8765", "127.0.0.1:4000"
	w := panelRequest(s, http.MethodPatch, "/v1/peripherals/display", `{"selected_ids":["m"]}`, origin, addr, nil)
	if w.Code != http.StatusUnauthorized || f.selected != nil {
		t.Fatal(w.Code)
	}
	cookie := setupPanel(t, s)
	w = panelRequest(s, http.MethodPatch, "/v1/peripherals/display", `{"selected_ids":["m"]}`, origin, addr, cookie)
	if w.Code != 200 || len(f.selected) != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	req := httptest.NewRequest(http.MethodPatch, origin+"/v1/peripherals/display", strings.NewReader(`{"selected_ids":[]}`))
	req.RemoteAddr = addr
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	s.routes().ServeHTTP(w, req)
	if w.Code != 403 || len(f.selected) != 1 {
		t.Fatal(w.Code)
	}
	for _, body := range []string{`{}`, `{"selected_ids":null}`, `{"selected_ids":[],"extra":1}`, `{"selected_ids":[]} {}`} {
		w = panelRequest(s, http.MethodPatch, "/v1/peripherals/display", body, origin, addr, cookie)
		if w.Code != 400 {
			t.Fatal(body, w.Code)
		}
	}
}
