package device

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

func ValidClockTheme(theme string) bool {
	switch theme {
	case "AMBER", "WHITE", "MINT", "CODEX", "CUSTOM":
		return true
	}
	return false
}

// ClockRGB is the saved custom clock color, independent of the active theme.
type ClockRGB struct {
	R int `json:"r"`
	G int `json:"g"`
	B int `json:"b"`
}

func (rgb ClockRGB) Valid() bool {
	return rgb.R >= 0 && rgb.R <= 255 && rgb.G >= 0 && rgb.G <= 255 && rgb.B >= 0 && rgb.B <= 255
}

func cloneClockRGB(rgb *ClockRGB) *ClockRGB {
	if rgb == nil {
		return nil
	}
	copy := *rgb
	return &copy
}

func (m *Manager) SetClockRGB(id string, rgb ClockRGB) error {
	if !rgb.Valid() {
		return errors.New("invalid clock RGB")
	}
	return m.Queue(id, job{kind: "clock_rgb", text: fmt.Sprintf("%d,%d,%d", rgb.R, rgb.G, rgb.B)})
}

func (c *connection) queryClockRGB() error {
	lines, err := c.send("AT+CLOCKRGB?")
	if err != nil {
		if optionalUnsupported(err) {
			c.mgr.mu.Lock()
			c.status.ClockRGB = nil
			c.remember()
			c.mgr.mu.Unlock()
		}
		return err
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "+CLOCKRGB:") {
		return errors.New("invalid clock RGB response")
	}
	fields := strings.Split(strings.TrimPrefix(lines[0], "+CLOCKRGB:"), ",")
	if len(fields) != 3 {
		return errors.New("invalid clock RGB response fields")
	}
	var values [3]int
	for i, field := range fields {
		if field == "" || strings.IndexFunc(field, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return errors.New("invalid clock RGB response value")
		}
		value, err := strconv.ParseUint(field, 10, 8)
		if err != nil {
			return fmt.Errorf("invalid clock RGB response value: %w", err)
		}
		values[i] = int(value)
	}
	c.mgr.mu.Lock()
	c.status.ClockRGB = &ClockRGB{R: values[0], G: values[1], B: values[2]}
	c.remember()
	c.mgr.mu.Unlock()
	return nil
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
