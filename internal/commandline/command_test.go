package commandline

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestWindowsCommandPreservesPathAndArguments(t *testing.T) {
	executable := `C:\Users\test's space\$literal\agentmate.exe`
	original := `echo "hello & world" %PATH%`
	command := ForPlatform("windows", executable, "statusline", "--original", original)
	if !IsInvocation(command, executable, "statusline") || IsInvocation(command, `C:\evil.exe`, "statusline") {
		t.Fatal("wrapper recognition")
	}
	encoded := command[strings.LastIndex(command, " ")+1:]
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	words := make([]uint16, len(data)/2)
	for i := range words {
		words[i] = binary.LittleEndian.Uint16(data[i*2:])
	}
	script := string(utf16.Decode(words))
	for _, want := range []string{PowerShellQuote(executable), PowerShellQuote(original), "[Console]::In.ReadToEnd()", "[Console]::OutputEncoding=New-Object System.Text.UTF8Encoding", "exit $LASTEXITCODE"} {
		if !strings.Contains(script, want) {
			t.Fatal("lost argument or input", want)
		}
	}
}
