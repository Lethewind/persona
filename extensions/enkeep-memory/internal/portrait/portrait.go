// Package portrait builds, synthesizes, persists, and exports the user's 10-dimension "Who I Am" self-portrait
// (persisted in portrait.json).
//
// Architectural invariants:
//   - Strictly separates 10 canonical dimensions into three groups:
//     1. Pinned anti-misread guardrails (guardrails, Clock A, GuardrailExempt=true, zero sensitive categories);
//     2. Five general portrait dimensions (identity_stage, values_beliefs, thinking_decision,
//     communication_cognition, non_work_interests; zero sensitive categories);
//     3. Four controlled private dimensions (emotion_stress, relationships_family, health_lifestyle, finance_legal;
//     exact sensitive categories preserved; NEVER enter BioOverview, general synthesis prompts, or standing exits).
//   - BioOverview (3–5 sentences) describes 100% "who the user is" and never mixes in AI collaboration rules,
//     ops runbooks, tool commands, or private sensitive facts.
//   - Single high-confidence direct self-statements (AuthDirectSelfStatement) enter status="proposed" for
//     one-click user confirmation rather than being dropped by one-off filters or flooding confirmed traits.
//   - Model-generated text is checked with norm.HasScriptContamination; contaminated outputs trigger a retry
//     and deterministically fall back if contamination persists.
//   - Persisted independently in portrait.json beside state.json using atomic writes; missing files initialize smoothly.
package portrait

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	// FileName is the persisted file name inside the extension's data directory.
	FileName = "portrait.json"
	// CurrentVersion is the schema version of portrait.json.
	CurrentVersion = 1

	// Synthesis modes.
	ModeDeterministic = "deterministic"
	ModeModel         = "model"

	// Dimension groups.
	GroupGuardrails = "guardrails"
	GroupGeneral    = "general"
	GroupSensitive  = "sensitive"

	// PortraitClaim.SourceKind values.
	SourceSelfStatement  = "self_statement"
	SourceSeedConfirmed  = "seed_confirmed"
	SourceSeedHypothesis = "seed_hypothesis"
	SourceMultiScene     = "multi_scene"
	SourceUserEdited     = "user_edited"
	SourceLedgerSynced   = "ledger_synced"
	// SourceOverviewSynth is a claim the periodic overview handed to the portrait (v0.7 single source): carried across
	// rebuilds like a user edit, unless a rebuilt claim of the same dimension already covers its lineage.
	SourceOverviewSynth = "overview_synth"

	// PortraitClaim.Confidence values.
	ConfidenceHigh   = "high"
	ConfidenceMedium = "medium"

	// Limits per dimension.
	MaxClaimsPerDim   = 16
	MaxQuotesPerClaim = 3
)

// GeneralDims lists the five general (non-sensitive, non-guardrail) portrait dimensions in canonical display order.
var GeneralDims = []string{
	entry.PortraitDimIdentityStage,
	entry.PortraitDimValuesBeliefs,
	entry.PortraitDimThinkingDecision,
	entry.PortraitDimCommunicationCognition,
	entry.PortraitDimNonWorkInterests,
}

// SensitiveDims lists the four controlled private portrait dimensions in canonical display order.
var SensitiveDims = []string{
	entry.PortraitDimEmotionStress,
	entry.PortraitDimRelationshipsFamily,
	entry.PortraitDimHealthLifestyle,
	entry.PortraitDimFinanceLegal,
}

// DimSpec describes metadata for one of the 10 canonical portrait dimensions.
type DimSpec struct {
	Key        string
	Group      string // GroupGuardrails | GroupGeneral | GroupSensitive
	TitleZH    string
	TitleEN    string
	Sensitive  bool
	Categories []string // default sensitive categories for private dimensions
	Clock      entry.ClockKind
}

