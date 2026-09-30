package codexusage

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"agentmate/internal/model"
	"agentmate/internal/service"
)

func TestContextNotificationUsesLastReadingAndClearsOnCompaction(t *testing.T) {
	manager := service.NewManager(time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, _ = manager.Apply(model.AgentEvent{Provider: "codex", SessionID: "thread-a", Event: model.EventStarted})
	observer := &contextObserver{manager: manager, subscribed: map[string]bool{}}
	observer.handle([]byte(`{"method":"thread/tokenUsage/updated","params":{"threadId":"thread-a","turnId":"turn-a","tokenUsage":{"last":{"totalTokens":50000},"total":{"totalTokens":900000},"modelContextWindow":200000}}}`))
	usage := manager.Snapshot().Sessions[0].ContextUsage
	if usage == nil || usage.UsedPercent != 25 || usage.UsedTokens != 50000 {
		t.Fatalf("unexpected context usage: %+v", usage)
	}
	observer.handle([]byte(`{"method":"item/completed","params":{"threadId":"thread-a","item":{"type":"contextCompaction"}}}`))
	if usage := manager.Snapshot().Sessions[0].ContextUsage; usage != nil {
		t.Fatalf("context usage was not cleared: %+v", usage)
	}
}
