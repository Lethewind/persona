package turnfsm

// SendNowAction is the forced Send-Now decision (I4/#32423). It is a closed
// value object rather than a bare string so the action vocabulary stays typed.
type SendNowAction struct{ v string }

// String returns the stable action code.
func (a SendNowAction) String() string { return a.v }

var (
	// SendNowNoHead means there is no sendable head (caller reports no_head).
	SendNowNoHead = SendNowAction{v: "no_head"}
	// SendNowWake is the eligible in-turn steer: wake the native prompt.
	SendNowWake = SendNowAction{v: "wake"}
	// SendNowCancelAndAdmit cancels the held wait and lets the preserved FIFO
	// queue release its head as a fresh turn (the #32423 escape).
	SendNowCancelAndAdmit = SendNowAction{v: "cancel_and_admit"}
	// SendNowFallthroughCancel cancels a turn that is still inside runTurn; the
	// existing cancel path releases the queue pump.
	SendNowFallthroughCancel = SendNowAction{v: "fallthrough_cancel"}
	// SendNowRejectBusy is reserved for a conflict that cannot be safely
	// cancelled (no cancel capability / a hard terminal conflict).
	SendNowRejectBusy = SendNowAction{v: "reject_busy"}
)

// SendNowInput is the normalized runner state the runtime executor evaluates.
// The closure-heavy handoffEligible predicate is computed by the executor and
// passed as a boolean, exactly as the pure queue-drive context does.
type SendNowInput struct {
	hasHead         bool
	waiting         bool
	finishPending   bool
	released        bool
	nativeOpen      bool
	handoffEligible bool
	// cancelAvailable is false only when the held request cannot be cancelled
	// safely; that is the sole case allowed to keep a busy rejection.
	cancelAvailable bool
}

// NewSendNowInput builds the normalized send-now evidence.
func NewSendNowInput(hasHead, waiting, finishPending, released, nativeOpen, handoffEligible, cancelAvailable bool) SendNowInput {
	return SendNowInput{
		hasHead:         hasHead,
		waiting:         waiting,
		finishPending:   finishPending,
		released:        released,
		nativeOpen:      nativeOpen,
		handoffEligible: handoffEligible,
		cancelAvailable: cancelAvailable,
	}
}

// SendNowDecision is the typed result.
type SendNowDecision struct {
	action SendNowAction
	reason string
}

// Action is the chosen send-now action.
func (d SendNowDecision) Action() SendNowAction { return d.action }

// Reason is the stable decision reason code.
func (d SendNowDecision) Reason() string { return d.reason }

// DecideSendNow encodes the sendNow branch matrix of
// integrations/antigravity/lib/runtime.js (the waiting/released gate at the
// sendNow tail). The #32423 correction: an open native prompt whose head is not
// handoff-eligible is NOT a permanent busy rejection when cancellation is
// available; it cancels the wait and the FIFO pump admits the preserved head.
func DecideSendNow(in SendNowInput) SendNowDecision {
	if !in.hasHead {
		return SendNowDecision{action: SendNowNoHead, reason: "no_sendable_head"}
	}
	// Mirror `runner.waiting && (!finishPending || released(runner.turn))`.
	if in.waiting && (!in.finishPending || in.released) {
		if in.nativeOpen && !in.handoffEligible {
			if !in.cancelAvailable {
				return SendNowDecision{action: SendNowRejectBusy, reason: "cancel_unavailable"}
			}
			return SendNowDecision{action: SendNowCancelAndAdmit, reason: "not_handoff_eligible_cancel_wait"}
		}
		return SendNowDecision{action: SendNowWake, reason: "handoff_eligible_steer"}
	}
	// Outside the waiting gate the runtime already cancels the active turn and
	// the queue pump advances (runtime.js sendNow tail).
	return SendNowDecision{action: SendNowFallthroughCancel, reason: "cancel_active_turn"}
}

