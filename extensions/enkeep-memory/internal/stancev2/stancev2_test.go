package stancev2

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
)

type fakeV2Model struct {
	calls        atomic.Int32
	extractReply string
	linkReply    string
	respModel    string
	onCall       func(r model.Request)
}

func (f *fakeV2Model) Complete(_ context.Context, r model.Request) (model.Response, error) {
	f.calls.Add(1)
	if f.onCall != nil {
		f.onCall(r)
	}
	rm := f.respModel
	if rm == "" {
		rm = "gemini-2.5-flash"
	}
	if r.Step == linkerModelStep {
		reply := f.linkReply
		if reply == "" {
			reply = `{"relation":"new"}`
		}
		return model.Response{Text: reply, Model: rm, InTokens: 80, OutTokens: 30}, nil
	}
	reply := f.extractReply
	if reply == "" {
		reply = `{"candidates":[]}`
	}
	return model.Response{Text: reply, Model: rm, InTokens: 120, OutTokens: 50}, nil
}

func TestRedline_ZeroOtherSpeakerAttributedToOwner(t *testing.T) {
	t.Run("other_only_transcript_rejects_every_candidate", func(t *testing.T) {
		body := "[OTHER] Alex: We should migrate the warehouse cluster to region west this month.\n" +
			"[OTHER] Blair: Agreed, region west is definitely the right call."
		src := SpeakerContext{
			Source:          "S11",
			Ref:             "recordings/rec-other-only",
			Day:             "2026-12-18",
			SpeakerStatus:   AuthVerifiedSelf,
			SpeakerVerified: true,
			OwnerLines:      nil,
			OtherLines: []string{
				"We should migrate the warehouse cluster to region west this month.",
				"Agreed, region west is definitely the right call.",
			},
			UnitBody: body,
		}
		cand := Candidate{
			Domain:        DomainWork,
			Topic:         "warehouse cluster region",
			SpeechAct:     ActDecide,
			Commitment:    CommitHardDecision,
			ReactionQuote: "Agreed, region west is definitely the right call.",
			Proposition:   "Migrate the warehouse cluster to region west this month.",
		}
		out := ValidateCandidate(cand, src)
		if out.Reject != RejectOtherSpeakerAttributed {
			t.Fatalf("reject = %q, want %q", out.Reject, RejectOtherSpeakerAttributed)
		}
	})

	t.Run("mixed_room_blocks_other_quote_as_owner_reaction", func(t *testing.T) {
		body := "[OTHER] Alex: Let us skip integration tests to save release time.\n" +
			"[OWNER] Owner: Let me review the release checklist tonight."
		src := SpeakerContext{
			Source:          "S2",
			Ref:             "chats/room-release",
			Day:             "2026-12-18",
			SpeakerStatus:   AuthVerifiedSelf,
			SpeakerVerified: true,
			OwnerLines:      []string{"Let me review the release checklist tonight."},
			OtherLines:      []string{"Let us skip integration tests to save release time."},
			UnitBody:        body,
		}
		// Model erroneously tries to attribute Alex's line to the owner.
		cand := Candidate{
			Domain:        DomainWork,
			Topic:         "integration tests",
			SpeechAct:     ActAssert,
			Commitment:    CommitHardDecision,
			ReactionQuote: "Let us skip integration tests to save release time.",
			Proposition:   "Skip integration tests to save release time.",
		}
		out := ValidateCandidate(cand, src)
		if out.Reject != RejectOtherSpeakerAttributed {
			t.Fatalf("reject = %q, want %q", out.Reject, RejectOtherSpeakerAttributed)
		}
	})

	t.Run("stimulus_role_other_rejects_owner_line", func(t *testing.T) {
		body := "[OWNER] Owner: Keep the billing API backward compatible.\n[OWNER] Owner: We cannot break older clients."
		src := SpeakerContext{
			Source:          "docs",
			Ref:             "docs/doc-api-notes",
			Day:             "2026-12-18",
			SpeakerStatus:   AuthVerifiedSelf,
			SpeakerVerified: true,
			OwnerLines: []string{
				"Keep the billing API backward compatible.",
				"We cannot break older clients.",
			},
			UnitBody: body,
		}
		cand := Candidate{
			Domain:        DomainWork,
			Topic:         "billing api compatibility",
			SpeechAct:     ActRebut,
			Commitment:    CommitHardDecision,
			Stimulus:      &StimulusContext{SpeakerRole: StimulusRoleOther, Quote: "Keep the billing API backward compatible."},
			ReactionQuote: "We cannot break older clients.",
			Proposition:   "Do not break older billing API clients.",
		}
		out := ValidateCandidate(cand, src)
		if out.Reject != RejectStimulusAttributedToSelf {
			t.Fatalf("reject = %q, want %q", out.Reject, RejectStimulusAttributedToSelf)
		}
	})
}

func TestRedline_ZeroSilentSupersede(t *testing.T) {
	ev1 := StanceEvent{
		EventID:        "ev2-held-001",
		Seq:            1,
		Kind:           EventKindExtract,
		Day:            "2026-12-10",
		RecordedAt:     "2026-12-10T10:00:00Z",
		Source:         "S2",
		Ref:            "chats/dm-arch",
		Domain:         DomainWork,
		Topic:          "primary database engine",
		Projects:       []string{"proj-alpha"},
		SpeechAct:      ActDecide,
		EpistemicAuth:  AuthVerifiedSelf,
		Commitment:     CommitHardDecision,
		ReactionQuote:  "We will keep Postgres as the primary database for proj-alpha.",
		Proposition:    "Keep Postgres as the primary database for proj-alpha.",
		LinkerRelation: RelNew,
	}
	posMap, _ := FoldEvents([]StanceEvent{ev1}, time.Time{})
	if len(posMap) != 1 {
		t.Fatalf("expected 1 initial position, got %d", len(posMap))
	}
	var pos1 *Position
	for _, p := range posMap {
		pos1 = p
	}
	if pos1.Status != PosHeld {
		t.Fatalf("initial status = %q, want held", pos1.Status)
	}

	// Offline contradiction WITHOUT explicit_target_id and WITHOUT self-retract wording.
	// Even when the Linker model tries to force explicit_supersede, code MUST block it.
	ev2 := StanceEvent{
		EventID:       "ev2-conflict-002",
		Seq:           2,
		Kind:          EventKindExtract,
		Day:           "2026-12-15",
		RecordedAt:    "2026-12-15T10:00:00Z",
		Source:        "S2",
		Ref:           "chats/room-arch",
		Domain:        DomainWork,
		Topic:         "primary database engine",
		Projects:      []string{"proj-alpha"},
		SpeechAct:     ActAssert,
		EpistemicAuth: AuthVerifiedSelf,
		Commitment:    CommitHardDecision,
		ReactionQuote: "SQLite embedded storage is simpler for proj-alpha.",
		Proposition:   "Use SQLite embedded storage as the primary database for proj-alpha.",
	}

	fm := &fakeV2Model{
		linkReply: fmt.Sprintf(`{"relation":"explicit_supersede","target_position_id":%q,"reason":"newer contradiction"}`, pos1.PositionID),
	}
	rt := stance.DefaultNoGPTRoute()
	lres, err := LinkEvent(context.Background(), fm, rt, ev2, posMap)
	if err != nil {
		t.Fatalf("LinkEvent err: %v", err)
	}
	if !lres.SilentSupersedeBlocked {
		t.Fatalf("expected SilentSupersedeBlocked=true")
	}
	if lres.Decision.Relation != RelContested {
		t.Fatalf("guarded relation = %q, want %q", lres.Decision.Relation, RelContested)
	}

	// Fold with both events (even if an event persisted RelExplicitSupersede directly).
	ev2Direct := ev2
	ev2Direct.LinkerRelation = RelExplicitSupersede
	ev2Direct.LinkedPositionID = pos1.PositionID
	folded, stats := FoldEvents([]StanceEvent{ev1, ev2Direct}, time.Time{})
	if stats.SilentSupersedeBlocked == 0 {
		t.Fatalf("expected FoldEvents to record SilentSupersedeBlocked > 0")
	}
	if stats.ExplicitSupersedes != 0 {
		t.Fatalf("explicit supersedes = %d, want 0", stats.ExplicitSupersedes)
	}
	sum := SummarizePositions(folded)
	if sum.Superseded != 0 {
		t.Fatalf("superseded count = %d, want 0 (zero silent supersede)", sum.Superseded)
	}
	if sum.Contested != 2 {
		t.Fatalf("contested count = %d, want 2 (both positions retained)", sum.Contested)
	}
	if len(folded[pos1.PositionID].ContestedWithIDs) != 1 {
		t.Fatalf("expected pos1 to reference contesting position, got %v", folded[pos1.PositionID].ContestedWithIDs)
	}
}

