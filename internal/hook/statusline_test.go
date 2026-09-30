package hook

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStatusLineForwardsContextAndPreservesOriginalOutput(t *testing.T) {
	var got struct {
		Provider  string `json:"provider"`
		SessionID string `json:"session_id"`
		Usage     struct {
			UsedPercent  float64 `json:"used_percent"`
			UsedTokens   int64   `json:"used_tokens"`
			WindowTokens int64   `json:"window_tokens"`
		} `json:"context_usage"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/context-usage" {
			t.Errorf("request path = %s", r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	var output bytes.Buffer
	input := `{"session_id":"s1","context_window":{"used_percentage":25,"total_input_tokens":50000,"context_window_size":200000}}`
	if err := RunStatusLine(server.URL+"/v1/events", "printf 'original\\n'", strings.NewReader(input), &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got.Provider != "claude" || got.SessionID != "s1" || got.Usage.UsedPercent != 25 || got.Usage.UsedTokens != 50000 || got.Usage.WindowTokens != 200000 {
		t.Fatalf("unexpected forwarded usage: %+v", got)
	}
	if output.String() != "original\n" {
		t.Fatalf("original output = %q", output.String())
	}
}
