package device

import (
	"errors"
	"strings"
)

func ValidClockTheme(theme string) bool {
	switch theme {
	case "AMBER", "WHITE", "MINT", "CODEX":
		return true
	}
	return false
}

func optionalUnsupported(err error) bool {
	var at atError
	return errors.As(err, &at) && (at.Code == "UNKNOWN_COMMAND" || at.Code == "UNSUPPORTED_FEATURE")
}

func (m *Manager) SetClockTheme(id, theme string) error {
	if !ValidClockTheme(theme) {
		return errors.New("invalid clock theme")
	}
	return m.Queue(id, job{kind: "clock_theme", text: theme})
}

func (c *connection) queryClockTheme() error {
	lines, err := c.send("AT+CLOCKTHEME?")
	if err != nil {
		return err
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "+CLOCKTHEME:") {
		return errors.New("invalid clock theme response")
	}
	theme := strings.TrimPrefix(lines[0], "+CLOCKTHEME:")
	if !ValidClockTheme(theme) {
		return errors.New("invalid clock theme response value")
	}
	c.mgr.mu.Lock()
	c.status.ClockTheme = theme
	c.remember()
	c.mgr.mu.Unlock()
	return nil
}
