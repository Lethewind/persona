package hubhealth

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	traceFanoutConcurrency      = 8
	traceManagerTimeout         = 2500 * time.Millisecond
	traceManagerTimeoutWithNode = 4 * time.Second
)

// TraceManagerTarget binds one connected manager identity to its bus trace-query RPC call.
type TraceManagerTarget struct {
	mgr  string
	call func(context.Context, assistantwire.TraceQuery) (assistantwire.TraceQueryResult, error)
}

// NewTraceManagerTarget creates a fanout target for one connected manager.
func NewTraceManagerTarget(managerID string, call func(context.Context, assistantwire.TraceQuery) (assistantwire.TraceQueryResult, error)) TraceManagerTarget {
	return TraceManagerTarget{mgr: managerID, call: call}
}

// ServeTraceQuery handles GET /api/v1/hub/traces and GET /api/v1/hub/traces/{id}.
func ServeTraceQuery(w http.ResponseWriter, r *http.Request, hubID string, ring *causaltrace.Ring, targets []TraceManagerTarget) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	id := strings.TrimSpace(r.PathValue("id"))
	if id != "" && !causaltrace.ValidTraceID(id) && !causaltrace.ValidLineageID(id) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "bad_request", "error": "invalid trace_id or lineage_id"})
		return
	}
	limit := causaltrace.DefaultRecentLimit
	if id != "" {
		limit = causaltrace.DefaultQueryLimit
	}
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n <= 0 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "bad_request", "error": "limit must be a positive integer"})
			return
		}
		limit = min(n, causaltrace.MaxQueryLimit)
	}
	nodesRaw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("nodes")))
	includeNodes := nodesRaw == "1" || nodesRaw == "true" || nodesRaw == "yes"
	res := FanoutTraceQuery(r.Context(), hubID, ring, targets, assistantwire.TraceQuery{
		ID:           assistantwire.TraceQueryID(id),
		Limit:        limit,
		IncludeNodes: includeNodes,
	})
	_ = json.NewEncoder(w).Encode(res)
}

// FanoutTraceQuery collects causal trace spans from the Hub ring and all target managers (and optionally their nodes).
func FanoutTraceQuery(ctx context.Context, hubID string, ring *causaltrace.Ring, targets []TraceManagerTarget, q assistantwire.TraceQuery) assistantwire.TraceQueryResult {
	if ring == nil {
		ring = causaltrace.Default()
	}
	id := strings.TrimSpace(string(q.ID))
	q.ID = assistantwire.TraceQueryID(id)
	limit := q.Limit
	if limit <= 0 {
		if id == "" {
			limit = causaltrace.DefaultRecentLimit
		} else {
			limit = causaltrace.DefaultQueryLimit
		}
	}
	if limit > causaltrace.MaxQueryLimit {
		limit = causaltrace.MaxQueryLimit
	}
	q.Limit = limit
	hubInst := cmp.Or(strings.TrimSpace(hubID), "hub")

	rawHub, truncated := ring.Query(id, limit)
	allSpans := hubSpansToWire(rawHub)
	sources := []assistantwire.TraceSourceStatus{{
		Process:   assistantwire.TraceProcessHub,
		Instance:  hubInst,
		Outcome:   assistantwire.TraceSourceOK,
		SpanCount: len(allSpans),
	}}

	if len(targets) > 0 {
		timeout := traceManagerTimeout
		if q.IncludeNodes {
			timeout = traceManagerTimeoutWithNode
		}
		type mgrOut struct {
			spans     []assistantwire.TraceSpan
			sources   []assistantwire.TraceSourceStatus
			truncated bool
		}
		results := make([]mgrOut, len(targets))
		sem := make(chan struct{}, traceFanoutConcurrency)
		var wg sync.WaitGroup
		for i, tgt := range targets {
			wg.Add(1)
			go func(idx int, t TraceManagerTarget) {
				defer wg.Done()
				if t.call == nil {
					results[idx].sources = []assistantwire.TraceSourceStatus{{
						Process:  assistantwire.TraceProcessManager,
						Instance: t.mgr,
						Outcome:  assistantwire.TraceSourceOffline,
					}}
					return
				}
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					results[idx].sources = []assistantwire.TraceSourceStatus{{
						Process:  assistantwire.TraceProcessManager,
						Instance: t.mgr,
						Outcome:  assistantwire.TraceSourceTimeout,
						Detail:   "trace query canceled",
					}}
					return
				}
				mctx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				res, err := t.call(mctx, q)
				if err != nil {
					results[idx].sources = []assistantwire.TraceSourceStatus{classifyManagerError(t.mgr, mctx, err)}
					return
				}
				results[idx].spans = res.Spans
				results[idx].truncated = res.Truncated
				if len(res.Sources) > 0 {
					results[idx].sources = res.Sources
				} else {
					results[idx].sources = []assistantwire.TraceSourceStatus{{
						Process:   assistantwire.TraceProcessManager,
						Instance:  t.mgr,
						Outcome:   assistantwire.TraceSourceOK,
						SpanCount: len(res.Spans),
					}}
				}
			}(i, tgt)
		}
		wg.Wait()
		for _, r := range results {
			allSpans = append(allSpans, r.spans...)
			sources = append(sources, r.sources...)
			truncated = truncated || r.truncated
		}
	}

	merged, cut := dedupeAndSortSpans(allSpans, limit, id == "")
	truncated = truncated || cut
	slices.SortFunc(sources, func(a, b assistantwire.TraceSourceStatus) int {
		if c := cmp.Compare(processOrder(a.Process), processOrder(b.Process)); c != 0 {
			return c
		}
		return cmp.Compare(a.Instance, b.Instance)
	})
	return assistantwire.TraceQueryResult{
		QueryID:   q.ID,
		Spans:     merged,
		Sources:   sources,
		Truncated: truncated,
	}
}

