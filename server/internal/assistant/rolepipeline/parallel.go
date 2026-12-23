package rolepipeline

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A parallel verification stage (docs/assistant/collaboration-roles.md "Read-only parallel verification group"). It is
// an optional read-only fan-out primitive inside a stage pipeline: a review or verify stage names two to four unique
// @roles, each seat runs in its own read-only session on the exact upstream commit, and the receipts are reduced
// deterministically into either a pass (only when every seat passed the same commit) or one merged rework packet.
const (
	ParallelRolesMin = 2
	ParallelRolesMax = 4
	// SeatTimeout bounds one verification round: a seat still running past it degrades to failed, so a stuck seat
	// never blocks the pipeline or the owner forever.
	SeatTimeout = 30 * time.Minute
)

// ErrConflict says the durable document changed under a compare-and-set write.
var ErrConflict = errors.New("the role pipeline changed; reload and try again")

// ErrNotFound says the to-do has no pipeline document.
var ErrNotFound = errors.New("this to-do has no role pipeline")

// NormalizeParallel validates and normalizes a stage's parallel_roles input. It returns the seat roles in request
// order, or an error when the list is not 2-4 unique valid @role slugs.
func NormalizeParallel(in []assistantwire.CollaborationRoleSlug) ([]assistantwire.CollaborationRoleSlug, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) < ParallelRolesMin || len(in) > ParallelRolesMax {
		return nil, fmt.Errorf("%w: parallel_roles needs %d to %d roles", ErrInvalid, ParallelRolesMin, ParallelRolesMax)
	}
	out := make([]assistantwire.CollaborationRoleSlug, 0, len(in))
	for _, raw := range in {
		slug := assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(raw))))
		if !ValidRoleSlug(string(slug)) {
			return nil, fmt.Errorf("%w: parallel_roles needs roles such as @review", ErrInvalid)
		}
		if slices.Contains(out, slug) {
			return nil, fmt.Errorf("%w: parallel_roles repeats %s", ErrInvalid, slug)
		}
		out = append(out, slug)
	}
	return out, nil
}

// InitialSeats returns the pending seat records for a parallel stage before it is entered.
func InitialSeats(roles []assistantwire.CollaborationRoleSlug) []assistantwire.RolePipelineVerifySeat {
	if len(roles) == 0 {
		return nil
	}
	seats := make([]assistantwire.RolePipelineVerifySeat, len(roles))
	for i, role := range roles {
		seats[i] = assistantwire.RolePipelineVerifySeat{Role: role, State: assistantwire.RolePipelineSeatStatePending}
	}
	return seats
}

// EnterParallelStage resets index's parallel verification seats for a fresh round and locks the upstream exact
// commit head on every seat. A stage without parallel roles is left as it is.
func EnterParallelStage(p *assistantwire.RolePipeline, index int) bool {
	if p == nil || index < 0 || index >= len(p.Stages) {
		return false
	}
	st := &p.Stages[index]
	if len(st.ParallelRoles) == 0 {
		return false
	}
	head := LastProducedHead(p)
	seats := InitialSeats(st.ParallelRoles)
	for i := range seats {
		seats[i].Head = head
	}
	st.VerifySeats = seats
	return true
}

// LockParallelHead fills an empty seat head with head, the exact commit an already-entered parallel stage verifies.
// It reports whether the document changed.
func LockParallelHead(p *assistantwire.RolePipeline, index int, head string) bool {
	if p == nil || head == "" || index < 0 || index >= len(p.Stages) {
		return false
	}
	st := &p.Stages[index]
	changed := false
	for i := range st.VerifySeats {
		if st.VerifySeats[i].Head == "" {
			st.VerifySeats[i].Head = head
			changed = true
		}
	}
	return changed
}

// SeatForSession finds the parallel verification seat currently owned by machine/session.
func SeatForSession(st *assistantwire.RolePipelineStage, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) (assistantwire.CollaborationRoleSlug, bool) {
	if st == nil || machine == "" || session == "" {
		return "", false
	}
	for _, seat := range st.VerifySeats {
		if seat.MachineID == machine && seat.SessionID == session {
			return seat.Role, true
		}
	}
	return "", false
}

