package update

import (
	"agentmate/internal/securestore"
	"context"
	"encoding/json"
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"strings"
)

type platform struct {
	home, target string
	run          runner
}

func newPlatform(home, target string) Service { return &platform{home, target, run} }
func sid() (string, error) {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return "", err
	}
	defer token.Close()
	u, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}
func ps(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
func (p *platform) script(ctx context.Context, body string) (string, error) {
	dir := filepath.Join(p.home, ".agentmate", "updates")
	if err := privateDir(dir); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "task-*.ps1")
	if err != nil {
		return "", err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = securestore.Protect(name, false); err == nil {
		// Windows PowerShell needs a BOM for non-ASCII installation paths.
		_, err = f.WriteString("\ufeff$ErrorActionPreference='Stop'\n[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)\n" + body + "\n")
	}
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err != nil {
		return "", err
	}
	if ce != nil {
		return "", ce
	}
	return p.run(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", name)
}
func (p *platform) name() (string, error) { s, err := sid(); return "AgentMate-" + s, err }

// Limit CIM work at the provider, then verify the exact installation and
// daemon argument. Other users and one-shot CLI commands may share the name.
func (p *platform) daemonProcesses() string {
	return `@(Get-CimInstance -ClassName Win32_Process -Filter "Name = 'agentmate.exe'" -Property ProcessId,ExecutablePath,CommandLine |
		Where-Object { $_.ExecutablePath -eq ` + ps(p.target) + ` -and $_.CommandLine -match '\bdaemon\b' })`
}

func (p *platform) query(ctx context.Context) (int, string, error) {
	name, err := p.name()
	if err != nil {
		return 0, "", err
	}
	out, err := p.script(ctx, `$t = Get-ScheduledTask -TaskName `+ps(name)+`
$pidValue = 0
if ($t.State -eq 'Running') {
	$items = `+p.daemonProcesses()+`
	if ($items.Count -ne 1) { throw "Cannot identify task daemon (matches: $($items.Count))" }
	$pidValue = $items[0].ProcessId
}
@{execute=$t.Actions[0].Execute; pid=$pidValue} | ConvertTo-Json -Compress`)
	if err != nil {
		return 0, "", err
	}
	var q struct {
		Execute string
		PID     int
	}
	err = json.Unmarshal([]byte(out), &q)
	return q.PID, q.Execute, err
}
func (p *platform) Managed(ctx context.Context, pid int) error {
	current, exe, err := p.query(ctx)
	if err != nil {
		return err
	}
	if !strings.EqualFold(exe, p.target) || current == 0 || current != pid {
		return fmt.Errorf("daemon is not managed by its installed login task")
	}
	return nil
}
func (p *platform) Running(ctx context.Context) (int, error) {
	pid, _, err := p.query(ctx)
	return pid, err
}
func (p *platform) Stop(ctx context.Context) error {
	name, err := p.name()
	if err != nil {
		return err
	}
	_, err = p.script(ctx, `Stop-ScheduledTask -TaskName `+ps(name)+`
for ($i = 0; $i -lt 150; $i++) {
	$running = `+p.daemonProcesses()+`
	if ($running.Count -eq 0) { exit 0 }
	Start-Sleep -Milliseconds 100
}
throw 'Daemon did not stop'`)
	return err
}
func (p *platform) Start(ctx context.Context) error {
	name, err := p.name()
	if err != nil {
		return err
	}
	_, err = p.script(ctx, "Start-ScheduledTask -TaskName "+ps(name))
	return err
}

// Scheduled tasks isolate the updater from the daemon task's process lifetime.
func (p *platform) Launch(ctx context.Context, exe, id string) error {
	s, err := sid()
	if err != nil {
		return err
	}
	name := "AgentMate-Update-" + s + "-" + id
	args := `update-apply --home ` + windowsArg(p.home) + ` --id ` + windowsArg(id)
	_, err = p.script(ctx, "$a=New-ScheduledTaskAction -Execute "+ps(exe)+" -Argument "+ps(args)+"; $p=New-ScheduledTaskPrincipal -UserId "+ps(s)+" -LogonType Interactive -RunLevel Limited; $s=New-ScheduledTaskSettingsSet -ExecutionTimeLimit (New-TimeSpan -Minutes 5) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries; Register-ScheduledTask -TaskName "+ps(name)+" -Action $a -Principal $p -Settings $s | Out-Null; Start-ScheduledTask -TaskName "+ps(name))
	return err
}
func (p *platform) Cleanup(ctx context.Context, id string) error {
	s, err := sid()
	if err != nil {
		return err
	}
	_, err = p.script(ctx, "$t=Get-ScheduledTask -TaskName "+ps("AgentMate-Update-"+s+"-"+id)+" -ErrorAction SilentlyContinue; if($t){Unregister-ScheduledTask -InputObject $t -Confirm:$false}")
	return err
}
func windowsArg(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for _, c := range s {
		if c == '\\' {
			slashes++
			continue
		}
		if c == '"' {
			b.WriteString(strings.Repeat("\\", slashes*2+1))
		} else {
			b.WriteString(strings.Repeat("\\", slashes))
		}
		slashes = 0
		b.WriteRune(c)
	}
	b.WriteString(strings.Repeat("\\", slashes*2))
	b.WriteByte('"')
	return b.String()
}
