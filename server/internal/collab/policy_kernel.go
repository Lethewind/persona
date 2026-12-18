package collab

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/collabport"
	"github.com/nwverse/persona/server/internal/collabwire"
)

// PolicyKernel defines the 5-hook extensible collaboration policy contract (#18605 section 2.3):
// Eligible, Schedule, BuildContext, Reduce, and ShouldStop. All candidate actions returned by a policy pass through
// the Engine's uniform membership, TurnPermit epoch, capability, and budget checks.
type PolicyKernel interface {
	Mode() collabwire.RunPolicyMode
	Eligible(policy collabwire.RunPolicy, members []collabwire.GroupMember) []collabwire.ParticipantID
	Schedule(run collabwire.GroupRun, members []collabwire.GroupMember, requested []collabwire.ParticipantID) []collabwire.ParticipantID
	BuildContext(group collabwire.Group, run collabwire.GroupRun, permit collabwire.TurnPermit, messages []collabwire.GroupMessage) collabwire.TurnContextPack
	Reduce(run collabwire.GroupRun, msg collabwire.GroupMessage, members []collabwire.GroupMember) collabwire.GroupRun
	ShouldStop(run collabwire.GroupRun, runMessages []collabwire.GroupMessage, now time.Time) (bool, collabwire.RunStopReason)
}

func defaultPolicyRegistry() map[collabwire.RunPolicyMode]PolicyKernel {
	return map[collabwire.RunPolicyMode]PolicyKernel{
		collabwire.RunPolicyModeLinear:      linearPolicyKernel{},
		collabwire.RunPolicyModeRoundtable:  roundtablePolicyKernel{},
		collabwire.RunPolicyModeReviewPanel: reviewPanelPolicyKernel{},
		collabwire.RunPolicyModeDebate:      stubPolicyKernel{mode: collabwire.RunPolicyModeDebate},
		collabwire.RunPolicyModePipeline:    stubPolicyKernel{mode: collabwire.RunPolicyModePipeline},
	}
}

// requiresOwnerDraftRelay reports whether member is an Ensemble personal agent lacking structured reply correlation or
// safe non-impersonating send capability, requiring owner-confirmed draft relay (#18605 section 1). The rule lives in
// collabport so the manager's Feishu seat preview shares the scheduler's exact predicate.
func requiresOwnerDraftRelay(m collabwire.GroupMember) bool {
	return collabport.RequiresOwnerDraftRelay(m)
}

func isAutonomousAgent(m collabwire.GroupMember) bool {
	if m.Kind == collabwire.ParticipantKindHuman || m.Role == collabwire.GroupMemberRoleObserver {
		return false
	}
	return !requiresOwnerDraftRelay(m)
}

func buildScopedTurnContext(group collabwire.Group, run collabwire.GroupRun, permit collabwire.TurnPermit, messages []collabwire.GroupMessage) collabwire.TurnContextPack {
	const maxContextMessages = 40
	var visible []collabwire.GroupMessage
	for _, m := range messages {
		if m.ReturnedAfterTakeover {
			continue
		}
		visible = append(visible, m)
	}
	if len(visible) > maxContextMessages {
		visible = visible[len(visible)-maxContextMessages:]
	}
	// The message the turn is about: what the latest message that handed this speaker the turn replied to (an owner's
	// "send back to the author" replies to the annotated message), else what the latest message replied to.
	var replyTo collabwire.GroupMessageID
	for i := len(visible) - 1; i >= 0 && replyTo == ""; i-- {
		if visible[i].ReplyTo != "" && slices.Contains(visible[i].Mentions, permit.SpeakerID) {
			replyTo = visible[i].ReplyTo
		}
	}
	if replyTo == "" && len(visible) > 0 {
		replyTo = visible[len(visible)-1].ReplyTo
	}
	var referenced *collabwire.GroupMessage
	if replyTo != "" {
		for i := range messages {
			if messages[i].ID == replyTo && !messages[i].ReturnedAfterTakeover {
				cp := messages[i]
				referenced = &cp
				break
			}
		}
	}
	var evidence []string
	for _, m := range visible {
		for _, ref := range m.EvidenceRefs {
			if !slices.Contains(evidence, ref) {
				evidence = append(evidence, ref)
			}
		}
	}
	topic := run.Topic
	if topic == "" {
		topic = group.Topic
	}
	return collabwire.TurnContextPack{
		Permit:            permit,
		GroupName:         group.Name,
		Topic:             topic,
		Agenda:            slices.Clone(run.Agenda),
		ReferencedMessage: referenced,
		RecentMessages:    visible,
		EvidenceRefs:      evidence,
	}
}