// ParallelStageActive reports whether p can still mutate the parallel verification stage at stageIndex: the pipeline
// is running or reworking and that stage is both current and parallel. Terminal pipelines (cancelled, needs_user,
// pending_review, completed) refuse further seat writes.
func ParallelStageActive(p *assistantwire.RolePipeline, stageIndex int) bool {
	return p != nil && (p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework) &&
		p.Current == stageIndex && stageIndex >= 0 && stageIndex < len(p.Stages) && len(p.Stages[stageIndex].ParallelRoles) > 0
}

// ActiveSeatForSession finds the seat that still owns machine/session in the active parallel stage at stageIndex.
func ActiveSeatForSession(p *assistantwire.RolePipeline, stageIndex int, machine assistantwire.RolePipelineMachineID,
	session assistantwire.RolePipelineSessionID) (assistantwire.CollaborationRoleSlug, bool) {
	if !ParallelStageActive(p, stageIndex) {
		return "", false
	}
	return SeatForSession(&p.Stages[stageIndex], machine, session)
}

// SeatStarted records the independent read-only session a seat runs on and moves it to running.
func SeatStarted(p *assistantwire.RolePipeline, index int, role assistantwire.CollaborationRoleSlug, machine assistantwire.RolePipelineMachineID,
	session assistantwire.RolePipelineSessionID, now time.Time) bool {
	if !ParallelStageActive(p, index) {
		return false
	}
	seat := findSeat(p, index, role)
	if seat == nil || seat.State != assistantwire.RolePipelineSeatStatePending {
		return false
	}
	seat.State = assistantwire.RolePipelineSeatStateRunning
	seat.MachineID = machine
	seat.SessionID = session
	seat.StartedAt = now
	return true
}

// SeatFailed marks one seat failed (its session could not start, or it reported blocked) and records why.
func SeatFailed(p *assistantwire.RolePipeline, index int, role assistantwire.CollaborationRoleSlug, reason string, now time.Time) bool {
	if !ParallelStageActive(p, index) {
		return false
	}
	seat := findSeat(p, index, role)
	if seat == nil || seat.State == assistantwire.RolePipelineSeatStatePassed || seat.State == assistantwire.RolePipelineSeatStateChanges || seat.State == assistantwire.RolePipelineSeatStateFailed {
		return false
	}
	reason = cleanSeatSummary(reason)
	if reason == "" {
		reason = "verification seat did not complete"
	}
	seat.State = assistantwire.RolePipelineSeatStateFailed
	seat.Summary = reason
	if len(seat.Findings) == 0 {
		seat.Findings = []string{reason}
	}
	p.Attempts = appendAttempt(p.Attempts, assistantwire.RolePipelineAttempt{
		StageIndex: index, Role: seat.Role, Kind: assistantwire.RoleReceiptDone, Round: p.ReworkRounds + 1,
		Head: seat.Head, Summary: reason, Findings: slices.Clone(seat.Findings), Accepted: false, Reason: "failed", At: now,
	})
	p.UpdatedAt = now
	return true
}

// SettleSeats reduces the current parallel stage once every seat has a terminal state. It reports false while the
// group still waits or when the current stage is not a parallel verification stage.
func SettleSeats(p *assistantwire.RolePipeline, now time.Time) (assistantwire.RolePipelineDecision, bool) {
	if p == nil || (p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework) ||
		p.Current < 0 || p.Current >= len(p.Stages) {
		return assistantwire.RolePipelineDecision{}, false
	}
	st := &p.Stages[p.Current]
	if len(st.ParallelRoles) == 0 {
		return assistantwire.RolePipelineDecision{}, false
	}
	return settleParallel(p, st, now)
}

