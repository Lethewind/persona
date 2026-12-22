package devices

import (
	"context"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/usageattrib"
	"github.com/nwverse/persona/server/internal/wireids"
)

// taskWireFromFacts maps the core facts + per-task aggregate to the contract
// v1.1 task element. Fields without evidence stay nil/zero rather than guessed.
func (d *Devices) taskWireFromFacts(f usageattrib.TaskFacts, agg *taskUsageAgg, b taskFactsBundle) devicewire.UsageTask {
	// Window grouping (contract §3): delivered iff a durable first delivery
	// falls inside the request window. A task closed manually, returned for
	// rework, or delivered outside the window but consumed inside it stays
	// "open" in this window's partition; the lifecycle done_at alone is not a
	// delivery.
	status := "open"
	if f.WindowDelivered {
		status = "delivered"
	}
	tw := devicewire.UsageTask{
		TodoID:          f.TodoID,
		Title:           f.Title,
		TaskType:        "unknown", // classification arrives with the dispatch/plan slice
		Complexity:      "unknown",
		Nature:          "unknown", // drill marker is not yet a durable field here
		Status:          status,
		DurationSeconds: int64PtrOrNil(f.DurationSeconds),
		// Wait-excluded active time is not sourced yet; emit null rather than 0.
		ActiveDurationSec: nil,
		ChildTodoIDs:      []wireids.TodoID{},
		Attempts:          f.Attempts,
		Requests:          f.Requests,
		Tokens:            tokToWire(f.Tokens),
		FamilyTokens:      tokToWire(f.FamilyTokens),
		Models:            []devicewire.UsageTaskModel{},
		Outcome: devicewire.UsageTaskOutcome{
			FirstPass:          f.FirstPassed,
			QualityReworks:     f.QualityReworks,
			Retries:            f.Retries,
			Upgrades:           f.UpgradeHandoffs,
			Handoffs:           f.UpgradeHandoffs,
			UpgradeConcluded:   f.UpgradeConcluded,
			UpgradeFirstPassed: f.UpgradeFirstPassed,
			UpgradeUnresolved:  f.UpgradeHandoffs - f.UpgradeConcluded,
			AcceptanceState:    acceptanceState(f.FirstAcceptanceExists, f.FirstPassed),
			AcceptanceCount:    f.AcceptanceCount,
		},
		MissingFields: devicewire.UsageTaskMissingFields{
			ServedModel: agg.missing.ServedModel, ServedEffort: agg.missing.ServedEffort,
			Classification: agg.missing.Classification, Acceptance: agg.missing.Acceptance,
			ParentLink: agg.missing.ParentLink, Cache: agg.missing.Cache, Cost: agg.missing.Cost,
		},
	}
	// The durable todo row carries the knowledge-base project slug ("persona",
	// "" for none). It is the project identity the owner assigned; the richer
	// directory-derived usage project_key (git:/folder: forms) is a different
	// vocabulary and is not synthesized here, so ProjectKey stays empty and
	// ProjectName carries the real slug rather than "未知".
	if row, ok := b.todos[string(f.TodoID)]; ok && row.Project != "" {
		tw.ProjectName = row.Project
	}
	if f.FirstDeliveredAt > 0 {
		s := time.Unix(f.FirstDeliveredAt, 0).UTC().Format(time.RFC3339)
		tw.FirstDeliveredAt = &s
	}
	if f.DispatchedAt > 0 {
		tw.DispatchedAt = time.Unix(f.DispatchedAt, 0).UTC().Format(time.RFC3339)
	}
	if f.ParentTodoID != "" {
		p := f.ParentTodoID
		tw.ParentTodoID = &p
	}
	modelAggs := make([]*modelAgg, 0, len(agg.models))
	for _, m := range agg.models {
		modelAggs = append(modelAggs, m)
	}
	sort.Slice(modelAggs, func(i, j int) bool {
		if modelAggs[i].key.reportedModel != modelAggs[j].key.reportedModel {
			return modelAggs[i].key.reportedModel < modelAggs[j].key.reportedModel
		}
		if modelAggs[i].key.servedModel != modelAggs[j].key.servedModel {
			return modelAggs[i].key.servedModel < modelAggs[j].key.servedModel
		}
		return modelAggs[i].key.requestedModel < modelAggs[j].key.requestedModel
	})
	for _, m := range modelAggs {
		tw.Models = append(tw.Models, modelToWire(m))
	}
	return tw
}