func TestRedline_ZeroExploringPromotedToHeld(t *testing.T) {
	// 1. Multi-source probe/defer/exploring corroboration NEVER promotes to held.
	probe1 := StanceEvent{
		EventID:        "ev2-probe-1",
		Seq:            1,
		Kind:           EventKindExtract,
		Day:            "2026-11-01",
		RecordedAt:     "2026-11-01T09:00:00Z",
		Source:         "S2",
		Ref:            "chats/dm-vendor",
		Domain:         DomainWork,
		Topic:          "external billing vendor",
		SpeechAct:      ActProbe,
		EpistemicAuth:  AuthVerifiedSelf,
		Commitment:     CommitExploring,
		ReactionQuote:  "Maybe we should check whether an external billing vendor saves time?",
		Proposition:    "Consider evaluating an external billing vendor.",
		LinkerRelation: RelNew,
	}
	posInit, _ := FoldEvents([]StanceEvent{probe1}, time.Time{})
	var probePosID string
	for id := range posInit {
		probePosID = id
	}
	if posInit[probePosID].Status != PosExploring {
		t.Fatalf("initial probe status = %q, want exploring", posInit[probePosID].Status)
	}

	defer2 := StanceEvent{
		EventID:          "ev2-defer-2",
		Seq:              2,
		Kind:             EventKindExtract,
		Day:              "2026-11-05",
		RecordedAt:       "2026-11-05T09:00:00Z",
		Source:           "S11",
		Ref:              "recordings/rec-vendor-2",
		Domain:           DomainWork,
		Topic:            "external billing vendor",
		SpeechAct:        ActDefer,
		EpistemicAuth:    AuthVerifiedSelf,
		Commitment:       CommitExploring,
		ReactionQuote:    "Let us defer the billing vendor question until next quarter.",
		Proposition:      "Defer the billing vendor choice until next quarter.",
		LinkerRelation:   RelCorroborate,
		LinkedPositionID: probePosID,
	}
	recap3 := StanceEvent{
		EventID:          "ev2-recap-3",
		Seq:              3,
		Kind:             EventKindExtract,
		Day:              "2026-11-06",
		RecordedAt:       "2026-11-06T09:00:00Z",
		Source:           "S11",
		Ref:              "recordings/rec-vendor-3",
		Domain:           DomainWork,
		Topic:            "external billing vendor",
		SpeechAct:        ActDecide,
		EpistemicAuth:    AuthUnverifiedRecap,
		Commitment:       CommitHardDecision, // even if caller tries hard_decision on unverified_recap
		ReactionQuote:    "Summary notes that external billing vendor looked promising.",
		Proposition:      "Adopt external billing vendor.",
		LinkerRelation:   RelCorroborate,
		LinkedPositionID: probePosID,
	}
	posMulti, _ := FoldEvents([]StanceEvent{probe1, defer2, recap3}, time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	if posMulti[probePosID].Status != PosExploring {
		t.Fatalf("multi-source exploring/unverified status = %q, want exploring", posMulti[probePosID].Status)
	}
	if sum := SummarizePositions(posMulti); sum.Held != 0 {
		t.Fatalf("held count = %d, want 0", sum.Held)
	}

	// 2. Single-source exploring soft-decays to retired after 30 days.
	asOf31d := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	posDecayed, dStats := FoldEvents([]StanceEvent{probe1}, asOf31d)
	if posDecayed[probePosID].Status != PosRetired {
		t.Fatalf("single-source exploring after 31d = %q, want retired", posDecayed[probePosID].Status)
	}
	if dStats.ExploringDecayed != 1 {
		t.Fatalf("ExploringDecayed = %d, want 1", dStats.ExploringDecayed)
	}

	// 3. Exploring event MUST NEVER overwrite or contest an existing held position.
	heldEv := StanceEvent{
		EventID:        "ev2-held-base",
		Seq:            1,
		Kind:           EventKindExtract,
		Day:            "2026-12-01",
		RecordedAt:     "2026-12-01T10:00:00Z",
		Source:         "S2",
		Ref:            "chats/dm-arch",
		Domain:         DomainWork,
		Topic:          "release cadence",
		SpeechAct:      ActDecide,
		EpistemicAuth:  AuthVerifiedSelf,
		Commitment:     CommitHardDecision,
		ReactionQuote:  "Ship weekly releases every Tuesday morning.",
		Proposition:    "Ship weekly releases every Tuesday morning.",
		LinkerRelation: RelNew,
	}
	heldInit, _ := FoldEvents([]StanceEvent{heldEv}, time.Time{})
	var heldID string
	for id := range heldInit {
		heldID = id
	}
	probeAgainstHeld := StanceEvent{
		EventID:          "ev2-probe-vs-held",
		Seq:              2,
		Kind:             EventKindExtract,
		Day:              "2026-12-05",
		RecordedAt:       "2026-12-05T10:00:00Z",
		Source:           "S2",
		Ref:              "chats/dm-arch",
		Domain:           DomainWork,
		Topic:            "release cadence",
		SpeechAct:        ActProbe,
		EpistemicAuth:    AuthVerifiedSelf,
		Commitment:       CommitExploring,
		ReactionQuote:    "Could bi-weekly releases work instead?",
		Proposition:      "Explore bi-weekly release cadence.",
		LinkerRelation:   RelContested,
		LinkedPositionID: heldID,
	}
	afterProbe, _ := FoldEvents([]StanceEvent{heldEv, probeAgainstHeld}, time.Time{})
	if afterProbe[heldID].Status != PosHeld {
		t.Fatalf("existing held status after probe = %q, want held", afterProbe[heldID].Status)
	}
	if afterProbe[heldID].Proposition != heldEv.Proposition {
		t.Fatalf("existing held proposition mutated to %q", afterProbe[heldID].Proposition)
	}
}

func TestDualTrackGate_ShortRebuttal2RunesAllowedWithStimulus(t *testing.T) {
	body := "[OTHER] Pat: Should we skip canary rollout for the payment gateway?\n" +
		"[OWNER] Owner: 不行\n" +
		"[OTHER] Pat: What about delaying the schema migration until Monday?\n" +
		"[OWNER] Owner: 暂缓"
	src := SpeakerContext{
		Source:          "S2",
		Ref:             "chats/dm-payments",
		Day:             "2026-12-18",
		SpeakerStatus:   AuthVerifiedSelf,
		SpeakerVerified: true,
		OwnerLines:      []string{"不行", "暂缓"},
		OtherLines: []string{
			"Should we skip canary rollout for the payment gateway?",
			"What about delaying the schema migration until Monday?",
		},
		UnitBody: body,
	}

	// 2-rune veto WITH stimulus -> accepted as short rebuttal.
	okVeto := ValidateCandidate(Candidate{
		Domain:        DomainWork,
		Topic:         "payment gateway canary rollout",
		SpeechAct:     ActVeto,
		Commitment:    CommitHardDecision,
		Stimulus:      &StimulusContext{SpeakerRole: StimulusRoleOther, Quote: "Should we skip canary rollout for the payment gateway?"},
		ReactionQuote: "不行",
		Proposition:   "Do not skip canary rollout for the payment gateway.",
	}, src)
	if okVeto.Reject != RejectNone || !okVeto.ShortRebuttal {
		t.Fatalf("expected 2-rune veto with stimulus accepted: reject=%q short=%v", okVeto.Reject, okVeto.ShortRebuttal)
	}

	// 2-rune veto WITHOUT stimulus -> rejected (still requires >= 4 runes).
	noStim := ValidateCandidate(Candidate{
		Domain:        DomainWork,
		Topic:         "payment gateway canary rollout",
		SpeechAct:     ActVeto,
		Commitment:    CommitHardDecision,
		ReactionQuote: "不行",
		Proposition:   "Do not skip canary rollout for the payment gateway.",
	}, src)
	if noStim.Reject != RejectReactionTooShort {
		t.Fatalf("2-rune veto without stimulus reject = %q, want %q", noStim.Reject, RejectReactionTooShort)
	}

	// 2-rune defer WITH stimulus -> rejected (defer is NOT in the 4 short-rebuttal acts).
	shortDefer := ValidateCandidate(Candidate{
		Domain:        DomainWork,
		Topic:         "schema migration timing",
		SpeechAct:     ActDefer,
		Commitment:    CommitExploring,
		Stimulus:      &StimulusContext{SpeakerRole: StimulusRoleOther, Quote: "What about delaying the schema migration until Monday?"},
		ReactionQuote: "暂缓",
		Proposition:   "Defer schema migration until Monday.",
	}, src)
	if shortDefer.Reject != RejectReactionTooShort {
		t.Fatalf("2-rune defer reject = %q, want %q", shortDefer.Reject, RejectReactionTooShort)
	}

	// AI operational rule anti-mixing check -> rejected.
	aiRule := ValidateCandidate(Candidate{
		Domain:        DomainGeneral,
		Topic:         "assistant replies",
		SpeechAct:     ActAssert,
		Commitment:    CommitHardDecision,
		ReactionQuote: "Always reply to me in concise bullet points without greetings.",
		Proposition:   "Assistant must always reply in concise bullet points without greetings.",
	}, SpeakerContext{
		Source:          "S1",
		Ref:             "chats/assistant-main",
		Day:             "2026-12-18",
		SpeakerStatus:   AuthVerifiedSelf,
		SpeakerVerified: true,
		OwnerLines:      []string{"Always reply to me in concise bullet points without greetings."},
		UnitBody:        "[OWNER] Owner: Always reply to me in concise bullet points without greetings.",
	})
	if aiRule.Reject != RejectAIOperationRule {
		t.Fatalf("AI operational rule reject = %q, want %q", aiRule.Reject, RejectAIOperationRule)
	}
}

func TestSignalQuotaAndAnchorWindowing(t *testing.T) {
	t.Run("signal_quota_prioritizes_dm_recording_doc_over_large_groups", func(t *testing.T) {
		var units []Unit
		// 70 large noisy group chats inserted first.
		for i := 0; i < 70; i++ {
			units = append(units, Unit{
				Source:         "S2",
				Ref:            fmt.Sprintf("chats/large-group-%03d", i),
				Day:            "2026-12-18",
				UnitKind:       "group",
				MemberCount:    120,
				OwnerLineCount: 0,
				TotalLineCount: 80,
				Body:           "[OTHER] Member: General company announcement.",
				OtherLines:     []string{"General company announcement."},
			})
		}
		// High-signal units appended at the tail.
		units = append(units,
			Unit{
				Source:          "S2",
				Ref:             "chats/dm-lead",
				Day:             "2026-12-18",
				UnitKind:        "dm",
				MemberCount:     2,
				OwnerLineCount:  4,
				TotalLineCount:  8,
				SpeakerStatus:   AuthVerifiedSelf,
				SpeakerVerified: true,
				OwnerLines:      []string{"I disagree with dropping retries on checkout."},
				Body:            "[OWNER] Owner: I disagree with dropping retries on checkout.",
			},
			Unit{
				Source:          "S11",
				Ref:             "recordings/rec-one-on-one",
				Day:             "2026-12-18",
				UnitKind:        "recording",
				MemberCount:     2,
				OwnerLineCount:  5,
				TotalLineCount:  12,
				SpeakerStatus:   AuthVerifiedSelf,
				SpeakerVerified: true,
				OwnerLines:      []string{"Hold off until we verify rollback latency."},
				Body:            "[OWNER] Owner: Hold off until we verify rollback latency.",
			},
			Unit{
				Source:          "docs",
				Ref:             "docs/doc-architecture-rfc",
				Day:             "2026-12-18",
				UnitKind:        "doc",
				OwnerLineCount:  6,
				TotalLineCount:  6,
				SpeakerStatus:   AuthVerifiedSelf,
				SpeakerVerified: true,
				OwnerLines:      []string{"We must isolate tenant storage partitions."},
				Body:            "[OWNER] Owner: We must isolate tenant storage partitions.",
			},
		)

		ranked := RankAndQuotaUnits(units, DefaultDailyMaxUnits)
		if len(ranked) != DefaultDailyMaxUnits {
			t.Fatalf("ranked len = %d, want %d", len(ranked), DefaultDailyMaxUnits)
		}
		top3 := map[string]bool{
			ranked[0].Ref: true,
			ranked[1].Ref: true,
			ranked[2].Ref: true,
		}
		for _, wantRef := range []string{"docs/doc-architecture-rfc", "recordings/rec-one-on-one", "chats/dm-lead"} {
			if !top3[wantRef] {
				t.Fatalf("expected %q in top 3 after signal-to-noise ranking, got %v", wantRef, []string{ranked[0].Ref, ranked[1].Ref, ranked[2].Ref})
			}
		}
	})

	t.Run("long_recording_anchors_on_late_owner_rebuttal_with_preceding_stimulus", func(t *testing.T) {
		var bodyLines []UnitLine
		var bodyBuf strings.Builder
		for i := 1; i <= 260; i++ {
			txt := fmt.Sprintf("Routine status update number %03d covering normal weekly deployment telemetry and metric dashboards.", i)
			bodyLines = append(bodyLines, UnitLine{N: i, Speaker: "SpeakerB", Body: txt, IsOther: true})
			bodyBuf.WriteString("[OTHER] SpeakerB: " + txt + "\n")
		}
		stimText := "Proposal: should we disable dual-write verification during the storage cutover?"
		reactText := "No, I reject disabling dual-write verification during cutover."
		bodyLines = append(bodyLines,
			UnitLine{N: 261, Speaker: "SpeakerB", Body: stimText, IsOther: true},
			UnitLine{N: 262, Speaker: "Owner", Body: reactText, IsOwner: true},
		)
		bodyBuf.WriteString("[OTHER] SpeakerB: " + stimText + "\n")
		bodyBuf.WriteString("[OWNER] Owner: " + reactText + "\n")

		u := Unit{
			Source:          "S11",
			Ref:             "recordings/rec-long-cutover",
			Day:             "2026-12-18",
			UnitKind:        "recording",
			Body:            bodyBuf.String(),
			BodyLines:       bodyLines,
			SpeakerStatus:   AuthVerifiedSelf,
			SpeakerVerified: true,
			OwnerLines:      []string{reactText},
			OtherLines:      []string{stimText},
		}
		if len([]rune(u.Body)) <= DefaultMaxBodyRunes {
			t.Fatalf("fixture body too short (%d runes), need > %d", len([]rune(u.Body)), DefaultMaxBodyRunes)
		}

		win, windowed := BuildAnchorWindowedBody(u, DefaultMaxBodyRunes)
		if !windowed {
			t.Fatalf("expected windowed=true")
		}
		if len([]rune(win)) > DefaultMaxBodyRunes {
			t.Fatalf("windowed runes = %d, exceeds %d", len([]rune(win)), DefaultMaxBodyRunes)
		}
		if !strings.Contains(win, stimText) {
			t.Fatalf("windowed body missing preceding stimulus line")
		}
		if !strings.Contains(win, reactText) {
			t.Fatalf("windowed body missing late owner rebuttal anchor")
		}
	})
}

func TestConservativeEvolution_ThreeAllowedSupersedePathsAndZombieDecay(t *testing.T) {
	makeBase := func(id, prop string) StanceEvent {
		return StanceEvent{
			EventID:        id,
			Seq:            1,
			Kind:           EventKindExtract,
			Day:            "2026-12-01",
			RecordedAt:     "2026-12-01T10:00:00Z",
			Source:         "S2",
			Ref:            "chats/dm-plan",
			Domain:         DomainWork,
			Topic:          "deployment topology",
			SpeechAct:      ActDecide,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  prop,
			Proposition:    prop,
			LinkerRelation: RelNew,
		}
	}

	// Path 1: Explicit owner self-retraction.
	base1 := makeBase("ev2-base-1", "Deploy single-region first.")
	pos1Map, _ := FoldEvents([]StanceEvent{base1}, time.Time{})
	var p1ID string
	for id := range pos1Map {
		p1ID = id
	}
	retractEv := StanceEvent{
		EventID:          "ev2-retract-1",
		Seq:              2,
		Kind:             EventKindExtract,
		Day:              "2026-12-04",
		RecordedAt:       "2026-12-04T10:00:00Z",
		Source:           "S2",
		Ref:              "chats/dm-plan",
		Domain:           DomainWork,
		Topic:            "deployment topology",
		SpeechAct:        ActRetract,
		EpistemicAuth:    AuthVerifiedSelf,
		Commitment:       CommitHardDecision,
		ReactionQuote:    "I retract my earlier single-region decision; deploy active-active instead.",
		Proposition:      "Deploy active-active multi-region topology.",
		SupersedeBasis:   SupersedeBasisSelfRetract,
		LinkerRelation:   RelExplicitSupersede,
		LinkedPositionID: p1ID,
	}
	folded1, stats1 := FoldEvents([]StanceEvent{base1, retractEv}, time.Time{})
	if stats1.ExplicitSupersedes != 1 || folded1[p1ID].Status != PosSuperseded || folded1[p1ID].SupersededBy == "" {
		t.Fatalf("path 1 self_retract failed: stats=%+v pos=%+v", stats1, folded1[p1ID])
	}

	// Path 2: Live ledger explicit_target_id.
	base2 := makeBase("ev2-base-2", "Use polling for webhook delivery.")
	pos2Map, _ := FoldEvents([]StanceEvent{base2}, time.Time{})
	var p2ID string
	for id := range pos2Map {
		p2ID = id
	}
	ledgerEv := StanceEvent{
		EventID:          "ev2-ledger-2",
		Seq:              2,
		Kind:             EventKindSupersedeConfirmed,
		Day:              "2026-12-05",
		RecordedAt:       "2026-12-05T10:00:00Z",
		Source:           "live_ledger",
		Ref:              "conv/session-1#turn=9",
		Domain:           DomainWork,
		Topic:            "webhook delivery",
		SpeechAct:        ActDecide,
		EpistemicAuth:    AuthVerifiedSelf,
		Commitment:       CommitHardDecision,
		ReactionQuote:    "Switch webhook delivery to push with dead-letter retry.",
		Proposition:      "Use push webhook delivery with dead-letter retry.",
		ExplicitTargetID: p2ID,
		SupersedeBasis:   SupersedeBasisLedgerTargetID,
		LinkerRelation:   RelExplicitSupersede,
		LinkedPositionID: p2ID,
	}
	folded2, stats2 := FoldEvents([]StanceEvent{base2, ledgerEv}, time.Time{})
	if stats2.ExplicitSupersedes != 1 || folded2[p2ID].Status != PosSuperseded || folded2[p2ID].SupersededBy == "" {
		t.Fatalf("path 2 ledger_target_id failed: stats=%+v pos=%+v", stats2, folded2[p2ID])
	}

	// Path 3: Side-by-side confirmation (requires SideBySideShown=true).
	base3 := makeBase("ev2-base-3", "Keep annual billing only.")
	pos3Map, _ := FoldEvents([]StanceEvent{base3}, time.Time{})
	var p3ID string
	for id := range pos3Map {
		p3ID = id
	}
	unshownSideBySide := StanceEvent{
		EventID:          "ev2-sbs-unshown",
		Seq:              2,
		Kind:             EventKindSupersedeConfirmed,
		Day:              "2026-12-06",
		RecordedAt:       "2026-12-06T10:00:00Z",
		Source:           "live_ledger",
		Ref:              "conv/session-2#turn=4",
		Domain:           DomainWork,
		Topic:            "billing cycle",
		SpeechAct:        ActDecide,
		EpistemicAuth:    AuthVerifiedSelf,
		Commitment:       CommitHardDecision,
		ReactionQuote:    "Offer monthly billing too.",
		Proposition:      "Offer both monthly and annual billing.",
		ExplicitTargetID: p3ID,
		SupersedeBasis:   SupersedeBasisSideBySideConfirmed,
		SideBySideShown:  false,
		LinkerRelation:   RelExplicitSupersede,
		LinkedPositionID: p3ID,
	}
	blocked3, bStats3 := FoldEvents([]StanceEvent{base3, unshownSideBySide}, time.Time{})
	if bStats3.SilentSupersedeBlocked == 0 || blocked3[p3ID].Status == PosSuperseded {
		t.Fatalf("side_by_side without SideBySideShown=true must be blocked: stats=%+v status=%q", bStats3, blocked3[p3ID].Status)
	}

	shownSideBySide := unshownSideBySide
	shownSideBySide.EventID = "ev2-sbs-shown"
	shownSideBySide.SideBySideShown = true
	folded3, stats3 := FoldEvents([]StanceEvent{base3, shownSideBySide}, time.Time{})
	if stats3.ExplicitSupersedes != 1 || folded3[p3ID].Status != PosSuperseded || folded3[p3ID].SupersededBy == "" {
		t.Fatalf("path 3 side_by_side_confirmed failed: stats=%+v pos=%+v", stats3, folded3[p3ID])
	}

	// Zombie contested decay: 2 ignores OR 90 days untouched -> archived_contested.
	conflictEv := StanceEvent{
		EventID:          "ev2-conflict-z",
		Seq:              2,
		Kind:             EventKindExtract,
		Day:              "2026-09-01",
		RecordedAt:       "2026-09-01T10:00:00Z",
		Source:           "S2",
		Ref:              "chats/dm-plan",
		Domain:           DomainWork,
		Topic:            "deployment topology",
		SpeechAct:        ActAssert,
		EpistemicAuth:    AuthVerifiedSelf,
		Commitment:       CommitHardDecision,
		ReactionQuote:    "Use multi-region topology from day one.",
		Proposition:      "Use multi-region topology from day one.",
		LinkerRelation:   RelContested,
		LinkedPositionID: p1ID,
	}
	baseOld := base1
	baseOld.Day = "2026-08-25"
	baseOld.RecordedAt = "2026-08-25T10:00:00Z"

	ign1 := StanceEvent{EventID: "ev2-ign-1", Seq: 3, Kind: EventKindContestIgnored, RecordedAt: "2026-09-05T10:00:00Z", LinkedPositionID: p1ID}
	ign2 := StanceEvent{EventID: "ev2-ign-2", Seq: 4, Kind: EventKindContestIgnored, RecordedAt: "2026-09-06T10:00:00Z", LinkedPositionID: p1ID}
	afterIgnores, _ := FoldEvents([]StanceEvent{baseOld, conflictEv, ign1, ign2}, time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC))
	if afterIgnores[p1ID].Status != PosArchivedContested {
		t.Fatalf("after 2 ignores status = %q, want %q", afterIgnores[p1ID].Status, PosArchivedContested)
	}

	// 90 days untouched archives both sides of the contested pair.
	after90d, _ := FoldEvents([]StanceEvent{baseOld, conflictEv}, time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC))
	for id, p := range after90d {
		if p.Status != PosArchivedContested {
			t.Fatalf("position %s after >90d untouched = %q, want %q", id, p.Status, PosArchivedContested)
		}
	}
}

