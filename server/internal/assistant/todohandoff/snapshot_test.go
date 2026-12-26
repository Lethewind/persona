package todohandoff

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func baseHandoffData() prompts.TodoContextHandoff {
	return prompts.TodoContextHandoff{
		HandoffID:      "handoff_1234",
		OperationID:    "op_abcd",
		TodoID:         "todo_1",
		TodoTitle:      "Fix handoff prompt preservation",
		Strategy:       "fresh_full_summary",
		Generator:      "deterministic_v1",
		SourceMachine:  "box",
		SourceSession:  "sess_old",
		SourceLauncher: "claude",
		SourceAgent:    "claude",
		TargetMachine:  "box2",
		TargetLauncher: "codex",
		TargetAgent:    "codex",
		BriefRevision:  "brief_1@2026-12-05T00:00:00Z",
		Goal:           "Preserve full initial task prompt across continuations",
		Criteria:       []string{"go test -race passes"},
		SourceRanges:   []prompts.TodoContextSourceRange{{MachineID: "box", SessionID: "sess_old", Agent: "claude", FromSeq: 1, ToSeq: 10, ItemCount: 10}},
	}
}

func TestLegacySnapshotRetainsCharacterCapAndOriginalRange(t *testing.T) {
	data := baseHandoffData()
	data.InitialPrompt = strings.Repeat("Task requirement.\n", 3000)
	got := RenderSnapshot(data, "", "", false, LegacySnapshotOptions())
	if n := utf8.RuneCountInString(got.Text()); n > legacySummaryRunes || !strings.Contains(got.Text(), handoffEndMarker) {
		t.Fatalf("invalid stable handoff length %d", n)
	}
	if got.Budget().LimitTokens != 0 || len(got.SourceRanges()) != 1 || got.SourceRanges()[0] != data.SourceRanges[0] {
		t.Fatalf("stable handoff changed source references or added a token budget: %+v", got)
	}
}

func TestRenderSnapshotPreservesShortMediumAndLongInitialPrompt(t *testing.T) {
	tailConstraint := "HARD_CONSTRAINT_END: never modify public wire types and run go test -race."
	cases := []struct {
		name      string
		padRunes  int
		fillChunk string
	}{
		{name: "short_prompt", padRunes: 120, fillChunk: "a"},
		{name: "medium_3300_ascii_prompt", padRunes: 3300, fillChunk: "requirement line with constraint details.\n"},
		{name: "medium_3300_multibyte_cjk_emoji", padRunes: 3300, fillChunk: "约束条件：保留完整首条任务说明🚀"},
		{name: "near_cap_7500_runes", padRunes: 7500, fillChunk: "step-check "},
		{name: "long_18000_rune_request", padRunes: 18000, fillChunk: "Detailed requirement with references.\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prompt := buildPromptOfRunes(tc.padRunes, tc.fillChunk, tailConstraint)
			data := baseHandoffData()
			turns := []prompts.TodoContextTurn{
				{Speaker: "user", Text: prompt},
				{Speaker: "assistant", Text: "Started analyzing the codebase."},
			}

			initial, sourceHint, remaining, preserveOpening := ResolveInitialPrompt(prompt, data.TodoID, data.SourceMachine, data.SourceSession, turns, false)
			if initial != prompt {
				t.Fatalf("resolved initial prompt mismatch: got %d runes, want %d", utf8.RuneCountInString(initial), utf8.RuneCountInString(prompt))
			}
			if preserveOpening {
				t.Fatalf("duplicate opening turn should not set preserveOpening")
			}
			if len(remaining) != 1 || remaining[0].Speaker != "assistant" {
				t.Fatalf("expected duplicate opening turn deduplicated from recent turns, got %+v", remaining)
			}

			data.InitialPrompt = initial
			data.RecentTurns = remaining
			snapshot := RenderSnapshot(data, sourceHint, TranscriptSourceHint(data.SourceMachine, data.SourceSession), preserveOpening, SnapshotOptions{})
			got, gaps := snapshot.Text(), snapshot.Gaps()
			if !utf8.ValidString(got) {
				t.Fatal("rendered summary contains invalid UTF-8")
			}
			if snapshot.Budget().KeptTokens+snapshot.Budget().ReservedTokens > snapshot.Budget().LimitTokens {
				t.Fatalf("summary exceeded token budget: %+v", snapshot.Budget())
			}
			if len(gaps) != 0 {
				t.Fatalf("expected no truncation gaps for %d-rune initial prompt, got %+v", utf8.RuneCountInString(prompt), gaps)
			}
			if !strings.Contains(got, "Initial task prompt:\n"+prompt) {
				t.Fatalf("summary did not preserve full initial prompt verbatim")
			}
			if !strings.Contains(got, tailConstraint) {
				t.Fatalf("summary lost trailing hard constraint %q", tailConstraint)
			}
			if strings.Contains(got, "[truncated:") {
				t.Fatalf("unexpected truncation marker in non-truncated handoff")
			}
		})
	}
}