func acceptanceState(exists bool, passed *bool) string {
	if !exists || passed == nil {
		// No verdict in the durable ledger: state is unknown/open, distinct
		// from a measured first rework.
		return "open"
	}
	if *passed {
		return "accepted"
	}
	return "rework"
}

func modelToWire(m *modelAgg) devicewire.UsageTaskModel {
	w := devicewire.UsageTaskModel{
		ReportedModel:   m.key.reportedModel,
		RequestedModel:  stringPtrOrNil(m.key.requestedModel),
		RequestedEffort: stringPtrOrNil(m.key.requestedEffort),
		Evidence:        m.key.evidence,
		Requests:        m.requests,
		Tokens:          tokToWire(m.tokens),
	}
	if m.key.servedModel != "" {
		s := m.key.servedModel
		w.ServedModel = &s
	}
	if m.key.servedEffort != "" {
		e := m.key.servedEffort
		w.ServedEffort = &e
	}
	return w
}

// buildTaskDetail returns the single-task drill-down. The current source has
// bucket-level rows only, so requests[] is populated from attributed buckets
// as safe evidence rows (request_id empty for aggregated facts); request-level
// rows arrive when the dispatch slice persists same-request evidence.
func (d *Devices) buildTaskDetail(ctx context.Context, todoID string, q usageTaskQuery, from, to time.Time) (devicewire.UsageTaskDetail, error) {
	out := devicewire.UsageTaskDetail{
		SchemaVersion: 1, TodoID: wireids.TodoID(todoID),
		CutoffAt: usageattrib.RFC3339(time.Now().UTC()),
		Attempts: []devicewire.UsageAttempt{}, Requests: []devicewire.UsageRequest{},
		Events: []devicewire.UsageTaskEvent{},
		Page:   devicewire.UsagePage{Limit: 200},
	}
	// Build the full projection (all tasks/family) so the detail task element's
	// family_tokens is identical to the unfiltered list row and a task_id
	// filtered parent row.
	proj, err := d.buildTaskProjection(ctx, q, from, to)
	if err != nil {
		return out, err
	}
	if proj == nil {
		return out, nil
	}
	if cutoff := latestRecordTime(proj.records); !cutoff.IsZero() {
		out.CutoffAt = usageattrib.RFC3339(cutoff)
	}
	agg := proj.aggs[todoID]
	factsBundle := proj.factsBundle
	if agg == nil {
		// A known todo with no attributed usage still renders its facts (empty
		// tokens) so the detail route stays a stable drill-down. Load its
		// supervision review row on demand since the list projection only
		// fetched supervision rows for attributed candidates.
		agg = &taskUsageAgg{models: map[modelKey]*modelAgg{}}
		if st, ok := d.opts.Store.(usageTaskStore); ok && todoID != "" {
			if _, loaded := factsBundle.supervision[todoID]; !loaded {
				if rows, err := st.TodoSupervisionReviewsByIDs(ctx, []string{todoID}); err == nil && len(rows) > 0 {
					supCopy := make(map[string]db.TodoSupervisionRow, len(factsBundle.supervision)+len(rows))
					for k, v := range factsBundle.supervision {
						supCopy[k] = v
					}
					for _, row := range rows {
						supCopy[row.TodoID] = row
					}
					factsBundle.supervision = supCopy
				}
			}
		}
	}
	for _, res := range proj.results {
		if res.Reason != usageattrib.ReasonAttributed || string(res.TodoID) != todoID {
			continue
		}
		out.Requests = append(out.Requests, bucketToRequest(res))
	}
	fd, hasFD := proj.firstDispatches[todoID]
	f := buildTaskFacts(todoID, *agg, factsBundle, from, to, fd, hasFD)
	f.FamilyTokens = proj.family[todoID]
	out.Task = d.taskWireFromFacts(f, agg, factsBundle)
	for _, tw := range proj.taskWires {
		if string(tw.TodoID) == todoID {
			out.Task.ChildTodoIDs = tw.ChildTodoIDs
			break
		}
	}
	out.Attempts = d.attemptsFromBindings(todoID, proj.bindings, proj.results)
	out.Events = eventsForTask(todoID, factsBundle)
	// Dispatch advice is a detail-only indexed read for this single todo;
	// memory-only stores and read failures yield an omitted/empty slice.
	if st, ok := d.opts.Store.(usageTaskStore); ok {
		out.Advice = d.loadDispatchAdvice(ctx, st, todoID)
	}
	return out, nil
}

