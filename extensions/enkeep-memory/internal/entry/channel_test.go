package entry

import "testing"

// TestChannelOfTable covers the full channel derivation matrix: all five
// channels C0–C4 plus explicit-value, unknown, and boundary cases. Every fixture is synthetic.
func TestChannelOfTable(t *testing.T) {
	cases := []struct {
		name string
		ev   Evidence
		meta UnitMeta
		want Channel
	}{
		// ---- C0 confirm: structured strong credentials -----------------------
		{"C0 ask-card answer S2", Evidence{Source: SrcAsk, Ref: "asks/synth-day-1", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthDirectSelfStatement}, UnitMeta{}, ChannelConfirm},
		{"C0 to-do decision S5", Evidence{Source: SrcTodo, Ref: "todos/synth-todo-1", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser}, UnitMeta{}, ChannelConfirm},
		{"C0 knowledge-base contact S9", Evidence{Source: SrcKB, Ref: "people/synth-person-1", Day: "2026-12-05"}, UnitMeta{}, ChannelConfirm},
		{"C0 user-confirmed seed authority", Evidence{Authority: AuthUserConfirmedSeed, Quote: "synthetic confirmed profile fact"}, UnitMeta{}, ChannelConfirm},
		{"C0 calendar event by ref prefix", Evidence{Source: SrcChat, Ref: "events/synth-event-1", Day: "2026-12-05"}, UnitMeta{}, ChannelConfirm},
		{"C0 calendar event by unit meta kind", Evidence{Source: SrcChat, Ref: "kb/synth-cal-1", Day: "2026-12-05"}, UnitMeta{Kind: "events"}, ChannelConfirm},
		{"C0 explicit adapter channel honored", Evidence{Source: SrcChat, Ref: "chats/synth-chat-1", Day: "2026-12-05", Ch: ChannelConfirm}, UnitMeta{}, ChannelConfirm},

		// ---- C1 correct: direct self correction on non-speech sources ----------
		{"C1 typed assistant-chat correction authority", Evidence{Source: SrcAssistant, Ref: "chats/persona-synth-1", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthDirectSelfCorrection, Quote: "搞错了，应该是乙"}, UnitMeta{}, ChannelCorrect},
		{"C1 explicit correct on typed chat", Evidence{Source: SrcChat, Ref: "chats/synth-chat-2", Day: "2026-12-05", Ch: ChannelCorrect}, UnitMeta{Kind: "dm"}, ChannelCorrect},

		// ---- C2 typed: the user's own typed direct-human line -----------------
		{"C2 direct self statement S1", Evidence{Source: SrcAssistant, Ref: "chats/persona-synth-2", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthDirectSelfStatement}, UnitMeta{}, ChannelTyped},
		{"C2 dm chat self line without authority", Evidence{Source: SrcChat, Ref: "chats/synth-chat-3", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser}, UnitMeta{Kind: "dm"}, ChannelTyped},
		{"C2 legacy self line with empty role", Evidence{Source: SrcChat, Ref: "chats/synth-chat-4", Day: "2026-12-05", Who: WhoSelf}, UnitMeta{}, ChannelTyped},
		{"C2 about-me self report S7", Evidence{Source: SrcAbout, Ref: "about/me", Day: "2026-12-05", Who: WhoSelf, Authority: AuthDirectSelfStatement}, UnitMeta{}, ChannelTyped},

		// ---- C3 asr: recordings and adapter transcription, speech floor --------
		{"C3 S11 recording with correction authority clamped", Evidence{Source: SrcRecording, Ref: "recordings/synth-rec-1", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthDirectSelfCorrection, Quote: "搞错了，不是甲，是乙"}, UnitMeta{}, ChannelASR},
		{"C3 S11 explicit correct clamped to asr", Evidence{Source: SrcRecording, Ref: "recordings/synth-rec-2", Day: "2026-12-05", Ch: ChannelCorrect}, UnitMeta{}, ChannelASR},
		{"C3 S11 explicit typed clamped to asr", Evidence{Source: SrcRecording, Ref: "recordings/synth-rec-3", Day: "2026-12-05", Ch: ChannelTyped, Authority: AuthDirectSelfStatement}, UnitMeta{}, ChannelASR},
		{"C3 recordings ref prefix without source code", Evidence{Source: "", Ref: "recordings/synth-rec-4", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthDirectSelfCorrection}, UnitMeta{}, ChannelASR},
		{"C3 adapter-marked transcribed chat voice", Evidence{Source: SrcChat, Ref: "chats/synth-voice-1", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthDirectSelfCorrection}, UnitMeta{Transcribed: true}, ChannelASR},
		{"C3 plain recording self statement", Evidence{Source: SrcRecording, Ref: "recordings/synth-rec-5", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthDirectSelfStatement}, UnitMeta{Kind: "recordings"}, ChannelASR},

		// ---- C4 derived: everything else is a challenger source ---------------
		{"C4 agent session AI inferred S3", Evidence{Source: SrcAgent, Ref: "agents/synth-machine/synth-session-1", Day: "2026-12-05", Role: "agent_draft", Authority: AuthAIInferred}, UnitMeta{}, ChannelDerived},
		{"C4 tool segment S4", Evidence{Source: SrcTools, Ref: "segments/synth-seg-1", Day: "2026-12-05", Authority: AuthAIInferred}, UnitMeta{Kind: "segments"}, ChannelDerived},
		{"C4 reported third-party line", Evidence{Source: SrcChat, Ref: "chats/synth-group-1", Day: "2026-12-05", Who: "person:synth-person-9", Role: "other", Reported: true, ReportedBy: "speaker-a", Authority: AuthReportedByOther}, UnitMeta{Kind: "group"}, ChannelDerived},
		{"C4 assistant role line", Evidence{Source: SrcAssistant, Ref: "chats/persona-synth-3", Day: "2026-12-05", Role: "assistant", Authority: AuthAIInferred}, UnitMeta{}, ChannelDerived},
		{"C4 automated dispatch authority", Evidence{Source: SrcAssistant, Ref: "chats/persona-synth-4", Day: "2026-12-05", Authority: AuthAutomatedDispatch, SessionClass: SessionScheduled}, UnitMeta{}, ChannelDerived},
		{"C4 assistant memory note S6", Evidence{Source: SrcMemory, Ref: "memory/synth-note.md", Day: "2026-12-05", Authority: AuthAIInferred}, UnitMeta{}, ChannelDerived},
		{"C4 structured ledger row S12", Evidence{Source: SrcLedger, Ref: "ledger/2026-12-05", Day: "2026-12-05", Authority: AuthAIInferred}, UnitMeta{}, ChannelDerived},
		{"C4 sent provenance without self attribution", Evidence{Source: SrcSent, Ref: "sent/synth-sent-1", Day: "2026-12-05", Role: evidenceRoleUser}, UnitMeta{}, ChannelDerived},
		{"C4 unknown source code", Evidence{Source: "S99", Ref: "weird/synth-x", Day: "2026-12-05"}, UnitMeta{}, ChannelDerived},
		{"C4 zero evidence defaults conservative", Evidence{}, UnitMeta{}, ChannelDerived},
		{"invalid explicit channel ignored, derivation proceeds", Evidence{Source: SrcChat, Ref: "chats/synth-chat-9", Day: "2026-12-05", Ch: Channel("not-a-channel"), Who: WhoSelf, Role: evidenceRoleUser}, UnitMeta{}, ChannelTyped},

		// ---- channel clamping and source-floor checks ----
		// A self-attributed line that is relayed or sits in a non-direct-human
		// session must never reach C2/C1.
		{"WhoSelf+Reported=true -> derived", Evidence{Source: SrcChat, Ref: "chats/synth-ch-g1", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, Reported: true}, UnitMeta{}, ChannelDerived},
		{"WhoSelf+SessionScheduled -> derived", Evidence{Source: SrcAssistant, Ref: "chats/persona-ch-cron", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, SessionClass: SessionScheduled, Authority: AuthDirectSelfStatement}, UnitMeta{}, ChannelDerived},
		{"WhoSelf+SessionMetaDev -> derived", Evidence{Source: SrcAssistant, Ref: "chats/persona-ch-dev", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, SessionClass: SessionMetaDev, Authority: AuthDirectSelfCorrection}, UnitMeta{}, ChannelDerived},
		{"WhoSelf+SessionDispatchedTask -> derived", Evidence{Source: SrcAgent, Ref: "agents/synth-m/ch-d", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, SessionClass: SessionDispatchedTask, Authority: AuthDirectSelfStatement}, UnitMeta{}, ChannelDerived},
		{"WhoSelf+SessionCodingAgent -> derived", Evidence{Source: SrcAgent, Ref: "agents/synth-m/ch-c", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, SessionClass: SessionCodingAgent, Authority: AuthDirectSelfStatement}, UnitMeta{}, ChannelDerived},
		{"legacy SrcAgent empty class + WhoSelf -> derived", Evidence{Source: SrcAgent, Ref: "agents/synth-old/ch-1", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthDirectSelfStatement}, UnitMeta{}, ChannelDerived},
		{"control SrcAgent DirectHuman + WhoSelf -> typed", Evidence{Source: SrcAgent, Ref: "agents/synth-m/ch-h", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, SessionClass: SessionDirectHuman, Authority: AuthDirectSelfStatement}, UnitMeta{}, ChannelTyped},
		{"control SrcAgent DirectHuman correction -> correct", Evidence{Source: SrcAgent, Ref: "agents/synth-m/ch-h2", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, SessionClass: SessionDirectHuman, Authority: AuthDirectSelfCorrection}, UnitMeta{}, ChannelCorrect},
		// S9 is not uniformly C0; derived KB pages are C4, identity rows stay C0.
		{"SrcKB projects/... -> derived", Evidence{Source: SrcKB, Ref: "projects/synth-ch-project", Day: "2026-12-05"}, UnitMeta{}, ChannelDerived},
		{"SrcKB topics/... -> derived", Evidence{Source: SrcKB, Ref: "topics/synth-ch-topic", Day: "2026-12-05"}, UnitMeta{}, ChannelDerived},
		{"SrcKB people/... -> confirm", Evidence{Source: SrcKB, Ref: "people/synth-ch-person", Day: "2026-12-05"}, UnitMeta{}, ChannelConfirm},
		{"SrcKB topics meta kind -> derived", Evidence{Source: SrcKB, Ref: "kb/synth-ch-topic", Day: "2026-12-05"}, UnitMeta{Kind: "topics"}, ChannelDerived},
		// Explicit high channels are clamped back by the hard guards.
		{"Reported + explicit confirm clamped -> derived", Evidence{Source: SrcChat, Ref: "chats/synth-ch-g2", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, Reported: true, Ch: ChannelConfirm}, UnitMeta{}, ChannelDerived},
		{"SessionMetaDev + explicit correct clamped -> derived", Evidence{Source: SrcAssistant, Ref: "chats/persona-ch-dev2", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser, SessionClass: SessionMetaDev, Ch: ChannelCorrect}, UnitMeta{}, ChannelDerived},
		{"topics ref + explicit confirm clamped -> derived", Evidence{Source: SrcKB, Ref: "topics/synth-ch-t2", Day: "2026-12-05", Ch: ChannelConfirm}, UnitMeta{}, ChannelDerived},
		{"recording + Reported -> derived", Evidence{Source: SrcRecording, Ref: "recordings/synth-ch-r", Day: "2026-12-05", Reported: true, Authority: AuthReportedByOther}, UnitMeta{}, ChannelDerived},
		{"S11 + explicit confirm stays asr", Evidence{Source: SrcRecording, Ref: "recordings/synth-ch-r2", Day: "2026-12-05", Ch: ChannelConfirm}, UnitMeta{}, ChannelASR},
		// AuthUserConfirmedSeed stays C0 even on derived source codes.
		{"seed authority on S6 memory source -> confirm", Evidence{Source: SrcMemory, Ref: "memory/synth-ch-seed.md", Day: "2026-12-05", Authority: AuthUserConfirmedSeed}, UnitMeta{}, ChannelConfirm},
		{"seed authority on S12 ledger source -> confirm", Evidence{Source: SrcLedger, Ref: "ledger/2026-12-05", Day: "2026-12-05", Authority: AuthUserConfirmedSeed}, UnitMeta{}, ChannelConfirm},
		// Non-standard Ref recording units are still detected via meta kind aliases.
		{"meta.Kind recording alias -> asr", Evidence{Source: SrcChat, Ref: "chats/synth-ch-voice", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser}, UnitMeta{Kind: "recording"}, ChannelASR},
		{"meta.Kind recordings alias -> asr", Evidence{Source: SrcChat, Ref: "chats/synth-ch-voice2", Day: "2026-12-05", Who: WhoSelf, Role: evidenceRoleUser}, UnitMeta{Kind: "recordings"}, ChannelASR},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ChannelOf(tc.ev, tc.meta); got != tc.want {
				t.Fatalf("ChannelOf(ev=%+v, meta=%+v) = %q, want %q", tc.ev, tc.meta, got, tc.want)
			}
		})
	}
}

