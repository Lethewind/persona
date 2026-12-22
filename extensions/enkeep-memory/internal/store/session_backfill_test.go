package store

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestBackfillSeenSessionsDryRunApplyCorrectionAndIdempotence(t *testing.T) {
	st := &State{
		Version: Version,
		SeenSessions: map[string]*SeenSession{
			// 1. Previously valid but mislabeled direct_human with ByPersona=true -> must correct to dispatched_task.
			"host-a/ses-mislabeled": {
				Title:        "Synthetic worker session",
				ByPersona:    true,
				SessionClass: entry.SessionDirectHuman,
			},
			// 2. Previously valid direct_human with strong relay first message -> must correct to dispatched_task.
			"host-a/ses-relay-strong": {
				Title:        "Synthetic task run",
				SessionClass: entry.SessionDirectHuman,
			},
			// 3. Previously dispatched_task/ByPersona revoked by authoritative platform origin -> direct_human.
			"host-a/ses-false-disp": {
				Title:              "Human debugging",
				ByPersona:          true,
				SessionClass:       entry.SessionDispatchedTask,
				SessionClassReason: "by_persona",
			},
			// 4. Legacy enkeep.ses_* mislabeled direct_human with no reason -> cleared when revoke enabled.
			"host-a/enkeep.ses_0007": {
				Title:        "Legacy session",
				SessionClass: entry.SessionDirectHuman,
			},
		},
		Entries: map[string]*entry.Entry{
			"e-1": {
				ID:     "e-1",
				Facet:  entry.Interaction,
				Grain:  entry.Action,
				Status: entry.Stable,
				Evidence: []entry.Evidence{
					{
						Source:       entry.SrcAgent,
						Ref:          "agents/host-a/ses-mislabeled",
						Day:          "2026-12-10",
						Who:          entry.WhoSelf,
						Role:         "user",
						Authority:    entry.AuthDirectSelfStatement,
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Sensitive synthetic quote that must never be mutated or printed",
					},
					{
						Source:       entry.SrcAgent,
						Ref:          "agents/host-a/ses-false-disp",
						Day:          "2026-12-11",
						Who:          entry.WhoSelf,
						Role:         "user",
						Authority:    entry.AuthDirectSelfStatement,
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Keep deploy steps atomic",
					},
					{
						Source: entry.SrcAgent,
						Ref:    "agents/host-a/enkeep.ses_0007",
						Day:    "2026-12-12",
						Who:    entry.WhoSelf,
						Role:   "user",
						Quote:  "Legacy unknown quote",
					},
				},
			},
		},
	}

	evBefore, err := json.Marshal(st.Entries)
	if err != nil {
		t.Fatal(err)
	}

	obs := map[string]SessionBackfillObservation{
		"host-a/ses-relay-strong": {
			FirstMsgOrigin: "user",
			FirstMsgText:   "<persona-context kind=\"task\">brief</persona-context>\nRun synthetic verification",
			Cwd:            "/workspace/_worktrees/task-todo_0099",
		},
		"host-a/ses-false-disp": {
			HasAuthoritativeOrigin: true,
			StartedByPersona:       false,
			FirstMsgOrigin:         "user",
			SuggestedClass:         entry.SessionDirectHuman,
		},
	}

	// 1. Dry-run must leave SeenSessions, SessionBackfillVersion, and Entries untouched.
	dryRep := BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun:                      true,
		Observations:                obs,
		RevokeUnverifiedDirectHuman: true,
	})
	if dryRep.Updated != 4 || dryRep.CorrectedFromValid != 4 {
		t.Fatalf("dry-run report = %+v, want Updated=4 CorrectedFromValid=4", dryRep)
	}
	if st.SessionBackfillVersion != 0 || st.SeenSessions["host-a/ses-mislabeled"].SessionClass != entry.SessionDirectHuman {
		t.Fatalf("dry-run mutated state: version=%d class=%q", st.SessionBackfillVersion, st.SeenSessions["host-a/ses-mislabeled"].SessionClass)
	}
	if dryRep.OwnerQuotesDefault.Direct != 1 || dryRep.OwnerQuotesDefault.LegacyUnknown != 1 || dryRep.OwnerQuotesDefault.Automated != 1 {
		t.Fatalf("unexpected dry-run owner-quote buckets (default): %+v", dryRep.OwnerQuotesDefault)
	}
	if dryRep.OwnerQuotesStrict.Direct != 1 || dryRep.OwnerQuotesStrict.LegacyUnknown != 1 || dryRep.OwnerQuotesStrict.Automated != 1 {
		t.Fatalf("unexpected dry-run owner-quote buckets (strict): %+v", dryRep.OwnerQuotesStrict)
	}

	// 2. Apply updates SeenSessions only, never mutates Entries/Evidence or State.Version.
	applyRep := BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun:                      false,
		Observations:                obs,
		RevokeUnverifiedDirectHuman: true,
	})
	if applyRep.Updated != 4 || applyRep.CorrectedFromValid != 4 {
		t.Fatalf("apply report = %+v", applyRep)
	}
	if st.Version != Version || st.SessionBackfillVersion != CurrentSessionBackfillVersion {
		t.Fatalf("unexpected versions: State.Version=%d BackfillVersion=%d", st.Version, st.SessionBackfillVersion)
	}
	if got := st.SeenSessions["host-a/ses-mislabeled"].SessionClass; got != entry.SessionDispatchedTask {
		t.Fatalf("ses-mislabeled = %q, want dispatched_task", got)
	}
	if got := st.SeenSessions["host-a/ses-relay-strong"].SessionClass; got != entry.SessionDispatchedTask {
		t.Fatalf("ses-relay-strong = %q, want dispatched_task", got)
	}
	if got := st.SeenSessions["host-a/ses-false-disp"]; got.ByPersona || got.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("ses-false-disp not corrected: %+v", got)
	}
	if got := st.SeenSessions["host-a/enkeep.ses_0007"].SessionClass; got != "" {
		t.Fatalf("enkeep.ses_0007 = %q, want empty", got)
	}

	evAfter, err := json.Marshal(st.Entries)
	if err != nil {
		t.Fatal(err)
	}
	if string(evBefore) != string(evAfter) {
		t.Fatalf("BackfillSeenSessions mutated Entries/Evidence:\nbefore=%s\nafter=%s", evBefore, evAfter)
	}

	// 3. Re-running with the same inputs is strictly idempotent.
	rerunRep := BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun:                      false,
		Observations:                obs,
		RevokeUnverifiedDirectHuman: true,
	})
	if rerunRep.Updated != 0 || len(rerunRep.Audits) != 0 {
		t.Fatalf("second run was not idempotent: %+v", rerunRep)
	}
}

