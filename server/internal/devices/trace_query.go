package devices

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	nodeTraceQueryConcurrency = 8
	nodeTraceQueryTimeout     = 1500 * time.Millisecond
)

var errReservedDebugTraceQuery = &rpc.Error{Code: "forbidden", Message: "only the manager queries node traces"}

type nodeTraceTarget struct {
	machine string
	peer    *rpc.Peer
}

type nodeTraceOutcome struct {
	spans     []assistantwire.TraceSpan
	source    assistantwire.TraceSourceStatus
	truncated bool
}

// QueryNodeTraces fans out MethodDebugTraceQuery across this manager's connected local/non-hub nodes
// with bounded concurrency (8) and per-node timeout (1.5s). N-1 nodes without the method are reported
// cleanly as TraceSourceUnsupported.
func (d *Devices) QueryNodeTraces(ctx context.Context, q assistantwire.TraceQuery) ([]assistantwire.TraceSpan, []assistantwire.TraceSourceStatus, bool) {
	if d == nil {
		return nil, nil, false
	}
	machines := d.machinesNow()
	var targets []nodeTraceTarget
	var sources []assistantwire.TraceSourceStatus
	for _, m := range machines {
		if m.cfg.Kind == kindHub || m.stopped() {
			continue
		}
		m.mu.Lock()
		peer, derived := m.peer, m.derived
		m.mu.Unlock()
		if derived {
			continue
		}
		if peer == nil {
			sources = append(sources, assistantwire.TraceSourceStatus{
				Process:  assistantwire.TraceProcessNode,
				Instance: m.cfg.ID,
				Outcome:  assistantwire.TraceSourceOffline,
			})
			continue
		}
		select {
		case <-peer.Done():
			sources = append(sources, assistantwire.TraceSourceStatus{
				Process:  assistantwire.TraceProcessNode,
				Instance: m.cfg.ID,
				Outcome:  assistantwire.TraceSourceOffline,
			})
			continue
		default:
		}
		targets = append(targets, nodeTraceTarget{machine: m.cfg.ID, peer: peer})
	}
	if len(targets) == 0 {
		sortTraceSources(sources)
		return nil, sources, false
	}

	id := strings.TrimSpace(string(q.ID))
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
	nodeReq := proto.CausalTraceQuery{
		ID:    proto.CausalTraceQueryID(id),
		Limit: limit,
	}

	outcomes := make([]nodeTraceOutcome, len(targets))
	sem := make(chan struct{}, nodeTraceQueryConcurrency)
	var wg sync.WaitGroup
	for i, tgt := range targets {
		wg.Go(func() {
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outcomes[i] = nodeTraceOutcome{source: assistantwire.TraceSourceStatus{
					Process: assistantwire.TraceProcessNode, Instance: tgt.machine, Outcome: assistantwire.TraceSourceTimeout,
				}}
				return
			}
			outcomes[i] = queryOneNodeTraces(ctx, tgt, nodeReq)
		})
	}
	wg.Wait()

	var spans []assistantwire.TraceSpan
	truncated := false
	for _, o := range outcomes {
		spans = append(spans, o.spans...)
		sources = append(sources, o.source)
		truncated = truncated || o.truncated
	}
	sortTraceSources(sources)
	return spans, sources, truncated
}

