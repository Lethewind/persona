package memrecall

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
)

// EnvMemoryRecall enables platform-side memory.recall passthrough on turn_open,
// phase_shift and local tool_error paths. Default is off so operators can run
// before/after comparisons and disable immediately if manager CPU or live heap
// regresses.
const EnvMemoryRecall = "PERSONA_MEMORY_RECALL"

const (
	// UnifiedRecallTurnOpenMaxBytes caps turn_open dynamic recall output.
	UnifiedRecallTurnOpenMaxBytes = 1400
	// UnifiedRecallPhaseShiftMaxBytes caps incremental phase_shift recall output.
	UnifiedRecallPhaseShiftMaxBytes = 600
	// UnifiedRecallTurnOpenTimeout keeps turn_open strictly non-blocking for TTFT.
	UnifiedRecallTurnOpenTimeout = 250 * time.Millisecond
	// UnifiedRecallPhaseShiftTimeout keeps subsequent turns strictly non-blocking for TTFT.
	UnifiedRecallPhaseShiftTimeout = 250 * time.Millisecond
	// unifiedRecallQueryBytesMost matches the wire protocol query ceiling.
	unifiedRecallQueryBytesMost = 1024
	// unifiedRecallEntryIDPrefix mirrors memoryapp.ExtensionEntryIDPrefix so
	// standing and recall deduplication keys align without a package cycle.
	unifiedRecallEntryIDPrefix = "memory-extension:"
)

// Canonical coarse task types passed through verbatim to memory.recall. The
// platform applies no allowlist and performs no keyword classification: any
// caller-supplied task type is forwarded untouched (empty when unspecified)
// and the extension decides whether and what to recall.
const (
	TaskTypeIncidentDebug    wire.MemoryRecallTaskType = "incident_debug"
	TaskTypeSolutionDesign   wire.MemoryRecallTaskType = "solution_design"
	TaskTypeBuildAndShip     wire.MemoryRecallTaskType = "build_and_ship"
	TaskTypeProblemDiscovery wire.MemoryRecallTaskType = "problem_discovery"
	TaskTypeCrossPartyCoord  wire.MemoryRecallTaskType = "cross_party_coord"
	TaskTypeOpenDeliberation wire.MemoryRecallTaskType = "open_deliberation"
	TaskTypeReviewAndRetro   wire.MemoryRecallTaskType = "review_and_retro"
	TaskTypePersonalAffair   wire.MemoryRecallTaskType = "personal_affair"
)

// RecallCaller is the minimal read-only RPC surface satisfied by extmgr.Manager.
type RecallCaller interface {
	MemoryRecall(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, error)
}

// MemoryRecallEnabled reports whether getenv(EnvMemoryRecall) enables unified
// memory.recall passthrough. Unset or unrecognized values are off (zero calls).
func MemoryRecallEnabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	return memorycontrols.RecallSwitchOn(getenv(EnvMemoryRecall))
}

// SpaceOwnership captures the verified authorization and space provenance facts
// used to compute caller_scene and is_owner_private_space truthfully.
type SpaceOwnership struct {
	ownerPersonal   bool
	spaceKnown      bool
	guest           bool
	visitor         bool
	background      bool
	supervision     bool
	scheduled       bool
	automated       bool
	outward         bool
	crossSpace      bool
	workScoped      bool
	role            string
	space           string
	domain          string
	callerScene     wire.MemoryCallerScene
	authorizedTiers []string
}

// NewSpaceOwnership builds a conservative SpaceOwnership (all private flags
// default to false).
func NewSpaceOwnership(space, domain string) SpaceOwnership {
	return SpaceOwnership{space: space, domain: domain}
}

