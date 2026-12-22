package collab_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/collab"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func setupRoundtableGroup(t *testing.T, maxRounds, maxNoEvidence int) (*collab.Engine, collabwire.Group, *fakeClock) {
	t.Helper()
	ctx := context.Background()
	clock := newFakeClock()
	eng, g, _ := setupStandardGroup(t, collab.NewMemoryStore(), clock, collabwire.RunPolicy{
		Mode:                collabwire.RunPolicyModeRoundtable,
		ChairID:             "p_chair",
		MaxRounds:           maxRounds,
		MaxNoEvidenceRounds: maxNoEvidence,
	})
	if _, err := eng.AddMember(ctx, collabwire.AddMemberRequest{
		GroupID:       g.ID,
		ParticipantID: "p_chair",
		DisplayName:   "Architecture Chair",
		Kind:          collabwire.ParticipantKindLeaderAgent,
		Role:          collabwire.GroupMemberRoleChair,
	}); err != nil {
		t.Fatalf("AddMember(p_chair): %v", err)
	}
	return eng, g, clock
}

func TestRoundtableMultiRoundChairConvergenceAndMinorityObjections(t *testing.T) {
	ctx := context.Background()
	eng, g, clock := setupRoundtableGroup(t, 3, 2)

	// Phase 1: draft_agenda -> ConfirmRoundtableAgenda -> confirmed -> statements (Round 1).
	run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
		GroupID:       g.ID,
		Topic:         "Choose Raft vs Paxos replication log",
		Agenda:        []string{"Compare failover tail latency", "Check implementation complexity"},
		Policy:        collabwire.RunPolicy{ChairID: "p_chair", ParticipantOrder: []collabwire.ParticipantID{"p_coder", "p_reviewer"}},
		AutoConfirm:   false,
		InitiatedByID: "p_owner",
	})
	if err != nil {
		t.Fatalf("StartRoundtable: %v", err)
	}
	if run.RoundtablePhase != collabwire.RoundtablePhaseDraftAgenda || run.Status != collabwire.GroupRunStatusQueued {
		t.Fatalf("expected draft_agenda/queued, got phase=%s status=%s", run.RoundtablePhase, run.Status)
	}

	run, err = eng.ConfirmRoundtableAgenda(ctx, g.ID, run.ID, "p_chair", nil)
	if err != nil {
		t.Fatalf("ConfirmRoundtableAgenda: %v", err)
	}
	if run.RoundtablePhase != collabwire.RoundtablePhaseStatements || run.CurrentRound != 1 || run.ActiveTurn == nil {
		t.Fatalf("expected Round 1 statements with active turn, got %+v", run)
	}
	if run.ActiveTurn.SpeakerID != "p_coder" {
		t.Fatalf("expected p_coder first in Round 1, got %s", run.ActiveTurn.SpeakerID)
	}

	// Round 1 statements: p_coder then p_reviewer.
	s1, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit:       *run.ActiveTurn,
		Text:         "Propose Raft with leader lease.",
		EvidenceRefs: []string{"doc://raft-lease-bench"},
	})
	if err != nil {
		t.Fatalf("Round 1 p_coder: %v", err)
	}
	if s1.Run.ActiveTurn == nil || s1.Run.ActiveTurn.SpeakerID != "p_reviewer" {
		t.Fatalf("expected p_reviewer second in Round 1, got %+v", s1.Run.ActiveTurn)
	}

	s2, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit: *s1.Run.ActiveTurn,
		Text:   "Leader lease risks clock-skew split-brain under VM pause.",
	})
	if err != nil {
		t.Fatalf("Round 1 p_reviewer: %v", err)
	}
	if s2.Run.RoundtablePhase != collabwire.RoundtablePhaseFeedbackWindow || s2.Run.ActiveTurn != nil {
		t.Fatalf("expected feedback_window after Round 1 statements, got phase=%s active=%v",
			s2.Run.RoundtablePhase, s2.Run.ActiveTurn)
	}

	// Feedback window: p_reviewer files a structured objection annotation anchored to revision 1.
	if _, err := eng.AddAnnotation(ctx, collabwire.AddAnnotationRequest{
		GroupID:        g.ID,
		MessageID:      s1.Message.ID,
		ActorID:        "p_reviewer",
		Kind:           collabwire.AnnotationKindObjection,
		TargetRevision: 1,
		BlockID:        "blk_lease",
		QuoteHash:      "sha256:lease01",
		Text:           "Clock drift > 250ms breaks linearizable reads without quorum read-index.",
	}); err != nil {
		t.Fatalf("AddAnnotation(objection): %v", err)
	}

	// Non-chair member cannot run ChairEvaluate.
	if _, err := eng.ChairEvaluate(ctx, collabwire.ChairDecisionRequest{
		GroupID:   g.ID,
		RunID:     run.ID,
		ChairID:   "p_coder",
		Converged: true,
	}); !errors.Is(err, collab.ErrUnauthorizedSpeaker) {
		t.Fatalf("expected ErrUnauthorizedSpeaker when non-chair calls ChairEvaluate, got %v", err)
	}

	// Chair evaluates Round 1 -> diverges, requests Round 2 with reversed speaker order (p_reviewer first).
	clock.Advance(5 * time.Second)
	r2Run, err := eng.ChairEvaluate(ctx, collabwire.ChairDecisionRequest{
		GroupID:          g.ID,
		RunID:            run.ID,
		ChairID:          "p_chair",
		Converged:        false,
		Summary:          "Round 1 surfaced read-index vs lease trade-off; Round 2 focuses on ReadIndex cost.",
		NextSpeakerOrder: []collabwire.ParticipantID{"p_reviewer", "p_coder"},
	})
	if err != nil {
		t.Fatalf("ChairEvaluate Round 1: %v", err)
	}
	if r2Run.CurrentRound != 2 || r2Run.RoundtablePhase != collabwire.RoundtablePhaseStatements || r2Run.ActiveTurn.SpeakerID != "p_reviewer" {
		t.Fatalf("expected Round 2 statements starting with p_reviewer, got %+v", r2Run)
	}

	// Round 2 statements: p_reviewer then p_coder.
	r2s1, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit:       *r2Run.ActiveTurn,
		Text:         "ReadIndex with batched heartbeat keeps p99 under 4.5ms.",
		EvidenceRefs: []string{"bench://raft-readindex"},
	})
	if err != nil {
		t.Fatalf("Round 2 p_reviewer: %v", err)
	}
	r2s2, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit: *r2s1.Run.ActiveTurn,
		Text:   "Agreed on ReadIndex; let's gate lease mode off by default.",
	})
	if err != nil {
		t.Fatalf("Round 2 p_coder: %v", err)
	}
	if r2s2.Run.RoundtablePhase != collabwire.RoundtablePhaseFeedbackWindow {
		t.Fatalf("expected feedback_window at end of Round 2, got %s", r2s2.Run.RoundtablePhase)
	}

	// Chair converges in Round 2 with RequiresOwnerDecision=true -> waiting_decision, preserving minority objection.
	finalRun, err := eng.ChairEvaluate(ctx, collabwire.ChairDecisionRequest{
		GroupID:               g.ID,
		RunID:                 run.ID,
		ChairID:               "p_chair",
		Converged:             true,
		Summary:               "Recommend Raft with batched ReadIndex; keep lease read disabled.",
		RequiresOwnerDecision: true,
		LinkedTodoIDs:         []wireids.TodoID{"todo_raft_impl"},
		DecisionCardRef:       "ask_card_77",
	})
	if err != nil {
		t.Fatalf("ChairEvaluate Round 2: %v", err)
	}
	if finalRun.Status != collabwire.GroupRunStatusWaitingDecision ||
		finalRun.RoundtablePhase != collabwire.RoundtablePhaseWaitingDecision ||
		finalRun.StopReason != collabwire.RunStopReasonWaitingOwnerDecision {
		t.Fatalf("expected waiting_decision state, got %+v", finalRun)
	}
	if finalRun.Resolution == nil || finalRun.Resolution.Kind != collabwire.ResolutionKindRecommendation {
		t.Fatalf("chair resolution must remain a recommendation until owner approves, got %+v", finalRun.Resolution)
	}
	if len(finalRun.Resolution.MinorityObjections) != 1 || !strings.Contains(finalRun.Resolution.MinorityObjections[0], "Clock drift") {
		t.Fatalf("expected minority objection preserved in resolution, got %+v", finalRun.Resolution.MinorityObjections)
	}
}

