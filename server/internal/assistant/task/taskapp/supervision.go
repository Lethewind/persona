package taskapp

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	reworkExternalInput  = "external_input"
	reworkSubstantiveNew = "substantive_new"
	reworkRepeatedError  = "repeated_error"
	reworkLowROIEdge     = "low_roi_edge"
	maxTotalReworkRounds = 10
	reviewPendingState   = "pending_review"
	reviewReworkState    = "rework"
	reviewNeedsUserState = "needs_user"
	reviewTimedOutState  = "timed_out"
	reviewClosingState   = "timeout_closing"
)

// ValidReworkKind reports whether kind is an accepted task_review(verdict="rework") rework_kind value.
func ValidReworkKind(kind string) bool {
	switch kind {
	case "", reworkExternalInput, reworkSubstantiveNew, reworkRepeatedError, reworkLowROIEdge:
		return true
	default:
		return false
	}
}

// ValidateReworkClassification validates the shared review arguments before the ledger is updated.
func ValidateReworkClassification(verdict, kind string, qualityDefect bool) error {
	if kind != "" && verdict != reviewReworkState {
		return fmt.Errorf("rework_kind applies to rework only")
	}
	if !ValidReworkKind(kind) {
		return fmt.Errorf("rework_kind must be external_input, substantive_new, repeated_error or low_roi_edge")
	}
	if qualityDefect && (verdict != reviewReworkState || kind != reworkSubstantiveNew) {
		return fmt.Errorf("quality_defect requires a substantive_new rework")
	}
	return nil
}

// IsStalledReworkKind reports whether kind counts toward the tight stalled/low-ROI rework cap.
func IsStalledReworkKind(kind string) bool {
	return kind != reworkExternalInput && kind != reworkSubstantiveNew
}

// ReworkBlocked reports whether a rework of kind hits the safety ceiling or stalled rework cap.
func ReworkBlocked(round, stalled, limit int, kind string, modelLed bool) (blocked, safetyCap bool, count int) {
	if round >= maxTotalReworkRounds {
		return true, true, round
	}
	if !modelLed && IsStalledReworkKind(kind) && stalled >= limit {
		return true, false, stalled
	}
	return false, false, 0
}

// ApplyReworkAccounting computes the next total and consecutive stalled rework counts for kind.
func ApplyReworkAccounting(round, curStalled int, kind string) (nextRound, nextStalled int) {
	nextRound = round + 1
	switch kind {
	case reworkExternalInput:
		return nextRound, curStalled
	case reworkSubstantiveNew:
		return nextRound, 0
	default:
		return nextRound, curStalled + 1
	}
}

// StalledReworkRounds reconstructs the effective consecutive stalled/low-ROI rework count from persisted review history.
func StalledReworkRounds(
	round, storedStalled, reviewCount int,
	reviewAt func(i int) (verdict string, userCheck bool, reworkKind string, revRound, revStalled int),
) int {
	if round <= 0 {
		return 0
	}
	found := false
	var lastKind string
	var lastRound, lastStalled int
	for i := reviewCount - 1; i >= 0; i-- {
		verdict, userCheck, reworkKind, revRound, revStalled := reviewAt(i)
		if (verdict == "accepted" && !userCheck) || verdict == "cancelled" {
			break
		}
		if verdict == "rework" {
			found, lastKind, lastRound, lastStalled = true, reworkKind, revRound, revStalled
			break
		}
	}
	if !found {
		return max(storedStalled, round)
	}
	base := lastStalled
	if lastKind == "" && lastStalled == 0 {
		base = max(1, lastRound)
	}
	if round > lastRound {
		base += round - lastRound
	}
	return max(storedStalled, base)
}

// ReviewerReworkRounds counts reviewer-triggered blocking rework rounds in the current task cycle.
func ReviewerReworkRounds(
	reopenedAt *time.Time,
	reviewCount int,
	reviewAt func(i int) (at time.Time, verdict, by string, userCheck bool),
) int {
	n := 0
	for i := reviewCount - 1; i >= 0; i-- {
		at, verdict, by, userCheck := reviewAt(i)
		if reopenedAt != nil && at.Before(*reopenedAt) {
			break
		}
		if (verdict == "accepted" && !userCheck) || verdict == "cancelled" {
			break
		}
		if by == "reviewer" && verdict == reviewReworkState {
			n++
		}
	}
	return n
}