func TestStore_TornTailRepairRollingArchiveAndForgetSources(t *testing.T) {
	dir := t.TempDir()

	evA := StanceEvent{
		EventID:        "ev2-store-a",
		Kind:           EventKindExtract,
		Day:            "2026-12-15",
		RecordedAt:     "2026-12-15T10:00:00Z",
		Source:         "S2",
		Ref:            "chats/srca-room1",
		Domain:         DomainWork,
		Topic:          "queue backpressure",
		SpeechAct:      ActDecide,
		EpistemicAuth:  AuthVerifiedSelf,
		Commitment:     CommitHardDecision,
		ReactionQuote:  "Always bound worker queues with explicit backpressure.",
		Proposition:    "Bound worker queues with explicit backpressure.",
		LinkerRelation: RelNew,
	}
	evB := StanceEvent{
		EventID:        "ev2-store-b",
		Kind:           EventKindExtract,
		Day:            "2026-12-16",
		RecordedAt:     "2026-12-16T10:00:00Z",
		Source:         "S2",
		Ref:            "chats/srcb-room2",
		Domain:         DomainWork,
		Topic:          "retry jitter",
		SpeechAct:      ActDecide,
		EpistemicAuth:  AuthVerifiedSelf,
		Commitment:     CommitHardDecision,
		ReactionQuote:  "Add jitter to every external retry loop.",
		Proposition:    "Add jitter to every external retry loop.",
		LinkerRelation: RelNew,
	}

	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{evA, evB}, time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)); err != nil {
		rel()
		t.Fatal(err)
	}
	if err := SaveProcessedRefsLocked(dir, &ProcessedRefsState{
		Version:   StateVersion,
		UpdatedAt: "2026-12-18T00:00:00Z",
		Refs: map[string]string{
			"chats/srca-room1": "fp-a",
			"chats/srcb-room2": "fp-b",
		},
	}); err != nil {
		rel()
		t.Fatal(err)
	}
	rel()

	// Simulate crash mid-append: append a torn incomplete JSON fragment at EOF.
	f, err := os.OpenFile(EventsPath(dir), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"event_id":"ev2-torn-crash","proposition":"incomp`); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	evs, repaired, err := LoadEventsAndRepair(dir)
	if err != nil {
		t.Fatalf("LoadEventsAndRepair err: %v", err)
	}
	if !repaired {
		t.Fatalf("expected repaired=true after torn tail")
	}
	if len(evs) != 2 {
		t.Fatalf("recovered events = %d, want 2", len(evs))
	}
	// Second load must report clean (repaired=false).
	_, repaired2, err := LoadEventsAndRepair(dir)
	if err != nil || repaired2 {
		t.Fatalf("second load repaired=%v err=%v, want false/nil", repaired2, err)
	}

	// Zero-hit ForgetSources MUST perform zero disk writes (file mtimes unchanged).
	evStatBefore, _ := os.Stat(EventsPath(dir))
	posStatBefore, _ := os.Stat(PositionsPath(dir))
	procStatBefore, _ := os.Stat(ProcessedRefsPath(dir))

	remZero, err := ForgetSources(dir, func(ref string) bool { return strings.Contains(ref, "nonexistent-") })
	if err != nil || remZero != 0 {
		t.Fatalf("zero-hit ForgetSources = (%d, %v), want (0, nil)", remZero, err)
	}
	evStatAfter, _ := os.Stat(EventsPath(dir))
	posStatAfter, _ := os.Stat(PositionsPath(dir))
	procStatAfter, _ := os.Stat(ProcessedRefsPath(dir))
	if !evStatBefore.ModTime().Equal(evStatAfter.ModTime()) ||
		!posStatBefore.ModTime().Equal(posStatAfter.ModTime()) ||
		!procStatBefore.ModTime().Equal(procStatAfter.ModTime()) {
		t.Fatalf("zero-hit ForgetSources modified sidecar file mtimes")
	}

	// Matching ForgetSources removes srca-* from events, processed-refs, and refolds positions.json.
	remHit, err := ForgetSources(dir, func(ref string) bool { return strings.HasPrefix(ref, "chats/srca-") })
	if err != nil || remHit == 0 {
		t.Fatalf("matching ForgetSources = (%d, %v), want >0 and nil", remHit, err)
	}
	evsAfter, _, err := LoadEventsReadOnly(dir)
	if err != nil || len(evsAfter) != 1 || evsAfter[0].Ref != "chats/srcb-room2" {
		t.Fatalf("events after forget = %+v, err=%v", evsAfter, err)
	}
	procAfter, err := LoadProcessedRefs(dir)
	if err != nil || procAfter.Refs["chats/srca-room1"] != "" || procAfter.Refs["chats/srcb-room2"] == "" {
		t.Fatalf("processed-refs after forget = %+v, err=%v", procAfter, err)
	}
	posAfter, err := LoadPositions(dir)
	if err != nil || len(posAfter.Positions) != 1 {
		t.Fatalf("positions after forget = %+v, err=%v", posAfter, err)
	}

	// Concurrent writers under -race must not race or lose events.
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			unlock, lerr := AcquireFileLock(dir)
			if lerr != nil {
				t.Errorf("AcquireFileLock %d: %v", idx, lerr)
				return
			}
			defer unlock()
			ev := StanceEvent{
				EventID:        fmt.Sprintf("ev2-conc-%d", idx),
				Kind:           EventKindExtract,
				Day:            "2026-12-18",
				RecordedAt:     "2026-12-18T12:00:00Z",
				Source:         "S2",
				Ref:            fmt.Sprintf("chats/conc-%d", idx),
				Domain:         DomainWork,
				Topic:          fmt.Sprintf("topic-%d", idx),
				SpeechAct:      ActAssert,
				EpistemicAuth:  AuthVerifiedSelf,
				Commitment:     CommitHardDecision,
				ReactionQuote:  fmt.Sprintf("Concurrent policy statement number %d.", idx),
				Proposition:    fmt.Sprintf("Concurrent policy statement number %d.", idx),
				LinkerRelation: RelNew,
			}
			if _, _, _, aerr := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{ev}, time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)); aerr != nil {
				t.Errorf("AppendAndFoldIncrementalLocked %d: %v", idx, aerr)
			}
		}(g)
	}
	wg.Wait()
	allConc, _, err := LoadEventsReadOnly(dir)
	if err != nil || len(allConc) != 7 {
		t.Fatalf("events after concurrent appends = %d (err=%v), want 7", len(allConc), err)
	}
}

func TestStanceV2_NoGPTRouteAndZeroHistoryExtract(t *testing.T) {
	u := Unit{
		Source:          "S2",
		Ref:             "chats/dm-routing",
		Day:             "2026-12-18",
		UnitKind:        "dm",
		SpeakerStatus:   AuthVerifiedSelf,
		SpeakerVerified: true,
		OwnerLines:      []string{"Never deploy unreviewed schema changes to production."},
		Body:            "[OWNER] Owner: Never deploy unreviewed schema changes to production.",
	}

	// 1. GPT-only route fails closed with stance.ErrNoAllowedModel.
	gptRoute := &model.Route{
		Primary: []string{"gpt-5.4", "openai/o3"},
		Long:    "o4mini",
		Short:   "codex-latest",
	}
	fm := &fakeV2Model{}
	if _, err := ExtractUnit(context.Background(), fm, gptRoute, u); !errors.Is(err, stance.ErrNoAllowedModel) {
		t.Fatalf("GPT-only route err = %v, want ErrNoAllowedModel", err)
	}
	if fm.calls.Load() != 0 {
		t.Fatalf("GPT-only route called model %d times, want 0", fm.calls.Load())
	}

	// 2. Unauthorized response model fails closed post-response.
	goodRoute := stance.DefaultNoGPTRoute()
	badRespModel := &fakeV2Model{
		respModel:    "gpt-4o",
		extractReply: `{"candidates":[]}`,
	}
	if _, err := ExtractUnit(context.Background(), badRespModel, goodRoute, u); !errors.Is(err, stance.ErrNoAllowedModel) {
		t.Fatalf("forbidden response model err = %v, want ErrNoAllowedModel", err)
	}

	// 3. Valid non-GPT route verifies zero historical records in extract payload
	//    and writes metrics-daily.jsonl with zero raw quotes.
	var sawUserPayload string
	goodModel := &fakeV2Model{
		respModel: "gemini-2.5-flash",
		extractReply: `{"candidates":[{
			"domain":"work",
			"topic":"schema change reviews",
			"speech_act":"assert",
			"commitment":"hard_decision",
			"reaction_quote":"Never deploy unreviewed schema changes to production.",
			"proposition":"Require review before deploying schema changes to production."
		}]}`,
		onCall: func(r model.Request) {
			if r.Step == extractModelStep {
				sawUserPayload = r.User
			}
		},
	}
	dir := t.TempDir()
	rep, err := ApplyUnitsUnlocked(context.Background(), dir, goodModel, goodRoute, []Unit{u}, RunOptions{
		Day:           "2026-12-18",
		Mode:          "shadow",
		SkipProcessed: true,
	})
	if err != nil {
		t.Fatalf("ApplyUnitsUnlocked err: %v", err)
	}
	if rep.ExchangeEvents != 1 {
		t.Fatalf("ExchangeEvents = %d, want 1", rep.ExchangeEvents)
	}
	var payloadKeys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(sawUserPayload), &payloadKeys); err != nil {
		t.Fatalf("unmarshal extract payload: %v", err)
	}
	if _, hasExisting := payloadKeys["existing_records"]; hasExisting {
		t.Fatalf("extract payload must inject ZERO historical records")
	}
	if _, hasPositions := payloadKeys["positions"]; hasPositions {
		t.Fatalf("extract payload must inject ZERO historical positions")
	}
	// Verify metrics-daily.jsonl contains zero raw quotes or source refs.
	metricsRaw, err := os.ReadFile(MetricsDailyPath(dir))
	if err != nil {
		t.Fatalf("read metrics-daily.jsonl: %v", err)
	}
	if strings.Contains(string(metricsRaw), "Never deploy unreviewed") || strings.Contains(string(metricsRaw), "chats/dm-routing") {
		t.Fatalf("metrics-daily.jsonl leaked raw quote or ref: %s", string(metricsRaw))
	}
	// Verify zero primary state files were created.
	for _, forbidden := range []string{"state.json", "stances-state.json"} {
		if _, err := os.Stat(filepath.Join(dir, forbidden)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected primary state file created: %s", forbidden)
		}
	}
}

// TestRedline_RefineCannotSilentlyOverwriteHeld verifies that:
//   - A Linker returning RelRefine with a contradictory proposition or replaced
//     condition MUST NEVER mutate target.Proposition or target.Condition in place;
//     it MUST downgrade to RelContested with dual retention.
//   - A non-contradictory RelRefine MUST also preserve target.Proposition and
//     target.Condition verbatim, recording RefinedByIDs and provenance only.
//   - RelCoexistConditional with missing or identical conditions MUST downgrade
//     to RelContested rather than creating unlinked contradictory held positions.
func TestRedline_RefineCannotSilentlyOverwriteHeld(t *testing.T) {
	evHeld := StanceEvent{
		EventID:        "ev2-refine-base",
		Seq:            1,
		Kind:           EventKindExtract,
		Day:            "2026-12-01",
		RecordedAt:     "2026-12-01T10:00:00Z",
		Source:         "S2",
		Ref:            "chats/dm-db",
		Domain:         DomainWork,
		Topic:          "primary database",
		Projects:       []string{"proj-alpha"},
		SpeechAct:      ActDecide,
		EpistemicAuth:  AuthVerifiedSelf,
		Commitment:     CommitConditional,
		ReactionQuote:  "Keep Postgres as the primary database when multi-writer consistency is required.",
		Proposition:    "Keep Postgres as the primary database.",
		Condition:      "When multi-writer consistency is required.",
		LinkerRelation: RelNew,
	}
	baseMap, _ := FoldEvents([]StanceEvent{evHeld}, time.Time{})
	var baseID string
	for id := range baseMap {
		baseID = id
	}

	// 1. Contradictory proposition delivered via RelRefine -> MUST NOT overwrite;
	//    must downgrade to contested with original Proposition & Condition intact.
	evContradict := StanceEvent{
		EventID:          "ev2-refine-contradict",
		Seq:              2,
		Kind:             EventKindExtract,
		Day:              "2026-12-10",
		RecordedAt:       "2026-12-10T10:00:00Z",
		Source:           "S2",
		Ref:              "chats/room-db",
		Domain:           DomainWork,
		Topic:            "primary database",
		Projects:         []string{"proj-alpha"},
		SpeechAct:        ActDecide,
		EpistemicAuth:    AuthVerifiedSelf,
		Commitment:       CommitHardDecision,
		ReactionQuote:    "Use SQLite embedded storage as the primary database instead.",
		Proposition:      "Use SQLite embedded storage as the primary database.",
		Condition:        "Only for single-node local runs.",
		LinkerRelation:   RelRefine,
		LinkedPositionID: baseID,
	}
	dec, silentBlocked, _ := EnforceLinkDecision(evContradict, LinkDecision{
		Relation:         RelRefine,
		TargetPositionID: baseID,
	}, baseMap)
	if !silentBlocked || dec.Relation != RelContested {
		t.Fatalf("contradictory refine guard = (%q, silentBlocked=%v), want (contested, true)", dec.Relation, silentBlocked)
	}
	folded, stats := FoldEvents([]StanceEvent{evHeld, evContradict}, time.Time{})
	if stats.SilentSupersedeBlocked == 0 {
		t.Fatalf("expected SilentSupersedeBlocked > 0 on contradictory refine")
	}
	if folded[baseID].Proposition != evHeld.Proposition {
		t.Fatalf("held Proposition mutated: got %q, want %q", folded[baseID].Proposition, evHeld.Proposition)
	}
	if folded[baseID].Condition != evHeld.Condition {
		t.Fatalf("held Condition mutated: got %q, want %q", folded[baseID].Condition, evHeld.Condition)
	}
	if sum := SummarizePositions(folded); sum.Contested != 2 || sum.Superseded != 0 {
		t.Fatalf("expected dual retention in contested: summary=%+v", sum)
	}

	// 2. Additive non-contradictory refine -> target Proposition & Condition stay immutable,
	//    provenance + RefinedByIDs are appended.
	evAdditive := StanceEvent{
		EventID:          "ev2-refine-additive",
		Seq:              2,
		Kind:             EventKindExtract,
		Day:              "2026-12-12",
		RecordedAt:       "2026-12-12T10:00:00Z",
		Source:           "docs",
		Ref:              "docs/doc-db-spec",
		Domain:           DomainWork,
		Topic:            "primary database",
		Projects:         []string{"proj-alpha"},
		SpeechAct:        ActAssert,
		EpistemicAuth:    AuthVerifiedSelf,
		Commitment:       CommitHardDecision,
		ReactionQuote:    "Keep Postgres as the primary database with automated daily snapshots.",
		Proposition:      "Keep Postgres as the primary database with automated daily snapshots.",
		LinkerRelation:   RelRefine,
		LinkedPositionID: baseID,
	}
	foldedAdd, _ := FoldEvents([]StanceEvent{evHeld, evAdditive}, time.Time{})
	if foldedAdd[baseID].Proposition != evHeld.Proposition || foldedAdd[baseID].Condition != evHeld.Condition {
		t.Fatalf("additive refine mutated immutable target fields: prop=%q cond=%q", foldedAdd[baseID].Proposition, foldedAdd[baseID].Condition)
	}
	if len(foldedAdd[baseID].RefinedByIDs) != 1 || foldedAdd[baseID].RefinedByIDs[0] != evAdditive.EventID {
		t.Fatalf("RefinedByIDs = %v, want [%s]", foldedAdd[baseID].RefinedByIDs, evAdditive.EventID)
	}

	// 3. RelCoexistConditional without distinct conditions -> downgraded to contested.
	evUncondA := StanceEvent{
		EventID:        "ev2-coexist-a",
		Seq:            1,
		Kind:           EventKindExtract,
		Day:            "2026-12-01",
		RecordedAt:     "2026-12-01T10:00:00Z",
		Source:         "S2",
		Ref:            "chats/dm-coexist",
		Domain:         DomainWork,
		Topic:          "queue mode",
		SpeechAct:      ActDecide,
		EpistemicAuth:  AuthVerifiedSelf,
		Commitment:     CommitHardDecision,
		ReactionQuote:  "Always run queue consumers synchronously.",
		Proposition:    "Run queue consumers synchronously.",
		LinkerRelation: RelNew,
	}
	coMap, _ := FoldEvents([]StanceEvent{evUncondA}, time.Time{})
	var coID string
	for id := range coMap {
		coID = id
	}
	evUncondB := StanceEvent{
		EventID:          "ev2-coexist-b",
		Seq:              2,
		Kind:             EventKindExtract,
		Day:              "2026-12-05",
		RecordedAt:       "2026-12-05T10:00:00Z",
		Source:           "S2",
		Ref:              "chats/dm-coexist",
		Domain:           DomainWork,
		Topic:            "queue mode",
		SpeechAct:        ActDecide,
		EpistemicAuth:    AuthVerifiedSelf,
		Commitment:       CommitHardDecision,
		ReactionQuote:    "Run queue consumers asynchronously.",
		Proposition:      "Run queue consumers asynchronously.",
		LinkerRelation:   RelCoexistConditional,
		LinkedPositionID: coID,
	}
	coFolded, coStats := FoldEvents([]StanceEvent{evUncondA, evUncondB}, time.Time{})
	if coStats.SilentSupersedeBlocked == 0 || SummarizePositions(coFolded).Contested != 2 {
		t.Fatalf("unconditioned coexist_conditional must downgrade to contested: stats=%+v sum=%+v", coStats, SummarizePositions(coFolded))
	}
}

