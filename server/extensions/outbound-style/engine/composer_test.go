package engine

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

func TestComposerNilCompleterFailsOpenToBaseline(t *testing.T) {
	comp := NewComposer(nil)
	m := externalMessage("SyncWorker fixed the retry boundary.")
	res := comp.Compose(context.Background(), m, ContextPack{})
	if res.Composed() {
		t.Fatal("nil completer must not compose")
	}
	if !res.UsedBaseline() || res.FinalText() != m.text {
		t.Fatalf("expected baseline text %q, got %q", m.text, res.FinalText())
	}
	if res.Outcome().Kind() != OutcomeSkippedUnconfigured {
		t.Fatalf("kind=%s want skipped_unconfigured", res.Outcome().Kind())
	}
}

func TestComposerIneligibleInternalSkipsModelAndDoesNotCallCompleter(t *testing.T) {
	var calls atomic.Int32
	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		calls.Add(1)
		return NewCompletionResponse("should not happen", "m", 1, 1), nil
	}})
	m := Message{text: "Hello world", scope: PrivacyInternalWorkspace, register: RegisterEngineer}
	res := comp.Compose(context.Background(), m, ContextPack{})
	if calls.Load() != 0 {
		t.Fatalf("completer called %d times for ineligible request", calls.Load())
	}
	if res.Outcome().Kind() != OutcomeSkippedIneligible {
		t.Fatalf("kind=%s want skipped_ineligible", res.Outcome().Kind())
	}
}

func TestComposerSuccessRendersPromptsAndReturnsComposed(t *testing.T) {
	var gotSys, gotUser string
	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		gotSys, gotUser = req.System(), req.User()
		if req.Temperature() != DefaultTemperature {
			t.Errorf("temperature=%v want %v", req.Temperature(), DefaultTemperature)
		}
		return NewCompletionResponse("SyncWorker has been updated to bound retries.", "model-x", 20, 12), nil
	}})
	m := externalMessage("SyncWorker fixed the retry boundary.")
	res := comp.Compose(context.Background(), m, ContextPack{})
	if !res.Composed() || res.FinalText() != "SyncWorker has been updated to bound retries." {
		t.Fatalf("unexpected result: composed=%v text=%q", res.Composed(), res.FinalText())
	}
	if res.Outcome().ModelID() != "model-x" {
		t.Fatalf("model=%q want model-x", res.Outcome().ModelID())
	}
	if strings.ContainsAny(gotSys, "钳零收") {
		t.Fatal("system prompt must be pure English with no CJK")
	}
	if !strings.Contains(gotUser, "SyncWorker fixed the retry boundary.") {
		t.Fatal("user prompt must contain the draft")
	}
	if !strings.Contains(gotSys, "rewrite") {
		t.Fatalf("system prompt missing rewrite instruction:\n%s", gotSys)
	}
}

func TestComposerProviderErrorFailsOpenAndRecordsCircuit(t *testing.T) {
	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		return CompletionResponse{}, errors.New("provider down")
	}})
	m := externalMessage("Please confirm the rollback window before Friday.")
	res := comp.Compose(context.Background(), m, ContextPack{})
	if res.Composed() || !res.UsedBaseline() {
		t.Fatalf("provider error must fail open, composed=%v", res.Composed())
	}
	if res.Outcome().FallbackReason() != FallbackProviderError {
		t.Fatalf("reason=%s want provider_error", res.Outcome().FallbackReason())
	}
}

func TestComposerDroppedSlotTriggersGuardFallback(t *testing.T) {
	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		// Drop the protected placeholder entirely.
		return NewCompletionResponse("Hi there, please inspect the thing.", "m", 10, 10), nil
	}})
	m := externalMessage("Hi ⟦r1⟧ please inspect the report.")
	m.slots = []Slot{{id: "r1", kind: SlotKindMention}}
	res := comp.Compose(context.Background(), m, ContextPack{})
	if res.Composed() {
		t.Fatal("dropped slot must fail the integrity guard")
	}
	if res.Outcome().FallbackReason() != FallbackGuard {
		t.Fatalf("reason=%s want guard", res.Outcome().FallbackReason())
	}
	if len(res.Outcome().GuardCodes()) == 0 {
		t.Fatal("expected an anonymous guard code")
	}
}

