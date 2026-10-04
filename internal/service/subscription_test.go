package service

import (
	"agentmate/internal/model"
	"testing"
	"time"
)

func TestIndependentSubscriptionsAndCancellation(t *testing.T) {
	m := testManager(time.Minute)
	a, cancelA := m.Subscribe()
	b, cancelB := m.Subscribe()
	defer cancelB()
	_, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "one", Event: model.EventWorking})
	if err != nil {
		t.Fatal(err)
	}
	if (<-a).SessionID != "one" || (<-b).SessionID != "one" {
		t.Fatal("subscriptions did not receive the same change")
	}
	cancelA()
	cancelA()
	if _, ok := <-a; ok {
		t.Fatal("canceled subscription not closed")
	}
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "two", Event: model.EventWorking})
	if (<-b).SessionID != "two" {
		t.Fatal("other subscription stopped")
	}
}
func TestOverflowClosesOnlySlowSubscriber(t *testing.T) {
	m := testManager(time.Minute)
	slow, cancel := m.Subscribe()
	defer cancel()
	fast, stop := m.Subscribe()
	defer stop()
	for i := 0; i < 257; i++ {
		_, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "one", Event: model.EventHeartbeat})
		if err != nil {
			t.Fatal(err)
		}
		<-fast
	}
	for range slow {
	}
	next, stopNext := m.Subscribe()
	defer stopNext()
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "one", Event: model.EventWorking})
	if (<-next).Kind != model.EventWorking {
		t.Fatal("resubscription did not recover")
	}
}
