package rolepipeline

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ErrInvalid is the family every invalid pipeline request or receipt belongs to.
var ErrInvalid = errors.New("the role pipeline is not valid")

const (
	stagesMost   = 6
	reworksMost  = 10
	promptMost   = 2000
	findingsMost = 12
	// BodyMost bounds one request body or one personal Agent reply.
	BodyMost = 64 << 10
)

// ValidRoleSlug reports whether role names a collaboration role: "@" then a /model-roles handle, one to 24
// lowercase letters, digits, underscores or hyphens (settings.ValidTierName). Every role the collaboration catalog
// projects therefore passes pipeline validation, while a handle spaces or punctuation make cannot.
func ValidRoleSlug(role string) bool {
	handle, ok := strings.CutPrefix(role, "@")
	if !ok || len(handle) == 0 || len(handle) > 24 {
		return false
	}
	for i := 0; i < len(handle); i++ {
		c := handle[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// Normalize validates a creation request into the ready document. Stage kinds may be any of the six capabilities;
// the role's metadata supplies its kinds, runtime, readonly ceiling, worktree support and default contract when the
// request omits them. One to six stages are allowed, with no special final review requirement. An implement stage
// takes a worktree when its role supports one unless the role opts out through pipeline_worktree=false.
func Normalize(todoID string, title string, in assistantwire.RolePipelineStartRequest, maxRework int, now time.Time, roles []assistantwire.CollaborationRole) (*assistantwire.RolePipeline, error) {
	if len(in.Stages) == 0 || len(in.Stages) > stagesMost {
		return nil, fmt.Errorf("%w: give between 1 and %d stages", ErrInvalid, stagesMost)
	}
	stages := make([]assistantwire.RolePipelineStage, 0, len(in.Stages))
	for i, st := range in.Stages {
		pos := i + 1
		parallelRoles, err := NormalizeParallel(st.ParallelRoles)
		if err != nil {
			return nil, fmt.Errorf("stage %d: %w", pos, err)
		}
		st.ParallelRoles = parallelRoles
		if len(st.ParallelRoles) > 0 && strings.TrimSpace(string(st.Role)) == "" {
			st.Role = st.ParallelRoles[0]
		}
		st.Role = assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(st.Role))))
		if !ValidRoleSlug(string(st.Role)) {
			return nil, fmt.Errorf("%w: stage %d needs a role such as @dev", ErrInvalid, pos)
		}
		role, known := Find(roles, string(st.Role))
		if !known {
			return nil, fmt.Errorf("%w: stage %d role %s is not in the configured collaboration roles", ErrInvalid, pos, st.Role)
		}
		kind := strings.TrimSpace(string(st.Kind))
		if kind == "" {
			kind = string(role.Kind)
		}
		if kind == "" {
			kind = role.Capability
		}
		if kind == "" {
			kind = assistantwire.RoleStageCustom
		}
		if !ValidKind(kind) {
			return nil, fmt.Errorf("%w: stage %d kind must be investigate, design, implement, verify, review or custom", ErrInvalid, pos)
		}
		st.Kind = assistantwire.RolePipelineStageKind(kind)
		parallel := len(st.ParallelRoles) > 0
		if parallel {
			for _, slug := range st.ParallelRoles {
				if _, known := Find(roles, string(slug)); !known {
					return nil, fmt.Errorf("%w: stage %d parallel role %s is not in the configured collaboration roles", ErrInvalid, pos, slug)
				}
			}
			if kind != assistantwire.RoleStageReview && kind != assistantwire.RoleStageVerify {
				return nil, fmt.Errorf("%w: stage %d parallel_roles is only allowed on a review or verify stage", ErrInvalid, pos)
			}
			if st.Worktree {
				return nil, fmt.Errorf("%w: stage %d parallel verification is read-only and cannot use a worktree", ErrInvalid, pos)
			}
			st.ReadOnly, st.Worktree = true, false
		}
		if role.ReadOnly || kind == assistantwire.RoleStageReview || kind == assistantwire.RoleStageVerify {
			if st.Worktree || kind == assistantwire.RoleStageImplement {
				return nil, fmt.Errorf("%w: stage %d role %s is read-only and cannot write in a worktree", ErrInvalid, pos, st.Role)
			}
			st.ReadOnly, st.Worktree = true, false
		} else if st.Worktree && !role.Worktree {
			return nil, fmt.Errorf("%w: stage %d role %s does not support a worktree", ErrInvalid, pos, st.Role)
		}
		if st.ReadOnly && (st.Worktree || kind == assistantwire.RoleStageImplement) {
			return nil, fmt.Errorf("%w: stage %d is read-only and cannot write", ErrInvalid, pos)
		}
		if kind == assistantwire.RoleStageImplement && !st.ReadOnly && role.Worktree {
			st.Worktree = true
		}
		if st.ID == "" {
			st.ID = assistantwire.RolePipelineStageID(fmt.Sprintf("stage-%d-%s", pos, kind))
		}
		st.Prompt = strings.TrimSpace(st.Prompt)
		if st.Prompt == "" {
			return nil, fmt.Errorf("%w: stage %d needs a prompt", ErrInvalid, pos)
		}
		if len([]rune(st.Prompt)) > promptMost {
			return nil, fmt.Errorf("%w: stage %d prompt is too long", ErrInvalid, pos)
		}
		if ContractIsZero(st.Contract) {
			if !ContractIsZero(role.DefaultContract) {
				st.Contract = role.DefaultContract
			} else {
				st.Contract = ContractForKind(kind)
			}
		}
		if kind == assistantwire.RoleStageReview || kind == assistantwire.RoleStageVerify {
			st.Contract.Verdict = true
		}
		if parallel {
			st.Contract.Commit = true
			st.VerifySeats = InitialSeats(st.ParallelRoles)
		} else {
			st.VerifySeats = nil
		}
		if st.PersonalAgent != nil {
			if parallel {
				return nil, fmt.Errorf("%w: stage %d cannot assign a personal Agent to a parallel verification group", ErrInvalid, pos)
			}
			if st.Worktree || st.PersonalAgent.AccountID == "" {
				return nil, fmt.Errorf("%w: stage %d needs a personal Agent account and cannot require a local worktree", ErrInvalid, pos)
			}
			st.Launcher, st.Runtime, st.Model = "", "", ""
			stages = append(stages, st)
			continue
		}
		if st.Launcher == "" {
			st.Launcher = role.Launcher
		}
		if st.Runtime == "" {
			st.Runtime = role.Runtime
		}
		if st.Model == "" {
			st.Model = role.Model
		}
		stages = append(stages, st)
	}
	for i, st := range stages {
		if len(st.ParallelRoles) == 0 {
			continue
		}
		produced := false
		for j := 0; j < i; j++ {
			if stages[j].Contract.Commit && !stages[j].Contract.Verdict {
				produced = true
				break
			}
		}
		if !produced {
			return nil, fmt.Errorf("%w: stage %d parallel_roles needs an earlier commit-producing stage", ErrInvalid, i+1)
		}
	}
	rounds := maxRework
	if in.MaxReworkRounds != nil {
		rounds = *in.MaxReworkRounds
	}
	if rounds < 0 || rounds > reworksMost {
		return nil, fmt.Errorf("%w: max_rework_rounds must be 0 to %d", ErrInvalid, reworksMost)
	}
	return &assistantwire.RolePipeline{
		TodoID: assistantwire.RolePipelineTodoID(todoID), Title: title, Stages: stages, MaxReworkRounds: rounds,
		State: assistantwire.RolePipelineRunning, Current: 0, CreatedAt: now, UpdatedAt: now,
	}, nil
}