func TestSnapshotDropsOnlyCoveredPrompts(t *testing.T) {
	const context = "<persona-context kind=\"context\">Keep the logs.</persona-context>\n"
	request := strings.Repeat("Check every record. ", 50) + "Wait for approval."
	for _, tc := range []struct {
		name, request, initial string
		duplicate              bool
	}{
		{"whitespace", request, "  " + strings.ReplaceAll(request, ". ", ".  \r\n\t"), true},
		{"retained context", context + request, request, true},
		{"sentence ending", "核对记录", "核对记录。", true},
		{"extra context", request, context + request, false},
		{"additional instruction", request, request + "\nKeep the logs.", false},
		{"changed request", request + " Do not proceed.", request, false},
		{"negation", "Ship after review.", "Do not ship after review.", false},
		{"number", "Check 10 records.", "Check 100 records.", false},
		{"literal", "Print \"a  b\"", "Print \"a b\"", false},
		{"indentation", "if ready:\n    run()", "if ready:\nrun()", false},
		{"clipped request", request + request, request + request + "\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := baseHandoffData()
			data.Request, data.InitialPrompt = tc.request, tc.initial
			for _, options := range []SnapshotOptions{LegacySnapshotOptions(), {}} {
				got := RenderSnapshot(data, "", "", false, options).Text()
				owner, _ := ClipTurn(tc.request, 2000)
				if !strings.Contains(got, "Owner request: "+prompts.ContextBody(owner)) {
					t.Fatal("owner request changed")
				}
				if !tc.duplicate {
					if !strings.Contains(got, "Initial task prompt:\n"+prompts.ContextBody(tc.initial)) {
						t.Fatal("lost distinct initial prompt or the full version of a clipped request")
					}
					continue
				}
				both := data
				both.InitialPrompt += "!"
				size := len(RenderSnapshot(both, "", "", false, options).Text())
				if strings.Contains(got, "Initial task prompt:") || size-len(got) < len(tc.initial) {
					t.Fatalf("duplicate retained: %d bytes vs %d with both prompts", len(got), size)
				}
			}
		})
	}
}

func TestResolveInitialPromptNormalizesOnlyDuplicateOpening(t *testing.T) {
	const notes = "Check every record."
	for _, extra := range []string{"", " Keep the logs."} {
		turn := prompts.TodoContextTurn{Speaker: "user", Text: "/boost Check\n every  record." + extra}
		initial, _, remaining, preserve := ResolveInitialPrompt(notes, "", "", "", []prompts.TodoContextTurn{turn}, false)
		var want []prompts.TodoContextTurn
		if extra != "" {
			want = []prompts.TodoContextTurn{turn}
		}
		if initial != notes || preserve != (extra != "") || !slices.Equal(remaining, want) {
			t.Fatalf("opening %q: initial=%q preserve=%v turns=%v", turn.Text, initial, preserve, remaining)
		}
	}
}

