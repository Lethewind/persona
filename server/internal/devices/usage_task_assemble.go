package devices

import (
	"context"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/usageattrib"
	"github.com/nwverse/persona/server/internal/wireids"
)

// buildTaskOutcomes assembles the list answer from the shared usage universe.
// The reconciliation is computed over every deduplicated record before task
// grouping, so the same cut-off counts back to the usage-page total. The
// task_id filter is applied only AFTER full attribution and family rollup, so
// a filtered parent carries the same family_tokens as the unfiltered row and
// the detail route.
func (d *Devices) buildTaskOutcomes(ctx context.Context, q usageTaskQuery, from, to time.Time, loc *time.Location) (devicewire.UsageTaskOutcomes, error) {
	out := devicewire.UsageTaskOutcomes{
		SchemaVersion: 1,
		Window:        taskWindow(q.Days, loc, from, to),
		CutoffAt:      usageattrib.RFC3339(time.Now().UTC()),
		GeneratedAt:   usageattrib.RFC3339(time.Now().UTC()),
		Filters: devicewire.UsageTaskFilters{
			MachineID: wireids.MachineID(firstOrEmpty(q.Machines)), Model: firstOrEmpty(q.Models),
			Agent: firstOrEmpty(q.Agents), ProjectKey: q.ProjectKey,
		},
		Rates: devicewire.UsageTaskRates{WaitReliability: nil},
		Tasks: []devicewire.UsageTask{}, OpenTasks: []devicewire.UsageTask{},
	}
	proj, err := d.buildTaskProjection(ctx, q, from, to)
	if err != nil {
		return out, err
	}
	if proj == nil {
		// Memory-only manager: the task projection needs durable bindings;
		// return an empty but well-formed answer rather than inventing data.
		out.Reconciliation = emptyReconciliation()
		return out, nil
	}
	if cutoff := latestRecordTime(proj.records); !cutoff.IsZero() {
		out.CutoffAt = usageattrib.RFC3339(cutoff)
	}
	out.Reconciliation = wireReconciliation(proj.recon, proj.records, proj.dedup)

	// Rates describe the projected task set. With task_id set this is the one
	// task's layered rates; reconciliation above still covers the full universe.
	out.Rates = wireRates(usageattrib.SummarizeRates(filterTaskFacts(proj.taskFacts, q.TaskID)))
	projected := filterTaskWires(proj.taskWires, q.TaskID)
	out.Totals = wireTotals(projected)

	// Split delivered vs open by review/delivery evidence; tasks with no
	// attributed record but an open binding are not invented here.
	// Default order is net-new consumption (input + cache write + output,
	// excluding cache read, which is reused rather than newly billed); ties
	// fall back to the four-dimension total then TodoID for determinism.
	sort.Slice(projected, func(i, j int) bool {
		a, b := projected[i], projected[j]
		if na, nb := devicewireNetNewTokens(a.Tokens), devicewireNetNewTokens(b.Tokens); na != nb {
			return na > nb
		}
		if ta, tb := devicewireTokensTotal(a.Tokens), devicewireTokensTotal(b.Tokens); ta != tb {
			return ta > tb
		}
		return a.TodoID < b.TodoID
	})
	for _, tw := range projected {
		if tw.Status == "open" {
			out.OpenTasks = append(out.OpenTasks, tw)
		} else {
			out.Tasks = append(out.Tasks, tw)
		}
	}
	out.Totals.Tasks = len(out.Tasks) + len(out.OpenTasks)
	out.Totals.Delivered = len(out.Tasks)
	out.Totals.Open = len(out.OpenTasks)
	return out, nil
}

func taskWindow(days int, loc *time.Location, from, to time.Time) devicewire.UsageTaskWindow {
	zone := "UTC"
	if loc != nil {
		zone = loc.String()
	}
	return devicewire.UsageTaskWindow{Days: days, Zone: zone, From: usageattrib.RFC3339(from), To: usageattrib.RFC3339(to)}
}

func firstOrEmpty(in []string) string {
	if len(in) == 0 {
		return ""
	}
	return in[0]
}

func emptyReconciliation() devicewire.UsageTaskReconciliation {
	return devicewire.UsageTaskReconciliation{
		Reconciled:          true,
		ByTokenType:         []devicewire.UsageTokenPartition{},
		UnattributedReasons: []devicewire.UsageReasonPartition{},
	}
}

func wireReconciliation(r usageattrib.Reconciliation, records []usageattrib.Record, dedup usageattrib.DedupStats) devicewire.UsageTaskReconciliation {
	out := devicewire.UsageTaskReconciliation{
		Reconciled:          r.Reconciled,
		ByTokenType:         make([]devicewire.UsageTokenPartition, 0, len(r.ByType)),
		UnattributedReasons: make([]devicewire.UsageReasonPartition, 0, len(r.Reasons)),
		DuplicatesRemoved:   dedup.Removed,
	}
	for _, p := range r.ByType {
		out.ByTokenType = append(out.ByTokenType, devicewire.UsageTokenPartition{
			TokenType: p.TokenType, SourceTotal: p.SourceTotal, Attributed: p.Attributed,
			Unattributed: p.Unattributed, Diff: p.Diff,
		})
	}
	for _, p := range r.Reasons {
		out.UnattributedReasons = append(out.UnattributedReasons, devicewire.UsageReasonPartition{
			Reason: string(p.Reason), Requests: p.Requests, Tokens: tokToWire(p.Tokens),
		})
	}
	return out
}

func wireRates(r usageattrib.OutcomeRates) devicewire.UsageTaskRates {
	return devicewire.UsageTaskRates{
		FirstPassRate:         wireRate(r.FirstPassRate),
		ReworkRate:            wireRate(r.ReworkRate),
		UpgradeResolutionRate: wireRate(r.UpgradeResolutionRate),
		RouteFulfillmentRate:  wireRate(r.RouteFulfillmentRate),
		CacheHitRate:          wireRate(r.CacheHitRate),
		DurationP50Seconds:    r.DurationP50,
		DurationP95Seconds:    r.DurationP95,
		DurationSampleCount:   r.DurationCount,
		RouteUnknownRequests:  r.RouteUnknownRequests,
		WaitReliability:       nil,
	}
}

func wireRate(r usageattrib.Rate) devicewire.UsageRate {
	return devicewire.UsageRate{Value: r.Value, Numerator: r.Numerator, Denominator: r.Denominator}
}

func wireTotals(tasks []devicewire.UsageTask) devicewire.UsageTaskOutcomeTotals {
	var at devicewire.UsageTokens
	delivered, open := 0, 0
	for _, t := range tasks {
		at.Input += t.Tokens.Input
		at.CacheWrite += t.Tokens.CacheWrite
		at.CacheRead += t.Tokens.CacheRead
		at.Output += t.Tokens.Output
		at.Requests += t.Tokens.Requests
		if t.Status == "open" {
			open++
		} else {
			delivered++
		}
	}
	return devicewire.UsageTaskOutcomeTotals{
		Tasks: len(tasks), Delivered: delivered, Open: open, AttributedTokens: at,
	}
}

func devicewireTokensTotal(t devicewire.UsageTokens) int64 {
	return t.Input + t.CacheWrite + t.CacheRead + t.Output
}

// devicewireNetNewTokens is the net-new consumption the list default sort uses:
// input + cache write + output. Cache read is excluded because it is a reused
// prefix, not newly generated consumption.
func devicewireNetNewTokens(t devicewire.UsageTokens) int64 {
	return t.Input + t.CacheWrite + t.Output
}