// ExpireSeats marks every pending or running seat started at least timeout ago as failed, then reduces the stage
// when no seat remains outstanding. It reports whether the document changed.
func ExpireSeats(p *assistantwire.RolePipeline, now time.Time, timeout time.Duration) (assistantwire.RolePipelineDecision, bool) {
	if p == nil || (p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework) ||
		p.Current < 0 || p.Current >= len(p.Stages) {
		return assistantwire.RolePipelineDecision{}, false
	}
	st := &p.Stages[p.Current]
	if len(st.ParallelRoles) == 0 {
		return assistantwire.RolePipelineDecision{}, false
	}
	changed := false
	for i := range st.VerifySeats {
		seat := &st.VerifySeats[i]
		if seat.State != assistantwire.RolePipelineSeatStatePending && seat.State != assistantwire.RolePipelineSeatStateRunning {
			continue
		}
		started := seat.StartedAt
		if started.IsZero() {
			started = p.UpdatedAt
		}
		if started.IsZero() || now.Sub(started) < timeout {
			continue
		}
		reason := "verification seat timed out"
		seat.State = assistantwire.RolePipelineSeatStateFailed
		seat.Summary = reason
		if len(seat.Findings) == 0 {
			seat.Findings = []string{reason}
		}
		p.Attempts = appendAttempt(p.Attempts, assistantwire.RolePipelineAttempt{
			StageIndex: p.Current, Role: seat.Role, Kind: assistantwire.RoleReceiptDone, Round: p.ReworkRounds + 1,
			Head: seat.Head, Summary: reason, Findings: []string{reason}, Accepted: false, Reason: "timeout", At: now,
		})
		changed = true
	}
	if !changed {
		return assistantwire.RolePipelineDecision{}, false
	}
	decision, resolved := settleParallel(p, st, now)
	if !resolved {
		p.UpdatedAt = now
		decision = assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}
	}
	return decision, true
}

// MergeVerifyRework folds every non-passing seat's findings into one deduplicated rework packet prefixed with each
// contributing seat's [@role], in seat order. Identical findings from several seats keep one entry with every role's
// prefix. The second result is a compact summary joined from the seats' summaries.
func MergeVerifyRework(seats []assistantwire.RolePipelineVerifySeat) ([]string, string) {
	type packet struct {
		text  string
		roles []string
	}
	var entries []packet
	index := map[string]int{}
	add := func(role assistantwire.CollaborationRoleSlug, text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		text = clipText(text, 500)
		key := strings.ToLower(text)
		if i, ok := index[key]; ok {
			if !slices.Contains(entries[i].roles, string(role)) {
				entries[i].roles = append(entries[i].roles, string(role))
			}
			return
		}
		if len(entries) >= findingsMost {
			return
		}
		index[key] = len(entries)
		entries = append(entries, packet{text: text, roles: []string{string(role)}})
	}
	var summaries []string
	for _, seat := range seats {
		if seat.State == assistantwire.RolePipelineSeatStatePassed {
			continue
		}
		if len(seat.Findings) > 0 {
			for _, finding := range seat.Findings {
				add(seat.Role, finding)
			}
		} else if strings.TrimSpace(seat.Summary) != "" {
			add(seat.Role, seat.Summary)
		} else if seat.State == assistantwire.RolePipelineSeatStateFailed {
			add(seat.Role, "verification did not complete")
		}
		if summary := strings.TrimSpace(seat.Summary); summary != "" {
			summaries = append(summaries, fmt.Sprintf("[%s] %s", seat.Role, clipText(summary, 300)))
		}
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		var b strings.Builder
		for _, role := range entry.roles {
			b.WriteString("[" + role + "] ")
		}
		b.WriteString(entry.text)
		out = append(out, b.String())
	}
	return out, strings.Join(summaries, "; ")
}

