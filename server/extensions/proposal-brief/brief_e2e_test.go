package proposalbrief

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// validTestBrief is a model answer that passes every lightweight post-guard:
// banner + exactly four titled sections, decision structure cues in section 3,
// and a rune count inside [300, 1150].
func validTestBrief() string {
	return `## Decision Brief

### Problem
Reviewers approve migrating the document brief engine from Core into this extension. The engine is tightly coupled to Core today; the move shrinks Core while preserving the deterministic prechecks, bounded ledger and fail-open behavior. The main risk is a preparation regression, so the work stays behind the shadow hook and Core keeps its implementation.

### Status & Done
The four precheck rules, anonymous ledger, normalization vectors and prompts are migrated with tests. The extension builds standalone and through the bundled root, and routing tests pass. Model wiring and e2e coverage remain.

### Pending Decisions
- Question: return an enveloped candidate now or stay in shadow?
- Options: shadow for one release, or enforce after review.
- Recommendation: ship shadow first, then enforce after stable guard rates.
- Rationale: the Core airlock remains the authoritative validator.
- Cost of Wrong Choice: early enforce could prepend rejected briefs.

### Sections you can skip
The appendix holds normalization tables and ledger notes; the test rule trace is detail.`
}

func testProposalBody() string {
	return "This proposal tracks rollout ticket 1002317 and moves the brief engine out of Core.\n\n" +
		"## Background\n\n" +
		"The current implementation is large and coupled to Core internals. The extension boundary uses only the public SDK.\n\n" +
		"## Decisions\n\n" +
		"The team should approve the migration plan and the models permission scope.\n\n" +
		"## Appendix\n\n" +
		"Normalization vectors and ledger capacity notes."
}

func startBriefHost(t *testing.T) *exttest.Host {
	t.Helper()
	return exttest.Start(t, Manifest, exttest.Serve(t, Program()))
}

func callPrepare(t *testing.T, h *exttest.Host, p wire.OutboundPrepareParams) wire.OutboundPrepareResult {
	t.Helper()
	var out wire.OutboundPrepareResult
	if err := h.Call("outbound.prepare", p, &out); err != nil {
		t.Fatalf("outbound.prepare failed open must not error: %v", err)
	}
	return out
}

func TestE2EPrepareComposesBriefThroughMockHub(t *testing.T) {
	host := startBriefHost(t)

	var gotParams wire.ModelCompleteParams
	host.Answer("model.complete", func(raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &gotParams); err != nil {
			return nil, err
		}
		return wire.ModelCompleteResult{Text: validTestBrief(), Model: "mock-model-1"}, nil
	})

	out := callPrepare(t, host, wire.OutboundPrepareParams{
		Surface: "document", Purpose: "review", Channel: "doc",
		Audience: "executive", Text: testProposalBody(), Ask: "Approve the migration",
	})

	if out.Model != "mock-model-1" {
		t.Fatalf("model = %q, want mock-model-1", out.Model)
	}
	if !strings.HasPrefix(out.Text, docBriefMarker) {
		t.Fatalf("candidate must start with the brief marker, got prefix %q", firstRunes(out.Text, 40))
	}
	if !strings.Contains(out.Text, "---") || !strings.HasSuffix(out.Text, "Normalization vectors and ledger capacity notes.") {
		t.Fatal("envelope must contain the separator and the untouched body")
	}
	if !strings.Contains(out.Text, validTestBrief()) {
		t.Fatal("envelope must contain the validated brief verbatim")
	}

	// Deterministic skeleton + engine annotations both survive the model path.
	var foundBareID, foundObjective bool
	for _, a := range out.Annotations {
		if a.Code == "bare_id_in_background" {
			foundBareID = true
		}
		if a.Code == "brief.objective_missing" {
			foundObjective = true
		}
	}
	if !foundBareID {
		t.Fatalf("expected bare_id_in_background annotation, got %+v", out.Annotations)
	}
	if foundObjective {
		t.Fatal("an explicit ask must not produce objective_missing")
	}
	if !containsCode(out.GuardCodes, "bare_id_in_background") {
		t.Fatalf("guard codes = %v, want the deterministic precheck code", out.GuardCodes)
	}

	// The model request carries the bounded temperature and the rendered prompts.
	if gotParams.Temperature == nil || *gotParams.Temperature != docBriefTemperature {
		t.Fatalf("temperature = %v, want %v", gotParams.Temperature, docBriefTemperature)
	}
	if gotParams.MaxTokens != docBriefMaxTokens {
		t.Fatalf("max_tokens = %d, want %d", gotParams.MaxTokens, docBriefMaxTokens)
	}
	if gotParams.Label != "proposal_brief" {
		t.Fatalf("label = %q", gotParams.Label)
	}
	if !strings.Contains(gotParams.System, "Decision Brief") {
		t.Fatal("system prompt not rendered")
	}
	if len(gotParams.Messages) != 1 || !strings.Contains(gotParams.Messages[0].Content, "1002317") {
		t.Fatal("user prompt must carry the bounded document excerpt")
	}
}