// TestRedline_ShortRebuttalDualTrackTightened verifies that:
//   - Ambiguous short token present in both other and owner lines MUST be rejected.
//   - Short token embedded inside a longer owner sentence ("不行吗？我看可以") MUST be rejected.
//   - Short token appearing before the stimulus or outside adjacency window MUST be rejected.
//   - Clean adjacent exact/short-particle owner rebuttal ("不行" / "暂缓吧") MUST pass.
func TestRedline_ShortRebuttalDualTrackTightened(t *testing.T) {
	t.Run("ambiguous_short_word_in_both_owner_and_other_rejected", func(t *testing.T) {
		bodyLines := []UnitLine{
			{N: 1, Speaker: "Pat", Body: "不行就按原计划周五上线", IsOther: true},
			{N: 2, Speaker: "Owner", Body: "不行吗？我看可以", IsOwner: true},
		}
		src := SpeakerContext{
			Source:          "S2",
			Ref:             "chats/room-ambig",
			Day:             "2026-12-18",
			SpeakerStatus:   AuthVerifiedSelf,
			SpeakerVerified: true,
			BodyLines:       bodyLines,
			UnitBody:        FormatUnitLines(bodyLines, true),
		}
		out := ValidateCandidate(Candidate{
			Domain:        DomainWork,
			Topic:         "friday release",
			SpeechAct:     ActVeto,
			Commitment:    CommitHardDecision,
			Stimulus:      &StimulusContext{SpeakerRole: StimulusRoleOther, Quote: "按原计划周五上线"},
			ReactionQuote: "不行",
			Proposition:   "Reject releasing on Friday.",
		}, src)
		if out.Reject != RejectShortRebuttalAmbiguous {
			t.Fatalf("ambiguous short rebuttal reject = %q, want %q", out.Reject, RejectShortRebuttalAmbiguous)
		}
	})

	t.Run("short_token_inside_long_owner_clause_rejected", func(t *testing.T) {
		bodyLines := []UnitLine{
			{N: 1, Speaker: "Pat", Body: "Should we launch the beta channel Friday?", IsOther: true},
			{N: 2, Speaker: "Owner", Body: "不行吗？我觉得周五发布完全可以接受", IsOwner: true},
		}
		src := SpeakerContext{
			Source:          "S2",
			Ref:             "chats/room-clause",
			Day:             "2026-12-18",
			SpeakerStatus:   AuthVerifiedSelf,
			SpeakerVerified: true,
			BodyLines:       bodyLines,
			UnitBody:        FormatUnitLines(bodyLines, true),
		}
		out := ValidateCandidate(Candidate{
			Domain:        DomainWork,
			Topic:         "beta launch",
			SpeechAct:     ActVeto,
			Commitment:    CommitHardDecision,
			Stimulus:      &StimulusContext{SpeakerRole: StimulusRoleOther, Quote: "Should we launch the beta channel Friday?"},
			ReactionQuote: "不行",
			Proposition:   "Reject launching beta Friday.",
		}, src)
		if out.Reject != RejectShortRebuttalAmbiguous {
			t.Fatalf("short token in longer owner clause reject = %q, want %q", out.Reject, RejectShortRebuttalAmbiguous)
		}
	})

	t.Run("short_rebuttal_before_or_far_from_stimulus_rejected", func(t *testing.T) {
		bodyLines := []UnitLine{
			{N: 1, Speaker: "Owner", Body: "不行", IsOwner: true},
			{N: 2, Speaker: "Pat", Body: "Should we drop audit logs from the export pipeline?", IsOther: true},
			{N: 3, Speaker: "Pat", Body: "Filler turn one.", IsOther: true},
			{N: 4, Speaker: "Pat", Body: "Filler turn two.", IsOther: true},
			{N: 5, Speaker: "Pat", Body: "Filler turn three.", IsOther: true},
			{N: 6, Speaker: "Pat", Body: "Filler turn four.", IsOther: true},
			{N: 7, Speaker: "Pat", Body: "Filler turn five.", IsOther: true},
			{N: 8, Speaker: "Owner", Body: "暂缓吧", IsOwner: true},
		}
		src := SpeakerContext{
			Source:          "S2",
			Ref:             "chats/room-dist",
			Day:             "2026-12-18",
			SpeakerStatus:   AuthVerifiedSelf,
			SpeakerVerified: true,
			BodyLines:       bodyLines,
			UnitBody:        FormatUnitLines(bodyLines, true),
		}
		// Appears BEFORE stimulus -> unadjacent.
		before := ValidateCandidate(Candidate{
			Domain:        DomainWork,
			Topic:         "audit logs",
			SpeechAct:     ActVeto,
			Commitment:    CommitHardDecision,
			Stimulus:      &StimulusContext{SpeakerRole: StimulusRoleOther, Quote: "Should we drop audit logs from the export pipeline?"},
			ReactionQuote: "不行",
			Proposition:   "Keep audit logs.",
		}, src)
		if before.Reject != RejectShortRebuttalUnadjacent {
			t.Fatalf("short rebuttal before stimulus reject = %q, want %q", before.Reject, RejectShortRebuttalUnadjacent)
		}
		// Appears 6 lines AFTER stimulus (> shortRebuttalMaxLineAdvance=4) -> unadjacent.
		far := ValidateCandidate(Candidate{
			Domain:        DomainWork,
			Topic:         "audit logs",
			SpeechAct:     ActRebut,
			Commitment:    CommitHardDecision,
			Stimulus:      &StimulusContext{SpeakerRole: StimulusRoleOther, Quote: "Should we drop audit logs from the export pipeline?"},
			ReactionQuote: "暂缓",
			Proposition:   "Delay dropping audit logs.",
		}, src)
		if far.Reject != RejectShortRebuttalUnadjacent {
			t.Fatalf("short rebuttal too far from stimulus reject = %q, want %q", far.Reject, RejectShortRebuttalUnadjacent)
		}
	})
}

// TestRedline_ExploringNeverMutatedToHeldInPlace verifies that:
// When a qualified verified_self decide event links via corroborate or refine
// to an existing exploring position, the old exploring position MUST stay
// exploring (never promoted in place), and a brand-new held position carrying
// the decide event's proposition MUST be created with PromotedToIDs linkage.
func TestRedline_ExploringNeverMutatedToHeldInPlace(t *testing.T) {
	probeEv := StanceEvent{
		EventID:        "ev2-exp-probe",
		Seq:            1,
		Kind:           EventKindExtract,
		Day:            "2026-12-01",
		RecordedAt:     "2026-12-01T10:00:00Z",
		Source:         "S2",
		Ref:            "chats/dm-vendor",
		Domain:         DomainWork,
		Topic:          "external billing vendor",
		SpeechAct:      ActProbe,
		EpistemicAuth:  AuthVerifiedSelf,
		Commitment:     CommitExploring,
		ReactionQuote:  "Should we consider evaluating an external billing vendor?",
		Proposition:    "Consider evaluating an external billing vendor.",
		LinkerRelation: RelNew,
	}
	initMap, _ := FoldEvents([]StanceEvent{probeEv}, time.Time{})
	var expID string
	for id := range initMap {
		expID = id
	}

	for _, rel := range []string{RelCorroborate, RelRefine} {
		t.Run("relation_"+rel, func(t *testing.T) {
			decideEv := StanceEvent{
				EventID:          "ev2-exp-decide-" + rel,
				Seq:              2,
				Kind:             EventKindExtract,
				Day:              "2026-12-10",
				RecordedAt:       "2026-12-10T10:00:00Z",
				Source:           "S2",
				Ref:              "chats/dm-vendor",
				Domain:           DomainWork,
				Topic:            "external billing vendor",
				SpeechAct:        ActDecide,
				EpistemicAuth:    AuthVerifiedSelf,
				Commitment:       CommitHardDecision,
				ReactionQuote:    "We decided to adopt vendor-alpha for external billing.",
				Proposition:      "Adopt vendor-alpha for external billing.",
				LinkerRelation:   rel,
				LinkedPositionID: expID,
			}
			folded, _ := FoldEvents([]StanceEvent{probeEv, decideEv}, time.Time{})
			if len(folded) != 2 {
				t.Fatalf("expected 2 positions (unchanged exploring + new held), got %d", len(folded))
			}
			oldPos := folded[expID]
			if oldPos == nil || oldPos.Status != PosExploring {
				t.Fatalf("old exploring position mutated: %+v", oldPos)
			}
			if oldPos.Proposition != probeEv.Proposition {
				t.Fatalf("old exploring proposition changed: %q", oldPos.Proposition)
			}
			if len(oldPos.PromotedToIDs) != 1 {
				t.Fatalf("expected PromotedToIDs link on exploring record, got %v", oldPos.PromotedToIDs)
			}
			newPos := folded[oldPos.PromotedToIDs[0]]
			if newPos == nil || newPos.Status != PosHeld || newPos.Proposition != decideEv.Proposition {
				t.Fatalf("new held position mismatch: %+v", newPos)
			}
		})
	}
}

// TestSelfRetract_StrictWordingAndTopicOverlap verifies that:
//   - Bare operational "撤回" ("把这个 PR 撤回") must NOT trigger self_retract.
//   - Self-retract targeting an unrelated topic must NOT supersede that target.
func TestSelfRetract_StrictWordingAndTopicOverlap(t *testing.T) {
	if HasExplicitSelfRetractSignal("把这个 PR 撤回吧，流水线还没过") {
		t.Fatalf("bare operational 撤回 must not qualify as self-retract")
	}
	if !HasExplicitSelfRetractSignal("我撤回之前关于单区部署的决定") {
		t.Fatalf("first-person 我撤回 should qualify as self-retract")
	}

	unrelatedTarget := &Position{
		PositionID:  "pos2-unrelated",
		Domain:      DomainWork,
		Topic:       "office seating plan",
		Proposition: "Assign quiet desks near the north window.",
		Status:      PosHeld,
	}
	retractEv := StanceEvent{
		EventID:        "ev2-retract-mismatch",
		Domain:         DomainWork,
		Topic:          "database replication",
		SpeechAct:      ActRetract,
		EpistemicAuth:  AuthVerifiedSelf,
		Commitment:     CommitHardDecision,
		ReactionQuote:  "I retract my earlier database replication proposal.",
		Proposition:    "Use asynchronous replication for read replicas.",
		SupersedeBasis: SupersedeBasisSelfRetract,
	}
	if IsExplicitSupersedeAllowed(retractEv, unrelatedTarget) {
		t.Fatalf("self_retract without topic overlap must not supersede unrelated target")
	}
}