func TestRoundtableRevisionPinnedReactionsDoNotMigrateAcrossEdits(t *testing.T) {
	ctx := context.Background()
	eng, g, _ := setupRoundtableGroup(t, 3, 2)

	run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
		GroupID:     g.ID,
		Topic:       "API Contract Stability",
		AutoConfirm: true,
	})
	if err != nil {
		t.Fatalf("StartRoundtable: %v", err)
	}

	turnRes, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit: *run.ActiveTurn,
		Text:   "Proposal v1: keep endpoint backward-compatible.",
	})
	if err != nil {
		t.Fatalf("SubmitTurn: %v", err)
	}
	// Reviewer pins an "agree" reaction to revision 1.
	withReact, err := eng.ToggleReaction(ctx, collabwire.ToggleReactionRequest{
		GroupID:   g.ID,
		MessageID: turnRes.Message.ID,
		ActorID:   "p_reviewer",
		Key:       "agree",
	})
	if err != nil {
		t.Fatalf("ToggleReaction: %v", err)
	}
	if len(collabwire.ActiveReactionsForRevision(withReact)) != 1 {
		t.Fatalf("expected 1 active reaction on revision 1")
	}

	// Author substantively edits message -> revision increments to 2, invalidating revision-1 agreement.
	edited, err := eng.EditMessage(ctx, collabwire.EditMessageRequest{
		GroupID:   g.ID,
		MessageID: turnRes.Message.ID,
		ActorID:   turnRes.Message.SenderID,
		NewText:   "Proposal v2: drop v1 endpoint immediately.",
	})
	if err != nil {
		t.Fatalf("EditMessage: %v", err)
	}
	if edited.Revision != 2 || len(edited.EditHistory) != 1 {
		t.Fatalf("expected revision 2 with 1 history snapshot, got rev=%d hist=%d", edited.Revision, len(edited.EditHistory))
	}
	if got := collabwire.ActiveReactionsForRevision(edited); len(got) != 0 {
		t.Fatalf("revision-1 agree reaction must NOT migrate to substantive edit revision 2, got %+v", got)
	}
	if len(edited.Reactions) != 1 || edited.Reactions[0].TargetRevision != 1 {
		t.Fatalf("expected historical reaction retained with TargetRevision=1, got %+v", edited.Reactions)
	}
}