func TestE2EPrepareModelFailureFailsOpen(t *testing.T) {
	host := startBriefHost(t)
	host.Answer("model.complete", func(json.RawMessage) (any, error) {
		return nil, errors.New("model provider unavailable")
	})

	out := callPrepare(t, host, wire.OutboundPrepareParams{
		Surface: "document", Purpose: "review", Text: testProposalBody(),
	})
	if strings.Contains(out.Text, docBriefMarker) {
		t.Fatalf("failed model call must not produce an envelope: %q", firstRunes(out.Text, 60))
	}
	if len(out.Annotations) == 0 {
		t.Fatal("deterministic annotations must still be returned on model failure")
	}
	if !containsCode(out.GuardCodes, "bare_id_in_background") {
		t.Fatalf("guard codes = %v must retain deterministic precheck codes", out.GuardCodes)
	}
}

func TestE2EPrepareEmptyModelAnswerFailsOpen(t *testing.T) {
	host := startBriefHost(t)
	host.Answer("model.complete", func(json.RawMessage) (any, error) {
		return wire.ModelCompleteResult{Text: "   "}, nil
	})
	out := callPrepare(t, host, wire.OutboundPrepareParams{
		Surface: "document", Purpose: "signoff", Ask: "Please approve", Text: testProposalBody(),
	})
	if strings.Contains(out.Text, docBriefMarker) {
		t.Fatal("empty model answer must fail open without an envelope")
	}
	if len(out.Annotations) == 0 {
		t.Fatal("precheck annotations must survive an empty model answer")
	}
}

func TestE2EPrepareRejectedCandidateRaisesGuardCode(t *testing.T) {
	host := startBriefHost(t)
	host.Answer("model.complete", func(json.RawMessage) (any, error) {
		return wire.ModelCompleteResult{Text: "## Decision Brief\n\n### Problem\nToo short."}, nil
	})
	out := callPrepare(t, host, wire.OutboundPrepareParams{
		Surface: "document", Purpose: "review", Text: testProposalBody(),
	})
	if strings.Contains(out.Text, docBriefMarker) {
		t.Fatal("a guard-rejected candidate must not be enveloped")
	}
	if !containsCode(out.GuardCodes, "brief_too_short") {
		t.Fatalf("guard codes = %v, want brief_too_short", out.GuardCodes)
	}
}

func TestE2EObserveLedgerFlagsReferencedStaleDocNotCurrentDraft(t *testing.T) {
	host := startBriefHost(t)
	// The stale assertion is deterministic; the model is not needed, so answer
	// with an error to exercise the fail-open path alongside the ledger lookup.
	host.Answer("model.complete", func(json.RawMessage) (any, error) {
		return nil, errors.New("model not configured in test")
	})
	const staleDocURL = "https://team.feishu.cn/docx/doxcnStaleE2E01"
	old := time.Now().Add(-10 * 24 * time.Hour).UTC()
	var raw json.RawMessage
	if err := host.Call("outbound.observe", wire.OutboundObserveParams{
		Surface: "document", Kind: "doc_write", Channel: "doc",
		AccountHash: "acct-hash-anon", DocRef: staleDocURL, Timestamp: old,
	}, &raw); err != nil {
		t.Fatalf("observe: %v", err)
	}

	// The prepared body is a NEW proposal that merely links the old document.
	// The linked doc is stale, but the draft itself must not be reported stale.
	out := callPrepare(t, host, wire.OutboundPrepareParams{
		Surface: "document", Purpose: "review",
		Text: "Our new proposal references the old doc at " + staleDocURL + " for background.",
	})
	if containsCode(out.GuardCodes, "stale_agent_doc_gt_7d") {
		t.Fatalf("a referenced link must not attribute staleness to the current draft: codes=%v", out.GuardCodes)
	}
	var currentStale, referencedStale bool
	for _, a := range out.Annotations {
		if a.Code == "stale_agent_doc_gt_7d" {
			currentStale = true
		}
		if a.Code == "brief.referenced_doc_stale" {
			referencedStale = true
		}
	}
	if currentStale {
		t.Fatalf("current-draft stale annotation must not be emitted for a referenced link: %+v", out.Annotations)
	}
	if !referencedStale {
		t.Fatalf("expected a brief.referenced_doc_stale hint, got %+v", out.Annotations)
	}
}

