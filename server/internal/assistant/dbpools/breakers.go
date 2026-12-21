package dbpools

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/spendcap"
)

var (
	workflowBudgetProbe atomic.Pointer[breakerreg.Probe]
	stopLossProbe       atomic.Pointer[breakerreg.Probe]
)

// SetWorkflowBudgetProbe registers (or clears when nil) the Manager workflow budget breaker probe
// reported under "workflow.budget" by ManagerBreakerProbe.
func SetWorkflowBudgetProbe(p breakerreg.Probe) {
	if p == nil {
		workflowBudgetProbe.Store(nil)
		return
	}
	workflowBudgetProbe.Store(&p)
}

// SetStopLossProbe registers (or clears when nil) the Manager stop-loss breaker probe
// reported under "stoploss.directives" by ManagerBreakerProbe.
func SetStopLossProbe(p breakerreg.Probe) {
	if p == nil {
		stopLossProbe.Store(nil)
		return
	}
	stopLossProbe.Store(&p)
}

type extensionBreakersReader interface {
	ExtensionBreakers(time.Time) []breakerreg.Snapshot
}

// ManagerBreakerProbe builds one read-only, zero-DB-I/O probe aggregating all Manager-side circuit breakers.
func ManagerBreakerProbe(_ context.Context, m *models.Component, cards *cardburst.Tracker, ext any, extra ...breakerreg.Probe) breakerreg.Probe {
	var reg breakerreg.Registry
	reg.Register(ai.BreakerSnapshots)
	reg.Register(func(now time.Time) []breakerreg.Snapshot { return purposeCircuitSnapshots(m, now) })
	reg.Register(func(now time.Time) []breakerreg.Snapshot {
		if m == nil {
			return breakerreg.SummarizeClosed("models.terminal_cooldown", nil, breakerreg.DefaultMaxActive)
		}
		return m.TerminalCooldownSnapshots(now)
	})
	reg.Register(func(now time.Time) []breakerreg.Snapshot { return channelPaceSnapshots(m, now) })
	reg.Register(func(time.Time) []breakerreg.Snapshot { return launcherHealthSnapshots(m) })
	reg.Register(func(now time.Time) []breakerreg.Snapshot {
		if m == nil {
			return breakerreg.SummarizeClosed("models.canary", nil, breakerreg.DefaultMaxActive)
		}
		return m.CanaryBreakerSnapshots(now)
	})
	reg.Register(cards.BreakerSnapshots)
	reg.Register(func(now time.Time) []breakerreg.Snapshot { return spendcap.Default().BreakerSnapshots(now) })
	reg.Register(func(now time.Time) []breakerreg.Snapshot {
		if p := workflowBudgetProbe.Load(); p != nil && *p != nil {
			return (*p)(now)
		}
		return nil
	})
	reg.Register(func(now time.Time) []breakerreg.Snapshot {
		if r, ok := ext.(extensionBreakersReader); ok {
			return r.ExtensionBreakers(now)
		}
		return breakerreg.SummarizeClosed("extension.host_restart", nil, breakerreg.DefaultMaxActive)
	})
	for _, p := range extra {
		reg.Register(p)
	}
	return func(now time.Time) []breakerreg.Snapshot {
		snaps := reg.Snapshots(now)
		for _, s := range snaps {
			if s.Name() == "stoploss.directives" {
				return snaps
			}
		}
		if p := stopLossProbe.Load(); p != nil && *p != nil {
			return append(snaps, (*p)(now)...)
		}
		return append(snaps, breakerreg.SummarizeClosed("stoploss.directives", nil, breakerreg.DefaultMaxActive)...)
	}
}

func purposeCircuitSnapshots(m *models.Component, now time.Time) []breakerreg.Snapshot {
	if m == nil {
		return breakerreg.SummarizeClosed("models.purpose_circuit", nil, breakerreg.DefaultMaxActive)
	}
	return projectPurposeHealthSnapshots(m.PurposeHealthSnapshots(), now)
}

