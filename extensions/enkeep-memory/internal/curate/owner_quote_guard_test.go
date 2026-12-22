package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

func TestEntryEvidenceWithAutomatedSessionHintAndRecordingFloor(t *testing.T) {
	st := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-disp": {
				ByPersona:      true,
				SessionClass:   entry.SessionDispatchedTask,
				FirstMsgOrigin: "notice",
			},
		},
	}
	c := &Curator{St: &store.Store{S: st}}
	u := &Unit{
		Ref:   "agents/host-a/ses-disp",
		Day:   "2026-12-12",
		Lines: []norm.Line{{N: 1, Speaker: norm.Me, Body: "Always keep staging logs clean"}},
		Who:   map[int]string{1: entry.WhoSelf},
	}
	w := &verify.Window{All: map[int]norm.Line{1: {N: 1, Speaker: norm.Me, Body: "Always keep staging logs clean"}}}
	cited := []store.Evidence{{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: "Always keep staging logs clean"}}
	attr := c.attributeEvidence(u, nil, w, cited)
	got := c.entryEvidenceWith(u, nil, w, true, attr, nil)
	if len(got) != 1 {
		t.Fatalf("entryEvidenceWith returned %d rows, want 1", len(got))
	}
	if got[0].Authority != entry.AuthAutomatedDispatch {
		t.Fatalf("Authority = %q, want %q", got[0].Authority, entry.AuthAutomatedDispatch)
	}
	if ch := entry.ChannelOfWithHint(got[0], entry.UnitMeta{}, st.QuoteHint(got[0].Ref)); ch != entry.ChannelDerived {
		t.Fatalf("ChannelOfWithHint = %q, want derived", ch)
	}

	// Recording unit stays at AuthDirectSelfStatement (never upgraded to AuthDirectSelfCorrection)
	// and maps to ChannelASR even when carrying an explicit correction flag/cue.
	recUnit := &Unit{
		Ref:   "recordings/rec-001",
		Day:   "2026-12-12",
		Lines: []norm.Line{{N: 1, Speaker: norm.Me, Body: "Do not do that, I already told you to run regression checks first"}},
		Who:   map[int]string{1: entry.WhoSelf},
	}
	recWin := &verify.Window{All: map[int]norm.Line{1: {N: 1, Speaker: norm.Me, Body: "Do not do that, I already told you to run regression checks first"}}}
	recCited := []store.Evidence{{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: "Do not do that, I already told you to run regression checks first"}}
	recAttr := c.attributeEvidence(recUnit, nil, recWin, recCited)
	recGot := c.entryEvidenceWith(recUnit, nil, recWin, true, recAttr, nil)
	if len(recGot) != 1 {
		t.Fatalf("recording entryEvidenceWith returned %d rows, want 1", len(recGot))
	}
	if recGot[0].Authority != entry.AuthDirectSelfStatement {
		t.Fatalf("recording Authority = %q, want %q", recGot[0].Authority, entry.AuthDirectSelfStatement)
	}
	if ch := entry.ChannelOfWithHint(recGot[0], entry.UnitMeta{}, entry.SessionQuoteHint{}); ch != entry.ChannelASR {
		t.Fatalf("recording ChannelOfWithHint = %q, want %q", ch, entry.ChannelASR)
	}
}

func TestThresholdsDirectSelfGuardRejectsAutomatedHint(t *testing.T) {
	st := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-auto": {
				ByPersona:    true,
				SessionClass: entry.SessionDispatchedTask,
			},
		},
	}
	e := &entry.Entry{
		ID:    "e-guard",
		Facet: entry.Interaction,
		Grain: entry.Action,
		Type:  entry.LedgerKindGuardrail,
		Flags: []string{"durable"},
		Evidence: []entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agents/host-a/ses-auto",
			Day:       "2026-12-12",
			Who:       entry.WhoSelf,
			Role:      "user",
			Authority: entry.AuthDirectSelfStatement, // mislabeled by legacy migration
			Quote:     "Never deploy without running synthetic smoke checks",
		}},
	}
	if hasDirectSelfEvidence(st, e) {
		t.Fatalf("hasDirectSelfEvidence must reject evidence backed by ByPersona/dispatched session")
	}
	if dec, _ := Settle(st, e, Tally{}, "2026-12-12"); dec.Status == entry.Stable {
		t.Fatalf("Settle promoted automated durable guardrail to Stable: %+v", dec)
	}
}

func TestBlockedUntrustedAgentAuthorityChecksSessionHint(t *testing.T) {
	st := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-auto": {
				ByPersona:      true,
				SessionClass:   entry.SessionDispatchedTask,
				FirstMsgOrigin: "notice",
			},
		},
	}
	e := &entry.Entry{
		ID:    "e-judgement",
		Facet: entry.Judgement,
		Grain: entry.Action,
		Type:  "correction",
		Evidence: []entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agents/host-a/ses-auto",
			Day:       "2026-12-12",
			Who:       entry.WhoSelf,
			Role:      "user",
			Authority: entry.AuthDirectSelfCorrection,
			Quote:     "Do not skip verification",
		}},
	}
	if !blockedUntrustedAgentAuthority(st, e) {
		t.Fatalf("blockedUntrustedAgentAuthority must block judgement backed only by automated session hint")
	}
}

func TestEvidenceIsDirectUserRejectsAutomatedAndNonOwner(t *testing.T) {
	autoEv := entry.Evidence{
		Source:       entry.SrcAgent,
		Ref:          "agents/host-a/ses-1",
		Who:          entry.WhoSelf,
		Role:         "user",
		Authority:    entry.AuthAutomatedDispatch,
		SessionClass: entry.SessionDispatchedTask,
	}
	if evidenceIsDirectUser(autoEv) {
		t.Fatalf("automated dispatch evidence must not pass evidenceIsDirectUser")
	}
	botEv := entry.Evidence{
		Source: entry.SrcAssistant,
		Ref:    "chats/c1",
		Who:    entry.WhoSelf,
		Role:   "assistant",
	}
	if evidenceIsDirectUser(botEv) {
		t.Fatalf("assistant role evidence must not pass evidenceIsDirectUser")
	}
	humanEv := entry.Evidence{
		Source:       entry.SrcAssistant,
		Ref:          "chats/c1",
		Who:          entry.WhoSelf,
		Role:         "user",
		Authority:    entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman,
	}
	if !evidenceIsDirectUser(humanEv) {
		t.Fatalf("clean human evidence must pass evidenceIsDirectUser")
	}
}