// ShouldMarkSupervisionResumed reports whether a new agent turn should mark resumed_at because the task has prior
// judged or reviewed work that a queued supervision message could still refer to (#10839).
func ShouldMarkSupervisionResumed(state string, reviewCount int, hasWait bool) bool {
	return state != "" || reviewCount > 0 || hasWait
}

// ApplySupervisedWorking updates a supervision ledger when one of its agents starts a new turn (#10839).
// It sets resumed_at when prior judged or reviewed work exists, and clears pending/parked/timeout/wait states.
func ApplySupervisedWorking(
	state *string,
	round, reviewCount int,
	hasWait bool,
	now time.Time,
	resumedAt **time.Time,
) (changed, clearWait, endedPending bool) {
	resumes := ShouldMarkSupervisionResumed(*state, reviewCount, hasWait)
	clears := *state == reviewPendingState || *state == parkedState ||
		*state == reviewTimedOutState || *state == reviewClosingState || hasWait
	if !resumes && !clears {
		return false, false, false
	}
	if resumes {
		at := now.UTC().Truncate(time.Microsecond)
		*resumedAt = &at
	}
	if !clears {
		return true, false, false
	}
	clearWait = hasWait
	endedPending = *state == reviewPendingState
	switch *state {
	case reviewPendingState, parkedState, reviewTimedOutState, reviewClosingState, reviewNeedsUserState:
		*state = ""
		if round > 0 {
			*state = reviewReworkState
		}
	}
	return true, clearWait, endedPending
}

// ResumedWorkError returns the refusal when task_review accepted answers an earlier round while newer work is unjudged.
func ResumedWorkError(todoID string) error {
	return ResumedWorkErrorWithHint(todoID, "")
}

// ResumedWorkErrorWithDetail returns ResumedWorkError, replacing the generic wait hint when waitDetail explains
// specifically what acceptance is waiting for (for example when all agents have stopped).
func ResumedWorkErrorWithDetail(todoID, waitDetail string) error {
	if waitDetail == "" {
		return ResumedWorkError(todoID)
	}
	return fmt.Errorf("task %s cannot be accepted: its agent started a new round of work that has not been judged yet (%s)", todoID, waitDetail)
}

// NotHandedOutError refuses a task_review from a conversation that does not supervise the task, with the way forward:
// only the supervising conversation reviews it (task_get names it as review.supervisor), so a finding goes there (#36515).
func NotHandedOutError(todoID string) error {
	return fmt.Errorf("task %s was not handed out from this conversation: only the conversation supervising it can review it "+
		"(task_get shows it as review.supervisor). Send what you found there with conversation_send, or leave the review to it; "+
		"nothing was written", todoID)
}

// CloneTime returns a copy of p, or nil when p is nil.
func CloneTime(p *time.Time) *time.Time {
	if p == nil {
		return nil
	}
	at := *p
	return &at
}

// FormatJudgeErrorDetail formats the supervisor prompt detail when the done judge fails or is unconfigured.
func FormatJudgeErrorDetail(notConfigured, exhausted bool, retries int) string {
	detail := "判定模型出错" // i18n-ignore: the supervision message is the assistant's prompt
	if exhausted {
		detail = fmt.Sprintf("判定服务出错（自动重判 %d 次仍失败）", retries) // i18n-ignore: supervisor prompt
	}
	if notConfigured {
		detail = "判定模型未配置" // i18n-ignore: the supervision message is the assistant's prompt
	}
	return detail + "。请根据现有报告和证据复核。当前回合仍有效时，Persona 会自动补判。" // i18n-ignore: supervisor prompt
}

