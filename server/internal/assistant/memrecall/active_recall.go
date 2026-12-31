package memrecall

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
)

// EnvMemoryActiveRecall independently enables or disables active
// decisions_query(query=...) memory.recall passthrough. An explicit non-empty
// value overrides EnvMemoryRecall so operators can kill-switch active recall
// immediately without disabling automatic turn recall; when unset or blank,
// active recall follows EnvMemoryRecall.
const EnvMemoryActiveRecall = "PERSONA_MEMORY_ACTIVE_RECALL"

const (
	// ActiveRecallMaxBytes caps active decisions_query(query=...) memory.recall output.
	ActiveRecallMaxBytes = UnifiedRecallTurnOpenMaxBytes
	// ActiveRecallMaxItems caps the items returned by one active decisions_query(query=...) call.
	ActiveRecallMaxItems = 3
	// ActiveRecallProjectsMost matches the memory.recall schema maxItems ceiling for projects.
	ActiveRecallProjectsMost = 16
	// ActiveRecallTimeout relaxes explicit tool-call recall beyond the 250ms first-token cap.
	ActiveRecallTimeout = 2 * time.Second
	// ActiveRecallQueryBytesMost matches the wire protocol query byte ceiling.
	ActiveRecallQueryBytesMost = unifiedRecallQueryBytesMost

	// ActiveRecallOmittedUnsupported reports that active recall is disabled or no extension supports memory.recall.
	ActiveRecallOmittedUnsupported = "recall_unsupported"
	// ActiveRecallOmittedTimeout reports that the active memory.recall RPC timed out.
	ActiveRecallOmittedTimeout = "recall_timeout"
	// ActiveRecallOmittedError reports that the active memory.recall RPC returned an error.
	ActiveRecallOmittedError = "recall_error"
)

// RecallProviderCaller is optionally implemented by RecallCaller values (such
// as extmgr.Manager) that report the authenticated extension ID answering
// memory.recall so delivery journals attribute items to the verified provider.
type RecallProviderCaller interface {
	MemoryRecallWithProvider(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, string, error)
}

// ActiveRecallEnabled reports whether explicit decisions_query(query=...)
// memory.recall is enabled. An explicit non-empty EnvMemoryActiveRecall takes
// precedence ("1"/"true"/"on"/"yes" enables; "0"/"false" or any other non-empty
// value disables immediately as a kill switch). When unset or blank, it follows
// MemoryRecallEnabled(getenv).
func ActiveRecallEnabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	if raw := strings.TrimSpace(getenv(EnvMemoryActiveRecall)); raw != "" {
		return memorycontrols.RecallSwitchOn(raw)
	}
	return MemoryRecallEnabled(getenv)
}

// ActiveRecallInput holds the verified session context and explicit query
// parameters for one decisions_query(query=...) memory.recall call.
type ActiveRecallInput struct {
	enabled         bool
	sessionID       wire.MemoryBriefSessionID
	query           string
	projects        []string
	ownership       SpaceOwnership
	requestedDomain string
	maxBytes        int
	maxItems        int
	timeout         time.Duration
	itemAllowed     func(context.Context, string, wire.MemoryRecallItemID) bool
}

// NewActiveRecallInput constructs an ActiveRecallInput for explicit keyword recall.
func NewActiveRecallInput(enabled bool, sessionID wire.MemoryBriefSessionID, query string, ownership SpaceOwnership) ActiveRecallInput {
	return ActiveRecallInput{
		enabled:   enabled,
		sessionID: sessionID,
		query:     query,
		ownership: ownership,
	}
}

func (in ActiveRecallInput) WithProjects(v []string) ActiveRecallInput {
	in.projects = slices.Clone(v)
	return in
}
func (in ActiveRecallInput) WithDomain(v string) ActiveRecallInput {
	in.requestedDomain = v
	return in
}
func (in ActiveRecallInput) WithMaxBytes(v int) ActiveRecallInput {
	in.maxBytes = v
	return in
}
func (in ActiveRecallInput) WithMaxItems(v int) ActiveRecallInput {
	in.maxItems = v
	return in
}
func (in ActiveRecallInput) WithTimeout(v time.Duration) ActiveRecallInput {
	in.timeout = v
	return in
}

// WithItemAllowed attaches a server-side item admission predicate evaluated
// with the authenticated recall provider ID and item ID before rendering,
// item/byte budgeting, deduplication, or ledger accounting.
func (in ActiveRecallInput) WithItemAllowed(fn func(context.Context, string, wire.MemoryRecallItemID) bool) ActiveRecallInput {
	in.itemAllowed = fn
	return in
}