func TestChannelRankParseAndValid(t *testing.T) {
	// The five locked values are all valid and parse case/space-insensitively.
	for _, c := range Channels {
		if !c.Valid() {
			t.Errorf("channel %q not Valid", c)
		}
		if got, ok := ParseChannel("  " + string(c) + " "); !ok || got != c {
			t.Errorf("ParseChannel(%q) = %q,%v want %q,true", c, got, ok, c)
		}
	}
	if Channel("nope").Valid() {
		t.Error("unknown channel reported valid")
	}
	if _, ok := ParseChannel("correction"); ok {
		t.Error("legacy-ish value 'correction' must not parse as a Channel")
	}
	// Weight follows C0 > C1 > C2 > C3 > C4.
	rank := []Channel{ChannelConfirm, ChannelCorrect, ChannelTyped, ChannelASR, ChannelDerived}
	for i := 1; i < len(rank); i++ {
		if rank[i-1].Weight() <= rank[i].Weight() {
			t.Errorf("rank order broken at %s(%d) <= %s(%d)", rank[i-1], rank[i-1].Weight(), rank[i], rank[i].Weight())
		}
	}
	if Channel("").Weight() != 0 {
		t.Error("empty channel weight must be 0")
	}
}

func TestEntryKindEnum(t *testing.T) {
	for _, k := range EntryKinds {
		if !k.Valid() {
			t.Errorf("EntryKind %q not valid", k)
		}
	}
	want := map[EntryKind]string{
		KindState: "state", KindEvent: "event", KindPlan: "plan",
		KindRule: "rule", KindTrait: "trait", KindRelation: "relation",
	}
	for k, v := range want {
		if string(k) != v {
			t.Errorf("kind constant %q serializes as %q, want %q", k, string(k), v)
		}
	}
	if EntryKind("").Valid() {
		t.Error("empty EntryKind (legacy marker) must not be a valid enum value")
	}
	if EntryKind("episode").Valid() {
		t.Error("unknown EntryKind must be invalid")
	}
}
