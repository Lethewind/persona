package memsrc

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// Closed wire enumerations for Contract 2 extended memory.entries fields.
const (
	WireLayerInteractionRule = "interaction_rule"
	WireLayerDomainPrinciple = "domain_principle"
	WireLayerStance          = "stance"
	WireLayerPortrait        = "portrait"
	WireLayerFact            = "fact"

	WireDomainWork    = "work"
	WireDomainLife    = "life"
	WireDomainHealth  = "health"
	WireDomainGeneral = "general"
)

// ValidWireDomain reports whether s is a known Contract 2 domain enum value.
func ValidWireDomain(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case WireDomainWork, WireDomainLife, WireDomainHealth, WireDomainGeneral:
		return true
	default:
		return false
	}
}

// ValidWireLayer reports whether s is a known Contract 2 layer enum value.
func ValidWireLayer(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case WireLayerInteractionRule,
		WireLayerDomainPrinciple,
		WireLayerStance,
		WireLayerPortrait,
		WireLayerFact:
		return true
	default:
		return false
	}
}

// ValidWireEnumToken reports whether s is a syntactically valid forward-compatible
// identifier token (lowercase ASCII letters, digits, '_', '-', '.'; 1..64 bytes).
func ValidWireEnumToken(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

// HasSceneParams reports whether p specifies any Contract 2 scene-filtering parameters.
func (p Params) HasSceneParams() bool {
	return strings.TrimSpace(p.Space) != "" ||
		strings.TrimSpace(p.Domain) != "" ||
		strings.TrimSpace(p.Query) != "" ||
		len(p.Projects) > 0 ||
		len(p.Layers) > 0 ||
		strings.TrimSpace(p.TaskType) != "" ||
		len(p.ToolScopes) > 0 ||
		strings.TrimSpace(p.ErrorSig) != "" ||
		len(p.Kinds) > 0
}

// sceneParamHash returns a deterministic 12-hex-char fingerprint of p's scene-filtering
// parameters so pagination cursors cannot leak across different scenes. Returns ""
// when p carries no scene parameters, preserving legacy cursor bytes unchanged.
func sceneParamHash(p Params) string {
	if !p.HasSceneParams() {
		return ""
	}
	normSlice := func(in []string) []string {
		if len(in) == 0 {
			return nil
		}
		seen := make(map[string]bool, len(in))
		out := make([]string, 0, len(in))
		for _, v := range in {
			v = strings.ToLower(strings.TrimSpace(v))
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
		sort.Strings(out)
		return out
	}
	var b strings.Builder
	b.WriteString("sp=")
	b.WriteString(strings.ToLower(strings.TrimSpace(p.Space)))
	b.WriteString("\x1fdm=")
	b.WriteString(strings.ToLower(strings.TrimSpace(p.Domain)))
	b.WriteString("\x1fq=")
	b.WriteString(strings.ToLower(strings.TrimSpace(p.Query)))
	b.WriteString("\x1fpr=")
	b.WriteString(strings.Join(normSlice(p.Projects), ","))
	b.WriteString("\x1fly=")
	b.WriteString(strings.Join(normSlice(p.Layers), ","))
	// Unified-recall fields are appended only when present so legacy scene
	// fingerprints (and therefore issued cursors) stay byte-identical.
	if strings.TrimSpace(p.TaskType) != "" || len(p.ToolScopes) > 0 ||
		strings.TrimSpace(p.ErrorSig) != "" || len(p.Kinds) > 0 {
		b.WriteString("\x1ftt=")
		b.WriteString(strings.ToLower(strings.TrimSpace(p.TaskType)))
		b.WriteString("\x1fts=")
		b.WriteString(strings.Join(normSlice(p.ToolScopes), ","))
		b.WriteString("\x1fes=")
		b.WriteString(strings.ToLower(strings.TrimSpace(p.ErrorSig)))
		b.WriteString("\x1fkd=")
		b.WriteString(strings.Join(normSlice(p.Kinds), ","))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:6])
}

// deriveWireLayer maps a curated entry or synthetic wire Entry to the closed
// 5-value Contract 2 layer vocabulary (interaction_rule | domain_principle |
// stance | portrait | fact).
func deriveWireLayer(st *store.State, e *entry.Entry, x Entry) string {
	trimmedText := strings.TrimSpace(x.Text)
	if strings.HasPrefix(trimmedText, GuardrailTag) || strings.HasPrefix(trimmedText, HardTag) {
		return WireLayerInteractionRule
	}
	if strings.HasPrefix(trimmedText, ProfileTag) ||
		strings.HasPrefix(x.ID, "profile:") ||
		strings.HasPrefix(x.ID, "portrait:") {
		return WireLayerPortrait
	}
	if strings.HasPrefix(trimmedText, PrincipleTag) {
		return WireLayerDomainPrinciple
	}
	if e != nil {
		if st.EntryHard(e) ||
			e.Facet == entry.Tools ||
			e.Facet == entry.Workflow ||
			e.Facet == entry.Interaction ||
			e.EffectiveMemoryClass() == entry.ClassEnvProcedure ||
			entry.IsOpsRunbookEntry(e) {
			return WireLayerInteractionRule
		}
		switch e.Facet {
		case entry.World:
			return WireLayerFact
		case entry.Persona:
			if strings.EqualFold(strings.TrimSpace(e.Type), "principle") {
				return WireLayerDomainPrinciple
			}
			return WireLayerPortrait
		case entry.Judgement:
			return WireLayerDomainPrinciple
		}
		return WireLayerFact
	}
	if strings.HasPrefix(x.ID, "person:") || x.Facet == string(entry.World) {
		return WireLayerFact
	}
	switch x.Facet {
	case string(entry.Tools), string(entry.Workflow), string(entry.Interaction):
		return WireLayerInteractionRule
	case string(entry.Persona):
		return WireLayerPortrait
	case string(entry.Judgement):
		return WireLayerDomainPrinciple
	default:
		return WireLayerFact
	}
}

// NormalizeHubSpaceDomain canonicalizes a Hub-resolved space domain into the
// closed 4-value vocabulary ("work" | "life" | "health" | "general").
func NormalizeHubSpaceDomain(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case WireDomainWork, "workspace":
		return WireDomainWork
	case WireDomainLife, "personal":
		return WireDomainLife
	case WireDomainHealth:
		return WireDomainHealth
	case WireDomainGeneral:
		return WireDomainGeneral
	default:
		return ""
	}
}