func queryOneNodeTraces(ctx context.Context, tgt nodeTraceTarget, req proto.CausalTraceQuery) nodeTraceOutcome {
	nctx, cancel := context.WithTimeout(ctx, nodeTraceQueryTimeout)
	defer cancel()
	var res proto.CausalTraceResult
	err := tgt.peer.Call(nctx, proto.MethodDebugTraceQuery, req, &res)
	if err != nil {
		outcome := assistantwire.TraceSourceError
		detail := ""
		switch {
		case isNodeUnknownMethod(err):
			outcome = assistantwire.TraceSourceUnsupported
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
			outcome = assistantwire.TraceSourceTimeout
		case errors.Is(err, rpc.ErrClosed) || errors.Is(err, rpc.ErrSuspended):
			outcome = assistantwire.TraceSourceOffline
		default:
			detail = textfmt.Clip(oneLineErr(err), 120)
		}
		return nodeTraceOutcome{source: assistantwire.TraceSourceStatus{
			Process: assistantwire.TraceProcessNode, Instance: tgt.machine, Outcome: outcome, Detail: detail,
		}}
	}
	spans := protoSpansToWire(tgt.machine, res.Spans)
	return nodeTraceOutcome{
		spans: spans,
		source: assistantwire.TraceSourceStatus{
			Process: assistantwire.TraceProcessNode, Instance: tgt.machine, Outcome: assistantwire.TraceSourceOK, SpanCount: len(spans),
		},
		truncated: res.Truncated,
	}
}

func isNodeUnknownMethod(err error) bool {
	if buswire.IsUnknownMethodErr(err) {
		return true
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		msg := strings.ToLower(re.Message)
		return re.Code == "unsupported" || strings.Contains(msg, "unknown method") || strings.Contains(msg, "no handler")
	}
	return false
}

func protoSpansToWire(machine string, in []proto.CausalTraceSpan) []assistantwire.TraceSpan {
	if len(in) == 0 {
		return nil
	}
	out := make([]assistantwire.TraceSpan, 0, len(in))
	for _, s := range in {
		var links []assistantwire.TraceLink
		if len(s.Links) > 0 {
			links = make([]assistantwire.TraceLink, len(s.Links))
			for i, l := range s.Links {
				links[i] = assistantwire.TraceLink{
					TraceID: assistantwire.TraceQueryID(l.TraceID),
					SpanID:  assistantwire.TraceSpanID(l.SpanID),
				}
			}
		}
		var tags []assistantwire.TraceTag
		if len(s.Tags) > 0 {
			tags = make([]assistantwire.TraceTag, len(s.Tags))
			for i, tg := range s.Tags {
				tags[i] = assistantwire.TraceTag{Key: tg.Key, Value: tg.Value}
			}
		}
		proc := assistantwire.TraceProcessKind(s.Process)
		if proc == "" {
			proc = assistantwire.TraceProcessNode
		}
		out = append(out, assistantwire.TraceSpan{
			TraceID:      assistantwire.TraceQueryID(s.TraceID),
			SpanID:       assistantwire.TraceSpanID(s.SpanID),
			ParentSpanID: assistantwire.TraceSpanID(s.ParentSpanID),
			LineageID:    s.LineageID,
			Links:        links,
			Process:      proc,
			Instance:     cmp.Or(s.Instance, machine),
			Component:    s.Component,
			Method:       s.Method,
			StartedAt:    s.StartedAt,
			DurationMS:   s.DurationMS,
			Status:       assistantwire.TraceSpanStatus(cmp.Or(string(s.Status), string(assistantwire.TraceSpanOK))),
			ErrorCode:    assistantwire.TraceErrCode(s.ErrorCode),
			Tags:         tags,
		})
	}
	return out
}

func sortTraceSources(sources []assistantwire.TraceSourceStatus) {
	slices.SortFunc(sources, func(a, b assistantwire.TraceSourceStatus) int {
		return cmp.Or(strings.Compare(string(a.Process), string(b.Process)), strings.Compare(a.Instance, b.Instance))
	})
}

func propagateNodeTrace(ctx context.Context) (context.Context, string) {
	tp := cmp.Or(rpc.CallerTrace(ctx), causaltrace.TraceparentOf(ctx))
	lin := rpc.CallerLineage(ctx)
	if lin == "" {
		lin = rpc.LineageID(causaltrace.LineageOf(ctx))
	}
	return rpc.WithLineageIfUnset(rpc.WithTrace(ctx, tp), lin), tp
}
