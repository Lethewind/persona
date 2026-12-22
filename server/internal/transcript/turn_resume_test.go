package transcript

import (
	"crypto/sha256"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func resumeOwnerItems() []proto.Item {
	return []proto.Item{{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText,
		Text: "search the knowledge base", ClientMsgID: "owner-1"}}
}

func resumeToolBatch(items []proto.Item, names ...string) []proto.Item {
	for i, name := range names {
		id := "tool-" + name
		items = append(items,
			proto.Item{ID: "a" + id + "#0", Seq: 11 + 2*i, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: name},
			proto.Item{ID: "u" + id + "#0", Seq: 12 + 2*i, Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: "result"},
		)
	}
	return items
}

func TestAssessTurnResumePureModelRequest(t *testing.T) {
	items := resumeOwnerItems()
	boundary, reason := AssessTurnResume(items, false, "owner-1")
	if reason != TurnResumeEligible || boundary.ToolCalls() != 0 || boundary.LastSeq() != 10 {
		t.Fatalf("pure model interruption: reason=%q boundary=%+v", reason, boundary)
	}
}

func TestAssessTurnResumeCompleteBatchAnyTool(t *testing.T) {
	// A recorded tool_result proves completion. The tool name is no longer an
	// eligibility gate: --resume keeps the result and never executes the call again.
	for _, name := range []string{"mcp__persona__kb_search", "Read", "Bash", "Write", "mcp__other__kb_update"} {
		t.Run(name, func(t *testing.T) {
			items := resumeToolBatch(resumeOwnerItems(), name)
			boundary, reason := AssessTurnResume(items, false, "owner-1")
			if reason != TurnResumeEligible || boundary.ToolCalls() != 1 || len(boundary.DanglingCalls()) != 0 {
				t.Fatalf("complete batch %s: reason=%q boundary=%+v", name, reason, boundary)
			}
		})
	}
}

func TestAssessTurnResumeDanglingToolIsResumableWithNote(t *testing.T) {
	items := resumeToolBatch(resumeOwnerItems(), "Bash")
	items = items[:len(items)-1]
	boundary, reason := AssessTurnResume(items, false, "owner-1")
	if reason != TurnResumeEligible {
		t.Fatalf("dangling tool should be resumable with a caution note, got reason=%q", reason)
	}
	calls := boundary.DanglingCalls()
	if len(calls) != 1 || calls[0].Name() != "Bash" {
		t.Fatalf("dangling calls=%+v", calls)
	}
}

func TestAssessTurnResumeNewOwnerInputAndStop(t *testing.T) {
	newer := resumeToolBatch(resumeOwnerItems(), "kb_search")
	newer = append(newer, proto.Item{ID: "u2#0", Seq: 20, Role: "user", Kind: proto.KindText, Text: "never mind", ClientMsgID: "owner-2"})
	if _, reason := AssessTurnResume(newer, false, "owner-1"); reason != TurnResumeNewInput {
		t.Fatalf("new owner input reason = %q", reason)
	}
	stopped := append(resumeOwnerItems(), proto.Item{ID: "n#0", Seq: 11, Kind: proto.KindNotice, Text: InterruptedNotice})
	if _, reason := AssessTurnResume(stopped, false, "owner-1"); reason != TurnResumeStopped {
		t.Fatalf("stop reason = %q", reason)
	}
	apiInterrupted := resumeToolBatch(resumeOwnerItems(), "mcp__persona__kb_search")
	apiInterrupted = append(apiInterrupted, proto.Item{ID: "api#0", Seq: 20, Kind: proto.KindNotice,
		Text: "API error: intentional interrupted model request (retrying)"})
	if _, reason := AssessTurnResume(apiInterrupted, false, "owner-1"); reason != TurnResumeEligible {
		t.Fatalf("API interruption reason = %q, want eligible", reason)
	}
}

// Persona-generated lines inserted after the kill (supervisor reports, context
// snapshots, system notices) must not preempt the owner's interrupted turn.
func TestAssessTurnResumeIgnoresInsertedPersonaRounds(t *testing.T) {
	items := resumeToolBatch(resumeOwnerItems(), "Bash")
	items = append(items,
		proto.Item{ID: "sup#0", Seq: 13, Role: "user", Kind: proto.KindText,
			Text: "🔔 任务「x」完成了：report", Injected: &proto.Injected{Kind: proto.InjectedTaskNotice, State: "done"}},
		proto.Item{ID: "sup-a#0", Seq: 14, Role: "assistant", Kind: proto.KindText, Text: "supervisor handled it"},
		proto.Item{ID: "ctx#0", Seq: 15, Role: "user", Kind: proto.KindText, Text: "<persona-context>\n快照</persona-context>"},
	)
	boundary, reason := AssessTurnResume(items, false, "owner-1")
	if reason != TurnResumeEligible {
		t.Fatalf("inserted persona rounds blocked resume: reason=%q", reason)
	}
	if boundary.LastSeq() != 12 || boundary.LastItemID() != "utool-Bash#0" {
		t.Fatalf("checkpoint moved into inserted round: %+v", boundary)
	}
	if boundary.HasFinalAnswer() {
		t.Fatal("supervisor's answer must not close the owner turn")
	}
}

func TestAssessTurnResumeAlreadyAnswered(t *testing.T) {
	items := append(resumeOwnerItems(), proto.Item{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Here is the answer."})
	if _, reason := AssessTurnResume(items, false, "owner-1"); reason != TurnResumeAlreadyAnswered {
		t.Fatalf("answered reason = %q", reason)
	}
}

func TestAssessTurnResumeOwnerTextHashAfterRestart(t *testing.T) {
	items := resumeOwnerItems()
	items[0].ClientMsgID = ""
	digest := sha256.Sum256([]byte(items[0].Text))
	if _, reason := AssessTurnResume(items, false, "owner-1", digest[:]); reason != TurnResumeEligible {
		t.Fatalf("hash-verified owner reason = %q", reason)
	}
	wrong := sha256.Sum256([]byte("different"))
	if _, reason := AssessTurnResume(items, false, "owner-1", wrong[:]); reason != TurnResumeNoOwner {
		t.Fatalf("wrong hash reason = %q", reason)
	}
}

func TestAssessTurnResumeAbsorbedOwnerInput(t *testing.T) {
	const text = "check these results"
	hash := sha256.Sum256([]byte(text))
	owner := proto.Item{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: text, Queued: true}
	image := proto.Item{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindImage, Queued: true}
	answer := proto.Item{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Results checked."}
	stop := proto.Item{ID: "stop#0", Seq: 11, Role: "system", Kind: proto.KindNotice, Text: InterruptedNotice}
	newer := proto.Item{ID: "u2#0", Seq: 11, Role: "user", Kind: proto.KindText, ClientMsgID: "owner-2", Queued: true}
	withdrawn := owner
	withdrawn.Withdrawn = true
	unrelated := owner
	unrelated.ClientMsgID = "owner-2"
	relay := owner
	relay.Source = &proto.MessageSource{Kind: proto.SourceConversation}

	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  TurnResumeReason
	}{
		{"unanswered multipart", []proto.Item{owner, image}, TurnResumeEligible},
		{"answered multipart", []proto.Item{owner, image, answer}, TurnResumeAlreadyAnswered},
		{"stopped", []proto.Item{owner, image, stop}, TurnResumeStopped},
		{"newer owner input", []proto.Item{owner, newer}, TurnResumeNewInput},
		{"withdrawn", []proto.Item{withdrawn}, TurnResumeNoOwner},
		{"belongs to another delivery", []proto.Item{unrelated}, TurnResumeNoOwner},
		{"relay with the same text", []proto.Item{relay}, TurnResumeNoOwner},
		{"only visible outside the transcript", []proto.Item{answer}, TurnResumeNoOwner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			boundary, reason := AssessTurnResume(tc.items, false, "owner-1", hash[:])
			if reason != tc.want {
				t.Fatalf("resume reason = %q, want %q", reason, tc.want)
			}
			if reason == TurnResumeEligible && (boundary.OwnerItemID() != owner.ID || boundary.LastItemID() != image.ID) {
				t.Fatalf("multipart checkpoint = %q / %q, want %q / %q", boundary.OwnerItemID(), boundary.LastItemID(), owner.ID, image.ID)
			}
		})
	}
	t.Run("absorbed system input", func(t *testing.T) {
		if _, reason := AssessTurnResume([]proto.Item{owner}, false, SystemTurnClientIDPrefix+"schedule-1", hash[:]); reason != TurnResumeNoOwner {
			t.Fatalf("system input reason = %q, want %q", reason, TurnResumeNoOwner)
		}
	})
}

func TestAssessTurnResumeSettledAcceptsOneContinuationThenAnswer(t *testing.T) {
	items := resumeToolBatch(resumeOwnerItems(), "mcp__persona__kb_search")
	checkpoint := items[len(items)-1].Seq
	prompt := prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "English", Interrupted: true})
	if prompts.ParseInjected(prompt) == nil {
		t.Fatal("test prompt is not recognized as an injected answer_again")
	}
	items = append(items,
		proto.Item{ID: "prompt#0", Seq: checkpoint + 1, Role: "user", Kind: proto.KindText, Text: prompt},
		proto.Item{ID: "answer#0", Seq: checkpoint + 2, Role: "assistant", Kind: proto.KindText, Text: "Final answer."},
	)
	boundary, reason := AssessTurnResumeSettled(items, "owner-1", checkpoint, nil)
	if reason != TurnResumeAlreadyAnswered || !boundary.HasFinalAnswer() {
		t.Fatalf("settled continuation: reason=%q boundary=%+v", reason, boundary)
	}
}

