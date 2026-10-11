package update

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type platform struct {
	home, target, domain     string
	serviceName, serviceFile string
	run                      runner
}

func newPlatform(home, target string) Service {
	return &platform{home: home, target: target, domain: fmt.Sprintf("gui/%d", os.Getuid()), run: run}
}
func (p *platform) name() string {
	if p.serviceName != "" {
		return p.serviceName
	}
	return "com.agentmate.daemon"
}
func (p *platform) file() string {
	if p.serviceFile != "" {
		return p.serviceFile
	}
	return filepath.Join(p.home, "Library", "LaunchAgents", "com.agentmate.daemon.plist")
}
func (p *platform) label() string { return p.domain + "/" + p.name() }
func (p *platform) Managed(ctx context.Context, pid int) error {
	out, err := p.run(ctx, "plutil", "-convert", "json", "-o", "-", p.file())
	if err != nil {
		return err
	}
	var spec struct {
		Label            string
		ProgramArguments []string
	}
	if err = json.Unmarshal([]byte(out), &spec); err != nil {
		return err
	}
	if spec.Label != p.name() || len(spec.ProgramArguments) < 2 || spec.ProgramArguments[0] != p.target || spec.ProgramArguments[1] != "daemon" {
		return fmt.Errorf("LaunchAgent does not manage the installed binary")
	}
	current, err := p.Running(ctx)
	if err != nil {
		return err
	}
	if current != pid || current == 0 {
		return fmt.Errorf("daemon is not managed by its LaunchAgent")
	}
	return nil
}
func (p *platform) Running(ctx context.Context) (int, error) {
	out, err := p.run(ctx, "launchctl", "print", p.label())
	if err != nil {
		return 0, err
	}
	if !strings.Contains(out, "state = running") {
		return 0, nil
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "pid = ") {
			return strconv.Atoi(strings.TrimPrefix(line, "pid = "))
		}
	}
	return 0, nil
}
func missingJob(err error) bool {
	return err != nil && strings.Contains(err.Error(), "Could not find service")
}
func (p *platform) Stop(ctx context.Context) error {
	pid, err := p.Running(ctx)
	if missingJob(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = p.run(ctx, "launchctl", "bootout", p.label()); err != nil {
		return err
	}
	if _, e := p.run(ctx, "launchctl", "print", p.label()); !missingJob(e) {
		if e != nil {
			return e
		}
		return fmt.Errorf("LaunchAgent is still loaded")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for pid > 0 {
		e := unix.Kill(pid, 0)
		if e == unix.ESRCH {
			return nil
		}
		if e != nil {
			return e
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("old daemon did not exit")
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil
}
func (p *platform) Start(ctx context.Context) error {
	_, err := p.run(ctx, "launchctl", "bootstrap", p.domain, p.file())
	return err
}
func xmlValue(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
func (p *platform) Launch(ctx context.Context, exe, id string) error {
	label := "com.agentmate.update." + id
	spec := filepath.Join(p.home, ".agentmate", "updates", id, "helper.plist")
	body := fmt.Sprintf(`<?xml version="1.0"?><plist version="1.0"><dict><key>Label</key><string>%s</string><key>ProgramArguments</key><array><string>%s</string><string>update-apply</string><string>--home</string><string>%s</string><string>--id</string><string>%s</string></array><key>RunAtLoad</key><true/><key>ProcessType</key><string>Background</string></dict></plist>`, label, xmlValue(exe), xmlValue(p.home), id)
	if err := atomicFile(spec, []byte(body), 0600); err != nil {
		return err
	}
	_, err := p.run(ctx, "launchctl", "bootstrap", p.domain, spec)
	return err
}
func (p *platform) Cleanup(ctx context.Context, id string) error {
	label := p.domain + "/com.agentmate.update." + id
	_, err := p.run(ctx, "launchctl", "print", label)
	if missingJob(err) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = p.run(ctx, "launchctl", "bootout", label)
	return err
}
