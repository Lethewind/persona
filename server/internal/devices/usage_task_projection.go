package devices

import (
	"context"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/usageattrib"
	"github.com/nwverse/persona/server/internal/wireids"
)

// taskProjection is the fully attributed and family-aggregated task view for
// one request. It is built BEFORE any task_id projection so a filtered parent
// still receives its descendants' tokens and matches the unfiltered row.
type taskProjection struct {
	records         []usageattrib.Record
	bindings        []usageattrib.Binding
	results         []usageattrib.Result
	recon           usageattrib.Reconciliation
	dedup           usageattrib.DedupStats
	factsBundle     taskFactsBundle
	aggs            map[string]*taskUsageAgg
	family          map[string]usageattrib.Tokens
	firstDispatches map[string]time.Time
	taskFacts       []usageattrib.TaskFacts
	taskWires       []devicewire.UsageTask
}

// buildTaskProjection loads the shared usage universe once, attributes every
// record, aggregates every task and computes the parent/child family totals.
// It deliberately does not apply q.TaskID: family walks need all descendants.
func (d *Devices) buildTaskProjection(ctx context.Context, q usageTaskQuery, from, to time.Time) (*taskProjection, error) {
	st, ok := d.opts.Store.(usageTaskStore)
	if !ok {
		return nil, nil
	}
	records, bindings, results, recon, dedup, err := d.loadAttribution(ctx, q, from, to)
	if err != nil {
		return nil, err
	}

	aggs := map[string]*taskUsageAgg{}
	for _, res := range results {
		if res.Reason != usageattrib.ReasonAttributed {
			continue
		}
		todoKey := string(res.TodoID)
		a := aggs[todoKey]
		if a == nil {
			a = &taskUsageAgg{models: map[modelKey]*modelAgg{}}
			aggs[todoKey] = a
		}
		r := res.Record
		a.tokens.Add(r.Tokens)
		a.requests += r.Tokens.Requests
		a.attempts++
		if r.ServedModel == "" {
			a.missing.ServedModel++
		}
		if r.ServedEffort == "" {
			a.missing.ServedEffort++
		}
		if r.RequestedModel == "" {
			a.missing.Classification++
		}
		a.missing.Cost += r.Tokens.Requests // no cost is stored for any row
		key := modelKey{
			reportedModel: r.Model, requestedModel: r.RequestedModel, requestedEffort: r.RequestedEffort,
			servedModel: r.ServedModel, servedEffort: r.ServedEffort, evidence: string(r.Evidence),
		}
		m := a.models[key]
		if m == nil {
			m = &modelAgg{key: key}
			a.models[key] = m
		}
		m.requests += r.Tokens.Requests
		m.tokens.Add(r.Tokens)
	}

	candidateIDs := make([]string, 0, len(aggs))
	for id := range aggs {
		candidateIDs = append(candidateIDs, id)
	}
	factsBundle, err := d.loadTaskFacts(ctx, st, from, to, candidateIDs)
	if err != nil {
		return nil, err
	}

	// Attempt ordinals present from bindings count distinct attempts per todo.
	attemptSet := map[string]map[int]bool{}
	for _, b := range bindings {
		if attemptSet[string(b.TodoID)] == nil {
			attemptSet[string(b.TodoID)] = map[int]bool{}
		}
		attemptSet[string(b.TodoID)][b.AttemptOrdinal] = true
	}

	// Parent/child tree from todos.part_of. Family tokens are the direct
	// attributed tokens plus every descendant's, computed once per root; the
	// per-task `tokens` stay direct-only so the reconciliation never double
	// counts a record.
	children := map[string][]string{}
	for id, t := range factsBundle.todos {
		if t.PartOf != "" {
			children[t.PartOf] = append(children[t.PartOf], id)
		}
	}
	family := map[string]usageattrib.Tokens{}
	var walkFamily func(id string) usageattrib.Tokens
	walkFamily = func(id string) usageattrib.Tokens {
		if v, ok := family[id]; ok {
			return v
		}
		var total usageattrib.Tokens
		if a := aggs[id]; a != nil {
			total = a.tokens
		}
		for _, child := range children[id] {
			total.Add(walkFamily(child))
		}
		family[id] = total
		return total
	}
	for id := range aggs {
		walkFamily(id)
	}
	// Fill every known todo's family too so detail views naming a child and
	// filtered parent rows are identical to the unfiltered projection.
	for id := range factsBundle.todos {
		walkFamily(id)
	}

	firstDispatches := d.loadFirstDispatches(ctx, st, candidateIDs)

	proj := &taskProjection{
		records: records, bindings: bindings, results: results,
		recon: recon, dedup: dedup, factsBundle: factsBundle,
		aggs: aggs, family: family, firstDispatches: firstDispatches,
	}
	for todoID, agg := range aggs {
		if n := len(attemptSet[todoID]); n > 0 {
			agg.attempts = n
		}
		fd, hasFD := firstDispatches[todoID]
		f := buildTaskFacts(todoID, *agg, factsBundle, from, to, fd, hasFD)
		f.FamilyTokens = family[todoID]
		proj.taskFacts = append(proj.taskFacts, f)
		tw := d.taskWireFromFacts(f, agg, factsBundle)
		for _, child := range children[todoID] {
			tw.ChildTodoIDs = append(tw.ChildTodoIDs, wireids.TodoID(child))
		}
		sort.Slice(tw.ChildTodoIDs, func(i, j int) bool { return tw.ChildTodoIDs[i] < tw.ChildTodoIDs[j] })
		proj.taskWires = append(proj.taskWires, tw)
	}
	return proj, nil
}

// filterTaskWires returns only the projected tasks matching task_id. It does
// not recompute family totals; those were computed over the full tree.
func filterTaskWires(wires []devicewire.UsageTask, taskID string) []devicewire.UsageTask {
	if taskID == "" {
		return wires
	}
	out := make([]devicewire.UsageTask, 0, 1)
	for _, tw := range wires {
		if string(tw.TodoID) == taskID {
			out = append(out, tw)
		}
	}
	return out
}

func filterTaskFacts(facts []usageattrib.TaskFacts, taskID string) []usageattrib.TaskFacts {
	if taskID == "" {
		return facts
	}
	out := make([]usageattrib.TaskFacts, 0, 1)
	for _, f := range facts {
		if string(f.TodoID) == taskID {
			out = append(out, f)
		}
	}
	return out
}
