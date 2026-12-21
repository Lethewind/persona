package runtimeextras

import (
	"log/slog"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// MethodRuntimeHello registers a companion on the node runtime socket.
const MethodRuntimeHello = "runtime.hello"

var (
	nodeControlMethods    = []string{"node.info", "engine.use", nodeproto.MethodDebugTraceQuery, nodeproto.MethodStopLossSync}
	runtimeControlMethods = []string{"runtime.ping", MethodRuntimeHello, "ping"}
)

func slogLimitCallback(scope string, logf func(string, ...any)) func(rpc.LimitEvent) {
	if logf == nil {
		return nil
	}
	logger := causaltrace.NewLogfAdapter(logf, scope)
	return func(ev rpc.LimitEvent) {
		action, class := "observed", "data"
		if ev.Enforced {
			action = "rejected"
		}
		if ev.Control {
			class = "control"
		}
		logger.Warn("rpc limit excursion",
			slog.String("event", "limit_exceeded"),
			slog.String("scope", scope),
			slog.String("action", action),
			slog.String("metric", ev.Metric.String()),
			slog.String("class", class),
			slog.String("method", ev.Method),
			slog.Int("observed", ev.Observed),
			slog.Int("limit", ev.Limit),
			slog.String("mode", ev.Mode.String()),
			slog.Int64("suppressed", ev.Suppressed),
		)
	}
}

// ApplyNodeLimits configures observe-first peer budgets on the node side of the manager↔node link.
func ApplyNodeLimits(p *rpc.Peer, logf func(string, ...any)) {
	p.ReadLimit = nodeproto.RPCReadLimit
	p.Limits = rpc.Limits{
		FrameBytes: nodeproto.RPCReadLimit, ConcurrentRequests: 128, PendingCalls: 256, ControlReserve: 16,
		Mode: rpc.LimitsModeFromEnv(), ControlMethods: nodeControlMethods, OnLimit: slogLimitCallback("node", logf),
	}
}

// ApplyRuntimeLimits configures observe-first peer budgets on runtime.sock and daemon links.
func ApplyRuntimeLimits(p *rpc.Peer, scope string, logf func(string, ...any)) {
	p.Limits = rpc.Limits{
		FrameBytes: 64 << 20, ConcurrentRequests: 64, PendingCalls: 128, ControlReserve: 16,
		Mode: rpc.LimitsModeFromEnv(), ControlMethods: runtimeControlMethods, OnLimit: slogLimitCallback(scope, logf),
	}
}