func TestRenderSnapshotOverCapInitialPromptIsExplicitlyMarkedAndUTF8Safe(t *testing.T) {
	// Mixed multi-byte CJK, four-byte emoji and ASCII beyond the initial prompt cap.
	unit := "中文硬约束🔒check-"
	raw := strings.Repeat(unit, 3000)
	// Inject an invalid UTF-8 byte to confirm output is always valid UTF-8.
	raw = raw[:60] + string([]byte{0xff, 0xfe}) + raw[60:]

	data := baseHandoffData()
	data.InitialPrompt = raw
	data.RecentTurns = []prompts.TodoContextTurn{
		{Speaker: "assistant", Text: "Ran initial verification."},
	}

	snapshot := RenderSnapshot(data, "to-do todo_1 notes", "predecessor transcript box/sess_old", false, SnapshotOptions{})

	got, gaps := snapshot.Text(), snapshot.Gaps()
	if !utf8.ValidString(got) {
		t.Fatal("rendered summary contains invalid UTF-8")
	}
	if snapshot.Budget().KeptTokens+snapshot.Budget().ReservedTokens > snapshot.Budget().LimitTokens {
		t.Fatalf("summary exceeded token budget: %+v", snapshot.Budget())
	}
	if !strings.Contains(got, "[truncated: showing first ") || !strings.Contains(got, "to-do todo_1 notes") || !strings.Contains(got, "report_to_supervisor") {
		t.Fatalf("over-cap initial prompt missing explicit truncation marker or recovery hint:\n%s", got)
	}
	if !strings.Contains(got, "== Missing or truncated sources ==") || !strings.Contains(got, "initial_prompt:") {
		t.Fatalf("over-cap initial prompt missing gap in Missing or truncated sources section:\n%s", got)
	}
	if len(gaps) != 1 || gaps[0].Source != "initial_prompt" || !strings.Contains(gaps[0].Reason, "to-do todo_1 notes") {
		t.Fatalf("expected single initial_prompt gap, got %+v", gaps)
	}
}

func TestResolveInitialPromptMultiTurnAndTruncatedTranscriptRetention(t *testing.T) {
	tailConstraint := "TAIL_RULE: must keep backward compatibility with older nodes."
	longNotes := buildPromptOfRunes(3500, "Detailed specification requirement line.\n", tailConstraint)

	// Build 15 turns (exceeding level 0 turnCount=8) AND mark transcriptTruncated=true.
	turns := make([]prompts.TodoContextTurn, 0, 15)
	for i := 1; i <= 15; i++ {
		speaker := "assistant"
		if i%2 == 1 {
			speaker = "user"
		}
		turns = append(turns, prompts.TodoContextTurn{
			Speaker: speaker,
			Text:    fmt.Sprintf("Turn %d progress update.", i),
		})
	}

	initial, sourceHint, remaining, preserveOpening := ResolveInitialPrompt(longNotes, "todo_9", "box", "sess_long", turns, true)
	if initial != longNotes || preserveOpening || len(remaining) != 15 {
		t.Fatalf("unexpected resolution for truncated multi-turn transcript: initialLen=%d preserve=%v remaining=%d",
			utf8.RuneCountInString(initial), preserveOpening, len(remaining))
	}

	data := baseHandoffData()
	data.TodoID = "todo_9"
	data.InitialPrompt = initial
	data.RecentTurns = remaining
	snapshot := RenderSnapshot(data, sourceHint, TranscriptSourceHint("box", "sess_long"), preserveOpening, SnapshotOptions{})
	got, gaps := snapshot.Text(), snapshot.Gaps()
	if len(gaps) != 0 {
		t.Fatalf("expected no gaps, got %+v", gaps)
	}
	if !strings.Contains(got, tailConstraint) {
		t.Fatalf("initial prompt tail lost across 15 turns and truncated transcript")
	}
	if !strings.Contains(got, "Turn 15 progress update.") || strings.Contains(got, "Turn 1 progress update.") {
		t.Fatalf("recent turns should keep the latest window while initial prompt stays intact:\n%s", got)
	}
}

