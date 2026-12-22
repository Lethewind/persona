package reworkescalation

import "context"

// SignalInput is the hub's trusted view of one supervision stall signal. It is the
// narrow seam between the root detector (supervise no_progress/stalled) and this
// line's Evaluate. The hub fills it from its own detectors and ledger; this package
// never reads sessions, transcripts or the clock. Fields stay unexported and the
// value is built with NewSignalInput so no exported record is added.
type SignalInput struct {
	todoID       string
	signalKind   string // "no_progress" or "stalled" (the detector vocabulary)
	stretchKey   string // stable stretch key (trigger identity)
	failureID    string // stable root-cause failure id when known
	confirmed    bool   // confirmed across windows with healthy observation
	qualityCount *int
	consumed     []string
	evidence     []string
}

// NewSignalInput starts a detector-to-evaluation mapping.
func NewSignalInput() SignalInput { return SignalInput{} }

// WithTodo sets the task id.
func (s SignalInput) WithTodo(id string) SignalInput { s.todoID = id; return s }

// WithKind sets the detector kind: no_progress (spinning) or stalled (silent).
func (s SignalInput) WithKind(kind string) SignalInput { s.signalKind = kind; return s }

// WithStretchKey sets the stable stretch key used as trigger_id.
func (s SignalInput) WithStretchKey(key string) SignalInput { s.stretchKey = key; return s }

// WithFailure sets the cross-signal failure id.
func (s SignalInput) WithFailure(id string) SignalInput { s.failureID = id; return s }

// WithConfirmed reports whether the stall is confirmed.
func (s SignalInput) WithConfirmed(v bool) SignalInput { s.confirmed = v; return s }

// WithQualityCount attaches the authoritative de-duplicated quality count.
func (s SignalInput) WithQualityCount(n int) SignalInput {
	c := n
	s.qualityCount = &c
	return s
}

// WithConsumedFailures lists consumed failure ids.
func (s SignalInput) WithConsumedFailures(ids ...string) SignalInput {
	s.consumed = append(slicesClone(s.consumed), ids...)
	return s
}

// WithEvidence attaches evidence references.
func (s SignalInput) WithEvidence(refs ...string) SignalInput {
	s.evidence = append(slicesClone(s.evidence), refs...)
	return s
}

// ToObservation maps a detector signal into the execution-phase Observation. Both
// detector kinds map to contract signal "stalled"; the hub keeps the original kind in
// evidence so no_progress (spinning) and silent stalled remain distinguishable.
// A quality count present takes precedence: when the same root cause was reclassified
// from stall to quality, the observation becomes signal=quality and the single
// de-duplicated count is the only escalation authority.
func (s SignalInput) ToObservation() Observation {
	o := NewObservation().
		WithTodo(s.todoID).
		WithTrigger(s.stretchKey).
		WithFailure(s.failureID).
		WithStallConfirmed(s.confirmed).
		WithEvidence(append([]string{"detector:" + s.signalKind}, s.evidence...)...).
		WithConsumedFailures(s.consumed...)
	if s.qualityCount != nil {
		o = o.WithSignal(SignalQuality).WithQualityFailures(*s.qualityCount)
		return o
	}
	return o.WithSignal(SignalStalled)
}

// EvaluateSignal is the one-call seam for the hub's supervision path: map the
// detector signal and evaluate. During the observation trial a confirmed stall only
// returns a keep proposal carrying reason stall_observation_trial; it never switches
// a model. Quality signals still return the contract's retry/handoff proposal for
// shadow comparison; the hub owns execution.
func EvaluateSignal(in SignalInput) Evaluation {
	return Evaluate(context.Background(), in.ToObservation())
}