func TestBackfillSeenSessionsCorrectionClearsStaleMarkersAndSurvivesResync(t *testing.T) {
	st := &State{
		Version: Version,
		SeenSessions: map[string]*SeenSession{
			"host-a/ses-exit1": {
				ByPersona:          true,
				SessionClass:       entry.SessionDispatchedTask,
				SessionClassReason: "first_msg_relay_strong",
				FirstMsgOrigin:     "notice",
				FirstMsgRelay:      "persona_strong",
			},
			"host-a/ses-exit2": {
				ByPersona:          true,
				SessionClass:       entry.SessionDispatchedTask,
				SessionClassReason: "first_msg_relay_strong",
				FirstMsgOrigin:     "notice",
				FirstMsgRelay:      "persona_strong",
			},
		},
	}

	// Pass 1: Apply exit 1 (explicit override) and exit 2 (authoritative started_by_persona=false + clean first text).
	rep1 := BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun: false,
		Observations: map[string]SessionBackfillObservation{
			"host-a/ses-exit1": {
				ExplicitOverride:  true,
				ExplicitClass:     entry.SessionDirectHuman,
				ExplicitByPersona: false,
				ExplicitReason:    "operator_verified",
			},
			"host-a/ses-exit2": {
				HasAuthoritativeOrigin: true,
				StartedByPersona:       false,
				FirstMsgOrigin:         "user",
				FirstMsgText:           "Please review this change carefully",
				SuggestedClass:         entry.SessionDirectHuman,
			},
		},
	})
	if rep1.Updated != 2 {
		t.Fatalf("pass 1 Updated = %d, want 2: %+v", rep1.Updated, rep1)
	}
	for _, id := range []string{"host-a/ses-exit1", "host-a/ses-exit2"} {
		ss := st.SeenSessions[id]
		if ss.ByPersona || ss.SessionClass != entry.SessionDirectHuman {
			t.Fatalf("%s not corrected to human: %+v", id, ss)
		}
		if ss.FirstMsgOrigin == "notice" || ss.FirstMsgRelay != "" {
			t.Fatalf("%s retained stale automated markers: %+v", id, ss)
		}
		ev := entry.Evidence{
			Source:       entry.SrcAgent,
			Ref:          "agents/" + id,
			Day:          "2026-12-12",
			Who:          entry.WhoSelf,
			Role:         "user",
			Authority:    entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman,
			Quote:        "Keep deploys reversible",
		}
		if got := entry.ClassifyOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault); got != entry.OwnerQuoteDirect {
			t.Fatalf("ClassifyOwnerQuote(%s) = %q, want %q", id, got, entry.OwnerQuoteDirect)
		}
	}

	// Pass 2: Subsequent non-override backfill carrying conflicting strong automated signals
	// must NOT revert protected corrected sessions.
	rep2 := BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun: false,
		Observations: map[string]SessionBackfillObservation{
			"host-a/ses-exit1": {
				HasAuthoritativeOrigin: true,
				StartedByPersona:       true,
				FirstMsgOrigin:         "notice",
				FirstMsgRelay:          "persona_strong",
			},
			"host-a/ses-exit2": {
				HasAuthoritativeOrigin: true,
				StartedByPersona:       true,
				FirstMsgOrigin:         "notice",
				FirstMsgRelay:          "persona_strong",
			},
		},
	})
	if rep2.Updated != 0 || len(rep2.Audits) != 0 {
		t.Fatalf("subsequent non-override pass reverted protected sessions: %+v", rep2)
	}
	for _, id := range []string{"host-a/ses-exit1", "host-a/ses-exit2"} {
		ss := st.SeenSessions[id]
		if ss.ByPersona || ss.SessionClass != entry.SessionDirectHuman {
			t.Fatalf("%s was reverted by pass 2: %+v", id, ss)
		}
	}
}