func classifyManagerError(mgr string, mctx context.Context, err error) assistantwire.TraceSourceStatus {
	st := assistantwire.TraceSourceStatus{
		Process:  assistantwire.TraceProcessManager,
		Instance: mgr,
	}
	switch {
	case buswire.IsUnknownMethodErr(err):
		st.Outcome = assistantwire.TraceSourceUnsupported
		st.Detail = "manager does not support debug.trace_query"
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(mctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		st.Outcome = assistantwire.TraceSourceTimeout
		st.Detail = "trace query timed out"
	case strings.Contains(err.Error(), "not connected") || strings.Contains(err.Error(), "offline"):
		st.Outcome = assistantwire.TraceSourceOffline
		st.Detail = "manager offline"
	default:
		st.Outcome = assistantwire.TraceSourceError
		st.Detail = textfmt.Clip(textfmt.OneLine(err.Error()), 120)
	}
	return st
}

func hubSpansToWire(in []causaltrace.Span) []assistantwire.TraceSpan {
	out := make([]assistantwire.TraceSpan, 0, len(in))
	for _, s := range in {
		var links []assistantwire.TraceLink
		if src := s.Links(); len(src) > 0 {
			links = make([]assistantwire.TraceLink, len(src))
			for i, l := range src {
				links[i] = assistantwire.TraceLink{
					TraceID: assistantwire.TraceQueryID(l.TraceID()),
					SpanID:  assistantwire.TraceSpanID(l.SpanID()),
				}
			}
		}
		var tags []assistantwire.TraceTag
		if src := s.Tags(); len(src) > 0 {
			tags = make([]assistantwire.TraceTag, len(src))
			for i, tg := range src {
				tags[i] = assistantwire.TraceTag{Key: tg.Key(), Value: tg.Value()}
			}
		}
		out = append(out, assistantwire.TraceSpan{
			TraceID:      assistantwire.TraceQueryID(s.TraceID()),
			SpanID:       assistantwire.TraceSpanID(s.SpanID()),
			ParentSpanID: assistantwire.TraceSpanID(s.ParentSpanID()),
			LineageID:    rpc.LineageID(s.LineageID()),
			Links:        links,
			Process:      assistantwire.TraceProcessKind(s.Process().String()),
			Instance:     s.Instance(),
			Component:    s.Component(),
			Method:       s.Method(),
			StartedAt:    s.StartedAt(),
			DurationMS:   s.DurationMS(),
			Status:       assistantwire.TraceSpanStatus(s.Status().String()),
			ErrorCode:    assistantwire.TraceErrCode(s.ErrorCode()),
			Tags:         tags,
		})
	}
	return out
}

type traceSpanKey struct {
	trace string
	span  string
	proc  string
	inst  string
}

func dedupeAndSortSpans(in []assistantwire.TraceSpan, limit int, keepNewest bool) ([]assistantwire.TraceSpan, bool) {
	if len(in) == 0 {
		return []assistantwire.TraceSpan{}, false
	}
	seen := make(map[traceSpanKey]struct{}, len(in))
	out := make([]assistantwire.TraceSpan, 0, len(in))
	for _, s := range in {
		k := traceSpanKey{
			trace: string(s.TraceID),
			span:  string(s.SpanID),
			proc:  string(s.Process),
			inst:  s.Instance,
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b assistantwire.TraceSpan) int {
		return cmp.Or(
			a.StartedAt.Compare(b.StartedAt),
			cmp.Compare(processOrder(a.Process), processOrder(b.Process)),
			cmp.Compare(string(a.TraceID), string(b.TraceID)),
			cmp.Compare(string(a.SpanID), string(b.SpanID)),
			cmp.Compare(string(a.Process), string(b.Process)),
			cmp.Compare(a.Instance, b.Instance),
		)
	})
	if limit > 0 && len(out) > limit {
		if keepNewest {
			return out[len(out)-limit:], true
		}
		return out[:limit], true
	}
	return out, false
}

func processOrder(p assistantwire.TraceProcessKind) int {
	switch p {
	case assistantwire.TraceProcessHub:
		return 0
	case assistantwire.TraceProcessManager:
		return 1
	case assistantwire.TraceProcessNode:
		return 2
	case assistantwire.TraceProcessRuntime:
		return 3
	default:
		return 4
	}
}