func (o SpaceOwnership) WithOwnerPersonal(v bool) SpaceOwnership { o.ownerPersonal = v; return o }
func (o SpaceOwnership) WithSpaceKnown(v bool) SpaceOwnership    { o.spaceKnown = v; return o }
func (o SpaceOwnership) WithGuest(v bool) SpaceOwnership         { o.guest = v; return o }
func (o SpaceOwnership) WithVisitor(v bool) SpaceOwnership       { o.visitor = v; return o }
func (o SpaceOwnership) WithBackground(v bool) SpaceOwnership    { o.background = v; return o }
func (o SpaceOwnership) WithSupervision(v bool) SpaceOwnership   { o.supervision = v; return o }
func (o SpaceOwnership) WithScheduled(v bool) SpaceOwnership     { o.scheduled = v; return o }
func (o SpaceOwnership) WithAutomated(v bool) SpaceOwnership     { o.automated = v; return o }
func (o SpaceOwnership) WithOutward(v bool) SpaceOwnership       { o.outward = v; return o }
func (o SpaceOwnership) WithCrossSpace(v bool) SpaceOwnership    { o.crossSpace = v; return o }
func (o SpaceOwnership) WithWorkScope(v bool) SpaceOwnership     { o.workScoped = v; return o }
func (o SpaceOwnership) WithRole(v string) SpaceOwnership        { o.role = v; return o }
func (o SpaceOwnership) WithCallerScene(v wire.MemoryCallerScene) SpaceOwnership {
	o.callerScene = v
	return o
}
func (o SpaceOwnership) WithAuthorizedTiers(v []string) SpaceOwnership {
	o.authorizedTiers = slices.Clone(v)
	return o
}

func isLifeOrPersonalTag(v string) bool {
	return v == "life" || v == "personal"
}

func hasSpaceDomainMismatch(space, domain string) bool {
	if space == "health" && domain != "" && domain != "health" {
		return true
	}
	if isLifeOrPersonalTag(space) && domain == "health" {
		return true
	}
	return false
}

func isExplicitLifeSpace(space, domain string) bool {
	if space == "health" || domain == "health" || domain == "work" || domain == "workspace" {
		return false
	}
	return isLifeOrPersonalTag(domain)
}

func isExplicitHealthSpace(space, domain string) bool {
	if hasSpaceDomainMismatch(space, domain) || domain == "work" || domain == "workspace" {
		return false
	}
	if domain == "health" {
		return true
	}
	return space == "health" && domain == ""
}

func (o SpaceOwnership) isVerifiedOwnerSession() bool {
	return o.ownerPersonal && o.spaceKnown && !o.guest && !o.visitor &&
		!o.background && !o.supervision && !o.scheduled && !o.automated &&
		!o.outward && !o.crossSpace
}

func (o SpaceOwnership) isVerifiedOwnerLifeSpace() bool {
	if !o.isVerifiedOwnerSession() {
		return false
	}
	space := strings.ToLower(strings.TrimSpace(o.space))
	domain := strings.ToLower(strings.TrimSpace(o.domain))
	role := strings.ToLower(strings.TrimSpace(o.role))
	if role == "worker" || role == "background" {
		return false
	}
	return isExplicitLifeSpace(space, domain)
}

func (o SpaceOwnership) isVerifiedOwnerHealthSpace() bool {
	if !o.isVerifiedOwnerSession() {
		return false
	}
	space := strings.ToLower(strings.TrimSpace(o.space))
	domain := strings.ToLower(strings.TrimSpace(o.domain))
	role := strings.ToLower(strings.TrimSpace(o.role))
	if role == "worker" || role == "background" {
		return false
	}
	return isExplicitHealthSpace(space, domain)
}

func (o SpaceOwnership) isVerifiedOwnerLeader() bool {
	if !o.isVerifiedOwnerSession() || o.workScoped {
		return false
	}
	space := strings.ToLower(strings.TrimSpace(o.space))
	domain := strings.ToLower(strings.TrimSpace(o.domain))
	role := strings.ToLower(strings.TrimSpace(o.role))
	return space == "" && (domain == "" || domain == "general") && role == "leader"
}

func (o SpaceOwnership) skipUnifiedRecall() bool {
	if o.background || o.supervision || o.scheduled || o.automated {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(o.role), "background")
}

func (o SpaceOwnership) withProjects(projects []string) SpaceOwnership {
	if o.isVerifiedOwnerLifeSpace() || o.isVerifiedOwnerHealthSpace() || o.isVerifiedOwnerLeader() {
		return o
	}
	for _, p := range projects {
		if strings.TrimSpace(p) != "" {
			o.workScoped = true
			return o
		}
	}
	return o
}

