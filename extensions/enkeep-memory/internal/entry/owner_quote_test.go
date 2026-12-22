package entry

import "testing"

func TestClassifyOwnerQuotePrecedenceAndProfiles(t *testing.T) {
	cases := []struct {
		name        string
		ev          Evidence
		hint        SessionQuoteHint
		wantDefault OwnerQuoteClass
		wantStrict  OwnerQuoteClass
		okDefault   bool
		okStrict    bool
	}{
		{
			name: "direct human user quote admitted in both profiles",
			ev: Evidence{
				Source:       SrcAssistant,
				Ref:          "chats/assistant-1",
				Who:          WhoSelf,
				Role:         "user",
				Authority:    AuthDirectSelfStatement,
				SessionClass: SessionDirectHuman,
			},
			wantDefault: OwnerQuoteDirect,
			wantStrict:  OwnerQuoteDirect,
			okDefault:   true,
			okStrict:    true,
		},
		{
			name: "mislabeled DirectSelfStatement overridden by hint.ByPersona",
			ev: Evidence{
				Source:       SrcAgent,
				Ref:          "agents/host-a/ses-1",
				Who:          WhoSelf,
				Role:         "user",
				Authority:    AuthDirectSelfStatement,
				SessionClass: SessionDirectHuman,
			},
			hint:        SessionQuoteHint{ByPersona: true, SessionClass: SessionDispatchedTask},
			wantDefault: OwnerQuoteAutomated,
			wantStrict:  OwnerQuoteAutomated,
			okDefault:   false,
			okStrict:    false,
		},
		{
			name: "mislabeled DirectSelfStatement overridden by FirstMsgOrigin notice",
			ev: Evidence{
				Source:    SrcAgent,
				Ref:       "agents/host-a/ses-2",
				Who:       WhoSelf,
				Role:      "user",
				Authority: AuthDirectSelfStatement,
			},
			hint:        SessionQuoteHint{FirstMsgOrigin: "notice"},
			wantDefault: OwnerQuoteAutomated,
			wantStrict:  OwnerQuoteAutomated,
			okDefault:   false,
			okStrict:    false,
		},
		{
			name: "mislabeled DirectSelfStatement overridden by FirstMsgRelay persona_strong",
			ev: Evidence{
				Source:    SrcAgent,
				Ref:       "agents/host-a/ses-3",
				Who:       WhoSelf,
				Role:      "user",
				Authority: AuthDirectSelfStatement,
			},
			hint:        SessionQuoteHint{FirstMsgRelay: "persona_strong"},
			wantDefault: OwnerQuoteAutomated,
			wantStrict:  OwnerQuoteAutomated,
			okDefault:   false,
			okStrict:    false,
		},
		{
			name: "legacy unknown enkeep.ses_* without strong signal is LegacyUnknown",
			ev: Evidence{
				Source: SrcAgent,
				Ref:    "agents/host-a/enkeep.ses_0001",
				Who:    WhoSelf,
				Role:   "user",
			},
			wantDefault: OwnerQuoteLegacyUnknown,
			wantStrict:  OwnerQuoteLegacyUnknown,
			okDefault:   true,
			okStrict:    false,
		},
		{
			name: "legacy unknown enkeep.ses_* with strong automated hint is Automated",
			ev: Evidence{
				Source: SrcAgent,
				Ref:    "agents/host-a/enkeep.ses_0002",
				Who:    WhoSelf,
				Role:   "user",
			},
			hint:        SessionQuoteHint{ByPersona: true},
			wantDefault: OwnerQuoteAutomated,
			wantStrict:  OwnerQuoteAutomated,
			okDefault:   false,
			okStrict:    false,
		},
		{
			name: "weak task-todo path only excludes under ProfileStrict",
			ev: Evidence{
				Source:       SrcAgent,
				Ref:          "agents/host-a/ses-4",
				Who:          WhoSelf,
				Role:         "user",
				Authority:    AuthDirectSelfStatement,
				SessionClass: SessionCodingAgent,
			},
			hint:        SessionQuoteHint{Cwd: "/workspace/_worktrees/task-todo_0001"},
			wantDefault: OwnerQuoteDirect,
			wantStrict:  OwnerQuoteAutomated,
			okDefault:   true,
			okStrict:    false,
		},
		{
			name: "weak relay marker only excludes under ProfileStrict",
			ev: Evidence{
				Source:       SrcAgent,
				Ref:          "agents/host-a/ses-5",
				Who:          WhoSelf,
				Role:         "user",
				Authority:    AuthDirectSelfStatement,
				SessionClass: SessionCodingAgent,
			},
			hint:        SessionQuoteHint{FirstMsgRelay: "persona_weak"},
			wantDefault: OwnerQuoteDirect,
			wantStrict:  OwnerQuoteAutomated,
			okDefault:   true,
			okStrict:    false,
		},
		{
			name: "legacy unannotated row (empty Authority and SessionClass) admitted Default, rejected Strict",
			ev: Evidence{
				Source: SrcLedger,
				Ref:    "ledger:rule-1",
				Who:    WhoSelf,
				Role:   "user",
			},
			wantDefault: OwnerQuoteDirect,
			wantStrict:  OwnerQuoteNotOwner,
			okDefault:   true,
			okStrict:    false,
		},
		{
			name: "reported speech rejected in both profiles",
			ev: Evidence{
				Source:    SrcAssistant,
				Ref:       "chats/assistant-1",
				Who:       WhoSelf,
				Role:      "user",
				Reported:  true,
				Authority: AuthDirectSelfStatement,
			},
			wantDefault: OwnerQuoteNotOwner,
			wantStrict:  OwnerQuoteNotOwner,
			okDefault:   false,
			okStrict:    false,
		},
		{
			name: "assistant note memory and non-owner role rejected",
			ev: Evidence{
				Source:    SrcMemory,
				Ref:       "memory/note.md",
				Who:       WhoSelf,
				Role:      "user",
				Authority: AuthDirectSelfStatement,
			},
			wantDefault: OwnerQuoteNotOwner,
			wantStrict:  OwnerQuoteNotOwner,
			okDefault:   false,
			okStrict:    false,
		},
		{
			name: "AI-inferred authority with user role rejected in both profiles",
			ev: Evidence{
				Source:    SrcAssistant,
				Ref:       "chats/assistant-2",
				Who:       WhoSelf,
				Role:      "user",
				Authority: AuthAIInferred,
			},
			wantDefault: OwnerQuoteNotOwner,
			wantStrict:  OwnerQuoteNotOwner,
			okDefault:   false,
			okStrict:    false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyOwnerQuote(tc.ev, tc.hint, ProfileDefault); got != tc.wantDefault {
				t.Fatalf("ProfileDefault class = %v, want %v", got, tc.wantDefault)
			}
			if got := ClassifyOwnerQuote(tc.ev, tc.hint, ProfileStrict); got != tc.wantStrict {
				t.Fatalf("ProfileStrict class = %v, want %v", got, tc.wantStrict)
			}
			if got := IsOwnerQuote(tc.ev, tc.hint, ProfileDefault); got != tc.okDefault {
				t.Fatalf("IsOwnerQuote(Default) = %v, want %v", got, tc.okDefault)
			}
			if got := IsOwnerQuote(tc.ev, tc.hint, ProfileStrict); got != tc.okStrict {
				t.Fatalf("IsOwnerQuote(Strict) = %v, want %v", got, tc.okStrict)
			}
		})
	}
}