// Decide is the pure progression rule: contract, then pass, rework or wait. It appends the attempt and returns what
// changed; a refused receipt (a bad stage, a commit that is not the one reviewed) leaves the document untouched and
// says why.
func Decide(p *assistantwire.RolePipeline, in assistantwire.RolePipelineReceipt, now time.Time) (assistantwire.RolePipelineDecision, error) {
	decision := assistantwire.RolePipelineDecision{NextStage: p.Current, State: p.State}
	if p.Delivery != nil {
		return decision, ErrConflict
	}
	if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework {
		return decision, fmt.Errorf("%w: the pipeline is %s", ErrInvalid, p.State)
	}
	if in.StageIndex != p.Current {
		return decision, fmt.Errorf("%w: stage_index must be the current stage %d", ErrInvalid, p.Current)
	}
	if in.Kind != assistantwire.RoleReceiptDone && in.Kind != assistantwire.RoleReceiptBlocked {
		return decision, fmt.Errorf("%w: kind must be done or blocked", ErrInvalid)
	}
	if len(p.Stages[p.Current].ParallelRoles) > 0 {
		return decideParallel(p, &p.Stages[p.Current], in, now)
	}
	stage := p.Stages[p.Current]
	in.Head = strings.ToLower(strings.TrimSpace(in.Head))
	in.ArtifactRef = strings.TrimSpace(in.ArtifactRef)
	in.Verdict = strings.TrimSpace(in.Verdict)
	in.Summary = strings.TrimSpace(in.Summary)
	in.Findings = cleanRoleFindings(in.Findings)
	attempt := assistantwire.RolePipelineAttempt{
		StageIndex: p.Current, Role: stage.Role, Kind: in.Kind, Round: p.ReworkRounds + 1,
		Head: in.Head, ArtifactRef: in.ArtifactRef, Verdict: in.Verdict, Summary: in.Summary,
		Findings: in.Findings, At: now,
	}
	if p.PersonalTurn != nil {
		attempt.PersonalSession = p.PersonalTurn.SessionKey
		p.PersonalTurn = nil
	}
	refuse := func(reason string) (assistantwire.RolePipelineDecision, error) {
		attempt.Accepted, attempt.Reason = false, reason
		p.Attempts = appendAttempt(p.Attempts, attempt)
		return decision, fmt.Errorf("%w: %s", ErrInvalid, reason)
	}
	if in.Kind == assistantwire.RoleReceiptBlocked {
		attempt.Accepted, attempt.Reason = false, "blocked"
		p.Attempts = appendAttempt(p.Attempts, attempt)
		p.State = assistantwire.RolePipelineNeedsUser
		p.UpdatedAt = now
		decision.State, decision.Reason = p.State, "blocked"
		return decision, nil
	}
	if stage.Contract.Commit {
		if !fullCommitID(in.Head) {
			return refuse("a full commit head (40 or 64 hex characters) is required")
		}
		if stage.Contract.Verdict {
			want := LastProducedHead(p)
			if want != "" && want != in.Head {
				return refuse(fmt.Sprintf("the stage must name the exact produced commit %s", want))
			}
		}
	}
	if stage.Contract.Artifact && in.ArtifactRef == "" {
		return refuse("an artifact_ref is required")
	}
	if stage.Contract.Summary || !stage.Contract.Commit && !stage.Contract.Artifact && !stage.Contract.Verdict {
		if in.Summary == "" && in.ArtifactRef == "" {
			return refuse("a summary or artifact_ref is required")
		}
	}
	if stage.Contract.Verdict {
		if in.Verdict != assistantwire.RoleVerdictPass && in.Verdict != assistantwire.RoleVerdictChanges {
			return refuse("verdict must be pass or changes")
		}
	}
	if stage.Contract.Verdict && in.Verdict == assistantwire.RoleVerdictChanges {
		attempt.Accepted = true
		if p.ReworkRounds >= p.MaxReworkRounds {
			attempt.Reason = "rework budget exhausted"
			p.Attempts = appendAttempt(p.Attempts, attempt)
			p.State = assistantwire.RolePipelineNeedsUser
			p.UpdatedAt = now
			decision.State, decision.Reason = p.State, attempt.Reason
			return decision, nil
		}
		to := -1
		if in.ReworkToStage != nil {
			if *in.ReworkToStage < 0 || *in.ReworkToStage >= p.Current {
				return refuse("rework_to_stage must name an earlier stage")
			}
			to = *in.ReworkToStage
		}
		if to < 0 {
			to = PreviousProducingStage(p, p.Current)
		}
		p.ReworkRounds++
		p.Reworks = append(p.Reworks, assistantwire.RolePipelineRework{
			FromStage: p.Current, ToStage: to, Round: p.ReworkRounds, Findings: in.Findings,
			Head: in.Head, ArtifactRef: in.ArtifactRef, Summary: in.Summary, At: now,
		})
		p.Current = to
		p.State = assistantwire.RolePipelineStateRework
		EnterParallelStage(p, to)
		p.Attempts = appendAttempt(p.Attempts, attempt)
		p.UpdatedAt = now
		decision.Accepted, decision.Rework, decision.NextStage = true, true, to
		decision.State, decision.ReworkRound = p.State, p.ReworkRounds
		return decision, nil
	}
	// Passed this stage.
	attempt.Accepted = true
	p.Attempts = appendAttempt(p.Attempts, attempt)
	if stage.Contract.Commit && !stage.Contract.Verdict {
		p.StageHeads = ensureStageHeads(p.StageHeads, len(p.Stages))
		p.StageHeads[p.Current] = in.Head
	}
	p.UpdatedAt = now
	decision.Accepted = true
	if p.Current == len(p.Stages)-1 {
		p.State = assistantwire.RolePipelinePendingReview
		decision.State, decision.WaitReview, decision.NextStage = p.State, true, p.Current
		return decision, nil
	}
	p.Current++
	p.State = assistantwire.RolePipelineRunning
	EnterParallelStage(p, p.Current)
	decision.NextStage, decision.State = p.Current, p.State
	return decision, nil
}