func TestComposerRetainedSlotPassesGuard(t *testing.T) {
	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse("Hi ⟦r1⟧ please inspect the report.", "m", 10, 10), nil
	}})
	m := externalMessage("Hi ⟦r1⟧ please inspect the report.")
	m.slots = []Slot{{id: "r1", kind: SlotKindMention}}
	res := comp.Compose(context.Background(), m, ContextPack{})
	if !res.Composed() {
		t.Fatalf("retained slot should pass guard: %+v", res.Outcome())
	}
}

func TestComposerNewFencedCodeBlockRejected(t *testing.T) {
	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse("Here is the fix:\n```go\nfmt.Println(1)\n```", "m", 10, 10), nil
	}})
	m := externalMessage("Please check the retry logic.")
	res := comp.Compose(context.Background(), m, ContextPack{})
	if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
		t.Fatalf("new fence must be rejected, composed=%v reason=%s", res.Composed(), res.Outcome().FallbackReason())
	}
}

func TestComposerLengthBudgetRejectsInflation(t *testing.T) {
	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(strings.Repeat("word ", 400), "m", 10, 10), nil
	}})
	m := externalMessage("ok")
	// "ok" is a trivial ack and ineligible; use a non-ack short technical draft.
	m.text = "SyncWorker retry"
	res := comp.Compose(context.Background(), m, ContextPack{})
	if res.Composed() || res.Outcome().FallbackReason() != FallbackLengthBudget {
		t.Fatalf("inflation must hit length budget, composed=%v reason=%s", res.Composed(), res.Outcome().FallbackReason())
	}
}

func TestExceedsLengthBudgetFormula(t *testing.T) {
	if ExceedsLengthBudget("abc", "abc", false) {
		t.Fatal("equal length must not exceed budget")
	}
	// draft 10 runes -> limit (30+1)/2 = 15.
	if !ExceedsLengthBudget(strings.Repeat("a", 10), strings.Repeat("b", 16), false) {
		t.Fatal("16 > 15 should exceed")
	}
	// cold start adds 80.
	if ExceedsLengthBudget(strings.Repeat("a", 10), strings.Repeat("b", 90), true) {
		t.Fatal("90 <= 15+80 should pass with cold-start allowance")
	}
}

func TestComposerCircuitOpenFailsOpen(t *testing.T) {
	cb := NewCircuitBreaker(WithCircuitMinSamples(5))
	// Six straight fallbacks exceed the 30% threshold and trip the breaker.
	for i := 0; i < 6; i++ {
		cb.RecordFallback(false)
	}
	if snap := cb.Snapshot(); !snap.Open() {
		t.Fatalf("expected breaker open after 6 fallbacks: %+v", snap)
	}
	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		t.Fatal("completer must not run when circuit is open")
		return CompletionResponse{}, nil
	}}, WithCircuitBreaker(cb))
	m := externalMessage("Please confirm the window.")
	res := comp.Compose(context.Background(), m, ContextPack{})
	if res.Composed() || res.Outcome().FallbackReason() != FallbackCircuitOpen {
		t.Fatalf("expected circuit_open fallback, got composed=%v reason=%s", res.Composed(), res.Outcome().FallbackReason())
	}
}

func TestComposerDedupByActionID(t *testing.T) {
	var calls atomic.Int32
	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		calls.Add(1)
		return NewCompletionResponse("SyncWorker retries are bounded now.", "m", 10, 10), nil
	}})
	m := externalMessage("SyncWorker fixed retry boundary.")
	m.actionID = "act-1"
	m.accountScope = "acct-1"
	pack := ContextPack{}
	first := comp.Compose(context.Background(), m, pack)
	second := comp.Compose(context.Background(), m, pack)
	if !first.Composed() || second.Outcome().Kind() != OutcomeDeduplicated {
		t.Fatalf("expected second call deduplicated: first=%v second=%s", first.Composed(), second.Outcome().Kind())
	}
	if calls.Load() != 1 {
		t.Fatalf("completer calls=%d want 1", calls.Load())
	}
}