// Dimensions lists metadata for all 10 canonical portrait dimensions in display order.
var Dimensions = []DimSpec{
	{
		Key:     entry.PortraitDimGuardrails,
		Group:   GroupGuardrails,
		TitleZH: "防误读边界",
		TitleEN: "Anti-misread guardrails",
		Clock:   entry.ClockGuardrail,
	},
	{
		Key:     entry.PortraitDimIdentityStage,
		Group:   GroupGeneral,
		TitleZH: "身份与转型处境",
		TitleEN: "Identity & stage",
		Clock:   entry.ClockDeclaration,
	},
	{
		Key:     entry.PortraitDimValuesBeliefs,
		Group:   GroupGeneral,
		TitleZH: "价值观与信念",
		TitleEN: "Values & beliefs",
		Clock:   entry.ClockDeclaration,
	},
	{
		Key:     entry.PortraitDimThinkingDecision,
		Group:   GroupGeneral,
		TitleZH: "思维与决策风格",
		TitleEN: "Thinking & decision style",
		Clock:   entry.ClockDeclaration,
	},
	{
		Key:     entry.PortraitDimCommunicationCognition,
		Group:   GroupGeneral,
		TitleZH: "沟通与认知模式",
		TitleEN: "Communication & cognition",
		Clock:   entry.ClockGuardrail,
	},
	{
		Key:     entry.PortraitDimNonWorkInterests,
		Group:   GroupGeneral,
		TitleZH: "非工作特质与兴趣",
		TitleEN: "Non-work traits & interests",
		Clock:   entry.ClockDeclaration,
	},
	{
		Key:        entry.PortraitDimEmotionStress,
		Group:      GroupSensitive,
		TitleZH:    "情绪与压力模式",
		TitleEN:    "Emotion & stress patterns",
		Sensitive:  true,
		Categories: []string{entry.CatEmotion},
		Clock:      entry.ClockDeclaration,
	},
	{
		Key:        entry.PortraitDimRelationshipsFamily,
		Group:      GroupSensitive,
		TitleZH:    "关系与家庭",
		TitleEN:    "Relationships & family",
		Sensitive:  true,
		Categories: []string{entry.CatRelationships},
		Clock:      entry.ClockDeclaration,
	},
	{
		Key:        entry.PortraitDimHealthLifestyle,
		Group:      GroupSensitive,
		TitleZH:    "健康与作息",
		TitleEN:    "Health & lifestyle",
		Sensitive:  true,
		Categories: []string{entry.CatHealth},
		Clock:      entry.ClockDeclaration,
	},
	{
		Key:        entry.PortraitDimFinanceLegal,
		Group:      GroupSensitive,
		TitleZH:    "财务与身份事务",
		TitleEN:    "Finance & legal identity",
		Sensitive:  true,
		Categories: []string{entry.CatFinance, entry.CatLegalID},
		Clock:      entry.ClockDeclaration,
	},
}

// DimSpecOf returns the DimSpec for a canonical portrait dimension key.
func DimSpecOf(dim string) (DimSpec, bool) {
	k := strings.ToLower(strings.TrimSpace(dim))
	for _, d := range Dimensions {
		if d.Key == k {
			return d, true
		}
	}
	return DimSpec{}, false
}

// ValidDimension reports whether dim is one of the 10 canonical portrait dimensions.
func ValidDimension(dim string) bool {
	_, ok := DimSpecOf(dim)
	return ok
}

// IsGeneralDim reports whether dim is one of the five general portrait dimensions (excluding guardrails and sensitive dims).
func IsGeneralDim(dim string) bool {
	return slices.Contains(GeneralDims, strings.ToLower(strings.TrimSpace(dim)))
}

// PortraitQuote anchors a portrait claim to an original quote for one-click provenance inspection.
type PortraitQuote struct {
	Text   string `json:"text"`
	Ref    string `json:"ref,omitempty"`
	Day    string `json:"day,omitempty"`
	Source string `json:"source,omitempty"`
}

// BioSentence binds one sentence of BioOverview to the 1-3 confirmed general claim IDs that support it.
type BioSentence struct {
	Text     string   `json:"text"`
	ClaimIDs []string `json:"claim_ids"`
}

// PortraitClaim is one structured claim inside one of the 10 portrait dimensions.
type PortraitClaim struct {
	ID              string          `json:"id"`
	Dimension       string          `json:"dimension"`
	Text            string          `json:"text"`
	Status          string          `json:"status"` // confirmed | proposed | rejected
	SourceKind      string          `json:"source_kind"`
	Confidence      string          `json:"confidence"` // high | medium
	GuardrailExempt bool            `json:"guardrail_exempt,omitempty"`
	Categories      []string        `json:"categories,omitempty"`
	OriginSpace     string          `json:"origin_space,omitempty"`
	EvidenceIDs     []string        `json:"evidence_ids,omitempty"`
	Subjects        []string        `json:"subjects,omitempty"`
	Quotes          []PortraitQuote `json:"quotes,omitempty"`
	UserEdit        *entry.UserEdit `json:"user_edit,omitempty"`
	UpdatedAt       string          `json:"updated_at"`
	// LedgerRef links this claim to its backing ledger rule ID (omitempty for 0.5.4 compatibility).
	LedgerRef string `json:"ledger_ref,omitempty"`
}

// Shown returns the user's edited wording when set, otherwise Text.
func (c PortraitClaim) Shown() string {
	if c.UserEdit != nil && strings.TrimSpace(c.UserEdit.Text) != "" {
		return strings.TrimSpace(c.UserEdit.Text)
	}
	return strings.TrimSpace(c.Text)
}