func bucketToRequest(res usageattrib.Result) devicewire.UsageRequest {
	r := res.Record
	w := devicewire.UsageRequest{
		Source:          r.Source,
		StartedAt:       usageattrib.RFC3339(r.Start),
		Tokens:          tokToWire(r.Tokens),
		RequestedModel:  stringPtrOrNil(r.RequestedModel),
		RequestedEffort: stringPtrOrNil(r.RequestedEffort),
		Evidence:        string(r.Evidence),
		Attribution:     string(res.MatchLevel),
	}
	if r.RequestID != "" {
		w.RequestID = devicewire.UsageRequestID(r.RequestID)
	}
	if !r.End.IsZero() {
		w.EndedAt = usageattrib.RFC3339(r.End)
	}
	if r.ServedModel != "" {
		s := r.ServedModel
		w.ServedModel = &s
	}
	if r.ServedEffort != "" {
		e := r.ServedEffort
		w.ServedEffort = &e
	}
	// Minute buckets carry the cache partition counts; the request-level
	// cached_input_tokens synonym equals cache read under every reported
	// agent normalization (see docs/server/machines.md "What a reply counts").
	w.Cache = devicewire.UsageCacheEvidence{
		ReadTokens:        r.Tokens.CacheRead,
		WriteTokens:       r.Tokens.CacheWrite,
		CachedInputTokens: r.Tokens.CacheRead,
		DenominatorKnown:  true,
	}
	return w
}

// attemptModelTally accumulates one reported model's request/token weight
// inside a single attempt so the dominant reported model can be chosen.
type attemptModelTally struct {
	requests int
	tokens   int64
}