// StopStatus is the closed session status vocabulary the StopGate understands.
// The node adapter maps proto.Status* into these values so the kernel does not
// import the wire package.
type StopStatus struct{ v string }

// String returns the stable status code.
func (s StopStatus) String() string { return s.v }

var (
	StopStatusWorking = StopStatus{v: "working"}
	StopStatusBlocked = StopStatus{v: "blocked"}
	StopStatusDone    = StopStatus{v: "done"}
	StopStatusIdle    = StopStatus{v: "idle"}
	StopStatusOther   = StopStatus{v: "other"}
)

// StopReason is the typed StopGate outcome.
type StopReason struct{ v string }

// String returns the stable reason code.
func (r StopReason) String() string { return r.v }

var (
	StopAllow        = StopReason{v: "allow_stop_background"}
	StopDenyTurn     = StopReason{v: "busy_reason_turn"}
	StopDenyApproval = StopReason{v: "busy_reason_approval"}
)

// StopEvidence is the strongly typed evidence for the Go Stop decision.
type StopEvidence struct {
	status StopStatus
	// approvalPending is true when an owner approval/question is waiting
	// (proto pending interactions or a Blocked status).
	approvalPending bool
	// foregroundActive is positive evidence of a real foreground turn/step
	// (companion acp_active, an active turn tracker, running foreground work).
	foregroundActive bool
	// backgroundHeld is the explicit projection that Working is caused only by
	// background work/wait (BackgroundWorking or BackgroundWaiting).
	backgroundHeld bool
}

// NewStopEvidence builds the StopGate evidence from the node projection.
func NewStopEvidence(status StopStatus, approvalPending, foregroundActive, backgroundHeld bool) StopEvidence {
	return StopEvidence{
		status:           status,
		approvalPending:  approvalPending,
		foregroundActive: foregroundActive,
		backgroundHeld:   backgroundHeld,
	}
}

// Status is the mapped session status.
func (e StopEvidence) Status() StopStatus { return e.status }

// ApprovalPending reports an awaiting owner approval/question.
func (e StopEvidence) ApprovalPending() bool { return e.approvalPending }

// ForegroundActive reports a live foreground driver.
func (e StopEvidence) ForegroundActive() bool { return e.foregroundActive }

// BackgroundHeld reports a background-only hold projection.
func (e StopEvidence) BackgroundHeld() bool { return e.backgroundHeld }

// StopDecision is the gate result.
type StopDecision struct {
	allow  bool
	reason StopReason
}

// Allowed reports whether stop_background may be forwarded.
func (d StopDecision) Allowed() bool { return d.allow }

// Reason is the typed outcome reason.
func (d StopDecision) Reason() StopReason { return d.reason }

// DecideStopBackground refines the old `Status == Working || Blocked` blanket
// refusal in node.stopAgyBackground (#32423 Go side).
//
// Fail-closed rules:
//   - a blocked/approval-waiting session is always refused (never interrupt a
//     question awaiting the owner);
//   - a Working session with positive foreground-active evidence is refused;
//   - a Working session WITHOUT a positive background-held projection is
//     refused (ambiguous => do not interrupt a possibly-live turn; this keeps
//     the #32474 safety and the existing node test green).
//
// The one new allow path is a Working session whose only hold is background
// work/wait (BackgroundHeld) and which has no active foreground step: the node
// forwards stop_background so the runtime cancels the wait and releases FIFO.
func DecideStopBackground(e StopEvidence) StopDecision {
	if e.approvalPending || e.status == StopStatusBlocked {
		return StopDecision{reason: StopDenyApproval}
	}
	switch e.status {
	case StopStatusWorking:
		if e.foregroundActive {
			return StopDecision{reason: StopDenyTurn}
		}
		if e.backgroundHeld {
			return StopDecision{allow: true, reason: StopAllow}
		}
		return StopDecision{reason: StopDenyTurn}
	default:
		// Done/Idle/other already fall through to the stop_background RPC.
		return StopDecision{allow: true, reason: StopAllow}
	}
}
