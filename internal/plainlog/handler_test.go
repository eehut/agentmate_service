package plainlog

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestHandlerFormatsMessageAndAttrs(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(New(&buf, slog.LevelDebug))
	logger.Info("device online", "device_id", "abc", "port", "/dev/tty.usb", "sessions", 4)

	out := buf.String()
	if !strings.Contains(out, "[INFO] device online device_id=abc port=/dev/tty.usb sessions=4") {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestHandlerQuotesUnsafeValues(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(New(&buf, slog.LevelInfo))
	logger.Warn("serial failed", "error", errors.New("open failed: path with spaces"), "cwd", "/tmp/demo project")

	out := buf.String()
	if !strings.Contains(out, `error="open failed: path with spaces"`) || !strings.Contains(out, `cwd="/tmp/demo project"`) {
		t.Fatalf("expected quoted values: %q", out)
	}
}

func TestHandlerPreservesBoundAttrsAndGroups(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(New(&buf, slog.LevelDebug).WithAttrs([]slog.Attr{slog.String("component", "device")}).WithGroup("conn"))
	logger.Debug("probe", "port", "/dev/cu.usb")

	out := buf.String()
	if !strings.Contains(out, "component=device") || !strings.Contains(out, "conn.port=/dev/cu.usb") {
		t.Fatalf("unexpected bound attrs/groups: %q", out)
	}
}

func TestHandlerRespectsLevel(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(New(&buf, slog.LevelWarn))
	logger.Info("hidden")
	logger.Warn("visible")
	out := buf.String()
	if strings.Contains(out, "hidden") || !strings.Contains(out, "[WARN] visible") {
		t.Fatalf("level filter failed: %q", out)
	}
}

func TestHandlerFormatsErrorAndTime(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(New(&buf, slog.LevelDebug))
	when := time.Date(2026, 10, 1, 3, 4, 5, 0, time.UTC)
	logger.Debug("event", "at", when, slog.Group("meta", slog.String("kind", "completed")))

	out := buf.String()
	if !strings.Contains(out, "at=") || !strings.Contains(out, "meta.kind=completed") {
		t.Fatalf("unexpected typed formatting: %q", out)
	}
	_ = context.Background()
}