func TestRoundtableMaxRoundsAndNoNewEvidenceGuardrails(t *testing.T) {
	t.Run("stops_at_max_rounds", func(t *testing.T) {
		ctx := context.Background()
		eng, g, _ := setupRoundtableGroup(t, 2, 5)
		run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
			GroupID:     g.ID,
			Topic:       "Bounded 2-round cap",
			AutoConfirm: true,
			Policy:      collabwire.RunPolicy{ChairID: "p_chair", ParticipantOrder: []collabwire.ParticipantID{"p_coder"}},
		})
		if err != nil {
			t.Fatalf("StartRoundtable: %v", err)
		}
		// Round 1
		s1, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
			Permit:       *run.ActiveTurn,
			Text:         "Round 1 statement",
			EvidenceRefs: []string{"ev://1"},
		})
		if err != nil {
			t.Fatalf("R1 SubmitTurn: %v", err)
		}
		r2, err := eng.ChairEvaluate(ctx, collabwire.ChairDecisionRequest{
			GroupID:   g.ID,
			RunID:     s1.Run.ID,
			ChairID:   "p_chair",
			Converged: false,
		})
		if err != nil {
			t.Fatalf("R1 ChairEvaluate: %v", err)
		}
		// Round 2 (reaches MaxRounds=2)
		s2, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
			Permit:       *r2.ActiveTurn,
			Text:         "Round 2 statement",
			EvidenceRefs: []string{"ev://2"},
		})
		if err != nil {
			t.Fatalf("R2 SubmitTurn: %v", err)
		}
		stopped, err := eng.ChairEvaluate(ctx, collabwire.ChairDecisionRequest{
			GroupID:   g.ID,
			RunID:     s2.Run.ID,
			ChairID:   "p_chair",
			Converged: false,
			Summary:   "Still split after 2 rounds; escalating options.",
		})
		if err != nil {
			t.Fatalf("R2 ChairEvaluate: %v", err)
		}
		if stopped.Status != collabwire.GroupRunStatusStopped ||
			stopped.RoundtablePhase != collabwire.RoundtablePhaseClosed ||
			stopped.StopReason != collabwire.RunStopReasonMaxRoundsReached {
			t.Fatalf("expected max_rounds_reached stop, got %+v", stopped)
		}
	})

	t.Run("stops_after_two_consecutive_rounds_without_new_evidence", func(t *testing.T) {
		ctx := context.Background()
		eng, g, _ := setupRoundtableGroup(t, 5, 2)
		run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
			GroupID:     g.ID,
			Topic:       "Stagnation detector",
			AutoConfirm: true,
			Policy:      collabwire.RunPolicy{ChairID: "p_chair", ParticipantOrder: []collabwire.ParticipantID{"p_coder"}},
		})
		if err != nil {
			t.Fatalf("StartRoundtable: %v", err)
		}
		// Round 1 without evidence
		s1, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: *run.ActiveTurn, Text: "Restating opinion without evidence"})
		if err != nil {
			t.Fatalf("R1: %v", err)
		}
		r2, err := eng.ChairEvaluate(ctx, collabwire.ChairDecisionRequest{GroupID: g.ID, RunID: s1.Run.ID, ChairID: "p_chair", Converged: false})
		if err != nil {
			t.Fatalf("R1 eval: %v", err)
		}
		// Round 2 without evidence -> ConsecutiveNoEvidenceRounds hits 2 -> stops!
		s2, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: *r2.ActiveTurn, Text: "Repeating same argument again"})
		if err != nil {
			t.Fatalf("R2: %v", err)
		}
		stopped, err := eng.ChairEvaluate(ctx, collabwire.ChairDecisionRequest{GroupID: g.ID, RunID: s2.Run.ID, ChairID: "p_chair", Converged: false})
		if err != nil {
			t.Fatalf("R2 eval: %v", err)
		}
		if stopped.Status != collabwire.GroupRunStatusStopped || stopped.StopReason != collabwire.RunStopReasonNoNewEvidence {
			t.Fatalf("expected no_new_evidence stop, got status=%s reason=%s", stopped.Status, stopped.StopReason)
		}
	})
}

