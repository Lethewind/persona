package outboundcompose

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// HookCandidate is one candidate returned by a domain-neutral outboundhook
// provider. Core treats provider text as untrusted: it is re-screened through the
// exact same authoritative visiblewrite airlock as a Core-generated candidate
// before adoption. Provider identity and model are anonymous metadata only.
type HookCandidate struct {
	text       string
	modelID    string
	providerID string
}

// NewHookCandidate builds an immutable HookCandidate.
func NewHookCandidate(text, modelID, providerID string) HookCandidate {
	return HookCandidate{
		text:       strings.TrimSpace(text),
		modelID:    strings.TrimSpace(modelID),
		providerID: strings.TrimSpace(providerID),
	}
}

func (c HookCandidate) Text() string       { return c.text }
func (c HookCandidate) ModelID() string    { return c.modelID }
func (c HookCandidate) ProviderID() string { return c.providerID }

// HookAdoption is Core's authoritative verdict for one hook candidate.
//
// Adopted is true only when the candidate passes every airlock stage; Result is
// then the composed ComposeResult (rendered text + outcome). When Adopted is
// false, Result carries the deterministic baseline ComposeResult and RejectCode
// is a closed, anonymous classification safe for logs (never candidate body).
type HookAdoption struct {
	result     ComposeResult
	adopted    bool
	rejectCode string
}

func (a HookAdoption) Adopted() bool         { return a.adopted }
func (a HookAdoption) Result() ComposeResult { return a.result }
func (a HookAdoption) RejectCode() string    { return a.rejectCode }

