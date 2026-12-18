package outboundcompose

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// AdoptHookBrief screens a proposal-brief provider candidate through Core's
// authoritative Decision Brief guards and re-assembles the canonical envelope.
//
// The bundled extension may return either a bare brief body or its own assembled
// envelope (marker + brief + separator + a trimmed copy of the raw document).
// Core never trusts that suffix: it extracts the brief portion, validates that
// through validateDocBriefCandidate, and re-assembles
//
//	DocBriefMarker + "\n" + brief + "\n\n---\n\n" + rawBody
//
// so rawBody stays byte-for-byte authoritative. On any guard failure or empty
// candidate the result is the untouched rawBody with Inserted()==false.
//
// providerCodes are the provider's legal annotation/guard codes (already
// classified by the adapter); they are carried on the result for hint mapping
// but never merged into Core's canonical telemetry guard codes.
func (g *DocBriefGenerator) AdoptHookBrief(
	env visiblewrite.Envelope,
	op DocOperation,
	rawBody, docTitle string,
	pack ContextPack,
	precheck DocPrecheckReport,
	candidate HookCandidate,
	mode Mode,
	providerCodes []string,
) DocBriefResult {
	start := g.nowTime()
	if !mode.Valid() {
		mode = ModeEnforce
	}
	pack = pack.bindForTarget(env.Scope(), env.Target().AccountScope())
	if strings.TrimSpace(docTitle) == "" {
		docTitle = extractDocFirstHeadingTitle(rawBody)
	}
	docRunes := utf8.RuneCountInString(strings.TrimSpace(normalizeLF(rawBody)))
	precheckCodes := precheck.Codes()
	_, truncated := BuildDocBriefExcerpt(rawBody, DocBriefMaxInputRunes)

	makeOutcome := func(kind OutcomeKind, reason FallbackReason, modelID string, briefRunes int, inserted, circuitOpen bool, guardCodes []string) DocBriefOutcome {
		now := g.nowTime()
		latency := now.Sub(start).Milliseconds()
		if latency < 0 {
			latency = 0
		}
		return DocBriefOutcome{
			mode:             mode,
			operation:        op,
			kind:             kind,
			fallbackReason:   reason,
			actionHash:       HashAnonymous16(env.ActionID()),
			accountScopeHash: HashAnonymous16(strings.ToLower(strings.TrimSpace(env.Target().AccountScope()))),
			targetScopeHash:  HashAnonymous16(env.Scope().String()),
			modelID:          SanitizeModelID(candidate.modelID),
			latencyMs:        latency,
			docRunes:         docRunes,
			briefRunes:       briefRunes,
			truncated:        truncated,
			inserted:         inserted,
			circuitOpen:      circuitOpen,
			precheckCodes:    precheckCodes,
			guardCodes:       guardCodes,
			recordedAt:       formatRecordedAt(now),
		}
	}
	emit := func(res DocBriefResult) DocBriefResult {
		if g != nil && g.sink != nil {
			g.sink.RecordDocBriefOutcome(res.outcome)
		}
		return res
	}
	untouched := func(kind OutcomeKind, reason FallbackReason, guardCodes []string) DocBriefResult {
		return emit(DocBriefResult{
			finalDoc:  rawBody,
			inserted:  false,
			precheck:  precheck,
			outcome:   makeOutcome(kind, reason, candidate.modelID, 0, false, false, guardCodes),
			hookCodes: append([]string(nil), providerCodes...),
		})
	}

	providerText := strings.TrimSpace(normalizeLF(candidate.text))
	if providerText == "" {
		return untouched(OutcomeFallbackError, FallbackEmptyOutput, nil)
	}

	brief, extractCode := extractHookBriefBody(providerText, rawBody)
	if extractCode != "" {
		return untouched(OutcomeFallbackGuard, FallbackGuard, []string{extractCode})
	}
	if strings.TrimSpace(brief) == "" {
		return untouched(OutcomeFallbackError, FallbackEmptyOutput, nil)
	}

	guardCodes, isLengthErr := validateDocBriefCandidate(env, rawBody, docTitle, brief, pack, precheck)
	if len(guardCodes) > 0 {
		if isLengthErr {
			return untouched(OutcomeFallbackLengthBudget, FallbackLengthBudget, guardCodes)
		}
		return untouched(OutcomeFallbackGuard, FallbackGuard, guardCodes)
	}

	briefRunes := utf8.RuneCountInString(brief)
	if mode == ModeShadow {
		return emit(DocBriefResult{
			finalDoc:  rawBody,
			briefText: brief,
			inserted:  false,
			precheck:  precheck,
			outcome:   makeOutcome(OutcomeComposed, FallbackNone, candidate.modelID, briefRunes, false, false, nil),
			hookCodes: append([]string(nil), providerCodes...),
		})
	}

	finalDoc := DocBriefMarker + "\n" + brief + "\n\n---\n\n" + rawBody
	return emit(DocBriefResult{
		finalDoc:  finalDoc,
		briefText: brief,
		inserted:  true,
		precheck:  precheck,
		outcome:   makeOutcome(OutcomeComposed, FallbackNone, candidate.modelID, briefRunes, true, false, nil),
		hookCodes: append([]string(nil), providerCodes...),
	})
}

// extractHookBriefBody separates the brief portion from a provider candidate.
// It returns the bare brief body and an empty code on success; a non-empty code
// denotes an envelope-shape violation the caller should reject anonymously.
func extractHookBriefBody(providerText, rawBody string) (string, string) {
	if !strings.Contains(providerText, DocBriefMarker) {
		// Bare brief candidate.
		return providerText, ""
	}
	// A marker anywhere other than the very start is forged/embedded spoofing.
	if !strings.HasPrefix(providerText, DocBriefMarker) {
		return "", "embedded_brief_marker"
	}
	afterMarker := strings.TrimPrefix(providerText, DocBriefMarker)
	afterMarker = strings.TrimPrefix(afterMarker, "\n")

	sep := "\n\n---\n\n"
	normalizedRaw := strings.TrimSpace(normalizeLF(rawBody))

	// Prefer the separator whose suffix matches the authoritative raw body.
	for _, idx := range allStringIndices(afterMarker, sep) {
		brief := afterMarker[:idx]
		suffix := afterMarker[idx+len(sep):]
		if strings.TrimSpace(normalizeLF(suffix)) == normalizedRaw {
			return strings.TrimSpace(brief), ""
		}
	}
	// Fall back to the first separator; Core re-assembles the canonical suffix
	// anyway, so a mismatched provider suffix is discarded rather than trusted.
	if idx := strings.Index(afterMarker, sep); idx >= 0 {
		return strings.TrimSpace(afterMarker[:idx]), ""
	}
	// Marker with no separator: treat the remainder as the brief. The marker has
	// already been removed so the brief validator sees no marker token.
	return strings.TrimSpace(afterMarker), ""
}

func allStringIndices(s, sep string) []int {
	var out []int
	start := 0
	for {
		idx := strings.Index(s[start:], sep)
		if idx < 0 {
			return out
		}
		pos := start + idx
		out = append(out, pos)
		start = pos + len(sep)
	}
}