func TestRoundtableDraftAgendaReconcilesMentionWithoutOrphanRun(t *testing.T) {
	ctx := context.Background()
	store := collab.NewMemoryStore()
	clock := newFakeClock()
	eng, g, _ := setupStandardGroup(t, store, clock, collabwire.RunPolicy{
		Mode:    collabwire.RunPolicyModeRoundtable,
		ChairID: "p_chair",
	})
	if _, err := eng.AddMember(ctx, collabwire.AddMemberRequest{
		GroupID:       g.ID,
		ParticipantID: "p_chair",
		DisplayName:   "Chair",
		Kind:          collabwire.ParticipantKindLeaderAgent,
		Role:          collabwire.GroupMemberRoleChair,
	}); err != nil {
		t.Fatalf("AddMember(p_chair): %v", err)
	}

	rt, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
		GroupID:       g.ID,
		Topic:         "Cache invalidation strategy",
		Agenda:        []string{"Compare lease vs versioned keys"},
		AutoConfirm:   false,
		InitiatedByID: "p_owner",
	})
	if err != nil || rt.Status != collabwire.GroupRunStatusQueued || rt.RoundtablePhase != collabwire.RoundtablePhaseDraftAgenda {
		t.Fatalf("StartRoundtable draft_agenda: %+v (%v)", rt, err)
	}

	// Posting an @mention during draft_agenda must NOT spawn a parallel linear run or issue any TurnPermit.
	post, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "p_owner",
		Text:     "@p_coder add latency numbers to the agenda",
	})
	if err != nil {
		t.Fatalf("PostMessage during draft_agenda: %v", err)
	}
	if post.Run == nil || post.Run.ID != rt.ID || post.Run.Status != collabwire.GroupRunStatusQueued || post.Run.ActiveTurn != nil {
		t.Fatalf("expected draft_agenda roundtable %s preserved with nil ActiveTurn, got %+v", rt.ID, post.Run)
	}
	grpNow, _ := eng.GetGroup(ctx, g.ID)
	if grpNow.ActiveRunID != rt.ID {
		t.Fatalf("expected group.ActiveRunID=%s unchanged, got %s", rt.ID, grpNow.ActiveRunID)
	}
	runs, err := store.ListRunsByGroup(ctx, g.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected exactly 1 run in group, got %d (%v)", len(runs), err)
	}

	// Attempting to start a second roundtable while one is active must also be rejected.
	if _, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
		GroupID:     g.ID,
		Topic:       "Competing roundtable",
		AutoConfirm: true,
	}); !errors.Is(err, collab.ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition when starting a competing roundtable, got %v", err)
	}

	// Confirming the agenda still proceeds cleanly, and Takeover stops it.
	confirmed, err := eng.ConfirmRoundtableAgenda(ctx, g.ID, rt.ID, "p_chair", nil)
	if err != nil || confirmed.ActiveTurn == nil || confirmed.RoundtablePhase != collabwire.RoundtablePhaseStatements {
		t.Fatalf("ConfirmRoundtableAgenda: %+v (%v)", confirmed, err)
	}
	_, paused, err := eng.Takeover(ctx, g.ID, "p_owner", "cancelling roundtable")
	if err != nil || paused == nil || paused.ID != rt.ID || paused.ActiveTurn != nil {
		t.Fatalf("Takeover on confirmed roundtable: %+v (%v)", paused, err)
	}
}

