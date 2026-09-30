// Package plainlog provides a compact, human-readable slog handler.
package plainlog

import (
	"context"
	"io"
	"log"
	"log/slog"
)

// Handler writes each record as: [DATETIME] [LEVEL] MESSAGE.
type Handler struct {
	logger *log.Logger
	level  slog.Level
}

func New(w io.Writer, level slog.Level) *Handler {
	return &Handler{logger: log.New(w, "", 0), level: level}
}

func (h *Handler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level
}

func (h *Handler) Handle(_ context.Context, record slog.Record) error {
	h.logger.Printf("[%s] [%s] %s", record.Time.Format("2006-01-02 15:04:05"), record.Level.String(), record.Message)
	return nil
}

// The application uses plain message strings and intentionally does not emit
// structured attributes or groups in its human-facing log format.
func (h *Handler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *Handler) WithGroup(_ string) slog.Handler      { return h }
