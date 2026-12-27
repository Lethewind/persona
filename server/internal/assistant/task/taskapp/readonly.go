package taskapp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// IsReadonlyTask recognizes persisted read-only work and both launch permission spellings. capability=plan is the
// workspace-plus-initial-plan posture, not readonly; dispatchcap owns that distinction for every entry.
func IsReadonlyTask(readonly bool, permission, capability string) bool {
	return dispatchcap.ReadonlyIntent(readonly, permission, capability)
}

// ReadonlyPermission preserves an explicitly requested plan sandbox in Instructions only mode.
func ReadonlyPermission(promptOnly bool, callerMode *string) string {
	if promptOnly && (callerMode == nil || *callerMode != "plan") {
		return "default"
	}
	return "plan"
}

// CheckReadonlyReuse requires a named writable mode and a continuation reason before asking the owner to widen scope.
func CheckReadonlyReuse(id, continuesWhy string, askedMode *string, capability string) (bool, error) {
	why := strings.TrimSpace(continuesWhy)
	explicit := why != "" && why != "continuation" && (askedMode != nil && strings.TrimSpace(*askedMode) != "" || strings.TrimSpace(capability) != "")
	if !explicit {
		return false, i18n.Err("assistant-tasks.readonly_reuse", i18n.Args{"todo": id})
	}
	return true, nil
}

// OwnerReadonlyApproval returns the time of an explicit execute grant made after the read-only dispatch.
// Ordinary owner engagement is not permission to widen a task: only a live decision row marked grants_execute can
// authorize the supervisor's writable continuation. Scoped execution decisions are usable only through the matching
// scope and target check.
func OwnerReadonlyApproval(rows []db.TodoDecisionRow, readonlyAt time.Time) (time.Time, bool) {
	if readonlyAt.IsZero() {
		return time.Time{}, false
	}
	for _, row := range rows {
		if !row.GrantsExecute || row.ExecutionMode != "" || row.SupersededBy != "" || !row.CreatedAt.UTC().After(readonlyAt) {
			continue
		}
		return row.CreatedAt, true
	}
	return time.Time{}, false
}

// InternalClosedReadonlyEligible only accepts original, internally commissioned reviews.
// An agent note or outcome supplies no authority. Any live owner input keeps the gate.
func InternalClosedReadonlyEligible(startedBy, trigger string, reconstructed, requested, scopeDecision bool, rows []db.TodoDecisionRow) bool {
	if reconstructed || requested || scopeDecision || trigger != "supervision" {
		return false
	}
	switch startedBy {
	case "leader", "assistant", "routine":
		return !slices.ContainsFunc(rows, func(row db.TodoDecisionRow) bool {
			return row.SupersededBy == "" && row.Source != db.DecisionAgent && row.Source != db.DecisionOutcome
		})
	}
	return false
}

type readonlyClosedKey struct{}

// ReadonlyClosedAdmit collects matches during synchronous preflight. After the audit
// the same request can only recheck the recorded pairs for that plan.
type ReadonlyClosedAdmit struct {
	planID, callerMachine string
	matches               map[int][]string
}

func CollectReadonlyClosed(ctx context.Context) (context.Context, *ReadonlyClosedAdmit) {
	a := &ReadonlyClosedAdmit{matches: make(map[int][]string)}
	return context.WithValue(ctx, readonlyClosedKey{}, a), a
}

func ReadonlyClosedFrom(ctx context.Context) *ReadonlyClosedAdmit {
	a, _ := ctx.Value(readonlyClosedKey{}).(*ReadonlyClosedAdmit)
	return a
}