func TestConfirmRoundtableAgendaRejectsPausedAndSupersededDrafts(t *testing.T) {
	ctx := context.Background()
	eng, g, clock := setupRoundtableGroup(t, 3, 2)

	draft, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
		GroupID:       g.ID,
		Topic:         "Storage compaction rollout",
		Agenda:        []string{"Evaluate tail latency"},
		AutoConfirm:   false,
		InitiatedByID: "p_owner",
	})
	if err != nil || draft.Status != collabwire.GroupRunStatusQueued || draft.RoundtablePhase != collabwire.RoundtablePhaseDraftAgenda {
		t.Fatalf("StartRoundtable(draft): %+v (%v)", draft, err)
	}

	// Owner takes over while roundtable is still in draft_agenda -> paused with StopReason=owner_takeover.
	clock.Advance(time.Second)
	_, pausedDraft, err := eng.Takeover(ctx, g.ID, "p_owner", "aborting draft roundtable")
	if err != nil || pausedDraft == nil || pausedDraft.Status != collabwire.GroupRunStatusPaused || pausedDraft.StopReason != collabwire.RunStopReasonOwnerTakeover {
		t.Fatalf("Takeover(draft): %+v (%v)", pausedDraft, err)
	}

	// Confirming the taken-over draft must be rejected and must not resurrect it.
	if _, err := eng.ConfirmRoundtableAgenda(ctx, g.ID, draft.ID, "p_chair", nil); !errors.Is(err, collab.ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition confirming paused draft after takeover, got %v", err)
	}
	storedDraft, err := eng.GetRun(ctx, draft.ID)
	if err != nil || storedDraft.Status != collabwire.GroupRunStatusPaused || storedDraft.ActiveTurn != nil {
		t.Fatalf("paused draft mutated after rejected confirm: %+v (%v)", storedDraft, err)
	}
	grpAfterTakeover, _ := eng.GetGroup(ctx, g.ID)
	if grpAfterTakeover.ActiveRunID != "" {
		t.Fatalf("expected group.ActiveRunID empty after rejected confirm, got %q", grpAfterTakeover.ActiveRunID)
	}

	// Start a new linear run, then verify confirming the stale draft is still rejected and cannot overwrite ActiveRunID.
	clock.Advance(time.Second)
	linearPost, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "p_owner",
		Text:     "@p_coder check compaction metrics",
	})
	if err != nil || linearPost.Run == nil || linearPost.Run.ActiveTurn == nil {
		t.Fatalf("PostMessage linear run: %+v (%v)", linearPost, err)
	}
	if _, err := eng.ConfirmRoundtableAgenda(ctx, g.ID, draft.ID, "p_chair", nil); !errors.Is(err, collab.ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition confirming superseded draft while linear run active, got %v", err)
	}
	grpAfterLinear, _ := eng.GetGroup(ctx, g.ID)
	if grpAfterLinear.ActiveRunID != linearPost.Run.ID {
		t.Fatalf("expected ActiveRunID=%s preserved, got %q", linearPost.Run.ID, grpAfterLinear.ActiveRunID)
	}
}

