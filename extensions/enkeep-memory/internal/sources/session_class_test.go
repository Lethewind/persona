package sources

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestSeenOfCopiesCwdAndStrongReason(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	se := hubapi.Session{
		ID:        "ses-1",
		Machine:   "host-a",
		Title:     "Synthetic worker run",
		Agent:     "agent-cli",
		Project:   "demo-repo",
		Cwd:       "/workspace/_worktrees/task-todo_0001",
		Updated:   now,
		ByPersona: true,
	}
	got := seenOf(se, time.UTC)
	if got.Cwd != se.Cwd {
		t.Fatalf("Cwd = %q, want %q", got.Cwd, se.Cwd)
	}
	if got.SessionClass != entry.SessionDispatchedTask || got.SessionClassReason != ReasonByPersona {
		t.Fatalf("SessionClass/Reason = (%q, %q), want (%q, %q)", got.SessionClass, got.SessionClassReason, entry.SessionDispatchedTask, ReasonByPersona)
	}
}

func TestClassifyAgentSessionDetailedStrongVsWeak(t *testing.T) {
	se := hubapi.Session{ID: "ses-weak", Machine: "host-a", Title: "Human review"}
	items := []hubapi.Item{
		{Seq: 1, Kind: hubapi.KindUser, Text: "Please check how report_to_supervisor handles done_when fields."},
		{Seq: 2, Kind: hubapi.KindAgent, Text: "Checking now."},
		{Seq: 3, Kind: hubapi.KindUser, Text: "Also make sure we keep the schema backward compatible across versions."},
	}
	det := ClassifyAgentSessionDetailed(se, items)
	if det.Class == entry.SessionDispatchedTask || det.Class == entry.SessionScheduled {
		t.Fatalf("weak relay wording must not classify session as dispatched/scheduled: %+v", det)
	}
	if det.FirstMsgOrigin != "user" || det.FirstMsgRelay != relay.RelayPersonaWeak {
		t.Fatalf("FirstMsgOrigin/Relay = (%q, %q), want (user, persona_weak)", det.FirstMsgOrigin, det.FirstMsgRelay)
	}

	// Strong envelope on first user message triggers dispatched_task with strong reason.
	itemsStrong := []hubapi.Item{
		{Seq: 1, Kind: hubapi.KindUser, Text: "<persona-context kind=\"task\">brief</persona-context>\nRun tests"},
	}
	detStrong := ClassifyAgentSessionDetailed(se, itemsStrong)
	if detStrong.Class != entry.SessionDispatchedTask || detStrong.Reason != ReasonFirstMsgRelayStrong || detStrong.FirstMsgRelay != relay.RelayPersonaStrong {
		t.Fatalf("strong first message classification = %+v", detStrong)
	}
}

func TestMergeSessionClassStickinessAndCorrectionExits(t *testing.T) {
	// 1. Strong sticky class survives incremental non-strong reads.
	prevStrong := store.SeenSession{
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonFirstMsgRelayStrong,
		FirstMsgOrigin:     "user",
		FirstMsgRelay:      relay.RelayPersonaStrong,
	}
	nextInc := store.SeenSession{
		SessionClass:       entry.SessionDirectHuman,
		SessionClassReason: ReasonDirectHuman,
	}
	merged, audit := MergeSessionClass(prevStrong, nextInc, SessionMergeMeta{SessionID: "host-a/ses-1", FromStart: false})
	if audit != nil {
		t.Fatalf("unexpected audit on sticky keep: %+v", audit)
	}
	if merged.SessionClass != entry.SessionDispatchedTask || merged.SessionClassReason != ReasonFirstMsgRelayStrong {
		t.Fatalf("strong sticky class was overwritten: %+v", merged)
	}

	// 2. Weak signal never sticks and never overwrites an existing class.
	prevHuman := store.SeenSession{
		SessionClass:       entry.SessionDirectHuman,
		SessionClassReason: ReasonDirectHuman,
	}
	nextWeak := store.SeenSession{
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonWeakRelay,
	}
	mergedWeak, audit := MergeSessionClass(prevHuman, nextWeak, SessionMergeMeta{SessionID: "host-a/ses-2", FromStart: true})
	if audit != nil || mergedWeak.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("weak signal overwrote existing class: merged=%+v audit=%+v", mergedWeak, audit)
	}
	mergedWeakEmpty, _ := MergeSessionClass(store.SeenSession{}, nextWeak, SessionMergeMeta{SessionID: "host-a/ses-2b", FromStart: true})
	if mergedWeakEmpty.SessionClass != "" {
		t.Fatalf("weak signal stuck on empty prev: %+v", mergedWeakEmpty)
	}

	// 3. Correction exit 1: explicit override revokes sticky dispatched/ByPersona with content-free audit.
	prevByPersona := store.SeenSession{
		ByPersona:          true,
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonByPersona,
	}
	overridden, audit := MergeSessionClass(prevByPersona, store.SeenSession{
		ByPersona:    false,
		SessionClass: entry.SessionDirectHuman,
	}, SessionMergeMeta{
		SessionID:        "host-a/ses-3",
		ExplicitOverride: true,
		ExplicitReason:   "operator_verified_human",
	})
	if audit == nil || overridden.ByPersona || overridden.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("explicit override failed: merged=%+v audit=%+v", overridden, audit)
	}
	if audit.OldClass != entry.SessionDispatchedTask || audit.NewClass != entry.SessionDirectHuman || !audit.OldByPersona || audit.NewByPersona {
		t.Fatalf("unexpected explicit override audit: %+v", audit)
	}

	// 4. Correction exit 2: authoritative platform origin started_by_persona=false + first_msg_origin=user.
	corrected, audit := MergeSessionClass(prevByPersona, store.SeenSession{
		SessionClass:   entry.SessionDirectHuman,
		FirstMsgOrigin: "user",
	}, SessionMergeMeta{
		SessionID:              "host-a/ses-4",
		HasAuthoritativeOrigin: true,
		StartedByPersona:       false,
		FirstMsgOrigin:         "user",
		FromStart:              true,
	})
	if audit == nil || corrected.ByPersona || corrected.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("authoritative platform correction failed: merged=%+v audit=%+v", corrected, audit)
	}
	if audit.Reason != ReasonPlatformAuthoritativeUser || strings.Contains(audit.Reason, "quote") {
		t.Fatalf("unexpected authoritative audit reason: %+v", audit)
	}
}

