package hubhealth

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ManagerHealthSnapshots projects hub-monitored manager circuits into read-only breaker snapshots.
func ManagerHealthSnapshots(reg *Registry, override *Circuit, pgReachable bool) []breakerreg.Snapshot {
	states := map[string]State{}
	if reg != nil {
		states = reg.Snapshots()
	}
	if override != nil {
		states[assistantwire.AssistantID] = override.State()
	}
	if !pgReachable {
		if len(states) == 0 {
			states[assistantwire.AssistantID] = State{}.WithPGUnreachable()
		} else {
			for id, st := range states {
				states[id] = st.WithPGUnreachable()
			}
		}
	}
	var active []breakerreg.Snapshot
	for id, st := range states {
		bs := breakerreg.StateOpen
		switch st.Stage() {
		case "", "healthy":
			continue
		case "warn":
			bs = breakerreg.StateDegraded
		}
		active = append(active, breakerreg.NewSnapshot("hub.manager_health", id, bs, st.UnhealthySince(), cmp.Or(st.Reason(), st.Stage())))
	}
	return breakerreg.SummarizeClosed("hub.manager_health", active, breakerreg.DefaultMaxActive)
}

// BusStoreBackoffSnapshots reports whether the hub's bus token-lookup store backoff circuit is open.
func BusStoreBackoffSnapshots(storeDownUntilUnixNano int64, now time.Time) []breakerreg.Snapshot {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var active []breakerreg.Snapshot
	if storeDownUntilUnixNano > now.UnixNano() {
		until := time.Unix(0, storeDownUntilUnixNano).UTC().Format(time.RFC3339)
		active = append(active, breakerreg.NewSnapshot("hub.bus_store_backoff", "bus", breakerreg.StateOpen, time.Time{}, "backoff_until="+until))
	}
	return breakerreg.SummarizeClosed("hub.bus_store_backoff", active, breakerreg.DefaultMaxActive)
}

// ToWire converts internal breakerreg snapshots to assistantwire contract snapshots.
func ToWire(snaps []breakerreg.Snapshot) []assistantwire.BreakerSnapshot {
	if len(snaps) == 0 {
		return nil
	}
	out := make([]assistantwire.BreakerSnapshot, len(snaps))
	for i, s := range snaps {
		out[i] = assistantwire.BreakerSnapshot{Name: s.Name(), Scope: s.Scope(), State: assistantwire.BreakerState(s.State().String()), Since: s.Since(), Reason: s.Reason()}
	}
	return out
}

// CollectDeepBreakers merges Hub-local circuit breakers with per-manager deep-health breaker snapshots.
func CollectDeepBreakers(reg *Registry, override *Circuit, pgReachable bool, storeDownUntilUnixNano int64, byManager map[string][]assistantwire.BreakerSnapshot, now time.Time) []assistantwire.BreakerSnapshot {
	var br breakerreg.Registry
	br.Register(func(time.Time) []breakerreg.Snapshot { return ManagerHealthSnapshots(reg, override, pgReachable) })
	br.Register(func(at time.Time) []breakerreg.Snapshot { return BusStoreBackoffSnapshots(storeDownUntilUnixNano, at) })
	out := ToWire(br.Snapshots(now))
	for id, list := range byManager {
		prefix := "manager:" + id
		for _, b := range list {
			if b.Scope == "" {
				b.Scope = prefix
			} else {
				b.Scope = prefix + "/" + b.Scope
			}
			out = append(out, b)
		}
	}
	slices.SortFunc(out, func(a, b assistantwire.BreakerSnapshot) int {
		return cmp.Or(
			cmp.Compare(breakerreg.SeverityOf(string(b.State)), breakerreg.SeverityOf(string(a.State))),
			strings.Compare(a.Name, b.Name),
			strings.Compare(a.Scope, b.Scope),
			strings.Compare(a.Reason, b.Reason),
			a.Since.Compare(b.Since),
		)
	})
	return out
}