// FormatJudgeStopDetail formats the supervisor prompt detail for a non-done judgment.
func FormatJudgeStopDetail(verdictWord, reason string, rawReasonOnly, deliveryHeld bool, deliveryLabel, deliveryGate string) string {
	if rawReasonOnly {
		return reason
	}
	detail := verdictWord
	if reason != "" {
		detail += "：" + reason // i18n-ignore: supervisor prompt
	}
	if deliveryHeld {
		detail += "（" + deliveryLabel // i18n-ignore: supervisor prompt
		if deliveryGate != "" {
			detail += "，卡在「" + deliveryGate + "」" // i18n-ignore: supervisor prompt
		}
		detail += "）" // i18n-ignore: supervisor prompt
	}
	return detail
}

// StaleAcceptRefusal refuses task_review accepted on an open task while resumed_at holds (#10839).
func StaleAcceptRefusal(todoID, verdict string, openSnap, openNow bool, resumedAt *time.Time) error {
	return StaleAcceptRefusalWithDetail(todoID, verdict, openSnap, openNow, resumedAt, "")
}

// StaleAcceptRefusalWithDetail is StaleAcceptRefusal with an optional specific wait explanation.
func StaleAcceptRefusalWithDetail(todoID, verdict string, openSnap, openNow bool, resumedAt *time.Time, waitDetail string) error {
	if verdict == "accepted" && (openSnap || openNow) && resumedAt != nil {
		return ResumedWorkErrorWithDetail(todoID, waitDetail)
	}
	return nil
}

// CleanDoneWhen normalizes a task's criteria: trimmed single-line, deduplicated, up to 6 entries of 200 runes.
func CleanDoneWhen(list []string) []string {
	out := []string{}
	for _, c := range list {
		c = textfmt.Clip(textfmt.OneLine(c), 200)
		if c != "" && !slices.Contains(out, c) && len(out) < 6 {
			out = append(out, c)
		}
	}
	return out
}

// PendingSince tracks when a supervision ledger entered pending_review across state transitions.
func PendingSince(before, after string, since *time.Time, now time.Time) *time.Time {
	switch {
	case after != reviewPendingState:
		return nil
	case before != reviewPendingState:
		return &now
	}
	return since
}

// RestatedDecisionError checks a needs_user review against an earlier "You decide" owner response.
func RestatedDecisionError(
	verdict, prevVerdict, prevOwnerResponse, prevWhyOwner, prevHead, prevReason, headline, reason, decisionElse string,
	neverDefault bool,
	optionCount int,
) error {
	if verdict != reviewNeedsUserState || prevVerdict != reviewNeedsUserState || prevOwnerResponse != "decide_yourself" {
		return nil
	}
	if neverDefault {
		if optionCount != 2 {
			return fmt.Errorf("the user answered this decision \"You decide\", and it cannot be taken for them (%s): restate it as a "+
				"plain approval with exactly two options (go ahead, or not), each leads_to spelling out the consequence", prevWhyOwner)
		}
		return nil
	}
	sameQuestion := (headline != "" && prevHead != "" && strings.EqualFold(headline, prevHead)) ||
		(reason != "" && prevReason != "" && strings.EqualFold(reason, prevReason))
	if sameQuestion {
		return errors.New("the user answered this decision \"You decide\": don't ask them the same thing again. Decide it, tell the " +
			"task's agent (agent_send) and say in a line what you assumed. " + decisionElse)
	}
	return nil
}

// WithdrawNeedsUserError validates task_review withdraw_needs_user authorization and task state.
func WithdrawNeedsUserError(id string, hasSup, isMain bool, supervisor, self string, done bool, state string, hasWaits bool) error {
	if !hasSup || !isMain && supervisor != self {
		return fmt.Errorf("task %s: only its supervisor or the main conversation withdraws its needs_user", id)
	}
	if done || state != reviewNeedsUserState && !hasWaits {
		return fmt.Errorf("task %s does not wait for the user (needs_user): nothing to withdraw; review it as usual", id)
	}
	return nil
}

// ReviewSince is when a task in pending_review began to wait for its review: since (its PendingSince), or its last
// update on a ledger without one. The morning briefing and the Today card say the same (#25119).
func ReviewSince(since *time.Time, updated time.Time) time.Time {
	if since != nil {
		return *since
	}
	return updated
}