// ResolveCallerScene derives the authoritative non-empty wire.MemoryCallerScene
// from verified session ownership. Unrecognized or ambiguous contexts always
// fail closed to wire.MemoryCallerSceneWorkSpace.
func ResolveCallerScene(in SpaceOwnership) wire.MemoryCallerScene {
	if in.outward {
		return wire.MemoryCallerSceneOutward
	}
	if in.callerScene != "" {
		norm := wire.MemoryCallerScene(strings.ToLower(strings.TrimSpace(string(in.callerScene))))
		if !norm.Valid() {
			return wire.MemoryCallerSceneWorkSpace
		}
		switch norm {
		case wire.MemoryCallerSceneOutward, wire.MemoryCallerSceneLockscreenPush,
			wire.MemoryCallerSceneThirdPartyExt, wire.MemoryCallerSceneDevAgentHandoff,
			wire.MemoryCallerSceneWorkSpace:
			return norm
		}
	}
	role := strings.ToLower(strings.TrimSpace(in.role))
	if role == "worker" {
		return wire.MemoryCallerSceneDevAgentHandoff
	}
	if !in.isVerifiedOwnerSession() || in.workScoped || role == "background" {
		return wire.MemoryCallerSceneWorkSpace
	}
	space := strings.ToLower(strings.TrimSpace(in.space))
	domain := strings.ToLower(strings.TrimSpace(in.domain))
	if domain == "work" || domain == "workspace" || hasSpaceDomainMismatch(space, domain) {
		return wire.MemoryCallerSceneWorkSpace
	}
	if isExplicitLifeSpace(space, domain) || isExplicitHealthSpace(space, domain) {
		return wire.MemoryCallerSceneOwnerPrivateSpace
	}
	if space != "" {
		return wire.MemoryCallerSceneWorkSpace
	}
	switch role {
	case "main":
		return wire.MemoryCallerSceneOwnerMain
	case "leader":
		return wire.MemoryCallerSceneOwnerLeader
	default:
		return wire.MemoryCallerSceneWorkSpace
	}
}

// IsOwnerPrivateSpace returns true when the session is affirmatively verified as
// one of the three owner-private caller scenes (owner_main, owner_leader, or
// owner_private_space). All non-owner, work, handoff, outward, lockscreen,
// third-party, and unknown contexts return false.
func IsOwnerPrivateSpace(in SpaceOwnership) bool {
	switch ResolveCallerScene(in) {
	case wire.MemoryCallerSceneOwnerMain, wire.MemoryCallerSceneOwnerLeader, wire.MemoryCallerSceneOwnerPrivateSpace:
		return true
	default:
		return false
	}
}

// ResolveRecallDomain resolves the authoritative recall domain for a space,
// failing closed for unknown future domains.
func ResolveRecallDomain(space, domain string) (wire.MemoryBriefDomain, bool) {
	return ResolveRecallDomainFor(NewSpaceOwnership(space, domain))
}

// ResolveRecallDomainFor resolves the explicit recall domain from verified
// space, role and project ownership. Verified owner life/health spaces stay in
// their private domain even when bound to projects; verified unspaced owner
// leaders stay in general so owner_leader can recall life/health on demand;
// workspaces, workers and project-bound non-owner sessions resolve explicitly
// to "work".
func ResolveRecallDomainFor(in SpaceOwnership) (wire.MemoryBriefDomain, bool) {
	space := strings.ToLower(strings.TrimSpace(in.space))
	domain := strings.ToLower(strings.TrimSpace(in.domain))
	role := strings.ToLower(strings.TrimSpace(in.role))
	if hasSpaceDomainMismatch(space, domain) {
		return "", false
	}
	if domain == "work" || domain == "workspace" {
		return wire.MemoryBriefDomainWork, true
	}
	callerScene := ResolveCallerScene(in)
	authTiers := sceneuse.NormalizeAuthorizedTiers(callerScene, in.authorizedTiers)
	if isExplicitHealthSpace(space, domain) {
		if in.isVerifiedOwnerHealthSpace() && !in.workScoped {
			return wire.MemoryBriefDomainHealth, true
		}
		if callerScene == wire.MemoryCallerSceneThirdPartyExt && slices.Contains(authTiers, "health") {
			return wire.MemoryBriefDomainHealth, true
		}
		return "", false
	}
	if isExplicitLifeSpace(space, domain) {
		if in.isVerifiedOwnerLifeSpace() && !in.workScoped {
			return wire.MemoryBriefDomainLife, true
		}
		if callerScene == wire.MemoryCallerSceneThirdPartyExt && slices.Contains(authTiers, "life") {
			return wire.MemoryBriefDomainLife, true
		}
		if role == "worker" || in.workScoped {
			return wire.MemoryBriefDomainWork, true
		}
		return "", false
	}
	if role == "worker" || in.workScoped {
		return wire.MemoryBriefDomainWork, true
	}
	if role == "leader" {
		if space != "" {
			return wire.MemoryBriefDomainWork, true
		}
		if in.isVerifiedOwnerLeader() {
			return wire.MemoryBriefDomainGeneral, true
		}
		return wire.MemoryBriefDomainWork, true
	}
	if space != "" {
		return wire.MemoryBriefDomainWork, true
	}
	if domain == "" || domain == "general" {
		return wire.MemoryBriefDomainGeneral, true
	}
	return "", false
}