// FormatBreakerNote renders one non-closed circuit breaker snapshot as a single diagnostic note line.
func FormatBreakerNote(b assistantwire.BreakerSnapshot) string {
	line := b.Name
	if b.Scope != "" {
		line += " [" + b.Scope + "]"
	}
	line += " " + string(b.State)
	if !b.Since.IsZero() {
		line += " since " + b.Since.UTC().Format(time.RFC3339)
	}
	if b.Reason != "" {
		line += ": " + b.Reason
	}
	return line
}

// ReportDoctorBreakers queries GET /api/v1/health/deep (accepting both 200 and 503) and emits doctor findings.
func ReportDoctorBreakers(ctx context.Context, get func(context.Context, string) (*http.Response, error), l i18n.Lang, okFn, problemFn, infoFn func(string, string), noteFn func(string)) {
	resp, err := get(ctx, "/api/v1/health/deep")
	if err != nil {
		return
	}
	var body struct {
		Breakers []assistantwire.BreakerSnapshot `json:"breakers"`
		Manager  *struct {
			CapabilityDrift *assistantwire.FleetCapabilityDriftSummary `json:"capability_drift"`
		} `json:"manager"`
		Managers map[string]struct {
			Report *struct {
				CapabilityDrift *assistantwire.FleetCapabilityDriftSummary `json:"capability_drift"`
			} `json:"report"`
		} `json:"managers"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body)
	resp.Body.Close()
	item := i18n.T(l, "hub-doctor.item_breakers")
	switch {
	case resp.StatusCode == http.StatusNotFound, (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusServiceUnavailable) && (decodeErr != nil || len(body.Breakers) == 0):
		infoFn(item, i18n.T(l, "hub-doctor.breakers_unavailable"))
		if decodeErr == nil && (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusServiceUnavailable) {
			ReportDoctorCapabilityDrift(extractDoctorCapabilityDrift(body.Manager, body.Managers), l, okFn, infoFn, noteFn)
		}
		return
	case resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusServiceUnavailable:
		infoFn(item, i18n.T(l, "hub-doctor.breakers_http", i18n.Args{"status": resp.StatusCode}))
		return
	}
	var severe, degraded []assistantwire.BreakerSnapshot
	for _, b := range body.Breakers {
		switch b.State {
		case assistantwire.BreakerOpen, assistantwire.BreakerPaused, assistantwire.BreakerQuarantined:
			severe = append(severe, b)
		case assistantwire.BreakerDegraded, assistantwire.BreakerHalfOpen:
			degraded = append(degraded, b)
		}
	}
	switch {
	case len(severe) > 0:
		problemFn(item, i18n.T(l, "hub-doctor.breakers_problem", i18n.Args{"count": len(severe)}))
		for _, b := range append(severe, degraded...) {
			noteFn(FormatBreakerNote(b))
		}
	case len(degraded) > 0:
		infoFn(item, i18n.T(l, "hub-doctor.breakers_degraded", i18n.Args{"count": len(degraded)}))
		for _, b := range degraded {
			noteFn(FormatBreakerNote(b))
		}
	default:
		okFn(item, i18n.T(l, "hub-doctor.breakers_ok", i18n.Args{"count": len(body.Breakers)}))
	}
	ReportDoctorCapabilityDrift(extractDoctorCapabilityDrift(body.Manager, body.Managers), l, okFn, infoFn, noteFn)
}

func extractDoctorCapabilityDrift(
	mgr *struct {
		CapabilityDrift *assistantwire.FleetCapabilityDriftSummary `json:"capability_drift"`
	},
	mgrs map[string]struct {
		Report *struct {
			CapabilityDrift *assistantwire.FleetCapabilityDriftSummary `json:"capability_drift"`
		} `json:"report"`
	},
) *assistantwire.FleetCapabilityDriftSummary {
	if mgr != nil && mgr.CapabilityDrift != nil {
		return mgr.CapabilityDrift
	}
	if len(mgrs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(mgrs))
	for id := range mgrs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if sec := mgrs[id]; sec.Report != nil && sec.Report.CapabilityDrift != nil {
			return sec.Report.CapabilityDrift
		}
	}
	return nil
}
