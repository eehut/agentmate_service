package device

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestClockThemeRoundTripAndValidation(t *testing.T) {
	m, c, p := upgradeFixture(t)
	c.status.ClockRGB = &ClockRGB{R: 241, G: 188, B: 116}
	for _, theme := range []string{"AMBER", "WHITE", "MINT", "CODEX", "CUSTOM"} {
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

func TestClockRGBRoundTrip(t *testing.T) {
	m, c, p := upgradeFixture(t)
	id := c.status.DeviceID
	for _, rgb := range []ClockRGB{{0, 0, 0}, {255, 255, 255}, {18, 171, 239}} {
		p.answer = func(command string) string {
			switch command {
			case "AT+CLOCKRGB?":
				return fmt.Sprintf("+CLOCKRGB:%d,%d,%d\r\nOK\r\n", rgb.R, rgb.G, rgb.B)
			case "AT+CLOCKTHEME?":
				return "+CLOCKTHEME:CUSTOM\r\nOK\r\n"
			}
			return "OK\r\n"
		}
		if err := c.queryClockRGB(); err != nil {
			t.Fatal(err)
		}
		if err := m.SetClockRGB(id, rgb); err != nil {
			t.Fatal(err)
		}
		c.handleJob(<-c.jobs)
		c.jobPending = false
		view := m.List()[0]
		if view.ClockRGB == nil || *view.ClockRGB != rgb || view.ClockTheme != "CUSTOM" || view.Error != "" {
			t.Fatalf("RGB not observed: %+v", view)
		}
		if !strings.Contains(strings.Join(p.sent, ""), fmt.Sprintf("AT+CLOCKRGB=%d,%d,%d\r\n", rgb.R, rgb.G, rgb.B)) {
			t.Fatal("missing RGB write")
		}
		view.ClockRGB.R = 99
		if *m.List()[0].ClockRGB != rgb {
			t.Fatal("snapshot aliases saved color")
		}
	}
	delete(m.byID, id)
	if rgb := m.List()[0].ClockRGB; rgb == nil || *rgb != (ClockRGB{18, 171, 239}) {
		t.Fatal("offline history lost RGB", rgb)
	}
}

func TestClockRGBValidationAndCompatibility(t *testing.T) {
	m, c, p := upgradeFixture(t)
	id := c.status.DeviceID
	if err := m.SetClockRGB(id, ClockRGB{}); !errors.Is(err, ErrUnsupported) {
		t.Fatal("legacy firmware accepted RGB", err)
	}
	if err := m.SetClockTheme(id, "CUSTOM"); !errors.Is(err, ErrUnsupported) {
		t.Fatal("legacy firmware accepted CUSTOM", err)
	}
	for _, rgb := range []ClockRGB{{-1, 0, 0}, {0, 256, 0}, {0, 0, -1}, {256, 0, 0}, {0, -1, 0}, {0, 0, 256}} {
		if err := m.SetClockRGB(id, rgb); err == nil {
			t.Fatal("invalid RGB accepted", rgb)
		}
	}
	for _, response := range []string{"", "+CLOCKRGB:0,0", "+CLOCKRGB:0,0,0,0", "+CLOCKRGB:0,0,256", "+CLOCKRGB:0,-1,0", "+CLOCKRGB:0,+1,0", "+CLOCKRGB:0, 1,0", "+CLOCKRGB:0,1.0,0", "+CLOCKRGB:0,,0", "+CLOCKRGB:0,0,0\r\n+CLOCKRGB:0,0,0"} {
		p.answer = func(string) string { return response + "\r\nOK\r\n" }
		if err := c.queryClockRGB(); err == nil || c.status.ClockRGB != nil {
			t.Fatal("invalid RGB response accepted", response)
		}
	}
	for _, code := range []string{"UNKNOWN_COMMAND", "UNSUPPORTED_FEATURE"} {
		c.status.ClockRGB = &ClockRGB{}
		p.answer = func(string) string { return "+ERR:" + code + "\r\nERROR\r\n" }
		if err := c.queryClockRGB(); !optionalUnsupported(err) || c.status.ClockRGB != nil {
			t.Fatal("unsupported RGB not cleared", err)
		}
	}
	c.status.ClockRGB = &ClockRGB{18, 171, 239}
	if err := m.SetClockRGB(id, ClockRGB{}); err != nil {
		t.Fatal(err)
	}
	p.answer = func(string) string { return "+ERR:STORAGE_ERROR\r\nERROR\r\n" }
	c.handleJob(<-c.jobs)
	c.jobPending = false
	if *c.status.ClockRGB != (ClockRGB{18, 171, 239}) || c.status.ClockTheme != "AMBER" || c.status.Error == "" || c.status.State != "online" {
		t.Fatal("failed write changed saved observations", c.status)
	}
	c.status.State = "upgrading"
	if err := m.SetClockRGB(id, ClockRGB{}); !errors.Is(err, ErrConflict) {
		t.Fatal("busy device accepted RGB", err)
	}
	delete(m.byID, id)
	if err := m.SetClockRGB(id, ClockRGB{}); !errors.Is(err, ErrOffline) {
		t.Fatal("offline device accepted RGB", err)
	}
}