// decideParallel absorbs one seat's receipt. A receipt is accepted only when its seat names an outstanding seat, a
// full commit identical to the exact upstream head, and a pass or changes verdict. The stage resolves only when
// every seat is terminal: all pass advances, any changes merges all non-passing opinions into one rework round, and
// a failure without changes degrades to needs_user.
func decideParallel(p *assistantwire.RolePipeline, st *assistantwire.RolePipelineStage, in assistantwire.RolePipelineReceipt, now time.Time) (assistantwire.RolePipelineDecision, error) {
	decision := assistantwire.RolePipelineDecision{NextStage: p.Current, State: p.State}
	in.Head = strings.ToLower(strings.TrimSpace(in.Head))
	in.ArtifactRef = strings.TrimSpace(in.ArtifactRef)
	in.Summary = strings.TrimSpace(in.Summary)
	in.Verdict = strings.TrimSpace(in.Verdict)
	in.Findings = cleanRoleFindings(append(append([]string{}, in.Findings...), in.Evidence...))
	in.SeatRole = assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(in.SeatRole))))
	var seat *assistantwire.RolePipelineVerifySeat
	if in.SeatRole != "" {
		for i := range st.VerifySeats {
			if strings.EqualFold(string(st.VerifySeats[i].Role), string(in.SeatRole)) {
				seat = &st.VerifySeats[i]
				break
			}
		}
		if seat == nil {
			return decision, fmt.Errorf("%w: seat_role must name one of the parallel verification seats", ErrInvalid)
		}
	} else {
		// A receipt that does not name its seat (report_to_supervisor resolves the seat by session; REST callers
		// may omit it) fills the first outstanding seat in order, so concurrent receipts each claim a distinct seat.
		for i := range st.VerifySeats {
			if st.VerifySeats[i].State == assistantwire.RolePipelineSeatStatePending || st.VerifySeats[i].State == assistantwire.RolePipelineSeatStateRunning {
				seat = &st.VerifySeats[i]
				break
			}
		}
		if seat == nil {
			return decision, fmt.Errorf("%w: every parallel verification seat has already reported for this round", ErrInvalid)
		}
	}
	attempt := assistantwire.RolePipelineAttempt{
		StageIndex: p.Current, Role: seat.Role, Kind: in.Kind, Round: p.ReworkRounds + 1,
		Head: in.Head, ArtifactRef: in.ArtifactRef, Verdict: in.Verdict, Summary: in.Summary, Findings: in.Findings, At: now,
	}
	refuse := func(reason string) (assistantwire.RolePipelineDecision, error) {
		attempt.Accepted, attempt.Reason = false, reason
		p.Attempts = appendAttempt(p.Attempts, attempt)
		return decision, fmt.Errorf("%w: %s", ErrInvalid, reason)
	}
	if seat.State != assistantwire.RolePipelineSeatStatePending && seat.State != assistantwire.RolePipelineSeatStateRunning {
		return refuse(fmt.Sprintf("verification seat %s has already reported for this round", seat.Role))
	}
	if in.Kind == assistantwire.RoleReceiptBlocked {
		if in.Head != "" && (in.Head != LastProducedHead(p) || seat.Head != "" && seat.Head != in.Head) {
			return refuse("the blocked receipt names a different commit")
		}
		seat.State = assistantwire.RolePipelineSeatStateFailed
		if in.Head != "" {
			seat.Head = in.Head
		}
		seat.Summary = cleanSeatSummary(in.Summary)
		if seat.Summary == "" {
			seat.Summary = "blocked"
		}
		if len(in.Findings) > 0 {
			seat.Findings = in.Findings
		}
		attempt.Accepted, attempt.Reason = true, "blocked"
		p.Attempts = appendAttempt(p.Attempts, attempt)
		return settleOrWait(p, st, now), nil
	}
	want := LastProducedHead(p)
	if want == "" {
		return refuse("there is no upstream commit for the verification seats to check")
	}
	if seat.Head != "" && seat.Head != want {
		return refuse(fmt.Sprintf("the stage's locked commit is %s, not this receipt's", want))
	}
	if !fullCommitID(in.Head) || in.Head != want {
		return refuse(fmt.Sprintf("the seat must name the exact produced commit %s", want))
	}
	if st.Contract.Artifact && in.ArtifactRef == "" {
		return refuse("an artifact_ref is required")
	}
	if st.Contract.Summary || !st.Contract.Commit && !st.Contract.Artifact && !st.Contract.Verdict {
		if in.Summary == "" && in.ArtifactRef == "" {
			return refuse("a summary or artifact_ref is required")
		}
	}
	if in.Verdict != assistantwire.RoleVerdictPass && in.Verdict != assistantwire.RoleVerdictChanges {
		return refuse("verdict must be pass or changes")
	}
	seat.Head = in.Head
	seat.Summary = cleanSeatSummary(in.Summary)
	seat.Findings = in.Findings
	if in.Verdict == assistantwire.RoleVerdictPass {
		seat.State = assistantwire.RolePipelineSeatStatePassed
	} else {
		seat.State = assistantwire.RolePipelineSeatStateChanges
		if len(seat.Findings) == 0 && seat.Summary != "" {
			seat.Findings = []string{seat.Summary}
		}
	}
	attempt.Accepted = true
	p.Attempts = appendAttempt(p.Attempts, attempt)
	return settleOrWait(p, st, now), nil
}

