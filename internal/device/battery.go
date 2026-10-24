package device

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"agentmate/internal/peripheral"
)

type peripheralSource interface{ DisplaySnapshot() []peripheral.Device }

func (m *Manager) SetPeripherals(source peripheralSource) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.peripherals = source
}

func batteryCommand(epoch string, devices []peripheral.Device) string {
	if len(devices) > 4 {
		devices = devices[:4]
	}
	fields := []string{epoch, fmt.Sprint(len(devices))}
	for _, d := range devices {
		kind := "keyboard"
		if d.Kind == "mouse" {
			kind = "mouse"
		}
		value := "-"
		if d.Connected && d.BatteryPercent != nil && *d.BatteryPercent >= 0 && *d.BatteryPercent <= 100 {
			value = fmt.Sprint(*d.BatteryPercent)
		}
		connected := "0"
		if d.Connected {
			connected = "1"
		}
		name := strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, strings.ToValidUTF8(d.Name, "?")))
		if name == "" {
			name = kind
		}
		for len(name) > 24 {
			_, n := utf8.DecodeLastRuneInString(name)
			name = name[:len(name)-n]
		}
		fields = append(fields, kind, value, connected, url.PathEscape(name))
	}
	return "AT+BATTERY=" + strings.Join(fields, ",")
}
func (c *connection) queryBattery() error {
	c.batterySupported = false
	lines, err := c.send("AT+BATTERY?")
	if err != nil {
		return err
	}
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "+BATTERY:4,") {
		return errors.New("invalid battery capability response")
	}
	c.batterySupported = true
	c.lastBattery = ""
	c.lastBatterySync = time.Time{}
	return nil
}
func (c *connection) syncBattery(force bool) error {
	if !c.batterySupported {
		return nil
	}
	c.mgr.mu.Lock()
	source := c.mgr.peripherals
	c.mgr.mu.Unlock()
	var devices []peripheral.Device
	if source != nil {
		devices = source.DisplaySnapshot()
	}
	command := batteryCommand(c.mgr.epoch, devices)
	if !force && command == c.lastBattery && time.Since(c.lastBatterySync) < time.Minute {
		return nil
	}
	if _, err := c.send(command); err != nil {
		return err
	}
	c.lastBattery = command
	c.lastBatterySync = time.Now()
	return nil
}
