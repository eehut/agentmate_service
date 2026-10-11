package device

import (
	"fmt"
	"io"
	"log/slog"
	"testing"
)

func TestBrightnessPercentageSettings(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := &Manager{logger: logger, byID: map[string]*connection{}, history: map[string]deviceRecord{}}
	p := &fakePort{}
	c := &connection{mgr: m, client: &atClient{port: p}, status: Status{DeviceID: "id", State: "online"}, jobs: make(chan job, 1)}
	m.byID["id"] = c
	for _, setting := range []string{"tft_brightness", "led_brightness"} {
		for _, value := range []int{-1, 0, 25, 50, 100, 101, 255} {
			err := m.Set("id", setting, value)
			valid := value >= 0 && value <= 100
			if (err == nil) != valid {
				t.Fatalf("%s=%d: %v", setting, value, err)
			}
			if valid {
				queued := <-c.jobs
				c.jobPending = false
				if queued.value != value || queued.setting != setting {
					t.Fatalf("queue: %+v", queued)
				}
			}
			command := "TFTBRIGHT"
			if setting == "led_brightness" {
				command = "LEDBRIGHT"
			}
			p.answer = func(string) string { return fmt.Sprintf("+%s:%d\r\nOK\r\n", command, value) }
			err = c.querySetting(setting, command)
			if (err == nil) != valid {
				t.Fatalf("query %s=%d: %v", setting, value, err)
			}
			if valid && c.status.Settings[setting] != value {
				t.Fatalf("settings: %+v", c.status.Settings)
			}
		}
	}
}