func projectPurposeHealthSnapshots(list []assistantwire.PurposeModelHealth, now time.Time) []breakerreg.Snapshot {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var active []breakerreg.Snapshot
	for _, h := range list {
		var st breakerreg.State
		var reason string
		switch h.State {
		case assistantwire.PurposeCircuitOpen:
			if !h.OpenUntil.IsZero() && !now.Before(h.OpenUntil) {
				st, reason = breakerreg.StateHalfOpen, "probe_due"
			} else {
				st, reason = breakerreg.StateOpen, cmp.Or(string(h.LastFailureKind), "error_rate")
			}
		case assistantwire.PurposeCircuitHalfOpen:
			st, reason = breakerreg.StateHalfOpen, cmp.Or(string(h.LastFailureKind), "probing")
		default:
			continue
		}
		scope := h.Purpose + "/" + h.Provider
		if h.Model != "" {
			scope += ":" + h.Model
		}
		active = append(active, breakerreg.NewSnapshot("models.purpose_circuit", scope, st, h.OpenedAt, reason))
	}
	return breakerreg.SummarizeClosed("models.purpose_circuit", active, breakerreg.DefaultMaxActive)
}

func sanitizeChannelScope(ch string) string {
	prefix, rest, hasPrefix := strings.Cut(ch, ":")
	if hasPrefix && prefix == "endpoint" {
		if u, err := url.Parse(rest); err == nil && u.Host != "" {
			return "endpoint:" + u.Host + u.Path
		}
	}
	s := ch
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if hasPrefix && prefix == "endpoint" {
		if at := strings.LastIndex(s, "@"); at >= 0 {
			s = "endpoint:" + s[at+1:]
		}
	}
	return s
}

func channelPaceSnapshots(m *models.Component, now time.Time) []breakerreg.Snapshot {
	if m == nil {
		return breakerreg.SummarizeClosed("models.channel_pace", nil, breakerreg.DefaultMaxActive)
	}
	return projectChannelPaceSnapshots(m.ChannelPaceSnapshot(now), now)
}

func projectChannelPaceSnapshots(list []assistantwire.ChannelPaceStatus, now time.Time) []breakerreg.Snapshot {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var active []breakerreg.Snapshot
	for _, st := range list {
		var bs breakerreg.State
		var since time.Time
		var reason string
		switch st.State {
		case assistantwire.ChannelPaceCooling:
			if !st.CoolingUntil.IsZero() && !now.Before(st.CoolingUntil) {
				bs, since, reason = breakerreg.StateHalfOpen, st.Last429At, "429_probe_due"
			} else {
				bs, since, reason = breakerreg.StateOpen, st.Last429At, fmt.Sprintf("429_cooldown_l%d", st.CooldownLevel)
			}
		case assistantwire.ChannelPaceHalfOpen:
			bs, since, reason = breakerreg.StateHalfOpen, cmp.Or(st.ProbeStartedAt, st.Last429At), "429_probe"
		case assistantwire.ChannelPacePacing:
			bs, since, reason = breakerreg.StateDegraded, st.Last429At, "429_pacing"
		default:
			continue
		}
		scope := sanitizeChannelScope(st.Key.Channel)
		if st.Key.Model != "" {
			scope += ":" + st.Key.Model
		}
		active = append(active, breakerreg.NewSnapshot("models.channel_pace", scope, bs, since, reason))
	}
	return breakerreg.SummarizeClosed("models.channel_pace", active, breakerreg.DefaultMaxActive)
}

func launcherHealthSnapshots(m *models.Component) []breakerreg.Snapshot {
	var active []breakerreg.Snapshot
	// Lock-free atomic read: never blocks on models' c.health.Mu during :fg PG saturation (#18578).
	if recs, ok := m.LauncherHealthSnapshotNonBlocking(); ok {
		for _, r := range recs {
			if !r.Failing() {
				continue
			}
			st := breakerreg.StateDegraded
			if r.State == models.HealthBlocked {
				st = breakerreg.StateOpen
			}
			active = append(active, breakerreg.NewSnapshot("models.launcher_health", r.Machine+"/"+cmp.Or(r.Channel, r.Launcher), st, r.CheckedAt, cmp.Or(r.Kind, r.State)))
		}
	}
	return breakerreg.SummarizeClosed("models.launcher_health", active, breakerreg.DefaultMaxActive)
}

func toWireBreakers(snaps []breakerreg.Snapshot) []assistantwire.BreakerSnapshot {
	if len(snaps) == 0 {
		return nil
	}
	out := make([]assistantwire.BreakerSnapshot, len(snaps))
	for i, s := range snaps {
		out[i] = assistantwire.BreakerSnapshot{Name: s.Name(), Scope: s.Scope(), State: assistantwire.BreakerState(s.State().String()), Since: s.Since(), Reason: s.Reason()}
	}
	return out
}
