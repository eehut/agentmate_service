package device

import (
	"fmt"
	"strings"
	"testing"
)

func TestClockThemeRoundTripAndValidation(t *testing.T) {
	m, c, p := upgradeFixture(t)
	for _, theme := range []string{"AMBER", "WHITE", "MINT", "CODEX"} {
		p.answer = func(command string) string {
			if command == "AT+CLOCKTHEME?" {
				return fmt.Sprintf("+CLOCKTHEME:%s\r\nOK\r\n", theme)
			}
			return "OK\r\n"
		}
		if err := m.SetClockTheme(c.status.DeviceID, theme); err != nil {
			t.Fatal(err)
		}
		c.handleJob(<-c.jobs)
		c.jobPending = false
		if c.status.ClockTheme != theme || m.List()[0].ClockTheme != theme {
			t.Fatal("theme not observed", c.status)
		}
		if !strings.Contains(strings.Join(p.sent, ""), "AT+CLOCKTHEME="+theme+"\r\n") {
			t.Fatal("missing theme write")
		}
	}
	for _, theme := range []string{"", "mint", "GREEN", "MINT,WHITE", "MINT\r\nAT+OTACOMMIT"} {
		if err := m.SetClockTheme(c.status.DeviceID, theme); err == nil {
			t.Fatalf("accepted %q", theme)
		}
		p.answer = func(string) string { return "+CLOCKTHEME:" + theme + "\r\nOK\r\n" }
		if err := c.queryClockTheme(); err == nil {
			t.Fatalf("accepted response %q", theme)
		}
	}
	p.input.Reset()
	p.answer = func(string) string { return "+ERR:UNKNOWN_COMMAND\r\nERROR\r\n" }
	if err := c.queryClockTheme(); !optionalUnsupported(err) {
		t.Fatal(err)
	}
}