func (d *Devices) attemptsFromBindings(todoID string, bindings []usageattrib.Binding, results []usageattrib.Result) []devicewire.UsageAttempt {
	type acc struct {
		ordinal int
		start   time.Time
		end     time.Time
		machine wireids.MachineID
		tokens  usageattrib.Tokens
		models  map[string]*attemptModelTally
	}
	byOrd := map[int]*acc{}
	for _, b := range bindings {
		if string(b.TodoID) != todoID {
			continue
		}
		a := byOrd[b.AttemptOrdinal]
		if a == nil {
			a = &acc{ordinal: b.AttemptOrdinal, start: b.Start, end: b.End, machine: wireids.MachineID(b.MachineID)}
			byOrd[b.AttemptOrdinal] = a
		}
	}
	for _, res := range results {
		if res.Reason != usageattrib.ReasonAttributed || string(res.TodoID) != todoID {
			continue
		}
		a := byOrd[res.Attempt]
		if a == nil {
			continue
		}
		a.tokens.Add(res.Record.Tokens)
		// The bucket/shard model is the Agent-reported name. Tally it for a
		// dominant reported_model; this never feeds Served below.
		if m := res.Record.Model; m != "" {
			if a.models == nil {
				a.models = map[string]*attemptModelTally{}
			}
			t := a.models[m]
			if t == nil {
				t = &attemptModelTally{}
				a.models[m] = t
			}
			t.requests += res.Record.Tokens.Requests
			t.tokens += res.Record.Tokens.Total()
		}
	}
	ordinals := make([]int, 0, len(byOrd))
	for ord := range byOrd {
		ordinals = append(ordinals, ord)
	}
	sort.Ints(ordinals)
	out := make([]devicewire.UsageAttempt, 0, len(ordinals))
	for _, ord := range ordinals {
		a := byOrd[ord]
		machine := devicewire.UsageMachineRef{ID: a.machine}
		if m := d.machineByID(string(a.machine)); m != nil {
			if name := m.name(); name != "" && name != string(a.machine) {
				machine.Name = name
			}
		}
		out = append(out, devicewire.UsageAttempt{
			Ordinal: a.ordinal, Phase: "initial",
			StartedAt: usageattrib.RFC3339(a.start), EndedAt: usageattrib.RFC3339(a.end),
			Machine: machine, Requests: a.tokens.Requests, Tokens: tokToWire(a.tokens),
			ReportedModel: dominantReportedModel(a.models),
			// The current source carries no per-attempt requested/served
			// receipt; emit explicit nulls and evidence=none rather than empty
			// strings so clients can distinguish missing from an empty value.
			Requested: devicewire.UsageModelEffort{},
			Served:    devicewire.UsageServed{Evidence: string(usageattrib.EvidenceNone)},
		})
	}
	return out
}

// dominantReportedModel picks the attempt's main Agent-reported model: most
// counted requests first, then most tokens, then the lexicographically
// smallest name for deterministic output. An empty tally yields "".
func dominantReportedModel(models map[string]*attemptModelTally) string {
	var best string
	var bestReq int
	var bestTokens int64
	for name, t := range models {
		if best == "" || t.requests > bestReq ||
			(t.requests == bestReq && t.tokens > bestTokens) ||
			(t.requests == bestReq && t.tokens == bestTokens && name < best) {
			best, bestReq, bestTokens = name, t.requests, t.tokens
		}
	}
	return best
}

// stringPtrOrNil turns an empty evidence string into JSON null.
func stringPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// int64PtrOrNil turns a zero value (missing timestamp evidence) into JSON null.
func int64PtrOrNil(v int64) *int64 {
	if v <= 0 {
		return nil
	}
	return &v
}

// eventDetailAllowlist is the only event detail keys serialized to clients.
// Internal correlation keys (todo, done_by, judge, ...) and raw payloads are
// never exposed; the wire kind is the contract's stable vocabulary, not the
// storage event name.
var eventDetailAllowlist = map[string]bool{
	"verdict": true, "accepted": true, "reason": true, "reason_code": true,
	"tier": true, "round": true, "action": true, "rework_kind": true,
	"from_model": true, "from_effort": true, "to_model": true, "to_effort": true,
	"failure_id": true, "trigger_id": true,
}

// eventSummarySkew bounds how far the ledger review timestamp may sit from the
// emitted work event while still being treated as the same review. The ledger
// is appended first and the event is emitted synchronously right after, so the
// real gap is milliseconds; the bound only absorbs scheduling/clock skew and
// excludes a review from an earlier cycle.
const eventSummarySkew = 10 * time.Minute

func eventsForTask(todoID string, b taskFactsBundle) []devicewire.UsageTaskEvent {
	out := []devicewire.UsageTaskEvent{}
	reviews := b.reviewSummariesFor(todoID)
	for _, e := range b.eventsForTodo(todoID) {
		kind, ok := wireEventKind(e.Kind, e.Detail)
		if !ok {
			continue
		}
		detail := map[string]any{}
		for k, v := range e.Detail {
			if eventDetailAllowlist[k] {
				detail[k] = v
			}
		}
		// The reviewer's own why-text lives in the durable review ledger, not in
		// the work event payload. Attach a cleaned, bounded summary only when a
		// unique matching review is provable; never duplicate the ledger as a
		// second event row and never invent a summary.
		if summary := eventSummaryFor(kind, e, reviews); summary != "" {
			detail["summary"] = summary
		}
		if len(detail) == 0 {
			detail = nil
		}
		out = append(out, devicewire.UsageTaskEvent{
			At: usageattrib.RFC3339(e.At), Kind: kind, Detail: detail,
		})
	}
	return out
}