func TestResolveInitialPromptFallbackAndDistinctOpeningTurn(t *testing.T) {
	t.Run("empty_todo_notes_falls_back_to_first_user_turn", func(t *testing.T) {
		tail := "MUST_KEEP_FALLBACK_TAIL"
		firstPrompt := buildPromptOfRunes(3400, "Specification block.\n", tail)
		turns := make([]prompts.TodoContextTurn, 0, 12)
		turns = append(turns, prompts.TodoContextTurn{Speaker: "user", Text: firstPrompt})
		for i := 2; i <= 12; i++ {
			turns = append(turns, prompts.TodoContextTurn{Speaker: "assistant", Text: fmt.Sprintf("Step %d done.", i)})
		}

		initial, sourceHint, remaining, preserveOpening := ResolveInitialPrompt("", "todo_2", "box", "sess_2", turns, false)
		if initial != firstPrompt || preserveOpening || len(remaining) != 11 {
			t.Fatalf("fallback resolution mismatch: len=%d preserve=%v remaining=%d", utf8.RuneCountInString(initial), preserveOpening, len(remaining))
		}
		if !strings.Contains(sourceHint, "box/sess_2") {
			t.Fatalf("expected transcript source hint, got %q", sourceHint)
		}

		data := baseHandoffData()
		data.InitialPrompt = initial
		data.RecentTurns = remaining
		snapshot := RenderSnapshot(data, sourceHint, "", false, SnapshotOptions{})
		got, gaps := snapshot.Text(), snapshot.Gaps()
		if len(gaps) != 0 || !strings.Contains(got, tail) || !strings.Contains(got, "Step 12 done.") {
			t.Fatalf("fallback initial prompt not preserved across 12 turns: gaps=%+v", gaps)
		}
	})

	t.Run("distinct_todo_notes_and_long_opening_turn_both_preserved", func(t *testing.T) {
		stubNotes := "Short to-do summary."
		openingTail := "OPENING_TURN_HARD_CONSTRAINT"
		longOpening := buildPromptOfRunes(3300, "Detailed predecessor instruction.\n", openingTail)
		turns := make([]prompts.TodoContextTurn, 0, 11)
		turns = append(turns, prompts.TodoContextTurn{Speaker: "user", Text: longOpening})
		for i := 2; i <= 11; i++ {
			turns = append(turns, prompts.TodoContextTurn{Speaker: "assistant", Text: fmt.Sprintf("Update %d.", i)})
		}

		initial, sourceHint, remaining, preserveOpening := ResolveInitialPrompt(stubNotes, "todo_3", "box", "sess_3", turns, false)
		if initial != stubNotes || !preserveOpening || len(remaining) != 11 {
			t.Fatalf("distinct opening turn resolution mismatch: initial=%q preserve=%v remaining=%d", initial, preserveOpening, len(remaining))
		}

		data := baseHandoffData()
		data.InitialPrompt = initial
		data.RecentTurns = remaining
		snapshot := RenderSnapshot(data, sourceHint, TranscriptSourceHint("box", "sess_3"), preserveOpening, SnapshotOptions{})
		got, gaps := snapshot.Text(), snapshot.Gaps()
		if len(gaps) != 0 {
			t.Fatalf("expected no gaps, got %+v", gaps)
		}
		if !strings.Contains(got, stubNotes) || !strings.Contains(got, openingTail) || !strings.Contains(got, "Update 11.") {
			t.Fatalf("expected both todo notes and distinct 3300-rune opening turn preserved:\n%s", got)
		}
	})

	t.Run("out_of_bounds_after_the_prompt_deduplicates", func(t *testing.T) {
		notes := "Fix the race condition in auth refresh."
		opening := notes + "\n\n" + prompts.RenderTaskOutOfBounds([]string{"Do not change the wire schema."})
		turns := []prompts.TodoContextTurn{{Speaker: "user", Text: opening}}
		initial, _, remaining, preserveOpening := ResolveInitialPrompt(notes, "todo_4", "box", "sess_4", turns, false)
		if initial != notes || preserveOpening || len(remaining) != 0 {
			t.Fatalf("the dispatched prompt was repeated: initial=%q preserve=%v remaining=%+v", initial, preserveOpening, remaining)
		}
	})

	t.Run("runtime_trailer_and_agy_mode_prefix_deduplicate_without_dropping_user_text", func(t *testing.T) {
		notes := "Fix the race condition in auth refresh."
		withTrailer := "/boost " + notes + "\n\n" + prompts.RenderWorkspaceRepositories("[]", "English")
		turns := []prompts.TodoContextTurn{
			{Speaker: "user", Text: withTrailer},
			{Speaker: "assistant", Text: "Checking auth.go."},
		}
		initial, _, remaining, preserveOpening := ResolveInitialPrompt(notes, "todo_4", "box", "sess_4", turns, false)
		if initial != notes || preserveOpening || len(remaining) != 1 {
			t.Fatalf("expected runtime-trailer turn deduplicated, got initial=%q preserve=%v remaining=%+v", initial, preserveOpening, remaining)
		}

		// Extra user instructions after notes must NOT be silently dropped.
		withExtraUserText := notes + "\n\nAlso verify Windows path handling."
		turns2 := []prompts.TodoContextTurn{{Speaker: "user", Text: withExtraUserText}}
		_, _, remaining2, preserveOpening2 := ResolveInitialPrompt(notes, "todo_4", "box", "sess_4", turns2, false)
		if !preserveOpening2 || len(remaining2) != 1 {
			t.Fatalf("extra user suffix was dropped instead of preserved: preserve=%v remaining=%+v", preserveOpening2, remaining2)
		}
	})
}

