package entry

import "testing"

// TestChannelOfGuardMatrix is the defense-in-depth property check for channel
// classification hardening: for every structural derived-taint condition and every explicit
// channel value, ChannelOf must return C4 derived; for every clean speech condition
// and every explicit channel value it must return C3 asr. The explicit checklist
// counterexamples live in TestChannelOfTable (channel_test.go).
func TestChannelOfGuardMatrix(t *testing.T) {
	allCh := []Channel{"", ChannelConfirm, ChannelCorrect, ChannelTyped, ChannelASR, ChannelDerived}

	taintedBases := []struct {
		name string
		ev   Evidence
		meta UnitMeta
	}{
		{"reported_self_correction", Evidence{Source: SrcChat, Ref: "chats/g", Who: WhoSelf, Role: evidenceRoleUser, Reported: true, Authority: AuthDirectSelfCorrection}, UnitMeta{}},
		{"reported_authority", Evidence{Source: SrcChat, Ref: "chats/g2", Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthReportedByOther}, UnitMeta{Kind: "group"}},
		{"ai_authority_self_role", Evidence{Source: SrcAssistant, Ref: "chats/a", Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthAIInferred}, UnitMeta{}},
		{"auto_authority", Evidence{Source: SrcAssistant, Ref: "chats/b", Authority: AuthAutomatedDispatch}, UnitMeta{}},
		{"untrusted_coding", Evidence{Source: SrcAgent, Ref: "agents/m/s", Who: WhoSelf, Role: evidenceRoleUser, SessionClass: SessionCodingAgent, Authority: AuthDirectSelfCorrection}, UnitMeta{}},
		{"untrusted_dispatched", Evidence{Source: SrcAgent, Ref: "agents/m/d", SessionClass: SessionDispatchedTask}, UnitMeta{}},
		{"untrusted_metadev", Evidence{Source: SrcAssistant, Ref: "chats/m", SessionClass: SessionMetaDev}, UnitMeta{}},
		{"untrusted_scheduled", Evidence{Source: SrcAssistant, Ref: "chats/s", SessionClass: SessionScheduled}, UnitMeta{}},
		{"topic_ref", Evidence{Source: SrcKB, Ref: "topics/t", Authority: AuthDirectSelfCorrection}, UnitMeta{}},
		{"project_ref", Evidence{Source: SrcKB, Ref: "projects/p"}, UnitMeta{}},
		{"topic_meta_kind", Evidence{Source: SrcChat, Ref: "kb/t"}, UnitMeta{Kind: "topics"}},
		{"project_meta_kind", Evidence{Source: SrcChat, Ref: "kb/p"}, UnitMeta{Kind: "projects"}},
		{"memory_source", Evidence{Source: SrcMemory, Ref: "memory/n", Who: WhoSelf}, UnitMeta{}},
		{"tools_source", Evidence{Source: SrcTools, Ref: "segments/x"}, UnitMeta{Kind: "segments"}},
		{"ledger_source", Evidence{Source: SrcLedger, Ref: "ledger/d"}, UnitMeta{}},
		{"legacy_agent_empty_class", Evidence{Source: SrcAgent, Ref: "agents/old/s", Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthDirectSelfCorrection}, UnitMeta{}},
	}
	for _, tb := range taintedBases {
		for _, ch := range allCh {
			ev := tb.ev
			ev.Ch = ch
			if got := ChannelOf(ev, tb.meta); got != ChannelDerived {
				t.Errorf("tainted base %q with explicit Ch=%q: ChannelOf = %q, want derived", tb.name, ch, got)
			}
		}
	}

	speechBases := []struct {
		name string
		ev   Evidence
		meta UnitMeta
	}{
		{"s11_source", Evidence{Source: SrcRecording, Ref: "recordings/r", Who: WhoSelf, Role: evidenceRoleUser, Authority: AuthDirectSelfCorrection}, UnitMeta{}},
		{"recordings_ref", Evidence{Source: "", Ref: "recordings/r2", Who: WhoSelf}, UnitMeta{}},
		{"kind_recordings", Evidence{Source: SrcChat, Ref: "chats/v"}, UnitMeta{Kind: "recordings"}},
		{"kind_recording", Evidence{Source: SrcChat, Ref: "chats/v2"}, UnitMeta{Kind: "recording"}},
		{"transcribed_flag", Evidence{Source: SrcChat, Ref: "chats/v3", Who: WhoSelf, Role: evidenceRoleUser}, UnitMeta{Transcribed: true}},
	}
	for _, sb := range speechBases {
		for _, ch := range allCh {
			ev := sb.ev
			ev.Ch = ch
			if got := ChannelOf(ev, sb.meta); got != ChannelASR {
				t.Errorf("speech base %q with explicit Ch=%q: ChannelOf = %q, want asr", sb.name, ch, got)
			}
		}
	}

	// Speech + derived taint downgrades to C4 (relayed/AI/automated speech).
	taintedSpeech := []struct {
		name string
		ev   Evidence
		meta UnitMeta
	}{
		{"recording_reported", Evidence{Source: SrcRecording, Ref: "recordings/r", Reported: true}, UnitMeta{}},
		{"recording_ai_authority", Evidence{Source: SrcRecording, Ref: "recordings/r2", Authority: AuthAIInferred}, UnitMeta{}},
		{"transcribed_auto", Evidence{Source: SrcChat, Ref: "chats/v", Authority: AuthAutomatedDispatch}, UnitMeta{Transcribed: true}},
	}
	for _, ts := range taintedSpeech {
		for _, ch := range allCh {
			ev := ts.ev
			ev.Ch = ch
			if got := ChannelOf(ev, ts.meta); got != ChannelDerived {
				t.Errorf("tainted speech base %q with Ch=%q: ChannelOf = %q, want derived", ts.name, ch, got)
			}
		}
	}
}