// ResolveSpaceDomain returns the Hub-resolved memory domain for space when
// known in spaceDomains (or "health" for the built-in health space). When
// spaceDomains omits space (an older Hub), it returns ("", false) so callers
// can apply interface-layer legacy slug inference.
func ResolveSpaceDomain(space string, spaceDomains map[string]string) (string, bool) {
	sp := strings.ToLower(strings.TrimSpace(space))
	if sp == "" {
		return "", false
	}
	if sp == WireDomainHealth {
		return WireDomainHealth, true
	}
	if len(spaceDomains) == 0 {
		return "", false
	}
	if raw, ok := spaceDomains[sp]; ok {
		if dom := NormalizeHubSpaceDomain(raw); dom != "" {
			return dom, true
		}
	}
	for k, v := range spaceDomains {
		if strings.EqualFold(strings.TrimSpace(k), sp) {
			if dom := NormalizeHubSpaceDomain(v); dom != "" {
				return dom, true
			}
		}
	}
	return "", false
}

// SpaceDomainsFingerprint returns a deterministic short hash of the normalized
// Hub-resolved space -> domain map ("" when empty).
func SpaceDomainsFingerprint(spaceDomains map[string]string) string {
	if len(spaceDomains) == 0 {
		return ""
	}
	var pairs []string
	for k, v := range spaceDomains {
		sp := strings.ToLower(strings.TrimSpace(k))
		dom := NormalizeHubSpaceDomain(v)
		if sp != "" && dom != "" {
			pairs = append(pairs, sp+"="+dom)
		}
	}
	if len(pairs) == 0 {
		return ""
	}
	sort.Strings(pairs)
	pairs = slices.Compact(pairs)
	sum := sha256.Sum256([]byte(strings.Join(pairs, "\x1f")))
	return hex.EncodeToString(sum[:8])
}

func isLifeSpace(space string, spaceDomains map[string]string) bool {
	if dom, ok := ResolveSpaceDomain(space, spaceDomains); ok {
		return dom == WireDomainLife || dom == WireDomainHealth
	}
	return isPersonalLifeSpace(space)
}

