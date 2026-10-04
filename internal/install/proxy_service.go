package install

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"agentmate/internal/proxy"
)

func ConfigureServiceMode(home, executable, mode, config string, output io.Writer) error {
	if mode == "daemon" {
		if config != "" {
			return fmt.Errorf("-config is only supported for proxy mode")
		}
		return ConfigureService(home, executable, output)
	}
	if mode != "proxy" {
		return fmt.Errorf("service mode must be daemon or proxy")
	}
	if os.Getuid() == 0 || os.Getenv("SUDO_USER") != "" {
		return fmt.Errorf("run configure-service as your regular user, without sudo")
	}
	if config == "" {
		config = filepath.Join(home, ".agentmate", "proxy.json")
	}
	for _, path := range []string{home, executable, config} {
		if !filepath.IsAbs(path) || strings.ContainsFunc(path, unicode.IsControl) {
			return fmt.Errorf("service paths must be absolute without control characters")
		}
	}
	info, err := os.Stat(executable)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("service executable must be a regular file")
	}
	if _, err := proxy.LoadConfig(config); err != nil {
		return fmt.Errorf("load proxy configuration: %w", err)
	}
	return configureProxyPlatform(home, executable, config, output)
}

func powershellQuoted(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

// windowsArgument follows CommandLineToArgvW quoting, including trailing slashes.
func windowsArgument(value string) string {
	var out strings.Builder
	out.WriteByte('"')
	slashes := 0
	for _, ch := range value {
		if ch == '\\' {
			slashes++
			continue
		}
		if ch == '"' {
			out.WriteString(strings.Repeat("\\", slashes*2+1))
			out.WriteRune(ch)
		} else {
			out.WriteString(strings.Repeat("\\", slashes))
			out.WriteRune(ch)
		}
		slashes = 0
	}
	out.WriteString(strings.Repeat("\\", slashes*2))
	out.WriteByte('"')
	return out.String()
}
func windowsTaskScript(executable, config, logFile, taskName, userID string) string {
	args := "proxy -config " + windowsArgument(config) + " -log-file " + windowsArgument(logFile) + " -background"
	return "$ErrorActionPreference = 'Stop'\n" +
		"$name = " + powershellQuoted(taskName) + "\n" +
		"$old = Get-ScheduledTask -TaskName $name -ErrorAction SilentlyContinue\n" +
		"if ($old) { Export-ScheduledTask -TaskName $name | Set-Content -LiteralPath ($PSScriptRoot + '\\task-' + [DateTime]::UtcNow.Ticks + '.bak') -Encoding UTF8; Stop-ScheduledTask -TaskName $name }\n" +
		"$action = New-ScheduledTaskAction -Execute " + powershellQuoted(executable) + " -Argument " + powershellQuoted(args) + "\n" +
		"$trigger = New-ScheduledTaskTrigger -AtLogOn -User " + powershellQuoted(userID) + "\n" +
		"$principal = New-ScheduledTaskPrincipal -UserId " + powershellQuoted(userID) + " -LogonType Interactive -RunLevel Limited\n" +
		"$settings = New-ScheduledTaskSettingsSet -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries\n" +
		"$task = New-ScheduledTask -Action $action -Trigger $trigger -Principal $principal -Settings $settings\n" +
		"Register-ScheduledTask -TaskName $name -InputObject $task -Force | Out-Null\nStart-ScheduledTask -TaskName $name\n" +
		"for ($i = 0; $i -lt 50; $i++) { if ((Get-ScheduledTask -TaskName $name).State -eq 'Running') { exit 0 }; Start-Sleep -Milliseconds 100 }\nthrow 'Proxy task did not start'\n"
}
