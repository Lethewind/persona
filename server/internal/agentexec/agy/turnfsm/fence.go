package turnfsm

import "time"

// EvidenceFence is the pure digest/sequence/time + invocation-window fence
// behind the Go NativeTurnVerified projection (server/internal/node/agyturn.go).
// It is a 1:1 extraction of the acceptance conjunction so the node adapter and
// the idempotency property test share one decision.
type EvidenceFence struct {
	// conversation is the conversation the row currently belongs to.
	conversation string
	// reportConversation is the conversation the hook report names.
	reportConversation string
	// inputDigest is the digest derived from the transcript turn.
	inputDigest string
	// reportDigest is the prompt digest carried by the native report.
	reportDigest string
	// inputSeq is the explicit-input ordinal of the turn evidence.
	inputSeq int
	// inputAt is when the input was observed.
	inputAt time.Time
	// reportAt is when the native report was emitted.
	reportAt time.Time
	// invocationSteps is the report's invocation step ceiling.
	invocationSteps int
	// lastSeq is the last transcript step ordinal.
	lastSeq int
}

// NewEvidenceFence builds the digest/sequence/time fence.
func NewEvidenceFence(conversation, reportConversation, inputDigest, reportDigest string, inputSeq, invocationSteps, lastSeq int, inputAt, reportAt time.Time) EvidenceFence {
	return EvidenceFence{
		conversation:       conversation,
		reportConversation: reportConversation,
		inputDigest:        inputDigest,
		reportDigest:       reportDigest,
		inputSeq:           inputSeq,
		inputAt:            inputAt,
		reportAt:           reportAt,
		invocationSteps:    invocationSteps,
		lastSeq:            lastSeq,
	}
}

// Accepts reports whether the report is current and aligned with the transcript
// evidence. Every condition is the production fence conjunction.
func (f EvidenceFence) Accepts() bool {
	if f.conversation != f.reportConversation {
		return false
	}
	if f.inputDigest == "" || f.reportDigest != f.inputDigest {
		return false
	}
	if f.inputSeq == 0 || f.inputAt.IsZero() || f.inputAt.After(f.reportAt) {
		return false
	}
	if f.invocationSteps < f.inputSeq || f.invocationSteps > f.lastSeq {
		return false
	}
	return true
}

// Native status/event constants mirror proto.StatusWorking/StatusDone and the
// agy hook event names; kept as plain strings here so the kernel needs no wire
// import. They are untyped constants, not a named primitive vocabulary.
const (
	NativeStatusWorking = "working"
	NativeStatusDone    = "done"

	NativeEventPreInvocation = "PreInvocation"
	NativeEventStop          = "Stop"
)

// NativeVerdictInput is the status-dependent verification computation that
// follows the fence acceptance in agyturn.go.
type NativeVerdictInput struct {
	fence EvidenceFence
	// status is NativeStatusWorking or NativeStatusDone.
	status string
	// event is the report event name.
	event string
	// reportSettled is the Stop report's fully-idle/settled flag.
	reportSettled bool
	finalSeq      int
	cancelledSeq  int
	replyAt       time.Time
}

// NewNativeVerdictInput builds the native verdict evidence.
func NewNativeVerdictInput(fence EvidenceFence, status, event string, reportSettled bool, finalSeq, cancelledSeq int, replyAt time.Time) NativeVerdictInput {
	return NativeVerdictInput{
		fence:         fence,
		status:        status,
		event:         event,
		reportSettled: reportSettled,
		finalSeq:      finalSeq,
		cancelledSeq:  cancelledSeq,
		replyAt:       replyAt,
	}
}

// NativeTurnVerified computes the stable NativeTurnVerified value for one
// report/evidence pair. The same input always yields the same answer (the
// idempotency property under test); a rejected fence yields false.
func NativeTurnVerified(in NativeVerdictInput) bool {
	if !in.fence.Accepts() {
		return false
	}
	switch in.status {
	case NativeStatusWorking:
		return in.event == NativeEventPreInvocation &&
			in.finalSeq <= in.fence.invocationSteps &&
			in.cancelledSeq <= in.fence.invocationSteps
	case NativeStatusDone:
		return in.event == NativeEventStop &&
			in.reportSettled &&
			in.finalSeq > in.fence.invocationSteps &&
			!in.replyAt.IsZero() &&
			!in.replyAt.After(in.fence.reportAt)
	default:
		return false
	}
}
