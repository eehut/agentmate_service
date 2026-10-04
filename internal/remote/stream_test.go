package remote

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentmate/internal/model"
)

func readEnvelope(t *testing.T, scanner *bufio.Scanner) Envelope {
	t.Helper()
	var data strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" && data.Len() > 0 {
			var envelope Envelope
			if err := json.Unmarshal([]byte(data.String()), &envelope); err != nil {
				t.Fatal(err)
			}
			return envelope
		}
		if strings.HasPrefix(line, "data: ") {
			data.WriteString(strings.TrimPrefix(line, "data: "))
		}
	}
	t.Fatalf("stream ended before envelope: %v", scanner.Err())
	return Envelope{}
}
func TestSSEInitialSnapshotReplayAndWindowFallback(t *testing.T) {
	for _, test := range []struct {
		name, resume string
		wantKind     string
	}{
		{"first connection", "", "snapshot"},
		{"replay", "current:1", "alert"},
		{"previous epoch", "old:1", "snapshot"},
		{"future position", "current:99", "snapshot"},
		{"expired window", "current:0", "snapshot"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, access, _ := testRelay(t)
			s.publish(Envelope{Kind: "snapshot", Snapshot: s.snapshot()})
			s.publish(Envelope{Kind: "alert", Alert: &Alert{ID: RandomID(), Kind: "completed", At: time.Now()}})
			if test.name == "expired window" {
				for i := 0; i < 1025; i++ {
					s.publish(Envelope{Kind: "snapshot", Snapshot: s.snapshot()})
				}
				if len(s.history) != 1024 || s.history[0].message.Sequence <= 2 {
					t.Fatal("history not bounded")
				}
			}
			expectedSeq := s.sequence
			h := s.Handler()
			server := httptest.NewServer(h)
			defer server.Close()
			w := call(t, h, "/v2/subscriptions/register", access.Token, Registration{Protocol: Protocol, NodeID: RandomID(), Generation: RandomID()})
			var registered Registered
			if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &registered) != nil {
				t.Fatal("registration failed")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			r, _ := http.NewRequestWithContext(ctx, "GET", server.URL+"/v2/subscriptions/stream", nil)
			last := strings.ReplaceAll(test.resume, "current", s.epoch)
			last = strings.ReplaceAll(last, "old", RandomID())
			r.Header.Set("Authorization", "Bearer "+registered.Lease)
			r.Header.Set("Last-Event-ID", last)
			response, err := server.Client().Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != 200 || response.Header.Get("Content-Type") != "text/event-stream" {
				t.Fatal("stream rejected")
			}
			scanner := bufio.NewScanner(response.Body)
			message := readEnvelope(t, scanner)
			if message.Epoch != s.epoch || message.Kind != test.wantKind || message.Sequence != expectedSeq {
				t.Fatalf("wrong first message %+v", message)
			}
			s.publish(Envelope{Kind: "snapshot", Snapshot: s.snapshot()})
			message = readEnvelope(t, scanner)
			if message.Sequence != expectedSeq+1 || message.Kind != "snapshot" {
				t.Fatal("live publication missing")
			}
		})
	}
}

func TestSSESnapshotAndFollowingMutation(t *testing.T) {
	s, access, _ := testRelay(t)
	sessions := s.source.(interface {
		Apply(model.AgentEvent) (model.Session, error)
	})
	_, err := sessions.Apply(model.AgentEvent{Provider: "codex", SessionID: "first", Event: model.EventWorking})
	if err != nil {
		t.Fatal(err)
	}
	w := call(t, s.Handler(), "/v2/subscriptions/register", access.Token, Registration{Protocol: Protocol, NodeID: RandomID(), Generation: RandomID()})
	var registered Registered
	_ = json.Unmarshal(w.Body.Bytes(), &registered)
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", server.URL+"/v2/subscriptions/stream", nil)
	r.Header.Set("Authorization", "Bearer "+registered.Lease)
	response, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	scanner := bufio.NewScanner(response.Body)
	first := readEnvelope(t, scanner)
	if first.Snapshot.Status.Total != 1 {
		t.Fatal("initial state missing")
	}
	_, _ = sessions.Apply(model.AgentEvent{Provider: "codex", SessionID: "second", Event: model.EventWorking})
	s.publish(Envelope{Kind: "snapshot", Snapshot: s.snapshot()})
	second := readEnvelope(t, scanner)
	if second.Snapshot.Status.Total != 2 {
		t.Fatalf("mutation not delivered: %s", fmt.Sprint(second.Snapshot.Status))
	}
}
