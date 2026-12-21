package turnfsm

import "encoding/json"

// Round is a monotonic admitted-input generation (the TLA `round`). Zero means
// no turn has been admitted yet. It is a distinct value object (never a bare
// uint64 alias) so a generation cannot be mixed with ordinary step counts.
type Round struct{ n uint64 }

// RoundOf builds a generation from its numeric value.
func RoundOf(n uint64) Round { return Round{n: n} }

// N returns the numeric generation.
func (r Round) N() uint64 { return r.n }

// Int returns the generation as a plain int for diagnostics and snapshots.
func (r Round) Int() int { return int(r.n) }

// MarshalJSON emits the generation as a bare JSON number so the JSONL trace
// keeps the checker's numeric field shape.
func (r Round) MarshalJSON() ([]byte, error) { return json.Marshal(r.n) }

// Marker is the generation latch a background/foreground settle leaves behind.
// It is the Go projection of the TypeScript `bgSettledIndex` paired with the
// inputCount generation that owns it. The zero Marker is "no latch" (TLA NoM).
type Marker struct {
	// step is the transcript step index the settle selected.
	step int
	// gen is the round the settle belonged to.
	gen Round
}

// NewMarker builds a settle latch.
func NewMarker(step int, gen Round) Marker { return Marker{step: step, gen: gen} }

// Step is the selected transcript step index.
func (m Marker) Step() int { return m.step }

// Gen is the owning generation.
func (m Marker) Gen() Round { return m.gen }

// Active reports whether a settle latch is present.
func (m Marker) Active() bool { return m.gen.n != 0 }

// RejectReason is the closed set of typed fence decisions. It doubles as the
// stable reason string emitted in traces and by the node refusal mapping.
type RejectReason struct{ v string }

// String returns the stable reason code.
func (r RejectReason) String() string { return r.v }

const (
	// ReasonNone is the zero reason (decision accepted).
	reasonNoneValue = ""
	// ReasonStaleGeneration rejects a completion/apply from an older round.
	reasonStaleGenerationValue = "stale_generation"
	// ReasonFutureGeneration rejects a completion/apply from a later round
	// than the kernel has admitted (M2 / I5).
	reasonFutureGenerationValue = "future_generation"
	// ReasonDuplicate is an idempotent replay of an already applied round.
	reasonDuplicateValue = "duplicate_apply"
)

var (
	// ReasonNone is the zero reason (decision accepted).
	ReasonNone = RejectReason{v: reasonNoneValue}
	// ReasonStaleGeneration rejects a completion/apply from an older round.
	ReasonStaleGeneration = RejectReason{v: reasonStaleGenerationValue}
	// ReasonFutureGeneration rejects a completion/apply from a later round
	// than the kernel has admitted (M2 / I5).
	ReasonFutureGeneration = RejectReason{v: reasonFutureGenerationValue}
	// ReasonDuplicate is an idempotent replay of an already applied round.
	ReasonDuplicate = RejectReason{v: reasonDuplicateValue}
)

// ApplyResult is the strongly typed outcome of applying a completion generation.
type ApplyResult struct {
	// accepted is true when the apply moved state (or was an idempotent replay).
	accepted bool
	// duplicate is true when the same round was already applied.
	duplicate bool
	// reason is ReasonNone on success, otherwise the rejection family.
	reason RejectReason
	// applied is the generation now recorded as applied.
	applied Round
}

// Accepted reports whether the apply moved state or was an idempotent replay.
func (r ApplyResult) Accepted() bool { return r.accepted }

// Duplicate reports whether the same round was already applied.
func (r ApplyResult) Duplicate() bool { return r.duplicate }

// Reason is the rejection family (ReasonNone on success).
func (r ApplyResult) Reason() RejectReason { return r.reason }

// Applied is the generation now recorded as applied.
func (r ApplyResult) Applied() Round { return r.applied }

// Completion is the durable `.persona-turn-completion` record projection
// (TLA disk.comp). Its generation must never be ahead of the admitted round.
type Completion struct {
	step int
	gen  Round
}

// NewCompletion builds a durable completion projection.
func NewCompletion(step int, gen Round) Completion { return Completion{step: step, gen: gen} }

// Step is the completed transcript step.
func (c Completion) Step() int { return c.step }

// Gen is the completion generation.
func (c Completion) Gen() Round { return c.gen }

