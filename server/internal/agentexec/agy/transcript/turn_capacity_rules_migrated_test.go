package transcript_test

// Migrated from server/internal/node (#33387, W10-1c2): the 503 capacity
// classification and the steered-input turn/usage rules are pure projections
// already owned by agentexec/agy/transcript. Assertions are preserved verbatim;
// only root aliases/constructors resolve to the domain package.

import (
	"testing"
	"time"

	transcript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSummarizeAgyTurnClassifies503NoCapacity(t *testing.T) {
	const msg = "API error (attempt 1): transport error (Unavailable, HTTP 503): No capacity available for model gemini-4-neon-high"

	// Structured TurnError from integrations/antigravity/src/errors.ts passes through intact.
	structured := transcript.SummarizeTurn([]transcript.AgyStep{*transcript.NewAgyStep().SetSeq(1).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("Run tests"), *transcript.NewAgyStep().SetSeq(2).SetType("ERROR_MESSAGE").SetContent(msg).SetTurnError(transcript.NewAgyStepTurnError().SetTurnError(msg).SetTurnErrorKind(proto.TurnErrorTransient).SetTurnErrorCode(proto.TurnErrorCapacityUnavailable))})
	if structured.TurnErrorKind() != proto.TurnErrorTransient || structured.TurnErrorCode() != proto.TurnErrorCapacityUnavailable {
		t.Fatalf("structured 503: kind=%q code=%q, want transient/%s", structured.TurnErrorKind(), structured.TurnErrorCode(), proto.TurnErrorCapacityUnavailable)
	}

	// Text-only exported step (without structured TurnError) falls back to transient + capacity_unavailable.
	exported := transcript.SummarizeTurn([]transcript.AgyStep{*transcript.NewAgyStep().SetSeq(1).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("Run tests"), *transcript.NewAgyStep().SetSeq(2).SetType("ERROR_MESSAGE").SetError(msg)})
	if exported.TurnErrorKind() != proto.TurnErrorTransient || exported.TurnErrorCode() != proto.TurnErrorCapacityUnavailable {
		t.Fatalf("exported 503: kind=%q code=%q, want transient/%s", exported.TurnErrorKind(), exported.TurnErrorCode(), proto.TurnErrorCapacityUnavailable)
	}

	// Real usage-limit quota exhaustion must keep usage_limit and must not become capacity_unavailable.
	quota := transcript.SummarizeTurn([]transcript.AgyStep{*transcript.NewAgyStep().SetSeq(1).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("Run tests"), *transcript.NewAgyStep().SetSeq(2).SetType("ERROR_MESSAGE").SetError("Individual quota reached. Resets in 5h.")})
	if quota.TurnErrorKind() != proto.TurnErrorUsageLimit || quota.TurnErrorCode() == proto.TurnErrorCapacityUnavailable {
		t.Fatalf("quota exhaustion misclassified: kind=%q code=%q", quota.TurnErrorKind(), quota.TurnErrorCode())
	}
}

func TestAgySummarizeSteeredInputResetsCompactAndSkipsTurns(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	step := func(index int, typ, source, status, content string, steered bool) transcript.AgyStep {
		i := index
		return *transcript.NewAgyStep().SetIndex(&i).SetType(typ).SetSource(source).SetStatus(status).SetCreatedAt(at.Add(time.Duration(index) * time.Second).Format(time.RFC3339)).SetContent(content).SetSteered(steered).SetSeq(index + 1)
	}
	steps := []transcript.AgyStep{step(0, "USER_INPUT", "USER_EXPLICIT", "DONE", "/compact", false), step(1, "CHECKPOINT", "SYSTEM", "DONE", "summary", false), step(2, "USER_INPUT", "USER_EXPLICIT", "DONE", "Follow up after compact", true), step(3, "PLANNER_RESPONSE", "MODEL", "DONE", "Real latest reply.", false)}
	if got := transcript.SummarizeTurn(steps).LastText(); got != "Real latest reply." {
		t.Fatalf("lastText after compact and steered follow-up = %q, want the real latest reply", got)
	}
	cx := []transcript.AgyStep{step(0, "USER_INPUT", "USER_EXPLICIT", "CORTEX_STEP_STATUS_DONE", "Ask", false), step(1, "PLANNER_RESPONSE", "MODEL", "CORTEX_STEP_STATUS_DONE", "Done.", false)}
	if got := transcript.SummarizeTurn(cx); got.FinalSeq() != 2 {
		t.Fatalf("transcript.SummarizeTurn(CORTEX_STEP_STATUS_DONE).finalSeq = %d, want 2", got.FinalSeq())
	}
	if got := transcript.SummarizeTurn(append(cx, step(2, "CORTEX_STEP_TYPE_SYSTEM_MESSAGE", "SYSTEM", "CORTEX_STEP_STATUS_DONE", "Wake", false))); got.FinalSeq() != 0 {
		t.Fatalf("transcript.SummarizeTurn(CORTEX_STEP_TYPE_SYSTEM_MESSAGE).finalSeq = %d, want 0", got.FinalSeq())
	}
	usage := transcript.ExtractUsage([]transcript.AgyStep{step(0, "USER_INPUT", "USER_EXPLICIT", "DONE", "Owner", false), step(1, "USER_INPUT", "USER_EXPLICIT", "DONE", "Steered", true), step(2, "USER_INPUT", "USER_EXPLICIT", "DONE", "Next", false)})
	if usage.Turns() != 2 {
		t.Fatalf("extractAgyUsage turns = %d, want 2 (steered input excluded)", usage.Turns())
	}
}