// DimensionSection groups a dimension's optional synthesized summary and claims.
type DimensionSection struct {
	Dimension string          `json:"dimension"`
	Group     string          `json:"group"` // guardrails | general | sensitive
	Summary   string          `json:"summary,omitempty"`
	Claims    []PortraitClaim `json:"claims,omitempty"`
}

// Portrait is the persisted 10-dimension user self-portrait (portrait.json).
type Portrait struct {
	Version            int                `json:"version"`
	GeneratedAt        string             `json:"generated_at"`
	Day                string             `json:"day,omitempty"`
	DataThrough        string             `json:"data_through,omitempty"`
	Lang               string             `json:"lang,omitempty"`
	Mode               string             `json:"mode"`
	BasisHash          string             `json:"basis_hash"`
	BioOverview        string             `json:"bio_overview,omitempty"`
	BioSentences       []BioSentence      `json:"bio_sentences,omitempty"`
	Sections           []DimensionSection `json:"sections"`
	ConfirmedCount     int                `json:"confirmed_count"`
	GuardrailCount     int                `json:"guardrail_count"`
	ProposedCount      int                `json:"proposed_count"`
	SensitiveCount     int                `json:"sensitive_count"`
	ScriptContaminated int                `json:"script_contaminated,omitempty"`

	// v0.6 shared lineage rejection tombstones & collateral hit observability (omitempty; ignored by 0.5.4 readers).
	RejectedLineages         []entry.LineageTombstone `json:"rejected_lineages,omitempty"`
	TombstoneCollateralCount int                      `json:"tombstone_collateral_count,omitempty"`

	// DeterministicBasisHash is the BasisHash of the deterministic build last merged into a model portrait by
	// PreserveModel (omitempty; ignored by older readers).
	DeterministicBasisHash string `json:"deterministic_basis_hash,omitempty"`

	// PreserveGuardrailOrigin retains OriginSpace on GroupGuardrails claims when
	// built under applicability_merge=on (omitempty; false/absent under off/shadow).
	PreserveGuardrailOrigin bool `json:"preserve_guardrail_origin,omitempty"`

	// shadowBuilt and shadowOrigins are set by a build under
	// applicability_merge=shadow for RecordShadowSnapshot; never saved.
	shadowBuilt   bool
	shadowOrigins []string
}

// New initializes an empty 10-dimension Portrait with all canonical sections in fixed order.
func New(lang string) *Portrait {
	p := &Portrait{
		Version:  CurrentVersion,
		Lang:     lang,
		Mode:     ModeDeterministic,
		Sections: make([]DimensionSection, 0, len(Dimensions)),
	}
	for _, d := range Dimensions {
		p.Sections = append(p.Sections, DimensionSection{
			Dimension: d.Key,
			Group:     d.Group,
		})
	}
	return p
}

// Normalize ensures p has all 10 canonical sections in order, enforces dimension/sensitivity invariants,
// and recomputes summary counts.
func (p *Portrait) Normalize() {
	if p == nil {
		return
	}
	if p.Version == 0 {
		p.Version = CurrentVersion
	}
	if p.Mode == "" {
		p.Mode = ModeDeterministic
	}
	byDim := map[string]DimensionSection{}
	for _, sec := range p.Sections {
		if spec, ok := DimSpecOf(sec.Dimension); ok {
			sec.Dimension = spec.Key
			sec.Group = spec.Group
			for i := range sec.Claims {
				enforceClaimInvariantsWithOrigin(&sec.Claims[i], spec, p.PreserveGuardrailOrigin)
			}
			byDim[spec.Key] = sec
		}
	}
	ordered := make([]DimensionSection, 0, len(Dimensions))
	for _, d := range Dimensions {
		if sec, ok := byDim[d.Key]; ok {
			ordered = append(ordered, sec)
		} else {
			ordered = append(ordered, DimensionSection{Dimension: d.Key, Group: d.Group})
		}
	}
	p.Sections = ordered
	if len(p.RejectedLineages) > 0 {
		raw := p.RejectedLineages
		p.RejectedLineages = nil
		for _, ts := range raw {
			p.AddLineageTombstone(ts)
		}
	}
	p.recount()
}

func enforceClaimInvariants(c *PortraitClaim, spec DimSpec) {
	enforceClaimInvariantsWithOrigin(c, spec, false)
}

func enforceClaimInvariantsWithOrigin(c *PortraitClaim, spec DimSpec, preserveGuardrailOrigin bool) {
	c.Dimension = spec.Key
	switch spec.Group {
	case GroupGuardrails:
		// Pure anti-misread guardrails are exempt from sensitive eviction and carry no sensitive categories.
		c.GuardrailExempt = true
		c.Categories = nil
		if !preserveGuardrailOrigin {
			c.OriginSpace = ""
		}
	case GroupGeneral:
		c.GuardrailExempt = false
		c.Categories = nil
	case GroupSensitive:
		c.GuardrailExempt = false
		c.Categories = normalizeSensitiveCategories(spec.Key, c.Categories)
	}
}

