package hubhealth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/hubhealth"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAdoptRequestTraceTrustBoundary(t *testing.T) {
	const (
		trustedTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
		trustedTP    = "00-" + trustedTrace + "-00f067aa0ba902b7-01"
		trustedLin   = "lin_ios_123"
	)

	// 1. Authenticated full own device: single valid traceparent + lineage_id adopted.
	ctx, slot := causaltrace.BeginRequest(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/send", nil).WithContext(ctx)
	req.Header.Set("traceparent", trustedTP)
	req.Header.Set("X-Persona-Lineage-Id", trustedLin)
	rec := httptest.NewRecorder()
	hubhealth.AdoptRequestTrace(rec, req, "dev-1", "POST /api/v1/send")
	snap := slot.Snapshot()
	if snap.TraceID() != trustedTrace || snap.LineageID() != trustedLin || !snap.ClientObserved() {
		t.Fatalf("trusted device not adopted: trace=%q lineage=%q observed=%v", snap.TraceID(), snap.LineageID(), snap.ClientObserved())
	}
	if got := rec.Header().Get("X-Persona-Trace-Id"); got != trustedTrace {
		t.Fatalf("X-Persona-Trace-Id = %q, want %q", got, trustedTrace)
	}

	// 2. Untrusted caller (ownDevice == ""): caller headers MUST be ignored; auto-generated trace kept.
	ctx2, slot2 := causaltrace.BeginRequest(context.Background())
	origSnap := slot2.Snapshot()
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/send", nil).WithContext(ctx2)
	req2.Header.Set("traceparent", trustedTP)
	req2.Header.Set("X-Persona-Lineage-Id", trustedLin)
	rec2 := httptest.NewRecorder()
	hubhealth.AdoptRequestTrace(rec2, req2, "", "POST /api/v1/send")
	snap2 := slot2.Snapshot()
	if snap2.TraceID() != origSnap.TraceID() || snap2.LineageID() != origSnap.LineageID() {
		t.Fatalf("untrusted caller overwrote trace: got trace=%q lineage=%q", snap2.TraceID(), snap2.LineageID())
	}
	if got := rec2.Header().Get("X-Persona-Trace-Id"); got != origSnap.TraceID() {
		t.Fatalf("untrusted X-Persona-Trace-Id = %q, want %q", got, origSnap.TraceID())
	}

	// 3. Duplicate headers on trusted device MUST be rejected to prevent smuggling.
	ctx3, slot3 := causaltrace.BeginRequest(context.Background())
	orig3 := slot3.Snapshot().TraceID()
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil).WithContext(ctx3)
	req3.Header.Add("traceparent", trustedTP)
	req3.Header.Add("traceparent", "00-11112222333344445555666677778888-00f067aa0ba902b7-01")
	rec3 := httptest.NewRecorder()
	hubhealth.AdoptRequestTrace(rec3, req3, "dev-1", "GET /api/v1/machines")
	if slot3.Snapshot().TraceID() != orig3 {
		t.Fatalf("duplicate traceparent should have been rejected, got %q", slot3.Snapshot().TraceID())
	}
}

func TestFinishHTTPRequestSpanSkipsUnauthenticatedUnmatchedAndHealthRoutes(t *testing.T) {
	ring := causaltrace.NewRing(16)
	now := time.Now().UTC()

	// Unauthenticated request (ClientObserved=false) must NOT pollute ring.
	_, unauth := causaltrace.BeginRequest(context.Background())
	hubhealth.FinishHTTPRequestSpan(ring, unauth.Snapshot(), "hub-1", "/secret/raw/path", 404, now)
	if len(ring.Recent(10)) != 0 {
		t.Fatal("unauthenticated request should not record a hub span")
	}

	// Authenticated request to unmatched route or health/ready/traces routes must NOT record.
	for _, tc := range []struct{ path, route string }{
		{"/api/v1/unknown", "unmatched"},
		{"/api/v1/health", "GET /api/v1/health"},
		{"/api/v1/ready", "GET /api/v1/ready"},
		{"/api/v1/health/deep", "GET /api/v1/health/deep"},
		{"/healthz", "GET /healthz"},
		{"/api/v1/hub/traces/lin_1", "GET /api/v1/hub/traces/{id}"},
	} {
		_, slot := causaltrace.BeginRequest(context.Background())
		slot.MarkClientObserved(tc.route)
		hubhealth.FinishHTTPRequestSpan(ring, slot.Snapshot(), "hub-1", tc.path, 200, now)
	}
	if len(ring.Recent(10)) != 0 {
		t.Fatalf("skipped routes should not record spans, got %d", len(ring.Recent(10)))
	}

	// Authenticated request with matched route template records cleanly.
	_, okSlot := causaltrace.BeginRequest(context.Background())
	okSlot.MarkClientObserved("POST /api/v1/send")
	hubhealth.FinishHTTPRequestSpan(ring, okSlot.Snapshot(), "hub-1", "/api/v1/send", 200, now)
	if got := ring.Recent(10); len(got) != 1 || got[0].Method() != "POST /api/v1/send" {
		t.Fatalf("expected 1 recorded span for POST /api/v1/send, got %+v", got)
	}
}

