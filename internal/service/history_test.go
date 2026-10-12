package service

import (
	"errors"
	"testing"
	"time"

	"agentmate/internal/model"
)

func TestDeletedHistoryRetainsGuardsAndCanResume(t *testing.T) {
	for _, runtime := range []bool{false, true} {
		t.Run(map[bool]string{false: "hook", true: "runtime"}[runtime], func(t *testing.T) {
			m, base := endedResumeManager(t)
			m.SetNodeID("local")
			ended := m.Snapshot().Sessions[0]
			changes, cancel := m.Subscribe()
			defer cancel()
			foreign := ended.Ref()
			foreign.SourceID = "remote"
			if err := m.DeleteEnded(foreign); !errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("foreign source accepted: %v", err)
			}
			if err := m.DeleteEnded(ended.Ref()); err != nil {
				t.Fatal(err)
			}
			if got := m.Snapshot(); got.Total != 0 || got.Counts[model.StateEnded] != 0 || got.OverallState != "idle" {
				t.Fatalf("deleted history remains visible: %+v", got)
			}
			select {
			case <-changes:
			default:
				t.Fatal("deletion was not published")
			}
			if guard := m.deleted["codex:s"]; guard.LastTask != nil || guard.LastMessage != "" || guard.ContextUsage != nil {
				t.Fatalf("history retained beyond resume guards: %+v", guard)
			}
			for _, event := range []model.AgentEvent{
				{Event: model.EventHeartbeat},
				{Event: model.EventWorking, TurnID: "closed", SourceHook: "UserPromptSubmit"},
				{Event: model.EventWorking, TurnID: "late", SourceHook: "UserPromptSubmit", ProcessPID: 123, ProcessStart: "old"},
				{Event: model.EventEnded},
			} {
				event.Provider, event.SessionID, event.Timestamp = "codex", "s", base.Add(9*time.Second)
				if _, err := m.Apply(event); err != nil {
					t.Fatal(err)
				}
			}
			if m.Snapshot().Total != 0 || m.UpdateContext("codex", "s", nil) || m.UpdateRuntimeState("codex", "s", "old-turn", model.StateWorking) {
				t.Fatal("delayed update recreated deleted history")
			}
			if runtime {
				if !m.ResumeRuntimeTurn("codex", "s", "new-turn", base.Add(10*time.Second)) {
					t.Fatal("deleted session could not resume from runtime")
				}
			} else {
				_, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, SourceHook: "UserPromptSubmit", TurnID: "new-turn", Timestamp: base.Add(10 * time.Second)})
				if err != nil {
					t.Fatal(err)
				}
			}
			resumed := m.Snapshot().Sessions[0]
			if resumed.State != model.StateWorking || resumed.ProcessPID != 456 || resumed.SessionShortName != ended.SessionShortName || !resumed.FirstSeenAt.Equal(ended.FirstSeenAt) || len(m.deleted) != 0 {
				t.Fatalf("invalid resumed session: %+v", resumed)
			}
			_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "closed"})
			if m.Snapshot().Sessions[0].LastTurnID != "new-turn" {
				t.Fatal("deletion discarded a closed-turn guard")
			}
		})
	}
}

func TestHistoryClearingPreservesOtherStates(t *testing.T) {
	m := testManager(time.Minute)
	m.SetNodeID("local")
	states := []string{model.StateInitializing, model.StateReady, model.StateWorking, model.StateThinking, model.StateWaitingForInput, model.StatePermissionRequired, model.StateTaskSuccess, model.StateTaskFailed, model.StateTaskCanceled, model.StateStale, model.StateOffline, model.StateEnded}
	for _, state := range states {
		s, err := m.Apply(model.AgentEvent{Provider: "claude", SessionID: state, Event: model.EventStarted})
		if err != nil {
			t.Fatal(err)
		}
		s.State = state
		m.sessions["claude:"+state] = s
		if state != model.StateEnded {
			if err := m.DeleteEnded(s.Ref()); !errors.Is(err, ErrSessionNotEnded) {
				t.Fatalf("non-ended state %s accepted: %v", state, err)
			}
		}
	}
	if m.ClearEnded("foreign", "") != 0 || m.ClearEnded("local", "old-epoch") != 0 {
		t.Fatal("wrong source scope cleared local history")
	}
	if m.ClearEnded("local", "") != 1 || m.Snapshot().Total != len(states)-1 || m.ClearEnded("", "") != 0 {
		t.Fatal("bulk deletion removed more than ended history")
	}
	if err := m.DeleteEnded(model.SessionRef{SourceID: "local", Provider: "claude", SessionID: model.StateEnded}); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("already deleted session found: %v", err)
	}
}

func TestDeleteEndedKeepsProviderAndShortNamesIndependent(t *testing.T) {
	m := testManager(time.Minute)
	var first model.Session
	for _, provider := range []string{"codex", "claude"} {
		s, err := m.Apply(model.AgentEvent{Provider: provider, SessionID: "same", Event: model.EventEnded})
		if err != nil {
			t.Fatal(err)
		}
		if provider == "codex" {
			first = s
		}
	}
	if err := m.DeleteEnded(first.Ref()); err != nil {
		t.Fatal(err)
	}
	if remaining := m.Snapshot().Sessions; len(remaining) != 1 || remaining[0].Provider != "claude" {
		t.Fatalf("deletion crossed providers: %+v", remaining)
	}
	created, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "new", Event: model.EventStarted})
	if err != nil || created.SessionShortName != "S3" {
		t.Fatalf("deleted short name was reused: %+v %v", created, err)
	}
	resumed, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "same", Event: model.EventStarted})
	if err != nil || resumed.State != model.StateReady || resumed.SessionShortName != first.SessionShortName {
		t.Fatalf("explicit start could not restore deleted session: %+v %v", resumed, err)
	}
}