func hasSubstantiveQuery(query string) bool {
	if query == "" || strings.HasPrefix(query, "/") {
		return false
	}
	for _, r := range query {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// UnifiedRecallInput holds the platform-resolved request context for one
// turn_open or phase_shift recall attempt.
type UnifiedRecallInput struct {
	enabled     bool
	sessionID   wire.MemoryBriefSessionID
	query       string
	taskType    wire.MemoryRecallTaskType
	projects    []string
	ownership   SpaceOwnership
	maxBytes    int
	timeout     time.Duration
	itemAllowed func(context.Context, string, wire.MemoryRecallItemID) bool
}

// NewUnifiedRecallInput constructs a UnifiedRecallInput for turn_open or
// phase_shift recall.
func NewUnifiedRecallInput(enabled bool, sessionID wire.MemoryBriefSessionID, query string, ownership SpaceOwnership) UnifiedRecallInput {
	return UnifiedRecallInput{
		enabled:   enabled,
		sessionID: sessionID,
		query:     query,
		ownership: ownership,
	}
}

func (in UnifiedRecallInput) WithTaskType(v wire.MemoryRecallTaskType) UnifiedRecallInput {
	in.taskType = v
	return in
}
func (in UnifiedRecallInput) WithProjects(v []string) UnifiedRecallInput { in.projects = v; return in }
func (in UnifiedRecallInput) WithMaxBytes(v int) UnifiedRecallInput      { in.maxBytes = v; return in }
func (in UnifiedRecallInput) WithTimeout(v time.Duration) UnifiedRecallInput {
	in.timeout = v
	return in
}

// WithItemAllowed attaches a server-side item admission predicate evaluated
// with the authenticated recall provider ID and item ID before rendering,
// byte budgeting, deduplication, or ledger accounting.
func (in UnifiedRecallInput) WithItemAllowed(fn func(context.Context, string, wire.MemoryRecallItemID) bool) UnifiedRecallInput {
	in.itemAllowed = fn
	return in
}

// UnifiedRecallOutcome reports the bounded rendered lines and whether the
// caller should fall back to legacy memory.entries assembly.
type UnifiedRecallOutcome struct {
	lines          []string
	itemIDs        []wire.MemoryRecallItemID
	trigger        wire.MemoryRecallTrigger
	taskType       wire.MemoryRecallTaskType
	called         bool
	fallbackLegacy bool
	degraded       bool
}

func (o UnifiedRecallOutcome) Lines() []string                     { return o.lines }
func (o UnifiedRecallOutcome) ItemIDs() []wire.MemoryRecallItemID  { return o.itemIDs }
func (o UnifiedRecallOutcome) Trigger() wire.MemoryRecallTrigger   { return o.trigger }
func (o UnifiedRecallOutcome) TaskType() wire.MemoryRecallTaskType { return o.taskType }
func (o UnifiedRecallOutcome) Called() bool                        { return o.called }
func (o UnifiedRecallOutcome) FallbackLegacy() bool                { return o.fallbackLegacy }
func (o UnifiedRecallOutcome) Degraded() bool                      { return o.degraded }

// SuppressLegacy reports whether unified memory.recall ran and returned
// normally (including returning 0 items), so callers must not backfill
// per-turn context from legacy entity, scene/batch, or body-match channels.
func (o UnifiedRecallOutcome) SuppressLegacy() bool { return o.called && !o.fallbackLegacy }

// ExecuteUnifiedRecall invokes read-only memory.recall for turn_open or
// phase_shift turns with strict timeout fail-open, truthful ownership flags,
// full task_type passthrough, standing-memory deduplication and dynamic byte
// capping.
func ExecuteUnifiedRecall(
	ctx context.Context,
	caller RecallCaller,
	ledger *TurnRecallLedger,
	dedup *TurnDedup,
	in UnifiedRecallInput,
	isUnsupported func(error) bool,
	norm func(string) string,
) UnifiedRecallOutcome {
	if !in.enabled || caller == nil {
		return UnifiedRecallOutcome{fallbackLegacy: true}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if in.ownership.skipUnifiedRecall() {
		return UnifiedRecallOutcome{}
	}
	query := strings.TrimSpace(in.query)
	if !hasSubstantiveQuery(query) {
		return UnifiedRecallOutcome{}
	}
	ownership := in.ownership.withProjects(in.projects)
	domain, ok := ResolveRecallDomainFor(ownership)
	if !ok {
		return UnifiedRecallOutcome{}
	}
	taskType := wire.MemoryRecallTaskType(strings.TrimSpace(string(in.taskType)))
	session := strings.TrimSpace(string(in.sessionID))
	trigger, excludeIDs := ledger.PlanUnifiedRecall(session)

	maxBytes := UnifiedRecallTurnOpenMaxBytes
	timeout := UnifiedRecallTurnOpenTimeout
	if trigger == wire.MemoryRecallTriggerPhaseShift {
		maxBytes = UnifiedRecallPhaseShiftMaxBytes
		timeout = UnifiedRecallPhaseShiftTimeout
	}
	if in.maxBytes > 0 && in.maxBytes < maxBytes {
		maxBytes = in.maxBytes
	}
	if in.timeout > 0 {
		timeout = in.timeout
	}
	callerScene := ResolveCallerScene(ownership)
	authTiers := sceneuse.NormalizeAuthorizedTiers(callerScene, ownership.authorizedTiers)
	isPrivate := IsOwnerPrivateSpace(ownership)

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	params := wire.MemoryRecallParams{
		SessionID:           in.sessionID,
		Trigger:             trigger,
		Domain:              domain,
		Space:               strings.TrimSpace(in.ownership.space),
		IsOwnerPrivateSpace: isPrivate,
		CallerScene:         callerScene,
		AuthorizedTiers:     authTiers,
		Projects:            slices.Clone(in.projects),
		Query:               TruncateUTF8Bytes(query, unifiedRecallQueryBytesMost),
		TaskType:            taskType,
		ExcludeIds:          excludeIDs,
		MaxBytes:            maxBytes,
		BudgetMs:            int(timeout / time.Millisecond),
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
		if isUnsupported != nil && isUnsupported(err) {
			return UnifiedRecallOutcome{trigger: trigger, taskType: taskType, called: true, fallbackLegacy: true}
		}
		return UnifiedRecallOutcome{trigger: trigger, taskType: taskType, called: true, fallbackLegacy: true, degraded: true}
	}

	lines, acceptedIDs := selectUnifiedRecallLines(callCtx, res.Items, strings.TrimSpace(extID), callerScene, strings.TrimSpace(in.ownership.space), string(domain), authTiers, maxBytes, dedup, norm, in.itemAllowed)
	ledger.CommitUnifiedRecall(session, acceptedIDs)
	return UnifiedRecallOutcome{
		lines:    lines,
		itemIDs:  acceptedIDs,
		trigger:  trigger,
		taskType: taskType,
		called:   true,
		degraded: res.Degraded,
	}
}

func selectUnifiedRecallLines(
	ctx context.Context,
	items []wire.MemoryRecallItem,
	source string,
	callerScene wire.MemoryCallerScene,
	callerSpace string,
	requestedDomain string,
	authorizedTiers []string,
	maxBytes int,
	dedup *TurnDedup,
	norm func(string) string,
	itemAllowed func(context.Context, string, wire.MemoryRecallItemID) bool,
) ([]string, []wire.MemoryRecallItemID) {
	if len(items) == 0 || maxBytes <= 0 {
		return nil, nil
	}
	if norm == nil {
		norm = func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
	}
	var lines []string
	var ids []wire.MemoryRecallItemID
	remaining := maxBytes
	seenLine := make(map[string]bool, len(items))
	for _, it := range items {
		if !recallItemAllowedForScene(it, callerScene, callerSpace, requestedDomain, authorizedTiers) {
			continue
		}
		if itemAllowed != nil && !itemAllowed(ctx, source, it.ID) {
			continue
		}
		line := formatRecallItemLine(it)
		if line == "" {
			continue
		}
		key := norm(line)
		rawID := strings.TrimSpace(string(it.ID))
		prefixedID := unifiedRecallEntryIDPrefix + rawID
		if key == "" || seenLine[key] || dedup.Has(rawID, key) || dedup.Has(prefixedID, key) {
			continue
		}
		if len(line) > remaining {
			continue
		}
		seenLine[key] = true
		remaining -= len(line)
		dedup.Add(rawID, key)
		dedup.Add(prefixedID, key)
		lines = append(lines, line)
		if it.ID != "" {
			ids = append(ids, it.ID)
		}
	}
	return lines, ids
}

func classifyRecallItemPrivacy(it wire.MemoryRecallItem) sceneuse.MemoryPrivacy {
	privacy := sceneuse.ClassifyMemoryPrivacy(string(it.Domain), nil, it.OriginSpace, it.Subjects)
	if privacy.IsWorkOrGeneral() && strings.Contains(strings.ToLower(string(it.SubKind)), "private") {
		return sceneuse.MemoryPrivacyOwnerLife()
	}
	return privacy
}

func recallItemAllowedForScene(
	it wire.MemoryRecallItem,
	callerScene wire.MemoryCallerScene,
	callerSpace string,
	requestedDomain string,
	authorizedTiers []string,
) bool {
	if it.Status != wire.MemoryRecallItemStatusActive || it.Standing {
		return false
	}
	privacy := classifyRecallItemPrivacy(it)
	if sceneuse.AllowMemoryInScene(privacy, callerScene, requestedDomain, authorizedTiers, false) {
		return true
	}
	// Mirror memoryapp.Scene.allowTrackOrConfirmedCategory: in work_space, allow
	// reading back non-health items from the exact same space when their domain
	// matches the requested domain (so unset life-like space slugs resolved to
	// "work" by the Hub never self-filter their own memories). Health, portrait,
	// private subkinds, cross-space items, cross-domain items, and high-risk
	// scenes stay strictly blocked.
	if sceneuse.NormalizeCallerScene(callerScene) != wire.MemoryCallerSceneWorkSpace || privacy.IsHealth() {
		return false
	}
	sp := strings.TrimSpace(callerSpace)
	if sp == "" || strings.TrimSpace(it.OriginSpace) != sp {
		return false
	}
	if strings.Contains(strings.ToLower(string(it.SubKind)), "private") {
		return false
	}
	for _, subj := range it.Subjects {
		low := strings.ToLower(strings.TrimSpace(subj))
		if low == "track:health" || low == "track:portrait" {
			return false
		}
	}
	itemDom := strings.ToLower(strings.TrimSpace(string(it.Domain)))
	reqDom := strings.ToLower(strings.TrimSpace(requestedDomain))
	switch reqDom {
	case "work", "workspace":
		return itemDom == "" || itemDom == "general" || itemDom == "work"
	default:
		return itemDom == "" || itemDom == "general" || itemDom == reqDom
	}
}

func formatRecallItemLine(it wire.MemoryRecallItem) string {
	text := collapseSingleLine(it.Text)
	if text == "" {
		text = collapseSingleLine(it.DoInstead)
	}
	return text
}

func collapseSingleLine(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// TruncateUTF8Bytes trims s to at most maxBytes UTF-8 bytes without splitting a
// multi-byte rune.
func TruncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimSpace(s[:n])
}