func TestBuildPromptGroupReviewContract(t *testing.T) {
	m := externalMessage("方案写好了，大家看下方案，有问题随时提。")
	m.purpose = PurposeReview
	m.ask = "确认回填分片窗口"
	pack := BuildContextPack(m.text, PrivacyExternalShared, "acct-1", nil, nil, nil, WithIsGroup(true), WithRecipientCount(6))
	system, user := BuildPrompt(PrepareMessage(m), m, pack)
	if !strings.Contains(system, "Group review contract (purpose: review):") {
		t.Fatalf("system missing group review contract:\n%s", system)
	}
	if !strings.Contains(user, "GROUP_REVIEW_CONTRACT: required (purpose=review, members=6)") {
		t.Fatalf("user missing group review header:\n%s", user)
	}
}

// TestComposerPhantomSlotEmissionFailsGuard drives the full pipeline with a
// slot whose placeholder is absent from the draft (the production mention
// hook sends id="mention-1" while the editable draft shows "@Name"). A model
// candidate that nevertheless emits ⟦mention-1⟧ must fail the integrity guard
// and fall back to the baseline instead of reaching the host airlock.
func TestComposerPhantomSlotEmissionFailsGuard(t *testing.T) {
	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse("Hi ⟦mention-1⟧, please review.", "m", 10, 10), nil
	}})
	m := externalMessage("Hi @Name, please review.")
	m.slots = []Slot{{id: "mention-1", kind: SlotKindMention}}
	res := comp.Compose(context.Background(), m, ContextPack{})
	if res.Composed() {
		t.Fatal("phantom placeholder absent from draft must not be accepted")
	}
	if res.Outcome().FallbackReason() != FallbackGuard {
		t.Fatalf("reason=%s want guard", res.Outcome().FallbackReason())
	}
}

// TestComposerUnavailableHistoryDoesNotGrantColdStartBudget proves the
// production wire path (nil history corpus) gets no +80 rune allowance: a
// candidate inside the cold-start allowance but over the base 1.5x budget is
// rejected as length inflation.
func TestComposerUnavailableHistoryDoesNotGrantColdStartBudget(t *testing.T) {
	// Draft "SyncWorker retry" is 16 runes; base limit is ceil((16*3+1)/2)=25
	// runes, while the cold-start allowance would raise it to 105. A 60-rune
	// candidate sits in that gap.
	draft := "SyncWorker retry"
	candidate := strings.Repeat("word ", 12) // 60 runes
	if !ExceedsLengthBudget(draft, candidate, false) {
		t.Fatal("test setup: candidate must exceed the base budget")
	}
	if ExceedsLengthBudget(draft, candidate, true) {
		t.Fatal("test setup: candidate must fit the cold-start allowance")
	}

	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		return NewCompletionResponse(candidate, "m", 10, 10), nil
	}})
	m := externalMessage(draft)
	// Mirrors engineContextPack: nil humanCorpus -> history unavailable.
	pack := BuildContextPack(draft, PrivacyExternalShared, "acct-1", nil, nil, nil)
	if pack.ColdStart() {
		t.Fatal("nil history corpus must not produce a cold-start pack")
	}
	res := comp.Compose(context.Background(), m, pack)
	if res.Composed() || res.Outcome().FallbackReason() != FallbackLengthBudget {
		t.Fatalf("candidate over base budget without cold start must fall back to length budget: composed=%v reason=%s",
			res.Composed(), res.Outcome().FallbackReason())
	}
}