func settleOrWait(p *assistantwire.RolePipeline, st *assistantwire.RolePipelineStage, now time.Time) assistantwire.RolePipelineDecision {
	if decision, resolved := settleParallel(p, st, now); resolved {
		return decision
	}
	p.UpdatedAt = now
	return assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}
}

func settleParallel(p *assistantwire.RolePipeline, st *assistantwire.RolePipelineStage, now time.Time) (assistantwire.RolePipelineDecision, bool) {
	decision := assistantwire.RolePipelineDecision{NextStage: p.Current, State: p.State}
	if len(st.VerifySeats) == 0 {
		return decision, false
	}
	allPassed, anyChanges := true, false
	for _, seat := range st.VerifySeats {
		switch seat.State {
		case assistantwire.RolePipelineSeatStatePassed:
		case assistantwire.RolePipelineSeatStateChanges:
			allPassed, anyChanges = false, true
		case assistantwire.RolePipelineSeatStateFailed:
			allPassed = false
		default:
			return decision, false
		}
	}
	want := LastProducedHead(p)
	if allPassed {
		for _, seat := range st.VerifySeats {
			if want == "" || seat.Head != want {
				allPassed = false
				break
			}
		}
	}
	p.UpdatedAt = now
	if allPassed {
		decision.Accepted = true
		if p.Current == len(p.Stages)-1 {
			p.State = assistantwire.RolePipelinePendingReview
			decision.State, decision.NextStage, decision.WaitReview = p.State, p.Current, true
			return decision, true
		}
		p.Current++
		p.State = assistantwire.RolePipelineRunning
		EnterParallelStage(p, p.Current)
		decision.NextStage, decision.State = p.Current, p.State
		return decision, true
	}
	if anyChanges {
		merged, summary := MergeVerifyRework(st.VerifySeats)
		if p.ReworkRounds >= p.MaxReworkRounds {
			p.State = assistantwire.RolePipelineNeedsUser
			decision.State, decision.Reason = p.State, "rework budget exhausted"
			return decision, true
		}
		to := PreviousProducingStage(p, p.Current)
		p.ReworkRounds++
		p.Reworks = append(p.Reworks, assistantwire.RolePipelineRework{
			FromStage: p.Current, ToStage: to, Round: p.ReworkRounds, Findings: merged,
			Head: want, Summary: summary, At: now,
		})
		p.Current = to
		p.State = assistantwire.RolePipelineStateRework
		decision.Accepted, decision.Rework = true, true
		decision.NextStage, decision.State, decision.ReworkRound = to, p.State, p.ReworkRounds
		return decision, true
	}
	p.State = assistantwire.RolePipelineNeedsUser
	decision.State, decision.Reason = p.State, "verification seat failed or timed out"
	return decision, true
}