func TestExtractTranscriptStripsNestedPriorHandoffBlocks(t *testing.T) {
	priorSummary := handoffStartMarker + "\nYou are continuing existing to-do todo_1...\n" + handoffEndMarker
	items := []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, Text: priorSummary + "\n\nContinue fixing the remaining test."},
		{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Fixed TestAuthRefresh."},
	}
	_, _, _, turns := ExtractTranscript(items)
	if len(turns) != 2 {
		t.Fatalf("expected 2 turns, got %+v", turns)
	}
	if turns[0].Text != "Continue fixing the remaining test." {
		t.Fatalf("prior handoff block not stripped: %q", turns[0].Text)
	}
}

func TestRenderSnapshotOrdinaryLongTurnAndExtremeOverflow(t *testing.T) {
	t.Run("ordinary_long_turn_marks_truncation_explicitly", func(t *testing.T) {
		data := baseHandoffData()
		data.RecentTurns = []prompts.TodoContextTurn{
			{Speaker: "assistant", Text: strings.Repeat("日志分析内容", 500)}, // 3,000 runes > 2,600
		}
		snapshot := RenderSnapshot(data, "", "", false, SnapshotOptions{})
		got, gaps := snapshot.Text(), snapshot.Gaps()
		if len(gaps) != 0 {
			t.Fatalf("ordinary turn clip should not add initial_prompt gap, got %+v", gaps)
		}
		if !utf8.ValidString(got) || !strings.Contains(got, "[truncated:") {
			t.Fatalf("ordinary long turn should be explicitly marked truncated and UTF-8 valid:\n%s", got)
		}
	})

	t.Run("identical_owner_request_and_initial_prompt_not_duplicated", func(t *testing.T) {
		same := "Fix the refresh race and add regression tests."
		data := baseHandoffData()
		data.Request = same
		data.InitialPrompt = same
		snapshot := RenderSnapshot(data, "", "", false, SnapshotOptions{})
		got := snapshot.Text()
		if strings.Count(got, same) != 1 {
			t.Fatalf("identical request and initial prompt duplicated (%d times):\n%s", strings.Count(got, same), got)
		}
	})

	t.Run("extreme_overflow_stays_under_cap_with_explicit_marker_and_gap", func(t *testing.T) {
		data := baseHandoffData()
		data.InitialPrompt = strings.Repeat("核心约束🌟", 4000)
		for i := range 240 {
			data.Criteria = append(data.Criteria, fmt.Sprintf("Criterion %d: %s", i, strings.Repeat("verify-detail-", 25)))
		}
		snapshot := RenderSnapshot(data, "to-do todo_1 notes", "", false, SnapshotOptions{})
		got, gaps := snapshot.Text(), snapshot.Gaps()
		if !utf8.ValidString(got) {
			t.Fatal("extreme overflow output contains invalid UTF-8")
		}
		if snapshot.Budget().KeptTokens+snapshot.Budget().ReservedTokens > snapshot.Budget().LimitTokens {
			t.Fatalf("extreme overflow exceeded token budget: %+v", snapshot.Budget())
		}
		if !strings.Contains(got, "[truncated: handoff summary exceeded ") || !strings.HasSuffix(got, handoffEndMarker) {
			t.Fatalf("extreme overflow missing explicit marker or end sentinel:\n%s", got[max(0, len(got)-400):])
		}
		foundSummaryGap := false
		for _, g := range gaps {
			if g.Source == "summary" {
				foundSummaryGap = true
			}
		}
		if !foundSummaryGap {
			t.Fatalf("expected summary truncation gap, got %+v", gaps)
		}
	})
}