func TestAssessTurnResumePreDispatchSeesContinuationPromptAsNewInput(t *testing.T) {
	items := resumeToolBatch(resumeOwnerItems(), "mcp__persona__kb_search")
	checkpoint := items[len(items)-1].Seq
	prompt := prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "English", Interrupted: true})
	items = append(items, proto.Item{ID: "prompt#0", Seq: checkpoint + 1, Role: "user", Kind: proto.KindText, Text: prompt})
	if _, reason := AssessTurnResume(items, false, "owner-1"); reason != TurnResumeNewInput {
		t.Fatalf("existing continuation before claim reason=%q, want NewInput", reason)
	}
}

// The ordinary restart continuation carries the turn-resume: client id and keeps
// every tool: a tool call after it must not be treated as a fence bypass, and a
// final answer settles the turn.
func TestAssessTurnResumeTooledContinuationSettles(t *testing.T) {
	items := resumeToolBatch(resumeOwnerItems(), "mcp__persona__kb_search")
	checkpoint := items[len(items)-1].Seq
	prompt := prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "English", Interrupted: true})
	contID := AutoResumeClientIDPrefix + "tok"
	items = append(items,
		proto.Item{ID: "prompt#0", Seq: checkpoint + 1, Role: "user", Kind: proto.KindText, Text: prompt, ClientMsgID: contID},
		proto.Item{ID: "tool-bash#0", Seq: checkpoint + 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "bash-1", ToolName: "Bash"},
		proto.Item{ID: "tool-bash-r#0", Seq: checkpoint + 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "bash-1", Text: "fresh data"},
		proto.Item{ID: "answer#0", Seq: checkpoint + 4, Role: "assistant", Kind: proto.KindText, Text: "Here is the answer."},
	)
	boundary, reason := AssessTurnResumeSettled(items, "owner-1", checkpoint, nil)
	if reason != TurnResumeAlreadyAnswered || !boundary.HasFinalAnswer() {
		t.Fatalf("tooled continuation: reason=%q boundary=%+v", reason, boundary)
	}
	if !IsAutoResumeContinuationID(contID) || IsAutoResumeContinuationID("larkx-123") {
		t.Fatal("continuation id predicate mismatch")
	}
}

