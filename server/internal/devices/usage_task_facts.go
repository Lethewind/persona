package devices

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/usageattrib"
	"github.com/nwverse/persona/server/internal/usageattribwire"
)

// taskReviewLite is the small slice of assistant.TaskReview the usage
// projection needs. devices must not import assistant (assistant imports
// devices), so the JSON is decoded here against the same field names.
type taskReviewLite struct {
	At            time.Time `json:"at"`
	Verdict       string    `json:"verdict"`
	Round         int       `json:"round"`
	ReworkKind    string    `json:"rework_kind"`
	QualityDefect bool      `json:"quality_defect"`
	// Reason/Note are the reviewer's own short why-text. They feed the safe
	// ≤160-rune event summary only; the raw text never leaves this package
	// without cleaning/truncation.
	Reason string `json:"reason"`
	Note   string `json:"note"`
}

// reviewSummaryFor picks the safe why-text for one ledger review: the explicit
// reason first, then the note. It returns "" when neither carries usable text.
func reviewSummaryFor(rv taskReviewLite) string {
	if s := safeEventSummary(rv.Reason); s != "" {
		return s
	}
	return safeEventSummary(rv.Note)
}

// handoffResolution is the per-hand-off first re-verification outcome.
type handoffResolution struct {
	At        time.Time
	Concluded bool
	FirstPass bool
	Ambiguous bool
}

// taskFactsBundle holds the durable task evidence the outcome rates are built
// from, loaded once per request.
type taskFactsBundle struct {
	todos        map[string]db.TodoRow
	supervision  map[string]db.TodoSupervisionRow
	events       []db.WorkEvent
	eventsByTodo map[string][]db.WorkEvent
}

func (d *Devices) loadTaskFacts(ctx context.Context, st usageTaskStore, from, to time.Time, candidateIDs []string) (taskFactsBundle, error) {
	b := taskFactsBundle{
		todos:        map[string]db.TodoRow{},
		supervision:  map[string]db.TodoSupervisionRow{},
		eventsByTodo: map[string][]db.WorkEvent{},
	}
	todos, err := st.ListTodos(ctx)
	if err != nil {
		return b, err
	}
	for _, t := range todos {
		b.todos[t.ID] = t
	}
	if len(candidateIDs) > 0 {
		sup, err := st.TodoSupervisionReviewsByIDs(ctx, candidateIDs)
		if err != nil {
			return b, err
		}
		for _, s := range sup {
			b.supervision[s.TodoID] = s
		}
	}
	// Events are read only over the request window (kind+at index backed).
	// Pre-window trigger reworks are anchored from the full supervision
	// review ledger (already loaded per task), not from a wider event scan.
	events, err := st.WorkEventsBetween(ctx, from, to, taskEventKinds)
	if err != nil {
		return b, err
	}
	b.events = events
	for _, e := range events {
		if tid := eventTodo(e); tid != "" {
			b.eventsByTodo[tid] = append(b.eventsByTodo[tid], e)
		}
	}
	return b, nil
}

// eventsForTodo returns the in-window work events tied to todoID using the
// pre-indexed map when present, avoiding O(tasks * events) linear scans.
func (b taskFactsBundle) eventsForTodo(todoID string) []db.WorkEvent {
	if b.eventsByTodo != nil {
		return b.eventsByTodo[todoID]
	}
	var out []db.WorkEvent
	for _, e := range b.events {
		if eventTodo(e) == todoID {
			out = append(out, e)
		}
	}
	return out
}

// loadFirstDispatches issues exactly one batched indexed aggregate query for
// the candidate tasks. Missing rows mean "no proven dispatch", never a
// fallback to created_at or an in-window second dispatch.
func (d *Devices) loadFirstDispatches(ctx context.Context, st usageTaskStore, ids []string) map[string]time.Time {
	if len(ids) == 0 {
		return map[string]time.Time{}
	}
	m, err := st.FirstActiveDispatches(ctx, ids)
	if err != nil || m == nil {
		return map[string]time.Time{}
	}
	return m
}