func TestClipWithNoticeExactUTF8Boundaries(t *testing.T) {
	// Mix 1-byte ASCII, 3-byte CJK, and 4-byte emoji right around the cut boundary.
	text := strings.Repeat("A中🚀", 100) // 300 runes
	for _, capRunes := range []int{10, 40, 180, 299, 300, 301} {
		got, kept, total, cut := ClipWithNotice(text, capRunes, "to-do todo_utf8 notes")
		if !utf8.ValidString(got) {
			t.Fatalf("cap=%d produced invalid UTF-8", capRunes)
		}
		if total != 300 {
			t.Fatalf("cap=%d total=%d, want 300", capRunes, total)
		}
		if utf8.RuneCountInString(got) > capRunes {
			t.Fatalf("cap=%d got %d runes (> cap)", capRunes, utf8.RuneCountInString(got))
		}
		if capRunes >= 300 {
			if cut || kept != 300 || got != text {
				t.Fatalf("cap=%d unexpectedly truncated: cut=%v kept=%d", capRunes, cut, kept)
			}
		} else {
			wantMarker := "[truncated:"
			if capRunes < len(wantMarker) {
				wantMarker = "[truncated"[:capRunes]
			}
			if !cut || !strings.Contains(got, wantMarker) {
				t.Fatalf("cap=%d missing explicit truncation marker %q: cut=%v got=%q", capRunes, wantMarker, cut, got)
			}
		}
	}
}

// A predecessor's tool output can carry NUL bytes (/proc/*/environ, printf 'a\0b'): U+0000 is valid UTF-8, but the
// summary's PostgreSQL TEXT column refuses it with SQLSTATE 22021 (#34869).
func TestCleanTextStripsNULKeepingUTF8AndLines(t *testing.T) {
	got := CleanText("\x00PATH=/usr/bin\x00HOME=/root\x00\n第二行 🚀\x00  \n\tindented\x00 tail\x00")
	want := "PATH=/usr/binHOME=/root\n第二行 🚀\n\tindented tail"
	if got != want {
		t.Fatalf("CleanText = %q, want %q", got, want)
	}
	if got := CleanText("plain line\n  kept indent"); got != "plain line\n  kept indent" {
		t.Fatalf("CleanText changed NUL-free text: %q", got)
	}
}

func buildPromptOfRunes(targetRunes int, chunk, suffix string) string {
	suffixRunes := utf8.RuneCountInString(suffix)
	if targetRunes <= suffixRunes {
		return suffix
	}
	var b strings.Builder
	chunkRunes := utf8.RuneCountInString(chunk)
	need := targetRunes - suffixRunes
	for need >= chunkRunes {
		b.WriteString(chunk)
		need -= chunkRunes
	}
	if need > 0 {
		b.WriteString(strings.Repeat("x", need))
	}
	b.WriteString(suffix)
	return b.String()
}

func TestExtractTranscriptAttributesMessageSourceToPersona(t *testing.T) {
	persistedSupervision := prompts.MessageSourceText(
		"Please re-run the test suite.",
		&proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: "conv-sup"},
	)
	persistedRelay := prompts.MessageSourceText(
		"Relayed note from another thread.",
		&proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "conv-peer", Title: "Peer"},
	)

	items := []proto.Item{
		{Role: "user", Kind: proto.KindText, ClientMsgID: "msg-owner-1", Text: "Fix the failing build"},
		{
			Role: "user", Kind: proto.KindText, Text: "Structured supervision check.",
			Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: "conv-sup"},
		},
		{Role: "user", Kind: proto.KindText, Text: persistedSupervision},
		{Role: "user", Kind: proto.KindText, Text: persistedRelay},
		{Role: "user", Kind: proto.KindText, Text: prompts.ProtectUserMessage(persistedSupervision)},
		{Role: "user", Kind: proto.KindText, From: "reviewer", Text: "Peer review comment"},
		{Role: "assistant", Kind: proto.KindText, Text: "Nothing to report.", CodexHeartbeatQuiet: true}, // said nothing: no turn
	}

	_, _, _, turns := ExtractTranscript(items)
	wantSpeakers := []string{"user", "persona", "persona", "persona", "user", "agent:reviewer"}
	if len(turns) != len(wantSpeakers) {
		t.Fatalf("got %d turns, want %d: %+v", len(turns), len(wantSpeakers), turns)
	}
	for i, want := range wantSpeakers {
		if turns[i].Speaker != want {
			t.Errorf("turn %d speaker = %q, want %q (text=%q)", i, turns[i].Speaker, want, turns[i].Text)
		}
	}
}

