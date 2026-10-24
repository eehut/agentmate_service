package device

import (
	"agentmate/internal/peripheral"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBatteryProjection(t *testing.T) {
	zero := 0
	full := 100
	devices := []peripheral.Device{{Name: "Keyboard,测试测试测试测试测试测试", Kind: "keyboard", Connected: true, BatteryPercent: &zero}, {Name: "Mouse", Kind: "mouse", Connected: false, BatteryPercent: &full}}
	command := batteryCommand(strings.Repeat("a", 32), devices)
	fields := strings.Split(strings.TrimPrefix(command, "AT+BATTERY="), ",")
	if len(fields) != 10 || fields[1] != "2" || fields[3] != "0" || fields[7] != "-" || fields[8] != "0" {
		t.Fatal(command)
	}
	name, err := url.PathUnescape(fields[5])
	if err != nil || len(name) > 24 || !utf8.ValidString(name) || !strings.Contains(fields[5], "%2C") {
		t.Fatal(name, err)
	}
	if batteryCommand("epoch", nil) != "AT+BATTERY=epoch,0" {
		t.Fatal("empty selection must clear")
	}
}