func TestComposerMintedUndeclaredSlotFailsGuard(t *testing.T) {
	cases := []struct {
		name      string
		draft     string
		slots     []Slot
		candidate string
	}{
		{
			name:      "undeclared placeholder added alongside authorized slot",
			draft:     "Hi ⟦r1⟧ please inspect the report.",
			slots:     []Slot{{id: "r1", kind: SlotKindMention}},
			candidate: "Hi ⟦r1⟧ please inspect ⟦r2⟧.",
		},
		{
			name:      "undeclared placeholder minted when no slots declared",
			draft:     "Hi Alice, please inspect the report.",
			candidate: "Hi ⟦mention-99⟧, please inspect the report.",
		},
		{
			name:      "unmatched opening delimiter minted",
			draft:     "Hi Alice, please inspect the report.",
			candidate: "Hi ⟦r1 please inspect the report.",
		},
		{
			name:      "unmatched closing delimiter minted",
			draft:     "Hi Alice, please inspect the report.",
			candidate: "Hi r1⟧ please inspect the report.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.candidate, "m", 10, 10), nil
			}})
			m := externalMessage(tc.draft)
			m.slots = tc.slots
			res := comp.Compose(context.Background(), m, ContextPack{})
			if res.Composed() {
				t.Fatalf("undeclared slot token in %q must not be accepted", tc.candidate)
			}
			if res.Outcome().FallbackReason() != FallbackGuard {
				t.Fatalf("reason=%s want %s", res.Outcome().FallbackReason(), FallbackGuard)
			}
			found := false
			for _, code := range res.Outcome().GuardCodes() {
				if code == DiagUnauthorizedSlot.String() {
					found = true
				}
			}
			if !found {
				t.Fatalf("guard codes=%v want %q", res.Outcome().GuardCodes(), DiagUnauthorizedSlot.String())
			}
		})
	}
}

func TestComposerMutatedOrHallucinatedURLFailsGuard(t *testing.T) {
	rejectCases := []struct {
		name     string
		draft    string
		cand     string
		wantCode DiagCode
	}{
		{
			name:     "mutated PR number prefix match",
			draft:    "Please review https://github.com/org/repo/pull/12 before Friday.",
			cand:     "Please review https://github.com/org/repo/pull/123 before Friday.",
			wantCode: DiagUnresolvedReference,
		},
		{
			name:     "appended unexpected path suffix",
			draft:    "Release notes are at https://example.com/docs/v1.",
			cand:     "Release notes are at https://example.com/docs/v1/internal.",
			wantCode: DiagUnresolvedReference,
		},
		{
			name:     "hallucinated extra URL added",
			draft:    "Please confirm the rollout window and migration checklist before Friday afternoon so the team can proceed.",
			cand:     "Please confirm the rollout window before Friday: https://docs.example.com/rollout",
			wantCode: DiagUnauthorizedSlot,
		},
		{
			name:     "hallucinated second URL alongside valid URL",
			draft:    "The release pull request is ready for your review and signoff before tomorrow: https://github.com/org/repo/pull/12",
			cand:     "PR is ready: https://github.com/org/repo/pull/12 (see https://evil.example.com/docs)",
			wantCode: DiagUnauthorizedSlot,
		},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.cand, "m", 10, 10), nil
			}})
			res := comp.Compose(context.Background(), externalMessage(tc.draft), ContextPack{})
			if res.Composed() {
				t.Fatalf("mutated/hallucinated URL in %q must not be accepted", tc.cand)
			}
			if res.Outcome().FallbackReason() != FallbackGuard {
				t.Fatalf("reason=%s want %s", res.Outcome().FallbackReason(), FallbackGuard)
			}
			found := false
			for _, code := range res.Outcome().GuardCodes() {
				if code == tc.wantCode.String() {
					found = true
				}
			}
			if !found {
				t.Fatalf("guard codes=%v want %q", res.Outcome().GuardCodes(), tc.wantCode.String())
			}
		})
	}

	t.Run("exact URL preserved with surrounding punctuation still passes", func(t *testing.T) {
		draft := "Please review https://github.com/org/repo/pull/12."
		cand := "Could you review [PR 12](https://github.com/org/repo/pull/12) before EOD?"
		comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse(cand, "m", 10, 10), nil
		}})
		res := comp.Compose(context.Background(), externalMessage(draft), ContextPack{})
		if !res.Composed() {
			t.Fatalf("valid URL preservation failed: reason=%s guards=%v", res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
		}
	})
}