// wireEventKind maps storage work-event kinds to the contract's stable event
// vocabulary (usage-contract.md §4). Unknown/internal kinds are omitted rather
// than leaked under an unsupported name.
func wireEventKind(kind string, detail map[string]any) (string, bool) {
	switch kind {
	case "todo_reopened":
		return "retry", true
	case "rework_escalated":
		return "upgrade", true
	case "handoff_taken", "handoff_dropped":
		return "handoff", true
	case "task_reviewed":
		switch v, _ := detail["verdict"].(string); v {
		case "accepted":
			return "acceptance", true
		case "rework":
			return "quality_rework", true
		default:
			// Other review verdicts (parked / needs_user / cancelled / ...) are
			// owner/supervisor decisions, not quality reworks. The contract's
			// stable vocabulary has "decision" for exactly these.
			return "decision", true
		}
	default:
		return "", false
	}
}

// buildCoverageGaps reports evidence gaps. With the current stored source the
// concrete known gap is served-model/effort: machine_usage rows carry only the
// agent-reported model, never same-request served evidence. We report the
// field missing rates over the window's attributed universe and an explicit
// native-AGY unknown gap only when AGY rows exist without correlation.
func (d *Devices) buildCoverageGaps(ctx context.Context, q usageTaskQuery, from, to time.Time, loc *time.Location) (devicewire.UsageCoverageGaps, error) {
	out := devicewire.UsageCoverageGaps{
		SchemaVersion:     1,
		Window:            taskWindow(q.Days, loc, from, to),
		CutoffAt:          usageattrib.RFC3339(time.Now().UTC()),
		Gaps:              []devicewire.UsageCoverageGap{},
		FieldMissingRates: []devicewire.UsageMissingRate{},
	}
	if _, ok := d.opts.Store.(usageTaskStore); !ok {
		return out, nil
	}
	records, _, err := d.loadDeduplicatedRecords(ctx, q, from, to)
	if err != nil {
		return out, err
	}
	expected := map[string]int{
		"served_model": 0, "served_effort": 0, "classification": 0,
		"acceptance": 0, "parent_link": 0, "cache": 0, "cost": 0,
	}
	var missing usageattrib.MissingFields
	agyUnknown := false
	for _, r := range records {
		expected["served_model"]++
		expected["served_effort"]++
		expected["cost"]++
		// Every normalized usage row carries the four token partitions; a zero
		// cache read is a real zero, not a missing cache field.
		expected["cache"]++
		if r.ServedModel == "" {
			missing.ServedModel++
		}
		if r.ServedEffort == "" {
			missing.ServedEffort++
		}
		if r.RequestedModel == "" {
			expected["classification"]++
			missing.Classification++
		}
		missing.Cost++ // no cost evidence is stored today
		if r.Agent == "agy" {
			agyUnknown = true
		}
	}
	rates := usageattrib.MissingRates(expected, missing)
	for _, r := range rates {
		out.FieldMissingRates = append(out.FieldMissingRates, devicewire.UsageMissingRate{
			Field: r.Field, Expected: r.Expected, Missing: r.Missing, Rate: r.Rate,
		})
	}
	if agyUnknown {
		out.Gaps = append(out.Gaps, devicewire.UsageCoverageGap{
			Source: "native_agy", Kind: "served_model_missing",
			Status: "known_missing", EstimateBasis: "stored_agy_step_rows_without_correlation",
		})
	}
	return out, nil
}
