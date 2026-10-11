package update

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

type platform struct {
	home, target string
	run          runner
}

func newPlatform(home, target string) Service { return &platform{home, target, run} }
func (p *platform) Managed(ctx context.Context, pid int) error {
	out, err := p.run(ctx, "systemctl", "--user", "show", "agentmate.service", "--property=ExecStart", "--value")
	if err != nil {
		return err
	}
	if !strings.Contains(out, "path="+p.target+" ;") || !strings.Contains(out, "argv[]="+p.target+" daemon") {
		return fmt.Errorf("systemd unit does not manage the installed binary")
	}
	current, err := p.Running(ctx)
	if err != nil {
		return err
	}
	if current == 0 || current != pid {
		return fmt.Errorf("daemon is not managed by its systemd user service")
	}
	return nil
}
func (p *platform) Running(ctx context.Context) (int, error) {
	out, err := p.run(ctx, "systemctl", "--user", "show", "agentmate.service", "--property=MainPID", "--value")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}
func (p *platform) Stop(ctx context.Context) error {
	if _, err := p.run(ctx, "systemctl", "--user", "stop", "agentmate.service"); err != nil {
		return err
	}
	return waitStopped(ctx, p.Running)
}
func (p *platform) Start(ctx context.Context) error {
	_, err := p.run(ctx, "systemctl", "--user", "start", "agentmate.service")
	return err
}
func (p *platform) Launch(ctx context.Context, exe, id string) error {
	_, err := p.run(ctx, "systemd-run", "--user", "--collect", "--unit=agentmate-update-"+id, "--property=UMask=0077", exe, "update-apply", "--home", p.home, "--id", id)
	return err
}
func (p *platform) Cleanup(context.Context, string) error { return nil }