// reviewFacts derives acceptance/rework counts and the accepted-review time for
// one todo from its durable supervision review ledger only. The task_reviewed
// work event is the same review emitted as an event, so counting it too would
// double count; events are used solely for counters the ledger does not own
// (escalation, handoff, reopen). It is deliberately conservative: a verdict it
// does not recognise contributes nothing rather than guessing.
//
// When the ledger row is absent, firstPassed/qualityReworks/acceptanceCount are
// nil so callers can serialize missing evidence as JSON null. A present ledger
// with no matching verdict returns pointers to the measured zero.
//
// firstAcceptedAt is the earliest accepted review time. A rework verdict is a
// return, NOT a delivery and never a delivery timestamp.
func (b taskFactsBundle) reviewFacts(todoID string) (ledgerPresent bool, firstExists bool, firstPassed *bool, qualityReworks, acceptanceCount *int, state string, firstAcceptedAt time.Time) {
	s, ok := b.supervision[todoID]
	if !ok {
		// No supervision row at all: every review-derived field is unknown.
		return false, false, nil, nil, nil, "", time.Time{}
	}
	ledgerPresent = true
	state = s.State
	var reviews []taskReviewLite
	if len(s.Reviews) > 0 {
		_ = json.Unmarshal(s.Reviews, &reviews)
	}
	qr, ac := 0, 0
	var firstPass *bool
	for _, rv := range reviews {
		switch rv.Verdict {
		case "accepted":
			ac++
			if firstPass == nil {
				firstExists = true
				v := true
				firstPass = &v
			}
			if !rv.At.IsZero() && (firstAcceptedAt.IsZero() || rv.At.Before(firstAcceptedAt)) {
				firstAcceptedAt = rv.At
			}
		case "rework":
			// Only in-scope quality defects count as quality rework; new
			// requirements and low-ROI stalls are different buckets.
			if isQualityRework(rv) {
				qr++
			}
			if firstPass == nil {
				firstExists = true
				v := false
				firstPass = &v
			}
		}
	}
	// A present row with an empty/unrecognised review list gives measured zero
	// counters but no first-pass conclusion: firstPass stays nil (null).
	return ledgerPresent, firstExists, firstPass, &qr, &ac, state, firstAcceptedAt
}

// deliveryTime returns the durable first-delivery timestamp, or zero when the
// source does not prove a delivery. Persisted evidence is exactly:
//
//   - the earliest accepted supervision review (the acceptance write stamps
//     todos.done_at with the same moment and DoneBy=review);
//   - otherwise a DoneBy=review/auto completion (a review-ledger row missing or
//     unparseable still leaves the acceptance provenance on the todo);
//   - DoneBy=auto is the judge's delivered completion (AutoDoneTodo writes
//     lifecycle=delivered);
//   - DoneBy="" is an owner manual close, and cancelled/reported are not
//     deliveries: none may be read as a delivery time.
//
// A bare rework review is deliberately excluded. The agent's latest progress
// report is in-memory only and has no durable timestamp, so it is not a source.
func deliveryTime(t db.TodoRow, firstAcceptedAt time.Time) time.Time {
	if !firstAcceptedAt.IsZero() {
		return firstAcceptedAt
	}
	if t.DoneAt == nil {
		return time.Time{}
	}
	switch t.DoneBy {
	case db.DoneByReview, db.DoneByAuto:
		return *t.DoneAt
	default:
		return time.Time{}
	}
}

// isQualityRework classifies one rework verdict. QualityDefect is the
// authoritative marker; the rework kind is the fallback for older ledger rows
// that predate the boolean.
func isQualityRework(rv taskReviewLite) bool {
	if rv.QualityDefect {
		return true
	}
	switch rv.ReworkKind {
	case "substantive_new", "repeated_error":
		return true
	default:
		return false
	}
}

// handoffFacts is the per-task independent hand-off accounting.
type handoffFacts struct {
	// Total is the number of actually executed quality-model hand-offs
	// (rework_escalated events the writer emits only after a successful
	// continuation). Message-delivery handoff_taken events are unrelated and
	// carry no todo, so they never enter here.
	Total int
	// Concluded counts hand-offs with exactly one identifiable first
	// re-verification review inside the hand-off's exclusive interval.
	Concluded int
	// FirstPassed counts concluded hand-offs whose first re-verification
	// verdict was accepted (a rework first verdict is a failure even if a
	// later review accepts).
	FirstPassed int
	// Unresolved counts hand-offs with no identifiable first review before the
	// next hand-off / window end; they are known hand-offs but stay OUT of the
	// resolution denominator.
	Unresolved int
	// Ambiguous counts hand-offs whose pairing is not unique; also excluded.
	Ambiguous int
}