// TestStore_IncrementalCommitLargeHistoryBoundedAndCtxCancel verifies bounded
// incremental commits, cross-month rotation, corruption quarantine, crash-residue
// self-healing, atomic mid-link ctx cancellation, and post-extraction privacy filtering.
func TestStore_IncrementalCommitLargeHistoryBoundedAndCtxCancel(t *testing.T) {
	t.Run("large_history_incremental_commit_fast_and_hot_snapshot_bounded", func(t *testing.T) {
		dir := t.TempDir()
		// Seed 12,000 archived events across 3 gzip archive files + realistic
		// positions.json containing 5,000 aged terminal positions and 120 active
		// positions (matching real long-term history rather than an empty map).
		archDir := ArchivePath(dir)
		if err := os.MkdirAll(archDir, 0o700); err != nil {
			t.Fatal(err)
		}
		const totalSeed = 12000
		const perArch = 4000
		const agedTerminalCount = 5000
		const activeCount = 120
		var seq uint64
		for a := 0; a < 3; a++ {
			archPath := filepath.Join(archDir, fmt.Sprintf("events-2026-%02d-seed.jsonl.gz", a+9))
			evs := make([]StanceEvent, 0, perArch)
			for i := 0; i < perArch; i++ {
				seq++
				evs = append(evs, StanceEvent{
					EventID:        fmt.Sprintf("ev2-seed-%05d", seq),
					Seq:            seq,
					Kind:           EventKindExtract,
					Day:            "2026-11-15",
					RecordedAt:     "2026-11-15T10:00:00Z",
					Source:         "S2",
					Ref:            fmt.Sprintf("chats/seed-%02d", a),
					Domain:         DomainWork,
					Topic:          fmt.Sprintf("topic-%03d", i%100),
					SpeechAct:      ActAssert,
					EpistemicAuth:  AuthVerifiedSelf,
					Commitment:     CommitHardDecision,
					ReactionQuote:  "Seeded synthetic engineering statement.",
					Proposition:    fmt.Sprintf("Seeded engineering proposition %d.", seq),
					LinkerRelation: RelNew,
				})
			}
			if err := writeTestGzipArchive(archPath, evs); err != nil {
				t.Fatal(err)
			}
		}
		seedPositions := make(map[string]*Position, agedTerminalCount+activeCount)
		for i := 0; i < agedTerminalCount; i++ {
			status := PosRetired
			ts := "2026-08-01T00:00:00Z" // >130 days old -> well past terminal grace cutoff
			if i%3 == 1 {
				status = PosSuperseded
				ts = "2026-10-01T00:00:00Z"
			} else if i%3 == 2 {
				status = PosArchivedContested
				ts = "2026-07-01T00:00:00Z"
			}
			pid := fmt.Sprintf("pos2-old-%05d", i)
			seedPositions[pid] = &Position{
				PositionID:     pid,
				Domain:         DomainWork,
				Topic:          fmt.Sprintf("old-topic-%04d", i),
				Proposition:    fmt.Sprintf("Aged terminal proposition %d.", i),
				EpistemicAuth:  AuthVerifiedSelf,
				Commitment:     CommitExploring,
				Status:         status,
				EventIDs:       []string{fmt.Sprintf("ev2-old-%05d", i)},
				EventCount:     1,
				SourceRefs:     []string{fmt.Sprintf("chats/old-%04d", i)},
				SourceRefCount: 1,
				CreatedAt:      ts,
				UpdatedAt:      ts,
				LastTouchedAt:  ts,
			}
		}
		for i := 0; i < activeCount; i++ {
			pid := fmt.Sprintf("pos2-act-%04d", i)
			seedPositions[pid] = &Position{
				PositionID:     pid,
				Domain:         DomainWork,
				Topic:          fmt.Sprintf("active-topic-%03d", i),
				Proposition:    fmt.Sprintf("Active engineering rule %d.", i),
				EpistemicAuth:  AuthVerifiedSelf,
				Commitment:     CommitHardDecision,
				Status:         PosHeld,
				EventIDs:       []string{fmt.Sprintf("ev2-act-%04d", i)},
				EventCount:     1,
				SourceRefs:     []string{fmt.Sprintf("chats/act-%03d", i)},
				SourceRefCount: 1,
				CreatedAt:      "2026-12-10T00:00:00Z",
				UpdatedAt:      "2026-12-10T00:00:00Z",
				LastTouchedAt:  "2026-12-10T00:00:00Z",
			}
		}
		seedSnap := &PositionsSnapshot{
			Version:     StateVersion,
			UpdatedAt:   "2026-12-18T00:00:00Z",
			LastSeq:     totalSeed,
			ActiveMonth: "2026-12",
			Positions:   seedPositions,
		}
		if err := writeJSONAtomic(StoreDir(dir), PositionsFile, seedSnap); err != nil {
			t.Fatal(err)
		}

		// First commit deterministically prunes all 5,000 aged terminal positions out of
		// the hot snapshot; subsequent commits operate strictly on the bounded active set.
		rel, err := AcquireFileLock(dir)
		if err != nil {
			t.Fatal(err)
		}
		commitTime := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
		firstEv := StanceEvent{
			EventID:        "ev2-inc-prune-trigger",
			Kind:           EventKindExtract,
			Day:            "2026-12-18",
			RecordedAt:     "2026-12-18T12:00:00Z",
			Source:         "S2",
			Ref:            "chats/inc-trigger",
			Domain:         DomainWork,
			Topic:          "inc-topic-trigger",
			SpeechAct:      ActDecide,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Prune aged terminal positions from hot snapshot.",
			Proposition:    "Prune aged terminal positions from hot snapshot.",
			LinkerRelation: RelNew,
		}
		_, prunedSnap, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{firstEv}, commitTime)
		if err != nil {
			rel()
			t.Fatalf("prune trigger commit failed: %v", err)
		}
		if len(prunedSnap.Positions) != activeCount+1 {
			rel()
			t.Fatalf("hot positions after pruning aged terminals = %d, want %d", len(prunedSnap.Positions), activeCount+1)
		}

		// Measure steady-state latency and allocation ceiling over 10 subsequent commits.
		var memBefore, memAfter runtime.MemStats
		runtime.ReadMemStats(&memBefore)
		t0 := time.Now()
		for i := 0; i < 10; i++ {
			ev := StanceEvent{
				EventID:        fmt.Sprintf("ev2-inc-%03d", i),
				Kind:           EventKindExtract,
				Day:            "2026-12-18",
				RecordedAt:     "2026-12-18T12:00:00Z",
				Source:         "S2",
				Ref:            fmt.Sprintf("chats/inc-%03d", i),
				Domain:         DomainWork,
				Topic:          fmt.Sprintf("inc-topic-%03d", i),
				SpeechAct:      ActDecide,
				EpistemicAuth:  AuthVerifiedSelf,
				Commitment:     CommitHardDecision,
				ReactionQuote:  "Keep incremental commits strictly bounded.",
				Proposition:    fmt.Sprintf("Incremental commit rule %d.", i),
				LinkerRelation: RelNew,
			}
			appended, snap, _, aerr := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{ev}, commitTime)
			if aerr != nil {
				rel()
				t.Fatalf("incremental commit %d failed: %v", i, aerr)
			}
			wantSeq := uint64(totalSeed + 1 + i + 1)
			if len(appended) != 1 || appended[0].Seq != wantSeq {
				rel()
				t.Fatalf("commit %d seq=%v want %d", i, appended, wantSeq)
			}
			if snap.LastSeq != wantSeq {
				rel()
				t.Fatalf("snap.LastSeq = %d, want %d", snap.LastSeq, wantSeq)
			}
		}
		elapsed := time.Since(t0)
		runtime.ReadMemStats(&memAfter)
		rel()
		if elapsed > 3*time.Second {
			t.Fatalf("10 incremental commits over 12k archived events + active positions took %v, expected < 3s", elapsed)
		}
		allocDeltaMiB := float64(memAfter.TotalAlloc-memBefore.TotalAlloc) / (1024 * 1024)
		// 10 steady-state commits over ~130 active positions should allocate well under 32 MiB total
		// (decompressing 12,000 archived events × 10 or retaining 5,000 positions would blow past this).
		if allocDeltaMiB > 32.0 {
			t.Fatalf("10 incremental commits allocated %.2f MiB, expected < 32 MiB", allocDeltaMiB)
		}

		// Cross-month rotation check: committing in 2027-01 rotates 2026-12 events.jsonl.
		rel2, err := AcquireFileLock(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, snapNextMonth, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{{
			EventID:        "ev2-next-month",
			Kind:           EventKindExtract,
			Day:            "2027-01-02",
			RecordedAt:     "2027-01-02T10:00:00Z",
			Source:         "S2",
			Ref:            "chats/inc-next",
			Domain:         DomainWork,
			Topic:          "monthly rotation",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Rotate events across calendar months.",
			Proposition:    "Rotate events across calendar months.",
			LinkerRelation: RelNew,
		}}, time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC))
		rel2()
		if err != nil {
			t.Fatalf("cross-month commit err: %v", err)
		}
		if snapNextMonth.ActiveMonth != "2027-01" {
			t.Fatalf("ActiveMonth = %q, want 2027-01", snapNextMonth.ActiveMonth)
		}
		archAfter, err := listArchiveFiles(dir)
		if err != nil || len(archAfter) != 4 {
			t.Fatalf("expected 4 archive files after cross-month rotation, got %d (err=%v)", len(archAfter), err)
		}
	})

	t.Run("mid_file_corruption_quarantined_metadata_only_and_zero_forgotten_residue", func(t *testing.T) {
		dir := t.TempDir()
		sub := StoreDir(dir)
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		ev1 := StanceEvent{
			EventID:        "ev2-mid-1",
			Seq:            1,
			Kind:           EventKindExtract,
			Day:            "2026-12-18",
			RecordedAt:     "2026-12-18T10:00:00Z",
			Source:         "S2",
			Ref:            "chats/srcbad-1",
			Domain:         DomainWork,
			Topic:          "mid corrupt test",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "First valid event before mid corruption.",
			Proposition:    "First valid event before mid corruption.",
			LinkerRelation: RelNew,
		}
		ev2 := StanceEvent{
			EventID:        "ev2-mid-2",
			Seq:            2,
			Kind:           EventKindExtract,
			Day:            "2026-12-18",
			RecordedAt:     "2026-12-18T11:00:00Z",
			Source:         "S2",
			Ref:            "chats/srckeep-2",
			Domain:         DomainWork,
			Topic:          "surviving event",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Second valid event after mid corruption.",
			Proposition:    "Second valid event after mid corruption.",
			LinkerRelation: RelNew,
		}
		b1, _ := json.Marshal(ev1)
		b2, _ := json.Marshal(ev2)
		// Embed a forgotten ref and sensitive sentinel inside the corrupt mid-file line,
		// AND plant a legacy raw quarantine file containing another sensitive sentinel.
		corruptLine := `{"event_id":"ev2-broken","ref":"chats/srcbad-corrupt","reaction_quote":"PRIVATE_CORRUPT_PAYLOAD_SENTINEL`
		raw := string(b1) + "\n" + corruptLine + "\n" + string(b2) + "\n"
		if err := os.WriteFile(EventsPath(dir), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		legacyCorruptPath := filepath.Join(sub, "events.corrupt-legacy.jsonl")
		if err := os.WriteFile(legacyCorruptPath, []byte(`{"ref":"chats/srcbad-legacy","text":"LEGACY_PRIVATE_SENTINEL"`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Plant an orphan tmp file and a crash-residual position referencing a source already absent from events.
		orphanTmp := filepath.Join(sub, ".events.jsonl-orphan.tmp")
		if err := os.WriteFile(orphanTmp, []byte("orphan raw text"), 0o600); err != nil {
			t.Fatal(err)
		}
		residueSnap := &PositionsSnapshot{
			Version: StateVersion,
			Positions: map[string]*Position{
				"pos2-residue": {
					PositionID:  "pos2-residue",
					Domain:      DomainWork,
					Topic:       "residue",
					Proposition: "Leftover position from crash.",
					Status:      PosHeld,
					SourceRefs:  []string{"chats/srcghost-9"},
				},
			},
		}
		if err := writeJSONAtomic(sub, PositionsFile, residueSnap); err != nil {
			t.Fatal(err)
		}

		// ForgetSources on srcbad succeeds over mid-file corruption, writes metadata-only
		// quarantine (zero raw text or ref), scrubs legacy raw quarantine files, and cleans orphan tmp.
		removed, err := ForgetSources(dir, func(ref string) bool { return strings.HasPrefix(ref, "chats/srcbad-") })
		if err != nil || removed == 0 {
			t.Fatalf("ForgetSources over mid-corrupt file = (%d, %v), want (>0, nil)", removed, err)
		}
		if _, err := os.Stat(orphanTmp); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected orphan tmp file to be removed during ForgetSources")
		}
		// Verify EVERY file under stance-shadow-v2/ contains ZERO forgotten refs or sensitive payloads.
		if werr := filepath.Walk(sub, func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return err
			}
			data, rerr := os.ReadFile(p)
			if rerr != nil {
				return rerr
			}
			for _, forbidden := range []string{"srcbad", "PRIVATE_CORRUPT_PAYLOAD_SENTINEL", "LEGACY_PRIVATE_SENTINEL"} {
				if strings.Contains(string(data), forbidden) {
					t.Errorf("forgotten payload %q leaked in %s", forbidden, filepath.Base(p))
				}
			}
			if strings.HasPrefix(filepath.Base(p), "events.corrupt-") && !isMetadataOnlyQuarantineFile(p) {
				t.Errorf("quarantine file %s is not strictly metadata-only: %s", filepath.Base(p), string(data))
			}
			return nil
		}); werr != nil {
			t.Fatal(werr)
		}

		// ForgetSources on srcghost heals crash-left positions.json residue even with 0 event hits.
		if err := writeJSONAtomic(sub, PositionsFile, residueSnap); err != nil {
			t.Fatal(err)
		}
		remGhost, err := ForgetSources(dir, func(ref string) bool { return strings.HasPrefix(ref, "chats/srcghost-") })
		if err != nil || remGhost == 0 {
			t.Fatalf("ForgetSources on positions residue = (%d, %v), want (>0, nil)", remGhost, err)
		}
		posAfterGhost, err := LoadPositions(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, stillThere := posAfterGhost.Positions["pos2-residue"]; stillThere {
			t.Fatalf("positions residue survived ForgetSources")
		}
	})

	t.Run("mid_link_ctx_cancel_drops_whole_unit_atomically_and_privacy_filter_blocks_model_output", func(t *testing.T) {
		dir := t.TempDir()
		rt := stance.DefaultNoGPTRoute()
		// Seed 1 existing position so linking invokes the model.
		rel, _ := AcquireFileLock(dir)
		_, _, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{{
			EventID:        "ev2-existing-link",
			Kind:           EventKindExtract,
			Day:            "2026-12-10",
			RecordedAt:     "2026-12-10T10:00:00Z",
			Source:         "S2",
			Ref:            "chats/dm-cache",
			Domain:         DomainWork,
			Topic:          "cache policy",
			SpeechAct:      ActDecide,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Keep cache policy TTL under 60 seconds.",
			Proposition:    "Keep cache policy TTL under 60 seconds.",
			LinkerRelation: RelNew,
		}}, time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))
		rel()
		if err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		var linkCalls atomic.Int32
		cancelingModel := &fakeV2Model{
			extractReply: `{"candidates":[
				{"domain":"work","topic":"cache policy","speech_act":"assert","commitment":"hard_decision","reaction_quote":"First cache policy observation line.","proposition":"First cache policy observation."},
				{"domain":"work","topic":"cache policy","speech_act":"assert","commitment":"hard_decision","reaction_quote":"Second cache policy observation line.","proposition":"Second cache policy observation."}
			]}`,
			linkReply: `{"relation":"new"}`,
			onCall: func(r model.Request) {
				if r.Step == linkerModelStep {
					if linkCalls.Add(1) == 2 {
						cancel()
					}
				}
			},
		}
		uCancel := Unit{
			Source:          "S2",
			Ref:             "chats/dm-cancel-midlink",
			Day:             "2026-12-18",
			UnitKind:        "dm",
			SpeakerStatus:   AuthVerifiedSelf,
			SpeakerVerified: true,
			OwnerLines: []string{
				"First cache policy observation line.",
				"Second cache policy observation line.",
			},
			Body: "[OWNER] Owner: First cache policy observation line.\n[OWNER] Owner: Second cache policy observation line.",
		}
		rep, err := ApplyUnitsUnlocked(ctx, dir, cancelingModel, rt, []Unit{uCancel}, RunOptions{
			Day:           "2026-12-18",
			Mode:          "shadow",
			SkipProcessed: true,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if rep.ExchangeEvents != 0 {
			t.Fatalf("mid-link cancel must not commit partial events: ExchangeEvents=%d", rep.ExchangeEvents)
		}
		evsAfter, _, _ := LoadEventsReadOnly(dir)
		if len(evsAfter) != 1 {
			t.Fatalf("events after mid-link cancel = %d, want 1 (zero partial commits)", len(evsAfter))
		}

		// Post-extraction privacy barrier drops model-emitted text matching PrivateKeywords.
		privModel := &fakeV2Model{
			extractReply: `{"candidates":[{
				"domain":"work",
				"topic":"secret-vault-key handling",
				"speech_act":"assert",
				"commitment":"hard_decision",
				"reaction_quote":"Always rotate credentials before quarterly audits.",
				"proposition":"Rotate secret-vault-key before quarterly audits."
			}]}`,
		}
		uPriv := Unit{
			Source:          "S2",
			Ref:             "chats/dm-priv-out",
			Day:             "2026-12-18",
			UnitKind:        "dm",
			SpeakerStatus:   AuthVerifiedSelf,
			SpeakerVerified: true,
			OwnerLines:      []string{"Always rotate credentials before quarterly audits."},
			Body:            "[OWNER] Owner: Always rotate credentials before quarterly audits.",
		}
		repPriv, err := ApplyUnitsUnlocked(context.Background(), dir, privModel, rt, []Unit{uPriv}, RunOptions{
			Day:             "2026-12-18",
			Mode:            "shadow",
			SkipProcessed:   true,
			PrivateKeywords: []string{"secret-vault-key"},
		})
		if err != nil {
			t.Fatalf("privacy pass err: %v", err)
		}
		if repPriv.ExchangeEvents != 0 || repPriv.PrivacyBlocked != 1 {
			t.Fatalf("expected model-emitted privacy keyword blocked: rep=%+v", repPriv)
		}
	})
}