func normalizeSensitiveCategories(dim string, cats []string) []string {
	var out []string
	for _, raw := range cats {
		if cn := entry.CategoryOf(raw); cn != "" && !slices.Contains(out, cn) {
			out = append(out, cn)
		}
	}
	switch dim {
	case entry.PortraitDimEmotionStress:
		if !slices.Contains(out, entry.CatEmotion) {
			out = append([]string{entry.CatEmotion}, out...)
		}
	case entry.PortraitDimRelationshipsFamily:
		if !slices.Contains(out, entry.CatRelationships) {
			out = append([]string{entry.CatRelationships}, out...)
		}
	case entry.PortraitDimHealthLifestyle:
		if !slices.Contains(out, entry.CatHealth) {
			out = append([]string{entry.CatHealth}, out...)
		}
	case entry.PortraitDimFinanceLegal:
		if !slices.Contains(out, entry.CatFinance) && !slices.Contains(out, entry.CatLegalID) {
			out = append([]string{entry.CatFinance}, out...)
		}
	}
	slices.Sort(out)
	return out
}

func (p *Portrait) recount() {
	p.ConfirmedCount = 0
	p.GuardrailCount = 0
	p.ProposedCount = 0
	p.SensitiveCount = 0
	for _, sec := range p.Sections {
		for _, cl := range sec.Claims {
			if cl.Status == entry.PortraitStatusRejected {
				continue
			}
			if cl.Status == entry.PortraitStatusProposed {
				p.ProposedCount++
			}
			if cl.Status == entry.PortraitStatusConfirmed {
				p.ConfirmedCount++
				if sec.Dimension == entry.PortraitDimGuardrails {
					p.GuardrailCount++
				}
			}
			if sec.Group == GroupSensitive {
				p.SensitiveCount++
			}
		}
	}
	p.TombstoneCollateralCount = len(p.ComputeCollateralClaimIDs(nil))
}

// Section returns the DimensionSection for dim, if present.
func (p *Portrait) Section(dim string) (*DimensionSection, bool) {
	if p == nil {
		return nil, false
	}
	k := strings.ToLower(strings.TrimSpace(dim))
	for i := range p.Sections {
		if p.Sections[i].Dimension == k {
			return &p.Sections[i], true
		}
	}
	return nil, false
}

// AllClaims returns a flat slice of all claims across all 10 sections in canonical display order.
func (p *Portrait) AllClaims() []PortraitClaim {
	if p == nil {
		return nil
	}
	var out []PortraitClaim
	for _, sec := range p.Sections {
		out = append(out, sec.Claims...)
	}
	return out
}

// ClaimID deterministically hashes dimension + normalized text to a stable pt-<10 hex> ID.
func ClaimID(dim, text string) string {
	h := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(dim)) + "|" + norm.Q(text)))
	return "pt-" + hex.EncodeToString(h[:5])
}

// ConfirmClaim transitions a claim to confirmed (T0 user confirmation).
// When explicitly restoring a previously rejected claim, removes its matching lineage tombstone.
func (p *Portrait) ConfirmClaim(id, now string) bool {
	if p == nil || id == "" {
		return false
	}
	for i := range p.Sections {
		for j := range p.Sections[i].Claims {
			cl := &p.Sections[i].Claims[j]
			if cl.ID == id {
				wasRejected := cl.Status == entry.PortraitStatusRejected
				cl.Status = entry.PortraitStatusConfirmed
				cl.Confidence = ConfidenceHigh
				if now != "" {
					cl.UpdatedAt = now
				}
				if wasRejected {
					p.RemoveLineageTombstone(ClaimLedgerRef(*cl), ClaimBaseEvidenceIDs(*cl), cl.Shown())
				}
				p.recount()
				return true
			}
		}
	}
	return false
}