// TurnGeneration is the monotonic generation fence (I2/I3/I5).
//
// The critical invariant is that advancing the round (AdmitFresh/Steer) and
// invalidating the previous settle Marker happen in ONE method call: there is
// no observable intermediate state in which the round moved but the old marker
// survived. That atomic transition is the #35511 fix; a marker left behind is
// exactly the stale `bgSettledIndex` that blocks the next settle.
type TurnGeneration struct {
	current    Round
	marker     Marker
	completion Completion
	// floor remembers the previous marker step so the stale reply is not
	// reselected as the new cycle's cursor floor (lastBgReplyIndex).
	floor   int
	applied Round
}

// NewTurnGeneration starts at generation zero with no marker.
func NewTurnGeneration() *TurnGeneration { return &TurnGeneration{} }

// RestoreGeneration rebuilds the fence after a crash/reconcile. It is the
// recovery counterpart of Snapshot.
func RestoreGeneration(current, applied Round, marker Marker, completion Completion) *TurnGeneration {
	return &TurnGeneration{
		current: current, applied: applied, marker: marker, completion: completion,
		floor: marker.step,
	}
}

// Current is the admitted generation.
func (g *TurnGeneration) Current() Round { return g.current }

// Marker is the current settle latch.
func (g *TurnGeneration) Marker() Marker { return g.marker }

// Completion is the last durable completion record.
func (g *TurnGeneration) Completion() Completion { return g.completion }

// Floor is the remembered old settle cursor.
func (g *TurnGeneration) Floor() int { return g.floor }

// Applied is the last generation the Go side applied exactly once.
func (g *TurnGeneration) Applied() Round { return g.applied }

// AdmitFresh admits the first/fresh head: it advances the round and clears any
// latch in the same transition (TLA AdmitFresh).
func (g *TurnGeneration) AdmitFresh() Round {
	g.current = Round{n: g.current.n + 1}
	g.marker = Marker{}
	return g.current
}

// Steer atomically advances to the next generation and invalidates the previous
// settle latch (TLA Steer under FIXED=TRUE / the production steerSent reset).
// The old marker step is retained as the cursor floor.
func (g *TurnGeneration) Steer() Round {
	if g.marker.Active() {
		g.floor = g.marker.step
	}
	g.current = Round{n: g.current.n + 1}
	g.marker = Marker{}
	return g.current
}

// Settle records a completion for the CURRENT round. backgroundHeld mirrors the
// TLA `bg = "run"` branch: a background-held settle leaves a marker; a purely
// foreground settle clears it. The durable completion generation is always the
// current round; writing anything else is the M2 future-generation defect.
func (g *TurnGeneration) Settle(step int, backgroundHeld bool) Marker {
	g.completion = Completion{step: step, gen: g.current}
	if backgroundHeld {
		g.marker = Marker{step: step, gen: g.current}
	} else {
		g.marker = Marker{}
	}
	return g.marker
}

// ApplyRecorded applies the durable completion this kernel last wrote.
func (g *TurnGeneration) ApplyRecorded() ApplyResult {
	return g.Apply(g.completion.gen)
}

// Apply completes a generation on the Go side exactly once (TLA GoApply).
//
// A generation older than current is stale and rejected; a generation newer
// than current is future and rejected (I5). Re-applying the current generation
// is an accepted idempotent duplicate and never moves state twice.
func (g *TurnGeneration) Apply(gen Round) ApplyResult {
	switch {
	case gen.n == 0:
		return ApplyResult{accepted: false, reason: ReasonStaleGeneration, applied: g.applied}
	case gen.n > g.current.n:
		return ApplyResult{accepted: false, reason: ReasonFutureGeneration, applied: g.applied}
	case gen.n < g.current.n:
		return ApplyResult{accepted: false, reason: ReasonStaleGeneration, applied: g.applied}
	case g.applied.n == gen.n:
		return ApplyResult{accepted: true, duplicate: true, reason: ReasonDuplicate, applied: g.applied}
	default:
		g.applied = gen
		return ApplyResult{accepted: true, applied: g.applied}
	}
}

// FenceSafe reports the I3/I5 marker invariant for the current state: a present
// marker must belong to the current generation (never a stale or future one).
func (g *TurnGeneration) FenceSafe() bool {
	return !g.marker.Active() || g.marker.gen.n == g.current.n
}