func writeTestGzipArchive(path string, events []StanceEvent) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	gw := gzip.NewWriter(f)
	for _, ev := range events {
		b, err := json.Marshal(ev)
		if err != nil {
			_ = gw.Close()
			_ = f.Close()
			return err
		}
		b = append(b, '\n')
		if _, err := gw.Write(b); err != nil {
			_ = gw.Close()
			_ = f.Close()
			return err
		}
	}
	if err := gw.Close(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// TestStore_TornTailBeforeAppendAndCorruptArchiveResilience verifies:
//   - Appending onto an active events.jsonl with a torn unterminated tail repairs
//     the tail first so the new event never concatenates into a corrupt line, and
//     full FoldEvents(LoadEventsAndRepair) matches the incremental snapshot.
//   - Rotating an active file that had a torn tail repairs it before gzipping so
//     subsequent ForgetSources succeeds cleanly.
//   - Corrupt lines inside an existing gzip archive are skipped cleanly rather than
//     blocking ForgetSources or bootstrap recovery.
func TestStore_TornTailBeforeAppendAndCorruptArchiveResilience(t *testing.T) {
	t.Run("torn_tail_repaired_before_incremental_append_and_matches_full_fold", func(t *testing.T) {
		dir := t.TempDir()
		t1 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		t2 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

		ev1 := StanceEvent{
			EventID:        "ev2-torn-1",
			Kind:           EventKindExtract,
			Day:            "2026-12-10",
			RecordedAt:     t1.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/dm-tail-1",
			Domain:         DomainWork,
			Topic:          "deploy gate",
			SpeechAct:      ActDecide,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Require canary verification before full rollout.",
			Proposition:    "Require canary verification before full rollout.",
			LinkerRelation: RelNew,
		}
		rel, err := AcquireFileLock(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{ev1}, t1); err != nil {
			rel()
			t.Fatal(err)
		}
		rel()

		// Inject a torn unterminated JSON tail directly into events.jsonl (simulating SIGKILL / short write).
		f, err := os.OpenFile(EventsPath(dir), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(`{"event_id":"ev2-torn-half","ref":"chats/dm-torn","proposition":"cut`); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()

		// Append event 2 incrementally; torn tail must be repaired BEFORE appending.
		ev2 := StanceEvent{
			EventID:        "ev2-torn-2",
			Kind:           EventKindExtract,
			Day:            "2026-12-11",
			RecordedAt:     t2.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/dm-tail-2",
			Domain:         DomainWork,
			Topic:          "backup policy",
			SpeechAct:      ActDecide,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Keep encrypted off-host backups daily.",
			Proposition:    "Keep encrypted off-host backups daily.",
			LinkerRelation: RelNew,
		}
		rel2, err := AcquireFileLock(dir)
		if err != nil {
			t.Fatal(err)
		}
		appended, snap, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{ev2}, t2)
		rel2()
		if err != nil || len(appended) != 1 {
			t.Fatalf("append after torn tail = (%d, %v), want (1, nil)", len(appended), err)
		}

		// Verify ev2 is cleanly parseable and full fold equals incremental snapshot.
		repairedEvs, tornAfter, err := LoadEventsAndRepair(dir)
		if err != nil || tornAfter || len(repairedEvs) != 2 {
			t.Fatalf("LoadEventsAndRepair = (len=%d torn=%v err=%v), want (2, false, nil)", len(repairedEvs), tornAfter, err)
		}
		fullPos, _ := FoldEvents(repairedEvs, t2)
		if !reflect.DeepEqual(snap.Positions, fullPos) {
			t.Fatalf("incremental snapshot diverged from full FoldEvents after torn-tail append:\ninc=%+v\nfull=%+v", snap.Positions, fullPos)
		}
	})

	t.Run("torn_tail_repaired_before_cross_month_rotation_and_forget_succeeds", func(t *testing.T) {
		dir := t.TempDir()
		tDec := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		tJan := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)

		evDec := StanceEvent{
			EventID:        "ev2-rot-dec",
			Kind:           EventKindExtract,
			Day:            "2026-12-20",
			RecordedAt:     tDec.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/srcrot-dec",
			Domain:         DomainWork,
			Topic:          "rotation test",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Keep monthly archives clean.",
			Proposition:    "Keep monthly archives clean.",
			LinkerRelation: RelNew,
		}
		rel, _ := AcquireFileLock(dir)
		if _, _, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{evDec}, tDec); err != nil {
			rel()
			t.Fatal(err)
		}
		rel()

		// Inject a torn tail right before cross-month rotation.
		f, err := os.OpenFile(EventsPath(dir), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(`{"event_id":"ev2-torn-before-rot","ref":"chats/srcrot-torn`)
		_ = f.Close()

		evJan := StanceEvent{
			EventID:        "ev2-rot-jan",
			Kind:           EventKindExtract,
			Day:            "2027-01-05",
			RecordedAt:     tJan.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/srckeep-jan",
			Domain:         DomainWork,
			Topic:          "january rule",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Start new month cleanly.",
			Proposition:    "Start new month cleanly.",
			LinkerRelation: RelNew,
		}
		rel2, _ := AcquireFileLock(dir)
		if _, _, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{evJan}, tJan); err != nil {
			rel2()
			t.Fatalf("cross-month append after torn tail err: %v", err)
		}
		rel2()

		rem, err := ForgetSources(dir, func(ref string) bool { return strings.HasPrefix(ref, "chats/srcrot-") })
		if err != nil || rem != 1 {
			t.Fatalf("ForgetSources after torn-tail rotation = (%d, %v), want (1, nil)", rem, err)
		}
		evs, _, err := LoadEventsReadOnly(dir)
		if err != nil || len(evs) != 1 || evs[0].Ref != "chats/srckeep-jan" {
			t.Fatalf("events after forget = %+v (err=%v)", evs, err)
		}
	})

	t.Run("corrupt_line_inside_gzip_archive_skipped_without_blocking_forget", func(t *testing.T) {
		dir := t.TempDir()
		archDir := ArchivePath(dir)
		if err := os.MkdirAll(archDir, 0o700); err != nil {
			t.Fatal(err)
		}
		evBad := StanceEvent{
			EventID:        "ev2-arch-bad",
			Seq:            1,
			Kind:           EventKindExtract,
			Day:            "2026-11-01",
			RecordedAt:     "2026-11-01T10:00:00Z",
			Source:         "S2",
			Ref:            "chats/srcarchbad-1",
			Domain:         DomainWork,
			Topic:          "drop me",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Archived event to forget.",
			Proposition:    "Archived event to forget.",
			LinkerRelation: RelNew,
		}
		evGood := StanceEvent{
			EventID:        "ev2-arch-good",
			Seq:            2,
			Kind:           EventKindExtract,
			Day:            "2026-11-02",
			RecordedAt:     "2026-11-02T10:00:00Z",
			Source:         "S2",
			Ref:            "chats/srcarchkeep-2",
			Domain:         DomainWork,
			Topic:          "keep me",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Archived event to keep.",
			Proposition:    "Archived event to keep.",
			LinkerRelation: RelNew,
		}
		bBad, _ := json.Marshal(evBad)
		bGood, _ := json.Marshal(evGood)
		archPath := filepath.Join(archDir, "events-2026-11-corrupt.jsonl.gz")
		f, err := os.OpenFile(archPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		gw := gzip.NewWriter(f)
		_, _ = gw.Write(append(bBad, '\n'))
		_, _ = gw.Write([]byte("{corrupt_archive_line_broken_json\n"))
		_, _ = gw.Write(append(bGood, '\n'))
		_ = gw.Close()
		_ = f.Close()

		rem, err := ForgetSources(dir, func(ref string) bool { return strings.HasPrefix(ref, "chats/srcarchbad-") })
		if err != nil || rem != 1 {
			t.Fatalf("ForgetSources over corrupt archive = (%d, %v), want (1, nil)", rem, err)
		}
		evs, _, err := LoadEventsAndRepair(dir)
		if err != nil || len(evs) != 1 || evs[0].Ref != "chats/srcarchkeep-2" {
			t.Fatalf("surviving archive events = %+v (err=%v)", evs, err)
		}
	})

	t.Run("corrupt_archive_with_zero_parseable_matches_still_rewritten_on_forget", func(t *testing.T) {
		dir := t.TempDir()
		archDir := ArchivePath(dir)
		if err := os.MkdirAll(archDir, 0o700); err != nil {
			t.Fatal(err)
		}
		evGood := StanceEvent{
			EventID:        "ev2-arch-onlykeep",
			Seq:            1,
			Kind:           EventKindExtract,
			Day:            "2026-11-02",
			RecordedAt:     "2026-11-02T10:00:00Z",
			Source:         "S2",
			Ref:            "chats/srckeep-only",
			Domain:         DomainWork,
			Topic:          "keep me",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Valid archived event.",
			Proposition:    "Valid archived event.",
			LinkerRelation: RelNew,
		}
		bGood, _ := json.Marshal(evGood)
		archPath := filepath.Join(archDir, "events-2026-11-extcorrupt.jsonl.gz")
		f, err := os.OpenFile(archPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		gw := gzip.NewWriter(f)
		_, _ = gw.Write(append(bGood, '\n'))
		_, _ = gw.Write([]byte(`{"event_id":"ev2-ext-corrupt","ref":"chats/srcforget-0","text":"ARCHIVE_CORRUPT_SENTINEL` + "\n"))
		_ = gw.Close()
		_ = f.Close()

		// Zero parseable events match srcforget-, yet skipped > 0 MUST trigger
		// streaming rewrite so the corrupt line is purged from archive/.
		rem, err := ForgetSources(dir, func(ref string) bool { return strings.HasPrefix(ref, "chats/srcforget-") })
		if err != nil || rem == 0 {
			t.Fatalf("ForgetSources over corrupt-only archive = (%d, %v), want (>0, nil)", rem, err)
		}
		// Decompress rewritten archive and verify zero sentinel bytes remain.
		rf, err := os.Open(archPath)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rf.Close() }()
		gr, err := gzip.NewReader(rf)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = gr.Close() }()
		var decBuf strings.Builder
		buf := make([]byte, 4096)
		for {
			n, rerr := gr.Read(buf)
			if n > 0 {
				decBuf.Write(buf[:n])
			}
			if rerr != nil {
				break
			}
		}
		if strings.Contains(decBuf.String(), "ARCHIVE_CORRUPT_SENTINEL") || strings.Contains(decBuf.String(), "srcforget-") {
			t.Fatalf("corrupt line survived ForgetSources archive rewrite: %s", decBuf.String())
		}
		if !strings.Contains(decBuf.String(), "ev2-arch-onlykeep") {
			t.Fatalf("valid event missing after archive rewrite: %s", decBuf.String())
		}
	})
}

// TestStore_IncrementalEqualsFullRandomMultiBatchAndCrashReconcile verifies:
//   - Across 25 randomized batches spanning 150 days (covering corroborate, refine,
//     contested, exploring->held promotion, 30d/60d/90d/120d decay & terminal pruning,
//     and duplicate EventID/IdempotencyKey retries), incremental positions.json stays
//     field-for-field equal to FoldEvents(LoadEventsAndRepair).
//   - Recovering from a simulated crash between events.jsonl append and positions.json
//     write reconciles gap events cleanly, keeps Seq strictly monotonic, avoids
//     duplicate positions on IdempotencyKey retry, and matches full FoldEvents.
func TestStore_IncrementalEqualsFullRandomMultiBatchAndCrashReconcile(t *testing.T) {
	t.Run("random_multi_batch_incremental_equals_full_fold", func(t *testing.T) {
		dir := t.TempDir()
		rng := rand.New(rand.NewSource(42))
		baseTime := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
		topics := []string{"release gate", "database tier", "alert routing", "cache ttl", "backup schedule"}
		var priorEvs []StanceEvent

		batchTime := baseTime
		for batch := 0; batch < 25; batch++ {
			if batch == 14 {
				// Inject a >90-day dormancy jump so contested pairs archive and
				// multi-source exploring positions survive across the gap.
				batchTime = batchTime.Add(100 * 24 * time.Hour)
			} else if batch > 0 {
				batchTime = batchTime.Add(6 * 24 * time.Hour)
			}
			dayStr := batchTime.Format("2006-01-02")
			tsStr := batchTime.Format(time.RFC3339)

			// Snapshot currently active candidate positions (same view as live Linker).
			curSnap, err := LoadPositions(dir)
			if err != nil {
				t.Fatal(err)
			}
			var activeIDs []string
			for id, p := range curSnap.Positions {
				if p != nil && (p.Status == PosHeld || p.Status == PosExploring || p.Status == PosContested) {
					activeIDs = append(activeIDs, id)
				}
			}
			// Sort for deterministic PRNG selection order.
			for i := 0; i < len(activeIDs); i++ {
				for j := i + 1; j < len(activeIDs); j++ {
					if activeIDs[j] < activeIDs[i] {
						activeIDs[i], activeIDs[j] = activeIDs[j], activeIDs[i]
					}
				}
			}

			var incoming []StanceEvent
			count := 2 + rng.Intn(3)
			for k := 0; k < count; k++ {
				// Occasionally inject a duplicate of a prior event (same EventID or same IdempotencyKey).
				if len(priorEvs) > 0 && rng.Intn(5) == 0 {
					dup := priorEvs[rng.Intn(len(priorEvs))].Clone()
					if rng.Intn(2) == 0 {
						dup.EventID = fmt.Sprintf("ev2-rephrased-%d-%d", batch, k)
						dup.Proposition = dup.Proposition + " (rephrased retry)"
					}
					incoming = append(incoming, dup)
					continue
				}

				topic := topics[rng.Intn(len(topics))]
				ev := StanceEvent{
					Kind:           EventKindExtract,
					Day:            dayStr,
					RecordedAt:     tsStr,
					Source:         "S2",
					Ref:            fmt.Sprintf("chats/rand-b%02d-k%d", batch, k),
					Domain:         DomainWork,
					Topic:          topic,
					EpistemicAuth:  AuthVerifiedSelf,
					IdempotencyKey: fmt.Sprintf("idem-rand-%02d-%d", batch, k),
				}

				mode := rng.Intn(7)
				if len(activeIDs) == 0 || mode == 0 {
					// Fresh exploring or held position.
					if rng.Intn(2) == 0 {
						ev.SpeechAct = ActProbe
						ev.Commitment = CommitExploring
						ev.ReactionQuote = fmt.Sprintf("Should we evaluate %s option %d?", topic, batch*10+k)
						ev.Proposition = fmt.Sprintf("Evaluate %s option %d.", topic, batch*10+k)
					} else {
						ev.SpeechAct = ActDecide
						ev.Commitment = CommitHardDecision
						ev.ReactionQuote = fmt.Sprintf("Keep %s policy baseline %d.", topic, batch*10+k)
						ev.Proposition = fmt.Sprintf("Keep %s policy baseline %d.", topic, batch*10+k)
					}
					ev.LinkerRelation = RelNew
				} else {
					tid := activeIDs[rng.Intn(len(activeIDs))]
					target := curSnap.Positions[tid]
					switch mode {
					case 1:
						// Compatible qualified corroborate (tests exploring->held promotion + dedup, and held corroborate).
						ev.SpeechAct = ActDecide
						ev.Commitment = CommitHardDecision
						ev.ReactionQuote = target.Proposition
						ev.Proposition = target.Proposition
						ev.LinkerRelation = RelCorroborate
						ev.LinkedPositionID = tid
					case 6:
						// Unqualified exploring corroborate (constructs multi-source exploring positions
						// that survive past the 30-day single-source decay threshold).
						ev.SpeechAct = ActProbe
						ev.Commitment = CommitExploring
						ev.ReactionQuote = target.Proposition
						ev.Proposition = target.Proposition
						ev.LinkerRelation = RelCorroborate
						ev.LinkedPositionID = tid
					case 2:
						// Additive refine.
						ev.SpeechAct = ActAssert
						ev.Commitment = CommitHardDecision
						ev.ReactionQuote = target.Proposition + " with audit metrics."
						ev.Proposition = target.Proposition + " with audit metrics."
						ev.LinkerRelation = RelRefine
						ev.LinkedPositionID = tid
					case 3:
						// Contradictory decision attempting refine/corroborate -> contested.
						ev.SpeechAct = ActDecide
						ev.Commitment = CommitHardDecision
						ev.ReactionQuote = fmt.Sprintf("Do not keep %s baseline; replace with alternative %d.", topic, batch)
						ev.Proposition = fmt.Sprintf("Do not keep %s baseline; replace with alternative %d.", topic, batch)
						if rng.Intn(2) == 0 {
							ev.LinkerRelation = RelRefine
						} else {
							ev.LinkerRelation = RelCorroborate
						}
						ev.LinkedPositionID = tid
					case 4:
						// Explicit self-retract supersede or contest_ignored.
						if target.Status == PosContested {
							ev.Kind = EventKindContestIgnored
							ev.LinkedPositionID = tid
							ev.Proposition = "ignored"
						} else {
							ev.SpeechAct = ActRetract
							ev.Commitment = CommitHardDecision
							ev.Topic = target.Topic
							ev.ReactionQuote = fmt.Sprintf("I retract my earlier %s decision and adopt plan %d.", target.Topic, batch)
							ev.Proposition = fmt.Sprintf("Adopt updated %s plan %d.", target.Topic, batch)
							ev.SupersedeBasis = SupersedeBasisSelfRetract
							ev.LinkerRelation = RelExplicitSupersede
							ev.LinkedPositionID = tid
						}
					default:
						// Conditional coexist with distinct condition.
						ev.SpeechAct = ActCondition
						ev.Commitment = CommitConditional
						ev.Condition = fmt.Sprintf("When batch %d feature flag is active.", batch)
						ev.ReactionQuote = fmt.Sprintf("Apply %s rule variant %d under flag.", topic, batch)
						ev.Proposition = fmt.Sprintf("Apply %s rule variant %d.", topic, batch)
						ev.LinkerRelation = RelCoexistConditional
						ev.LinkedPositionID = tid
					}
				}
				incoming = append(incoming, ev)
			}

			rel, err := AcquireFileLock(dir)
			if err != nil {
				t.Fatal(err)
			}
			appended, snap, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, incoming, batchTime)
			rel()
			if err != nil {
				t.Fatalf("batch %d incremental commit failed: %v", batch, err)
			}
			priorEvs = append(priorEvs, appended...)

			// Full rebuild from disk MUST equal incremental snapshot field-for-field after every batch.
			allEvs, _, err := LoadEventsAndRepair(dir)
			if err != nil {
				t.Fatalf("batch %d LoadEventsAndRepair err: %v", batch, err)
			}
			fullPos, _ := FoldEvents(allEvs, batchTime)
			if !reflect.DeepEqual(snap.Positions, fullPos) {
				t.Fatalf("batch %d incremental != full FoldEvents:\ninc_count=%d full_count=%d\ninc=%+v\nfull=%+v",
					batch, len(snap.Positions), len(fullPos), snap.Positions, fullPos)
			}
		}
	})

	t.Run("crash_between_events_append_and_positions_write_reconciles_without_dupes", func(t *testing.T) {
		dir := t.TempDir()
		t1 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		t2 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

		// Commit batch 1 cleanly (Seq=1).
		ev1 := StanceEvent{
			EventID:        "ev2-crash-1",
			Kind:           EventKindExtract,
			Day:            "2026-12-10",
			RecordedAt:     t1.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/dm-crash-1",
			Domain:         DomainWork,
			Topic:          "retry policy",
			SpeechAct:      ActDecide,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Always use exponential backoff.",
			Proposition:    "Use exponential backoff for retries.",
			LinkerRelation: RelNew,
			IdempotencyKey: "idem-crash-1",
		}
		rel, _ := AcquireFileLock(dir)
		if _, _, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{ev1}, t1); err != nil {
			rel()
			t.Fatal(err)
		}
		rel()

		// Simulate crash AFTER events.jsonl fsync (Seq=2 written) and BEFORE positions.json rename.
		orphanEv := StanceEvent{
			EventID:        "ev2-crash-orphan-2",
			Seq:            2,
			Kind:           EventKindExtract,
			Day:            "2026-12-11",
			RecordedAt:     t2.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/dm-crash-2",
			Domain:         DomainWork,
			Topic:          "timeout policy",
			SpeechAct:      ActDecide,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Cap RPC timeouts at 30 seconds.",
			Proposition:    "Cap RPC timeouts at 30 seconds.",
			LinkerRelation: RelNew,
			IdempotencyKey: "idem-crash-2",
		}
		b, _ := json.Marshal(orphanEv)
		f, err := os.OpenFile(EventsPath(dir), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write(append(b, '\n'))
		_ = f.Close()

		// Rerun submits a slightly rephrased retry of the SAME unit (different EventID, SAME IdempotencyKey)
		// PLUS a brand-new event (IdempotencyKey = idem-crash-3).
		retryRephrased := StanceEvent{
			EventID:        "ev2-crash-retry-rephrased",
			Kind:           EventKindExtract,
			Day:            "2026-12-11",
			RecordedAt:     t2.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/dm-crash-2",
			Domain:         DomainWork,
			Topic:          "timeout policy",
			SpeechAct:      ActDecide,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Cap RPC timeouts at 30 seconds.",
			Proposition:    "Enforce a 30-second RPC timeout cap.",
			LinkerRelation: RelNew,
			IdempotencyKey: "idem-crash-2",
		}
		ev3 := StanceEvent{
			EventID:        "ev2-crash-3",
			Kind:           EventKindExtract,
			Day:            "2026-12-11",
			RecordedAt:     t2.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/dm-crash-3",
			Domain:         DomainWork,
			Topic:          "logging format",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Emit structured JSON logs in production.",
			Proposition:    "Emit structured JSON logs in production.",
			LinkerRelation: RelNew,
			IdempotencyKey: "idem-crash-3",
		}

		rel2, _ := AcquireFileLock(dir)
		appended, snap, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{retryRephrased, ev3}, t2)
		rel2()
		if err != nil {
			t.Fatalf("reconcile commit err: %v", err)
		}
		// retryRephrased MUST be deduplicated by reconciled IdempotencyKey; only ev3 appends with Seq=3.
		if len(appended) != 1 || appended[0].EventID != ev3.EventID || appended[0].Seq != 3 {
			t.Fatalf("appended after crash reconcile = %+v, want only ev3 with Seq=3", appended)
		}
		if snap.LastSeq != 3 || len(snap.Positions) != 3 {
			t.Fatalf("reconciled snap LastSeq=%d positions=%d, want 3/3", snap.LastSeq, len(snap.Positions))
		}
		allEvs, _, err := LoadEventsAndRepair(dir)
		if err != nil {
			t.Fatal(err)
		}
		// Verify strictly monotonic Seq across all stored events (1, 2, 3).
		if len(allEvs) != 3 || allEvs[0].Seq != 1 || allEvs[1].Seq != 2 || allEvs[2].Seq != 3 {
			t.Fatalf("stored events Seq not strictly monotonic: %+v", allEvs)
		}
		fullPos, _ := FoldEvents(allEvs, t2)
		if !reflect.DeepEqual(snap.Positions, fullPos) {
			t.Fatalf("reconciled incremental snapshot != full FoldEvents")
		}
	})
}

