package runtimeextras

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var nodeInstanceName = func() string {
	host, _ := os.Hostname()
	return cmp.Or(host, "node")
}()

// StartNodeSpan opens a bounded causal span in the node's local ring buffer for an inbound manager RPC.
// It skips high-frequency keepalive pings and trace-query control calls.
func StartNodeSpan(ctx context.Context, method string) (context.Context, func(error)) {
	return StartNodeSpanIn(ctx, nil, method)
}

// StartNodeSpanIn is StartNodeSpan targeting an explicit ring (for tests; nil uses causaltrace.Default()).
func StartNodeSpanIn(ctx context.Context, ring *causaltrace.Ring, method string) (context.Context, func(error)) {
	if method == "ping" || method == proto.MethodDebugTraceQuery {
		return ctx, func(error) {}
	}
	spanCtx, end := causaltrace.StartSpan(
		ctx, ring, causaltrace.ProcessNode, nodeInstanceName, "node", method,
		rpc.CallerTrace(ctx), string(rpc.CallerLineage(ctx)),
	)
	return spanCtx, func(err error) {
		code := ""
		var re *rpc.Error
		if errors.As(err, &re) {
			code = re.Code
		}
		end(err, code)
	}
}

// PropagateRuntimeTrace attaches the active W3C traceparent and causal lineage_id onto ctx
// for outbound Node -> Runtime / Daemon RPC calls.
func PropagateRuntimeTrace(ctx context.Context) context.Context {
	tp := cmp.Or(causaltrace.TraceparentOf(ctx), rpc.CallerTrace(ctx))
	lin := rpc.LineageID(causaltrace.LineageOf(ctx))
	if lin == "" {
		lin = rpc.CallerLineage(ctx)
	}
	return rpc.WithLineage(rpc.WithTrace(ctx, tp), lin)
}

// LogNodeConnectionLost emits a structured slog line when a resident node loses its manager transport.
func LogNodeConnectionLost(logf func(string, ...any), err error, resumeWindow time.Duration) {
	if logf == nil {
		return
	}
	causaltrace.NewLogfAdapter(logf, "node").Warn("connection lost; keeping for manager resume",
		slog.String("event", "connection_lost"),
		slog.Duration("resume_window", resumeWindow),
		slog.Any("reason", err),
	)
}

// LogNodeConnectionLostForHandover logs a planned manager handover disconnect at info level so
// routine hot handovers do not look like unexpected outages, delegating unexpected drops to LogNodeConnectionLost.
func LogNodeConnectionLostForHandover(logf func(string, ...any), err error, resumeWindow time.Duration, planned bool) {
	if !planned {
		LogNodeConnectionLost(logf, err, resumeWindow)
		return
	}
	if logf == nil {
		return
	}
	causaltrace.NewLogfAdapter(logf, "node").Info("connection closed for planned manager handover; holding for resume",
		slog.String("event", "planned_handover_disconnect"),
		slog.Duration("resume_window", resumeWindow),
		slog.Any("reason", err),
	)
}

// LogRuntime emits a structured slog line for runtime.sock lifecycle events.
func LogRuntime(logf func(string, ...any), event, runtimeName string, serial int, detail string, err error) {
	if logf == nil {
		return
	}
	logger := causaltrace.NewLogfAdapter(logf, "runtime")
	attrs := []any{
		slog.String("event", event),
		slog.String("runtime", runtimeName),
		slog.Int("serial", serial),
	}
	if detail != "" {
		attrs = append(attrs, slog.String("detail", detail))
	}
	if err != nil {
		attrs = append(attrs, slog.Any("reason", err))
		logger.Warn("runtime "+event, attrs...)
		return
	}
	logger.Info("runtime "+event, attrs...)
}

// LogDaemon emits a structured slog line for external daemon runtime lifecycle events.
func LogDaemon(logf func(string, ...any), event, daemonID, endpoint string, err error) {
	if logf == nil {
		return
	}
	logger := causaltrace.NewLogfAdapter(logf, "runtime")
	attrs := []any{
		slog.String("event", event),
		slog.String("daemon", daemonID),
	}
	if endpoint != "" {
		attrs = append(attrs, slog.String("endpoint", endpoint))
	}
	if err != nil {
		attrs = append(attrs, slog.Any("reason", err))
		logger.Warn("daemon "+event, attrs...)
		return
	}
	logger.Info("daemon "+event, attrs...)
}