// Before the continuation is claimed, its turn-resume id must still read as an
// existing continuation so the one-shot budget is never spent twice.
func TestAssessTurnResumeTooledContinuationPreDispatchIsNewInput(t *testing.T) {
	items := resumeToolBatch(resumeOwnerItems(), "mcp__persona__kb_search")
	checkpoint := items[len(items)-1].Seq
	prompt := prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "English", Interrupted: true})
	items = append(items, proto.Item{ID: "prompt#0", Seq: checkpoint + 1, Role: "user", Kind: proto.KindText,
		Text: prompt, ClientMsgID: AutoResumeClientIDPrefix + "tok"})
	if _, reason := AssessTurnResume(items, false, "owner-1"); reason != TurnResumeNewInput {
		t.Fatalf("tooled continuation pre-dispatch reason=%q, want NewInput", reason)
	}
}

func TestAssessTurnResumeClippedFinalAnswer(t *testing.T) {
	t.Run("clipped owner reply counts as already answered", func(t *testing.T) {
		items := append(resumeOwnerItems(), proto.Item{
			ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText,
			Text: "A long complete answer that was clipped for the page...", FullSize: 81920,
		})
		boundary, reason := AssessTurnResume(items, false, "owner-1")
		if reason != TurnResumeAlreadyAnswered || !boundary.HasFinalAnswer() {
			t.Fatalf("clipped owner reply: reason=%q hasFinal=%v, want AlreadyAnswered/true", reason, boundary.HasFinalAnswer())
		}
	})

	t.Run("clipped continuation reply counts as already answered", func(t *testing.T) {
		items := resumeToolBatch(resumeOwnerItems(), "mcp__persona__kb_search")
		checkpoint := items[len(items)-1].Seq
		prompt := prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "English", Interrupted: true})
		items = append(items,
			proto.Item{ID: "prompt#0", Seq: checkpoint + 1, Role: "user", Kind: proto.KindText, Text: prompt},
			proto.Item{ID: "answer#0", Seq: checkpoint + 2, Role: "assistant", Kind: proto.KindText,
				Text: "Long continuation report clipped for page display...", FullSize: 65536},
		)
		boundary, reason := AssessTurnResumeSettled(items, "owner-1", checkpoint, nil)
		if reason != TurnResumeAlreadyAnswered || !boundary.HasFinalAnswer() {
			t.Fatalf("clipped continuation reply: reason=%q hasFinal=%v, want AlreadyAnswered/true", reason, boundary.HasFinalAnswer())
		}
	})

	t.Run("unclipped placeholder stays eligible", func(t *testing.T) {
		items := append(resumeOwnerItems(), proto.Item{
			ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "...", FullSize: 0,
		})
		if _, reason := AssessTurnResume(items, false, "owner-1"); reason != TurnResumeEligible {
			t.Fatalf("placeholder reply: reason=%q, want Eligible", reason)
		}
	})
}