func TestMergeSessionClassProtectedCorrectionSurvivesResyncAndClearsStaleFields(t *testing.T) {
	polluted := store.SeenSession{
		ByPersona:          true,
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonFirstMsgRelayStrong,
		FirstMsgOrigin:     "notice",
		FirstMsgRelay:      relay.RelayPersonaStrong,
	}

	// Path A: Correction exit 1 (explicit override) clears stale automated first-message
	// markers and survives a subsequent sync carrying ByPersona=true.
	overridden, audit := MergeSessionClass(polluted, store.SeenSession{
		ByPersona:    false,
		SessionClass: entry.SessionDirectHuman,
	}, SessionMergeMeta{
		SessionID:        "host-a/ses-e2e-1",
		ExplicitOverride: true,
		ExplicitReason:   "operator_verified_human",
	})
	if audit == nil || overridden.ByPersona || overridden.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("exit 1 override failed: merged=%+v audit=%+v", overridden, audit)
	}
	if overridden.FirstMsgOrigin != "" || overridden.FirstMsgRelay != "" {
		t.Fatalf("exit 1 left stale automated first-message markers: origin=%q relay=%q", overridden.FirstMsgOrigin, overridden.FirstMsgRelay)
	}
	if !IsProtectedCorrectionReason(overridden.SessionClassReason) {
		t.Fatalf("exit 1 reason not protected: %q", overridden.SessionClassReason)
	}

	resynced1, audit1 := MergeSessionClass(overridden, store.SeenSession{
		ByPersona:          true,
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonByPersona,
		FirstMsgOrigin:     "notice",
		FirstMsgRelay:      relay.RelayPersonaStrong,
	}, SessionMergeMeta{
		SessionID: "host-a/ses-e2e-1",
		FromStart: false,
	})
	if audit1 != nil {
		t.Fatalf("subsequent non-override sync emitted unexpected audit: %+v", audit1)
	}
	if resynced1.ByPersona || resynced1.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("subsequent sync reverted exit 1 correction: %+v", resynced1)
	}
	if resynced1.FirstMsgOrigin != "" || resynced1.FirstMsgRelay != "" {
		t.Fatalf("subsequent sync re-injected stale automated markers: %+v", resynced1)
	}

	st1 := &store.State{
		SeenSessions: map[string]*store.SeenSession{"host-a/ses-e2e-1": &resynced1},
	}
	ev1 := entry.Evidence{
		Source:       entry.SrcAgent,
		Ref:          "agents/host-a/ses-e2e-1",
		Day:          "2026-12-12",
		Who:          entry.WhoSelf,
		Role:         "user",
		Authority:    entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman,
		Quote:        "Keep migrations idempotent",
	}
	if got := entry.ClassifyOwnerQuote(ev1, st1.QuoteHint(ev1.Ref), entry.ProfileDefault); got != entry.OwnerQuoteDirect {
		t.Fatalf("ClassifyOwnerQuote(default) after exit 1 resync = %q, want %q", got, entry.OwnerQuoteDirect)
	}
	if got := entry.ClassifyOwnerQuote(ev1, st1.QuoteHint(ev1.Ref), entry.ProfileStrict); got != entry.OwnerQuoteDirect {
		t.Fatalf("ClassifyOwnerQuote(strict) after exit 1 resync = %q, want %q", got, entry.OwnerQuoteDirect)
	}

	// Path B: Correction exit 2 (authoritative started_by_persona=false + FromStart user message
	// with RelayNone) clears stale FirstMsgOrigin="notice" and FirstMsgRelay="persona_strong",
	// then survives a subsequent sync carrying ByPersona=true.
	corrected, audit2 := MergeSessionClass(polluted, store.SeenSession{
		SessionClass:   entry.SessionDirectHuman,
		FirstMsgOrigin: "user",
		FirstMsgRelay:  relay.RelayNone,
	}, SessionMergeMeta{
		SessionID:              "host-a/ses-e2e-2",
		HasAuthoritativeOrigin: true,
		StartedByPersona:       false,
		FirstMsgOrigin:         "user",
		FirstMsgRelay:          relay.RelayNone,
		FromStart:              true,
	})
	if audit2 == nil || corrected.ByPersona || corrected.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("exit 2 correction deadlocked or failed: merged=%+v audit=%+v", corrected, audit2)
	}
	if corrected.FirstMsgOrigin != "user" || corrected.FirstMsgRelay != "" {
		t.Fatalf("exit 2 failed to clear stale markers: origin=%q relay=%q", corrected.FirstMsgOrigin, corrected.FirstMsgRelay)
	}

	resynced2, audit2b := MergeSessionClass(corrected, store.SeenSession{
		ByPersona:          true,
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonByPersona,
	}, SessionMergeMeta{
		SessionID: "host-a/ses-e2e-2",
		FromStart: false,
	})
	if audit2b != nil || resynced2.ByPersona || resynced2.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("subsequent sync reverted exit 2 correction: merged=%+v audit=%+v", resynced2, audit2b)
	}

	st2 := &store.State{
		SeenSessions: map[string]*store.SeenSession{"host-a/ses-e2e-2": &resynced2},
	}
	ev2 := entry.Evidence{
		Source:       entry.SrcAgent,
		Ref:          "agents/host-a/ses-e2e-2",
		Day:          "2026-12-12",
		Who:          entry.WhoSelf,
		Role:         "user",
		Authority:    entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman,
		Quote:        "Always verify backups before pruning",
	}
	if got := entry.ClassifyOwnerQuote(ev2, st2.QuoteHint(ev2.Ref), entry.ProfileDefault); got != entry.OwnerQuoteDirect {
		t.Fatalf("ClassifyOwnerQuote(default) after exit 2 resync = %q, want %q", got, entry.OwnerQuoteDirect)
	}
	if got := entry.ClassifyOwnerQuote(ev2, st2.QuoteHint(ev2.Ref), entry.ProfileStrict); got != entry.OwnerQuoteDirect {
		t.Fatalf("ClassifyOwnerQuote(strict) after exit 2 resync = %q, want %q", got, entry.OwnerQuoteDirect)
	}
}