// AdoptHookCandidate runs the authoritative post-generation guard sequence over
// a provider candidate without invoking the model, breaker or dedup. It mirrors
// composeUncached's guard tail exactly (fence/invisible rejection,
// ValidateComposedOutput, RenderSlots, retention, length budget, residual
// dialect and Group Review) and emits one anonymous ComposeOutcome.
//
// Any failure returns the deterministic baseline-shaped result; callers fail
// open to the original draft and never fall back to the legacy Core engine.
func (c *Composer) AdoptHookCandidate(env visiblewrite.Envelope, pack ContextPack, candidate HookCandidate, mode Mode) HookAdoption {
	start := c.now()
	if !mode.Valid() {
		mode = ModeEnforce
	}
	prep := visiblewrite.PrepareEnvelope(env)
	pack = pack.bindForTarget(env.Scope(), env.Target().AccountScope())
	register := effectiveAudienceRegister(env, pack)
	draftRunes := utf8.RuneCountInString(strings.TrimSpace(normalizeLF(prep.BaselineBody())))
	stratum := ClassifyLengthStratum(prep.BaselineBody())
	inputDialectCount := len(pack.DialectHits())
	groupReviewReq := GroupReviewRequired(env, pack)

	modelID := SanitizeModelID(candidate.modelID)
	if modelID == "" {
		modelID = SanitizeModelID(candidate.providerID)
	}

	buildOutcome := func(kind OutcomeKind, reason FallbackReason, outputText string, outDialect int, guardDiags []visiblewrite.Diagnostic, gr GroupReviewReport) ComposeOutcome {
		now := c.now()
		latency := now.Sub(start).Milliseconds()
		if latency < 0 {
			latency = 0
		}
		outRunes := utf8.RuneCountInString(strings.TrimSpace(normalizeLF(outputText)))
		return ComposeOutcome{
			mode:                       mode,
			channel:                    env.Channel(),
			origin:                     env.Origin(),
			audienceRegister:           register,
			kind:                       kind,
			fallbackReason:             reason,
			lengthStratum:              stratum,
			actionHash:                 HashAnonymous16(env.ActionID()),
			accountScopeHash:           HashAnonymous16(env.Target().AccountScope()),
			targetScopeHash:            HashAnonymous16(env.Scope().String()),
			modelID:                    modelID,
			latencyMs:                  latency,
			draftRunes:                 draftRunes,
			outputRunes:                outRunes,
			lengthRatioBP:              computeLengthRatioBP(draftRunes, outRunes),
			snippetCount:               len(pack.Snippets()),
			filteredSnippetCount:       pack.FilteredSnippetCount(),
			inputDialectCount:          inputDialectCount,
			outputDialectCount:         outDialect,
			coldStart:                  pack.ColdStart(),
			dialectResidual:            outDialect > 0,
			circuitOpen:                false,
			groupReviewApplied:         gr.Required(),
			groupReviewMissingDecision: gr.MissingDecisionAsk(),
			guardCodes:                 closedGuardCodes(guardDiags),
			recordedAt:                 formatRecordedAt(now),
		}
	}
	emit := func(res ComposeResult) ComposeResult {
		if c.sink != nil {
			c.sink.RecordComposeOutcome(res.outcome)
		}
		return res
	}
	baseline := func(kind OutcomeKind, reason FallbackReason, guardDiags []visiblewrite.Diagnostic, rejectCode string) HookAdoption {
		gr := EvaluateGroupReview(prep.BaselineBody(), env, pack)
		out := buildOutcome(kind, reason, prep.BaselineBody(), inputDialectCount, guardDiags, gr)
		res := ComposeResult{
			finalText:          prep.BaselineBody(),
			baselineBody:       prep.BaselineBody(),
			prepared:           prep,
			composed:           false,
			usedBaseline:       true,
			dialectResidual:    inputDialectCount > 0,
			outputDialectCount: inputDialectCount,
			groupReview:        gr,
			outcome:            out,
		}
		return HookAdoption{result: emit(res), adopted: false, rejectCode: rejectCode}
	}

	candidateText := strings.TrimSpace(normalizeLF(candidate.text))
	if candidateText == "" {
		return baseline(OutcomeFallbackError, FallbackEmptyOutput, nil, "empty_candidate")
	}

	// Reject newly wrapped fenced code blocks not present in draft.
	if !containsFencedCodeBlock(prep.NormalizedDraft()) && containsFencedCodeBlock(candidateText) {
		diags := []visiblewrite.Diagnostic{visiblewrite.NewDiagnostic(visiblewrite.DiagRawNativeTag, "fence", "unexpected fenced code block in composed output")}
		return baseline(OutcomeFallbackGuard, FallbackGuard, diags, firstRejectCode(diags, "unexpected_code_fence"))
	}

	// Reject newly introduced invisible BiDi/zero-width format runes or C0 controls.
	if hasDisallowedInvisibleOrControl(prep.NormalizedDraft(), candidateText) {
		diags := []visiblewrite.Diagnostic{visiblewrite.NewDiagnostic(visiblewrite.DiagInvisibleControlChars, "output", "disallowed invisible or control rune in composed output")}
		return baseline(OutcomeFallbackGuard, FallbackGuard, diags, firstRejectCode(diags, "invisible_control_chars"))
	}

	// Deterministic Integrity Guard (visiblewrite): slots, raw <at>, audience runs, URLs/@mentions.
	val := visiblewrite.ValidateComposedOutput(
		prep.SlotTable(),
		prep.NormalizedDraft(),
		candidateText,
		register,
		pack.AllowedSnippetTexts(),
		env.Policy().Format(),
	)
	if !val.Valid() {
		return baseline(OutcomeFallbackGuard, FallbackGuard, val.Diagnostics(), firstRejectCode(val.Diagnostics(), "visiblewrite_guard_failed"))
	}

	// Single-pass slot expansion before post-expansion retention and length checks.
	rendered, renderVal := visiblewrite.RenderSlots(prep.SlotTable(), env.Policy().Format(), candidateText)
	if !renderVal.Valid() {
		return baseline(OutcomeFallbackGuard, FallbackGuard, renderVal.Diagnostics(), firstRejectCode(renderVal.Diagnostics(), "slot_render_failed"))
	}

	// Prevent silent mention/link drops, abnormal slot repetition, dropped draft URLs.
	if retentionDiags := validateSlotAndLinkRetention(prep, env.Policy().Format(), candidateText, rendered); len(retentionDiags) > 0 {
		return baseline(OutcomeFallbackGuard, FallbackGuard, retentionDiags, firstRejectCode(retentionDiags, "slot_retention_failed"))
	}

	// Post-expansion length budget with the same cold-start / group-review allowance.
	if visiblewrite.ExceedsLengthBudget(prep.BaselineBody(), rendered, pack.ColdStart() || groupReviewReq) {
		return baseline(OutcomeFallbackLengthBudget, FallbackLengthBudget, nil, "length_budget_exceeded")
	}

	// Non-blocking fail-open dialect residual and Group Review evaluation.
	residualHits := pack.DetectResidualDialect(candidateText)
	outDialectCount := len(residualHits)
	gr := EvaluateGroupReview(rendered, env, pack)
	outcome := buildOutcome(OutcomeComposed, FallbackNone, rendered, outDialectCount, nil, gr)
	res := ComposeResult{
		finalText:          rendered,
		composedBody:       candidateText,
		baselineBody:       prep.BaselineBody(),
		prepared:           prep,
		composed:           true,
		usedBaseline:       false,
		dialectResidual:    outDialectCount > 0,
		outputDialectCount: outDialectCount,
		groupReview:        gr,
		outcome:            outcome,
	}
	return HookAdoption{result: emit(res), adopted: true, rejectCode: ""}
}

