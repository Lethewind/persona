package hubcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestTraceValidationBeforeReadingHubJSON(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir()) // no hub.json present
	var out bytes.Buffer

	for _, bad := range [][]string{
		{},
		{"--recent", "lin_123"},
		{"bad$id!"},
		{"--limit", "-5", "--recent"},
		{"--limit", "0", "--recent"},
		{"lin_1", "extra"},
	} {
		err := TraceTopLevel(context.Background(), bad, &out)
		var ue clitext.UsageError
		if !errors.As(err, &ue) {
			t.Errorf("args %v: expected UsageError, got %v", bad, err)
		}
	}
}

func TestTraceFetchesAndFormatsTimelineAndJSON(t *testing.T) {
	const (
		traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		linID   = "lin_cli_e2e"
		token   = "test-master-token"
	)
	now := time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC)

	var seenPath, seenQuery, seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenQuery = r.URL.RawQuery
		seenAuth = r.Header.Get("Authorization")
		res := assistantwire.TraceQueryResult{
			QueryID: linID,
			Spans: []assistantwire.TraceSpan{
				{
					TraceID:    traceID,
					SpanID:     "1111111111111111",
					LineageID:  rpc.LineageID(linID),
					Process:    assistantwire.TraceProcessHub,
					Instance:   "hub-1",
					Component:  "http",
					Method:     "POST /api/v1/send",
					StartedAt:  now,
					DurationMS: 18,
					Status:     assistantwire.TraceSpanOK,
				},
				{
					TraceID:      traceID,
					SpanID:       "2222222222222222",
					ParentSpanID: "1111111111111111",
					LineageID:    rpc.LineageID(linID),
					Process:      assistantwire.TraceProcessManager,
					Instance:     "assistant",
					Component:    "bus",
					Method:       "devices.call",
					StartedAt:    now.Add(3 * time.Millisecond),
					DurationMS:   11,
					Status:       assistantwire.TraceSpanOK,
				},
				{
					TraceID:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					SpanID:     "3333333333333333",
					LineageID:  rpc.LineageID(linID),
					Links:      []assistantwire.TraceLink{{TraceID: traceID, SpanID: "1111111111111111"}},
					Process:    assistantwire.TraceProcessHub,
					Instance:   "hub-1",
					Component:  "bus",
					Method:     "ws.broadcast:session_updated",
					StartedAt:  now.Add(20 * time.Millisecond),
					DurationMS: 2,
					Status:     assistantwire.TraceSpanError,
					ErrorCode:  "dropped",
				},
			},
			Sources: []assistantwire.TraceSourceStatus{
				{Process: assistantwire.TraceProcessHub, Instance: "hub-1", Outcome: assistantwire.TraceSourceOK, SpanCount: 2},
				{Process: assistantwire.TraceProcessManager, Instance: "assistant", Outcome: assistantwire.TraceSourceOK, SpanCount: 1},
				{Process: assistantwire.TraceProcessManager, Instance: "legacy", Outcome: assistantwire.TraceSourceUnsupported, Detail: "manager does not support debug.trace_query"},
			},
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	defer srv.Close()

	// Write hub.json pointing to test server listen address.
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_LISTEN", "")
	listen := strings.TrimPrefix(srv.URL, "http://")
	cfgBytes, _ := json.Marshal(map[string]string{"listen": listen, "token": token})
	if err := os.WriteFile(filepath.Join(home, "hub.json"), cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// Text mode with flags AFTER positional ID.
	var textOut bytes.Buffer
	if err := TraceTopLevel(context.Background(), []string{linID, "--nodes", "--limit", "50"}, &textOut); err != nil {
		t.Fatalf("TraceTopLevel text: %v", err)
	}
	if seenPath != "/api/v1/hub/traces/"+linID || !strings.Contains(seenQuery, "nodes=1") || !strings.Contains(seenQuery, "limit=50") {
		t.Fatalf("unexpected request: path=%q query=%q", seenPath, seenQuery)
	}
	if seenAuth != "Bearer "+token {
		t.Fatalf("auth = %q, want Bearer %s", seenAuth, token)
	}
	text := textOut.String()
	for _, want := range []string{
		"Trace query: " + linID,
		"hub:hub-1",
		"manager:assistant",
		"links=[4bf92f35:1111111111111111]",
		"error:dropped",
		"manager:legacy=unsupported(0)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output missing %q:\n%s", want, text)
		}
	}

	// JSON mode.
	var jsonOut bytes.Buffer
	if err := TraceTopLevel(context.Background(), []string{"--json", "--recent"}, &jsonOut); err != nil {
		t.Fatalf("TraceTopLevel json: %v", err)
	}
	var decoded assistantwire.TraceQueryResult
	if err := json.Unmarshal(jsonOut.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid json output: %v\n%s", err, jsonOut.String())
	}
	if len(decoded.Spans) != 3 {
		t.Fatalf("decoded spans = %d, want 3", len(decoded.Spans))
	}
}