func TestCompactHandoffBudgetAndSourceRanges(t *testing.T) {
	data := baseHandoffData()
	data.InitialPrompt = "Keep the original constraint."
	output := "ancient command output\n" + strings.Repeat("filler test output\n", 140) + "recent failure tail"
	code := 3
	items := []proto.Item{
		{Seq: 70, Role: "assistant", Kind: proto.KindToolUse, ToolName: "shell", ToolUseID: "verify", ToolInput: []byte(`{"command":"verify"}`)},
		{Seq: 71, Role: "user", Kind: proto.KindToolResult, ToolUseID: "verify", Text: output, Outcome: &proto.ToolOutcome{ExitCode: &code}},
		{Seq: 72, Role: "assistant", Kind: proto.KindThinking, Text: "private reasoning sentinel"},
		{Seq: 73, Role: "assistant", Kind: proto.KindText, Text: "Interrupted after isolating the failure.\n<thinking>extra private reasoning</thinking>\n" + strings.Repeat("QmFzZTY0", 90)},
		{Seq: 74, Role: "user", Kind: proto.KindToolResult, ToolUseID: "earlier-command", Text: "clipped head only", FullSize: 9000,
			Outcome: &proto.ToolOutcome{ExitCode: &code, Tail: "typed final output"}},
	}
	data.SourceRanges = []prompts.TodoContextSourceRange{{MachineID: "box", SessionID: "sess_old", FromSeq: 40, ToSeq: 74, Truncated: true, History: "gen-1"}}
	data.Files, data.Commands, data.Failed, data.RecentTurns, data.CommandResults = ExtractTranscriptWithResults(items)
	input := SnapshotOptions{newPrompt: strings.Repeat("new instructions\n", 100), targetContext: "scope"}
	for seq := 40; seq < 70; seq += 2 {
		input.transcriptSeqs = append(input.transcriptSeqs, seq)
	}
	input.transcriptSeqs = append(input.transcriptSeqs, 70, 71, 72, 73, 74)
	got := RenderSnapshot(data, "", "", false, input)
	for _, want := range []string{"Keep the original constraint", "verify (exit 3)", "recent failure tail", "Interrupted after isolating", "seq 1..39", "typed final output"} {
		if !strings.Contains(got.Text(), want) {
			t.Errorf("summary lacks %q", want)
		}
	}
	for _, forbidden := range []string{"ancient command output", "private reasoning", "QmFzZTY0", "clipped head only"} {
		if strings.Contains(got.Text(), forbidden) {
			t.Errorf("summary retained %q", forbidden)
		}
	}
	if got.Budget().LimitTokens != DefaultBudgetTokens || got.Budget().ReservedTokens <= handoffContextReserve || got.Budget().KeptTokens+got.Budget().ReservedTokens > got.Budget().LimitTokens {
		t.Fatalf("budget mismatch: %+v", got.Budget())
	}
	if got.SourceRanges()[1].History != "gen-1" || !got.SourceRanges()[1].Omitted || got.SourceRanges()[1].ItemCount != 0 {
		t.Fatalf("prior page reference lost its generation or unknown count: %+v", got.SourceRanges()[1])
	}
	for _, tt := range []struct{ window, want int }{{450, 450}, {8000, 8000}, {32000, 16000}} {
		input.targetTokenCap = tt.window
		adjusted := RenderSnapshot(data, "", "", false, input)
		if adjusted.Budget().LimitTokens != tt.want ||
			adjusted.Budget().KeptTokens+adjusted.Budget().ReservedTokens > adjusted.Budget().LimitTokens {
			t.Fatalf("target window %d: %+v, want limit %d", tt.window, adjusted.Budget(), tt.want)
		}
	}
}

func TestCompactHandoffBoundsDisjointOmittedRanges(t *testing.T) {
	data := baseHandoffData()
	var input SnapshotOptions
	for i := 1; i <= 60; i += 2 {
		input.transcriptSeqs = append(input.transcriptSeqs, i)
	}
	data.SourceRanges[0].ToSeq = 60
	got := RenderSnapshot(data, "", "", false, input)
	if len(got.SourceRanges()) != maxSourceRanges || got.Budget().OmittedItems != 30 {
		t.Fatalf("omitted ranges or count ignored the bound: %+v", got)
	}
	for _, span := range got.SourceRanges()[1:] {
		if !span.Omitted || span.FromSeq != span.ToSeq || span.FromSeq%2 != 1 {
			t.Fatalf("range crossed unseen source sequences: %+v", span)
		}
	}
}