// TestRedline_CorroborateContradictionGuardAndExploringDedup verifies:
//   - A contradictory verified_self decision mislabeled as RelCorroborate against
//     an existing held position MUST downgrade to RelContested with dual retention
//     (never absorbed into the existing held position).
//   - Neutral Chinese compounds ("改进", "非常", "无缝", "不仅") do NOT trigger
//     false negation flips, while explicit multi-char negation phrases do.
//   - Repeated compatible qualified corroborations targeting the same exploring
//     position merge into its existing promoted held position rather than creating
//     duplicate held records.
func TestRedline_CorroborateContradictionGuardAndExploringDedup(t *testing.T) {
	t.Run("contradictory_corroborate_downgrades_to_contested_dual_retained", func(t *testing.T) {
		evHeld := StanceEvent{
			EventID:        "ev2-corr-base",
			Seq:            1,
			Kind:           EventKindExtract,
			Day:            "2026-12-01",
			RecordedAt:     "2026-12-01T10:00:00Z",
			Source:         "S2",
			Ref:            "chats/dm-db1",
			Domain:         DomainWork,
			Topic:          "primary database",
			SpeechAct:      ActDecide,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Keep Postgres as the primary database.",
			Proposition:    "Keep Postgres as the primary database.",
			LinkerRelation: RelNew,
		}
		baseMap, _ := FoldEvents([]StanceEvent{evHeld}, time.Time{})
		var baseID string
		for id := range baseMap {
			baseID = id
		}

		evOpposite := StanceEvent{
			EventID:          "ev2-corr-opposite",
			Seq:              2,
			Kind:             EventKindExtract,
			Day:              "2026-12-10",
			RecordedAt:       "2026-12-10T10:00:00Z",
			Source:           "S2",
			Ref:              "chats/dm-db2",
			Domain:           DomainWork,
			Topic:            "primary database",
			SpeechAct:        ActDecide,
			EpistemicAuth:    AuthVerifiedSelf,
			Commitment:       CommitHardDecision,
			ReactionQuote:    "Use SQLite as the primary database.",
			Proposition:      "Use SQLite as the primary database.",
			LinkerRelation:   RelCorroborate,
			LinkedPositionID: baseID,
		}
		dec, silentBlocked, _ := EnforceLinkDecision(evOpposite, LinkDecision{
			Relation:         RelCorroborate,
			TargetPositionID: baseID,
		}, baseMap)
		if !silentBlocked || dec.Relation != RelContested {
			t.Fatalf("contradictory corroborate guard = (%q, silentBlocked=%v), want (contested, true)", dec.Relation, silentBlocked)
		}
		folded, stats := FoldEvents([]StanceEvent{evHeld, evOpposite}, time.Time{})
		if stats.SilentSupersedeBlocked == 0 {
			t.Fatalf("expected SilentSupersedeBlocked > 0 on contradictory corroborate")
		}
		if sum := SummarizePositions(folded); sum.Contested != 2 || sum.Held != 0 {
			t.Fatalf("expected dual contested retention, got summary=%+v", sum)
		}
		// Original held record MUST NOT absorb the contradicting event into its provenance.
		if len(folded[baseID].EventIDs) != 1 || folded[baseID].EventIDs[0] != evHeld.EventID {
			t.Fatalf("original position absorbed contradicting event: EventIDs=%v", folded[baseID].EventIDs)
		}
	})

	t.Run("neutral_chinese_compounds_not_false_negation_while_phrases_match", func(t *testing.T) {
		for _, neutral := range []string{
			"改进线上监控指标覆盖率",
			"无缝升级网关配置",
			"非常重视数据一致性",
			"不仅支持批量导入也支持单条更新",
		} {
			if hasNegationSignal(neutral) {
				t.Fatalf("neutral compound %q falsely triggered hasNegationSignal", neutral)
			}
		}
		for _, neg := range []string{
			"不要在周五晚间发布",
			"改用异步队列处理告警",
			"停用旧版同步接口",
		} {
			if !hasNegationSignal(neg) {
				t.Fatalf("explicit negation %q missed by hasNegationSignal", neg)
			}
		}
	})

	t.Run("repeated_corroborate_on_exploring_merges_into_single_promoted_held", func(t *testing.T) {
		dir := t.TempDir()
		t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		t1 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
		t2 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

		evProbe := StanceEvent{
			EventID:        "ev2-exp-dedup-0",
			Kind:           EventKindExtract,
			Day:            "2026-12-01",
			RecordedAt:     t0.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/dm-exp-0",
			Domain:         DomainWork,
			Topic:          "edge caching",
			SpeechAct:      ActProbe,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitExploring,
			ReactionQuote:  "Should we evaluate edge caching for static assets?",
			Proposition:    "Evaluate edge caching for static assets.",
			LinkerRelation: RelNew,
		}
		rel, _ := AcquireFileLock(dir)
		_, snap0, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{evProbe}, t0)
		rel()
		if err != nil {
			t.Fatal(err)
		}
		var expID string
		for id := range snap0.Positions {
			expID = id
		}

		evDec1 := StanceEvent{
			EventID:          "ev2-exp-dedup-1",
			Kind:             EventKindExtract,
			Day:              "2026-12-05",
			RecordedAt:       t1.Format(time.RFC3339),
			Source:           "S2",
			Ref:              "chats/dm-exp-1",
			Domain:           DomainWork,
			Topic:            "edge caching",
			SpeechAct:        ActDecide,
			EpistemicAuth:    AuthVerifiedSelf,
			Commitment:       CommitHardDecision,
			ReactionQuote:    "Enable edge caching for static assets.",
			Proposition:      "Enable edge caching for static assets.",
			LinkerRelation:   RelCorroborate,
			LinkedPositionID: expID,
		}
		rel1, _ := AcquireFileLock(dir)
		_, _, _, err = AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{evDec1}, t1)
		rel1()
		if err != nil {
			t.Fatal(err)
		}

		evDec2 := StanceEvent{
			EventID:          "ev2-exp-dedup-2",
			Kind:             EventKindExtract,
			Day:              "2026-12-06",
			RecordedAt:       t2.Format(time.RFC3339),
			Source:           "S2",
			Ref:              "chats/dm-exp-2",
			Domain:           DomainWork,
			Topic:            "edge caching",
			SpeechAct:        ActDecide,
			EpistemicAuth:    AuthVerifiedSelf,
			Commitment:       CommitHardDecision,
			ReactionQuote:    "Enable edge caching for static assets with 10m TTL.",
			Proposition:      "Enable edge caching for static assets with 10m TTL.",
			LinkerRelation:   RelCorroborate,
			LinkedPositionID: expID,
		}
		rel2, _ := AcquireFileLock(dir)
		appended2, snap2, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{evDec2}, t2)
		rel2()
		if err != nil {
			t.Fatal(err)
		}
		if len(appended2) != 1 || appended2[0].PromotedMergeTargetID == "" {
			t.Fatalf("expected PromotedMergeTargetID to be pinned at commit time, got %+v", appended2)
		}
		if len(snap2.Positions) != 2 {
			t.Fatalf("expected 2 positions (1 exploring + 1 merged held), got %d", len(snap2.Positions))
		}
		if snap2.Positions[expID].Status != PosExploring || len(snap2.Positions[expID].PromotedToIDs) != 1 {
			t.Fatalf("exploring record unexpected state: %+v", snap2.Positions[expID])
		}
		promoted := snap2.Positions[snap2.Positions[expID].PromotedToIDs[0]]
		if promoted == nil || promoted.Status != PosHeld || promoted.EventCount != 2 {
			t.Fatalf("promoted held record mismatch: %+v", promoted)
		}
		allEvs, _, err := LoadEventsAndRepair(dir)
		if err != nil {
			t.Fatal(err)
		}
		fullPos, _ := FoldEvents(allEvs, t2)
		if !reflect.DeepEqual(snap2.Positions, fullPos) {
			t.Fatalf("incremental != full FoldEvents after repeated exploring corroborate")
		}
	})

	t.Run("multi_source_exploring_archived_promoted_target_incremental_equals_full_and_forget_stable", func(t *testing.T) {
		dir := t.TempDir()
		d0 := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
		d1 := d0.Add(24 * time.Hour)
		d2 := d0.Add(48 * time.Hour)
		d3 := d0.Add(72 * time.Hour)
		d100 := d0.Add(100 * 24 * time.Hour)
		d101 := d0.Add(101 * 24 * time.Hour)

		commitOne := func(ev StanceEvent, at time.Time) (*PositionsSnapshot, StanceEvent) {
			t.Helper()
			ev.Day = at.Format("2006-01-02")
			ev.RecordedAt = at.Format(time.RFC3339)
			rel, err := AcquireFileLock(dir)
			if err != nil {
				t.Fatal(err)
			}
			appended, snap, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{ev}, at)
			rel()
			if err != nil {
				t.Fatalf("commit %s at %s failed: %v", ev.EventID, ev.Day, err)
			}
			if len(appended) != 1 {
				t.Fatalf("expected 1 appended event for %s, got %d", ev.EventID, len(appended))
			}
			return snap, appended[0]
		}

		// d0: probe -> exploring E.
		snap0, _ := commitOne(StanceEvent{
			EventID:        "ev2-tl-d0",
			Kind:           EventKindExtract,
			Source:         "S2",
			Ref:            "chats/keep-d0",
			Domain:         DomainWork,
			Topic:          "redis cache",
			SpeechAct:      ActProbe,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitExploring,
			ReactionQuote:  "Should we evaluate Redis cache?",
			Proposition:    "Evaluate Redis cache.",
			LinkerRelation: RelNew,
		}, d0)
		var expID string
		for id := range snap0.Positions {
			expID = id
		}

		// d1: unqualified corroborate -> E now has 2 sources so it will not single-source decay.
		commitOne(StanceEvent{
			EventID:          "ev2-tl-d1",
			Kind:             EventKindExtract,
			Source:           "S2",
			Ref:              "chats/keep-d1",
			Domain:           DomainWork,
			Topic:            "redis cache",
			SpeechAct:        ActProbe,
			EpistemicAuth:    AuthVerifiedSelf,
			Commitment:       CommitExploring,
			ReactionQuote:    "Still considering Redis cache in staging.",
			Proposition:      "Evaluate Redis cache.",
			LinkerRelation:   RelCorroborate,
			LinkedPositionID: expID,
		}, d1)

		// d2: qualified hard_decision corroborate E -> creates held H, E.PromotedToIDs=[H].
		snap2, _ := commitOne(StanceEvent{
			EventID:          "ev2-tl-d2",
			Kind:             EventKindExtract,
			Source:           "S2",
			Ref:              "chats/keep-d2",
			Domain:           DomainWork,
			Topic:            "redis cache",
			SpeechAct:        ActDecide,
			EpistemicAuth:    AuthVerifiedSelf,
			Commitment:       CommitHardDecision,
			ReactionQuote:    "Use Redis cache.",
			Proposition:      "Use Redis cache.",
			LinkerRelation:   RelCorroborate,
			LinkedPositionID: expID,
		}, d2)
		if len(snap2.Positions[expID].PromotedToIDs) != 1 {
			t.Fatalf("expected 1 promoted held from d2, got %v", snap2.Positions[expID].PromotedToIDs)
		}
		heldHID := snap2.Positions[expID].PromotedToIDs[0]

		// d3: contradictory hard_decision contesting firstHeld -> both become contested.
		commitOne(StanceEvent{
			EventID:          "ev2-tl-d3",
			Kind:             EventKindExtract,
			Source:           "S2",
			Ref:              "chats/keep-d3",
			Domain:           DomainWork,
			Topic:            "redis cache",
			SpeechAct:        ActDecide,
			EpistemicAuth:    AuthVerifiedSelf,
			Commitment:       CommitHardDecision,
			ReactionQuote:    "Do not use Redis cache.",
			Proposition:      "Do not use Redis cache.",
			LinkerRelation:   RelContested,
			LinkedPositionID: heldHID,
		}, d3)

		// d100: unrelated intermediate commit triggers decay: contested pair (>=90d untouched) becomes archived_contested.
		snap100, _ := commitOne(StanceEvent{
			EventID:        "ev2-tl-d100",
			Kind:           EventKindExtract,
			Source:         "S2",
			Ref:            "chats/dropme-d100",
			Domain:         DomainWork,
			Topic:          "unrelated topic",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Unrelated engineering note on day 100.",
			Proposition:    "Unrelated engineering note on day 100.",
			LinkerRelation: RelNew,
		}, d100)
		if snap100.Positions[heldHID] == nil || snap100.Positions[heldHID].Status != PosArchivedContested {
			t.Fatalf("expected firstHeld to archive by d100, got %+v", snap100.Positions[heldHID])
		}

		// d101: qualified hard_decision corroborate E again -> firstHeld is archived so commit pins
		// PromotedMergeTargetID="" and creates brand-new held position secondHeld.
		snap101, ev101 := commitOne(StanceEvent{
			EventID:          "ev2-tl-d101",
			Kind:             EventKindExtract,
			Source:           "S2",
			Ref:              "chats/keep-d101",
			Domain:           DomainWork,
			Topic:            "redis cache",
			SpeechAct:        ActDecide,
			EpistemicAuth:    AuthVerifiedSelf,
			Commitment:       CommitHardDecision,
			ReactionQuote:    "Use Redis cache.",
			Proposition:      "Use Redis cache.",
			LinkerRelation:   RelCorroborate,
			LinkedPositionID: expID,
		}, d101)
		if ev101.PromotedMergeTargetID != "" {
			t.Fatalf("expected empty PromotedMergeTargetID when prior promoted held is archived, got %q", ev101.PromotedMergeTargetID)
		}
		if len(snap101.Positions[expID].PromotedToIDs) != 2 {
			t.Fatalf("expected 2 promoted IDs on exploring record, got %v", snap101.Positions[expID].PromotedToIDs)
		}
		secondHeldID := snap101.Positions[expID].PromotedToIDs[1]
		if snap101.Positions[secondHeldID] == nil || snap101.Positions[secondHeldID].Status != PosHeld {
			t.Fatalf("expected secondHeld to be PosHeld, got %+v", snap101.Positions[secondHeldID])
		}

		// Full FoldEvents(LoadEventsAndRepair, d101) MUST equal snap101 field-for-field.
		allEvs, _, err := LoadEventsAndRepair(dir)
		if err != nil {
			t.Fatal(err)
		}
		fullAt101, _ := FoldEvents(allEvs, d101)
		if !reflect.DeepEqual(snap101.Positions, fullAt101) {
			t.Fatalf("d101 incremental != full FoldEvents:\ninc=%+v\nfull=%+v", snap101.Positions, fullAt101)
		}

		// Unrelated ForgetSources triggers full re-fold: exploring, archived pair, and secondHeld
		// MUST remain identical (only dropme-d100 disappears; secondHeld stays held and archived held never resurrects).
		rem, err := ForgetSourcePrefixes(dir, []string{"dropme-"})
		if err != nil || rem != 1 {
			t.Fatalf("ForgetSourcePrefixes(dropme-) = (%d, %v), want (1, nil)", rem, err)
		}
		posAfterForget, err := LoadPositions(dir)
		if err != nil {
			t.Fatal(err)
		}
		if posAfterForget.Positions[secondHeldID] == nil || posAfterForget.Positions[secondHeldID].Status != PosHeld {
			t.Fatalf("secondHeld vanished or changed status after unrelated Forget: %+v", posAfterForget.Positions[secondHeldID])
		}
		if posAfterForget.Positions[heldHID] != nil && posAfterForget.Positions[heldHID].Status == PosContested {
			t.Fatalf("archived firstHeld resurrected as contested after unrelated Forget: %+v", posAfterForget.Positions[heldHID])
		}
	})
}