// deriveWireDomain maps a curated entry or synthetic wire Entry to the closed
// 4-value Contract 2 domain vocabulary (work | life | health | general).
func deriveWireDomain(e *entry.Entry, x Entry) string {
	return deriveWireDomainWithSpaces(e, x, nil)
}

// deriveWireDomainWithSpaces derives the wire domain honoring Hub-resolved
// spaceDomains for the item's origin space when present.
func deriveWireDomainWithSpaces(e *entry.Entry, x Entry, spaceDomains map[string]string) string {
	originSpace := strings.TrimSpace(x.OriginSpace)
	if originSpace == "" && e != nil {
		originSpace = strings.TrimSpace(e.OriginSpace)
	}
	hubDom, hasHubDom := ResolveSpaceDomain(originSpace, spaceDomains)
	if e != nil && hasHealthEntryCategories(e.Categories) {
		return WireDomainHealth
	}
	if hasHealthCategoryOrSubject(x.Categories, x.Subjects) {
		return WireDomainHealth
	}
	if hasHubDom && hubDom == WireDomainHealth {
		return WireDomainHealth
	}
	if e != nil {
		switch strings.ToLower(strings.TrimSpace(e.Domain)) {
		case WireDomainHealth:
			return WireDomainHealth
		case entry.Life:
			return WireDomainLife
		case entry.Work:
			if hasHubDom && hubDom == WireDomainLife {
				return WireDomainLife
			}
			return WireDomainWork
		}
	}
	if hasHubDom {
		switch hubDom {
		case WireDomainLife:
			return WireDomainLife
		case WireDomainWork:
			return WireDomainWork
		}
	}
	hasWork, hasLife := false, false
	for _, s := range x.Subjects {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "track:work", "domain:work":
			hasWork = true
		case "track:life", "domain:life":
			hasLife = true
		}
	}
	if hasWork && !hasLife {
		return WireDomainWork
	}
	if hasLife && !hasWork {
		return WireDomainLife
	}
	return WireDomainGeneral
}

func hasHealthEntryCategories(cats []entry.Category) bool {
	for _, c := range cats {
		if isHealthTag(c.Name) {
			return true
		}
	}
	return false
}

func hasHealthCategoryOrSubject(categories, subjects []string) bool {
	return ClassifyRecallPrivacy(RecallPrivacyInput{Categories: categories}) == RecallPrivacyBlock ||
		ClassifyRecallPrivacy(RecallPrivacyInput{Categories: subjects}) == RecallPrivacyBlock
}

// formatSourceRefFromEvidence derives a compact canonical KB source reference
// from an entry's evidence rows (e.g. "chats/conv-1@2026-12-10#n42").
func formatSourceRefFromEvidence(evs []entry.Evidence) string {
	if len(evs) == 0 {
		return ""
	}
	best := evs[0]
	bestAuth := evidenceSourcePriority(best)
	for i := 1; i < len(evs); i++ {
		ev := evs[i]
		if strings.TrimSpace(ev.Ref) == "" {
			continue
		}
		auth := evidenceSourcePriority(ev)
		if strings.TrimSpace(best.Ref) == "" ||
			ev.Day > best.Day ||
			(ev.Day == best.Day && auth > bestAuth) ||
			(ev.Day == best.Day && auth == bestAuth && ev.N > best.N) {
			best = ev
			bestAuth = auth
		}
	}
	ref := strings.TrimSpace(best.Ref)
	if ref == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString(ref)
	if day := strings.TrimSpace(best.Day); day != "" {
		b.WriteByte('@')
		b.WriteString(day)
	}
	if best.N > 0 {
		fmt.Fprintf(&b, "#n%d", best.N)
	}
	return b.String()
}

func evidenceSourcePriority(ev entry.Evidence) int {
	switch ev.Authority {
	case entry.AuthDirectSelfCorrection:
		return 4
	case entry.AuthDirectSelfStatement:
		return 3
	default:
		if ev.Who == entry.WhoSelf && ev.Role == voice.RoleUser && !ev.Reported {
			return 2
		}
		return 1
	}
}

// normalizeWireUpdatedAt promotes YYYY-MM-DD timestamps to RFC3339 UTC midnight.
func normalizeWireUpdatedAt(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) == len(time.DateOnly) {
		if _, err := time.Parse(time.DateOnly, s); err == nil {
			return s + "T00:00:00Z"
		}
	}
	return s
}

