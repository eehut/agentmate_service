package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentmate/internal/model"
	"agentmate/internal/nodeconfig"
	"agentmate/internal/remote"
)

func TestStreamSequenceRecovery(t *testing.T) {
	for _, test := range []struct {
		name        string
		messages    []remote.Envelope
		badID       bool
		wantError   string
		wantProject string
	}{
		{name: "duplicate", messages: []remote.Envelope{{Kind: "snapshot", Sequence: 1}, {Kind: "snapshot", Sequence: 1}, {Kind: "snapshot", Sequence: 2}}, wantError: "stream closed", wantProject: "2"},
		{name: "snapshot repairs gap", messages: []remote.Envelope{{Kind: "snapshot", Sequence: 1}, {Kind: "snapshot", Sequence: 4}}, wantError: "stream closed", wantProject: "4"},
		{name: "alert gap", messages: []remote.Envelope{{Kind: "snapshot", Sequence: 1}, {Kind: "alert", Sequence: 3}}, wantError: "stream sequence gap", wantProject: "1"},
		{name: "initial alert", messages: []remote.Envelope{{Kind: "alert", Sequence: 3}}, wantError: "stream sequence gap"},
		{name: "bad event ID", messages: []remote.Envelope{{Kind: "snapshot", Sequence: 1}}, badID: true, wantError: "invalid stream sequence"},
	} {
		t.Run(test.name, func(t *testing.T) {
			epoch := remote.RandomID()
			registered := remote.Registered{Protocol: remote.Protocol, Lease: remote.RandomID(), NodeID: remote.RandomID(), Epoch: epoch}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v2/subscriptions/register":
					remote.JSON(w, 201, registered)
				case "/v2/subscriptions/stream":
					w.Header().Set("Content-Type", "text/event-stream")
					for _, envelope := range test.messages {
						envelope.Epoch = epoch
						if envelope.Kind == "snapshot" {
							envelope.Snapshot = &remote.Snapshot{At: time.Now(), Status: model.Status{Total: 1}, Sessions: []remote.WireSession{{Session: model.Session{Provider: "codex", SessionID: "same", SessionShortName: "S1", Project: fmt.Sprint(envelope.Sequence)}}}}
						}
						data, _ := json.Marshal(envelope)
						id := fmt.Sprintf("%s:%d", epoch, envelope.Sequence)
						if test.badID {
							id = "wrong"
						}
						fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", id, envelope.Kind, data)
					}
				default:
					w.WriteHeader(204)
				}
			}))
			defer server.Close()
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			manager, err := New(filepath.Join(t.TempDir(), "config.json"), nil, nil, logger)
			if err != nil {
				t.Fatal(err)
			}
			c := &connection{config: nodeconfig.Source{ID: "AAA", Name: "AAA", Enabled: true, URL: server.URL}, signal: make(chan struct{}, 1), seen: map[string]time.Time{}}
			manager.connections["AAA"] = c
			manager.config.Sources = []nodeconfig.Source{c.config}
			c.projected = newSource()
			c.start = time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err = manager.session(ctx, c, server.Client())
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error %v", err)
			}
			status := manager.Snapshot()
			if test.wantProject != "" && (len(status.Sessions) != 1 || status.Sessions[0].Project != test.wantProject) {
				t.Fatalf("projection %+v", status)
			}
			if test.wantError == "stream sequence gap" && c.lastID != "" {
				t.Fatal("gap retained resume position")
			}
		})
	}
}
