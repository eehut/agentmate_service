package update

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDarwinServiceDefinitionAndPID(t *testing.T) {
	p := newPlatform("/Users/test", "/Users/test/.agentmate/bin/agentmate").(*platform)
	p.run = func(_ context.Context, name string, args ...string) (string, error) {
		if name == "plutil" {
			return `{"Label":"com.agentmate.daemon","ProgramArguments":["/Users/test/.agentmate/bin/agentmate","daemon","-config","custom"]}`, nil
		}
		return "state = running\n pid = 42\n", nil
	}
	if err := p.Managed(context.Background(), 42); err != nil {
		t.Fatal(err)
	}
	if err := p.Managed(context.Background(), 43); err == nil {
		t.Fatal("foreign PID accepted")
	}
	p.run = func(context.Context, string, ...string) (string, error) { return "", fmt.Errorf("permission denied") }
	if err := p.Stop(context.Background()); err == nil {
		t.Fatal("manager failure reported as stopped")
	}
}

// Opt-in creates only temporary launchd jobs; the installed daemon is untouched.
func TestDarwinIndependentUpdater(t *testing.T) {
	if os.Getenv("AGENTMATE_UPDATE_INTEGRATION") != "1" {
		t.Skip("set AGENTMATE_UPDATE_INTEGRATION=1 for temporary launchd jobs")
	}
	home := t.TempDir()
	id, _ := operationID()
	dir := filepath.Join(home, ".agentmate", "updates", id)
	if err := privateDir(dir); err != nil {
		t.Fatal(err)
	}
	p := newPlatform(home, installedPath(home, "darwin")).(*platform)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	parent := "com.agentmate.test.parent." + id
	spec := filepath.Join(dir, "parent.plist")
	body := fmt.Sprintf(`<?xml version="1.0"?><plist version="1.0"><dict><key>Label</key><string>%s</string><key>ProgramArguments</key><array><string>/bin/sleep</string><string>60</string></array><key>RunAtLoad</key><true/></dict></plist>`, parent)
	if err := atomicFile(spec, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(ctx, "launchctl", "bootstrap", p.domain, spec); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		run(context.Background(), "launchctl", "bootout", p.domain+"/"+parent)
		p.Cleanup(context.Background(), id)
	})
	marker := filepath.Join(dir, "started")
	done := filepath.Join(dir, "survived")
	exe := filepath.Join(dir, "updater")
	// TempDir has no shell metacharacters, but still quote its arguments.
	script := fmt.Sprintf("#!/bin/sh\nprintf started > '%s'\nsleep 2\nprintf survived > '%s'\nsleep 30\n", marker, done)
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.Launch(ctx, exe, id); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("helper not started")
		case <-time.After(50 * time.Millisecond):
		}
	}
	if _, err := run(ctx, "launchctl", "bootout", p.domain+"/"+parent); err != nil {
		t.Fatal(err)
	}
	for {
		if b, err := os.ReadFile(done); err == nil && strings.TrimSpace(string(b)) == "survived" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("helper died with parent job")
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err := p.Cleanup(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func TestDarwinManagedUpgradeAndRollback(t *testing.T) {
	if os.Getenv("AGENTMATE_UPDATE_INTEGRATION") != "1" {
		t.Skip("set AGENTMATE_UPDATE_INTEGRATION=1 for temporary launchd services")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			m, _, op, target := prepared(t)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := listener.Addr().(*net.TCPAddr).Port
			listener.Close()
			makeBinary := func(v string, bad bool) []byte {
				daemon := "exit 2"
				if !bad {
					code := fmt.Sprintf("import http.server\nclass H(http.server.BaseHTTPRequestHandler):\n def do_GET(self):\n  self.send_response(200); self.end_headers(); self.wfile.write(b\"{\\\"status\\\":\\\"ok\\\",\\\"version\\\":\\\"%s\\\"}\")\n def log_message(self,*args): pass\nhttp.server.HTTPServer((\"127.0.0.1\",%d),H).serve_forever()", v, port)
					daemon = "exec " + shellQuote(python) + " -c " + shellQuote(code)
				}
				return []byte("#!/bin/sh\nif [ \"$1\" = version ]; then printf '%s\\n' " + shellQuote(v) + "; else " + daemon + "; fi\n")
			}
			if err = os.WriteFile(target, makeBinary("1.0.0", false), 0755); err != nil {
				t.Fatal(err)
			}
			candidate := filepath.Join(m.root, op.ID, "candidate")
			if err = os.WriteFile(candidate, makeBinary("2.0.0", fail), 0700); err != nil {
				t.Fatal(err)
			}
			op.BinaryHash, _ = fileHash(candidate)
			p := newPlatform(m.home, target).(*platform)
			p.serviceName = "com.agentmate.test.upgrade." + op.ID
			p.serviceFile = filepath.Join(m.root, op.ID, "service.plist")
			body := fmt.Sprintf(`<?xml version="1.0"?><plist version="1.0"><dict><key>Label</key><string>%s</string><key>ProgramArguments</key><array><string>%s</string><string>daemon</string></array><key>RunAtLoad</key><true/></dict></plist>`, p.name(), xmlValue(target))
			if err = atomicFile(p.file(), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { p.Stop(context.Background()) })
			if err = p.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			m.service = p
			op.HealthURL = fmt.Sprintf("http://127.0.0.1:%d/healthz", port)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err = m.waitHealthy(ctx, op.HealthURL, "1.0.0", 0); err != nil {
				t.Fatal(err)
			}
			op.OldPID, err = p.Running(ctx)
			if err != nil {
				t.Fatal(err)
			}
			m.write(op)
			ctxApply, cancelApply := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelApply()
			if err = m.apply(ctxApply, op); err != nil {
				t.Fatal(err)
			}
			got, _ := m.read()
			want := "succeeded"
			v := "2.0.0"
			if fail {
				want = "rolled_back"
				v = "1.0.0"
			}
			if got.Phase != want {
				t.Fatal(got)
			}
			if err = healthy(context.Background(), op.HealthURL, v); err != nil {
				t.Fatal(err)
			}
			// Service definition is preserved byte-for-byte across upgrade and rollback.
			b, err := os.ReadFile(p.file())
			if err != nil || string(b) != body {
				t.Fatal("service definition changed", err)
			}
		})
	}
}
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
