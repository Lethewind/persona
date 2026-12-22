package provenance

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
)

func TestSystemCodeStrict(t *testing.T) {
	cases := []struct {
		ref  string
		kind string
		want string
	}{
		{"chats/persona-synth-1", "", entry.SrcAssistant},
		{"chats/persona-", "", entry.SrcAssistant},
		{"chats/persona-synth-1", "segments", entry.SrcAssistant}, // chats/persona- takes precedence over kind==segments
		{"agents/synth-agent-1", "", entry.SrcAgent},
		{"agents/synth-agent-1", "segments", entry.SrcAgent}, // agents/ takes precedence over kind==segments
		{"segments/synth-seg-1", "", entry.SrcTools},
		{"chats/synth-seg", "segments", entry.SrcTools},
		{"", "segments", entry.SrcTools}, // empty ref with segments kind -> S4 (matches main unitCode)
		{"asks/synth-ask-1", "", entry.SrcAsk},
		{"todos/synth-todo-1", "", entry.SrcTodo},
		{"about/synth-about", "", entry.SrcAbout},
		{"memory/synth-mem", "", entry.SrcMemory},
		{"recordings/synth-rec", "", entry.SrcRecording},
		{"ledger/synth-ledger", "", entry.SrcLedger},
		{"chats/synth-chat-dm", "", entry.SrcChat},
		// Bare IDs are NOT auto-prefixed in the shared table (bare-ID prefixing belongs to SplitRef only).
		{"persona-synth-1", "", ""},
		{"synth-bare-chat", "", ""},
		// Unknown/empty inputs return "" (strict, no guess).
		{"", "", ""},
		{"   ", "", ""},
		{"external/synth-x", "", ""},
		{"synth-conn/123", "", ""},
		{"external/x", "dm", ""},
		{" chats/persona-1", "", ""},
		{"", " segments ", ""},
	}
	for _, tc := range cases {
		if got := SystemCodeStrict(tc.ref, tc.kind); got != tc.want {
			t.Errorf("SystemCodeStrict(%q,%q) = %q, want %q", tc.ref, tc.kind, got, tc.want)
		}
	}
}

func TestSplitRef(t *testing.T) {
	cases := []struct {
		in       string
		wantKind string
		wantID   string
		wantRef  string
	}{
		{"chats/eng-1", "chats", "eng-1", "chats/eng-1"},
		{"eng-1", "chats", "eng-1", "chats/eng-1"},
		{"persona-synth-1", "chats", "persona-synth-1", "chats/persona-synth-1"},
		{"agents/a1", "agents", "a1", "agents/a1"},
		{"external/x", "external", "x", "external/x"},
		{"", "", "", ""},
		{"   ", "", "", ""},
		{"chats/", "", "", ""},
		{"/bad", "", "", ""},
	}
	for _, tc := range cases {
		k, id, ref := SplitRef(tc.in)
		if k != tc.wantKind || id != tc.wantID || ref != tc.wantRef {
			t.Errorf("SplitRef(%q) = (%q,%q,%q), want (%q,%q,%q)", tc.in, k, id, ref, tc.wantKind, tc.wantID, tc.wantRef)
		}
	}
}

func TestIsScheduledMetaAndCheckS1Lines(t *testing.T) {
	if !IsScheduledMeta("chats/persona-1", "scheduled", "") {
		t.Error("kind=scheduled must be scheduled")
	}
	if !IsScheduledMeta("cron/job-1", "", "") {
		t.Error("ref cron/ must be scheduled")
	}
	if !IsScheduledMeta("chats/persona-1", "assistant", "Daily cron patrol") {
		t.Error("name matching cron must be scheduled")
	}
	if IsScheduledMeta("chats/persona-1", "assistant", "Synthetic DM") {
		t.Error("ordinary assistant chat must not be scheduled")
	}
	if got := CheckS1Lines(nil); got != S1LinesUnknown {
		t.Errorf("CheckS1Lines(nil) = %v, want S1LinesUnknown", got)
	}
	if got := CheckS1Lines([]string{relay.RelayedMark + "[cron] send the summary to the user"}); got != S1LinesAllCron {
		t.Errorf("all-cron lines = %v, want S1LinesAllCron", got)
	}
	if got := CheckS1Lines([]string{"[cron] send the summary to the user", "ordinary human question"}); got != S1LinesNotAllCron {
		t.Errorf("mixed lines = %v, want S1LinesNotAllCron", got)
	}
}

