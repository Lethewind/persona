package bus

import (
	"log/slog"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	DefaultConcurrentRequests = 256
	DefaultPendingCalls       = 512
	DefaultControlReserve     = 32
)

var busControlMethods = []string{
	MethodPing, assistantwire.MethodHello, assistantwire.MethodHealthDeep,
	assistantwire.MethodDebugGoroutineDump, assistantwire.MethodDebugTraceQuery,
}

// ApplyLimits configures read/write frame budgets and observe-first peer limits on a bus RPC peer.
func ApplyLimits(p *rpc.Peer, frameBytes int, scope string, logf func(string, ...any)) {
	p.ReadLimit, p.WriteLimit = frameBytes, frameBytes
	var logger *slog.Logger
	if logf != nil {
		logger = causaltrace.NewLogfAdapter(logf, "bus")
	}
	var onLimit func(rpc.LimitEvent)
	if logger != nil {
		onLimit = func(ev rpc.LimitEvent) {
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
	p.Limits = rpc.Limits{
		FrameBytes: frameBytes, ConcurrentRequests: DefaultConcurrentRequests, PendingCalls: DefaultPendingCalls,
		ControlReserve: DefaultControlReserve, Mode: rpc.LimitsModeFromEnv(), ControlMethods: busControlMethods,
		OnLimit: onLimit,
	}
	if logger != nil {
		p.OnWriteRejected = func(kind, op string, size, max int) {
			logger.Warn("rejected outgoing frame",
				slog.String("event", "write_rejected"),
				slog.String("scope", scope),
				slog.String("kind", kind),
				slog.String("method", op),
				slog.Int("bytes", size),
				slog.Int("limit", max),
			)
		}
	}
}
