// hook_enforce.go implements the authoritative enforced main route: Core asks
// the domain-neutral outboundhook dispatcher for candidates and screens every
// candidate through the visiblewrite airlock before adoption.
//
// Safety invariants:
//   - A missing dispatcher, zero providers, timeout, error, panic, empty text or
//     airlock rejection always freezes the deterministic original-draft
//     baseline. The legacy Core LLM engine is never consulted on this route, so
//     there is no dual-track drift or duplicate model charge.
//   - Provider text is untrusted and never logged; only a closed classification
//     code is emitted through the host logger.
//   - Wire slot metadata uses the real Core rN ids and structural kinds with a
//     bounded sanitized label; raw mention target ids/keys and URLs never cross
//     the wire.

package outboundcomposeadapt

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// hookCodeMaxRunes bounds a provider-supplied code carried onto the frozen
// result. Codes are machine signals, never prose.
const hookCodeMaxRunes = 80

// composeEnforceViaHook runs the enforced outboundhook route and returns a
// FrozenPublishResult. It is the sole enforce implementation when a hook
// dispatcher is wired; it never falls back to the legacy Core composer.
func (c *Component) composeEnforceViaHook(
	ctx context.Context,
	pendingID string,
	env visiblewrite.Envelope,
	pack outboundcompose.ContextPack,
	req AsyncPublishRequest,
) FrozenPublishResult {
	if c == nil || c.hook == nil || c.composer == nil {
		c.logHookClassification("message", "hook_not_wired")
		return freezeDirectBaseline(pendingID, env)
	}
	// One-time idempotent mode/model compatibility bridge before the first
	// provider call so a legacy outbound.compose model pin is seeded onto the
	// extension purpose slots. Best-effort; never blocks adoption.
	c.runModeBridge(ctx)
	prep := visiblewrite.PrepareEnvelope(env)
	wireReq := buildMessageEnforceRequest(env, prep, req.contextReq)

	results := c.hook.EnforcePrepare(ctx, wireReq)
	if len(results) == 0 {
		if c.hook.ProviderCount() == 0 {
			// Core-only build or extensions disabled: deterministic baseline.
			c.logHookClassification("message", "no_provider")
			res := c.composer.HookBaseline(env, pack, outboundcompose.ModeEnforce,
				outboundcompose.OutcomeSkippedUnconfigured, outboundcompose.FallbackModelUnconfigured)
			return freezePublishResult(pendingID, env, pack, res)
		}
		// Every provider timed out, errored or panicked; the dispatcher already
		// logged the fixed fault class anonymously.
		c.logHookClassification("message", "provider_unavailable")
		res := c.composer.HookBaseline(env, pack, outboundcompose.ModeEnforce,
			outboundcompose.OutcomeFallbackError, outboundcompose.FallbackProviderError)
		return freezePublishResult(pendingID, env, pack, res)
	}

	var rejected outboundcompose.ComposeResult
	haveRejection := false
	var rejectionSignals []HookAnnotation
	var rejectionCodes []string
	for _, res := range results {
		if strings.TrimSpace(res.Text) == "" {
			continue
		}
		anns, codes := classifyHookSignals(res.Annotations, res.GuardCodes)
		adoption := c.composer.AdoptHookCandidate(
			env, pack,
			outboundcompose.NewHookCandidate(res.Text, res.Model, string(res.ProviderID)),
			outboundcompose.ModeEnforce,
		)
		if adoption.Adopted() {
			frozen := freezePublishResult(pendingID, env, pack, adoption.Result())
			frozen.hookAnnotations = anns
			frozen.hookGuardCodes = codes
			return frozen
		}
		c.logHookClassification("message", adoption.RejectCode())
		rejected = adoption.Result()
		haveRejection = true
		rejectionSignals = anns
		rejectionCodes = codes
	}

	// Every non-empty candidate was rejected by the airlock: fail open to the
	// deterministic baseline-shaped result (same baseline text/hash).
	if haveRejection {
		frozen := freezePublishResult(pendingID, env, pack, rejected)
		frozen.hookAnnotations = rejectionSignals
		frozen.hookGuardCodes = rejectionCodes
		return frozen
	}

	c.logHookClassification("message", "empty_candidate")
	baseline := c.composer.HookBaseline(env, pack, outboundcompose.ModeEnforce,
		outboundcompose.OutcomeFallbackError, outboundcompose.FallbackEmptyOutput)
	return freezePublishResult(pendingID, env, pack, baseline)
}

// buildMessageEnforceRequest maps the authoritative Core envelope onto the
// neutral message prepare request using the slotized NormalizedDraft and the
// real SlotTable.
func buildMessageEnforceRequest(
	env visiblewrite.Envelope,
	prep visiblewrite.PreparedWrite,
	ctxReq ContextRequest,
) outboundhookwire.PrepareRequest {
	req := outboundhookwire.PrepareRequest{
		Surface:        outboundhookwire.SurfaceMessage,
		Purpose:        hookEnforcePurpose(env),
		Channel:        HookChannel(env.Channel().String()),
		Origin:         hookEnforceOrigin(env.Origin()),
		Audience:       hookEnforceAudience(env.AudienceRegister()),
		PrivacyScope:   hookPrivacyScope(env.Scope()),
		Text:           prep.NormalizedDraft(),
		Ask:            strings.TrimSpace(env.Ask()),
		IsGroup:        ctxReq.isGroup,
		RecipientCount: ctxReq.recipientCount,
		Slots:          hookEnforceSlots(prep.SlotTable()),
	}
	return req
}