func TestMergeSessionClassExplicitAutomatedOverrideNotRevertedByPlatformExit2(t *testing.T) {
	// Session explicitly overridden to an automated dispatched class by an operator/supervisor.
	prev, auditInit := MergeSessionClass(store.SeenSession{
		SessionClass: entry.SessionDirectHuman,
		ByPersona:    false,
	}, store.SeenSession{
		SessionClass: entry.SessionDispatchedTask,
		ByPersona:    true,
	}, SessionMergeMeta{
		SessionID:        "host-a/ses-explicit-auto",
		ExplicitOverride: true,
		ExplicitReason:   "operator_marked_automated",
	})
	if auditInit == nil || !IsExplicitOverrideReason(prev.SessionClassReason) {
		t.Fatalf("expected explicit override to record explicit_override reason, got prev=%+v audit=%+v", prev, auditInit)
	}

	// Subsequent ordinary platform sync claiming started_by_persona=false + user first message
	// must NOT overwrite an explicit automated override via correction exit 2.
	merged, audit := MergeSessionClass(prev, store.SeenSession{
		SessionClass:   entry.SessionDirectHuman,
		FirstMsgOrigin: "user",
		FirstMsgRelay:  relay.RelayNone,
	}, SessionMergeMeta{
		SessionID:              "host-a/ses-explicit-auto",
		HasAuthoritativeOrigin: true,
		StartedByPersona:       false,
		FirstMsgOrigin:         "user",
		FirstMsgRelay:          relay.RelayNone,
		FromStart:              true,
	})
	if audit != nil {
		t.Fatalf("platform exit 2 must not override explicit automated override: audit=%+v", audit)
	}
	if !merged.ByPersona || merged.SessionClass != entry.SessionDispatchedTask || !IsExplicitOverrideReason(merged.SessionClassReason) {
		t.Fatalf("explicit automated override was reverted by platform exit 2: %+v", merged)
	}
}