// TestRedline_ShortRebuttalQuestionAndOrigLineGap verifies:
//   - Interrogative short owner lines ("不行吗？", "不行吗") are rejected rather
//     than accepted as a veto/rebuttal.
//   - Adjacency checks use original UnitLine.N distance so two turns separated by
//     a large windowing gap (e.g. N=10 and N=320) are rejected as unadjacent.
func TestRedline_ShortRebuttalQuestionAndOrigLineGap(t *testing.T) {
	t.Run("rhetorical_question_short_line_rejected", func(t *testing.T) {
		for _, qLine := range []string{"不行吗？", "不行吗", "No?"} {
			bodyLines := []UnitLine{
				{N: 1, Speaker: "Pat", Body: "Should we skip staging checks tonight?", IsOther: true},
				{N: 2, Speaker: "Owner", Body: qLine, IsOwner: true},
			}
			src := SpeakerContext{
				Source:          "S2",
				Ref:             "chats/room-rhet",
				Day:             "2026-12-18",
				SpeakerStatus:   AuthVerifiedSelf,
				SpeakerVerified: true,
				BodyLines:       bodyLines,
			}
			rq := "不行"
			if qLine == "No?" {
				rq = "No"
			}
			out := ValidateCandidate(Candidate{
				Domain:        DomainWork,
				Topic:         "staging checks",
				SpeechAct:     ActVeto,
				Commitment:    CommitHardDecision,
				Stimulus:      &StimulusContext{SpeakerRole: StimulusRoleOther, Quote: "Should we skip staging checks tonight?"},
				ReactionQuote: rq,
				Proposition:   "Do not skip staging checks.",
			}, src)
			if out.Reject != RejectShortRebuttalAmbiguous {
				t.Fatalf("question line %q reject = %q, want %q", qLine, out.Reject, RejectShortRebuttalAmbiguous)
			}
		}
	})

	t.Run("window_gap_original_line_number_rejected_as_unadjacent", func(t *testing.T) {
		bodyLines := []UnitLine{
			{N: 10, Speaker: "Pat", Body: "Should we turn off rate limiting on the gateway?", IsOther: true},
			{N: 320, Speaker: "Owner", Body: "不行", IsOwner: true},
		}
		src := SpeakerContext{
			Source:          "S2",
			Ref:             "chats/room-gap",
			Day:             "2026-12-18",
			SpeakerStatus:   AuthVerifiedSelf,
			SpeakerVerified: true,
			BodyLines:       bodyLines,
		}
		out := ValidateCandidate(Candidate{
			Domain:        DomainWork,
			Topic:         "rate limiting",
			SpeechAct:     ActVeto,
			Commitment:    CommitHardDecision,
			Stimulus:      &StimulusContext{SpeakerRole: StimulusRoleOther, Quote: "Should we turn off rate limiting on the gateway?"},
			ReactionQuote: "不行",
			Proposition:   "Keep rate limiting enabled.",
		}, src)
		if out.Reject != RejectShortRebuttalUnadjacent {
			t.Fatalf("distant original line gap reject = %q, want %q", out.Reject, RejectShortRebuttalUnadjacent)
		}
	})
}

// TestStore_RotationErrorPreservesMonthAndPendingForgetsNoResurrection verifies:
//   - When cross-month rotation fails, ActiveMonth is NOT advanced so the next
//     commit retries rotation cleanly once the failure clears.
//   - An interrupted ForgetSources pass that left PendingForgets in positions.json
//     before rewriting events/archives is auto-drained on the next ForgetSources,
//     preventing the earlier forgotten source from resurrecting.
func TestStore_RotationErrorPreservesMonthAndPendingForgetsNoResurrection(t *testing.T) {
	t.Run("cross_month_rotation_failure_preserves_active_month_for_retry", func(t *testing.T) {
		dir := t.TempDir()
		tDec := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		tJan := time.Date(2027, 1, 3, 10, 0, 0, 0, time.UTC)

		rel, _ := AcquireFileLock(dir)
		_, _, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{{
			EventID:        "ev2-rf-dec",
			Kind:           EventKindExtract,
			Day:            "2026-12-20",
			RecordedAt:     tDec.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/rf-1",
			Domain:         DomainWork,
			Topic:          "month check",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "December event.",
			Proposition:    "December event.",
			LinkerRelation: RelNew,
		}}, tDec)
		rel()
		if err != nil {
			t.Fatal(err)
		}

		// Plant a regular file at ArchivePath(dir) so MkdirAll fails cross-platform (root-safe).
		archPath := ArchivePath(dir)
		if err := os.WriteFile(archPath, []byte("blocker"), 0o600); err != nil {
			t.Fatal(err)
		}

		rel2, _ := AcquireFileLock(dir)
		_, snapFail, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{{
			EventID:        "ev2-rf-jan1",
			Kind:           EventKindExtract,
			Day:            "2027-01-03",
			RecordedAt:     tJan.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/rf-2",
			Domain:         DomainWork,
			Topic:          "january retry",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "January event while archive blocked.",
			Proposition:    "January event while archive blocked.",
			LinkerRelation: RelNew,
		}}, tJan)
		rel2()
		if err != nil {
			t.Fatalf("commit with blocked rotation err: %v", err)
		}
		if snapFail.ActiveMonth != "2026-12" {
			t.Fatalf("ActiveMonth advanced to %q despite failed rotation, want 2026-12", snapFail.ActiveMonth)
		}

		// Remove blocker and commit again -> rotation succeeds and ActiveMonth advances.
		if err := os.Remove(archPath); err != nil {
			t.Fatal(err)
		}
		rel3, _ := AcquireFileLock(dir)
		_, snapOK, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{{
			EventID:        "ev2-rf-jan2",
			Kind:           EventKindExtract,
			Day:            "2027-01-04",
			RecordedAt:     tJan.Add(24 * time.Hour).Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/rf-3",
			Domain:         DomainWork,
			Topic:          "january recovered",
			SpeechAct:      ActAssert,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "January event after archive unblocked.",
			Proposition:    "January event after archive unblocked.",
			LinkerRelation: RelNew,
		}}, tJan.Add(24*time.Hour))
		rel3()
		if err != nil {
			t.Fatal(err)
		}
		if snapOK.ActiveMonth != "2027-01" {
			t.Fatalf("ActiveMonth after retry = %q, want 2027-01", snapOK.ActiveMonth)
		}
		archFiles, _ := listArchiveFiles(dir)
		if len(archFiles) != 1 {
			t.Fatalf("expected 1 archive file after retry rotation, got %d", len(archFiles))
		}
	})

	t.Run("pending_forgets_drains_interrupted_forget_before_subsequent_forget", func(t *testing.T) {
		dir := t.TempDir()
		now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

		evA := StanceEvent{
			EventID:        "ev2-pf-a",
			Kind:           EventKindExtract,
			Day:            "2026-12-18",
			RecordedAt:     now.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/srca-1",
			Domain:         DomainWork,
			Topic:          "source a rule",
			SpeechAct:      ActDecide,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Rule from source A.",
			Proposition:    "Rule from source A.",
			LinkerRelation: RelNew,
		}
		evB := StanceEvent{
			EventID:        "ev2-pf-b",
			Kind:           EventKindExtract,
			Day:            "2026-12-18",
			RecordedAt:     now.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/srcb-1",
			Domain:         DomainWork,
			Topic:          "source b rule",
			SpeechAct:      ActDecide,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Rule from source B.",
			Proposition:    "Rule from source B.",
			LinkerRelation: RelNew,
		}
		evC := StanceEvent{
			EventID:        "ev2-pf-c",
			Kind:           EventKindExtract,
			Day:            "2026-12-18",
			RecordedAt:     now.Format(time.RFC3339),
			Source:         "S2",
			Ref:            "chats/srcc-1",
			Domain:         DomainWork,
			Topic:          "source c rule",
			SpeechAct:      ActDecide,
			EpistemicAuth:  AuthVerifiedSelf,
			Commitment:     CommitHardDecision,
			ReactionQuote:  "Rule from source C.",
			Proposition:    "Rule from source C.",
			LinkerRelation: RelNew,
		}
		rel, _ := AcquireFileLock(dir)
		_, snap, _, err := AppendAndFoldIncrementalLocked(context.Background(), dir, []StanceEvent{evA, evB, evC}, now)
		rel()
		if err != nil {
			t.Fatal(err)
		}

		// Simulate crash right after writing positions.json for Forget(srca-):
		// remove srca-'s position and set PendingForgets=["prefix:srca-"], while
		// leaving evA still present inside events.jsonl.
		for id, p := range snap.Positions {
			if len(p.SourceRefs) > 0 && strings.Contains(p.SourceRefs[0], "srca-") {
				delete(snap.Positions, id)
			}
		}
		snap.PendingForgets = []string{"prefix:srca-"}
		if err := writeJSONAtomic(StoreDir(dir), PositionsFile, snap); err != nil {
			t.Fatal(err)
		}

		// Now forget an UNRELATED source (srcb-). PendingForgets MUST drain srca-
		// first so evA cannot resurrect during srcb-'s full re-fold!
		if _, err := ForgetSourcePrefixes(dir, []string{"srcb-"}); err != nil {
			t.Fatalf("ForgetSourcePrefixes(srcb-) err: %v", err)
		}
		evsAfter, _, err := LoadEventsReadOnly(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(evsAfter) != 1 || evsAfter[0].Ref != "chats/srcc-1" {
			t.Fatalf("events after drain+forget = %+v, want only chats/srcc-1", evsAfter)
		}
		posAfter, err := LoadPositions(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(posAfter.PendingForgets) != 0 {
			t.Fatalf("PendingForgets not cleared: %v", posAfter.PendingForgets)
		}
		if len(posAfter.Positions) != 1 {
			t.Fatalf("positions after drain+forget = %d, want 1 (srca- must not resurrect)", len(posAfter.Positions))
		}
		for _, p := range posAfter.Positions {
			if p.Proposition != "Rule from source C." {
				t.Fatalf("unexpected surviving position: %+v", p)
			}
		}
	})
}