func (a *ReadonlyClosedAdmit) MatchedTodoIDs() []string {
	var ids []string
	if a != nil {
		for _, matched := range a.matches {
			ids = append(ids, matched...)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func (a *ReadonlyClosedAdmit) Freeze(planID, machine string) {
	if a.planID == "" {
		a.planID, a.callerMachine = planID, machine
	}
}

func (a *ReadonlyClosedAdmit) WasApproved(index int, id string) bool {
	return a.planID != "" && slices.Contains(a.matches[index], id)
}

// Match never extends an audited admission to a different task or review.
func (a *ReadonlyClosedAdmit) Match(index int, id string) bool {
	if a.planID != "" {
		return a.WasApproved(index, id)
	}
	if !slices.Contains(a.matches[index], id) {
		a.matches[index] = append(a.matches[index], id)
	}
	return true
}

// Recheck also covers a review that disappeared from matching after preflight.
func (a *ReadonlyClosedAdmit) Recheck(index int, planID string, allowed func(string) bool, eligible func(string) bool) error {
	if a == nil || a.planID == "" || len(a.matches[index]) == 0 {
		return nil
	}
	trusted := planID == a.planID && allowed(a.callerMachine)
	for _, id := range a.matches[index] {
		if !trusted || !eligible(id) {
			return i18n.Err("assistant-tasks.readonly_overlap_closed", i18n.Args{"todo": id})
		}
	}
	return nil
}

// AdvanceReadonlyFallback tracks the latest non-resume agent link timestamp separately
// from an answer_resume lower bound so a resumed legacy row without a prior dispatch
// record still preserves a post-resume cutoff while earlier dispatches remain intact.
func AdvanceReadonlyFallback(primary, resume time.Time, source string, linkedAt time.Time) (time.Time, time.Time) {
	if source == "answer_resume" {
		if linkedAt.After(resume) {
			resume = linkedAt
		}
		return primary, resume
	}
	if linkedAt.After(primary) {
		primary = linkedAt
	}
	return primary, resume
}

// ResolveReadonlyFallback prefers the non-resume dispatch timestamp when present and falls
// back to the answer_resume lower bound only when no non-resume link was recorded.
func ResolveReadonlyFallback(primary, resume time.Time) time.Time {
	if !primary.IsZero() {
		return primary
	}
	return resume
}

// ReadonlyAgentsFallback resolves the fallback readonly timestamp across a slice of linked
// agent records indexed by at without pulling assistant root types into taskapp.
func ReadonlyAgentsFallback(n int, at func(int) (source string, linkedAt time.Time)) time.Time {
	var primary, resume time.Time
	for i := range n {
		source, linkedAt := at(i)
		primary, resume = AdvanceReadonlyFallback(primary, resume, source, linkedAt)
	}
	return ResolveReadonlyFallback(primary, resume)
}

// PermissionRank orders modes by the authority retained across a provider or launcher switch.
func PermissionRank(mode string, readonly bool) int {
	switch m := strings.TrimSpace(mode); m {
	case "plan":
		return 0
	case "":
		if readonly {
			return 0
		}
	case "auto", "acceptEdits":
		return 2
	case "dontAsk", "bypassPermissions":
		return 3
	}
	return 1
}

// CheckPlanBrief validates a task's brief and fills the defaults used in model-led planning.
func CheckPlanBrief(title string, goal, continuesWhy *string, continues bool, doneWhen []string, readonly, modelLed bool) (string, error) {
	if continues {
		if *continuesWhy == "" {
			if modelLed {
				*continuesWhy = "continuation"
				return "", nil
			}
			return "", errors.New("continues needs continues_why: one line on why the earlier task stopped and this one takes over")
		}
		return "", nil
	}
	if modelLed {
		if readonly {
			if *goal == "" {
				*goal = textfmt.Clip(textfmt.OneLine(title), 200)
			}
			return "", nil
		}
		if len(doneWhen) == 0 {
			return fmt.Sprintf("Task %q was planned without done_when criteria (open acceptance); verify results against the prompt before accepting.", title), nil
		}
		return "", nil
	}
	var missing []string
	if readonly {
		if *goal == "" {
			missing = append(missing, "goal (what the owner gets from it, in one sentence)")
		}
	} else if len(doneWhen) == 0 {
		missing = append(missing, "done_when (at least one result that can be checked)")
	}
	if len(missing) == 0 {
		return "", nil
	}
	kind := "a writable task"
	if readonly {
		kind = "a read-only task"
	}
	return "", fmt.Errorf("%s needs %s; nothing was planned. Add them and call task_plan again (a task that takes over from another "+
		"gives continues and continues_why instead and keeps that task's brief)", kind, strings.Join(missing, " and "))
}

// ReadonlyContinuationMode applies only to fresh dispatch. A running sandbox never changes mode.
func ReadonlyContinuationMode(stopped, independent, supervisorWithinCeiling, trusted bool) bool {
	return stopped && independent && supervisorWithinCeiling && trusted
}

type auditedStartKey struct{}

func WithAuditedStart(ctx context.Context, machine string) context.Context {
	return context.WithValue(ctx, auditedStartKey{}, machine)
}
func AuditedStartMachine(ctx context.Context) string {
	m, _ := ctx.Value(auditedStartKey{}).(string)
	return m
}

// RecordNoReportChannel updates the set of worker session keys ("<machine>/<session>")
// explicitly confirmed at dispatch to lack a verified reporting entry (neither MCP nor
// a verified CLI executable). When hasChannel is true, the session is removed from the
// set so a worker that gains or starts with a verified entry always restores fail-closed
// enforcement. Nil/empty input stays fail-closed by default.
func RecordNoReportChannel(existing []string, machine, session string, hasChannel bool) []string {
	if machine == "" || session == "" {
		return existing
	}
	key := machine + "/" + session
	if hasChannel {
		out := slices.DeleteFunc(slices.Clone(existing), func(s string) bool { return s == key })
		if len(out) == 0 {
			return nil
		}
		return out
	}
	if slices.Contains(existing, key) {
		return existing
	}
	return append(slices.Clone(existing), key)
}

// AllWorkersConfirmedNoReportChannel reports whether a read-only task's non-review
// workers are all explicitly recorded in noReportSessions as lacking a verified
// reporting entry. When active non-review workers exist, every such worker must be
// recorded in noReportSessions. When no active non-review workers remain (e.g., after
// the read-only worker exited and was released), it checks historical released
// (non-dismissed, non-failed-start) non-review workers and returns true only when at
// least one existed and every such worker was confirmed in noReportSessions. Any
// unmarked, unknown, dismissed-only, review-only, or zero-worker task stays fail-closed.
func AllWorkersConfirmedNoReportChannel(noReportSessions []string, n int, at func(int) (active, released, isReview bool, machine, session string)) bool {
	if len(noReportSessions) == 0 || n == 0 {
		return false
	}
	activeWorkers := 0
	releasedWorkers := 0
	releasedAllConfirmed := true
	for i := range n {
		active, released, isReview, machine, session := at(i)
		if isReview {
			continue
		}
		if active {
			if machine == "" || session == "" {
				return false
			}
			activeWorkers++
			if !slices.Contains(noReportSessions, machine+"/"+session) {
				return false
			}
			continue
		}
		if released {
			releasedWorkers++
			if machine == "" || session == "" || !slices.Contains(noReportSessions, machine+"/"+session) {
				releasedAllConfirmed = false
			}
		}
	}
	if activeWorkers > 0 {
		return true
	}
	return releasedWorkers > 0 && releasedAllConfirmed
}

// HasPriorAgentRound reports whether a task has at least one prior non-dismissed,
// non-failed-start agent round so a follow-up/retry start failure does not overwrite
// the prior round's state (#39513).
func HasPriorAgentRound(n int, at func(int) (sessionID string, dismissed, startFailed bool)) bool {
	for i := range n {
		sessionID, dismissed, startFailed := at(i)
		if sessionID != "" && !dismissed && !startFailed {
			return true
		}
	}
	return false
}

// HasPriorNonReviewWorker reports whether a task has at least one non-dismissed,
// non-failed-start, non-review worker round.
func HasPriorNonReviewWorker(n int, at func(int) (sessionID string, dismissed, startFailed, isReview bool)) bool {
	for i := range n {
		sessionID, dismissed, startFailed, isReview := at(i)
		if sessionID != "" && !dismissed && !startFailed && !isReview {
			return true
		}
	}
	return false
}

// ValidateSupervisorFindingsSupplement validates a controlled supervisor-verified
// findings supplement on task_review(verdict="findings") when a read-only worker
// finished without a working report_to_supervisor channel (#39513). Version 0 or 1
// (without dispositions) is accepted so callers conform to task_review's pinned
// findings_review JSON schema (minimum: 1). It returns supplement=false when neither
// supplement field is set so normal disposition review runs unchanged.
func ValidateSupervisorFindingsSupplement(reason string, hasFindings bool, version uint64, hasDispositions bool, closed, readonly, hasSupervision, hasPriorWorker, hasExistingReport bool) (supplement bool, cleanReason string, err error) {
	cleanReason = textfmt.Clip(textfmt.OneLine(reason), 500)
	if cleanReason == "" && !hasFindings {
		return false, "", nil
	}
	if version > 1 || hasDispositions {
		return true, "", errors.New("supplementing findings for an unavailable report channel cannot be combined with dispositions or version > 1; record findings first, then review them if non-empty")
	}
	if cleanReason == "" {
		return true, "", errors.New("report_channel_unavailable_reason is required when recording supervisor-verified findings")
	}
	if !hasFindings {
		return true, "", errors.New("findings is required when recording supervisor-verified findings (use findings: [] for a clean report)")
	}
	if closed {
		return true, "", errors.New("cannot record findings on a closed task")
	}
	if !readonly {
		return true, "", errors.New("supervisor findings supplement is allowed only for read-only tasks")
	}
	if !hasSupervision {
		return true, "", errors.New("task has no supervision ledger")
	}
	if hasExistingReport {
		return true, "", errors.New("this task already has a findings report; review its current version instead")
	}
	if !hasPriorWorker {
		return true, "", errors.New("cannot supplement findings before a worker has run on this task")
	}
	return true, cleanReason, nil
}

// EnsureWorkersNotExecuting checks that no active non-review, non-failed worker is
// currently executing or has queued input before supervisor findings supplementation.
// Fails closed when live session inspection fails.
func EnsureWorkersNotExecuting(n int, at func(int) (isReview, startFailed bool, machine, session string),
	queued func(session string) int,
	sessions func(machine string) ([]proto.Session, error),
	reportedDone func(machine string, c proto.Session) (time.Time, bool),
	shortID func(string) string,
) error {
	for i := range n {
		isReview, startFailed, machine, session := at(i)
		if isReview || startFailed || session == "" {
			continue
		}
		if queued(session) > 0 {
			return fmt.Errorf("cannot supplement findings while worker %s has queued input; wait for it to finish", shortID(session))
		}
		list, err := sessions(machine)
		if err != nil {
			return fmt.Errorf("cannot supplement findings: unable to confirm worker %s is not executing (%v)", shortID(session), err)
		}
		_, executing := ParkPresence(list, session, func(c proto.Session) (time.Time, bool) {
			return reportedDone(machine, c)
		})
		if executing {
			return fmt.Errorf("cannot supplement findings while worker %s on %s is still executing; wait for it to stop", shortID(session), machine)
		}
	}
	return nil
}

// SharedChildLeader resolves a unique non-ambiguous direction leader across children.
func SharedChildLeader(n int, at func(int) (supLeader, originLeader string)) string {
	var shared string
	for i := range n {
		supLeader, originLeader := at(i)
		lead := supLeader
		if lead == "" {
			lead = originLeader
		}
		if lead == "" {
			continue
		}
		if shared == "" {
			shared = lead
		} else if shared != lead {
			return ""
		}
	}
	return shared
}

// ResolveParentCloseoutSupervisor picks the owning conversation for a parent_closeout wake.
// Returns "" when the parent is supervised by a task-leader agent reference so leader routing handles it.
func ResolveParentCloseoutSupervisor(isConcern bool, mainID, sup, origin string, isLeaderRef, isLiveConv func(string) bool, sharedChildLeader func() string) string {
	if isConcern {
		return mainID
	}
	if sup != "" {
		if isLeaderRef(sup) {
			return ""
		}
		if isLiveConv(sup) || sup == mainID {
			return sup
		}
	}
	if origin != "" && (isLiveConv(origin) || origin == mainID) {
		return origin
	}
	if shared := sharedChildLeader(); shared != "" {
		return shared
	}
	return mainID
}

// ParentCloseoutReady reports whether a parent to-do is open with no active agent and every
// real part_of child has reached a terminal state (excluding follow-up start failures with a prior round).
func ParentCloseoutReady(parentOpenNoAgent bool, nChildren int, childOpen func(int) bool) bool {
	if !parentOpenNoAgent || nChildren == 0 {
		return false
	}
	for i := range nChildren {
		if childOpen(i) {
			return false
		}
	}
	return true
}

// FilterPruneKeys returns keys from existing whose predicate is true.
func FilterPruneKeys[V any](existing map[string]V, shouldPrune func(string) bool) []string {
	var remove []string
	for id := range existing {
		if shouldPrune(id) {
			remove = append(remove, id)
		}
	}
	return remove
}

// DeleteKeysCopy clones existing without keys and reports whether anything was removed.
func DeleteKeysCopy[V any](existing map[string]V, keys []string) (map[string]V, bool) {
	var next map[string]V
	for _, k := range keys {
		if _, ok := existing[k]; !ok {
			continue
		}
		if next == nil {
			next = make(map[string]V, len(existing))
			for ek, ev := range existing {
				next[ek] = ev
			}
		}
		delete(next, k)
	}
	return next, next != nil
}

// StaleReportFloor computes the minimum ReportedAt timestamp when re-confirming a stale
// investigation report across a reopen and any active linked agents.
func StaleReportFloor(reportedAt time.Time, reopenedAt *time.Time, n int, activeAt func(int) (active bool, linkedAt time.Time)) time.Time {
	if reopenedAt != nil && reportedAt.Before(*reopenedAt) {
		reportedAt = *reopenedAt
	}
	for i := range n {
		if active, linkedAt := activeAt(i); active && linkedAt.After(reportedAt) {
			reportedAt = linkedAt
		}
	}
	return reportedAt
}

// InvestigationReportCurrentGeneration reports whether a recorded investigation report
// matches the current supervision round, reopen timestamp, and active agents.
func InvestigationReportCurrentGeneration(version uint64, reportRound, supRound int, reportedAt, restartAt time.Time, reopenedAt *time.Time, workerMachine, workerSession string, n int, agentAt func(int) (active bool, linkedAt time.Time, machine, session string)) bool {
	if version == 0 || reportRound != supRound {
		return false
	}
	if reopenedAt != nil && reportedAt.Before(*reopenedAt) && !reopenedAt.Equal(restartAt) && !reopenedAt.Equal(restartAt.Truncate(time.Microsecond)) {
		return false
	}
	for i := range n {
		active, linkedAt, machine, session := agentAt(i)
		if active && linkedAt.After(reportedAt) && (machine != workerMachine || session != workerSession) {
			return false
		}
	}
	return true
}

// HasLaterWorkerAgent reports whether any agent record (including released or dismissed
// replacement workers) was linked after reportedAt by a different session.
func HasLaterWorkerAgent(reportedAt time.Time, workerMachine, workerSession string, n int, agentAt func(int) (linkedAt time.Time, machine, session string)) bool {
	for i := range n {
		linkedAt, machine, session := agentAt(i)
		if linkedAt.After(reportedAt) && (machine != workerMachine || session != workerSession) {
			return true
		}
	}
	return false
}

// ReviewFindingDispositions validates and cleans submitted finding dispositions against
// the recorded finding IDs, returning the wait-bound IDs and any undisposed finding IDs.
func ReviewFindingDispositions(itemIDs []string, nDisp int,
	dispAt func(int) (id, followUp string, followUps []string, waitTarget, done, drop, needsUser string),
	storeAt func(itemIdx int, followUp string, followUps []string, waitTarget, done, drop, needsUser string),
) (waitIDs, missing []string, err error) {
	seen := make(map[string]bool, nDisp)
	explicitDisposed := make(map[string]bool, nDisp)
	waitByItem := make([]string, len(itemIDs))
	for i := range nDisp {
		id, followUp, followUps, waitTarget, done, drop, needsUser := dispAt(i)
		idx := slices.Index(itemIDs, id)
		if idx < 0 || seen[id] {
			return nil, nil, fmt.Errorf("unknown or repeated investigation finding %q", id)
		}
		seen[id] = true
		var explicit bool
		followUp, followUps, waitTarget, done, drop, needsUser, explicit, err = CleanFindingDisposition(
			id, followUp, followUps, waitTarget, done, drop, needsUser,
		)
		if err != nil {
			return nil, nil, err
		}
		if explicit {
			explicitDisposed[id] = true
		}
		waitByItem[idx] = waitTarget
		storeAt(idx, followUp, followUps, waitTarget, done, drop, needsUser)
	}
	for i, id := range itemIDs {
		if waitByItem[i] != "" {
			waitIDs = append(waitIDs, id)
		}
		if !explicitDisposed[id] {
			missing = append(missing, id)
		}
	}
	return waitIDs, missing, nil
}

// CollectUndisposedFindings returns undisposed finding labels and whether a single external park target covered one.
func CollectUndisposedFindings(n int, hasExternalPark bool, parkTarget string,
	at func(int) (id, summary, waitTarget string, covered bool),
) (missing []string, parkCoversOne bool) {
	waitUsed := false
	for i := range n {
		id, summary, waitTarget, covered := at(i)
		if covered {
			continue
		}
		if waitTarget != "" && hasExternalPark && !waitUsed && waitTarget == parkTarget {
			waitUsed, parkCoversOne = true, true
			continue
		}
		missing = append(missing, id+" ("+summary+")")
	}
	return missing, parkCoversOne
}

// SupervisorFindingsSupplementReply formats the supervisor confirmation message after
// recording supervisor-verified findings for a read-only task whose worker lacked a
// working report channel.
func SupervisorFindingsSupplementReply(version uint64, count int) string {
	if count == 0 {
		return fmt.Sprintf("Recorded and confirmed supervisor-verified clean findings (version %d) after an unavailable worker report channel. You may now proceed with task_review(verdict=\"accepted\").", version)
	}
	return fmt.Sprintf("Recorded %d supervisor-verified finding(s) as version %d after an unavailable worker report channel. Review and dispose of every finding with task_review(verdict=\"findings\", findings_review={version: %d, dispositions: [...]}) before closing.", count, version, version)
}

// ParentCloseoutKey builds the canonical idempotency key for a parent's terminal child set,
// outcomes, and reopen generations.
func ParentCloseoutKey(parentReopenedAt *time.Time, n int, at func(int) (id string, cancelled, startFailed bool, reopenedAt *time.Time)) string {
	ids := make([]string, 0, n)
	for i := range n {
		id, cancelled, startFailed, reopenedAt := at(i)
		entry := id
		switch {
		case cancelled:
			entry += ":cancelled"
		case startFailed:
			entry += ":start_failed"
		}
		if reopenedAt != nil && !reopenedAt.IsZero() {
			entry += "@reopen:" + reopenedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
		}
		ids = append(ids, entry)
	}
	slices.Sort(ids)
	key := "children:" + strings.Join(ids, ",")
	if parentReopenedAt != nil && !parentReopenedAt.IsZero() {
		key += "@reopen:" + parentReopenedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	return key
}

// ParentCloseoutChildOutcome summarizes one terminal child's outcome kind and clipped reason.
func ParentCloseoutChildOutcome(cancelled bool, cancelledReason, doneReason, cancelReviewNote, startError string, outcomeCancelled, outcomeStartFailed, outcomeDone string) (string, string) {
	if cancelled {
		reason := strings.TrimSpace(cancelledReason)
		if reason == "" {
			reason = strings.TrimSpace(doneReason)
		}
		if reason == "" {
			reason = strings.TrimSpace(cancelReviewNote)
		}
		return outcomeCancelled, textfmt.Clip(reason, 300)
	}
	if startError != "" {
		return outcomeStartFailed, textfmt.Clip(strings.TrimSpace(startError), 300)
	}
	return outcomeDone, textfmt.Clip(strings.TrimSpace(doneReason), 300)
}

var workerChecklistMarker = lazyre.New(`^(?:(?:[-*+•]|\p{Nd}+[.)]) +|\p{Nd}+[、．）] *)?(?:\[[ xX]\] +)?`) // i18n-ignore: CJK list numbering a task's checklist lines use, matched in its own text
var workerCriterionMarkup = lazyre.New("(`+[^`]+`+)|" + `\*\*([^*]+)\*\*|__([^_]+)__`)

const workerCriterionPunctuation = ".,;:!?…。，、；：！？" // i18n-ignore: CJK punctuation trimmed from criteria in the task's own words

// WorkerPromptCriteria removes criteria already supplied as checklist lines or longer clauses in the assignment.
// The supervisor keeps the original criteria and the worker sees the original wording of any remaining criteria.
func WorkerPromptCriteria(prompt, taskContext string, doneWhen []string) []string {
	if len(doneWhen) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var paragraphs []string
	for _, body := range []string{prompt, taskContext} {
		lines := strings.Split(body, "\n")
		for i, line := range lines {
			lines[i] = normalizeWorkerCriterionLine(line)
			seen[trimWorkerCriterion(lines[i])] = true
		}
		for paragraph := range strings.SplitSeq(strings.Join(lines, "\n"), "\n\n") {
			paragraphs = append(paragraphs, strings.Join(strings.Fields(paragraph), " "))
		}
	}
	var criteria []string
	for _, criterion := range doneWhen {
		normalized := trimWorkerCriterion(normalizeWorkerCriterionLine(criterion))
		if !seen[normalized] && !workerCriterionInParagraphs(normalized, paragraphs) {
			criteria = append(criteria, criterion)
		}
	}
	return criteria
}

func normalizeWorkerCriterionLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	text = workerChecklistMarker.ReplaceAllString(text, "")
	// Keep emphasis-like characters inside inline code literal.
	text = workerCriterionMarkup.ReplaceAllString(text, "$1$2$3")
	return strings.TrimSpace(strings.ReplaceAll(text, "`", ""))
}

func trimWorkerCriterion(text string) string {
	return strings.Trim(text, " \"'“”‘’"+workerCriterionPunctuation)
}

// workerCriterionInParagraphs checks longer criteria at clause boundaries so short phrases and partial clauses
// cannot erase a new requirement merely because they share words with the assignment.
func workerCriterionInParagraphs(criterion string, paragraphs []string) bool {
	if utf8.RuneCountInString(criterion) < 20 {
		return false
	}
	for _, paragraph := range paragraphs {
		for start := 0; start < len(paragraph); {
			index := strings.Index(paragraph[start:], criterion)
			if index < 0 {
				break
			}
			i := start + index
			start = i + len(criterion)
			before := strings.TrimSpace(paragraph[:i])
			after := strings.TrimSpace(paragraph[start:])
			left, _ := utf8.DecodeLastRuneInString(before)
			right, _ := utf8.DecodeRuneInString(after)
			if (before == "" || strings.ContainsRune(workerCriterionPunctuation, left)) &&
				(after == "" || strings.ContainsRune(workerCriterionPunctuation, right)) {
				return true
			}
		}
	}
	return false
}
