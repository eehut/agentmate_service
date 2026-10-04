// Package commandline renders provider commands for the platform hook shell.
package commandline

import (
	"encoding/base64"
	"encoding/binary"
	"runtime"
	"strings"
	"unicode/utf16"
)

func Quote(value string) string           { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
func PowerShellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
func Invoke(executable string, args ...string) string {
	return ForPlatform(runtime.GOOS, executable, args...)
}
func ForPlatform(platform, executable string, args ...string) string {
	if platform != "windows" {
		out := Quote(executable)
		for _, a := range args {
			out += " " + Quote(a)
		}
		return out
	}
	// UTF-16 encoded PowerShell avoids cmd/Bash interpolation of paths or arguments.
	script := "$ErrorActionPreference='Stop'; [Console]::InputEncoding=New-Object System.Text.UTF8Encoding; [Console]::OutputEncoding=New-Object System.Text.UTF8Encoding; $OutputEncoding=New-Object System.Text.UTF8Encoding; $payload=[Console]::In.ReadToEnd(); $payload | & " + PowerShellQuote(executable)
	for _, a := range args {
		script += " " + PowerShellQuote(a)
	}
	script += "; exit $LASTEXITCODE"
	words := utf16.Encode([]rune(script))
	data := make([]byte, len(words)*2)
	for i, w := range words {
		binary.LittleEndian.PutUint16(data[i*2:], w)
	}
	return "powershell.exe -NoLogo -NoProfile -NonInteractive -EncodedCommand " + base64.StdEncoding.EncodeToString(data)
}

// IsInvocation recognizes only this installer's encoded command, not arbitrary shell text.
func IsInvocation(command, executable, subcommand string) bool {
	const prefix = "powershell.exe -NoLogo -NoProfile -NonInteractive -EncodedCommand "
	if !strings.HasPrefix(command, prefix) {
		return false
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(command, prefix))
	if err != nil || len(data)%2 != 0 {
		return false
	}
	words := make([]uint16, len(data)/2)
	for i := range words {
		words[i] = binary.LittleEndian.Uint16(data[i*2:])
	}
	script := string(utf16.Decode(words))
	return strings.Contains(script, "& "+PowerShellQuote(executable)+" "+PowerShellQuote(subcommand)+" ")
}