// countConsecutivePairPingPongs counts back-to-back alternating handoffs between the same pair of participants
// (for example A -> B -> A -> B -> A) at the tail of runMessages. One A -> B -> A cycle counts as 1 round-trip
// ping-pong; A -> B -> A -> B -> A counts as 2.
func countConsecutivePairPingPongs(runMessages []collabwire.GroupMessage, nextTarget collabwire.ParticipantID) int {
	var chain []collabwire.ParticipantID
	for _, m := range runMessages {
		if m.ReturnedAfterTakeover ||
			m.SenderKind == collabwire.ParticipantKindHuman ||
			m.Kind == collabwire.GroupMessageKindSystem ||
			m.Kind == collabwire.GroupMessageKindRelayDraft {
			continue
		}
		chain = append(chain, m.SenderID)
	}
	if nextTarget != "" {
		chain = append(chain, nextTarget)
	}
	if len(chain) < 3 {
		return 0
	}
	last := chain[len(chain)-1]
	prev := chain[len(chain)-2]
	if last == prev {
		return 0
	}
	alternations := 1
	for i := len(chain) - 3; i >= 0; i-- {
		expected := last
		if (len(chain)-1-i)%2 == 1 {
			expected = prev
		}
		if chain[i] != expected {
			break
		}
		alternations++
	}
	return alternations / 2
}

type linearPolicyKernel struct{}

func (linearPolicyKernel) Mode() collabwire.RunPolicyMode { return collabwire.RunPolicyModeLinear }

func (linearPolicyKernel) Eligible(_ collabwire.RunPolicy, members []collabwire.GroupMember) []collabwire.ParticipantID {
	var out []collabwire.ParticipantID
	for _, m := range members {
		if isAutonomousAgent(m) {
			out = append(out, m.ParticipantID)
		}
	}
	return out
}

func (k linearPolicyKernel) Schedule(_ collabwire.GroupRun, members []collabwire.GroupMember, requested []collabwire.ParticipantID) []collabwire.ParticipantID {
	eligible := k.Eligible(collabwire.RunPolicy{Mode: collabwire.RunPolicyModeLinear}, members)
	var scheduled []collabwire.ParticipantID
	for _, id := range requested {
		if slices.Contains(eligible, id) && !slices.Contains(scheduled, id) {
			scheduled = append(scheduled, id)
		}
	}
	return scheduled
}

func (linearPolicyKernel) BuildContext(group collabwire.Group, run collabwire.GroupRun, permit collabwire.TurnPermit, messages []collabwire.GroupMessage) collabwire.TurnContextPack {
	return buildScopedTurnContext(group, run, permit, messages)
}

func (linearPolicyKernel) Reduce(run collabwire.GroupRun, _ collabwire.GroupMessage, _ []collabwire.GroupMember) collabwire.GroupRun {
	return run
}

func (linearPolicyKernel) ShouldStop(run collabwire.GroupRun, _ []collabwire.GroupMessage, now time.Time) (bool, collabwire.RunStopReason) {
	if !run.DeadlineAt.IsZero() && now.After(run.DeadlineAt) {
		return true, collabwire.RunStopReasonTimeoutGuardrail
	}
	if run.Policy.MaxAutoHandoffs > 0 && run.CausalHops > run.Policy.MaxAutoHandoffs {
		return true, collabwire.RunStopReasonCausalBudgetExhausted
	}
	return false, ""
}

