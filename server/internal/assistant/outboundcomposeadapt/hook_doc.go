// hook_doc.go implements the enforced/shadow document route: the proposal-brief
// outboundhook provider produces a Decision Brief candidate, Core re-validates
// the brief body through the authoritative doc guards and re-assembles the
// canonical envelope. Provider annotations such as
// brief.referenced_doc_stale are mapped to the localized document hint while
// the Core account+scope ledger remains the authoritative stale count (I6).

package outboundcomposeadapt

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// hookDocStaleCode is the provider annotation that flags a document referenced
// from the draft as stale. It is a stable closed code owned by the
// proposal-brief extension.
const hookDocStaleCode = "brief.referenced_doc_stale"

// composeDocBriefViaHook asks the document provider for a candidate and screens
// it through Core's doc airlock. It always returns a DocBriefResult whose
// FinalDoc is byte-for-byte rawBody on any failure. The legacy Core doc engine
// is never invoked on this route.
func (c *Component) composeDocBriefViaHook(
	ctx context.Context,
	mode outboundcompose.Mode,
	env visiblewrite.Envelope,
	req DocBriefRequest,
	pack outboundcompose.ContextPack,
	precheck outboundcompose.DocPrecheckReport,
) outboundcompose.DocBriefResult {
	// The caller guarantees c.docBrief is non-nil. A nil hook is the
	// test/embedding seam that keeps the historical direct generator path.
	if c == nil || c.hook == nil {
		return c.docBrief.ComposeDecisionBrief(
			ctx, env, req.operation, req.rawBody, pack, precheck,
			outboundcompose.WithDocBriefMode(mode),
			outboundcompose.WithDocBriefTitle(req.docTitle),
			outboundcompose.WithDocBriefVerbatim(req.verbatim),
			outboundcompose.WithDocBriefUserEdited(req.userEdited),
		)
	}

	// One-time idempotent model compatibility bridge (see mode_bridge.go).
	c.runModeBridge(ctx)

	scope := req.privacyScope
	if !scope.Valid() {
		scope = visiblewrite.PrivacyExternalShared
	}
	prep := visiblewrite.PrepareEnvelope(env)
	wireReq := outboundhookwire.PrepareRequest{
		Surface:      outboundhookwire.SurfaceDocument,
		Purpose:      hookDocPurpose(req),
		Channel:      outboundhookwire.ChannelDocument,
		Origin:       hookEnforceOrigin(req.origin),
		Audience:     outboundhookwire.AudienceExecutive,
		PrivacyScope: hookPrivacyScope(scope),
		// The document provider needs the real body to run its link/precheck
		// analysis; Core re-validates and re-assembles afterward.
		Text:  req.rawBody,
		Ask:   strings.TrimSpace(req.ask),
		Slots: hookEnforceSlots(prep.SlotTable()),
		Lang:  "",
	}

	results := c.hook.EnforcePrepare(ctx, wireReq)
	providerCodes := make([]string, 0)
	var candidate *outboundhookwire.PrepareResult
	for i := range results {
		// The doc result carries one body-free signal channel: both legal
		// annotations (e.g. brief.referenced_doc_stale) and guard codes are
		// surfaced as HookCodes for hint mapping. They are never merged into
		// Core's canonical telemetry guard codes inside AdoptHookBrief.
		anns, codes := classifyHookSignals(results[i].Annotations, results[i].GuardCodes)
		for _, ann := range anns {
			providerCodes = append(providerCodes, ann.Code())
		}
		providerCodes = append(providerCodes, codes...)
		if candidate == nil && strings.TrimSpace(results[i].Text) != "" {
			r := results[i]
			candidate = &r
		}
	}
	providerCodes = dedupStrings(providerCodes)

	if len(results) == 0 {
		if c.hook.ProviderCount() == 0 {
			c.logHookClassification("document", "no_provider")
		} else {
			c.logHookClassification("document", "provider_unavailable")
		}
	}

	if candidate == nil {
		if len(results) > 0 {
			c.logHookClassification("document", "empty_candidate")
		}
		return c.docBrief.AdoptHookBrief(
			env, req.operation, req.rawBody, req.docTitle, pack, precheck,
			outboundcompose.NewHookCandidate("", "", ""), mode, providerCodes,
		)
	}

	adoption := c.docBrief.AdoptHookBrief(
		env, req.operation, req.rawBody, req.docTitle, pack, precheck,
		outboundcompose.NewHookCandidate(candidate.Text, candidate.Model, string(candidate.ProviderID)),
		mode, providerCodes,
	)
	if !adoption.Inserted() && mode == outboundcompose.ModeEnforce {
		// The candidate failed the Core doc airlock; AdoptHookBrief already
		// returned the untouched body and emitted anonymous telemetry.
		c.logHookClassification("document", firstDocGuardCode(adoption.Outcome().GuardCodes()))
	}
	return adoption
}

// hookDocPurpose maps the Core proposal intent onto the neutral purpose
// vocabulary. proposal_review is preserved as the open wire value because the
// proposal-brief provider explicitly accepts it; the four closed wire purposes
// cover the rest.
func hookDocPurpose(req DocBriefRequest) outboundhookwire.Purpose {
	if req.purpose == visiblewrite.PurposeProposalReview {
		return outboundhookwire.Purpose("proposal_review")
	}
	if req.purpose.Valid() {
		return HookPurpose(req.purpose.String())
	}
	return outboundhookwire.PurposeReview
}

// hookReferencesStaleDoc reports whether any provider annotation flags a
// referenced stale document. It is a purely structural code check.
func hookReferencesStaleDoc(results []outboundhookwire.PrepareResult) bool {
	for _, res := range results {
		for _, ann := range res.Annotations {
			if sanitizeHookCode(ann.Code) == hookDocStaleCode {
				return true
			}
		}
	}
	return false
}

// prepareDocStaleAnnotations runs a bounded shadow-budget document prepare for
// link-staleness annotations only. The request uses PurposeInform so the
// proposal-brief engine skips model composition; only deterministic precheck
// and ledger annotations are produced. Fail-open: any fault yields no signal.
func (c *Component) prepareDocStaleAnnotations(ctx context.Context, text string, scope visiblewrite.PrivacyScope) []outboundhookwire.PrepareResult {
	if c == nil || c.hook == nil || strings.TrimSpace(text) == "" {
		return nil
	}
	return c.hook.runPrepare(ctx, outboundhookwire.PrepareRequest{
		Surface:      outboundhookwire.SurfaceDocument,
		Purpose:      outboundhookwire.PurposeInform,
		Channel:      outboundhookwire.ChannelDocument,
		Origin:       outboundhookwire.OriginMain,
		Audience:     outboundhookwire.AudienceExecutive,
		PrivacyScope: hookPrivacyScope(scope),
		Text:         text,
	})
}

func firstDocGuardCode(codes []string) string {
	for _, code := range codes {
		if c := sanitizeHookCode(code); c != "" {
			return c
		}
	}
	return "doc_guard_rejected"
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