// WaitingSince is when a task its agents hold for the owner (its state needs_you or interrupted) began to wait (#25119):
// the earliest state_since (updated_at where the hub has none) of the agents that need the owner, else of those a turn
// error stopped and no usage limit holds, as the task's state tells them. Zero when none does.
func WaitingSince(agents []proto.Session, now time.Time) (at time.Time) {
	for _, owner := range []bool{true, false} {
		for _, c := range agents {
			holds := c.State == proto.StateNeedsYou
			if !owner {
				holds = c.TurnError != "" && !usagelimit.Waiting(c, now)
			}
			if since := cmp.Or(c.StateSince, c.UpdatedAt); holds && (at.IsZero() || since.Before(at)) {
				at = since
			}
		}
		if !at.IsZero() {
			return at
		}
	}
	return at
}

// CardlessToldSince retains a card-less hand-back stamp only within the same pending_review round.
func CardlessToldSince(before, after string, told *time.Time) *time.Time {
	if after != reviewPendingState || before != reviewPendingState {
		return nil
	}
	return told
}

// SupervisionEffectiveState returns the effective review state for a task given its closed and parking state.
func SupervisionEffectiveState(state string, done, hasParking bool) string {
	if state == "user_check" && done {
		return "accepted"
	}
	if state == "parked" && (done || !hasParking) {
		return ""
	}
	if !done && (state == "accepted" || state == "cancelled") {
		return ""
	}
	return state
}

// OwnerActionHeld reports whether an owner decision or verification is the current action in an effective
// supervision state: a pending review, an owner-only decision, or the owner's personal verification. Worker wait
// and watch admissions must not install a competing park while one of these holds the task.
func OwnerActionHeld(effectiveState string) bool {
	switch effectiveState {
	case reviewPendingState, "needs_user", UserCheckState:
		return true
	}
	return false
}

// OwnerDecisionHeld reports whether the owner personally holds the action: an owner-only decision
// (needs_user) or the owner's own verification (user_check). Unlike OwnerActionHeld it does not
// include pending_review, which is the supervisor conversation's review turn. A worker bound to its
// own task may attach a new external watch while the supervisor's review is pending; the watch wake
// returns the task to pending_review. Worker watch admission must still refuse the two owner states.
func OwnerDecisionHeld(effectiveState string) bool {
	switch effectiveState {
	case "needs_user", UserCheckState:
		return true
	}
	return false
}

// TaskHealthByState maps a task's effective supervision state to its prompt snapshot health label and rank.
func TaskHealthByState(state string, triageNeedsUser bool, parkedHealth func() string) (label string, rank int, ok bool) {
	switch state {
	case "user_check":
		return "待你验收", 0, true // i18n-ignore: the snapshot is the assistant's prompt
	case "needs_user":
		if triageNeedsUser {
			return "等你处理", 0, true // i18n-ignore: the snapshot is the assistant's prompt
		}
	case reviewPendingState:
		return "已交付·待看", 1, true // i18n-ignore: the snapshot is the assistant's prompt
	case "accepted":
		return "已验收", 8, true // i18n-ignore: the snapshot is the assistant's prompt
	case "cancelled":
		return "已取消", 8, true // i18n-ignore: the snapshot is the assistant's prompt
	case "parked":
		return parkedHealth(), 6, true
	}
	return "", 0, false
}

// TaskHealthByAgents checks live agent sessions for owner-wait or stall conditions in snapshot health order.
// activeSince discounts owner waits from stalls. A nil callback uses wall time.
func TaskHealthByAgents(
	agents []proto.Session,
	now time.Time,
	stallLimit time.Duration,
	aliveBackground func(proto.Session, time.Time) bool,
	lastProgress func(proto.Session) time.Time,
	activeSince func(time.Time, time.Time) time.Duration,
	humanDuration func(time.Duration) string,
) (label string, rank int, ok bool) {
	for _, c := range agents {
		if c.State == proto.StateNeedsYou || c.PendingInteractions > 0 {
			if wait := now.Sub(cmp.Or(c.StateSince, c.UpdatedAt)); wait >= time.Minute {
				return "等回答 " + humanDuration(wait), 0, true // i18n-ignore: the snapshot is the assistant's prompt
			}
			return "等回答", 0, true // i18n-ignore: the snapshot is the assistant's prompt
		}
	}
	if activeSince == nil {
		activeSince = func(moved, now time.Time) time.Duration { return now.Sub(moved) }
	}
	for _, c := range agents {
		if c.State != proto.StateWorking || aliveBackground(c, now) {
			continue
		}
		moved := lastProgress(c)
		if moved.IsZero() {
			continue
		}
		if still := activeSince(moved, now); still >= stallLimit {
			return "卡住 " + humanDuration(still), 2, true // i18n-ignore: the snapshot is the assistant's prompt
		}
	}
	return "", 0, false
}

