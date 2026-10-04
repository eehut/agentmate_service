package remote

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/service"
)

func testRelay(t *testing.T) (*Server, Access, tls.Certificate) {
	t.Helper()
	access, cert, err := LoadAccess(filepath.Join(t.TempDir(), "server.json"))
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := NewServer(service.NewManager(time.Minute, logger), codexusage.New(), access, AccessInfo{Token: access.Token, Fingerprint: Fingerprint(cert)}, logger)
	return s, access, cert
}
func call(t *testing.T, h http.Handler, path, token string, input any) *httptest.ResponseRecorder {
	t.Helper()
	data, _ := json.Marshal(input)
	r := httptest.NewRequest("POST", path, bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestRegistrationCredentialsAndDuplicateInstances(t *testing.T) {
	s, access, _ := testRelay(t)
	h := s.Handler()
	input := Registration{Protocol: Protocol, NodeID: RandomID(), Generation: RandomID(), Name: "Laptop"}
	if w := call(t, h, "/v2/subscriptions/register", "bad", input); w.Code != 401 {
		t.Fatalf("bad credentials %d", w.Code)
	}
	w := call(t, h, "/v2/subscriptions/register", access.Token, input)
	if w.Code != 201 {
		t.Fatalf("register %d %s", w.Code, w.Body.String())
	}
	var registered Registered
	_ = json.Unmarshal(w.Body.Bytes(), &registered)
	if w := call(t, h, "/v2/subscriptions/register", access.Token, input); w.Code != 409 {
		t.Fatalf("duplicate %d", w.Code)
	}
	if w := call(t, h, "/v2/subscriptions/report", access.Token, Report{Generation: input.Generation}); w.Code != 401 {
		t.Fatalf("bootstrap token accepted for report: %d", w.Code)
	}
	if w := call(t, h, "/v2/subscriptions/unregister", registered.Lease, struct{}{}); w.Code != 204 {
		t.Fatalf("unregister %d", w.Code)
	}
	if w := call(t, h, "/v2/subscriptions/report", registered.Lease, Report{Generation: input.Generation}); w.Code != 401 {
		t.Fatalf("old lease %d", w.Code)
	}
	if w := call(t, h, "/v1/events", access.Token, struct{}{}); w.Code != 404 {
		t.Fatalf("exposed hook route %d", w.Code)
	}
}
func TestTLSCertificatePinAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.json")
	access, cert, err := LoadAccess(path)
	if err != nil {
		t.Fatal(err)
	}
	again, certAgain, err := LoadAccess(path)
	if err != nil || access.Token != again.Token || Fingerprint(cert) != Fingerprint(certAgain) {
		t.Fatal("access changed across restarts")
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()
	pin, _ := PinnedTLS(Fingerprint(cert))
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: pin}}
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	bad, _ := PinnedTLS(strings.Repeat("0", 64))
	client.Transport = &http.Transport{TLSClientConfig: bad}
	if resp, err := client.Get(server.URL); err == nil {
		resp.Body.Close()
		t.Fatal("incorrect pin accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := NewServer(service.NewManager(time.Minute, slog.Default()), codexusage.New(), access, AccessInfo{}, slog.Default())
	s.Run(ctx)
}

func TestSlowStreamDisconnectDoesNotBlockOtherSubscribers(t *testing.T) {
	s, _, _ := testRelay(t)
	slow := &record{lease: RandomID(), stream: make(chan Envelope, 1), status: ClientStatus{NodeID: RandomID(), Online: true}}
	fast := &record{lease: RandomID(), stream: make(chan Envelope, 3), status: ClientStatus{NodeID: RandomID(), Online: true}}
	s.records[slow.status.NodeID] = slow
	s.records[fast.status.NodeID] = fast
	s.leases[slow.lease] = slow
	s.leases[fast.lease] = fast
	s.publish(Envelope{Kind: "snapshot"})
	s.publish(Envelope{Kind: "snapshot"})
	if !slow.revoked || fast.revoked {
		t.Fatal("overload affected healthy stream")
	}
	for i := uint64(1); i <= 2; i++ {
		if got := (<-fast.stream).Sequence; got != i {
			t.Fatal(got)
		}
	}
	if len(s.history) != 2 || s.authenticate(httptest.NewRequest("GET", "/", nil)) != nil {
		t.Fatal("invalid history or authentication")
	}
}

func TestProtocolMismatchAndNoRemoteDeviceWrites(t *testing.T) {
	s, access, _ := testRelay(t)
	input := Registration{Protocol: 1, NodeID: RandomID(), Generation: RandomID(), Name: "old"}
	if w := call(t, s.Handler(), "/v2/subscriptions/register", access.Token, input); w.Code != 426 {
		t.Fatalf("old protocol: %d", w.Code)
	}
	for _, path := range []string{"/v1/proxy/register", "/v2/subscriptions/results", "/v1/proxies/test/devices/test/settings"} {
		if w := call(t, s.Handler(), path, access.Token, map[string]any{}); w.Code != 404 {
			t.Fatalf("obsolete write %s: %d", path, w.Code)
		}
	}
}