func TestComposerCanonicalEquivalentURLsPassGuard(t *testing.T) {
	acceptCases := []struct {
		name  string
		draft string
		cand  string
	}{
		{
			name:  "trailing slash added to bare host",
			draft: "Please check https://example.com before the release review.",
			cand:  "Could you check https://example.com/ before the release review?",
		},
		{
			name:  "trailing slash removed from path",
			draft: "Please check https://example.com/docs/ before the release review.",
			cand:  "Could you check https://example.com/docs before the release review?",
		},
		{
			name:  "scheme and host case normalized with trailing slash",
			draft: "Please check HTTPS://Example.COM/Docs/ReleaseNotes before Friday.",
			cand:  "Could you check https://example.com/Docs/ReleaseNotes/ before Friday?",
		},
		{
			name:  "parenthesized URL escaped for Markdown link",
			draft: "Reference background at https://en.wikipedia.org/wiki/Go_(programming_language) before the sync.",
			cand:  "Background reference: [Go](https://en.wikipedia.org/wiki/Go_%28programming_language%29) before the sync.",
		},
		{
			name:  "parenthesized URL kept verbatim inside Markdown link",
			draft: "Reference background at https://en.wikipedia.org/wiki/Go_(programming_language).",
			cand:  "Background reference: [Go](https://en.wikipedia.org/wiki/Go_(programming_language)).",
		},
		{
			name:  "Markdown-escaped draft URL rendered with raw balanced parens",
			draft: "Background reference: [Go](https://en.wikipedia.org/wiki/Go_%28programming_language%29).",
			cand:  "Reference background at https://en.wikipedia.org/wiki/Go_(programming_language) before the sync.",
		},
		{
			name:  "parenthesized URL wrapped in outer prose parens with trailing punctuation",
			draft: "Reference background (see https://en.wikipedia.org/wiki/Go_(programming_language).) before the sync.",
			cand:  "Background reference: [Go](https://en.wikipedia.org/wiki/Go_%28programming_language%29/).",
		},
	}
	for _, tc := range acceptCases {
		t.Run(tc.name, func(t *testing.T) {
			comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.cand, "m", 10, 10), nil
			}})
			res := comp.Compose(context.Background(), externalMessage(tc.draft), ContextPack{})
			if !res.Composed() {
				t.Fatalf("equivalent URL %q should pass guard: reason=%s guards=%v", tc.cand, res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
			}
		})
	}

	rejectCases := []struct {
		name  string
		draft string
		cand  string
	}{
		{
			name:  "bare host mutated with extra path segment",
			draft: "Please check https://example.com before the release review.",
			cand:  "Could you check https://example.com/evil before the release review?",
		},
		{
			name:  "parenthesized URL truncated before paren suffix",
			draft: "Reference background at https://en.wikipedia.org/wiki/Go_(programming_language).",
			cand:  "Reference background at https://en.wikipedia.org/wiki/Go_.",
		},
		{
			name:  "parenthesized URL mutated inside parens",
			draft: "Reference background at https://en.wikipedia.org/wiki/Go_(programming_language).",
			cand:  "Reference background at [Go](https://en.wikipedia.org/wiki/Go_%28game%29).",
		},
		{
			name:  "path case mutated",
			draft: "Please check https://example.com/Docs/ReleaseNotes before Friday.",
			cand:  "Please check https://example.com/docs/releasenotes before Friday.",
		},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.cand, "m", 10, 10), nil
			}})
			res := comp.Compose(context.Background(), externalMessage(tc.draft), ContextPack{})
			if res.Composed() {
				t.Fatalf("mutated URL %q must not be accepted", tc.cand)
			}
			if res.Outcome().FallbackReason() != FallbackGuard {
				t.Fatalf("reason=%s want %s", res.Outcome().FallbackReason(), FallbackGuard)
			}
		})
	}
}