func TestSessionClassMeta(t *testing.T) {
	cases := []struct {
		name      string
		in        SessionClassInput
		wantCls   entry.SessionClass
		wantLines bool
	}{
		{"scheduled meta beats session_class tag", SessionClassInput{Ref: "chats/persona-x", Kind: "scheduled", Tags: []string{"session_class:direct_human"}}, entry.SessionScheduled, false},
		{"scheduled name beats S1 default", SessionClassInput{Ref: "chats/persona-x", Name: "scheduled job check", S1Lines: S1LinesNotAllCron}, entry.SessionScheduled, false},
		{"valid tag wins", SessionClassInput{Ref: "chats/x", Tags: []string{"session_class:dispatched_task"}}, entry.SessionDispatchedTask, false},
		{"uppercase tag normalized", SessionClassInput{Ref: "chats/x", Tags: []string{"session_class:DIRECT_HUMAN"}}, entry.SessionDirectHuman, false},
		{"invalid tag ignored then S1 checked lines", SessionClassInput{Ref: "chats/persona-x", Tags: []string{"session_class:bogus"}, S1Lines: S1LinesNotAllCron}, entry.SessionDirectHuman, false},
		{"S1 all cron lines -> scheduled", SessionClassInput{Ref: "chats/persona-x", S1Lines: S1LinesAllCron}, entry.SessionScheduled, false},
		{"S1 unchecked lines -> empty (no guess)", SessionClassInput{Ref: "chats/persona-x", S1Lines: S1LinesUnknown}, "", false},
		{"segments prefix is coding agent", SessionClassInput{Ref: "segments/x"}, entry.SessionCodingAgent, false},
		{"segments kind is coding agent", SessionClassInput{Ref: "chats/x", Kind: "segments"}, entry.SessionCodingAgent, false},
		{"by_persona on plain chat stays empty (matches preclean)", SessionClassInput{Ref: "chats/synth-dm", Kind: "dm", Tags: []string{"by_persona"}}, "", false},
		{"by_persona on agent is dispatched", SessionClassInput{Ref: "agents/x", Tags: []string{"by_persona"}}, entry.SessionDispatchedTask, false},
		{"SeenByPersona on agent is dispatched", SessionClassInput{Ref: "agents/x", SeenByPersona: true}, entry.SessionDispatchedTask, false},
		{"SeenClass on agent is honored", SessionClassInput{Ref: "agents/x", SeenClass: entry.SessionMetaDev}, entry.SessionMetaDev, false},
		{"untagged agent needs agent lines", SessionClassInput{Ref: "agents/synth-a", Kind: "agent"}, "", true},
		{"plain chat without tags is empty", SessionClassInput{Ref: "chats/synth-dm", Kind: "dm"}, "", false},
		{"empty ref is empty", SessionClassInput{}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotCls, gotLines := SessionClassMeta(tc.in)
			if gotCls != tc.wantCls || gotLines != tc.wantLines {
				t.Fatalf("SessionClassMeta = (%q,%v), want (%q,%v)", gotCls, gotLines, tc.wantCls, tc.wantLines)
			}
		})
	}
}

func TestDeriveOmitsEmptyAndHonorsProvidedClass(t *testing.T) {
	if p := Derive(Input{}); p != nil {
		t.Fatalf("all-empty input must yield nil block, got %+v", p)
	}
	if p := Derive(Input{Ref: "external/x"}); p != nil {
		t.Fatalf("unknown ref must yield nil, got %+v", p)
	}
	// Empty ref with Kind=="segments" is identifiable -> S4 + coding_agent.
	if p := Derive(Input{Ref: "", Kind: "segments"}); p == nil || p.System != entry.SrcTools || p.SessionClass != string(entry.SessionCodingAgent) {
		t.Fatalf("segments kind with empty ref = %+v, want S4 / coding_agent", p)
	}
	p := Derive(Input{
		Ref:       "chats/persona-x",
		Space:     "  synth-space  ",
		Workspace: " synth-ws ",
		Tags:      []string{"workspace:synth-ws", "session_class:direct_human"},
	})
	if p == nil || p.System != entry.SrcAssistant || p.Space != "synth-space" ||
		p.Workspace != "synth-ws" || p.SessionClass != string(entry.SessionDirectHuman) {
		t.Fatalf("derived block wrong: %+v", p)
	}
	// When caller already supplied a classification (even ""), Derive MUST NOT re-derive.
	pEmpty := Derive(Input{
		Ref:                  "chats/persona-x",
		Tags:                 []string{"session_class:direct_human"},
		S1Lines:              S1LinesNotAllCron,
		SessionClass:         "",
		SessionClassProvided: true,
	})
	if pEmpty == nil || pEmpty.System != entry.SrcAssistant || pEmpty.SessionClass != "" {
		t.Fatalf("Derive re-derived SessionClass despite SessionClassProvided=true: %+v", pEmpty)
	}
	pProvided := Derive(Input{
		Ref:                  "chats/x",
		SessionClass:         "CODING_AGENT",
		SessionClassProvided: true,
	})
	if pProvided == nil || pProvided.SessionClass != string(entry.SessionCodingAgent) {
		t.Fatalf("provided session class not normalized/kept: %+v", pProvided)
	}
}