func TestPrepareWithoutModelCompleterFailsOpen(t *testing.T) {
	h := newBriefHandler()
	// engine.complete is nil: no hub/model configured.
	out, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
		Surface: "document", Purpose: "review", Text: testProposalBody(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.Text, docBriefMarker) {
		t.Fatal("nil completer must never compose")
	}
	if len(out.Annotations) == 0 {
		t.Fatal("deterministic precheck must run without a model")
	}
}

func TestCandidateGuardsRejectInventedURLAndNativeTag(t *testing.T) {
	base := validTestBrief()

	invented := strings.Replace(base,
		"The appendix holds normalization tables and ledger notes; the test rule trace is detail.",
		"See https://invented.example.com/secret for the appendix notes.", 1)
	if codes := validateBriefCandidate(testProposalBody(), "", "", invented, DocPrecheckReport{}); !containsCode(codes, "invented_url") {
		t.Fatalf("invented URL codes = %v, want invented_url", codes)
	}

	tagged := strings.Replace(base,
		"The appendix holds normalization tables and ledger notes; the test rule trace is detail.",
		"Ask <at user_id=\"ou_fake\"> to confirm the appendix notes.", 1)
	if codes := validateBriefCandidate(testProposalBody(), "", "", tagged, DocPrecheckReport{}); !containsCode(codes, "raw_native_tag") {
		t.Fatalf("native tag codes = %v, want raw_native_tag", codes)
	}
}

func TestCandidateGuardAllowsGroundedURL(t *testing.T) {
	body := "Proposal with reference https://team.feishu.cn/docx/doxcnGrounded01 in the body."
	brief := strings.Replace(validTestBrief(),
		"The appendix holds normalization tables and ledger notes; the test rule trace is detail.",
		"Reference https://team.feishu.cn/docx/doxcnGrounded01 is grounded in the source.", 1)
	if codes := validateBriefCandidate(body, "", "", brief, DocPrecheckReport{}); len(codes) != 0 {
		t.Fatalf("grounded URL should pass, got codes %v", codes)
	}
}

func TestCandidateGuardRejectsTruncatedURLPrefixAndAllowsTrailingSlash(t *testing.T) {
	body := "Proposal with reference https://docs.example.org/proposal-123 in the body."
	makeBrief := func(url string) string {
		return strings.Replace(validTestBrief(),
			"The appendix holds normalization tables and ledger notes; the test rule trace is detail.",
			"Reference "+url+" is cited from the source.", 1)
	}

	for _, tc := range []struct {
		name string
		url  string
	}{
		{"truncated host prefix", "https://docs.example.or"},
		{"truncated path prefix", "https://docs.example.org/proposal-1"},
		{"bare origin prefix", "https://docs.example.org"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codes := validateBriefCandidate(body, "", "", makeBrief(tc.url), DocPrecheckReport{})
			if !containsCode(codes, "invented_url") {
				t.Fatalf("truncated URL %q must trigger invented_url, got %v", tc.url, codes)
			}
		})
	}

	t.Run("trailing slash on grounded URL is accepted", func(t *testing.T) {
		codes := validateBriefCandidate(body, "", "", makeBrief("https://docs.example.org/proposal-123/"), DocPrecheckReport{})
		if len(codes) != 0 {
			t.Fatalf("grounded URL with trailing slash should pass, got %v", codes)
		}
	})
}

func containsCode(codes []string, want string) bool {
	for _, c := range codes {
		if c == want {
			return true
		}
	}
	return false
}

func firstRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