// ActiveRecallItem is one accepted memory item returned by ExecuteActiveRecall.
type ActiveRecallItem struct {
	id   string
	text string
}

func (it ActiveRecallItem) ID() string   { return it.id }
func (it ActiveRecallItem) Text() string { return it.text }

// ActiveRecallOutcome reports the bounded items, the authenticated provider
// extension ID, and any explicit omission reason produced by an active
// decisions_query(query=...) recall call.
type ActiveRecallOutcome struct {
	items     []ActiveRecallItem
	extension string
	omitted   string
	called    bool
}

func (o ActiveRecallOutcome) Items() []ActiveRecallItem { return slices.Clone(o.items) }
func (o ActiveRecallOutcome) Extension() string         { return o.extension }
func (o ActiveRecallOutcome) Omitted() string           { return o.omitted }
func (o ActiveRecallOutcome) Called() bool              { return o.called }

// MergeRecallProjects merges session-bound projects with an optional explicit
// project argument, normalizing via NormalizeProject while preserving order,
// removing duplicates, and capping the result at ActiveRecallProjectsMost (16).
func MergeRecallProjects(sessionProjects []string, explicitProject string) []string {
	var out []string
	seen := make(map[string]bool, min(ActiveRecallProjectsMost, len(sessionProjects)+1))
	add := func(raw string) {
		if len(out) >= ActiveRecallProjectsMost {
			return
		}
		slug := NormalizeProject(raw)
		if slug == "" || seen[slug] {
			return
		}
		seen[slug] = true
		out = append(out, slug)
	}
	for _, p := range sessionProjects {
		add(p)
	}
	add(explicitProject)
	return out
}

func narrowActiveRecallDomain(ownership SpaceOwnership, requestedDomain string) (wire.MemoryBriefDomain, wire.MemoryCallerScene, []string, bool, bool) {
	callerScene := ResolveCallerScene(ownership)
	authTiers := sceneuse.NormalizeAuthorizedTiers(callerScene, ownership.authorizedTiers)
	if callerScene != wire.MemoryCallerSceneThirdPartyExt && (!ownership.ownerPersonal || ownership.guest || ownership.visitor || ownership.outward) {
		return "", callerScene, nil, false, false
	}
	baseDomain, ok := ResolveRecallDomainFor(ownership)
	if !ok {
		return "", callerScene, nil, false, false
	}
	isPrivate := IsOwnerPrivateSpace(ownership)
	req := strings.ToLower(strings.TrimSpace(requestedDomain))
	switch req {
	case "":
		return baseDomain, callerScene, authTiers, isPrivate, true
	case "health":
		if !sceneuse.AllowMemoryInScene(sceneuse.MemoryPrivacyOwnerHealth(), callerScene, string(baseDomain), authTiers, false) {
			return "", callerScene, nil, false, false
		}
		return wire.MemoryBriefDomainHealth, callerScene, authTiers, isPrivate, true
	case "life":
		if !sceneuse.AllowMemoryInScene(sceneuse.MemoryPrivacyOwnerLife(), callerScene, string(baseDomain), authTiers, false) {
			return "", callerScene, nil, false, false
		}
		return wire.MemoryBriefDomainLife, callerScene, authTiers, isPrivate, true
	case "work":
		if baseDomain == wire.MemoryBriefDomainLife || baseDomain == wire.MemoryBriefDomainHealth {
			return "", callerScene, nil, false, false
		}
		return wire.MemoryBriefDomainWork, callerScene, authTiers, false, true
	case "general":
		return wire.MemoryBriefDomainGeneral, callerScene, authTiers, false, true
	default:
		return "", callerScene, nil, false, false
	}
}

func recallItemAllowedForSceneDomain(
	it wire.MemoryRecallItem,
	callerScene wire.MemoryCallerScene,
	callerSpace string,
	effectiveDomain string,
	explicitDomain string,
	authorizedTiers []string,
) bool {
	if !recallItemAllowedForScene(it, callerScene, callerSpace, effectiveDomain, authorizedTiers) {
		return false
	}
	req := strings.ToLower(strings.TrimSpace(explicitDomain))
	if req == "" {
		return true
	}
	dom := strings.ToLower(strings.TrimSpace(string(it.Domain)))
	switch req {
	case "general":
		return !classifyRecallItemPrivacy(it).IsSensitive() && (dom == "" || dom == "general")
	case "work":
		return dom == "" || dom == "general" || dom == "work"
	case "life":
		return dom == "" || dom == "general" || isLifeOrPersonalTag(dom)
	case "health":
		return dom == "" || dom == "general" || dom == "health"
	default:
		return false
	}
}