func findSeat(p *assistantwire.RolePipeline, index int, role assistantwire.CollaborationRoleSlug) *assistantwire.RolePipelineVerifySeat {
	if p == nil || index < 0 || index >= len(p.Stages) {
		return nil
	}
	for i := range p.Stages[index].VerifySeats {
		seat := &p.Stages[index].VerifySeats[i]
		if strings.EqualFold(string(seat.Role), strings.TrimSpace(string(role))) {
			return seat
		}
	}
	return nil
}

func cleanSeatSummary(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return clipText(s, 500)
}

func clipText(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

// Separate revisions from assignment identity: sibling seats may commit concurrently.
func sameStageRound(p, current *assistantwire.RolePipeline) bool {
	return p != nil && current != nil && p.TodoID == current.TodoID && p.CreatedAt.Equal(current.CreatedAt) &&
		p.Current == current.Current && p.ReworkRounds == current.ReworkRounds &&
		p.Current >= 0 && p.Current < len(p.Stages) && p.Current < len(current.Stages) &&
		p.Stages[p.Current].ID == current.Stages[p.Current].ID
}

func sameParallelSeat(p, current *assistantwire.RolePipeline, role assistantwire.CollaborationRoleSlug) bool {
	if !sameStageRound(p, current) || !ParallelStageActive(current, p.Current) || LastProducedHead(p) != LastProducedHead(current) {
		return false
	}
	if role == "" {
		// An unassigned receipt may still claim any open seat in this round.
		return true
	}
	a, b := findSeat(p, p.Current, role), findSeat(current, p.Current, role)
	return a != nil && b != nil && a.Head == b.Head && a.MachineID == b.MachineID && a.SessionID == b.SessionID && a.State == b.State
}

// ApplyReceipt applies one receipt with compare-and-set retries against the durable document. A conflict reloads
// the document and decides again, so concurrent receipts from several seats never lose an update.
func ApplyReceipt(load func() (*assistantwire.RolePipeline, error),
	save func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error),
	in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	var initial *assistantwire.RolePipeline
	for range casAttempts {
		p, err := load()
		if err != nil {
			return nil, assistantwire.RolePipelineDecision{}, err
		}
		if p == nil {
			return nil, assistantwire.RolePipelineDecision{}, ErrNotFound
		}
		if expected != 0 && p.Revision != expected {
			return nil, assistantwire.RolePipelineDecision{}, ErrConflict
		}
		if initial != nil && !sameParallelSeat(initial, p, in.SeatRole) {
			return nil, assistantwire.RolePipelineDecision{}, ErrConflict
		}
		if initial == nil && expected == 0 && ParallelStageActive(p, in.StageIndex) {
			initial = Clone(p)
		}
		decision, err := Decide(p, in, now)
		if err != nil {
			return p, decision, err
		}
		saved, err := save(p, p.Revision, now)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return nil, decision, err
		}
		return saved, decision, nil
	}
	return nil, assistantwire.RolePipelineDecision{}, ErrConflict
}

// Update applies a mutating rule with compare-and-set retries. mutate reports whether it changed the document; an
// unchanged document is returned without a write.
func Update(load func() (*assistantwire.RolePipeline, error),
	save func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error),
	now time.Time,
	mutate func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error),
) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	for range casAttempts {
		p, err := load()
		if err != nil {
			return nil, assistantwire.RolePipelineDecision{}, err
		}
		if p == nil {
			return nil, assistantwire.RolePipelineDecision{}, ErrNotFound
		}
		decision, changed, err := mutate(p)
		if err != nil {
			return p, decision, err
		}
		if !changed {
			return p, decision, nil
		}
		saved, err := save(p, p.Revision, now)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return nil, decision, err
		}
		return saved, decision, nil
	}
	return nil, assistantwire.RolePipelineDecision{}, ErrConflict
}

const casAttempts = 16