// RejectClaim marks a claim rejected so it does not surface in exits or BioOverview, records a shared
// lineage tombstone so it cannot resurrect across rewordings or rebuilds, and rejects any
// sibling claims in p sharing that lineage.
func (p *Portrait) RejectClaim(id, now string) bool {
	if p == nil || id == "" {
		return false
	}
	var target *PortraitClaim
	for i := range p.Sections {
		for j := range p.Sections[i].Claims {
			if p.Sections[i].Claims[j].ID == id {
				target = &p.Sections[i].Claims[j]
				break
			}
		}
		if target != nil {
			break
		}
	}
	if target == nil {
		return false
	}
	target.Status = entry.PortraitStatusRejected
	if now != "" {
		target.UpdatedAt = now
	}
	ts := entry.LineageTombstone{
		LedgerRef:       ClaimLedgerRef(*target),
		EvidenceIDs:     ClaimBaseEvidenceIDs(*target),
		TextFingerprint: norm.Q(target.Shown()),
		MarkedBy:        "portrait_reject",
		MarkedAt:        strings.TrimSpace(now),
		Reason:          "portrait_rejected",
	}
	p.AddLineageTombstone(ts)
	// Reject any sibling claims matching the same lineage.
	for i := range p.Sections {
		for j := range p.Sections[i].Claims {
			cl := &p.Sections[i].Claims[j]
			if cl.ID == target.ID || cl.Status == entry.PortraitStatusRejected {
				continue
			}
			if claimMatchesTombstone(*cl, ts) {
				cl.Status = entry.PortraitStatusRejected
				if now != "" {
					cl.UpdatedAt = now
				}
			}
		}
	}
	p.recount()
	return true
}

// EditClaim records a T0 user edit on a claim and promotes it to confirmed.
// When editing a previously rejected claim, explicitly removes its matching lineage tombstone.
func (p *Portrait) EditClaim(id, newText, now string) bool {
	newText = cleanLine(newText)
	if p == nil || id == "" || newText == "" {
		return false
	}
	if now == "" {
		now = time.Now().UTC().Format(time.RFC3339)
	}
	for i := range p.Sections {
		for j := range p.Sections[i].Claims {
			cl := &p.Sections[i].Claims[j]
			if cl.ID == id {
				wasRejected := cl.Status == entry.PortraitStatusRejected
				oldShown := cl.Shown()
				cl.UserEdit = &entry.UserEdit{Text: newText, At: now}
				cl.Status = entry.PortraitStatusConfirmed
				cl.SourceKind = SourceUserEdited
				cl.Confidence = ConfidenceHigh
				cl.UpdatedAt = now
				if wasRejected {
					p.RemoveLineageTombstone(ClaimLedgerRef(*cl), ClaimBaseEvidenceIDs(*cl), oldShown)
				}
				p.recount()
				return true
			}
		}
	}
	return false
}

// FindClaim returns a copy of the claim with id, if present in p.
func (p *Portrait) FindClaim(id string) (PortraitClaim, bool) {
	if p == nil || id == "" {
		return PortraitClaim{}, false
	}
	for _, sec := range p.Sections {
		for _, cl := range sec.Claims {
			if cl.ID == id {
				return cl, true
			}
		}
	}
	return PortraitClaim{}, false
}

// --- Shared Lineage Tombstone Helpers ---

func isLedgerRuleID(id string) bool {
	s := strings.TrimSpace(id)
	return strings.HasPrefix(s, "lr-") || strings.HasPrefix(s, "lg-") || strings.HasPrefix(s, "lp-")
}