// firstRejectCode returns the first closed diagnostic code when available, else
// the supplied fallback. It never includes diagnostic messages or candidate text.
func firstRejectCode(diags []visiblewrite.Diagnostic, fallback string) string {
	for _, d := range diags {
		if code := strings.TrimSpace(d.Code().String()); code != "" {
			return code
		}
	}
	return fallback
}

// SafeSlotLabel exposes the package-internal sanitized slot label for adapters
// building neutral wire slot metadata. It returns only a bounded display label;
// callers must still prefer structural kinds and never send raw target keys.
func SafeSlotLabel(slot visiblewrite.Slot) string {
	return safeSlotLabel(slot)
}

// HookBaseline builds and emits the deterministic baseline ComposeResult for a
// hook route that produced no adoptable candidate (no provider, timeout, error,
// panic, or empty fan-out). It never invokes the model. The returned text is
// exactly prep.BaselineBody(); callers freeze it through the same baseline
// freezer as every other fail-open path.
func (c *Composer) HookBaseline(env visiblewrite.Envelope, pack ContextPack, mode Mode, kind OutcomeKind, reason FallbackReason) ComposeResult {
	start := c.now()
	if !mode.Valid() {
		mode = ModeEnforce
	}
	prep := visiblewrite.PrepareEnvelope(env)
	pack = pack.bindForTarget(env.Scope(), env.Target().AccountScope())
	register := effectiveAudienceRegister(env, pack)
	draftRunes := utf8.RuneCountInString(strings.TrimSpace(normalizeLF(prep.BaselineBody())))
	stratum := ClassifyLengthStratum(prep.BaselineBody())
	inputDialectCount := len(pack.DialectHits())
	gr := EvaluateGroupReview(prep.BaselineBody(), env, pack)
	now := c.now()
	latency := now.Sub(start).Milliseconds()
	if latency < 0 {
		latency = 0
	}
	out := ComposeOutcome{
		mode:                       mode,
		channel:                    env.Channel(),
		origin:                     env.Origin(),
		audienceRegister:           register,
		kind:                       kind,
		fallbackReason:             reason,
		lengthStratum:              stratum,
		actionHash:                 HashAnonymous16(env.ActionID()),
		accountScopeHash:           HashAnonymous16(env.Target().AccountScope()),
		targetScopeHash:            HashAnonymous16(env.Scope().String()),
		latencyMs:                  latency,
		draftRunes:                 draftRunes,
		outputRunes:                draftRunes,
		lengthRatioBP:              computeLengthRatioBP(draftRunes, draftRunes),
		snippetCount:               len(pack.Snippets()),
		filteredSnippetCount:       pack.FilteredSnippetCount(),
		inputDialectCount:          inputDialectCount,
		outputDialectCount:         inputDialectCount,
		coldStart:                  pack.ColdStart(),
		dialectResidual:            inputDialectCount > 0,
		groupReviewApplied:         gr.Required(),
		groupReviewMissingDecision: gr.MissingDecisionAsk(),
		recordedAt:                 formatRecordedAt(now),
	}
	res := ComposeResult{
		finalText:          prep.BaselineBody(),
		baselineBody:       prep.BaselineBody(),
		prepared:           prep,
		composed:           false,
		usedBaseline:       true,
		dialectResidual:    inputDialectCount > 0,
		outputDialectCount: inputDialectCount,
		groupReview:        gr,
		outcome:            out,
	}
	if c.sink != nil {
		c.sink.RecordComposeOutcome(out)
	}
	return res
}
