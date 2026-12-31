package memorybridge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr"
)

const (
	// BriefOK means a provider answered and the sanitized result is returned.
	BriefOK = "ok"
	// BriefDisabled means no capable provider is installed, enabled or known.
	BriefDisabled = "disabled"
	// BriefDegraded means the provider failed or returned an unsupported mode/status;
	// the caller shows an empty card rather than failing the conversation.
	BriefDegraded = "degraded"
)

const (
	briefMaxForkBytes = 240
	briefMaxBytes     = 1536
	briefBudgetMS     = 4000
	briefAnalogyMost  = 2
)

// Brief reads one topic's current fork from the selected memory source. The
// grant and every returned analogy are checked again at read time; provider
// errors become an empty disabled/degraded outcome, never a chat failure.
func (s *Service) Brief(ctx context.Context, grant SpaceGrant, fork string) (wire.MemoryTensionBriefResult, string, error) {
	var zero wire.MemoryTensionBriefResult
	if !grant.valid || !s.spaceAllowed(ctx, grant.space) {
		return zero, BriefDisabled, ErrSpaceDenied
	}
	fork = oneLine(fork, briefMaxForkBytes)
	if utf8.RuneCountInString(fork) < 4 {
		return zero, BriefDisabled, ErrInvalidFork
	}
	callerScene := grant.callerScene
	if !callerScene.Valid() {
		callerScene = wire.MemoryCallerSceneWorkSpace
	}
	p := wire.MemoryTensionBriefParams{
		SessionID:           wire.MemoryBriefSessionID(sessionCoordinate(grant.conversationID)),
		Trigger:             wire.MemoryTensionTriggerTopicOpen,
		Domain:              wire.MemoryBriefDomain(grant.domain),
		Space:               grant.space,
		IsOwnerPrivateSpace: grant.ownerPrivate,
		CallerScene:         callerScene,
		CurrentFork:         fork,
		MaxBytes:            briefMaxBytes,
		BudgetMs:            briefBudgetMS,
	}
	provider := s.provider()
	if provider == nil {
		return zero, BriefDisabled, nil
	}
	result, err := provider.MemoryTensionBrief(ctx, "", p)
	if err != nil {
		switch {
		case errors.Is(err, extmgr.ErrMemoryProviderMissing),
			errors.Is(err, extmgr.ErrMemoryMethodUndeclared),
			errors.Is(err, extmgr.ErrMemoryMethodUnknown):
			return zero, BriefDisabled, nil
		default:
			s.logf("memory tension brief unavailable: %v", err)
			return zero, BriefDegraded, nil
		}
	}

	switch result.Mode {
	case "off":
		result.Analogies = nil
		refreshBriefBytes(&result)
		return result, BriefDisabled, nil
	case "shadow", "on":
		// Known modes keep their analogies; the product surface decides whether
		// shadow content is shown. The platform still applies source ACL below.
	default:
		result.Analogies = nil
		refreshBriefBytes(&result)
		return result, BriefDegraded, nil
	}

	switch result.Status {
	case wire.MemoryTensionBriefStatusOk,
		wire.MemoryTensionBriefStatusNoAnalogy,
		wire.MemoryTensionBriefStatusShadowEmpty,
		wire.MemoryTensionBriefStatusDegraded:
	default:
		// A future status is not a license to render unknown analogy content.
		result.Analogies = nil
		refreshBriefBytes(&result)
		return result, BriefDegraded, nil
	}
	if result.Status != wire.MemoryTensionBriefStatusOk {
		result.Analogies = nil
		refreshBriefBytes(&result)
		return result, BriefOK, nil
	}

	kept := make([]wire.MemoryTensionBriefAnalogy, 0, min(len(result.Analogies), briefAnalogyMost))
	for _, analogy := range result.Analogies {
		if strings.TrimSpace(analogy.MismatchRisk) == "" {
			continue
		}
		// Reject whitespace-padded origin space slugs so a provider cannot evade
		// exact-slug SpaceHidden or SourceAuthorizer checks.
		if analogy.OriginSpace != strings.TrimSpace(analogy.OriginSpace) {
			continue
		}
		originDomain, ok := effectiveDomain(analogy.OriginSpace, analogy.OriginDomain)
		if !ok {
			continue
		}
		if !s.spaceAllowed(ctx, analogy.OriginSpace) {
			continue
		}
		if (analogy.LifePersonalOnly || originDomain == "life") && !grant.ownerPrivate {
			continue
		}
		// Source handles are opaque. An analogy stays only when a registered
		// authorizer verifies every handle; no prefix is guessed here.
		if !s.sourcesAllowed(ctx, analogy.OriginSpace, analogy.SourceRefs) {
			continue
		}
		kept = append(kept, analogy)
		if len(kept) == briefAnalogyMost {
			break
		}
	}
	result.Analogies = kept
	if len(kept) == 0 {
		result.Status = wire.MemoryTensionBriefStatusNoAnalogy
		if strings.TrimSpace(result.NoAnalogyReason) == "" {
			result.NoAnalogyReason = "no_authorized_analogy"
		}
	}
	refreshBriefBytes(&result)
	return result, BriefOK, nil
}

func refreshBriefBytes(result *wire.MemoryTensionBriefResult) {
	// Two passes let the reported digit count settle after replacing Bytes.
	for range 2 {
		raw, err := json.Marshal(result)
		if err != nil {
			return
		}
		result.Bytes = len(raw)
	}
}