func appendAttempt(list []assistantwire.RolePipelineAttempt, a assistantwire.RolePipelineAttempt) []assistantwire.RolePipelineAttempt {
	list = append(list, a)
	if len(list) > 40 {
		list = list[len(list)-40:]
	}
	return list
}

func ensureStageHeads(heads []string, n int) []string {
	if len(heads) >= n {
		return heads
	}
	return append(heads, make([]string, n-len(heads))...)
}

// LastProducedHead is the newest accepted commit from a stage that produces one (commit without a verdict). A
// reviewing or verifying stage may name only that commit.
func LastProducedHead(p *assistantwire.RolePipeline) string {
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if !a.Accepted || a.Head == "" || a.StageIndex >= len(p.Stages) {
			continue
		}
		st := p.Stages[a.StageIndex]
		if st.Contract.Commit && !st.Contract.Verdict {
			return a.Head
		}
	}
	for i := len(p.StageHeads) - 1; i >= 0; i-- {
		if i < len(p.Stages) && p.StageHeads[i] != "" && p.Stages[i].Contract.Commit && !p.Stages[i].Contract.Verdict {
			return p.StageHeads[i]
		}
	}
	return ""
}

// PrepareHotSwap validates a hot-swap request against the pipeline and roles and applies the stage's role change.
// It returns the stage index and previous role; changed is false for a no-op swap. The launch fields are resolved
// by the caller because they come from the live model catalog.
func PrepareHotSwap(p *assistantwire.RolePipeline, in assistantwire.RolePipelineHotSwapRequest, roles []assistantwire.CollaborationRole) (idx int, from assistantwire.CollaborationRoleSlug, changed bool, err error) {
	in.Role = assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(in.Role))))
	if !ValidRoleSlug(string(in.Role)) {
		return 0, "", false, fmt.Errorf("%w: role must be @name", ErrInvalid)
	}
	if p == nil {
		return 0, "", false, ErrNotFound
	}
	if p.Delivery != nil {
		return 0, "", false, ErrConflict
	}
	if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework && p.State != assistantwire.RolePipelineReady {
		return 0, "", false, fmt.Errorf("%w: the pipeline is %s", ErrInvalid, p.State)
	}
	idx = p.Current
	if in.StageIndex > 0 || (in.StageIndex == 0 && len(p.Stages) > 0 && p.Current == 0) {
		if in.StageIndex < 0 || in.StageIndex >= len(p.Stages) {
			return 0, "", false, fmt.Errorf("%w: stage_index is out of range", ErrInvalid)
		}
		idx = in.StageIndex
	}
	stage := &p.Stages[idx]
	if len(stage.ParallelRoles) > 0 {
		return 0, "", false, fmt.Errorf("%w: a parallel verification stage cannot be hot-swapped", ErrInvalid)
	}
	from = stage.Role
	role, known := Find(roles, string(in.Role))
	if !known {
		return 0, "", false, fmt.Errorf("%w: role %s is not in the configured collaboration roles", ErrInvalid, in.Role)
	}
	if role.ReadOnly && (stage.Worktree || stage.Kind == assistantwire.RoleStageImplement) {
		return 0, "", false, fmt.Errorf("%w: %s is read-only and cannot take over a writing stage", ErrInvalid, in.Role)
	}
	if stage.Worktree && !role.Worktree {
		return 0, "", false, fmt.Errorf("%w: %s does not support an isolated worktree", ErrInvalid, in.Role)
	}
	if strings.EqualFold(string(from), string(in.Role)) && in.Runtime == "" && in.Model == "" && in.Launcher == "" {
		return idx, from, false, nil
	}
	stage.Role = in.Role
	if role.ReadOnly {
		stage.ReadOnly, stage.Worktree = true, false
	}
	return idx, from, true, nil
}

// PreviousProducingStage is the stage a changes verdict returns to: the nearest earlier commit-producing stage, else
// the stage immediately before it (never below zero).
func PreviousProducingStage(p *assistantwire.RolePipeline, current int) int {
	for i := current - 1; i >= 0; i-- {
		st := p.Stages[i]
		if st.Contract.Commit && !st.Contract.Verdict {
			return i
		}
	}
	if current > 0 {
		return current - 1
	}
	return 0
}

func fullCommitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func cleanRoleFindings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, f := range in {
		f = strings.TrimSpace(f)
		if f == "" || slices.Contains(out, f) {
			continue
		}
		out = append(out, textfmt.Clip(f, 500))
		if len(out) == findingsMost {
			break
		}
	}
	return out
}