func TestFanoutTraceQueryMergesHubManagerNodeAndClassifiesNMinus1(t *testing.T) {
	ring := causaltrace.NewRing(32)
	const (
		traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		linID   = "lin_fanout_e2e"
	)
	now := time.Now().UTC()
	ring.Record(causaltrace.NewSpan(traceID, "aaaa1111aaaa1111", "", linID, nil, causaltrace.ProcessHub, "hub-main", "http", "POST /api/v1/send", now, 12, causaltrace.StatusOK, "", nil))

	targets := []hubhealth.TraceManagerTarget{
		hubhealth.NewTraceManagerTarget("assistant", func(_ context.Context, q assistantwire.TraceQuery) (assistantwire.TraceQueryResult, error) {
			if q.ID != "" && q.ID != linID {
				return assistantwire.TraceQueryResult{
					QueryID: q.ID,
					Spans:   []assistantwire.TraceSpan{},
					Sources: []assistantwire.TraceSourceStatus{{Process: assistantwire.TraceProcessManager, Instance: "assistant", Outcome: assistantwire.TraceSourceOK}},
				}, nil
			}
			if !q.IncludeNodes {
				t.Errorf("expected IncludeNodes=true")
			}
			return assistantwire.TraceQueryResult{
				QueryID: q.ID,
				Spans: []assistantwire.TraceSpan{
					{
						TraceID:      assistantwire.TraceQueryID(traceID),
						SpanID:       "bbbb2222bbbb2222",
						ParentSpanID: "aaaa1111aaaa1111",
						LineageID:    rpc.LineageID(linID),
						Process:      assistantwire.TraceProcessManager,
						Instance:     "assistant",
						Component:    "bus",
						Method:       "devices.call",
						StartedAt:    now.Add(2 * time.Millisecond),
						DurationMS:   8,
						Status:       assistantwire.TraceSpanOK,
					},
					{
						TraceID:      assistantwire.TraceQueryID(traceID),
						SpanID:       "cccc3333cccc3333",
						ParentSpanID: "bbbb2222bbbb2222",
						LineageID:    rpc.LineageID(linID),
						Process:      assistantwire.TraceProcessNode,
						Instance:     "mac-mini",
						Component:    "node",
						Method:       "session.send",
						StartedAt:    now.Add(4 * time.Millisecond),
						DurationMS:   5,
						Status:       assistantwire.TraceSpanOK,
					},
				},
				Sources: []assistantwire.TraceSourceStatus{
					{Process: assistantwire.TraceProcessManager, Instance: "assistant", Outcome: assistantwire.TraceSourceOK, SpanCount: 1},
					{Process: assistantwire.TraceProcessNode, Instance: "mac-mini", Outcome: assistantwire.TraceSourceOK, SpanCount: 1},
				},
			}, nil
		}),
		hubhealth.NewTraceManagerTarget("legacy-mgr", func(_ context.Context, _ assistantwire.TraceQuery) (assistantwire.TraceQueryResult, error) {
			return assistantwire.TraceQueryResult{}, &rpc.Error{Code: "unknown_method", Message: "unknown method assistant.debug.trace_query"}
		}),
		hubhealth.NewTraceManagerTarget("offline-mgr", nil),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/hub/traces/{id}", func(w http.ResponseWriter, r *http.Request) {
		hubhealth.ServeTraceQuery(w, r, "hub-main", ring, targets)
	})

	// Invalid ID -> 400.
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, httptest.NewRequest(http.MethodGet, "/api/v1/hub/traces/bad$id!", nil))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("bad id status = %d, want 400", badRec.Code)
	}

	// Empty match must emit `"spans":[]` (never null).
	emptyRec := httptest.NewRecorder()
	mux.ServeHTTP(emptyRec, httptest.NewRequest(http.MethodGet, "/api/v1/hub/traces/lin_not_found", nil))
	if emptyRec.Code != http.StatusOK || !strings.Contains(emptyRec.Body.String(), `"spans":[]`) {
		t.Fatalf("empty match status=%d body=%s", emptyRec.Code, emptyRec.Body.String())
	}

	// Valid lineage query with nodes=1 -> 200 with 3 sorted spans and 5 source statuses.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hub/traces/"+linID+"?nodes=1&limit=50", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var got assistantwire.TraceQueryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Spans) != 3 {
		t.Fatalf("spans = %d, want 3: %+v", len(got.Spans), got.Spans)
	}
	if got.Spans[0].Process != assistantwire.TraceProcessHub ||
		got.Spans[1].Process != assistantwire.TraceProcessManager ||
		got.Spans[2].Process != assistantwire.TraceProcessNode {
		t.Fatalf("unexpected chronological order: %+v", got.Spans)
	}
	outcomes := map[string]assistantwire.TraceSourceOutcome{}
	for _, s := range got.Sources {
		outcomes[string(s.Process)+":"+s.Instance] = s.Outcome
	}
	if outcomes["hub:hub-main"] != assistantwire.TraceSourceOK ||
		outcomes["manager:assistant"] != assistantwire.TraceSourceOK ||
		outcomes["manager:legacy-mgr"] != assistantwire.TraceSourceUnsupported ||
		outcomes["manager:offline-mgr"] != assistantwire.TraceSourceOffline ||
		outcomes["node:mac-mini"] != assistantwire.TraceSourceOK {
		t.Fatalf("unexpected source outcomes: %+v", outcomes)
	}
}

func TestBusCountersSummaryAndFormatRow(t *testing.T) {
	c := causaltrace.NewBusCounters(16)
	c.Record(true, "event", "ws.broadcast", 120)
	c.Record(false, "method", "http.request", 400)
	summary := hubhealth.BusCountersSummary(c)
	if summary == nil || summary.TotalFrames != 2 || summary.TotalBytes != 520 || len(summary.Buckets) != 2 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	row := hubhealth.FormatBusStatsRow(time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC), "assistant", 1, true, "reply", assistantwire.MethodHTTP, "GET /api/v1/items/{item}", 3, 900, 400)
	if !strings.Contains(row, `method="http.request:resp" route="GET /api/v1/items/{item}" count=3 frame_bytes=900 max_frame_bytes=400`) {
		t.Fatalf("unexpected formatted bus row: %s", row)
	}
}
