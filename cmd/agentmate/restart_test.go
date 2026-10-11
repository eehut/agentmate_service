package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentmate/internal/httpapi"
	"agentmate/internal/nodeconfig"
	"agentmate/internal/securestore"
)

func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	l.Close()
	return address
}

func TestRuntimeRestartReloadsListenersAndKeepsPrivateHooks(t *testing.T) {
	root, err := os.MkdirTemp("", "am-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	path := filepath.Join(root, "config.json")
	cfg, err := nodeconfig.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	localAddress := freeAddress(t)
	_, port, _ := net.SplitHostPort(localAddress)
	cfg.Listen = net.JoinHostPort("0.0.0.0", port)
	cfg.RemoteListen = freeAddress(t)
	cfg.HookListen = freeAddress(t)
	cfg.DevicesEnabled = false
	if err := securestore.Write(path, cfg); err != nil {
		t.Fatal(err)
	}
	access, err := httpapi.LoadPanelAccess(filepath.Join(root, "web-access.json"))
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
	base := "http://" + localAddress
	var cookie *http.Cookie
	request := func(method, route, body string) (int, map[string]any) {
		t.Helper()
		r, err := http.NewRequest(method, base+route, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", base)
		r.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data := map[string]any{}
		_ = json.NewDecoder(response.Body).Decode(&data)
		if cookies := response.Cookies(); len(cookies) > 0 {
			cookie = cookies[0]
		}
		return response.StatusCode, data
	}
	start := func(config nodeconfig.Config) <-chan error {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- serveUnified(ctx, root, path, config, logger, access, true) }()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case err := <-done:
				t.Fatalf("runtime startup: %v", err)
			default:
			}
			response, err := client.Get(base + "/healthz")
			if err == nil {
				response.Body.Close()
				if response.StatusCode == 200 {
					return done
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("runtime did not start")
		return done
	}
	checkHook := func() {
		t.Helper()
		transport := &http.Transport{Proxy: nil}
		defer transport.CloseIdleConnections()
		hookURL := "http://" + cfg.HookListen + "/v1/events"
		if runtime.GOOS != "windows" {
			transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(root, "run", "agentmate.sock"))
			}
			hookURL = "http://localhost/v1/events"
		}
		hooks := &http.Client{Transport: transport, Timeout: time.Second}
		response, err := hooks.Post(hookURL, "application/json", strings.NewReader(`{"provider":"codex","session_id":"hook-test","event":"working"}`))
		if err != nil {
			t.Fatal("private hook disconnected", err)
		}
		response.Body.Close()
		if response.StatusCode != 202 {
			t.Fatal("private hook needs Web login", response.StatusCode)
		}
	}
	done := start(cfg)
	if code, _ := request("GET", "/v1/status", ""); code != 401 {
		t.Fatal("unprotected initial panel", code)
	}
	if code, _ := request("POST", "/v1/auth/setup", `{"password":"runtime-password"}`); code != 200 {
		t.Fatal("first password setup", code)
	}
	code, view := request("GET", "/v1/web-access", "")
	if code != 200 || view["active_listen"] != localAddress || view["restart_required"] != true {
		t.Fatal("unconfigured public listener was not deferred", view)
	}
	instance := view["instance_id"]
	checkHook()
	if code, _ := request("POST", "/v1/restart", `{}`); code != 202 {
		t.Fatal("restart rejected", code)
	}
	select {
	case err := <-done:
		if !errors.Is(err, errRestart) {
			t.Fatal("wrong shutdown result", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("restart did not release listeners")
	}
	cfg, err = nodeconfig.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	done = start(cfg)
	code, view = request("GET", "/v1/web-access", "")
	if code != 200 || view["active_listen"] != cfg.Listen || view["restart_required"] != false || view["instance_id"] == instance {
		t.Fatal("restart did not apply external listener or retain login", code, view)
	}
	if code, status := request("GET", "/v1/status", ""); code != 200 || status["total"] != float64(0) {
		t.Fatal("restart retained in-memory sessions", status)
	}
	checkHook()
	if code, _ := request("PATCH", "/v1/web-access", `{"external_access":false}`); code != 200 {
		t.Fatal("disable external access", code)
	}
	if code, _ := request("POST", "/v1/restart", `{}`); code != 202 {
		t.Fatal("second restart rejected", code)
	}
	select {
	case err := <-done:
		if !errors.Is(err, errRestart) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second restart timed out")
	}
	cfg, err = nodeconfig.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	done = start(cfg)
	code, view = request("GET", "/v1/web-access", "")
	if code != 200 || view["active_listen"] != localAddress || view["external_access"] != false {
		t.Fatal("loopback listener not restored", view)
	}
	checkHook()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runtime shutdown timed out")
	}
}