// deriveWireUpdatedAt returns the best available timestamp (RFC3339 or YYYY-MM-DD)
// for a wire Entry.
func deriveWireUpdatedAt(e *entry.Entry, last string) string {
	if e != nil {
		if u := strings.TrimSpace(e.Updated); u != "" {
			return u
		}
		if l := strings.TrimSpace(e.Last); l != "" {
			return l
		}
	}
	return strings.TrimSpace(last)
}

// deriveWireTopic selects a canonical grouping/recall topic for x, preferring
// the entry's structured object/topic or the first meaningful subject after
// skipping pure meta-tag prefixes (track:, space:) and stripping scope/project
// prefixes (scope:project:, project:). Returns "" when no meaningful topic exists.
func deriveWireTopic(e *entry.Entry, x Entry) string {
	for _, sub := range x.Subjects {
		if t := cleanWireTopicToken(sub); t != "" {
			return t
		}
	}
	if e != nil {
		for _, cand := range []string{e.Object, e.Impact.Object, e.Subject} {
			if t := cleanWireTopicToken(cand); t != "" {
				return t
			}
		}
	}
	return ""
}

func cleanWireTopicToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	// Skip pure track/space/internal meta prefixes that are not semantic topics.
	for _, skipPfx := range []string{"track:", "space:", "scenario:", "cat:", "kind:"} {
		if strings.HasPrefix(low, skipPfx) {
			return ""
		}
	}
	// Strip scope:project: / project: / person: prefixes to expose the clean topic name.
	for _, stripPfx := range []string{"scope:project:", "project:", "person:"} {
		if strings.HasPrefix(low, stripPfx) {
			s = strings.TrimSpace(s[len(stripPfx):])
			low = strings.ToLower(s)
			break
		}
	}
	if s == "" || low == "global" || low == "any" || low == "self" {
		return ""
	}
	return s
}

// enrichContract2WireEntry populates the optional Contract 2 wire fields on x
// from its backing entry/metadata without altering any legacy field or where/who/when block.
// SpeakerVerified remains nil by default (omitted on wire) unless explicitly
// set by a caller or downstream stance layer.
func enrichContract2WireEntry(st *store.State, x Entry, e *entry.Entry, last, sourceRef string) Entry {
	return enrichContract2WireEntryWithSpaces(st, x, e, last, sourceRef, nil)
}

func enrichContract2WireEntryWithSpaces(st *store.State, x Entry, e *entry.Entry, last, sourceRef string, spaceDomains map[string]string) Entry {
	if x.Layer == "" {
		x.Layer = deriveWireLayer(st, e, x)
	}
	if x.Domain == "" {
		x.Domain = deriveWireDomainWithSpaces(e, x, spaceDomains)
	} else if len(spaceDomains) > 0 {
		// Hub-resolved space domain updates (e.g. work -> life or health) apply on the next turn.
		originSpace := strings.TrimSpace(x.OriginSpace)
		if originSpace == "" && e != nil {
			originSpace = strings.TrimSpace(e.OriginSpace)
		}
		if hubDom, ok := ResolveSpaceDomain(originSpace, spaceDomains); ok && (hubDom == WireDomainHealth || (hubDom == WireDomainLife && x.Domain != WireDomainHealth)) {
			x.Domain = hubDom
		}
	}
	if x.Topic == "" {
		x.Topic = deriveWireTopic(e, x)
	}
	if x.SourceRef == "" {
		x.SourceRef = sourceRef
	}
	if x.UpdatedAt == "" {
		x.UpdatedAt = deriveWireUpdatedAt(e, last)
	}
	if x.Standing {
		x.UpdatedAt = normalizeWireUpdatedAt(x.UpdatedAt)
	}
	return x
}