func TestConfirmRoundtableAgendaPersistsTimeoutGuardrailStop(t *testing.T) {
	ctx := context.Background()
	eng, g, clock := setupRoundtableGroup(t, 3, 2)

	var stoppedEvents []collabwire.CollabEvent
	eng.SubscribeEvents(func(ev collabwire.CollabEvent) {
		if ev.Kind == collabwire.CollabEventKindRunStopped {
			stoppedEvents = append(stoppedEvents, ev)
		}
	})

	draft, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
		GroupID:       g.ID,
		Topic:         "Expired draft agenda",
		Agenda:        []string{"Item 1"},
		AutoConfirm:   false,
		InitiatedByID: "p_owner",
	})
	if err != nil || draft.Status != collabwire.GroupRunStatusQueued {
		t.Fatalf("StartRoundtable(draft): %+v (%v)", draft, err)
	}

	// Advance past the run wall-clock deadline before confirming the agenda.
	clock.Advance(time.Duration(draft.Policy.MaxWallClockMs)*time.Millisecond + time.Second)

	stopped, err := eng.ConfirmRoundtableAgenda(ctx, g.ID, draft.ID, "p_chair", nil)
	if !errors.Is(err, collab.ErrGuardrailTripped) {
		t.Fatalf("ConfirmRoundtableAgenda expired err = %v, want ErrGuardrailTripped", err)
	}
	if stopped.ID != draft.ID || stopped.Status != collabwire.GroupRunStatusStopped || stopped.StopReason != collabwire.RunStopReasonTimeoutGuardrail {
		t.Fatalf("returned run = %+v, want stopped with timeout_guardrail", stopped)
	}

	stored, err := eng.GetRun(ctx, draft.ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if stored.Status != collabwire.GroupRunStatusStopped || stored.StopReason != collabwire.RunStopReasonTimeoutGuardrail || stored.ActiveTurn != nil {
		t.Fatalf("persisted run = %+v, want stopped with timeout_guardrail and nil ActiveTurn", stored)
	}

	grpNow, err := eng.GetGroup(ctx, g.ID)
	if err != nil {
		t.Fatalf("GetGroup: %v", err)
	}
	if grpNow.ActiveRunID != "" {
		t.Fatalf("group.ActiveRunID = %q after timeout guardrail stop, want empty", grpNow.ActiveRunID)
	}
	if len(stoppedEvents) != 1 || stoppedEvents[0].RunID != draft.ID {
		t.Fatalf("expected 1 RunStopped event for %s, got %+v", draft.ID, stoppedEvents)
	}

	// The group must no longer be wedged: starting a fresh roundtable must succeed.
	nextRun, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
		GroupID:       g.ID,
		Topic:         "Fresh roundtable after expired draft",
		AutoConfirm:   true,
		InitiatedByID: "p_owner",
	})
	if err != nil || nextRun.Status != collabwire.GroupRunStatusRunning || nextRun.ActiveTurn == nil {
		t.Fatalf("StartRoundtable after expired draft failed: %+v (%v)", nextRun, err)
	}
}
