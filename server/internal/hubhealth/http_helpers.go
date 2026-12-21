package hubhealth

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// AdoptRequestTrace updates the request's causal RequestSlot after authentication and emits X-Persona-Trace-Id.
// Caller traceparent and X-Persona-Lineage-Id headers are trusted ONLY when ownDevice is non-empty and single-valued.
func AdoptRequestTrace(w http.ResponseWriter, r *http.Request, ownDevice, pattern string) {
	slot := causaltrace.SlotOf(r.Context())
	if slot == nil {
		return
	}
	var tid string
	if ownDevice != "" {
		tp := singleHeader(r.Header, causaltrace.HeaderTraceparent)
		lin := singleHeader(r.Header, causaltrace.HeaderLineageID)
		tid = slot.AdoptTrusted(tp, lin, pattern)
	} else {
		tid = slot.MarkClientObserved(pattern)
	}
	if tid != "" {
		w.Header().Set(causaltrace.HeaderTraceID, tid)
	}
}

func singleHeader(h http.Header, name string) string {
	vals := h.Values(name)
	if len(vals) != 1 {
		return ""
	}
	return strings.TrimSpace(vals[0])
}

func skipHTTPTracePath(path string) bool {
	return path == "/api/v1/health" || path == "/api/v1/ready" || path == "/api/v1/health/deep" ||
		path == "/healthz" || strings.HasPrefix(path, "/api/v1/hub/traces")
}

// FinishHTTPRequestSpan records one bounded Hub HTTP ingress span into ring (nil uses causaltrace.Default()).
// Only authenticated requests with a matched route template are recorded (preventing unauthenticated ring eviction
// DoS and raw path leaks), and high-frequency health/trace diagnostic routes are skipped.
func FinishHTTPRequestSpan(ring *causaltrace.Ring, snap causaltrace.RequestSnapshot, hubID, safePath string, status int, start time.Time) {
	if !snap.ClientObserved() || skipHTTPTracePath(safePath) {
		return
	}
	route := snap.Route()
	if route == "" || route == "unmatched" {
		return
	}
	if ring == nil {
		ring = causaltrace.Default()
	}
	spanStatus := causaltrace.StatusOK
	errCode := ""
	if status >= 500 {
		spanStatus = causaltrace.StatusError
		errCode = "http_" + strconv.Itoa(status)
	}
	var tags []causaltrace.Tag
	if t, ok := causaltrace.NewTag("http_status", strconv.Itoa(status)); ok {
		tags = append(tags, t)
	}
	ring.Record(causaltrace.NewSpan(
		snap.TraceID(),
		snap.SpanID(),
		snap.ParentSpanID(),
		snap.LineageID(),
		nil,
		causaltrace.ProcessHub,
		cmp.Or(hubID, "hub"),
		"http",
		route,
		start,
		time.Since(start).Milliseconds(),
		spanStatus,
		errCode,
		tags,
	))
}

// StartBroadcastSpan opens a short linked span in causaltrace.Default() for one async ws.broadcast delivery.
func StartBroadcastSpan(hubID, from, typ, triggerTP, lineage string) func() {
	if triggerTP == "" && lineage == "" {
		return func() {}
	}
	var tags []causaltrace.Tag
	if t, ok := causaltrace.NewTag("manager", from); ok {
		tags = append(tags, t)
	}
	var links []causaltrace.Link
	if l, ok := causaltrace.LinkFromTraceparent(triggerTP); ok {
		links = append(links, l)
	}
	_, end := causaltrace.StartLinkedSpan(
		context.Background(), nil, causaltrace.ProcessHub, cmp.Or(hubID, "hub"), "bus",
		"ws.broadcast:"+cmp.Or(typ, "unknown"), links, lineage, tags...,
	)
	return func() { end(nil, "") }
}

// FormatLoggedError formats a bounded single-line code and detail for a hub-generated HTTP error log.
func FormatLoggedError(body map[string]any, maxText int) string {
	code, _ := body["code"].(string)
	text, _ := body["error"].(string)
	if code == "" && text == "" {
		return ""
	}
	var b strings.Builder
	if code != "" {
		b.WriteString(" code=")
		if strings.Trim(code, "abcdefghijklmnopqrstuvwxyz0123456789_.-") == "" {
			b.WriteString(code)
		} else {
			b.WriteString(strconv.Quote(textfmt.Clip(code, 40)))
		}
	}
	quoted := func(s string) string { return strconv.Quote(textfmt.Clip(textfmt.OneLine(s), maxText)) }
	switch d := body["detail"].(type) {
	case string:
		if d != "" {
			b.WriteString(" detail=" + quoted(d))
			return b.String()
		}
	case nil:
	default:
		if raw, err := json.Marshal(d); err == nil {
			b.WriteString(" detail=" + quoted(string(raw)))
			return b.String()
		}
	}
	if text != "" {
		b.WriteString(" error=" + quoted(text))
	}
	return b.String()
}

// ClassifyGoroutineDump maps a manager debug.goroutine_dump RPC response or error to a DumpResult.
func ClassifyGoroutineDump(res assistantwire.GoroutineDumpResult, err error, offline bool) DumpResult {
	if err != nil {
		switch {
		case buswire.IsUnknownMethodErr(err):
			return DumpFailed("unsupported_legacy_manager")
		case errors.Is(err, context.DeadlineExceeded):
			return DumpFailed("timeout")
		case offline:
			return DumpFailed("manager_offline")
		default:
			return DumpFailed("rpc_error: " + textfmt.Clip(err.Error(), 120))
		}
	}
	if strings.TrimSpace(res.Stack) == "" {
		return DumpFailed("empty_stack_dump")
	}
	return DumpOK(res.Stack, res.Goroutines, res.Truncated)
}

// WriteReadyResponse writes the /api/v1/ready JSON payload with appropriate HTTP status and private diagnostics.
func WriteReadyResponse(w http.ResponseWriter, ok, includeDetails bool, reason, stage string, dbReachable bool, agedIdleInTx int, reentrantAcquires int64, leaseRenewAge float64) {
	status := http.StatusOK
	if !ok {
		status = http.StatusServiceUnavailable
	}
	body := map[string]any{"ready": ok}
	if reason != "" {
		body["reason"] = reason
	}
	if includeDetails {
		body["stage"] = stage
		body["hub_db_reachable"] = dbReachable
		body["aged_idle_in_tx"] = agedIdleInTx
		body["db_pool_reentrant_acquire_total"] = reentrantAcquires
		body["extension_lease_renew_age_seconds"] = leaseRenewAge
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