func TestSceneTypeOfEvidenceWithHintExcludesAutomated(t *testing.T) {
	ev := Evidence{
		Source:       SrcAgent,
		Ref:          "agents/host-a/ses-disp",
		Who:          WhoSelf,
		Role:         "user",
		Authority:    AuthDirectSelfStatement,
		SessionClass: SessionDispatchedTask,
	}
	if sc := SceneTypeOfEvidenceWithHint(ev, SessionQuoteHint{}); sc != "" {
		t.Fatalf("dispatched_task SceneType = %q, want empty", sc)
	}
	evClean := Evidence{
		Source:       SrcAgent,
		Ref:          "agents/host-a/ses-human",
		Who:          WhoSelf,
		Role:         "user",
		SessionClass: SessionCodingAgent,
	}
	if sc := SceneTypeOfEvidenceWithHint(evClean, SessionQuoteHint{ByPersona: true}); sc != "" {
		t.Fatalf("hint.ByPersona SceneType = %q, want empty", sc)
	}
	if sc := SceneTypeOfEvidenceWithHint(evClean, SessionQuoteHint{}); sc != SceneAgentWorkflow {
		t.Fatalf("clean coding_agent SceneType = %q, want %q", sc, SceneAgentWorkflow)
	}
}

func TestChannelOfWithHintForcesDerivedOnAutomatedHints(t *testing.T) {
	mislabeled := Evidence{
		Source:       SrcAgent,
		Ref:          "agents/host-a/ses-disp",
		Who:          WhoSelf,
		Role:         "user",
		Authority:    AuthDirectSelfCorrection,
		SessionClass: SessionDirectHuman,
		Ch:           ChannelCorrect,
	}
	for name, hint := range map[string]SessionQuoteHint{
		"by_persona":       {ByPersona: true},
		"dispatched_hint":  {SessionClass: SessionDispatchedTask},
		"scheduled_hint":   {SessionClass: SessionScheduled},
		"first_msg_notice": {FirstMsgOrigin: "notice"},
		"first_msg_strong": {FirstMsgRelay: "persona_strong"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ChannelOfWithHint(mislabeled, UnitMeta{}, hint); got != ChannelDerived {
				t.Fatalf("ChannelOfWithHint(%s) = %q, want derived", name, got)
			}
		})
	}
	// Clean direct human agent correction still maps to ChannelCorrect.
	if got := ChannelOfWithHint(mislabeled, UnitMeta{}, SessionQuoteHint{SessionClass: SessionDirectHuman}); got != ChannelCorrect {
		t.Fatalf("clean direct_human ChannelOfWithHint = %q, want correct", got)
	}
	// Non-self Who always falls to derived.
	other := Evidence{
		Source:    SrcAssistant,
		Ref:       "chats/c1",
		Who:       "person:alice",
		Role:      "user",
		Authority: AuthDirectSelfStatement,
	}
	if got := ChannelOfWithHint(other, UnitMeta{}, SessionQuoteHint{}); got != ChannelDerived {
		t.Fatalf("non-self Who ChannelOfWithHint = %q, want derived", got)
	}
}