type roundtablePolicyKernel struct{}

func (roundtablePolicyKernel) Mode() collabwire.RunPolicyMode {
	return collabwire.RunPolicyModeRoundtable
}

// CanSpeakAtRoundtable lets an invitation preview use exactly the scheduler's eligibility rules.
func CanSpeakAtRoundtable(m collabwire.GroupMember) bool {
	return isAutonomousAgent(m)
}

func (roundtablePolicyKernel) Eligible(policy collabwire.RunPolicy, members []collabwire.GroupMember) []collabwire.ParticipantID {
	byID := map[collabwire.ParticipantID]collabwire.GroupMember{}
	for _, m := range members {
		byID[m.ParticipantID] = m
	}
	var out []collabwire.ParticipantID
	if len(policy.ParticipantOrder) > 0 {
		for _, id := range policy.ParticipantOrder {
			if m, ok := byID[id]; ok && m.ParticipantID != policy.ChairID && CanSpeakAtRoundtable(m) {
				if !slices.Contains(out, id) {
					out = append(out, id)
				}
			}
		}
		// An explicit empty intersection never authorizes the rest of the group.
		return out
	}
	for _, m := range members {
		if m.ParticipantID == policy.ChairID {
			continue
		}
		if CanSpeakAtRoundtable(m) {
			out = append(out, m.ParticipantID)
		}
	}
	return out
}

func (k roundtablePolicyKernel) Schedule(run collabwire.GroupRun, members []collabwire.GroupMember, requested []collabwire.ParticipantID) []collabwire.ParticipantID {
	eligible := k.Eligible(run.Policy, members)
	if len(requested) > 0 {
		var custom []collabwire.ParticipantID
		for _, id := range requested {
			if slices.Contains(eligible, id) && !slices.Contains(custom, id) {
				custom = append(custom, id)
			}
		}
		return custom
	}
	return eligible
}

func (roundtablePolicyKernel) BuildContext(group collabwire.Group, run collabwire.GroupRun, permit collabwire.TurnPermit, messages []collabwire.GroupMessage) collabwire.TurnContextPack {
	return buildScopedTurnContext(group, run, permit, messages)
}

func (roundtablePolicyKernel) Reduce(run collabwire.GroupRun, _ collabwire.GroupMessage, _ []collabwire.GroupMember) collabwire.GroupRun {
	return run
}

func (roundtablePolicyKernel) ShouldStop(run collabwire.GroupRun, _ []collabwire.GroupMessage, now time.Time) (bool, collabwire.RunStopReason) {
	if !run.DeadlineAt.IsZero() && now.After(run.DeadlineAt) {
		return true, collabwire.RunStopReasonTimeoutGuardrail
	}
	if run.Policy.MaxRounds > 0 && run.CurrentRound >= run.Policy.MaxRounds {
		return true, collabwire.RunStopReasonMaxRoundsReached
	}
	if run.Policy.MaxNoEvidenceRounds > 0 && run.ConsecutiveNoEvidenceRounds >= run.Policy.MaxNoEvidenceRounds {
		return true, collabwire.RunStopReasonNoNewEvidence
	}
	return false, ""
}

type stubPolicyKernel struct {
	mode collabwire.RunPolicyMode
}

func (s stubPolicyKernel) Mode() collabwire.RunPolicyMode { return s.mode }

func (stubPolicyKernel) Eligible(_ collabwire.RunPolicy, members []collabwire.GroupMember) []collabwire.ParticipantID {
	var out []collabwire.ParticipantID
	for _, m := range members {
		if isAutonomousAgent(m) {
			out = append(out, m.ParticipantID)
		}
	}
	return out
}