// ExecuteActiveRecall invokes read-only memory.recall(trigger="turn_open") for
// explicit decisions_query(query=...) calls with a relaxed tool-call timeout,
// strict visibility narrowing, bidirectional TurnRecallLedger deduplication,
// and explicit failure reason codes (never falling back to legacy entries).
func ExecuteActiveRecall(
	ctx context.Context,
	caller RecallCaller,
	ledger *TurnRecallLedger,
	in ActiveRecallInput,
	isUnsupported func(error) bool,
	norm func(string) string,
) ActiveRecallOutcome {
	query := TruncateUTF8Bytes(strings.TrimSpace(in.query), ActiveRecallQueryBytesMost)
	if query == "" {
		return ActiveRecallOutcome{}
	}
	projects := MergeRecallProjects(in.projects, "")
	ownership := in.ownership.withProjects(projects)
	domain, callerScene, authTiers, isPrivate, allowed := narrowActiveRecallDomain(ownership, in.requestedDomain)
	if !allowed {
		return ActiveRecallOutcome{}
	}
	if !in.enabled || caller == nil {
		return ActiveRecallOutcome{omitted: ActiveRecallOmittedUnsupported}
	}

	maxBytes := ActiveRecallMaxBytes
	if in.maxBytes > 0 && in.maxBytes < maxBytes {
		maxBytes = in.maxBytes
	}
	maxItems := ActiveRecallMaxItems
	if in.maxItems > 0 && in.maxItems < maxItems {
		maxItems = in.maxItems
	}
	timeout := ActiveRecallTimeout
	if in.timeout > 0 {
		timeout = in.timeout
	}
	budgetMS := int(timeout / time.Millisecond)
	if budgetMS < 1 {
		budgetMS = 1
	}

	session := strings.TrimSpace(string(in.sessionID))
	excludeIDs := ledger.ActiveRecallExcludeIDs(session)

	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	params := wire.MemoryRecallParams{
		SessionID:           in.sessionID,
		Trigger:             wire.MemoryRecallTriggerTurnOpen,
		Domain:              domain,
		Space:               strings.TrimSpace(in.ownership.space),
		IsOwnerPrivateSpace: isPrivate,
		CallerScene:         callerScene,
		AuthorizedTiers:     authTiers,
		Projects:            projects,
		Query:               query,
		ExcludeIds:          excludeIDs,
		MaxBytes:            maxBytes,
		BudgetMs:            budgetMS,
	}

	var (
		res   wire.MemoryRecallResult
		extID string
		err   error
	)
	if pc, ok := caller.(RecallProviderCaller); ok {
		res, extID, err = pc.MemoryRecallWithProvider(callCtx, "", params)
	} else {
		res, err = caller.MemoryRecall(callCtx, "", params)
	}
	if err != nil {
		switch {
		case isUnsupported != nil && isUnsupported(err):
			return ActiveRecallOutcome{omitted: ActiveRecallOmittedUnsupported, called: true}
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(callCtx.Err(), context.DeadlineExceeded):
			return ActiveRecallOutcome{omitted: ActiveRecallOmittedTimeout, called: true}
		default:
			return ActiveRecallOutcome{omitted: ActiveRecallOmittedError, called: true}
		}
	}

	source := strings.TrimSpace(extID)
	callerSpace := strings.TrimSpace(in.ownership.space)
	candidates := res.Items
	if in.itemAllowed != nil && len(candidates) > 0 {
		filtered := make([]wire.MemoryRecallItem, 0, len(candidates))
		for _, it := range candidates {
			if !recallItemAllowedForSceneDomain(it, callerScene, callerSpace, string(domain), in.requestedDomain, authTiers) {
				continue
			}
			if !in.itemAllowed(callCtx, source, it.ID) {
				continue
			}
			filtered = append(filtered, it)
		}
		candidates = filtered
	}
	items := ledger.selectAndCommitActiveRecallForSceneSpace(session, candidates, callerScene, callerSpace, string(domain), in.requestedDomain, authTiers, maxItems, maxBytes, norm)
	return ActiveRecallOutcome{items: items, extension: source, called: true}
}