func hookEnforcePurpose(env visiblewrite.Envelope) outboundhookwire.Purpose {
	if intent, ok := env.Intent(); ok && intent.Valid() {
		return HookPurpose(intent.Purpose().String())
	}
	return outboundhookwire.PurposeInform
}

func hookEnforceOrigin(o visiblewrite.Origin) outboundhookwire.Origin {
	switch o {
	case visiblewrite.OriginMain:
		return outboundhookwire.OriginMain
	case visiblewrite.OriginLeader:
		return outboundhookwire.OriginLeader
	case visiblewrite.OriginInboxAgent:
		return outboundhookwire.OriginInboxAgent
	case visiblewrite.OriginDesktop:
		return outboundhookwire.OriginDesktop
	case visiblewrite.OriginAPI:
		return outboundhookwire.OriginAPI
	case visiblewrite.OriginBotGroup:
		return outboundhookwire.OriginBotGroup
	case visiblewrite.OriginNodeCLI:
		return outboundhookwire.OriginNodeCLI
	default:
		return outboundhookwire.OriginMain
	}
}

func hookEnforceAudience(r visiblewrite.AudienceRegister) outboundhookwire.Audience {
	if r == visiblewrite.RegisterEngineer {
		return outboundhookwire.AudienceEngineer
	}
	return outboundhookwire.AudienceExecutive
}

// hookEnforceSlots converts the real rN slot table into neutral metadata. The
// id is the Core placeholder id so the extension can preserve ⟦rN⟧ tokens; the
// label is the same bounded sanitized label the Core prompt uses. Raw mention
// ids/keys and full URLs are never emitted.
func hookEnforceSlots(table visiblewrite.SlotTable) []outboundhookwire.SlotMeta {
	slots := table.Slots()
	if len(slots) == 0 {
		return nil
	}
	out := make([]outboundhookwire.SlotMeta, 0, len(slots))
	for _, slot := range slots {
		if !slot.Authorized() {
			continue
		}
		out = append(out, outboundhookwire.SlotMeta{
			ID:    outboundhookwire.SlotID(slot.ID()),
			Kind:  hookEnforceSlotKind(slot.Kind()),
			Label: outboundcompose.SafeSlotLabel(slot),
		})
	}
	return out
}

func hookEnforceSlotKind(k visiblewrite.SlotKind) outboundhookwire.SlotKind {
	switch k {
	case visiblewrite.SlotMention:
		return outboundhookwire.SlotKindMention
	case visiblewrite.SlotLink:
		return outboundhookwire.SlotKindLink
	case visiblewrite.SlotEntityRef:
		return outboundhookwire.SlotKindEntityRef
	default:
		return outboundhookwire.SlotKindEntityRef
	}
}

// classifyHookSignals projects provider annotations and guard codes onto the
// body-free adapter view, retaining only closed, bounded codes and severities.
func classifyHookSignals(
	anns []outboundhookwire.Annotation,
	codes []string,
) ([]HookAnnotation, []string) {
	outAnns := make([]HookAnnotation, 0, len(anns))
	seenAnn := make(map[string]struct{}, len(anns))
	for _, a := range anns {
		code := sanitizeHookCode(a.Code)
		if code == "" {
			continue
		}
		sev := string(a.Severity)
		if sev != string(outboundhookwire.SeveritySoft) && sev != string(outboundhookwire.SeverityInfo) {
			sev = ""
		}
		key := code + "\x00" + sev
		if _, dup := seenAnn[key]; dup {
			continue
		}
		seenAnn[key] = struct{}{}
		outAnns = append(outAnns, newHookAnnotation(code, sev))
	}
	outCodes := make([]string, 0, len(codes))
	seenCode := make(map[string]struct{}, len(codes))
	for _, c := range codes {
		code := sanitizeHookCode(c)
		if code == "" {
			continue
		}
		if _, dup := seenCode[code]; dup {
			continue
		}
		seenCode[code] = struct{}{}
		outCodes = append(outCodes, code)
	}
	return outAnns, outCodes
}

// sanitizeHookCode accepts only bounded machine-code characters so a
// provider-controlled code cannot carry prose, newlines or log injection.
func sanitizeHookCode(code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return ""
	}
	runes := []rune(code)
	if len(runes) > hookCodeMaxRunes {
		runes = runes[:hookCodeMaxRunes]
	}
	for _, r := range runes {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '-' || r == ':':
		default:
			return ""
		}
	}
	return string(runes)
}

// logHookClassification emits only a fixed scope and a closed classification
// code. It never includes candidate text, provider messages or identifiers.
func (c *Component) logHookClassification(scope, code string) {
	if c == nil || c.host == nil || code == "" {
		return
	}
	c.host.Logf("outbound compose hook %s fail-open: %s", scope, sanitizeHookCode(code))
}