// matchesSceneParams evaluates optional Contract 2 scene filters (space, domain,
// layers, projects, query) against an emitted Entry. When p has no scene params,
// every entry matches.
func matchesSceneParams(x Entry, p Params) bool {
	if !p.HasSceneParams() {
		return true
	}
	if len(p.Layers) > 0 {
		layer := strings.ToLower(strings.TrimSpace(x.Layer))
		matched := false
		for _, want := range p.Layers {
			if strings.EqualFold(strings.TrimSpace(want), layer) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if wantDom := strings.ToLower(strings.TrimSpace(p.Domain)); wantDom != "" {
		gotDom := strings.ToLower(strings.TrimSpace(x.Domain))
		if gotDom == "" {
			gotDom = WireDomainGeneral
		}
		switch wantDom {
		case WireDomainGeneral:
			if gotDom != WireDomainGeneral {
				return false
			}
		case WireDomainWork, WireDomainLife, WireDomainHealth:
			if gotDom != wantDom && gotDom != WireDomainGeneral {
				return false
			}
		default:
			if gotDom != wantDom {
				return false
			}
		}
	}
	if wantSpace := strings.ToLower(strings.TrimSpace(p.Space)); wantSpace != "" {
		if x.Where != nil {
			if wirePlaceExcluded(x.Where, settle.WirePlaceSpace, wantSpace) {
				return false
			}
			if x.Where.Mode == settle.WireModeLimited && len(x.Where.Places) > 0 {
				hasSpaceConstraint := false
				matchedSpace := false
				for _, pl := range x.Where.Places {
					if pl.Kind == settle.WirePlaceSystem {
						matchedSpace = true
						break
					}
					if pl.Kind == settle.WirePlaceSpace {
						hasSpaceConstraint = true
						if strings.EqualFold(strings.TrimSpace(pl.ID), wantSpace) {
							matchedSpace = true
							break
						}
					}
				}
				if hasSpaceConstraint && !matchedSpace {
					return false
				}
			}
		}
		if x.OriginSpace != "" && !strings.EqualFold(x.OriginSpace, wantSpace) {
			if x.Where == nil || x.Where.Mode != settle.WireModeAny {
				return false
			}
		}
	}
	if len(p.Projects) > 0 {
		wantProjects := make([]string, 0, len(p.Projects))
		for _, pr := range p.Projects {
			if s := strings.ToLower(strings.TrimSpace(pr)); s != "" {
				wantProjects = append(wantProjects, s)
			}
		}
		if len(wantProjects) > 0 {
			if x.Where != nil {
				allExcluded := true
				for _, wp := range wantProjects {
					if !wirePlaceExcluded(x.Where, settle.WirePlaceProject, wp) {
						allExcluded = false
						break
					}
				}
				if allExcluded {
					return false
				}
			}
			hasExplicitProjectScope, matchedProject := entryProjectMatch(x, wantProjects)
			if hasExplicitProjectScope && !matchedProject {
				return false
			}
			if !x.Standing && !matchedProject {
				return false
			}
		}
	}
	if q := strings.ToLower(strings.TrimSpace(p.Query)); q != "" {
		tokens := strings.Fields(q)
		if len(tokens) > 0 {
			var hay strings.Builder
			hay.WriteString(strings.ToLower(x.Text))
			hay.WriteByte(' ')
			hay.WriteString(strings.ToLower(x.ID))
			hay.WriteByte(' ')
			hay.WriteString(strings.ToLower(x.Facet))
			hay.WriteByte(' ')
			hay.WriteString(strings.ToLower(x.Layer))
			hay.WriteByte(' ')
			hay.WriteString(strings.ToLower(x.Topic))
			hay.WriteByte(' ')
			hay.WriteString(strings.ToLower(x.SourceRef))
			for _, sub := range x.Subjects {
				hay.WriteByte(' ')
				hay.WriteString(strings.ToLower(sub))
			}
			hayStr := hay.String()
			for _, tok := range tokens {
				if !strings.Contains(hayStr, tok) {
					return false
				}
			}
		}
	}
	return true
}

func wirePlaceExcluded(w *settle.WireWhere, kind, id string) bool {
	if w == nil || len(w.Excluded) == 0 {
		return false
	}
	excluded := false
	for _, ex := range w.Excluded {
		if ex.Kind == kind && strings.EqualFold(strings.TrimSpace(ex.ID), id) {
			excluded = true
			break
		}
	}
	if !excluded {
		return false
	}
	for _, re := range w.Reincluded {
		if re.Kind == kind && strings.EqualFold(strings.TrimSpace(re.ID), id) {
			return false
		}
	}
	return true
}

func entryProjectMatch(x Entry, wantProjects []string) (hasProjectScope bool, matched bool) {
	if x.Where != nil && x.Where.Mode == settle.WireModeLimited {
		for _, pl := range x.Where.Places {
			if pl.Kind == settle.WirePlaceProject {
				hasProjectScope = true
				pid := strings.ToLower(strings.TrimSpace(pl.ID))
				if slices.Contains(wantProjects, pid) {
					matched = true
				}
			}
		}
	}
	for _, sub := range x.Subjects {
		low := strings.ToLower(strings.TrimSpace(sub))
		if strings.HasPrefix(low, "scope:project:") {
			hasProjectScope = true
			pid := strings.TrimPrefix(low, "scope:project:")
			if slices.Contains(wantProjects, pid) {
				matched = true
			}
			continue
		}
		if slices.Contains(wantProjects, low) {
			matched = true
		}
	}
	if !matched {
		lowText := strings.ToLower(x.Text)
		for _, wp := range wantProjects {
			if strings.Contains(lowText, wp) {
				matched = true
				break
			}
		}
	}
	return hasProjectScope, matched
}

// Bounded scene-filter scan parameters to keep single-page latency and allocations
// bounded on large pools under low-selectivity scene filters.
const (
	SceneFilterScanMultiplier = 20
	SceneFilterMinScanCap     = 400
)

func effectiveSceneScanCap(limit, override int) int {
	if override > 0 {
		return override
	}
	capN := limit * SceneFilterScanMultiplier
	if capN < SceneFilterMinScanCap {
		capN = SceneFilterMinScanCap
	}
	return capN
}

// cheapBaseItemMayMatchScene performs a conservative pre-filter on raw base items
// before full unified rendering, claims folding, and Contract 2 enrichment. It
// never returns false unless the final rendered Entry is guaranteed not to match p.
func cheapBaseItemMayMatchScene(st *store.State, ci compactItem, p Params) bool {
	if !p.HasSceneParams() {
		return true
	}
	var e *entry.Entry
	var x Entry
	if ci.cx != nil {
		x = ci.cx.x
	} else if ci.e != nil {
		e = ci.e
		x = Entry{
			ID:    e.ID,
			Facet: string(e.Facet),
		}
	} else {
		return true
	}
	if len(p.Layers) > 0 {
		gotLayer := x.Layer
		if gotLayer == "" {
			gotLayer = deriveWireLayer(st, e, x)
		}
		matched := false
		for _, want := range p.Layers {
			if strings.EqualFold(strings.TrimSpace(want), gotLayer) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if wantDom := strings.ToLower(strings.TrimSpace(p.Domain)); wantDom != "" {
		gotDom := x.Domain
		if gotDom == "" {
			gotDom = deriveWireDomainWithSpaces(e, x, p.SpaceDomains)
		} else if len(p.SpaceDomains) > 0 {
			originSpace := strings.TrimSpace(x.OriginSpace)
			if originSpace == "" && e != nil {
				originSpace = strings.TrimSpace(e.OriginSpace)
			}
			if hubDom, ok := ResolveSpaceDomain(originSpace, p.SpaceDomains); ok && (hubDom == WireDomainHealth || (hubDom == WireDomainLife && gotDom != WireDomainHealth)) {
				gotDom = hubDom
			}
		}
		switch wantDom {
		case WireDomainGeneral:
			if gotDom != WireDomainGeneral {
				return false
			}
		case WireDomainWork, WireDomainLife, WireDomainHealth:
			if gotDom != wantDom && gotDom != WireDomainGeneral {
				return false
			}
		default:
			if gotDom != wantDom {
				return false
			}
		}
	}
	return true
}

// activeSourcesFingerprint computes a short deterministic cache key over the
// explicitly retired (false) entries in activeSources. Returns "" when no
// explicitly retired sources are present so existing cache keys remain unchanged.
func activeSourcesFingerprint(activeSources map[string]bool) string {
	if len(activeSources) == 0 {
		return ""
	}
	var retired []string
	for raw, ok := range activeSources {
		if !ok {
			if s := strings.ToLower(strings.TrimSpace(raw)); s != "" {
				retired = append(retired, s)
			}
		}
	}
	if len(retired) == 0 {
		return ""
	}
	sort.Strings(retired)
	sum := sha256.Sum256([]byte(strings.Join(retired, "\x1f")))
	return hex.EncodeToString(sum[:6])
}
