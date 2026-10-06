package install

import "strings"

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
	args := "daemon -config " + windowsArgument(config) + " -log-file " + windowsArgument(logFile) + " -background"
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
		"for ($i = 0; $i -lt 50; $i++) { if ((Get-ScheduledTask -TaskName $name).State -eq 'Running') { exit 0 }; Start-Sleep -Milliseconds 100 }\nthrow 'AgentMate task did not start'\n"
}

func windowsStopTasksScript(sid string) string {
	return "$ErrorActionPreference = 'Stop'\n" +
		"foreach ($name in @(" + powershellQuoted("AgentMate-"+sid) + ", " + powershellQuoted("AgentMate Proxy-"+sid) + ")) {\n" +
		"  $task = Get-ScheduledTask -TaskName $name -ErrorAction SilentlyContinue\n" +
		"  if (-not $task) { continue }\n" +
		"  Export-ScheduledTask -TaskName $name | Set-Content -LiteralPath ($PSScriptRoot + '\\task-' + [DateTime]::UtcNow.Ticks + '.bak') -Encoding UTF8\n" +
		"  if ($task.State -eq 'Running') { Stop-ScheduledTask -TaskName $name }\n" +
		"  for ($i = 0; $i -lt 100; $i++) { if ((Get-ScheduledTask -TaskName $name).State -ne 'Running') { break }; Start-Sleep -Milliseconds 100 }\n" +
		"  if ((Get-ScheduledTask -TaskName $name).State -eq 'Running') { throw 'AgentMate did not stop' }\n" +
		"  Disable-ScheduledTask -TaskName $name | Out-Null\n" +
		"}\n"
}