// handoffFactsFor matches each quality hand-off to its own first
// re-verification using task + round anchoring and the append-only review
// ledger order, bounded to the request evidence window [from,to).
//
// Trigger anchor: rework_escalated is emitted only after a successful
// continuation inside the review handling, so the triggering rework verdict is
// the last rework review at or before the event within the same review cycle
// (after the last accepted review / reopen). detail.round is the ladder failure
// count (which can be smaller than the ledger's per-rework Round because
// excluded kinds do not advance the ladder); it is used as a falsifiable
// bound: a positive ladder round cannot exceed the triggering ledger round. A
// missing/impossible round makes the trigger unverifiable -> ambiguous.
//
// First re-verification: the earliest ordered accepted/rework review strictly
// after the trigger and before the next escalation/reopen AND inside [from,to).
// Evidence outside the window is never borrowed. Opposite verdicts sharing the
// earliest timestamp are not uniquely ordered -> ambiguous. A review claimed by
// several hand-offs is ambiguous too. Nothing is guessed from nearest time.
func (b taskFactsBundle) handoffFactsFor(todoID string, from, to time.Time) handoffFacts {
	inWindow := func(t time.Time) bool {
		return !t.Before(from) && t.Before(to)
	}
	todoEvents := b.eventsForTodo(todoID)
	var hfs []db.WorkEvent
	for _, e := range todoEvents {
		if e.Kind == "rework_escalated" && !e.At.IsZero() && inWindow(e.At) {
			hfs = append(hfs, e)
		}
	}
	if len(hfs) == 0 {
		return handoffFacts{}
	}
	// The store returns rows ordered by (at,id); SliceStable preserves that
	// tie order for same-instant duplicate events (which stay ambiguous).
	sort.SliceStable(hfs, func(i, j int) bool { return hfs[i].At.Before(hfs[j].At) })

	s, ok := b.supervision[todoID]
	var reviews []taskReviewLite
	if ok && len(s.Reviews) > 0 {
		_ = json.Unmarshal(s.Reviews, &reviews)
	}
	type timedReview struct {
		at      time.Time
		verdict string
		round   int
	}
	allRs := make([]timedReview, 0, len(reviews))
	for _, rv := range reviews {
		if rv.At.IsZero() {
			continue
		}
		switch rv.Verdict {
		case "accepted", "rework":
			allRs = append(allRs, timedReview{rv.At, rv.Verdict, rv.Round})
		}
	}
	sort.SliceStable(allRs, func(i, j int) bool { return allRs[i].at.Before(allRs[j].at) })
	// Matching (first re-verification) uses only in-window evidence; the
	// trigger anchor may reference the immediately preceding in-cycle rework
	// even if it sits just before the window.
	rs := make([]timedReview, 0, len(allRs))
	for _, r := range allRs {
		if inWindow(r.at) {
			rs = append(rs, r)
		}
	}

	var reopens []time.Time
	for _, e := range todoEvents {
		if e.Kind == "todo_reopened" && !e.At.IsZero() && inWindow(e.At) {
			reopens = append(reopens, e.At)
		}
	}
	// TodoRow.ReopenedAt is the durable latest reopen; unlike the event scan it
	// survives outside the query window. It is a single value, so multiple
	// historical reopens cannot be fully reconstructed; when it conflicts with
	// the ledger cycle the trigger stays unproven/ambiguous rather than guessed.
	var durableReopen time.Time
	if t := b.todos[todoID].ReopenedAt; t != nil {
		durableReopen = *t
		if !durableReopen.IsZero() {
			reopens = append(reopens, durableReopen)
		}
	}
	sort.SliceStable(reopens, func(i, j int) bool { return reopens[i].Before(reopens[j]) })
	// cycleStart is the last accepted/reopen time at or before t. It MUST use
	// the full append-only ledger (allRs), because an accepted review before the
	// window closes the prior cycle even though it is absent from the windowed
	// rs slice. Reopen boundaries come from the durable ReopenedAt plus events.
	cycleStart := func(t time.Time) time.Time {
		var start time.Time
		for _, r := range allRs {
			if r.at.After(t) {
				break
			}
			if r.verdict == "accepted" {
				start = r.at
			}
		}
		for _, rt := range reopens {
			if !rt.After(t) && (start.IsZero() || rt.After(start)) {
				start = rt
			}
		}
		return start
	}
	nextBoundary := func(fromTime time.Time) time.Time {
		var right time.Time
		for _, h := range hfs {
			if h.At.After(fromTime) && (right.IsZero() || h.At.Before(right)) {
				right = h.At
			}
		}
		for _, rt := range reopens {
			if rt.After(fromTime) && (right.IsZero() || rt.Before(right)) {
				right = rt
			}
		}
		if !to.IsZero() && (right.IsZero() || to.Before(right)) {
			right = to // evidence window end is a hard bound
		}
		return right
	}

	out := handoffFacts{Total: len(hfs)}
	type match struct {
		reviewIdx int // -1 when unresolved/ambiguous
		ambiguous bool
	}
	matches := make([]match, len(hfs))
	claimed := map[int]int{}
	for i, h := range hfs {
		// Trigger review: last rework at/before the event within its cycle,
		// searched across the whole ledger (the trigger may precede the window).
		var trigger *timedReview
		cs := cycleStart(h.At)
		for j := range allRs {
			r := &allRs[j]
			if r.at.After(h.At) {
				break
			}
			if r.verdict != "rework" {
				continue
			}
			if !cs.IsZero() && r.at.Before(cs) {
				continue
			}
			trigger = r
		}
		ladderRound := detailInt(h.Detail, "round")
		if trigger == nil || ladderRound <= 0 || ladderRound > trigger.round {
			// No verifiable triggering rework, or an impossible round (ladder
			// count cannot exceed the ledger's per-rework round number). Round
			// is only a falsifiable bound, never a unique-match key: excluded
			// rework kinds and config history can make the two counts differ.
			matches[i] = match{reviewIdx: -1, ambiguous: true}
			continue
		}
		// Same-timestamp opposite verdicts at the trigger are causally
		// unordered even if the JSON array has an append order.
		for j := range allRs {
			r := &allRs[j]
			if r.at.Equal(trigger.at) && r.verdict != "rework" {
				matches[i] = match{reviewIdx: -1, ambiguous: true}
				break
			}
		}
		if matches[i].ambiguous {
			continue
		}

		right := nextBoundary(h.At)
		firstIdx := -1
		earliest := time.Time{}
		for j := range rs {
			r := &rs[j]
			if !r.at.After(h.At) {
				continue
			}
			if !right.IsZero() && !r.at.Before(right) {
				break
			}
			if firstIdx == -1 || r.at.Before(earliest) {
				firstIdx, earliest = j, r.at
			}
		}
		if firstIdx < 0 {
			matches[i] = match{reviewIdx: -1}
			continue
		}
		// Opposite verdicts at the same earliest timestamp are unordered.
		sameTime := 0
		verdicts := map[string]bool{}
		for j := range rs {
			r := &rs[j]
			if r.at.After(h.At) && r.at.Equal(earliest) && (!right.IsZero() && r.at.Before(right)) {
				sameTime++
				verdicts[r.verdict] = true
			}
		}
		if sameTime > 1 && len(verdicts) > 1 {
			matches[i] = match{reviewIdx: -1, ambiguous: true}
			continue
		}
		matches[i] = match{reviewIdx: firstIdx}
		claimed[firstIdx]++
	}
	for i := range hfs {
		m := matches[i]
		if m.ambiguous {
			out.Ambiguous++
			continue
		}
		if m.reviewIdx < 0 {
			out.Unresolved++
			continue
		}
		if claimed[m.reviewIdx] > 1 {
			out.Ambiguous++
			continue
		}
		out.Concluded++
		if rs[m.reviewIdx].verdict == "accepted" {
			out.FirstPassed++
		}
	}
	return out
}