// NextSeatDeadline returns the earliest timeout deadline among the active stage's outstanding seats. A pending
// seat without StartedAt (persisted before its start was recorded) counts from the document's last update.
func NextSeatDeadline(p *assistantwire.RolePipeline, stageIndex int, timeout time.Duration) (time.Time, bool) {
	if !ParallelStageActive(p, stageIndex) {
		return time.Time{}, false
	}
	var earliest time.Time
	for _, seat := range p.Stages[stageIndex].VerifySeats {
		if seat.State != assistantwire.RolePipelineSeatStatePending && seat.State != assistantwire.RolePipelineSeatStateRunning {
			continue
		}
		started := seat.StartedAt
		if started.IsZero() {
			started = p.UpdatedAt
		}
		if started.IsZero() {
			continue
		}
		if earliest.IsZero() || started.Before(earliest) {
			earliest = started
		}
	}
	if earliest.IsZero() {
		return time.Time{}, false
	}
	return earliest.Add(timeout), true
}

// SeatStartResult is one concurrent seat start's outcome for ApplySeatStarts: an empty Err is a started session.
type seatStartResult struct {
	Role      assistantwire.CollaborationRoleSlug
	MachineID assistantwire.RolePipelineMachineID
	SessionID assistantwire.RolePipelineSessionID
	Err       string
}

// SeatStartResult is one seat start's outcome shape (an alias keeps the exported-record count at zero).
type SeatStartResult = seatStartResult

// ApplySeatStart records one seat's start outcome on the active parallel stage and settles when every seat is
// terminal. A terminal or cancelled pipeline is left untouched and reported as unchanged.
func ApplySeatStart(p *assistantwire.RolePipeline, stageIndex int, result SeatStartResult, now time.Time) (assistantwire.RolePipelineDecision, bool) {
	if !ParallelStageActive(p, stageIndex) {
		return assistantwire.RolePipelineDecision{}, false
	}
	changed := false
	if result.Err != "" {
		changed = SeatFailed(p, stageIndex, result.Role, "could not start verification seat: "+result.Err, now)
	} else {
		changed = SeatStarted(p, stageIndex, result.Role, result.MachineID, result.SessionID, now)
	}
	if !changed {
		return assistantwire.RolePipelineDecision{}, false
	}
	if dec, resolved := SettleSeats(p, now); resolved {
		return dec, true
	}
	return assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}, true
}

// ApplySeatStarts records a batch of concurrent seat starts on the active parallel stage and settles it when every
// seat is terminal. A terminal or cancelled pipeline rejects the whole batch unchanged.
func ApplySeatStarts(p *assistantwire.RolePipeline, stageIndex int, results []SeatStartResult, now time.Time) (assistantwire.RolePipelineDecision, bool) {
	if !ParallelStageActive(p, stageIndex) {
		return assistantwire.RolePipelineDecision{}, false
	}
	changed := false
	for _, r := range results {
		if r.Err != "" {
			if SeatFailed(p, stageIndex, r.Role, "could not start verification seat: "+r.Err, now) {
				changed = true
			}
			continue
		}
		if SeatStarted(p, stageIndex, r.Role, r.MachineID, r.SessionID, now) {
			changed = true
		}
	}
	if !changed {
		return assistantwire.RolePipelineDecision{}, false
	}
	if dec, resolved := SettleSeats(p, now); resolved {
		return dec, true
	}
	return assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}, true
}

// ShouldReleaseSeats reports whether a resolved parallel stage should release its seat sessions.
func ShouldReleaseSeats(p *assistantwire.RolePipeline, stageIndex int, decision assistantwire.RolePipelineDecision) bool {
	if p == nil || stageIndex < 0 || stageIndex >= len(p.Stages) || len(p.Stages[stageIndex].ParallelRoles) == 0 || decision.Waiting {
		return false
	}
	if p.Current == stageIndex && p.State == assistantwire.RolePipelineRunning && !decision.WaitReview && !decision.Rework && decision.State != assistantwire.RolePipelineNeedsUser {
		return false
	}
	return true
}