func TestAssessTurnResumeMultiItemOwnerPrompt(t *testing.T) {
	t.Run("text and image owner prompt keeps tool calls and dangling calls in owner phase", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "inspect this screenshot", ClientMsgID: "owner-1"},
			{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindImage, ClientMsgID: "owner-1"},
			{ID: "atool#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Bash"},
		}
		boundary, reason := AssessTurnResume(items, false, "owner-1")
		if reason != TurnResumeEligible || boundary.ToolCalls() != 1 || len(boundary.DanglingCalls()) != 1 || boundary.LastSeq() != 11 {
			t.Fatalf("multipart owner prompt with dangling tool: reason=%q boundary=%+v", reason, boundary)
		}
	})

	t.Run("text and untagged trailing image recognizes final owner answer", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "inspect this screenshot", ClientMsgID: "owner-1"},
			{ID: "u1#media0", Seq: 10, Role: "user", Kind: proto.KindImage},
			{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Done inspecting the screenshot."},
		}
		boundary, reason := AssessTurnResume(items, false, "owner-1")
		if reason != TurnResumeAlreadyAnswered || !boundary.HasFinalAnswer() {
			t.Fatalf("multipart owner prompt with answer: reason=%q boundary=%+v", reason, boundary)
		}
	})

	t.Run("multipart owner prompt killed before output checkpoints last owner part", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "inspect this", ClientMsgID: "owner-1"},
			{ID: "u1#1", Seq: 10, Role: "user", Kind: proto.KindImage, ClientMsgID: "owner-1"},
		}
		boundary, reason := AssessTurnResume(items, false, "owner-1")
		if reason != TurnResumeEligible || boundary.LastItemID() != "u1#1" || boundary.LastSeq() != 10 {
			t.Fatalf("multipart pure model interruption: reason=%q boundary=%+v", reason, boundary)
		}
	})

	t.Run("coalesced supervision wake on same seq still flips to inserted phase", func(t *testing.T) {
		items := []proto.Item{
			{ID: "line10#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "owner request", ClientMsgID: "owner-1"},
			{ID: "line10#1", Seq: 10, Role: "user", Kind: proto.KindText, Text: "supervision wake",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: "conv1"}},
			{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Supervisor handled wake."},
		}
		boundary, reason := AssessTurnResume(items, false, "owner-1")
		if reason != TurnResumeEligible || boundary.HasFinalAnswer() || boundary.LastItemID() != "line10#0" {
			t.Fatalf("coalesced supervision wake: reason=%q boundary=%+v", reason, boundary)
		}
	})

	t.Run("coalesced second owner message on same seq preempts resume", func(t *testing.T) {
		items := []proto.Item{
			{ID: "line10#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "first", ClientMsgID: "owner-1"},
			{ID: "line10#1", Seq: 10, Role: "user", Kind: proto.KindText, Text: "second", ClientMsgID: "owner-2"},
		}
		if _, reason := AssessTurnResume(items, false, "owner-1"); reason != TurnResumeNewInput {
			t.Fatalf("coalesced second owner send: reason=%q, want NewInput", reason)
		}
	})
}

func TestAssessTurnResumeIgnoresErrorCutoffRefusalAndQuietHeartbeatAnswers(t *testing.T) {
	cases := []struct {
		name string
		item proto.Item
	}{
		{
			name: "assistant error item",
			item: proto.Item{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Upstream connection reset", IsError: true},
		},
		{
			name: "clipped assistant error item",
			item: proto.Item{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Upstream error details...", IsError: true, FullSize: 65536},
		},
		{
			name: "API error cutoff text without IsError",
			item: proto.Item{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "API Error: 503 Service Unavailable"},
		},
		{
			name: "clipped API error cutoff text",
			item: proto.Item{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "API Error: 500 internal server error...", FullSize: 40960},
		},
		{
			name: "login refusal cutoff text",
			item: proto.Item{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Please run /login · API Error: 403"},
		},
		{
			name: "model refusal item",
			item: proto.Item{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Upstream refused the request",
				ModelRefusal: &proto.ModelRefusal{Subtype: "model_refusal_fallback"}},
		},
		{
			name: "codex quiet heartbeat item",
			item: proto.Item{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "No alert to report.", CodexHeartbeatQuiet: true},
		},
	}
	for _, tc := range cases {
		t.Run("owner/"+tc.name, func(t *testing.T) {
			items := append(resumeOwnerItems(), tc.item)
			boundary, reason := AssessTurnResume(items, false, "owner-1")
			if reason != TurnResumeEligible || boundary.HasFinalAnswer() {
				t.Fatalf("owner %s: reason=%q hasFinal=%v, want Eligible/false", tc.name, reason, boundary.HasFinalAnswer())
			}
		})
		t.Run("settled_continuation/"+tc.name, func(t *testing.T) {
			items := resumeToolBatch(resumeOwnerItems(), "mcp__persona__kb_search")
			checkpoint := items[len(items)-1].Seq
			prompt := prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "English", Interrupted: true})
			contItem := tc.item
			contItem.ID = "cont-err#0"
			contItem.Seq = checkpoint + 2
			items = append(items,
				proto.Item{ID: "prompt#0", Seq: checkpoint + 1, Role: "user", Kind: proto.KindText, Text: prompt},
				contItem,
			)
			boundary, reason := AssessTurnResumeSettled(items, "owner-1", checkpoint, nil)
			if reason != TurnResumeEligible || boundary.HasFinalAnswer() {
				t.Fatalf("settled continuation %s: reason=%q hasFinal=%v, want Eligible/false", tc.name, reason, boundary.HasFinalAnswer())
			}
		})
	}

	t.Run("prose quoting API error still counts as answered", func(t *testing.T) {
		items := append(resumeOwnerItems(), proto.Item{
			ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText,
			Text: "The log recorded API Error: 503 earlier, and the retry succeeded.",
		})
		boundary, reason := AssessTurnResume(items, false, "owner-1")
		if reason != TurnResumeAlreadyAnswered || !boundary.HasFinalAnswer() {
			t.Fatalf("prose quoting API error: reason=%q hasFinal=%v, want AlreadyAnswered/true", reason, boundary.HasFinalAnswer())
		}
	})
}

func TestAssessTurnResumeSystemTurnsAndExclusions(t *testing.T) {
	t.Run("supervision relay matched by relay_id is eligible when killed", func(t *testing.T) {
		relayText := prompts.RelayMessageText("📋 督办：检查任务状态\n这是 Persona 的督办消息", &proto.MessageSource{Kind: proto.SourceSupervision}, "sup-once-1")
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: relayText},
			{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "mcp__persona__todo_list"},
			{ID: "u2#0", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: `{"todos":[]}`},
		}
		boundary, reason := AssessTurnResume(items, false, SystemTurnClientIDPrefix+"sup-once-1")
		if reason != TurnResumeEligible || boundary.ToolCalls() != 1 || boundary.LastSeq() != 12 {
			t.Fatalf("killed supervision turn: reason=%q boundary=%+v", reason, boundary)
		}
	})

	t.Run("completed silent supervision_finish is not resumed", func(t *testing.T) {
		relayText := prompts.RelayMessageText("📋 督办：检查任务状态\n这是 Persona 的督办消息", &proto.MessageSource{Kind: proto.SourceSupervision}, "sup-once-2")
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: relayText},
			{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "fin-1", ToolName: "mcp__persona__supervision_finish"},
			{ID: "u2#0", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "fin-1", Text: `{"visibility":"silent"}`},
		}
		boundary, reason := AssessTurnResume(items, false, SystemTurnClientIDPrefix+"sup-once-2")
		if reason != TurnResumeAlreadyAnswered || !boundary.HasFinalAnswer() {
			t.Fatalf("silent supervision turn must settle as answered: reason=%q boundary=%+v", reason, boundary)
		}
	})

	t.Run("dangling supervision_finish killed before result is still eligible", func(t *testing.T) {
		relayText := prompts.RelayMessageText("📋 督办：检查任务状态\n这是 Persona 的督办消息", &proto.MessageSource{Kind: proto.SourceSupervision}, "sup-once-3")
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: relayText},
			{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "fin-1", ToolName: "mcp__persona__supervision_finish"},
		}
		boundary, reason := AssessTurnResume(items, false, SystemTurnClientIDPrefix+"sup-once-3")
		if reason != TurnResumeEligible || len(boundary.DanglingCalls()) != 1 {
			t.Fatalf("dangling supervision_finish should remain eligible: reason=%q boundary=%+v", reason, boundary)
		}
	})

	t.Run("conversation_send relay matched by relay_id and preempted by human message", func(t *testing.T) {
		relayText := prompts.RelayMessageText("Please summarize status", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer-1"}, "conv-once-1")
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: relayText, From: "peer-1"},
		}
		if _, reason := AssessTurnResume(items, false, SystemTurnClientIDPrefix+"conv-once-1"); reason != TurnResumeEligible {
			t.Fatalf("conversation_send relay reason=%q, want Eligible", reason)
		}
		withHuman := append(items, proto.Item{ID: "u2#0", Seq: 11, Role: "user", Kind: proto.KindText, Text: "actually do this instead"})
		if _, reason := AssessTurnResume(withHuman, false, SystemTurnClientIDPrefix+"conv-once-1"); reason != TurnResumeNewInput {
			t.Fatalf("human follow-up after system turn reason=%q, want NewInput", reason)
		}
	})

	t.Run("compact command is never resumed", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "/compact keep key context", ClientMsgID: "cmp-1"},
		}
		if _, reason := AssessTurnResume(items, false, "cmp-1"); reason != TurnResumeAlreadyAnswered {
			t.Fatalf("/compact reason=%q, want AlreadyAnswered", reason)
		}
	})

	t.Run("scheduled turn hash matches trimmed AGY text", func(t *testing.T) {
		rawPrompt := "⏰ 定时巡检（定时任务）\n检查服务健康\n"
		digest := sha256.Sum256([]byte("⏰ 定时巡检（定时任务）\n检查服务健康"))
		items := []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: rawPrompt},
		}
		if _, reason := AssessTurnResume(items, false, SystemTurnClientIDPrefix+"sched-1", digest[:]); reason != TurnResumeEligible {
			t.Fatalf("trimmed hash match reason=%q, want Eligible", reason)
		}
	})
}