// PendingOwnerQuestion also finds questions opened after a judge-held wait. Registration
// preserves the existing wait, so it has no interaction ID for these questions.
func PendingOwnerQuestion(todoID string, pending []proto.Interaction) bool {
	return slices.ContainsFunc(pending, func(ix proto.Interaction) bool {
		return string(ix.TodoID) == todoID && ix.ToolName == "ask_user" && cardpolicy.QuestionOwnerSource(ix) != ""
	})
}

// DoneSupersedesOwnerWait requires a new assignment to the reporting worker and a confirmed
// supervisor follow-up between the judge's wait and the report. A bound question needs its own answer.
func DoneSupersedesOwnerWait(state, interactionID string, waitAt, assignedAt time.Time, followedUpAt *time.Time, reportedAt time.Time) bool {
	return (state == "" || state == reviewReworkState) && interactionID == "" && !waitAt.IsZero() &&
		assignedAt.After(waitAt) && followedUpAt != nil && !followedUpAt.Before(assignedAt) && reportedAt.After(*followedUpAt)
}

// OwnerWaitError refuses accepting task id while its latest stretch of work stopped on a decision only the owner can
// make (OwnerWait, #1277): closing it would drop the decision, the way a task whose drafts wait for the owner to pick one
// was once accepted as done.
func OwnerWaitError(id string, reason string) error {
	why := ""
	if reason != "" {
		why = fmt.Sprintf(" (the done judge: %q)", reason)
	}
	return fmt.Errorf("task %s stopped on a decision its agent says only the owner can make%s: accepting it would close "+
		"the task and lose that decision. If it is the owner's (goals, what only they know, speaking as them, spending, "+
		"an irreversible step they have not agreed to, an action only they can do), review it needs_user as a decision "+
		"they can answer (why_owner, reason, recommend, options, cost_of_waiting). If you can decide or the owner "+
		"already decided, send the answer with agent_send and review the resulting work. If the wait is resolved "+
		"or no longer needs owner input, verify the work is complete, then use task_review with verdict=accepted "+
		"and withdraw_needs_user=true to silently withdraw the wait and close the task. Explain why in note. "+
		"Use cancelled if the task is no longer wanted.", id, why)
}

// ReworkCapError refuses a rework past its cap (either the strict stalled/low-ROI cap or the overall
// safety valve) that states no decision: the task goes to the owner only as a decision they can answer (#3804).
func ReworkCapError(id string, safetyCap bool, count, limit, defaultLimit int) error {
	if safetyCap {
		return fmt.Errorf("task %s was sent back %d times already (overall rework safety cap %d): further rework is refused regardless of rework_kind. "+
			"Review it needs_user with why_owner, reason (what is to be decided: how it should go on), recommend, options "+
			"(2 to 4, each {label, leads_to}: one more round, taking it as it is, dropping it) and cost_of_waiting; or accept it as it "+
			"is (accepted), or end it (cancelled)", id, count, maxTotalReworkRounds)
	}

	sentCount := cmp.Or(count, limit)
	nextRound := "another"
	if limit == defaultLimit && sentCount == defaultLimit {
		nextRound = "a third"
	}
	return fmt.Errorf("task %s was sent back %d times already (stalled/low-ROI cap %d): %s stalled/low-ROI rework goes to the user, and only as a decision they can "+
		"answer. Review it needs_user with why_owner, reason (what is to be decided: how it should go on), recommend, options "+
		"(2 to 4, each {label, leads_to}: one more round, taking it as it is, dropping it) and cost_of_waiting; or accept it as it "+
		"is (accepted; prefer accepted with a brief note over low-ROI edge cases), or end it (cancelled)", id, sentCount, limit, nextRound)
}