func (s stubPolicyKernel) Schedule(run collabwire.GroupRun, members []collabwire.GroupMember, requested []collabwire.ParticipantID) []collabwire.ParticipantID {
	eligible := s.Eligible(run.Policy, members)
	if len(requested) == 0 {
		return eligible
	}
	var out []collabwire.ParticipantID
	for _, id := range requested {
		if slices.Contains(eligible, id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func (stubPolicyKernel) BuildContext(group collabwire.Group, run collabwire.GroupRun, permit collabwire.TurnPermit, messages []collabwire.GroupMessage) collabwire.TurnContextPack {
	return buildScopedTurnContext(group, run, permit, messages)
}

func (stubPolicyKernel) Reduce(run collabwire.GroupRun, _ collabwire.GroupMessage, _ []collabwire.GroupMember) collabwire.GroupRun {
	return run
}

func (stubPolicyKernel) ShouldStop(run collabwire.GroupRun, _ []collabwire.GroupMessage, now time.Time) (bool, collabwire.RunStopReason) {
	if !run.DeadlineAt.IsZero() && now.After(run.DeadlineAt) {
		return true, collabwire.RunStopReasonTimeoutGuardrail
	}
	return false, ""
}

// reviewPanelPolicyKernel schedules a review panel (collab Phase 2): every seat reviews in parallel in one round, so
// there is no handoff and no single active speaker. Eligible members are autonomous agents, members with the reviewer
// role first; the schedule is capped at collabwire.ReviewPanelMaxReviewers. Engine.RunReviewPanel drives it.
type reviewPanelPolicyKernel struct{}

func (reviewPanelPolicyKernel) Mode() collabwire.RunPolicyMode {
	return collabwire.RunPolicyModeReviewPanel
}

func (reviewPanelPolicyKernel) Eligible(_ collabwire.RunPolicy, members []collabwire.GroupMember) []collabwire.ParticipantID {
	var reviewers, others []collabwire.ParticipantID
	for _, m := range members {
		if !isAutonomousAgent(m) {
			continue
		}
		if m.Role == collabwire.GroupMemberRoleReviewer {
			reviewers = append(reviewers, m.ParticipantID)
		} else {
			others = append(others, m.ParticipantID)
		}
	}
	return append(reviewers, others...)
}

func (k reviewPanelPolicyKernel) Schedule(run collabwire.GroupRun, members []collabwire.GroupMember, requested []collabwire.ParticipantID) []collabwire.ParticipantID {
	eligible := k.Eligible(run.Policy, members)
	pick := eligible
	if len(requested) > 0 {
		pick = nil
		for _, id := range requested {
			if slices.Contains(eligible, id) && !slices.Contains(pick, id) {
				pick = append(pick, id)
			}
		}
	}
	if len(pick) > collabwire.ReviewPanelMaxReviewers {
		pick = pick[:collabwire.ReviewPanelMaxReviewers]
	}
	return slices.Clone(pick)
}

func (reviewPanelPolicyKernel) BuildContext(group collabwire.Group, run collabwire.GroupRun, permit collabwire.TurnPermit, messages []collabwire.GroupMessage) collabwire.TurnContextPack {
	return buildScopedTurnContext(group, run, permit, messages)
}

func (reviewPanelPolicyKernel) Reduce(run collabwire.GroupRun, _ collabwire.GroupMessage, _ []collabwire.GroupMember) collabwire.GroupRun {
	return run
}

func (reviewPanelPolicyKernel) ShouldStop(run collabwire.GroupRun, _ []collabwire.GroupMessage, now time.Time) (bool, collabwire.RunStopReason) {
	if !run.DeadlineAt.IsZero() && now.After(run.DeadlineAt) {
		return true, collabwire.RunStopReasonTimeoutGuardrail
	}
	if run.Policy.MaxRounds > 0 && run.CurrentRound > run.Policy.MaxRounds {
		return true, collabwire.RunStopReasonMaxRoundsReached
	}
	return false, ""
}