func TestBackfillSeenSessionsExplicitAutomatedOverrideProtectedFromExit2(t *testing.T) {
	st := &State{
		SeenSessions: map[string]*SeenSession{
			"host-a/ses-exp-auto": {
				ByPersona:          true,
				SessionClass:       entry.SessionDispatchedTask,
				SessionClassReason: "explicit_override:operator_marked_automated",
			},
		},
	}

	rep := BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun: false,
		Observations: map[string]SessionBackfillObservation{
			"host-a/ses-exp-auto": {
				HasAuthoritativeOrigin: true,
				StartedByPersona:       false,
				FirstMsgOrigin:         "user",
				FirstMsgText:           "Please check the greenhouse inventory table",
				SuggestedClass:         entry.SessionDirectHuman,
			},
		},
	})
	ss := st.SeenSessions["host-a/ses-exp-auto"]
	if !ss.ByPersona || ss.SessionClass != entry.SessionDispatchedTask || ss.SessionClassReason != "explicit_override:operator_marked_automated" {
		t.Fatalf("explicit automated override was reverted by backfill exit 2: %+v (rep=%+v)", ss, rep)
	}
	if len(rep.Audits) != 0 {
		t.Fatalf("expected zero audits when explicit automated override is protected, got %+v", rep.Audits)
	}
}