func baseEntryID(id string) string {
	s := strings.TrimSpace(id)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '@'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

// ClaimLedgerRef returns the primary ledger rule ID linked to cl, checking LedgerRef first and
// falling back to legacy ledger rule IDs embedded in EvidenceIDs.
func ClaimLedgerRef(cl PortraitClaim) string {
	if ref := strings.TrimSpace(cl.LedgerRef); ref != "" {
		return ref
	}
	for _, eid := range cl.EvidenceIDs {
		if b := baseEntryID(eid); isLedgerRuleID(b) {
			return b
		}
	}
	return ""
}

// ClaimLedgerRefs returns all sorted, deduplicated ledger rule IDs referenced by cl.
func ClaimLedgerRefs(cl PortraitClaim) []string {
	var raw []string
	if ref := strings.TrimSpace(cl.LedgerRef); ref != "" {
		raw = append(raw, ref)
	}
	for _, eid := range cl.EvidenceIDs {
		if b := baseEntryID(eid); isLedgerRuleID(b) {
			raw = append(raw, b)
		}
	}
	return entry.NormalizeLineageIDs(raw)
}

// ClaimBaseEvidenceIDs returns the sorted, deduplicated backing L0 entry IDs of cl
// (excluding ledger rule IDs and stripping sighting "@ref@day" suffixes).
func ClaimBaseEvidenceIDs(cl PortraitClaim) []string {
	if len(cl.EvidenceIDs) == 0 {
		return nil
	}
	var raw []string
	for _, eid := range cl.EvidenceIDs {
		if b := baseEntryID(eid); b != "" && !isLedgerRuleID(b) {
			raw = append(raw, b)
		}
	}
	return entry.NormalizeLineageIDs(raw)
}

func normalizeBaseEvidenceSlice(ids []string) (ledgerRef string, baseIDs []string) {
	var raw []string
	for _, id := range ids {
		b := baseEntryID(id)
		if b == "" {
			continue
		}
		if isLedgerRuleID(b) {
			if ledgerRef == "" {
				ledgerRef = b
			}
			continue
		}
		raw = append(raw, b)
	}
	return ledgerRef, entry.NormalizeLineageIDs(raw)
}

func canonicalTombstone(ts entry.LineageTombstone) entry.LineageTombstone {
	c := ts.Canonical()
	inferredRef, baseIDs := normalizeBaseEvidenceSlice(c.EvidenceIDs)
	if c.LedgerRef == "" && inferredRef != "" {
		c.LedgerRef = inferredRef
	}
	c.EvidenceIDs = baseIDs
	if c.TextFingerprint != "" {
		c.TextFingerprint = norm.Q(c.TextFingerprint)
	}
	return c
}

func claimMatchesTombstone(cl PortraitClaim, ts entry.LineageTombstone) bool {
	if ts.Empty() {
		return false
	}
	refs := ClaimLedgerRefs(cl)
	baseIDs := ClaimBaseEvidenceIDs(cl)
	if ts.LedgerRef != "" && slices.Contains(refs, ts.LedgerRef) {
		return true
	}
	if ts.MatchesLineage(ClaimLedgerRef(cl), baseIDs) {
		return true
	}
	if ts.TextFingerprint != "" {
		if norm.Q(cl.Shown()) == ts.TextFingerprint || norm.Q(cl.Text) == ts.TextFingerprint {
			return true
		}
	}
	return false
}

// AddLineageTombstone records or merges a canonical shared lineage tombstone into p.RejectedLineages.
func (p *Portrait) AddLineageTombstone(ts entry.LineageTombstone) bool {
	if p == nil {
		return false
	}
	c := canonicalTombstone(ts)
	if c.Empty() {
		return false
	}
	for i := range p.RejectedLineages {
		cur := p.RejectedLineages[i]
		// Preserve distinct explicit LedgerRef origins separately so collateral-rejection accounting stays exact.
		if cur.LedgerRef != "" && c.LedgerRef != "" && cur.LedgerRef != c.LedgerRef {
			continue
		}
		overlap := cur.MatchesLineage(c.LedgerRef, c.EvidenceIDs) ||
			(c.TextFingerprint != "" && cur.TextFingerprint != "" && cur.TextFingerprint == c.TextFingerprint)
		if !overlap {
			continue
		}
		if cur.LedgerRef == "" && c.LedgerRef != "" {
			cur.LedgerRef = c.LedgerRef
		}
		cur.EvidenceIDs = entry.NormalizeLineageIDs(append(slices.Clone(cur.EvidenceIDs), c.EvidenceIDs...))
		if cur.TextFingerprint == "" && c.TextFingerprint != "" {
			cur.TextFingerprint = c.TextFingerprint
		}
		if c.MarkedAt >= cur.MarkedAt && c.MarkedAt != "" {
			cur.MarkedAt = c.MarkedAt
			if c.MarkedBy != "" {
				cur.MarkedBy = c.MarkedBy
			}
			if c.Reason != "" {
				cur.Reason = c.Reason
			}
		}
		p.RejectedLineages[i] = cur
		return true
	}
	p.RejectedLineages = append(p.RejectedLineages, c)
	return true
}

// MergeTombstones coalesces all tombstones from list into p.RejectedLineages.
func (p *Portrait) MergeTombstones(list []entry.LineageTombstone) {
	if p == nil || len(list) == 0 {
		return
	}
	for _, ts := range list {
		p.AddLineageTombstone(ts)
	}
}

// RemoveLineageTombstone deletes tombstones matching ledgerRef, evidenceIDs, or text (explicit user restore only).
func (p *Portrait) RemoveLineageTombstone(ledgerRef string, evidenceIDs []string, text string) int {
	if p == nil || len(p.RejectedLineages) == 0 {
		return 0
	}
	inferredRef, baseIDs := normalizeBaseEvidenceSlice(evidenceIDs)
	ref := strings.TrimSpace(ledgerRef)
	if ref == "" {
		ref = inferredRef
	}
	fp := norm.Q(text)
	removed := 0
	out := p.RejectedLineages[:0]
	for _, ts := range p.RejectedLineages {
		hit := ts.MatchesLineage(ref, baseIDs) || (fp != "" && ts.TextFingerprint != "" && ts.TextFingerprint == fp)
		if hit {
			removed++
			continue
		}
		out = append(out, ts)
	}
	if len(out) == 0 {
		p.RejectedLineages = nil
	} else {
		p.RejectedLineages = out
	}
	return removed
}

// MatchingTombstones returns every tombstone in p matching ledgerRef, any base ID in evidenceIDs, or text.
func (p *Portrait) MatchingTombstones(ledgerRef string, evidenceIDs []string, text string) []entry.LineageTombstone {
	if p == nil || len(p.RejectedLineages) == 0 {
		return nil
	}
	inferredRef, baseIDs := normalizeBaseEvidenceSlice(evidenceIDs)
	ref := strings.TrimSpace(ledgerRef)
	if ref == "" {
		ref = inferredRef
	}
	fp := norm.Q(text)
	var out []entry.LineageTombstone
	for _, ts := range p.RejectedLineages {
		if ts.MatchesLineage(ref, baseIDs) || (fp != "" && ts.TextFingerprint != "" && ts.TextFingerprint == fp) {
			out = append(out, ts)
		}
	}
	return out
}

// IsLineageTombstoned reports whether (ledgerRef, evidenceIDs, text) hits any shared tombstone in p.
func (p *Portrait) IsLineageTombstoned(ledgerRef string, evidenceIDs []string, text string) bool {
	return len(p.MatchingTombstones(ledgerRef, evidenceIDs, text)) > 0
}

// RejectByLineage writes a shared rejection tombstone and marks every matching claim in p rejected,
// returning the sorted IDs of newly or already matched claims.
func (p *Portrait) RejectByLineage(ledgerRef string, evidenceIDs []string, text, markedBy, at, reason string) []string {
	if p == nil {
		return nil
	}
	inferredRef, baseIDs := normalizeBaseEvidenceSlice(evidenceIDs)
	ref := strings.TrimSpace(ledgerRef)
	if ref == "" {
		ref = inferredRef
	}
	ts := canonicalTombstone(entry.LineageTombstone{
		LedgerRef:       ref,
		EvidenceIDs:     baseIDs,
		TextFingerprint: norm.Q(text),
		MarkedBy:        strings.TrimSpace(markedBy),
		MarkedAt:        strings.TrimSpace(at),
		Reason:          strings.TrimSpace(reason),
	})
	if ts.Empty() {
		return nil
	}
	p.AddLineageTombstone(ts)
	var rejected []string
	for i := range p.Sections {
		for j := range p.Sections[i].Claims {
			cl := &p.Sections[i].Claims[j]
			if !claimMatchesTombstone(*cl, ts) {
				continue
			}
			cl.Status = entry.PortraitStatusRejected
			if at != "" {
				cl.UpdatedAt = at
			}
			// Enrich same-origin tombstone with this claim's full backing L0 IDs so reworded rebuilds never resurrect,
			// while avoiding transitive expansion across distinct LedgerRef origins (preserves collateral-rejection isolation).
			clRef := ClaimLedgerRef(*cl)
			if cBase := ClaimBaseEvidenceIDs(*cl); len(cBase) > 0 && (clRef == "" || ts.LedgerRef == "" || clRef == ts.LedgerRef) {
				p.AddLineageTombstone(entry.LineageTombstone{
					LedgerRef:       ts.LedgerRef,
					EvidenceIDs:     cBase,
					TextFingerprint: ts.TextFingerprint,
					MarkedBy:        ts.MarkedBy,
					MarkedAt:        ts.MarkedAt,
					Reason:          ts.Reason,
				})
			}
			if !slices.Contains(rejected, cl.ID) {
				rejected = append(rejected, cl.ID)
			}
		}
	}
	sort.Strings(rejected)
	p.recount()
	return rejected
}

// ComputeCollateralClaimIDs returns sorted IDs of non-origin portrait claims matched solely via shared
// EvidenceID tombstones (collateral-rejection observability).
func (p *Portrait) ComputeCollateralClaimIDs(extraTombstones []entry.LineageTombstone) []string {
	if p == nil {
		return nil
	}
	tombstones := make([]entry.LineageTombstone, 0, len(p.RejectedLineages)+len(extraTombstones))
	for _, ts := range p.RejectedLineages {
		if c := canonicalTombstone(ts); !c.Empty() {
			tombstones = append(tombstones, c)
		}
	}
	for _, ts := range extraTombstones {
		if c := canonicalTombstone(ts); !c.Empty() {
			tombstones = append(tombstones, c)
		}
	}
	if len(tombstones) == 0 {
		return nil
	}
	claims := p.AllClaims()
	if len(claims) == 0 {
		return nil
	}
	// A claim that is itself the explicit origin (LedgerRef or exact TextFingerprint) of any tombstone is primary.
	isExplicitOrigin := func(cl PortraitClaim) bool {
		refs := ClaimLedgerRefs(cl)
		shownQ, textQ := norm.Q(cl.Shown()), norm.Q(cl.Text)
		for _, ts := range tombstones {
			if ts.LedgerRef != "" && slices.Contains(refs, ts.LedgerRef) {
				return true
			}
			if ts.TextFingerprint != "" && (shownQ == ts.TextFingerprint || textQ == ts.TextFingerprint) {
				return true
			}
		}
		return false
	}

	collateral := map[string]bool{}
	for _, ts := range tombstones {
		if len(ts.EvidenceIDs) == 0 {
			continue
		}
		var evHits []PortraitClaim
		for _, cl := range claims {
			baseIDs := ClaimBaseEvidenceIDs(cl)
			if sharesAnyID(baseIDs, ts.EvidenceIDs) {
				evHits = append(evHits, cl)
			}
		}
		if len(evHits) == 0 {
			continue
		}
		// Determine whether ts has an explicit origin identity (LedgerRef or TextFingerprint).
		hasOriginID := ts.LedgerRef != "" || ts.TextFingerprint != ""
		if hasOriginID {
			for _, cl := range evHits {
				if isExplicitOrigin(cl) {
					continue
				}
				// Allow a 1-to-1 guardrail/cognitive_pattern pair with empty LedgerRef when it is the sole
				// matched claim in p for a ledger_retire tombstone without colliding with another claim.
				if len(evHits) == 1 && ts.LedgerRef != "" && ClaimLedgerRef(cl) == "" &&
					(cl.Dimension == entry.PortraitDimGuardrails || cl.Dimension == entry.PortraitDimCommunicationCognition) {
					continue
				}
				collateral[cl.ID] = true
			}
		} else if len(evHits) >= 2 {
			// Pure EvidenceID-only tombstone matching >= 2 distinct claims: first deterministic ID is primary, rest collateral.
			sort.Slice(evHits, func(i, j int) bool { return evHits[i].ID < evHits[j].ID })
			for _, cl := range evHits[1:] {
				if !isExplicitOrigin(cl) {
					collateral[cl.ID] = true
				}
			}
		}
	}
	if len(collateral) == 0 {
		return nil
	}
	out := make([]string, 0, len(collateral))
	for id := range collateral {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func sharesAnyID(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for _, x := range a {
		if x != "" && slices.Contains(b, x) {
			return true
		}
	}
	return false
}

// ConfirmAllHighConfidenceSelfStatements confirms every proposed high-confidence self-statement claim.
func (p *Portrait) ConfirmAllHighConfidenceSelfStatements(now string) int {
	if p == nil {
		return 0
	}
	n := 0
	for i := range p.Sections {
		for j := range p.Sections[i].Claims {
			cl := &p.Sections[i].Claims[j]
			if cl.Status == entry.PortraitStatusProposed && cl.SourceKind == SourceSelfStatement && cl.Confidence == ConfidenceHigh {
				cl.Status = entry.PortraitStatusConfirmed
				if now != "" {
					cl.UpdatedAt = now
				}
				n++
			}
		}
	}
	if n > 0 {
		p.recount()
	}
	return n
}

// ParseBytes decodes a portrait.json payload and normalizes its canonical sections.
func ParseBytes(raw []byte) (*Portrait, error) {
	var p Portrait
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	p.Normalize()
	return &p, nil
}

// Load reads portrait.json from dir. When the file is missing it smoothly initializes and returns an empty 10-dimension Portrait.
func Load(dir string) (*Portrait, error) {
	if dir == "" {
		return New(""), nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if errors.Is(err, os.ErrNotExist) {
		return New(""), nil
	}
	if err != nil {
		return nil, err
	}
	return ParseBytes(raw)
}

// LoadExisting reads portrait.json from dir and returns (nil, nil) when the file does not exist.
func LoadExisting(dir string) (*Portrait, error) {
	if dir == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ParseBytes(raw)
}

// Exists reports whether portrait.json is present in dir, readable or not.
func Exists(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, FileName))
	return err == nil
}

// Save atomically persists p to portrait.json inside dir using a temporary file and rename.
func Save(dir string, p *Portrait) error {
	_, _, _, err := SaveBytes(dir, p)
	return err
}

// SaveBytes atomically persists p to portrait.json inside dir and returns the serialized JSON bytes
// together with the temporary file's (dev, ino) captured before close/rename so callers can build a
// verified post-rename store.FileFingerprint without re-reading the file from disk.
func SaveBytes(dir string, p *Portrait) (raw []byte, dev, ino uint64, err error) {
	if dir == "" || p == nil {
		return nil, 0, 0, nil
	}
	p.Normalize()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, 0, 0, err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, 0, 0, err
	}
	path := filepath.Join(dir, FileName)
	tmp, err := os.CreateTemp(dir, ".portrait-*")
	if err != nil {
		return nil, 0, 0, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return nil, 0, 0, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return nil, 0, 0, err
	}
	if fi, serr := tmp.Stat(); serr == nil {
		dev, ino = store.StatIdentity(fi)
	}
	if err := tmp.Close(); err != nil {
		return nil, 0, 0, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return nil, 0, 0, err
	}
	return b, dev, ino, nil
}
