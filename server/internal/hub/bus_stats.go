package hub

import (
	"cmp"
	"context"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hubhealth"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

const envBusStats = "PERSONA_BUS_STATS"

type busStats struct {
	logf       func(string, ...any)
	generation atomic.Uint64
	mu         sync.Mutex
	rows       map[busStatsKey]trafficCount
	timer      *time.Timer
	stopped    bool
}

type busStatsKey struct {
	minute                time.Time
	manager, name, detail string
	kind                  rpc.FrameKind
	generation            uint64
	inbound               bool
}

func newBusStats(logf func(string, ...any)) *busStats {
	if os.Getenv(envBusStats) != "1" {
		return nil
	}
	return &busStats{logf: logf}
}

func (h *Hub) observeBus(c *busConn) {
	stats, manager := h.bus.stats, c.ident.ID
	var generation uint64
	if stats != nil {
		generation = stats.generation.Add(1)
	}
	c.peer.ObserveFrame = func(frame rpc.FrameObservation) {
		kindName, safeName := busStatsKindName(frame.Kind), busStatsName(frame)
		h.bus.counters.Record(frame.Inbound, kindName, safeName, frame.Bytes)
		telemetry.BusFrame(frame.Inbound, kindName, safeName, frame.Bytes)
		if stats != nil {
			stats.record(manager, generation, safeName, frame)
		}
	}
}

func (h *Hub) callHTTPEnvelope(ctx context.Context, caller buswire.Caller, route string, params, out any, defaultTimeout bool) error {
	const method = assistantwire.MethodHTTP
	if route != "" && h.bus.stats != nil {
		switch c := caller.(type) {
		case *busConn:
			return c.callWithFrameDetail(ctx, method, params, out, route)
		case managerBusCaller:
			if defaultTimeout {
				return h.callBusDetail(ctx, c.id, method, params, out, route)
			}
			return h.callBusAsIsDetail(ctx, c.id, method, params, out, route)
		}
	}
	return caller.Call(ctx, method, params, out)
}

func busStatsDeviceOp(ctx context.Context, method string) string {
	// Manager-originated device calls can carry arbitrary method names. Keep only known labels there.
	if _, fromManager := callerOf(ctx); !fromManager || devicewire.IsReadCallMethod(method) {
		return method
	}
	return ""
}

func busStatsKindName(k rpc.FrameKind) string {
	switch k {
	case rpc.FrameEvent:
		return "event"
	case rpc.FrameReply:
		return "reply"
	default:
		return "method"
	}
}

func busStatsName(f rpc.FrameObservation) string {
	name := cmp.Or(f.Name, "unknown")
	// A remote name is safe to log only when it is part of the hub's protocol.
	switch {
	case f.Kind == rpc.FrameEvent && f.Inbound:
		if busEvents[name] == nil && name != "rpc.cancel" && name != "rpc.lanes" {
			return "unknown"
		}
	case f.Kind == rpc.FrameRequest && f.Inbound, f.Kind == rpc.FrameReply && !f.Inbound:
		if busMethods[name] == nil && name != busHello && name != "rpc.lanes" {
			return "unknown"
		}
	}
	return name
}

func (s *busStats) record(manager string, generation uint64, name string, frame rpc.FrameObservation) {
	key := busStatsKey{manager: manager, generation: generation, inbound: frame.Inbound, kind: frame.Kind, name: name, detail: frame.Detail}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	now := time.Now().UTC()
	key.minute = now.Truncate(time.Minute)
	row := s.rows[key]
	row.count++
	row.bytes += int64(frame.Bytes)
	row.maxBytes = max(row.maxBytes, int64(frame.Bytes))
	putEntry(&s.rows, key, row)
	if s.timer == nil {
		s.schedule(now)
	}
}

// schedule arms a single timer for the next UTC minute. The caller holds mu.
func (s *busStats) schedule(now time.Time) {
	s.timer = time.AfterFunc(now.Truncate(time.Minute).Add(time.Minute).Sub(now), func() { s.flush(false) })
}

func (s *busStats) flush(stop bool) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.stopped = stop
	now := time.Now().UTC()
	minute := now.Truncate(time.Minute)
	var rows map[busStatsKey]trafficCount
	for key, row := range s.rows {
		if stop || key.minute.Before(minute) {
			putEntry(&rows, key, row)
			delete(s.rows, key)
		}
	}
	if len(s.rows) == 0 {
		s.rows = nil
	} else if !stop {
		s.schedule(now)
	}
	s.mu.Unlock()
	for key, row := range rows {
		s.logf("%s", hubhealth.FormatBusStatsRow(key.minute, key.manager, key.generation, key.inbound, busStatsKindName(key.kind), key.name, key.detail, row.count, row.bytes, row.maxBytes))
	}
}