// eventTodo extracts the todo id from a work event's detail.
func eventTodo(e db.WorkEvent) string {
	if v, ok := e.Detail["todo"].(string); ok {
		return v
	}
	return ""
}

// detailInt reads an integer detail field. Real Postgres JSON decodes numbers
// to float64; in-memory fakes and tests may store int.
func detailInt(d map[string]any, key string) int {
	switch v := d[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	}
	return 0
}

// reopenCount counts lifecycle reopen events for the task. Reopen is NOT a
// same-route retry (the detail records judge/done_by/after and the ladder's
// action=retry emits no event), so callers must not add it to the retry rate.
func (b taskFactsBundle) reopenCount(todoID string) int {
	n := 0
	for _, e := range b.eventsForTodo(todoID) {
		if e.Kind == "todo_reopened" {
			n++
		}
	}
	return n
}

// buildTaskFacts turns per-task aggregated attribution plus durable evidence
// into the core TaskFacts used for rates. The window [from,to) decides grouping:
// a task is "window delivered" only when its durable first-delivery time falls
// in the window. Window consumption is still aggregated independently.
//
// firstDispatch is the batch-loaded true earliest active model_routing time
// (window independent); ok=false means no durable dispatch proof, in which case
// dispatch time and cycle duration stay null rather than falling back to
// created_at or an in-window second dispatch.
func buildTaskFacts(todoID string, agg taskUsageAgg, b taskFactsBundle, from, to time.Time, firstDispatch time.Time, hasDispatch bool) usageattrib.TaskFacts {
	t := b.todos[todoID]
	_, firstExists, firstPassed, qr, acceptanceCount, _, firstAcceptedAt := b.reviewFacts(todoID)
	hf := b.handoffFactsFor(todoID, from, to)
	reopens := b.reopenCount(todoID)
	deliveredAt := deliveryTime(t, firstAcceptedAt)

	f := usageattrib.TaskFacts{
		TodoID: usageattribwire.TodoID(todoID), Title: t.Title,
		ParentTodoID: usageattribwire.TodoID(t.PartOf),
		Attempts:     agg.attempts, Requests: agg.requests,
		Tokens: agg.tokens, FamilyTokens: agg.familyTokens,
		FirstAcceptanceExists: firstExists, FirstPassed: firstPassed,
		AcceptanceCount: acceptanceCount,
		QualityReworks:  qr,
		// No durable same-route retry source: leave nil so the wire emits null
		// (unknown), never a fabricated 0. reopens are lifecycle events.
		Retries:            nil,
		UpgradeHandoffs:    hf.Total,
		UpgradeConcluded:   hf.Concluded,
		UpgradeFirstPassed: hf.FirstPassed,
	}
	_ = reopens
	if hasDispatch && !firstDispatch.IsZero() {
		f.DispatchedAt = firstDispatch.Unix()
	} else if !t.CreatedAt.IsZero() {
		// created_at is task creation, not dispatch; expose it only as the
		// best available task start but never use it as the duration start.
		f.DispatchedAt = t.CreatedAt.Unix()
	}
	if !deliveredAt.IsZero() {
		f.FirstDeliveredAt = deliveredAt.Unix()
		f.WindowDelivered = !deliveredAt.Before(from) && deliveredAt.Before(to)
	}
	if !firstAcceptedAt.IsZero() {
		f.AcceptedAt = firstAcceptedAt.Unix()
	}
	// Cycle duration needs a proven dispatch AND a durable delivery. Creation
	// time and auto/manual completion are not measured dispatch endpoints.
	if hasDispatch && !firstDispatch.IsZero() && !deliveredAt.IsZero() && !deliveredAt.Before(firstDispatch) {
		f.DurationSeconds = int64(deliveredAt.Sub(firstDispatch).Seconds())
	}
	return f
}

// taskUsageAgg is the per-task rollup of attributed results.
type taskUsageAgg struct {
	tokens       usageattrib.Tokens
	familyTokens usageattrib.Tokens
	requests     int
	attempts     int
	// models keyed by requested/served pair.
	models map[modelKey]*modelAgg
	// missing counters over attributed records.
	missing usageattrib.MissingFields
}

type modelKey struct {
	reportedModel   string
	requestedModel  string
	requestedEffort string
	servedModel     string
	servedEffort    string
	evidence        string
}

type modelAgg struct {
	key      modelKey
	requests int
	tokens   usageattrib.Tokens
}
