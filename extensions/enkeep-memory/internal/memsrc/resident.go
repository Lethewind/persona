package memsrc

import (
	"log"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// The v0.5 four-section + dynamic hot-slot standing set:
//
//   - Band 0 (Hot Slot): dynamic 0%–10% at 4 KB (<=400 B, <=2 entries) and at 16 KB (<=1,600 B, <=8 entries)
//     for genuinely user-owned Pinned entries, active 7-day non-ops Fast-Path corrections, and ledger rules with
//     RecentViol14d >= 2. Unused hot-slot bytes return to the main bands.
//   - Band 1A (Anti-Misread Guardrail Floor, [界]): guaranteed floor (4 KB <=450 B / <=4 lines; 16 KB <=1,200 B / <=8
//     lines) packed first after Band 0 so anti-misread guardrails can never be crowded out by principles or regular
//     contracts. Unused bytes return to the remaining bands.
//   - Band 1B (Core Profile & Cognitive Patterns, [画]): user core positioning (identity_stage) and top-level
//     communication/cognitive patterns (4 KB ~22%–25%; 16 KB ~8% capped at <=1,200 B / <=7 lines so trivia never bloats
//     the standing block).
//   - Band 2 (Ledger Rules & Universal Contracts, [硬]/[契]): locked BEFORE Band 3 so specific [硬] hard rules can
//     never be contradicted or overridden by generic principles (4 KB ~35% with <=3 [硬]; 16 KB ~48% with <=10 [硬]).
//     Enforces polarity balance (check <=45%, act <=35%, communicate <=30%, route <=30%) and non-generic group cap.
//   - Band 3 (Cross-Event Cognitive Principles, [原]): reconciled L1 principles with Poles/Exception (4 KB ~43%–47%;
//     16 KB ~30%), filtered by the anti-contradiction guard against locked Band 0 / Band 2 [硬] rules.
//
// L1 Semantic Coverage Contract:
//   - Primary L1 / Ledger candidates always pack ahead of L0 entries.
//   - When a band still has remaining budget, uncovered high-priority entries (UserOwned, SeedConfirmed, active/hard
//     Ledger rules, GuardrailExempt, or ViolationCount >= 2) are checked for explicit CoveredIDs and semantic coverage
//     (Jaccard >= 0.45 or Overlap >= 0.60) against already-chosen standing items; uncovered ones legitimately supplement
//     the band rather than being silently dropped just because one L1 pattern exists.
//
// Hard invariants enforced in code:
//   - 0 ops_runbook entries (entry.IsOpsRunbookEntry) in global standing.
//   - 0 S6 assistant_note pass-through entries (entry.IsAssistantNote) in global standing.
//   - 0 ephemeral entries (entry.IsEphemeral) in global standing.
//   - 0 sensitive or restricted-space entries in global standing (unless pure interaction GuardrailExempt=true).
//   - 0 person portraits or subjective person evaluations in global standing.
//   - 0 untrusted agent-only persona entries (entry.IsUntrustedAgentOnly) in global standing.
const (
	ResidentBytes = 1400
	ResidentMost  = 12

	// HotSlotShare, HotSlotMaxBytes, HotSlotMax, HotSlotTTLDays bound Band 0 (Hot Slot) at 4 KB.
	HotSlotShare    = 0.10
	HotSlotMaxBytes = 400
	HotSlotMax      = 2
	HotSlotTTLDays  = 7

	// 16 KB Band 0 scaling: up to 8 distinct recent corrections within 1,600 B.
	HotSlotShare16K    = 0.10
	HotSlotMaxBytes16K = 1600
	HotSlotMax16K      = 8

	// Band 1A ([界] Anti-Misread Guardrail) guaranteed floor limits.
	GuardrailMaxBytes4K  = 450
	GuardrailMax4K       = 4
	GuardrailMaxBytes16K = 1200
	GuardrailMax16K      = 8

	// Band 1B ([画] Core Profile) 16 KB cap to prevent diet/sleep trivia bloat.
	ProfileMaxBytes16K = 1200
	ProfileMax16K      = 7

	// Main section shares at 4 KB (0.22 + 0.43 + 0.35 = 1.00).
	ProfileShare      = 0.22
	PrincipleShare    = 0.43
	ContractShare     = 0.35
	ProfileShareMax   = 0.25
	PrincipleShareMax = 0.47

	// MinResidentBytes and MaxResidentBytes bound the resident_bytes setting (persona-extension.json): the hub's
	// standing room is 4, 8 or 16 KB.
	MinResidentBytes = 800
	MaxResidentBytes = 16384

	// Exact byte-tier boundary constants for v0.6 AllocateStandingBudget(B).
	BudgetTierMin  = MinResidentBytes // 800
	BudgetTier1400 = 1400
	BudgetTier2K   = 2048
	BudgetTier4K   = 4096
	BudgetTier6K   = 6144
	BudgetTier8K   = 8192
	BudgetTier12K  = 12288
	BudgetTierMax  = MaxResidentBytes // 16384

	// Explicit per-line frame overhead reserve constants: 3 B hub bullet/newline + 5 B section tag = 8 B/line.
	StandingTagBytes          = 5
	StandingLineOverheadBytes = residentOverhead + StandingTagBytes // 8
	StandingEstBytesPerLine   = 145
	StandingMinEstLines       = 5

	// Compact-mode threshold and rune baseline aligned with ledger/map.go compactMaxRunes = 65.
	CompactModeMaxBudget = BudgetTier6K // 6144
	CompactMaxRunes      = 65
	CompactBodyMaxBytes  = CompactMaxRunes * 3 // 195 B UTF-8 baseline (never destructive 125 B truncation)

	// workflow_policy Band 2 sub-quota and 60-day quiet-decay guardrails.
	WorkflowPolicyBand2MaxShare = 0.25
	WorkflowPolicyDecayDays     = 60

	// Pre-compilation Hub rulebook.Cache semantic dedup thresholds.
	HubRulebookDedupJaccard = 0.48
	HubRulebookDedupOverlap = 0.65
	HubRulebookDedupShared  = 6

	// Standing budget allocator modes (v05 legacy three-tier vs v06 continuous elastic allocator for M3 A/B).
	StandingAllocV05 = "v05"
	StandingAllocV06 = "v06"

	// HardContractLimit caps [硬] lines at 4 KB in legacy v0.5 mode; HardContractLimit16K is legacy v0.5 16 KB cap.
	HardContractLimit    = 3
	HardContractLimit16K = 10

	// PolarityShare is the default cap for an unspecified contract polarity; specific polarities use polarityShareOf
	// (check <= 45%, act <= 35%, communicate <= 30%, route <= 30%).
	PolarityShare = 0.35
	// GroupShare caps any single non-generic occasion/type class ("<facet>:<type>") within a section's effective room.
	GroupShare = 0.20

	// Per-line maximum lengths in bytes by section.
	HotTextMost       = 260
	GuardrailTextMost = 240
	ProfileTextMost   = 240
	PrincipleTextMost = 340
	ContractTextMost  = 360
	residentTextMost  = 340

	// sameRule is the bigram Jaccard threshold above which two standing lines are treated as duplicates.
	sameRule = 0.45
	// sameCoverageOverlap / sameCoverageShared define L1 semantic coverage overlap (Overlap >= 0.60).
	sameCoverageOverlap = 0.60
	sameCoverageShared  = 6
	// sameColdRule / sameColdShared catch near-duplicate cold-start L0 lines.
	sameColdRule   = 0.45
	sameColdShared = 12
	// coldDedupTop is how many of a cold-start section's best lines are clustered (more never fit in 16 KB).
	coldDedupTop = 240
	// rankHot is the expanded first hot-slot rank (999..992 for 7-8 entries), strictly above
	// rankStand=989. rankHotLegacy preserves the original 995..990 band when six or fewer winners
	// fit above rankStand; rankStand is the first main-section rank and decreases from there.
	rankHot       = 999
	rankHotLegacy = 995
	rankStand     = 989
	// residentOverhead is what the hub adds to each line ("- " and a line end).
	residentOverhead = 3

	hardTagPrefix = "[硬]"
)

// hotRankBase keeps the legacy rank band whenever every selected hot entry stays strictly
// above rankStand, and switches to the expanded 999-base only for seven or eight winners.
func hotRankBase(hotCount int) int {
	if hotCount > rankHotLegacy-rankStand {
		return rankHot
	}
	return rankHotLegacy
}

// Short section tags prepended to standing lines (5 bytes each).
const (
	GuardrailTag = "[界]"
	ProfileTag   = "[画]"
	PrincipleTag = "[原]"
	HardTag      = hardTagPrefix

	pendingCorrectionTag = "[当场纠正]"
	sceneCatalogTag      = "[场合]"
)

// Standing profile modes:
//
//   - StandingProfileLegacy ("legacy", default) keeps the v05/v06 band allocator, budgets, output
//     structure and serialization exactly as before; switching back is a rollback.
//   - StandingProfileCore15 ("core15") replaces the standing nucleus with a deterministic selection of
//     at most Core15MaxRules current rules/guardrails under the locked five-level priority cascade,
//     a 1,600 B rule-segment cap and the 8,192 B total standing cap. The answer declares
//     standing_bytes=8192 so the Hub caps the channel at 8192 regardless of the owner setting.
//
// The selected list is runtime data derived from each entry's pin/priority metadata; no personal rule
// text or concrete roster is ever written into this repository.
const (
	StandingProfileLegacy        = "legacy"
	StandingProfileCore15        = "core15"
	StandingProfileApplicability = "applicability"
	StandingProfileNucleus4K     = "nucleus4k"

	// StandingProfileEnv overrides the resolved profile, following the extension's existing
	// ENKEEP_OVERVIEW_STANDING / ENKEEP_STANDING_AUTO_PROMOTE env-override convention.
	StandingProfileEnv = "ENKEEP_STANDING_PROFILE"

	// Nucleus4KTotalBudgetBytes is the standing-channel tier declared to the Hub.
	// Nucleus4k membership and rendering are independent of size; the two
	// watermarks are warning lines only.
	Nucleus4KTotalBudgetBytes = 4096
	Nucleus4KMainWarnBytes    = 5632
	Nucleus4KOtherWarnBytes   = 4608
	Nucleus4KDemotedRankMin   = 760
	Nucleus4KDemotedRankMax   = 880
	Nucleus4KRankBase         = 990
	Nucleus4KSlot             = "nucleus4k"

	// ApplicabilityMaxResidentBytes is the standing byte ceiling for the
	// applicability standing profile (matching the hub's 32768-byte tier).
	ApplicabilityMaxResidentBytes = 32768
	// ApplicabilityRankBase is the top wire rank assigned in descending retention
	// priority order under the applicability standing profile.
	ApplicabilityRankBase = 990
	// ApplicabilitySlot is the ExitTrace slot label for applicability standing lines.
	ApplicabilitySlot = "applicability"

	Core15MaxRules            = 15
	Core15RuleBudgetBytes     = 1600
	Core15TotalBudgetBytes    = 8192
	Core15ViolationWindowDays = 60

	// Core15RankBase is the top wire rank assigned in priority order (15 lines -> 990..976), keeping
	// the core15 order identical to the selector order through the standing-first rank sort.
	Core15RankBase = 990

	// Core15Slot is the ExitTrace slot label for a core15 nucleus line.
	Core15Slot = "core15"

	// Core15HardFloorSeats is the deterministic quota reserved for active hard rules
	// (status=hard ledger rules including high-frequency violation-promoted extracted
	// rules, and lines carrying the [硬] marker) when the cascade cut would otherwise
	// let a single [界] anti-misread layer monopolize the 15 seats / 1600 B segment.
	// It is a selection floor, not a static roster: the chosen rules are runtime data
	// and the floor only swaps in hard rules the plain cascade cut excluded.
	Core15HardFloorSeats = 5
	// Core15HardViolationPromoteCount is the cumulative violation count that qualifies
	// an extracted hard rule for the floor even without user confirmation (the ledger's
	// own violation-promotion threshold class).
	Core15HardViolationPromoteCount = 3
)

// NormalizeStandingProfile canonicalizes the standing profile; empty or unknown values default
// to legacy so every existing caller and serialized output stays unchanged.
func NormalizeStandingProfile(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case StandingProfileCore15:
		return StandingProfileCore15
	case StandingProfileApplicability:
		return StandingProfileApplicability
	case StandingProfileNucleus4K:
		return StandingProfileNucleus4K
	default:
		return StandingProfileLegacy
	}
}

// ClampResidentBytes bounds a resident_bytes setting to [MinResidentBytes, MaxResidentBytes]; 0 or less means the
// default ResidentBytes.
func ClampResidentBytes(n int) int {
	if n <= 0 {
		return ResidentBytes
	}
	return max(MinResidentBytes, min(MaxResidentBytes, n))
}

// ClampResidentBytesForProfile bounds a resident_bytes setting for profile:
// applicability allows up to ApplicabilityMaxResidentBytes (32768), while
// legacy, nucleus4k and core15 keep [MinResidentBytes, MaxResidentBytes].
func ClampResidentBytesForProfile(n int, profile string) int {
	switch NormalizeStandingProfile(profile) {
	case StandingProfileApplicability:
		if n <= 0 {
			return ResidentBytes
		}
		return max(MinResidentBytes, min(ApplicabilityMaxResidentBytes, n))
	default:
		if n <= 0 {
			return ResidentBytes
		}
		return max(MinResidentBytes, min(MaxResidentBytes, n))
	}
}

// StandingBudget holds the mathematically verified v0.6 continuous elastic standing budget allocation
// over B in [BudgetTierMin=800, BudgetTierMax=16384].
//
// Invariants across all 15,585 integer budgets B in [800, 16384]:
//   - Cap0 + Cap1A + Cap1B + Cap2 + Cap3 + OverheadReserve == B
//   - Cap3 >= 0.15 * NetBytes > 0 (Band 3 is the strict remainder)
//   - At B = 4096, (Cap1B + MaxProfileLines * StandingLineOverheadBytes) / B == 449/4096 = 10.96% <= 12%
type StandingBudget struct {
	Total             int
	EstMaxLines       int
	OverheadReserve   int
	NetBytes          int
	Cap0              int // Band 0: 7-day Hot Slot (dynamic 0..Cap0, unused spills back)
	Cap1A             int // Band 1A: [界] Anti-Misread Guardrail floor
	Cap1B             int // Band 1B: [画] Core Profile hard ceiling (never exceeded in Pass B)
	Cap2              int // Band 2: [硬]/[契] Contracts (locked before Band 3; workflow_policy <= 25%)
	Cap3              int // Band 3: [原] Principles (strict remainder)
	MaxHotLines       int
	MaxGuardrailLines int
	MaxProfileLines   int
	HardLimit         int
}

// AllocateStandingBudget computes the continuous elastic standing budget allocation across the full
// domain B in [800, 16384] using exact byte-tier constants, explicit 8 B/line overhead reserve
// (residentOverhead=3 + 5 B tag), and Band 3 as the strict remainder.
func AllocateStandingBudget(budget int) StandingBudget {
	b := ClampResidentBytes(budget)
	estMaxLines := max(StandingMinEstLines, (b+StandingEstBytesPerLine-1)/StandingEstBytesPerLine)
	overhead := StandingLineOverheadBytes * estMaxLines
	bNet := b - overhead

	alpha := 0.0
	if b > BudgetTier4K {
		alpha = math.Min(1.0, float64(b-BudgetTier4K)/float64(BudgetTierMax-BudgetTier4K))
	}
	beta := 0.0
	if b < BudgetTier4K {
		beta = math.Min(1.0, float64(BudgetTier4K-b)/float64(BudgetTier4K-BudgetTierMin))
	}

	cap0Rate := 0.09
	cap0Cap := 950
	if b >= BudgetTier12K {
		cap0Rate = HotSlotShare16K
		cap0Cap = HotSlotMaxBytes16K
	}
	var cap0 int
	if b >= BudgetTier12K {
		cap0 = min(int(math.Floor(cap0Rate*float64(b))), cap0Cap)
	} else {
		cap0 = min(int(math.Floor(cap0Rate*float64(bNet))), cap0Cap)
	}
	cap1A := min(int(math.Floor((0.11+0.04*beta)*float64(bNet))), 1400)
	cap1B := min(int(math.Floor((0.11-0.03*alpha)*float64(bNet))), 1150)
	cap2 := int(math.Floor((0.51 - 0.02*beta + 0.02*alpha) * float64(bNet)))
	cap3 := bNet - (cap0 + cap1A + cap1B + cap2)

	maxHot := HotSlotMax16K
	switch {
	case b < BudgetTier2K:
		maxHot = 1
	case b <= BudgetTier6K:
		maxHot = 2
	case b < BudgetTier12K:
		maxHot = 3
	}

	maxGuard := 10
	switch {
	case b < BudgetTier1400:
		maxGuard = 1
	case b < BudgetTier2K:
		maxGuard = 2
	case b <= BudgetTier4K:
		maxGuard = 4
	case b < BudgetTier12K:
		maxGuard = 6
	}

	maxProf := 3 + int(math.Round(4*alpha))
	switch {
	case b < BudgetTier1400:
		maxProf = 1
	case b < BudgetTier2K:
		maxProf = 2
	}

	hardLim := 6 + int(math.Round(8*alpha))
	switch {
	case b < BudgetTier1400:
		hardLim = 2
	case b < BudgetTier2K:
		hardLim = 3
	case b < BudgetTier4K:
		hardLim = 4
	}

	return StandingBudget{
		Total:             b,
		EstMaxLines:       estMaxLines,
		OverheadReserve:   overhead,
		NetBytes:          bNet,
		Cap0:              cap0,
		Cap1A:             cap1A,
		Cap1B:             cap1B,
		Cap2:              cap2,
		Cap3:              cap3,
		MaxHotLines:       maxHot,
		MaxGuardrailLines: maxGuard,
		MaxProfileLines:   maxProf,
		HardLimit:         hardLim,
	}
}

// scaleStandingBudget deducts reservedNet (confirmed hard net bytes) from alloc.NetBytes
// and scales Cap0, Cap1A, Cap1B, Cap2 proportionally; Cap3 takes the strict remainder.
func scaleStandingBudget(alloc StandingBudget, reservedNet int) StandingBudget {
	if reservedNet <= 0 || alloc.NetBytes <= 0 {
		return alloc
	}
	rem := alloc.NetBytes - reservedNet
	if rem <= 0 {
		alloc.NetBytes, alloc.Cap0, alloc.Cap1A, alloc.Cap1B, alloc.Cap2, alloc.Cap3 = 0, 0, 0, 0, 0, 0
		return alloc
	}
	scale := float64(rem) / float64(alloc.NetBytes)
	out := alloc
	out.NetBytes = rem
	out.Cap0 = int(math.Floor(float64(alloc.Cap0) * scale))
	out.Cap1A = int(math.Floor(float64(alloc.Cap1A) * scale))
	out.Cap1B = int(math.Floor(float64(alloc.Cap1B) * scale))
	out.Cap2 = int(math.Floor(float64(alloc.Cap2) * scale))
	out.Cap3 = rem - (out.Cap0 + out.Cap1A + out.Cap1B + out.Cap2)
	return out
}

// HardContractLimitFor returns the maximum number of [硬] tagged contracts allowed for a standing room size
// under the v0.6 continuous elastic budget allocator (2 at 800 B, 3 at 1400 B, 4 at 2 KB, 6 at 4 KB, 14 at 16 KB).
func HardContractLimitFor(total int) int {
	return AllocateStandingBudget(total).HardLimit
}

func hardContractLimitForV05(total int) int {
	if total <= BudgetTier4K {
		return HardContractLimit
	}
	if total >= BudgetTier12K {
		return HardContractLimit16K
	}
	return min(HardContractLimit16K, max(HardContractLimit, HardContractLimit+(total-BudgetTier4K)*(HardContractLimit16K-HardContractLimit)/BudgetTier8K))
}

func hotSlotLimits(total int) (maxBytes, maxCount int) {
	switch {
	case total >= BudgetTier12K:
		return min(int(float64(total)*HotSlotShare16K), HotSlotMaxBytes16K), HotSlotMax16K
	case total > BudgetTier4K:
		return min(int(float64(total)*0.09), 700), 3
	default:
		return min(int(float64(total)*HotSlotShare), HotSlotMaxBytes), HotSlotMax
	}
}

func guardrailLimits(total int) (maxBytes, maxCount int) {
	switch {
	case total >= BudgetTier12K:
		return GuardrailMaxBytes16K, GuardrailMax16K
	case total > BudgetTier4K:
		return 800, 6
	default:
		return min(int(float64(total)*0.18), GuardrailMaxBytes4K), GuardrailMax4K
	}
}

// RulebookRule is a read-only projection of one active Hub managed rulebook entry (e.g. sample-rulebook)
// passed into standing compilation to enforce zero managed-rulebook duplicates in memsrc.
type RulebookRule struct {
	ID          string
	Rulebook    string
	Key         string
	Group       string
	Text        string
	CompactText string
	ExtID       string
	Tags        []string
}

// ResidentOptions configures optional v0.6 standing compilation gates and allocator A/B selection.
type ResidentOptions struct {
	// AllocMode selects StandingAllocV06 (default, empty) or StandingAllocV05 (legacy three-tier).
	// The reserved value StandingProfileCore15 also selects the core15 selector through the
	// compileStandingWithOptions effective-options projection (which copies AllocMode).
	AllocMode string
	// StandingProfile selects the core15 nucleus explicitly ("" / "legacy" keeps the v05/v06 allocator;
	// "core15" runs the deterministic <=15-rule priority selection). Direct ResidentWithinWithOptions callers
	// use this field; the memory.entries page path threads the resolved profile via Params and AllocMode.
	StandingProfile string
	// HubRulebook holds the active read-only snapshot from rulebook.Cache for pre-compile dedup.
	HubRulebook []RulebookRule
	// Tombstones holds shared lineage rejection tombstones enforced across all bands including Band 0.
	Tombstones []entry.LineageTombstone
	// AsOfDay (YYYY-MM-DD) evaluates workflow_policy 60-day quiet decay; empty defaults to nowFn().
	AsOfDay string
	// UnifiedLine enables the shared exitline formatter for standing lines (false keeps the
	// legacy FormatResidentLine path byte-identical).
	UnifiedLine bool
	// UnifiedLineOptions configures the shared exitline formatter when UnifiedLine is true.
	UnifiedLineOptions *exitline.Options
	// UnifiedLineContext supplies deployment facts for pure applicability readings when UnifiedLine is true.
	UnifiedLineContext settle.ClaimsContext
	// UnifiedLineAudit, when non-nil and UnifiedLine is true, receives aggregated line audit stats.
	UnifiedLineAudit *exitline.AuditStats
	// ClaimsSource supplies per-entry claims resolution inputs (persisted
	// Claims, two-level member lookup, per-entry corrections, main space names,
	// closed to-dos) when claims_read is "on".
	ClaimsSource *exitline.ClaimsSource
	// WireApplicabilityActive reports whether folded applicability triples
	// (where/who/when) will be attached for Hub delivery. When false under
	// claims_read=on, context-unaware exits omit entries carrying user-grade
	// partial exclusions (where/who/when) so those exclusions are never breached.
	WireApplicabilityActive bool
	// WireFoldOptions, when non-nil alongside WireApplicabilityActive, carries
	// the exact Hub wire-folding inputs (HubReincluded, ExpectedHubSystemID,
	// PlaceIndex, Source, Reader) so standing selection pre-excludes wire
	// NoSend candidates before deducting standing budget using the same helper
	// as wire export.
	WireFoldOptions *WireFoldOptions
	// NonMainEntityRecallVerified reports whether entity-triggered recall has been
	// verified outside the main conversation. While false (the default under
	// StandingProfileApplicability), non-sensitive confirmed personal detail items
	// stay in the standing list alongside basic identity; once true, basic identity
	// remains standing while personal details move to on-demand entity recall.
	NonMainEntityRecallVerified bool
	// YieldStats, when non-nil under StandingProfileApplicability, receives the
	// per-tier count of candidates yielded due to the standing byte budget.
	YieldStats *StandingYieldStats
	// ActiveSources optionally maps active KB/file source references to true (and
	// retired references to false) so standing compilation can filter out entries
	// citing retired sources via entry.HasRetiredSourceRef. Nil fails open.
	ActiveSources map[string]bool

	// classifyCache is an optional pass-scoped cache created inside
	// compileStandingWithOptions and discarded on return (never retained).
	classifyCache *standingClassifyCache
	// wireBackingFn resolves live backing entries matching wire export's
	// evalWirePoolItemCore input set during standing wire-NoSend pre-exclusion.
	wireBackingFn func(Candidate) []*entry.Entry
	// wirePreExcludeAudit, when non-nil, accumulates wire audit records for
	// candidates pre-excluded as NoSend (deduplicated by ID) so StandingEntriesWith
	// reports complete NoSend counts/IDs/reasons alongside standingItems.
	wirePreExcludeAudit *WireApplicabilityAudit
	ExitQuarantine      *entry.ExitQuarantine
	// SpaceDomains optionally supplies Hub-resolved space -> domain overrides.
	SpaceDomains map[string]string
}

type polarityTextKey struct {
	text string
	hint string
}

const (
	// Hard per-pass caps for temporary classification and bigram caches so
	// live heap overhead stays strictly bounded even on very large pools;
	// entries beyond the cap fall back directly to uncached computation.
	standingClassifyCacheMaxEntries = 8192
	residentBigramCacheMaxEntries   = 2048
	residentBigramCacheMaxBytes     = 2 << 20 // 2 MiB estimated live budget
	coldDedupCacheMaxEntries        = 2048
	contractBigramCacheMaxEntries   = 2048
)

// standingClassifyCache memoizes pure permission polarity and v0.6 memory class
// classifications strictly within a single compileStandingWithOptions pass,
// bounded by a hard entry cap so repeated evaluations avoid redundant regex
// scans without unbounded pass heap growth or cross-call retention.
type standingClassifyCache struct {
	entryPolarity map[*entry.Entry]string
	textPolarity  map[polarityTextKey]string
	entryClass    map[*entry.Entry]entry.MemoryClass
	total         int
	maxEntries    int // 0 uses standingClassifyCacheMaxEntries
}

func (c *standingClassifyCache) capLimit() int {
	if c.maxEntries > 0 {
		return c.maxEntries
	}
	return standingClassifyCacheMaxEntries
}

func (c *standingClassifyCache) permissionPolarity(text, hint string) string {
	if c == nil {
		return entry.ClassifyPermissionPolarity(text, hint)
	}
	k := polarityTextKey{text: text, hint: hint}
	if v, ok := c.textPolarity[k]; ok {
		return v
	}
	v := entry.ClassifyPermissionPolarity(text, hint)
	if c.total < c.capLimit() {
		if c.textPolarity == nil {
			c.textPolarity = make(map[polarityTextKey]string, 128)
		}
		c.textPolarity[k] = v
		c.total++
	}
	return v
}

func (c *standingClassifyCache) entryPermissionPolarity(e *entry.Entry) string {
	if c == nil || e == nil {
		return entry.ClassifyEntryPermissionPolarity(e, "")
	}
	if v, ok := c.entryPolarity[e]; ok {
		return v
	}
	// Delegate directly to entry.ClassifyEntryPermissionPolarityWith without
	// writing newly concatenated joined strings into c.textPolarity.
	v := entry.ClassifyEntryPermissionPolarityWith(e, "", entry.ClassifyPermissionPolarity)
	if c.total < c.capLimit() {
		if c.entryPolarity == nil {
			c.entryPolarity = make(map[*entry.Entry]string, 128)
		}
		c.entryPolarity[e] = v
		c.total++
	}
	return v
}

func (c *standingClassifyCache) memoryClassV06(e *entry.Entry) entry.MemoryClass {
	if c == nil || e == nil {
		return entry.ClassifyMemoryClassV06(e)
	}
	if v, ok := c.entryClass[e]; ok {
		return v
	}
	v := entry.ClassifyMemoryClassV06(e)
	if c.total < c.capLimit() {
		if c.entryClass == nil {
			c.entryClass = make(map[*entry.Entry]entry.MemoryClass, 128)
		}
		c.entryClass[e] = v
		c.total++
	}
	return v
}

func estimateBigramSetBytes(key string, bs norm.BigramSet) int {
	return len(key) + len(bs.Canon()) + cap(bs.Values())*8 + 128
}

// residentBigramCache lazily computes and reuses canonical BigramSets for
// stripped and coldCore texts strictly within one resident selection pass,
// bounded by hard entry and estimated byte budgets; lookups beyond either
// budget fall back to direct computation without growing the map.
type residentBigramCache struct {
	stripped   map[string]norm.BigramSet
	cold       map[string]norm.BigramSet
	entries    int
	estBytes   int
	maxEntries int // 0 uses residentBigramCacheMaxEntries
	maxBytes   int // 0 uses residentBigramCacheMaxBytes
}

func (c *residentBigramCache) limits() (maxEntries, maxBytes int) {
	maxEntries = c.maxEntries
	if maxEntries <= 0 {
		maxEntries = residentBigramCacheMaxEntries
	}
	maxBytes = c.maxBytes
	if maxBytes <= 0 {
		maxBytes = residentBigramCacheMaxBytes
	}
	return maxEntries, maxBytes
}

func (c *residentBigramCache) strippedSet(raw string) norm.BigramSet {
	if bs, ok := c.stripped[raw]; ok {
		return bs
	}
	bs := norm.NewBigramSet(StripStandingTag(raw))
	maxEntries, maxBytes := c.limits()
	sz := estimateBigramSetBytes(raw, bs)
	if c.entries < maxEntries && c.estBytes+sz <= maxBytes {
		if c.stripped == nil {
			c.stripped = make(map[string]norm.BigramSet, 64)
		}
		c.stripped[raw] = bs
		c.entries++
		c.estBytes += sz
	}
	return bs
}

func (c *residentBigramCache) coldSet(raw string) norm.BigramSet {
	if bs, ok := c.cold[raw]; ok {
		return bs
	}
	bs := norm.NewBigramSet(coldCore(raw))
	maxEntries, maxBytes := c.limits()
	sz := estimateBigramSetBytes(raw, bs)
	if c.entries < maxEntries && c.estBytes+sz <= maxBytes {
		if c.cold == nil {
			c.cold = make(map[string]norm.BigramSet, 64)
		}
		c.cold[raw] = bs
		c.entries++
		c.estBytes += sz
	}
	return bs
}

func coldAlikeSets(a, b norm.BigramSet) bool {
	la, lb := a.Len(), b.Len()
	if la < sameColdShared || lb < sameColdShared {
		return false
	}
	inter := norm.SharedSets(a, b)
	return inter >= sameColdShared && float64(inter)/float64(min(la, lb)) >= sameColdRule
}

const (
	extraKindRulebookDedup = "rulebook_dedup"
	extraKindStandingAlloc = "standing_alloc"
	extraKindTombstone     = "lineage_tombstone"
)

// NormalizeStandingAllocMode canonicalizes a standing allocator mode string ("v05" or "v06", defaulting to "v06").
// Reserved profile values ("core15", "applicability") pass through so the profile survives the
// compileStandingWithOptions effective-options projection and reaches the corresponding branch.
func NormalizeStandingAllocMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case StandingAllocV05:
		return StandingAllocV05
	case StandingProfileCore15:
		return StandingProfileCore15
	case StandingProfileApplicability:
		return StandingProfileApplicability
	case StandingProfileNucleus4K:
		return StandingProfileNucleus4K
	default:
		return StandingAllocV06
	}
}

// RulebookDedupExtras wraps read-only active Hub rulebook rules into carrier Extras (with empty Entry.ID so
// memsrc.go never emits them into memory.entries while extrasFingerprint invalidates caches on any change).
func RulebookDedupExtras(rules []RulebookRule) []Extra {
	if len(rules) == 0 {
		return nil
	}
	out := make([]Extra, 0, len(rules))
	for _, r := range rules {
		if strings.TrimSpace(r.Text) == "" && strings.TrimSpace(r.CompactText) == "" {
			continue
		}
		var cov []string
		if extID := strings.TrimSpace(r.ExtID); extID != "" {
			cov = []string{extID}
		}
		out = append(out, Extra{
			Entry: Entry{
				Text:     strings.TrimSpace(r.Text),
				Subjects: slices.Clone(r.Tags),
			},
			L1Kind:     extraKindRulebookDedup,
			Body:       strings.TrimSpace(r.CompactText),
			Group:      strings.TrimSpace(r.Key),
			Dimension:  strings.TrimSpace(r.Group),
			Suffix:     strings.TrimSpace(r.Rulebook),
			Last:       strings.TrimSpace(r.ID),
			CoveredIDs: cov,
		})
	}
	return out
}

// StandingAllocExtra returns a carrier Extra selecting StandingAllocV05 or StandingAllocV06 for hardeval A/B
// calls routed through HubPageWith / CompileResident without modifying memsrc.go.
func StandingAllocExtra(mode string) Extra {
	return Extra{
		L1Kind: extraKindStandingAlloc,
		Group:  NormalizeStandingAllocMode(mode),
	}
}

// LineageTombstoneExtras wraps shared rejection tombstones into carrier Extras (empty Entry.ID; hashed by
// extrasFingerprint) so standing compilation blocks tombstoned lineages across every band including Band 0.
func LineageTombstoneExtras(tombstones []entry.LineageTombstone) []Extra {
	if len(tombstones) == 0 {
		return nil
	}
	out := make([]Extra, 0, len(tombstones))
	for _, ts := range tombstones {
		c := ts.Canonical()
		if c.Empty() {
			continue
		}
		out = append(out, Extra{
			L1Kind:     extraKindTombstone,
			Group:      c.LedgerRef,
			Dimension:  c.MarkedBy,
			CoveredIDs: c.EvidenceIDs,
			Body:       c.TextFingerprint,
			Last:       c.MarkedAt,
			Suffix:     c.Reason,
		})
	}
	return out
}

// Bucket names for four-section + hot-slot standing selection.
const (
	BucketHot       = "hot"
	BucketGuardrail = "guardrail"
	BucketProfile   = "profile"
	BucketPrinciple = "principle"
	BucketContract  = "contract"
)

// Candidate is one entry that may stand: a hot-slot entry (Pinned, Fast-Path, or high-violation ledger rule),
// an anti-misread guardrail, an L1/Ledger/Portrait item, or an uncovered/cold-start L0 entry.
type Candidate struct {
	ID    string
	Text  string
	Kind  string // entry.KindRules or entry.KindUnderstanding
	Score int
	// Days (independent quotes/evidence count) and Last (newest evidence day) break ties in score.
	Days int
	Last string
	// Bucket is BucketHot, BucketGuardrail, BucketProfile, BucketPrinciple, or BucketContract
	// (inferred from Kind/Facet when empty).
	Bucket string
	// L1 marks an L1 overview pattern or curated ledger/portrait standing item (false for raw L0 entries).
	L1 bool
	// UserOwned marks a genuinely user-sovereign T0 entry (SelfReport, FromOnboarding, Pinned, or user-edited).
	UserOwned bool
	// UserEdited marks an entry, ledger rule, or portrait claim whose wording was explicitly edited/locked by the user.
	UserEdited bool
	// Pinned marks a user-pinned entry (ranks first inside the hot slot).
	Pinned bool
	// Hard marks a hard contract candidate (at most HardContractLimitFor(total) receive [硬] in Band 2).
	Hard bool
	// Polarity is a contract's action direction (act/check/communicate/route).
	Polarity string
	// Facet is the source facet ("persona", "judgement", "workflow", "interaction", ...).
	Facet string
	// Dimension is a principle's cognitive dimension (decision/thinking/reaction/attention/communication).
	Dimension string
	// Group is the non-generic class GroupShare caps ("<facet>:<type>"); "" is uncapped.
	Group string

	// v0.5 semantic coverage, ledger priority, guardrail, and ExitTrace metadata (all optional).
	CoveredIDs              []string // L0/seed IDs explicitly covered by this L1 pattern or ledger rule (may be lineage-expanded for L0 dedup)
	ReadingIDs              []string // unflattened backing IDs passed to exitline.ReadingFromEntriesResolved under claims_read=on
	wireBackingIDs          []string // raw backing IDs matching evalWirePoolItemCore (r.CoveredIDs / cl.EvidenceIDs / x.Evidence)
	wireBackingSet          bool     // distinguishes explicit empty wireBackingIDs from direct ResidentWithinWithOptions callers
	ViolationCount          int      // cumulative recorded violation count
	RecentViol14d           int      // violations in the last 14 days (promotes to Band 0 when >= 2)
	SeedConfirmed           bool     // user-confirmed seed (eligible for uncovered L1 fallback)
	FromLedger              bool     // compiled from ledger-state.json (ResidentLedgerItem)
	GuardrailExempt         bool     // pure anti-misread guardrail exempt from sensitive eviction
	HardReason              string   // user_confirmed | seed_hard | violation_promoted
	ConfirmedBy             string   // user | seed | evidence_auto (projected from ResidentLedgerItem)
	DirectEvidenceConfirmed bool     // hard rule backed by >=2 distinct days of strict direct user quotes
	Origin                  string   // ledger rule origin (projected from ResidentLedgerItem)
	TraceKind               string   // ExitTraceItem.Kind hint: entry | ledger_rule | guardrail | portrait_claim

	// v0.6 lineage penetration, MemoryClassV06, permission polarity, conflict ranking, and violation days (optional).
	LedgerRef          string   // canonical ledger rule ID (e.g. "lg-..." or "lr-...")
	EvidenceIDs        []string // backing L0 entry IDs (normalized base IDs, @ref@day stripped)
	Subjects           []string // optional topic/key tags for Hub rulebook semantic-key dedup
	MemoryClassV06     string   // universal_contract | workflow_policy | env_procedure | ephemeral
	PermissionPolarity string   // grant_or_relax | restrict_or_verify | neutral
	RankScore          float64  // tie-breaking rank score
	DemotedByConflict  bool     // conflict loser (0.5x rank demotion)
	ViolationDays      int      // distinct violation days for Tier 1 [硬] sorting
	RecentViol60d      int      // violations/counter-examples in the last 60 days (core15 final sort key)
	// AnchorTerms carries structured object anchors projected from a curated entry's fields
	// (Object / Impact.Object / Scopes / World subject-target). It is read ONLY by the
	// core15 no-anchor ranking key; the legacy allocator never reads it, so legacy selection is
	// unchanged. Synthetic/direct callers may instead populate Subjects.
	AnchorTerms []string
	// ApplicabilityReading and ApplicabilityCorrections carry the resolved reading
	// populated under StandingProfileApplicability so evidence-ordered budget
	// yielding reuses the single reading pass. Unused by legacy and core15.
	ApplicabilityReading     *settle.ClaimsReading
	ApplicabilityCorrections []settle.ClaimsCorrection
	// BasicIdentity marks basic user identity lines that always remain standing
	// under StandingProfileApplicability. PersonalDetail marks non-sensitive
	// personal detail lines retained in standing until non-main entity recall is
	// verified, then moved to on-demand recall. Scope carries optional ledger
	// scope metadata ("project:<slug>") for tier classification when no backing
	// reading is present. Unused by legacy and core15.
	BasicIdentity      bool
	PersonalDetail     bool
	Scope              string
	LedgerStatus       string // "hard" | "active" | "proposed" (projected from ResidentLedgerItem)
	PortraitSourceKind string // "ledger_synced" | "self_statement" | ... (projected from PortraitExportClaim)
	// FallbackShort holds the shortest valid confirmed/sovereign carrier merged from
	// the same canonical lineage during consolidateCanonicalLineageCarriers. When the
	// primary long carrier exceeds tight standing budget, FallbackShort may occupy the
	// standing seat while the full long carrier stays in dynamic recall (zero loss).
	FallbackShort *Candidate
	// Domain ("general" | "work" | "life" | "health") carries structured
	// Contract 2 domain metadata for StandingProfileNucleus4K. Unused by legacy/core15.
	Domain        string
	Pending       bool
	ruleExecutors []string
}

// polarityShareOf returns the anti-monopoly polarity cap within Band 2:
// check <= 45%, act <= 35%, communicate <= 30%, route <= 30%.
func polarityShareOf(pol string) float64 {
	switch pol {
	case "check":
		return 0.45
	case "act":
		return 0.35
	case "communicate":
		return 0.30
	case "route":
		return 0.30
	default:
		return PolarityShare
	}
}

// StandingPrefix returns the lightweight semantic tier tag prepended to standing lines:
//   - BucketGuardrail: GuardrailTag "[界]"
//   - BucketProfile: ProfileTag "[画]"
//   - BucketPrinciple: PrincipleTag "[原]"
//   - BucketContract: "" (the [硬] tags are applied deterministically inside ResidentWithin)
func StandingPrefix(bucket string, hard bool, polarity string) string {
	switch bucket {
	case BucketGuardrail:
		return GuardrailTag
	case BucketProfile:
		return ProfileTag
	case BucketPrinciple:
		return PrincipleTag
	default:
		return ""
	}
}

// StripStandingTag removes a leading section tag (current or pre-0.5 form) from a standing line.
func StripStandingTag(s string) string {
	for _, t := range []string{GuardrailTag, ProfileTag, PrincipleTag, HardTag, pendingCorrectionTag, sceneCatalogTag, "[契]", "[热]", "【边界】", "【护栏】", "【画像】", "【原则】", "【硬】"} {
		if rest, ok := strings.CutPrefix(s, t); ok {
			return rest
		}
	}
	return s
}

func (c Candidate) bucket() string {
	if c.Bucket != "" {
		return c.Bucket
	}
	if c.GuardrailExempt {
		return BucketGuardrail
	}
	if c.Facet == string(entry.Persona) {
		return BucketProfile
	}
	if c.Kind == entry.KindRules {
		return BucketContract
	}
	return BucketPrinciple
}

func (c Candidate) isPrimary() bool {
	return c.L1 || c.FromLedger
}

func (c Candidate) isHighPriorityFallback() bool {
	return c.UserOwned || c.SeedConfirmed || c.FromLedger || c.ViolationCount >= 2 || c.GuardrailExempt
}

func (c Candidate) isWorkflowPolicy() bool {
	return strings.EqualFold(strings.TrimSpace(c.MemoryClassV06), string(entry.ClassWorkflowPolicy))
}

// IsConfirmedHard reports whether c is a hard ledger rule carrying explicit user or
// confirmed-seed authority, or verified direct owner evidence on two distinct days.
// It delegates ledger authority to the shared entry predicate.
func (c Candidate) IsConfirmedHard() bool {
	if !c.FromLedger || !c.Hard {
		return false
	}
	if c.DirectEvidenceConfirmed {
		return true
	}
	return entry.IsConfirmedHardLedger(entry.LedgerStatusHard, c.Origin, c.ConfirmedBy, c.HardReason, c.UserOwned)
}

// IsAutoHard reports whether c is a hard candidate without explicit user or confirmed-seed
// ledger authority (covering violation-promoted and grandfathered overview hard contracts).
func (c Candidate) IsAutoHard() bool {
	if !c.Hard {
		return false
	}
	return !c.IsConfirmedHard()
}

// StandingGateSet declares which admission gates run inside admitStandingCandidate.
// Delete StandingGateSet and GateSetLegacyCandidate when the legacy standing profile retires.
type StandingGateSet uint8

const (
	// GateSetLegacyCandidate matches the legacy 3-gate admission path (tombstone, Hub rulebook,
	// 60d quiet decay) so legacy standing remains byte-identical for non-confirmed-hard candidates.
	GateSetLegacyCandidate StandingGateSet = iota + 1
	// GateSetApplicability runs the 5-gate applicability admission path (tombstone, Hub rulebook,
	// ephemeral/adhoc shell, assistant reporting script, unconfirmed grant_or_relax; no 60d decay)
	// with unified confirmed/auto hard handling.
	GateSetApplicability
)

func admitStandingCandidate(c Candidate, opts CompileOptions, asOfDay string, gates StandingGateSet) (admitted bool, disp, reason, coveredBy string) {
	// Shared lineage tombstone gate: blocks all bands including Band 0 hot slot.
	if len(opts.Tombstones) > 0 && matchesLineageTombstone(c, opts.Tombstones) {
		if c.IsConfirmedHard() {
			return false, entry.ExitDispExcluded, entry.ExitReasonLedgerTombstoned, ""
		}
		return false, entry.ExitDispExcluded, entry.ExitReasonDemotedByCounter, ""
	}
	// Pre-compilation Hub rulebook.Cache dedup gate.
	if len(opts.HubRulebook) > 0 {
		if matched, ref := matchesHubRulebook(c, opts.HubRulebook); matched {
			return false, entry.ExitDispCoveredByStanding, "", ref
		}
	}
	if gates == GateSetLegacyCandidate {
		// workflow_policy 60-day quiet decay gate (hard rules are exempt).
		if !c.Hard && c.isWorkflowPolicy() && c.Last != "" && asOfDay != "" {
			if age, ok := entry.AgeDays(c.Last, asOfDay); ok && age >= WorkflowPolicyDecayDays {
				return false, entry.ExitDispRecallOnly, entry.ExitReasonEphemeralExpired, ""
			}
		}
		return true, "", "", ""
	}
	if gates == GateSetApplicability {
		stripped := StripStandingTag(c.Text)
		if !c.IsConfirmedHard() && (strings.EqualFold(strings.TrimSpace(c.MemoryClassV06), string(entry.ClassEphemeral)) ||
			entry.IsAdhocIncidentShellText(stripped)) {
			r := entry.ExitReasonEphemeralExpired
			if c.IsAutoHard() {
				r = entry.ExitReasonAutoHardSafetyBlocked
			}
			return false, entry.ExitDispExcluded, r, ""
		}
		if !c.IsConfirmedHard() && entry.IsAssistantReportingScriptText(stripped) {
			r := entry.ExitReasonUntrustedAgentOnly
			if c.IsAutoHard() {
				r = entry.ExitReasonAutoHardSafetyBlocked
			}
			return false, entry.ExitDispExcluded, r, ""
		}
		if !c.IsConfirmedHard() && !(c.Pinned && c.UserOwned) && !(c.UserOwned || c.SeedConfirmed) {
			effPol := opts.classifyCache.permissionPolarity(stripped, c.PermissionPolarity)
			if effPol == entry.PermissionGrantOrRelax {
				r := entry.ExitReasonPendingUserConfirm
				if c.IsAutoHard() {
					r = entry.ExitReasonAutoHardSafetyBlocked
				}
				return false, entry.ExitDispRecallOnly, r, ""
			}
		}
	}
	return true, "", "", ""
}

// suppressGuardrailsByConfirmedHard removes non-ledger guardrail candidates from guardPool
// that share standing identity with any confirmed-hard ledger candidate in contPrimary.
func suppressGuardrailsByConfirmedHard(contPrimary, guardPool []Candidate) (keptGuard []Candidate, suppressedBy map[string]string) {
	if len(contPrimary) == 0 || len(guardPool) == 0 {
		return guardPool, nil
	}
	var confirmedHard []Candidate
	for _, h := range contPrimary {
		if h.IsConfirmedHard() {
			confirmedHard = append(confirmedHard, h)
		}
	}
	if len(confirmedHard) == 0 {
		return guardPool, nil
	}
	hardIdx := newStandingCoverageIndexFromSlice(confirmedHard)
	kept := make([]Candidate, 0, len(guardPool))
	var suppressed map[string]string
	for _, g := range guardPool {
		if g.FromLedger {
			kept = append(kept, g)
			continue
		}
		matchedHardID, _ := hardIdx.firstIdentityMatch(g)
		if matchedHardID != "" {
			if g.ID != "" {
				if suppressed == nil {
					suppressed = make(map[string]string)
				}
				suppressed[g.ID] = matchedHardID
			}
			continue
		}
		kept = append(kept, g)
	}
	return kept, suppressed
}

func isAllowedConfirmedHardAbsence(disp, reason, coveredBy string) bool {
	switch reason {
	case entry.ExitReasonLedgerTombstoned,
		entry.ExitReasonSupersededByHard,
		entry.ExitReasonSupersededByAuthority,
		entry.ExitReasonSensitiveSceneGated:
		return true
	}
	if disp == entry.ExitDispCoveredByStanding &&
		(strings.HasPrefix(coveredBy, "rb:") || strings.HasPrefix(coveredBy, "rulebook:")) {
		return true
	}
	return false
}

func netLineBytes(txt string) int {
	n := len(StripStandingTag(txt))
	if n < 1 {
		return 1
	}
	return n
}

// Resident picks the standing set from cands in the default ResidentBytes room.
func Resident(cands []Candidate) []Candidate {
	return ResidentWithin(cands, ResidentBytes, ResidentMost)
}

// ResidentWithin picks the standing set from cands in total bytes, at most most entries (most <= 0 means no count cap
// beyond per-band limits and total bytes) using the v0.6 continuous elastic budget allocator.
func ResidentWithin(cands []Candidate, total, most int) []Candidate {
	out, _ := residentWithinWithTrace(cands, total, most, false, ResidentOptions{})
	return out
}

// ResidentWithinWithTrace is ResidentWithin returning deterministic ExitTraceItems for every candidate evaluated.
func ResidentWithinWithTrace(cands []Candidate, total, most int) ([]Candidate, []entry.ExitTraceItem) {
	return residentWithinWithTrace(cands, total, most, true, ResidentOptions{})
}

// ResidentWithinWithOptions runs standing selection with explicit v0.6 options (AllocMode v05|v06,
// Hub rulebook.Cache snapshot dedup gate, shared lineage tombstones, and workflow_policy 60d decay clock).
func ResidentWithinWithOptions(cands []Candidate, total, most int, opts ResidentOptions) ([]Candidate, []entry.ExitTraceItem) {
	return residentWithinWithTrace(cands, total, most, true, opts)
}

func residentWithinWithTrace(cands []Candidate, total, most int, wantTrace bool, opts ResidentOptions) ([]Candidate, []entry.ExitTraceItem) {
	if opts.ExitQuarantine != nil {
		filtered := make([]Candidate, 0, len(cands))
		for _, c := range cands {
			if !opts.ExitQuarantine.Has(c.ID) {
				filtered = append(filtered, c)
			}
		}
		cands = filtered
	}
	if total <= 0 {
		total = ResidentBytes
	}
	allocMode := NormalizeStandingAllocMode(opts.AllocMode)
	asOfDay := strings.TrimSpace(opts.AsOfDay)
	if len(asOfDay) > 10 {
		asOfDay = asOfDay[:10]
	}
	if asOfDay == "" {
		asOfDay = nowFn().Format("2006-01-02")
	}

	// nucleus4k standing profile: <=4 KB zero-loss segmented standing nucleus with
	// generic admission filtering, conflict arbitration, retired-source guard, and
	// user-sovereign short-carrier fallback. Legacy/core15/applicability stay untouched.
	if NormalizeStandingProfile(opts.StandingProfile) == StandingProfileNucleus4K || allocMode == StandingProfileNucleus4K {
		return nucleus4KResident(cands, total, asOfDay, wantTrace, opts)
	}

	// applicability standing profile: applicability-first selector with unified line
	// formatting, 32768-byte ceiling, evidence-ordered yielding, and personal-detail
	// retention gating. The legacy v05/v06 path below stays untouched for ""/"legacy".
	if NormalizeStandingProfile(opts.StandingProfile) == StandingProfileApplicability || allocMode == StandingProfileApplicability {
		return applicabilityResident(cands, total, asOfDay, wantTrace, opts)
	}

	// core15 standing profile: a separate deterministic selector with its own safety gates and hard caps.
	// The legacy v05/v06 path below is untouched for ""/"legacy", so legacy selection and serialization
	// stay byte-identical. The profile arrives either via ResidentOptions.StandingProfile (direct callers
	// and tests) or via AllocMode="core15" (the memory.entries page path through compileStandingWithOptions).
	if NormalizeStandingProfile(opts.StandingProfile) == StandingProfileCore15 || allocMode == StandingProfileCore15 {
		return core15Resident(cands, asOfDay, wantTrace, opts)
	}

	var (
		hotPool                            []Candidate
		guardPool                          []Candidate
		profPrimary, profHigh, profCold    []Candidate
		contPrimary, contHigh, contCold    []Candidate
		princPrimary, princHigh, princCold []Candidate
		allInput                           []Candidate
	)
	blockedAdmitDisp := map[string]string{}
	blockedAdmitReason := map[string]string{}
	blockedAdmitCoveredBy := map[string]string{}
	blockedHotDisp := map[string]string{}
	blockedHotReason := map[string]string{}
	hotDupCoveredBy := map[string]string{}
	var confirmedHardInputs []Candidate

	for _, c := range cands {
		if strings.TrimSpace(c.Text) == "" {
			continue
		}
		b := c.bucket()
		c.Bucket = b
		if wantTrace {
			allInput = append(allInput, c)
		}
		if c.IsConfirmedHard() {
			confirmedHardInputs = append(confirmedHardInputs, c)
		}
		if ok, disp, reason, covBy := admitStandingCandidate(c, opts, asOfDay, GateSetLegacyCandidate); !ok {
			if c.ID != "" {
				blockedAdmitDisp[c.ID] = disp
				blockedAdmitReason[c.ID] = reason
				blockedAdmitCoveredBy[c.ID] = covBy
			}
			continue
		}
		// Band 0 Hot Slot safety gate: adhoc shells, S6 reporting scripts, ephemeral, and grant_or_relax polarity never enter Band 0
		// (confirmed-hard ledger rules are exempt from heuristic/ephemeral early cutoffs).
		if b == BucketHot && !c.IsConfirmedHard() {
			stripped := StripStandingTag(c.Text)
			if strings.EqualFold(strings.TrimSpace(c.MemoryClassV06), string(entry.ClassEphemeral)) {
				if c.ID != "" {
					blockedHotDisp[c.ID] = entry.ExitDispExcluded
					if c.IsAutoHard() {
						blockedHotReason[c.ID] = entry.ExitReasonAutoHardSafetyBlocked
					} else {
						blockedHotReason[c.ID] = entry.ExitReasonEphemeralExpired
					}
				}
				continue
			}
			if entry.IsAdhocIncidentShellText(stripped) {
				if c.ID != "" {
					blockedHotDisp[c.ID] = entry.ExitDispExcluded
					if c.IsAutoHard() {
						blockedHotReason[c.ID] = entry.ExitReasonAutoHardSafetyBlocked
					} else {
						blockedHotReason[c.ID] = entry.ExitReasonEphemeralExpired
					}
				}
				continue
			}
			if entry.IsAssistantReportingScriptText(stripped) {
				if c.ID != "" {
					blockedHotDisp[c.ID] = entry.ExitDispExcluded
					if c.IsAutoHard() {
						blockedHotReason[c.ID] = entry.ExitReasonAutoHardSafetyBlocked
					} else {
						blockedHotReason[c.ID] = entry.ExitReasonUntrustedAgentOnly
					}
				}
				continue
			}
			if !(c.Pinned && c.UserOwned) {
				effPol := opts.classifyCache.permissionPolarity(stripped, c.PermissionPolarity)
				if effPol == entry.PermissionGrantOrRelax {
					if c.ID != "" {
						blockedHotDisp[c.ID] = entry.ExitDispRecallOnly
						if c.IsAutoHard() {
							blockedHotReason[c.ID] = entry.ExitReasonAutoHardSafetyBlocked
						} else {
							blockedHotReason[c.ID] = entry.ExitReasonPendingUserConfirm
						}
					}
					continue
				}
			}
		}

		switch b {
		case BucketHot:
			hotPool = append(hotPool, c)
		case BucketGuardrail:
			guardPool = append(guardPool, c)
		case BucketProfile:
			switch {
			case c.isPrimary():
				profPrimary = append(profPrimary, c)
			case c.isHighPriorityFallback():
				profHigh = append(profHigh, c)
			default:
				profCold = append(profCold, c)
			}
		case BucketContract:
			switch {
			case c.isPrimary():
				contPrimary = append(contPrimary, c)
			case c.isHighPriorityFallback():
				contHigh = append(contHigh, c)
			default:
				contCold = append(contCold, c)
			}
		default:
			c.Bucket = BucketPrinciple
			switch {
			case c.isPrimary():
				princPrimary = append(princPrimary, c)
			case c.isHighPriorityFallback():
				princHigh = append(princHigh, c)
			default:
				princCold = append(princCold, c)
			}
		}
	}

	profHasPrimary := len(profPrimary) > 0
	contHasPrimary := len(contPrimary) > 0
	princHasPrimary := len(princPrimary) > 0

	sortHot(hotPool)
	sortGuardrails(guardPool)
	sortPrinciples(profPrimary)
	sortPrinciples(profHigh)
	sortPrinciples(profCold)
	sortContracts(contPrimary)
	sortContracts(contHigh)
	sortContracts(contCold)
	sortPrinciples(princPrimary)
	sortPrinciples(princHigh)
	sortPrinciples(princCold)

	if !profHasPrimary {
		profCold = dedupCold(append(profHigh, profCold...))
		profHigh = nil
	}
	if !contHasPrimary {
		contCold = dedupCold(append(contHigh, contCold...))
		contHigh = nil
	}
	if !princHasPrimary {
		princCold = dedupCold(append(princHigh, princCold...))
		princHigh = nil
	}

	taken := map[string]bool{}
	chosenSlot := map[string]string{}
	suppressedByHard := map[string]string{}
	var guardrailSuppressedByHard map[string]string
	guardPool, guardrailSuppressedByHard = suppressGuardrailsByConfirmedHard(contPrimary, guardPool)
	if guardrailSuppressedByHard == nil {
		guardrailSuppressedByHard = map[string]string{}
	}
	var allChosen []Candidate
	var allChosenStripped []norm.BigramSet
	var bgCache residentBigramCache
	allChosenIdx := newStandingCoverageIndex(len(cands))
	addChosen := func(c Candidate) {
		allChosen = append(allChosen, c)
		allChosenStripped = append(allChosenStripped, bgCache.strippedSet(c.Text))
		allChosenIdx.add(c)
	}

	alike := func(c Candidate) bool {
		if allChosenIdx.sharesIdentity(c) {
			return true
		}
		if len(allChosen) == 0 {
			return false
		}
		tcSet := bgCache.strippedSet(c.Text)
		cPrimary := c.isPrimary()
		var cColdSet norm.BigramSet
		cColdReady := false
		for i, x := range allChosen {
			if norm.JaccardSetsAtLeast(allChosenStripped[i], tcSet, sameRule) {
				return true
			}
			if !cPrimary && !x.isPrimary() && x.Bucket == c.Bucket {
				if !cColdReady {
					cColdSet = bgCache.coldSet(c.Text)
					cColdReady = true
				}
				if coldAlikeSets(bgCache.coldSet(x.Text), cColdSet) {
					return true
				}
			}
		}
		return false
	}
	atMost := func() bool { return most > 0 && len(allChosen) >= most }

	var hotChosen, guardChosen, profChosen, contChosen, princChosen []Candidate
	hotUsed, guardUsed, profUsed, contUsed, princUsed, hardUsed := 0, 0, 0, 0, 0, 0
	princGroups := map[string]int{}
	contPols, contGroups := map[string]int{}, map[string]int{}
	hardTagged := 0

	usedTotal := func() int { return hotUsed + guardUsed + profUsed + contUsed + princUsed + hardUsed }

	var lockedHard []Candidate
	refreshLockedHard := func() {
		lockedHard = lockedHard[:0]
		for _, c := range hotChosen {
			if c.Hard || strings.HasPrefix(c.Text, hardTagPrefix) {
				lockedHard = append(lockedHard, c)
			}
		}
		for _, c := range contChosen {
			if c.Hard || strings.HasPrefix(c.Text, hardTagPrefix) {
				lockedHard = append(lockedHard, c)
			}
		}
	}

	if allocMode == StandingAllocV05 {
		// Legacy v0.5 three-tier allocator preserved for hardeval -standing-alloc=v05 A/B comparison.
		hotCap, hotMax := hotSlotLimits(total)
		for _, c := range hotPool {
			if len(hotChosen) >= hotMax || atMost() {
				break
			}
			if taken[c.ID] || alike(c) {
				continue
			}
			if priorID, duplicate := hotSlotDuplicate(c, hotChosen); duplicate {
				if c.ID != "" {
					hotDupCoveredBy[c.ID] = priorID
				}
				continue
			}
			size := len(c.Text) + residentOverhead
			if hotUsed+size > hotCap || usedTotal()+size > total {
				continue
			}
			hotUsed += size
			taken[c.ID] = true
			chosenSlot[c.ID] = SlotBand0Hot
			hotChosen = append(hotChosen, c)
			addChosen(c)
		}

		guardCap, guardMax := guardrailLimits(total)
		for _, c := range guardPool {
			if len(guardChosen) >= guardMax || atMost() {
				break
			}
			if taken[c.ID] || alike(c) {
				continue
			}
			txt := c.Text
			if !strings.HasPrefix(txt, GuardrailTag) {
				txt = GuardrailTag + StripStandingTag(txt)
			}
			size := len(txt) + residentOverhead
			if guardUsed+size > guardCap || usedTotal()+size > total {
				continue
			}
			c.Text = txt
			guardUsed += size
			taken[c.ID] = true
			chosenSlot[c.ID] = SlotBand1Guardrail
			guardChosen = append(guardChosen, c)
			addChosen(c)
		}

		rem := max(0, total-hotUsed-guardUsed)
		hardLimit := hardContractLimitForV05(total)
		profMaxCount := 0
		profCapMax := int(float64(rem) * ProfileShareMax)
		var profBase, princBase, contBase int
		switch {
		case total >= BudgetTier12K:
			profBase = min(int(float64(rem)*0.08), ProfileMaxBytes16K)
			profCapMax = ProfileMaxBytes16K
			profMaxCount = ProfileMax16K
			remMain := max(0, rem-profBase)
			contBase = int(float64(remMain) * 0.60)
			princBase = remMain - contBase
		case total > BudgetTier4K:
			profBase = min(int(float64(rem)*0.15), ProfileMaxBytes16K)
			profCapMax = ProfileMaxBytes16K
			profMaxCount = ProfileMax16K
			remMain := max(0, rem-profBase)
			contBase = int(float64(remMain) * 0.55)
			princBase = remMain - contBase
		default:
			profBase = int(float64(rem) * ProfileShare)
			princBase = int(float64(rem) * PrincipleShare)
			contBase = rem - profBase - princBase
		}
		_ = contBase

		fillProfileV05 := func(pool []Candidate, budget int, checkCoverage bool) {
			for _, c := range pool {
				if atMost() || (profMaxCount > 0 && len(profChosen) >= profMaxCount) {
					return
				}
				if taken[c.ID] || alike(c) {
					continue
				}
				if checkCoverage {
					if cov, _ := allChosenIdx.coveredBy(c); cov {
						continue
					}
				}
				size := len(c.Text) + residentOverhead
				if profUsed+size > budget || usedTotal()+size > total {
					continue
				}
				profUsed += size
				taken[c.ID] = true
				chosenSlot[c.ID] = SlotBand1Profile
				profChosen = append(profChosen, c)
				addChosen(c)
			}
		}

		fillContractsV05 := func(pool []Candidate, budget int, checkCoverage bool) {
			grpCap := int(float64(budget) * GroupShare)
			for _, c := range pool {
				if atMost() {
					return
				}
				if taken[c.ID] || alike(c) {
					continue
				}
				if checkCoverage {
					if cov, _ := allChosenIdx.coveredBy(c); cov {
						continue
					}
				}
				addHardPrefix := c.Hard && hardTagged < hardLimit && !strings.HasPrefix(c.Text, hardTagPrefix)
				txt := c.Text
				if addHardPrefix {
					txt = hardTagPrefix + txt
				} else if strings.HasPrefix(txt, hardTagPrefix) && hardTagged >= hardLimit {
					txt = strings.TrimPrefix(txt, hardTagPrefix)
				}
				size := len(txt) + residentOverhead
				if contUsed+size > budget || usedTotal()+size > total {
					continue
				}
				if c.Polarity != "" {
					polCap := int(float64(budget) * polarityShareOf(c.Polarity))
					if polCap > 0 && contPols[c.Polarity]+size > polCap {
						continue
					}
				}
				if c.Group != "" && grpCap > 0 && contGroups[c.Group]+size > grpCap {
					continue
				}
				c.Text = txt
				slot := SlotBand2Contract
				if strings.HasPrefix(c.Text, hardTagPrefix) {
					hardTagged++
					slot = SlotBand2Hard
				}
				contUsed += size
				if c.Polarity != "" {
					contPols[c.Polarity] += size
				}
				if c.Group != "" {
					contGroups[c.Group] += size
				}
				taken[c.ID] = true
				chosenSlot[c.ID] = slot
				contChosen = append(contChosen, c)
				addChosen(c)
			}
		}

		fillPrinciplesV05 := func(pool []Candidate, budget int, relaxGroup, checkCoverage bool) {
			grpCap := int(float64(budget) * GroupShare)
			for _, c := range pool {
				if atMost() {
					return
				}
				if taken[c.ID] || alike(c) {
					continue
				}
				if checkCoverage {
					if cov, _ := allChosenIdx.coveredBy(c); cov {
						continue
					}
				}
				if bad, hardID := contradictsHardRule(c, lockedHard); bad {
					if _, exists := suppressedByHard[c.ID]; !exists {
						suppressedByHard[c.ID] = hardID
					}
					continue
				}
				size := len(c.Text) + residentOverhead
				if princUsed+size > budget || usedTotal()+size > total {
					continue
				}
				if !relaxGroup && c.Group != "" && grpCap > 0 && princGroups[c.Group]+size > grpCap {
					continue
				}
				princUsed += size
				if c.Group != "" {
					princGroups[c.Group] += size
				}
				taken[c.ID] = true
				chosenSlot[c.ID] = SlotBand3Principle
				princChosen = append(princChosen, c)
				addChosen(c)
			}
		}

		if profHasPrimary {
			fillProfileV05(profPrimary, profBase, false)
			if total <= BudgetTier4K {
				fillProfileV05(profPrimary, profCapMax, false)
			}
			fillProfileV05(profHigh, min(profCapMax, max(profBase, profUsed)), true)
		} else {
			fillProfileV05(profCold, profBase, false)
		}

		princDemand := sumPoolBytes(princPrimary)
		if princHasPrimary {
			princDemand += sumPoolBytes(princHigh)
		} else {
			princDemand = sumPoolBytes(princCold)
		}
		var princReserve int
		if total <= BudgetTier4K {
			maxPrinc := princBase
			if princHasPrimary {
				maxPrinc = int(float64(rem) * PrincipleShareMax)
			}
			princReserve = min(maxPrinc, princDemand)
		} else {
			princReserve = min(princBase, princDemand)
		}
		contEff := max(0, rem-profUsed-princReserve)
		if total <= BudgetTier4K && contHasPrimary {
			contFloor := int(float64(rem) * 0.28)
			if contEff < contFloor {
				contEff = min(rem-profUsed, contFloor)
			}
		}
		if contHasPrimary {
			fillContractsV05(contPrimary, contEff, false)
			fillContractsV05(contHigh, contEff, true)
		} else {
			fillContractsV05(contCold, contEff, false)
		}
		refreshLockedHard()

		princEff := max(0, rem-profUsed-contUsed)
		if princHasPrimary {
			fillPrinciplesV05(princPrimary, princEff, false, false)
			fillPrinciplesV05(princHigh, princEff, false, true)
		} else {
			fillPrinciplesV05(princCold, princEff, false, false)
		}

		if remLeft := total - usedTotal(); remLeft > 0 {
			if contHasPrimary {
				fillContractsV05(contPrimary, contUsed+remLeft, false)
				fillContractsV05(contHigh, contUsed+remLeft, true)
			} else if !profHasPrimary && !princHasPrimary {
				fillContractsV05(contCold, contUsed+remLeft, false)
			}
			refreshLockedHard()
		}
		if remLeft := total - usedTotal(); remLeft > 0 {
			if princHasPrimary {
				eff := princUsed + remLeft
				fillPrinciplesV05(princPrimary, eff, false, false)
				fillPrinciplesV05(princHigh, eff, false, true)
				if princUsed < eff {
					fillPrinciplesV05(princPrimary, eff, true, false)
					fillPrinciplesV05(princHigh, eff, true, true)
				}
			} else if !profHasPrimary && !contHasPrimary {
				eff := princUsed + remLeft
				fillPrinciplesV05(princCold, eff, false, false)
				if princUsed < eff {
					fillPrinciplesV05(princCold, eff, true, false)
				}
			}
		}
		if remLeft := total - usedTotal(); remLeft > 0 {
			profSpillCap := profUsed + remLeft
			if total > BudgetTier4K {
				profSpillCap = min(profSpillCap, ProfileMaxBytes16K)
			}
			if profSpillCap > profUsed {
				if profHasPrimary {
					fillProfileV05(profPrimary, profSpillCap, false)
					fillProfileV05(profHigh, profSpillCap, true)
				} else if !princHasPrimary && !contHasPrimary {
					fillProfileV05(profCold, profSpillCap, false)
				}
			}
		}
	} else {
		// v0.6 Continuous Elastic Standing Budget Allocator over B in [800, 16384]:
		//   - Explicit 8 B/line overhead reserve; Band 3 = strict remainder;
		//   - Hard per-line invariant: usedTotal() + len(txt) + residentOverhead <= total;
		//   - Band 1B [画] strictly bounded by Cap1B / MaxProfileLines / <=12% at 4K (never receives Pass B spillover);
		//   - Band 2 locked BEFORE Band 3; universal_contract + [硬] prioritized >=75%, workflow_policy <=25%;
		//   - Pass B zero-waste spillover strictly Band 2 -> Band 3 -> Band 1A.
		alloc := AllocateStandingBudget(total)
		hardLimit := alloc.HardLimit
		var hardConfirmedChosen []Candidate
		var hardConfirmedStripped []norm.BigramSet
		hardNetUsed := 0

		// Pass A · Step 0: Confirmed-hard ledger rules pack first into an isolated slice
		// (kept out of allChosen during Steps 1-3 so alike() cannot falsely kill pinned/profile lines).
		hardAlike := func(c Candidate) (bool, string) {
			if len(hardConfirmedChosen) == 0 {
				return false, ""
			}
			tcSet := bgCache.strippedSet(c.Text)
			for i, x := range hardConfirmedChosen {
				if sharesStandingIdentity(x, c) {
					return true, x.ID
				}
				if norm.JaccardSetsAtLeast(hardConfirmedStripped[i], tcSet, sameRule) {
					return true, x.ID
				}
			}
			return false, ""
		}
		for _, c := range contPrimary {
			if !c.IsConfirmedHard() {
				continue
			}
			if taken[c.ID] {
				continue
			}
			if dup, dupID := hardAlike(c); dup {
				if c.ID != "" {
					if _, exists := guardrailSuppressedByHard[c.ID]; !exists {
						guardrailSuppressedByHard[c.ID] = dupID
					}
				}
				continue
			}
			txt := c.Text
			if !strings.HasPrefix(txt, hardTagPrefix) {
				txt = hardTagPrefix + txt
			}
			size := len(txt) + residentOverhead
			if usedTotal()+size > total {
				continue
			}
			net := netLineBytes(txt)
			c.Text = txt
			hardTagged++
			hardUsed += size
			hardNetUsed += net
			taken[c.ID] = true
			chosenSlot[c.ID] = SlotBand2Hard
			hardConfirmedChosen = append(hardConfirmedChosen, c)
			hardConfirmedStripped = append(hardConfirmedStripped, bgCache.strippedSet(c.Text))
		}

		remAlloc := scaleStandingBudget(alloc, hardNetUsed)
		wfCap := int(math.Floor(float64(remAlloc.Cap2) * WorkflowPolicyBand2MaxShare))
		profRenderedCap := min(remAlloc.Cap1B+remAlloc.MaxProfileLines*StandingLineOverheadBytes, ProfileMaxBytes16K)
		hotNetUsed, guardNetUsed, profNetUsed, contNetUsed, princNetUsed := 0, 0, 0, 0, 0
		wfUsed := 0

		// Pass A · Step 1: Band 0 (Hot Slot).
		promotedFromStep0 := false
		for _, c := range hotPool {
			if len(hotChosen) >= remAlloc.MaxHotLines || atMost() {
				break
			}
			// If a confirmed-hard rule was reserved in Step 0 and also qualifies for Band 0,
			// promote it into Band 0 when room allows; if Band 0 is full, it stays in Band 2 Step 0.
			promoteIdx := -1
			if taken[c.ID] && c.IsConfirmedHard() {
				for idx, hc := range hardConfirmedChosen {
					if hc.ID == c.ID {
						promoteIdx = idx
						break
					}
				}
				if promoteIdx < 0 {
					continue
				}
			} else if taken[c.ID] {
				continue
			}
			if alike(c) {
				continue
			}
			if priorID, duplicate := hotSlotDuplicate(c, hotChosen); duplicate {
				if c.ID != "" {
					hotDupCoveredBy[c.ID] = priorID
				}
				continue
			}
			size := len(c.Text) + residentOverhead
			net := netLineBytes(c.Text)
			oldSize := 0
			if promoteIdx >= 0 {
				oldSize = len(hardConfirmedChosen[promoteIdx].Text) + residentOverhead
			}
			if hotNetUsed+net > remAlloc.Cap0 || usedTotal()-oldSize+size > total {
				continue
			}
			if promoteIdx >= 0 {
				oldNet := netLineBytes(hardConfirmedChosen[promoteIdx].Text)
				hardConfirmedChosen = append(hardConfirmedChosen[:promoteIdx], hardConfirmedChosen[promoteIdx+1:]...)
				hardConfirmedStripped = append(hardConfirmedStripped[:promoteIdx], hardConfirmedStripped[promoteIdx+1:]...)
				hardUsed -= oldSize
				hardNetUsed -= oldNet
				hardTagged--
				promotedFromStep0 = true
			}
			hotNetUsed += net
			hotUsed += size
			taken[c.ID] = true
			chosenSlot[c.ID] = SlotBand0Hot
			hotChosen = append(hotChosen, c)
			addChosen(c)
		}
		if promotedFromStep0 {
			remAlloc = scaleStandingBudget(alloc, hardNetUsed)
			wfCap = int(math.Floor(float64(remAlloc.Cap2) * WorkflowPolicyBand2MaxShare))
			profRenderedCap = min(remAlloc.Cap1B+remAlloc.MaxProfileLines*StandingLineOverheadBytes, ProfileMaxBytes16K)
		}

		// Pass A · Step 2: Band 1A ([界] Anti-Misread Guardrail floor).
		fillGuardrailsV06 := func(netCap int) {
			for _, c := range guardPool {
				if len(guardChosen) >= remAlloc.MaxGuardrailLines || atMost() {
					return
				}
				if taken[c.ID] || alike(c) {
					continue
				}
				txt := c.Text
				if !strings.HasPrefix(txt, GuardrailTag) {
					txt = GuardrailTag + StripStandingTag(txt)
				}
				size := len(txt) + residentOverhead
				net := netLineBytes(txt)
				if netCap >= 0 && guardNetUsed+net > netCap {
					continue
				}
				if usedTotal()+size > total {
					continue
				}
				c.Text = txt
				guardNetUsed += net
				guardUsed += size
				taken[c.ID] = true
				chosenSlot[c.ID] = SlotBand1Guardrail
				guardChosen = append(guardChosen, c)
				addChosen(c)
			}
		}
		fillGuardrailsV06(remAlloc.Cap1A)

		// Pass A · Step 3: Band 1B ([画] Core Profile hard ceiling — never exceeded in Pass B).
		fillProfileV06 := func(pool []Candidate, checkCoverage bool) {
			for _, c := range pool {
				if atMost() || len(profChosen) >= remAlloc.MaxProfileLines {
					return
				}
				if taken[c.ID] || alike(c) {
					continue
				}
				if checkCoverage {
					if cov, _ := allChosenIdx.coveredBy(c); cov {
						continue
					}
				}
				size := len(c.Text) + residentOverhead
				net := netLineBytes(c.Text)
				if profNetUsed+net > remAlloc.Cap1B || profUsed+size > profRenderedCap || usedTotal()+size > total {
					continue
				}
				profNetUsed += net
				profUsed += size
				taken[c.ID] = true
				chosenSlot[c.ID] = SlotBand1Profile
				profChosen = append(profChosen, c)
				addChosen(c)
			}
		}
		if profHasPrimary {
			fillProfileV06(profPrimary, false)
			fillProfileV06(profHigh, true)
		} else {
			fillProfileV06(profCold, false)
		}

		// Merge Step 0 confirmed-hard rules into contChosen head, allChosen, and lockedHard before Step 4.
		if len(hardConfirmedChosen) > 0 {
			contChosen = append(contChosen, hardConfirmedChosen...)
			for _, hc := range hardConfirmedChosen {
				addChosen(hc)
			}
			refreshLockedHard()
		}

		// Pass A · Step 4: Band 2 ([硬]/[契] Contracts — locked BEFORE Band 3!).
		// Non-workflow_policy ([硬] + universal_contract) always packs first (>=75% priority);
		// workflow_policy packs second under hard <=25% sub-quota (wfCap).
		// Auto-hard / grandfathered hard rules pack in the first pass and are exempt from wfCap and polCap.
		fillContractsV06 := func(pool []Candidate, netCap, shareBudget int, checkCoverage bool) {
			grpCap := int(float64(shareBudget) * GroupShare)
			packPass := func(wantWF bool) {
				for _, c := range pool {
					if atMost() {
						return
					}
					if c.IsConfirmedHard() {
						continue
					}
					isAutoHard := c.IsAutoHard()
					if isAutoHard {
						if wantWF {
							continue
						}
					} else if c.isWorkflowPolicy() != wantWF {
						continue
					}
					if taken[c.ID] || alike(c) {
						continue
					}
					if checkCoverage {
						if cov, _ := allChosenIdx.coveredBy(c); cov {
							continue
						}
					}
					txt := c.Text
					isHardTag := false
					if c.Hard {
						if hardTagged < hardLimit {
							if !strings.HasPrefix(txt, hardTagPrefix) {
								txt = hardTagPrefix + txt
							}
							isHardTag = true
						} else if strings.HasPrefix(txt, hardTagPrefix) {
							// check overflow: hard rules beyond HardLimit drop [硬] and stay at the head of regular Band 2 contracts.
							txt = strings.TrimPrefix(txt, hardTagPrefix)
						}
					} else if strings.HasPrefix(txt, hardTagPrefix) {
						if hardTagged < hardLimit {
							isHardTag = true
						} else {
							txt = strings.TrimPrefix(txt, hardTagPrefix)
						}
					}
					size := len(txt) + residentOverhead
					net := netLineBytes(txt)
					if netCap >= 0 && contNetUsed+net > netCap {
						continue
					}
					if usedTotal()+size > total {
						continue
					}
					if !isAutoHard && wantWF && wfUsed+size > wfCap {
						continue
					}
					if !isAutoHard && c.Polarity != "" {
						polCap := int(float64(shareBudget) * polarityShareOf(c.Polarity))
						if polCap > 0 && contPols[c.Polarity]+size > polCap {
							continue
						}
					}
					if c.Group != "" && grpCap > 0 && contGroups[c.Group]+size > grpCap {
						continue
					}
					c.Text = txt
					slot := SlotBand2Contract
					if isHardTag {
						hardTagged++
						slot = SlotBand2Hard
					}
					contNetUsed += net
					contUsed += size
					if !isAutoHard && wantWF {
						wfUsed += size
					}
					if !isAutoHard && c.Polarity != "" {
						contPols[c.Polarity] += size
					}
					if c.Group != "" {
						contGroups[c.Group] += size
					}
					taken[c.ID] = true
					chosenSlot[c.ID] = slot
					contChosen = append(contChosen, c)
					addChosen(c)
				}
			}
			packPass(false)
			packPass(true)
		}
		if contHasPrimary {
			fillContractsV06(contPrimary, remAlloc.Cap2, remAlloc.Cap2, false)
			fillContractsV06(contHigh, remAlloc.Cap2, remAlloc.Cap2, true)
		} else {
			fillContractsV06(contCold, remAlloc.Cap2, remAlloc.Cap2, false)
		}
		refreshLockedHard()

		// Pass A · Step 5: Band 3 ([原] Principles = strict remainder, checked against locked [硬] rules).
		fillPrinciplesV06 := func(pool []Candidate, netCap, shareBudget int, relaxGroup, checkCoverage bool) {
			grpCap := int(float64(shareBudget) * GroupShare)
			for _, c := range pool {
				if atMost() {
					return
				}
				if taken[c.ID] || alike(c) {
					continue
				}
				if checkCoverage {
					if cov, _ := allChosenIdx.coveredBy(c); cov {
						continue
					}
				}
				if bad, hardID := contradictsHardRule(c, lockedHard); bad {
					if _, exists := suppressedByHard[c.ID]; !exists {
						suppressedByHard[c.ID] = hardID
					}
					continue
				}
				size := len(c.Text) + residentOverhead
				net := netLineBytes(c.Text)
				if netCap >= 0 && princNetUsed+net > netCap {
					continue
				}
				if usedTotal()+size > total {
					continue
				}
				if !relaxGroup && c.Group != "" && grpCap > 0 && princGroups[c.Group]+size > grpCap {
					continue
				}
				princNetUsed += net
				princUsed += size
				if c.Group != "" {
					princGroups[c.Group] += size
				}
				taken[c.ID] = true
				chosenSlot[c.ID] = SlotBand3Principle
				princChosen = append(princChosen, c)
				addChosen(c)
			}
		}
		if princHasPrimary {
			fillPrinciplesV06(princPrimary, remAlloc.Cap3, remAlloc.Cap3, false, false)
			fillPrinciplesV06(princHigh, remAlloc.Cap3, remAlloc.Cap3, false, true)
		} else {
			fillPrinciplesV06(princCold, remAlloc.Cap3, remAlloc.Cap3, false, false)
		}

		// Pass B · Zero-waste spillover strictly Band 2 -> Band 3 -> Band 1A (NEVER breaching Band 1B hard cap!).
		if remLeft := total - usedTotal(); remLeft > 0 {
			eff := contUsed + remLeft
			if contHasPrimary {
				fillContractsV06(contPrimary, -1, eff, false)
				fillContractsV06(contHigh, -1, eff, true)
			} else if !profHasPrimary && !princHasPrimary {
				fillContractsV06(contCold, -1, eff, false)
			}
			refreshLockedHard()
		}
		if remLeft := total - usedTotal(); remLeft > 0 {
			eff := princUsed + remLeft
			if princHasPrimary {
				fillPrinciplesV06(princPrimary, -1, eff, false, false)
				fillPrinciplesV06(princHigh, -1, eff, false, true)
				if total-usedTotal() > 0 {
					eff2 := princUsed + (total - usedTotal())
					fillPrinciplesV06(princPrimary, -1, eff2, true, false)
					fillPrinciplesV06(princHigh, -1, eff2, true, true)
				}
			} else if !profHasPrimary && !contHasPrimary {
				fillPrinciplesV06(princCold, -1, eff, false, false)
				if total-usedTotal() > 0 {
					eff2 := princUsed + (total - usedTotal())
					fillPrinciplesV06(princCold, -1, eff2, true, false)
				}
			}
		}
		if remLeft := total - usedTotal(); remLeft > 0 {
			fillGuardrailsV06(-1)
		}
	}

	// Output order: Band 0 (Hot) -> Band 1A ([界]) -> Band 1B ([画]) -> Band 2 ([硬]/[契]) -> Band 3 ([原]).
	out := make([]Candidate, 0, len(hotChosen)+len(guardChosen)+len(profChosen)+len(contChosen)+len(princChosen))
	out = append(out, hotChosen...)
	out = append(out, guardChosen...)
	for _, sec := range [][]Candidate{profChosen, contChosen, princChosen} {
		for _, c := range sec {
			if c.isPrimary() {
				out = append(out, c)
			}
		}
		for _, c := range sec {
			if !c.isPrimary() {
				out = append(out, c)
			}
		}
	}

	resolveExclusion := func(c Candidate) (disp, reason, covBy string) {
		if d := blockedAdmitDisp[c.ID]; d != "" {
			return d, blockedAdmitReason[c.ID], blockedAdmitCoveredBy[c.ID]
		}
		if r := blockedHotReason[c.ID]; r != "" {
			d := blockedHotDisp[c.ID]
			if d == "" {
				d = entry.ExitDispRecallOnly
			}
			return d, r, ""
		}
		if hardID := guardrailSuppressedByHard[c.ID]; hardID != "" {
			return entry.ExitDispCoveredByStanding, entry.ExitReasonSupersededByHard, hardID
		}
		if priorID := hotDupCoveredBy[c.ID]; priorID != "" {
			return entry.ExitDispCoveredByStanding, "", priorID
		}
		if hardID := suppressedByHard[c.ID]; hardID != "" {
			return entry.ExitDispExcluded, entry.ExitReasonSupersededByHard, hardID
		}
		if cov, covID := allChosenIdx.coveredBy(c); cov {
			return entry.ExitDispCoveredByStanding, "", covID
		}
		return entry.ExitDispRecallOnly, entry.ExitReasonBudgetFull, ""
	}

	// Runtime absence alert for confirmed-hard ledger rules (text-free audit log).
	if len(confirmedHardInputs) > 0 {
		checkedAbsent := map[string]bool{}
		for _, c := range confirmedHardInputs {
			if c.ID == "" || taken[c.ID] || checkedAbsent[c.ID] {
				continue
			}
			checkedAbsent[c.ID] = true
			disp, reason, covBy := resolveExclusion(c)
			if !isAllowedConfirmedHardAbsence(disp, reason, covBy) {
				log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
					Layer:      "memsrc",
					ID:         c.ID,
					Op:         "hard_absent_alert",
					HardBefore: true,
					HardAfter:  true,
					Reason:     reason,
					CoveredBy:  covBy,
				}))
			}
		}
	}

	if !wantTrace {
		return out, nil
	}

	traces := make([]entry.ExitTraceItem, 0, len(allInput))
	tracedID := map[string]bool{}
	for _, c := range allInput {
		if c.ID == "" || tracedID[c.ID] {
			continue
		}
		tracedID[c.ID] = true
		kind := c.TraceKind
		if kind == "" {
			switch {
			case c.Bucket == BucketGuardrail || c.GuardrailExempt:
				kind = TraceKindGuardrail
			case c.FromLedger:
				kind = TraceKindLedgerRule
			default:
				kind = TraceKindEntry
			}
		}
		preview := tracePreview(c.Text)
		if taken[c.ID] {
			traces = append(traces, entry.ExitTraceItem{
				ID:          c.ID,
				Kind:        kind,
				Text:        preview,
				Disposition: entry.ExitDispStanding,
				Slot:        chosenSlot[c.ID],
			})
			continue
		}
		disp, reason, covBy := resolveExclusion(c)
		traces = append(traces, entry.ExitTraceItem{
			ID:            c.ID,
			Kind:          kind,
			Text:          preview,
			Disposition:   disp,
			CoveredBy:     covBy,
			ExcludeReason: reason,
		})
	}
	return out, traces
}

func sumPoolBytes(pool []Candidate) int {
	sum := 0
	for _, c := range pool {
		sum += len(c.Text) + residentOverhead
	}
	return sum
}

// baseLineageID extracts the base entry/rule ID by stripping any canonical sighting suffix ("@ref@day").
func baseLineageID(id string) string {
	s := strings.TrimSpace(id)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '@'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

func normalizeBaseLineageIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, len(ids))
	if len(ids) <= 8 {
		for _, raw := range ids {
			if b := baseLineageID(raw); b != "" && !slices.Contains(out, b) {
				out = append(out, b)
			}
		}
		return out
	}
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		b := baseLineageID(raw)
		if b == "" {
			continue
		}
		if _, dup := seen[b]; dup {
			continue
		}
		seen[b] = struct{}{}
		out = append(out, b)
	}
	return out
}

func candidateLineageIDs(c Candidate) []string {
	var baseID, baseLedgerRef string
	if c.ID != "" {
		baseID = baseLineageID(c.ID)
	}
	if c.LedgerRef != "" {
		baseLedgerRef = baseLineageID(c.LedgerRef)
	}
	var covIDs []string
	if len(c.CoveredIDs) > 0 {
		covIDs = normalizeBaseLineageIDs(c.CoveredIDs)
	}
	return buildCandidateLineageIDs(baseID, baseLedgerRef, covIDs, c.EvidenceIDs)
}

// hotSlotDuplicate reports whether a candidate is another wording or projection of a correction already
// occupying Band 0. Canonical text catches formatting-only variants; shared lineage catches variants whose
// wording differs but which point at the same underlying evidence or covered entries. Pinned candidates
// are never absorbed through lineage alone.
func hotSlotDuplicate(c Candidate, chosen []Candidate) (priorID string, duplicate bool) {
	if len(chosen) == 0 {
		return "", false
	}
	canonical := norm.Q(StripStandingTag(c.Text))
	ids := candidateLineageIDs(c)
	for _, prior := range chosen {
		if canonical != "" && canonical == norm.Q(StripStandingTag(prior.Text)) {
			return prior.ID, true
		}
		if c.Pinned {
			continue
		}
		priorIDs := candidateLineageIDs(prior)
		for _, id := range ids {
			if slices.Contains(priorIDs, id) {
				return prior.ID, true
			}
		}
	}
	return "", false
}

// sharesStandingIdentity reports whether two standing candidates represent the same rule or dual-source
// guardrail and therefore must not be double-emitted together:
//  1. Direct ID / LedgerRef identity match;
//  2. Explicit CoveredIDs absorption (one candidate's CoveredIDs contains the other's ID or LedgerRef);
//  3. Dual-source guardrail evidence overlap (both are BucketGuardrail and share a backing EvidenceID/CoveredID,
//     preventing seed_confirmed vs ledger_synced guardrail duplication).
//
// Distinct non-guardrail L1/overview patterns that merely cite a common L0 EvidenceID are NOT conflated.
func sharesStandingIdentity(a, b Candidate) bool {
	if a.ID != "" && (a.ID == b.ID || (b.LedgerRef != "" && a.ID == b.LedgerRef)) {
		return true
	}
	if b.ID != "" && a.LedgerRef != "" && b.ID == a.LedgerRef {
		return true
	}
	if a.LedgerRef != "" && b.LedgerRef != "" && a.LedgerRef == b.LedgerRef {
		return true
	}
	if len(a.CoveredIDs) > 0 {
		aCov := normalizeBaseLineageIDs(a.CoveredIDs)
		if (b.ID != "" && slices.Contains(aCov, baseLineageID(b.ID))) ||
			(b.LedgerRef != "" && slices.Contains(aCov, baseLineageID(b.LedgerRef))) {
			return true
		}
	}
	if len(b.CoveredIDs) > 0 {
		bCov := normalizeBaseLineageIDs(b.CoveredIDs)
		if (a.ID != "" && slices.Contains(bCov, baseLineageID(a.ID))) ||
			(a.LedgerRef != "" && slices.Contains(bCov, baseLineageID(a.LedgerRef))) {
			return true
		}
	}
	if (a.Bucket == BucketGuardrail || a.GuardrailExempt) && (b.Bucket == BucketGuardrail || b.GuardrailExempt) {
		aIDs := candidateLineageIDs(a)
		bIDs := candidateLineageIDs(b)
		for _, aid := range aIDs {
			if slices.Contains(bIDs, aid) {
				return true
			}
		}
	}
	return false
}

// sharesCoverageLineage reports whether an unchosen candidate c is covered by a standing item via canonical
// lineage penetration: direct identity/LedgerRef/CoveredIDs match, or (for L0 entries, portrait claims, and
// guardrails) shared normalized EvidenceIDs / CoveredIDs.
func sharesCoverageLineage(c, standing Candidate) bool {
	if sharesStandingIdentity(c, standing) {
		return true
	}
	isPortrait := strings.HasPrefix(c.ID, "pt-") || c.TraceKind == TraceKindPortraitClaim
	isL0 := !c.L1 && !c.FromLedger
	if !isL0 && !isPortrait && c.Bucket != BucketGuardrail && !c.GuardrailExempt {
		return false
	}
	cIDs := candidateLineageIDs(c)
	if len(cIDs) == 0 {
		return false
	}
	sIDs := candidateLineageIDs(standing)
	if len(sIDs) == 0 {
		return false
	}
	for _, cid := range cIDs {
		if slices.Contains(sIDs, cid) {
			return true
		}
	}
	return false
}

// matchesLineageTombstone reports whether c matches any shared lineage rejection tombstone via
// LedgerRef, ID, backing EvidenceIDs/CoveredIDs, or normalized text fingerprint.
// For confirmed-hard ledger rules, only explicit rule-page retirement tombstones targeting that
// same rule ID block the rule (consumer-side tombstone narrowing).
func matchesLineageTombstone(c Candidate, tombstones []entry.LineageTombstone) bool {
	if len(tombstones) == 0 {
		return false
	}
	if c.IsConfirmedHard() {
		for _, ts := range tombstones {
			if (c.LedgerRef != "" && entry.TombstoneBlocksConfirmedHard(ts, c.LedgerRef)) ||
				(c.ID != "" && entry.TombstoneBlocksConfirmedHard(ts, c.ID)) {
				return true
			}
		}
		return false
	}
	lineage := candidateLineageIDs(c)
	fp := norm.Q(StripStandingTag(c.Text))
	for _, ts := range tombstones {
		if ts.MatchesLineage(c.LedgerRef, lineage) || (c.ID != "" && ts.MatchesLineage(c.ID, lineage)) {
			return true
		}
		if fp != "" && ts.TextFingerprint != "" && norm.Q(ts.TextFingerprint) == fp {
			return true
		}
	}
	return false
}

var hubDedupStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true, "into": true, "that": true,
	"this": true, "when": true, "then": true, "than": true, "only": true, "must": true, "should": true,
	"always": true, "never": true, "before": true, "after": true, "avoid": true, "using": true, "use": true,
	"rule": true, "rules": true, "policy": true, "general": true, "common": true, "default": true,
	"user": true, "assistant": true, "agent": true, "task": true, "tasks": true, "work": true,
	"ops": true, "misc": true, "item": true, "items": true, "note": true, "notes": true,
	"first": true, "direct": true, "directly": true, "without": true, "instead": true, "rather": true,
}

func extractSemanticTokens(s string) []string {
	s = strings.ToLower(StripStandingTag(strings.TrimSpace(s)))
	if s == "" {
		return nil
	}
	var toks []string
	addTok := func(tok string) {
		if tok == "" || hubDedupStopWords[tok] || slices.Contains(toks, tok) {
			return
		}
		toks = append(toks, tok)
	}
	var asciiBuf strings.Builder
	var cjkRun []rune
	flushASCII := func() {
		if asciiBuf.Len() >= 3 {
			addTok(asciiBuf.String())
		}
		asciiBuf.Reset()
	}
	flushCJK := func() {
		if len(cjkRun) >= 2 {
			for i := 0; i+1 < len(cjkRun); i++ {
				addTok(string(cjkRun[i : i+2]))
			}
		}
		cjkRun = cjkRun[:0]
	}
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			flushCJK()
			asciiBuf.WriteRune(r)
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r):
			flushASCII()
			cjkRun = append(cjkRun, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return toks
}

func semanticTokensMatch(a, b string) bool {
	if a == b {
		return true
	}
	// Stem-friendly match for regular Latin inflections (e.g. build/builds, compile/compilation).
	if len(a) >= 4 && len(b) >= 4 && a[0] < 128 && b[0] < 128 {
		if strings.HasPrefix(a, b) || strings.HasPrefix(b, a) {
			if min(len(a), len(b)) >= 4 {
				return true
			}
		}
		if len(a) >= 5 && len(b) >= 5 && a[:5] == b[:5] {
			return true
		}
	}
	return false
}

func sharedSemanticTokenCount(a, b []string) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	matchedB := make([]bool, len(b))
	shared := 0
	for _, ta := range a {
		for j, tb := range b {
			if !matchedB[j] && semanticTokensMatch(ta, tb) {
				matchedB[j] = true
				shared++
				break
			}
		}
	}
	return shared
}

func extractRuleKeyParts(key string) []string {
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		return nil
	}
	parts := strings.FieldsFunc(key, func(r rune) bool {
		return r == '.' || r == '_' || r == '-' || r == '/' || r == ':' || unicode.IsSpace(r)
	})
	var out []string
	for _, p := range parts {
		if utf8.RuneCountInString(p) < 2 || hubDedupStopWords[p] || slices.Contains(out, p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func formatRulebookRef(r RulebookRule) string {
	slug := strings.TrimSpace(r.Rulebook)
	if slug == "" {
		slug = "hub"
	}
	key := strings.TrimSpace(r.Key)
	if key == "" {
		key = strings.TrimSpace(r.ID)
	}
	if key == "" {
		return "rulebook:" + slug
	}
	return "rulebook:" + slug + ":" + key
}

// matchesHubRulebook checks whether c duplicates any active Hub managed rulebook entry (e.g. sample-rulebook)
// via (1) lineage/ID/ExtID match, (2) normalized norm.Q text equality, (3) bigram similarity (Jaccard >= 0.48
// or Overlap >= 0.65 with Shared >= 6, or concise containment), or (4) semantic key / topic overlap.
func matchesHubRulebook(c Candidate, rules []RulebookRule) (bool, string) {
	if len(rules) == 0 {
		return false, ""
	}
	cStripped := StripStandingTag(strings.TrimSpace(c.Text))
	if cStripped == "" {
		return false, ""
	}
	cCore := coldCore(c.Text)
	cStrippedSet := norm.NewBigramSet(cStripped)
	cCoreSet := norm.NewBigramSet(cCore)
	cQ := cStrippedSet.Canon()
	cCoreQ := cCoreSet.Canon()
	cCoreRunes := utf8.RuneCountInString(cCoreQ)
	cLineage := candidateLineageIDs(c)
	cLower := strings.ToLower(cStripped)
	cToks := extractSemanticTokens(cCore)

	cGroupNorm := norm.Q(c.Group)
	cGroupSuffix := ""
	if _, after, ok := strings.Cut(c.Group, ":"); ok {
		cGroupSuffix = norm.Q(after)
	}

	for _, r := range rules {
		ref := formatRulebookRef(r)

		// Tier 1: Exact ID / ExtID lineage match.
		if extID := baseLineageID(r.ExtID); extID != "" && slices.Contains(cLineage, extID) {
			return true, ref
		}
		if rid := baseLineageID(r.ID); rid != "" && slices.Contains(cLineage, rid) {
			return true, ref
		}

		// Collect non-empty rulebook text variants (full text + compact text).
		var variants []string
		if t := StripStandingTag(strings.TrimSpace(r.Text)); t != "" {
			variants = append(variants, t)
		}
		if ct := StripStandingTag(strings.TrimSpace(r.CompactText)); ct != "" && !slices.Contains(variants, ct) {
			variants = append(variants, ct)
		}

		maxTokShared := 0
		maxOverlap := 0.0
		maxJaccard := 0.0
		for _, rTxt := range variants {
			rCore := coldCore(rTxt)
			rSet := norm.NewBigramSet(rTxt)
			rCoreSet := norm.NewBigramSet(rCore)
			rQ := rSet.Canon()
			rCoreQ := rCoreSet.Canon()

			// Tier 2: Normalized text exact match.
			if cQ != "" && (cQ == rQ || cQ == rCoreQ) {
				return true, ref
			}
			if cCoreQ != "" && (cCoreQ == rQ || cCoreQ == rCoreQ) {
				return true, ref
			}

			// Tier 3: Bigram Jaccard >= 0.48, Overlap >= 0.65 (Shared >= 6), or concise containment.
			jStrip := norm.JaccardSets(cStrippedSet, rSet)
			jCore := norm.JaccardSets(cCoreSet, rCoreSet)
			if jStrip >= HubRulebookDedupJaccard || jCore >= HubRulebookDedupJaccard {
				return true, ref
			}
			if jCore > maxJaccard {
				maxJaccard = jCore
			}
			sharedCore := norm.SharedSets(cCoreSet, rCoreSet)
			var ov float64
			if cCoreSet.Len() == 0 || rCoreSet.Len() == 0 {
				if cCoreQ == rCoreQ {
					ov = 1
				}
			} else {
				ov = float64(sharedCore) / float64(min(cCoreSet.Len(), rCoreSet.Len()))
			}
			if ov > maxOverlap {
				maxOverlap = ov
			}
			if sharedCore >= HubRulebookDedupShared && ov >= HubRulebookDedupOverlap {
				return true, ref
			}
			rCoreRunes := utf8.RuneCountInString(rCoreQ)
			if min(cCoreRunes, rCoreRunes) >= 8 && (strings.Contains(cCoreQ, rCoreQ) || strings.Contains(rCoreQ, cCoreQ)) {
				return true, ref
			}

			// Tier 4b: Topic content-token overlap for paraphrases.
			rToks := extractSemanticTokens(rCore)
			if len(cToks) >= 3 && len(rToks) >= 3 {
				shared := sharedSemanticTokenCount(cToks, rToks)
				if shared > maxTokShared {
					maxTokShared = shared
				}
				if shared >= 3 {
					tokJ := float64(shared) / float64(len(cToks)+len(rToks)-shared)
					tokO := float64(shared) / float64(min(len(cToks), len(rToks)))
					if tokJ >= 0.45 || tokO >= 0.60 {
						return true, ref
					}
				}
			}
		}

		// Tier 4a: Explicit semantic key / topic overlap.
		if rKey := strings.TrimSpace(r.Key); rKey != "" {
			keyNorm := norm.Q(rKey)
			if keyNorm != "" {
				if cGroupNorm == keyNorm || (cGroupSuffix != "" && cGroupSuffix == keyNorm) {
					return true, ref
				}
				for _, subj := range c.Subjects {
					if norm.Q(subj) == keyNorm {
						return true, ref
					}
				}
			}
			keyParts := extractRuleKeyParts(rKey)
			if len(keyParts) >= 2 {
				allHit := true
				for _, kp := range keyParts {
					if !strings.Contains(cLower, kp) {
						found := false
						for _, ct := range cToks {
							if semanticTokensMatch(ct, kp) {
								found = true
								break
							}
						}
						if !found {
							allHit = false
							break
						}
					}
				}
				if allHit && (maxTokShared >= 2 || maxOverlap >= 0.30 || maxJaccard >= 0.22) {
					return true, ref
				}
			}
		}
		if rGroup := strings.ToLower(strings.TrimSpace(r.Group)); rGroup != "" && rGroup != "general" && maxTokShared >= 2 {
			groupHit := strings.Contains(cLower, rGroup) || strings.Contains(strings.ToLower(c.Group), rGroup)
			if !groupHit {
				for _, subj := range c.Subjects {
					if strings.EqualFold(strings.TrimSpace(subj), rGroup) {
						groupHit = true
						break
					}
				}
			}
			if groupHit && maxOverlap >= 0.40 {
				return true, ref
			}
		}
	}
	return false, ""
}

// coveredByStanding implements v0.6 lineage-penetrating semantic coverage:
// c is covered by an already-chosen standing item x iff:
//  1. Lineage penetration: c and x share canonical identity across ID, LedgerRef, CoveredIDs, or EvidenceIDs
//     (eliminating false budget_full across [硬]/[契]/[界]/[画]/[原] even when wording diverges), OR
//  2. bigram Jaccard(core(x), core(c)) >= 0.45, OR
//  3. bigram Overlap(core(x), core(c)) >= 0.60 with at least sameCoverageShared shared bigrams
//     (or full canonical containment for very short lines).
//
// The texts are compared through their precomputed bigram sets (norm's *Sets functions, bit-identical to Jaccard,
// Shared, Overlap and Contains on the texts): c's once per call, a chosen line's once per text (chosenCoverText),
// instead of normalizing both texts again for every pair.
func coveredByStanding(c Candidate, chosen []Candidate) (bool, string) {
	var tc *coverText
	for _, x := range chosen {
		if sharesCoverageLineage(c, x) {
			return true, x.ID
		}
		if tc == nil {
			tc = newCoverText(c.Text)
		}
		if tc.stripped == "" {
			continue
		}
		tx := chosenCoverText(x.Text)
		if norm.JaccardSets(tx.strippedSet, tc.strippedSet) >= sameRule {
			return true, x.ID
		}
		if norm.JaccardSets(tx.coreSet, tc.coreSet) >= sameRule {
			return true, x.ID
		}
		if norm.SharedSets(tx.coreSet, tc.coreSet) >= sameCoverageShared && norm.OverlapSets(tx.coreSet, tc.coreSet) >= sameCoverageOverlap {
			return true, x.ID
		}
		// norm.Contains(core(x), core(c)): the canonical forms (Canon is norm.Q of the text) contain one another.
		if q := tc.coreSet.Canon(); utf8.RuneCountInString(q) >= 4 && strings.Contains(tx.coreSet.Canon(), q) {
			return true, x.ID
		}
	}
	return false, ""
}

// coverText is a text's forms as coveredByStanding compares them: the line without its standing tag, and the bigram
// sets of that line and of its cold core.
type coverText struct {
	stripped    string
	strippedSet norm.BigramSet
	coreSet     norm.BigramSet
}

func newCoverText(text string) *coverText {
	stripped := StripStandingTag(strings.TrimSpace(text))
	return &coverText{stripped: stripped, strippedSet: norm.NewBigramSet(stripped), coreSet: norm.NewBigramSet(coldCore(text))}
}

// coverTextMax bounds coverTexts: a compile compares thousands of candidates with the same few hundred chosen lines.
const coverTextMax = 4096

// coverTexts memoizes the chosen lines' coverText by text (pure functions of the text, so any caller may share them).
var coverTexts struct {
	sync.Mutex
	m map[string]*coverText
}

func chosenCoverText(text string) *coverText {
	coverTexts.Lock()
	defer coverTexts.Unlock()
	if ct := coverTexts.m[text]; ct != nil {
		return ct
	}
	if coverTexts.m == nil || len(coverTexts.m) >= coverTextMax {
		coverTexts.m = make(map[string]*coverText)
	}
	ct := newCoverText(text)
	coverTexts.m[text] = ct
	return ct
}

// hasConditionalPoles reports whether a principle line already states balanced two-sided conditions ("两端：" or
// "A时→X；B时→Y"), in which case it has been conditionally reconciled rather than making a blanket opposing claim.
func hasConditionalPoles(text string) bool {
	if strings.Contains(text, "两端：") || strings.Contains(text, "两端:") {
		return true
	}
	return strings.Contains(text, "→") && (strings.Contains(text, "；") || strings.Contains(text, ";"))
}

type conflictCluster struct {
	poleA *regexp.Regexp
	poleB *regexp.Regexp
}

// Generic AI-collaboration conflict clusters used by the anti-contradiction guard:
// when a one-sided generic principle hits one pole and a locked [硬] hard rule hits the opposite pole of the same
// cluster, the specific [硬] rule wins and the opposing generic principle is suppressed.
var hardConflictClusters = []conflictCluster{
	{
		// Cluster 1: Stop / defer / hand manual work back to user  VS  Proceed autonomously / do not push manual steps back.
		poleA: regexp.MustCompile(`(?i)(?:遇到?(?:卡点|阻塞|困难|问题|障碍).{0,10}(?:停下|暂停|停止|先停|先问|报告|交(?:给|由)?用户|等用户)|停下(?:来)?(?:报告|请示|询问|交(?:给|由)?用户|等(?:待)?(?:用户|批准|确认))|先停下|交(?:给|由)用户(?:处理|手工|手动|操作)|让用户(?:自己|手工|手动)|(?:\bstop\s+and\s+(?:ask|report|wait)\b|\bhand\s+back\s+to\s+(?:the\s+)?user\b|\bwait\s+for\s+approval\b))`),
		poleB: regexp.MustCompile(`(?i)(?:不要(?:把|将)?(?:手工|手动|操作|步骤)?(?:甩回|推回|丢回|交回)|不(?:把|将)(?:手工|手动|操作|步骤)?(?:甩回|推回|丢回|交回)|(?:手工|手动)(?:步骤|活|操作).{0,6}(?:不要|别|禁止|切勿|绝不).{0,4}(?:甩回|推回|丢回|交回|给用户)|(?:不要|别|禁止)停下|不停下|直接(?:自主)?推进|自主(?:推进|绕过|解决)|继续推进|(?:\bdo\s+not\s+stop\b|\bdon'?t\s+hand\s+back\b|\bproceed\s+autonomously\b))`),
	},
	{
		// Cluster 2: Brief / omit details  VS  Complete / full reply without omission.
		poleA: regexp.MustCompile(`(?i)(?:只给(?:简短|极简|一句话)?摘要|省略细节|越短越好|尽量简短|点到为止|(?:\bkeep\s+it\s+brief\b|\bomit\s+details\b))`),
		poleB: regexp.MustCompile(`(?i)(?:完整回复|不要省略|禁止省略|列出全部|逐条(?:列出|说明|给证据)|完整输出|不要截断|(?:\bcomplete\s+response\b|\bdo\s+not\s+omit\b|\bfull\s+details\b))`),
	},
	{
		// Cluster 3: Guess / answer fast from intuition  VS  Verify source / evidence first.
		poleA: regexp.MustCompile(`(?i)(?:直接(?:猜|凭经验|估算|回答即可)|不必每次(?:查|核实|验证)|先给推测|(?:\banswer\s+from\s+memory\b|\bguess\s+directly\b))`),
		poleB: regexp.MustCompile(`(?i)(?:先查证|先查原始|必须核实|先核对|不要猜测|禁止臆测|不许编造|先验证再|(?:\bverify\s+first\b|\bcheck\s+source\b|\bnever\s+guess\b))`),
	},
	{
		// Cluster 4: Agree / follow user passively  VS  Independent judgment / challenge / no flattery.
		poleA: regexp.MustCompile(`(?i)(?:顺着用户|不要反驳|照单全收|按用户说的直接附和|维持现状即可|(?:\bagree\s+with\s+(?:the\s+)?user\b|\bfollow\s+without\s+question\b))`),
		poleB: regexp.MustCompile(`(?i)(?:不要附和|禁止附和|不迎合|独立判断|直接指出问题|提出反方|不要交维持现状|(?:\bdo\s+not\s+flatter\b|\bindependent\s+judg(?:e)?ment\b|\bchallenge\s+assumptions\b))`),
	},
	{
		// Cluster 5: Use internal jargon / codes  VS  Plain language / no unexplained codes.
		poleA: regexp.MustCompile(`(?i)(?:使用内部代号|一律用代号|直接用编号简称|(?:\buse\s+internal\s+codes\b))`),
		poleB: regexp.MustCompile(`(?i)(?:大白话|不用(?:未解释的)?代号|禁止(?:使用)?代号|不要用(?:内部)?代号|(?:\bplain\s+language\b|\bno\s+unexplained\s+codes\b))`),
	},
}

var (
	prohibitiveCueRe = regexp.MustCompile(`(?i)(?:不要|别|禁止|切勿|绝不|严禁|不许|不得|避免|不能|不可|不把|不将|不再|\b(?:never|do\s+not|don'?t|avoid|forbid|prohibit|must\s+not)\b)`)
	affirmativeCueRe = regexp.MustCompile(`(?i)(?:必须|一律|始终|总是|务必|直接|优先|应该|应当|\b(?:always|must|strictly|directly)\b)`)
	negStripRe       = regexp.MustCompile(`(?i)(?:不要|禁止|切勿|绝不|严禁|不许|不得|避免|不能|不可|不把|不将|不再|必须|一律|始终|总是|务必|应该|应当|别|\b(?:never|do\s+not|don'?t|avoid|always|must|strictly)\b)`)
)

// contradictsHardRule reports whether a generic principle conflicts with any locked [硬] rule.
// Principles that already carry balanced two-sided Poles are treated as conditionally reconciled and allowed.
func contradictsHardRule(princ Candidate, hardRules []Candidate) (bool, string) {
	if len(hardRules) == 0 {
		return false, ""
	}
	pText := StripStandingTag(strings.TrimSpace(princ.Text))
	if pText == "" || hasConditionalPoles(pText) {
		return false, ""
	}
	pProhib := prohibitiveCueRe.MatchString(pText)
	pAffirm := affirmativeCueRe.MatchString(pText)
	var pCoreSet norm.BigramSet
	pCoreReady := false

	for _, h := range hardRules {
		hText := StripStandingTag(strings.TrimSpace(h.Text))
		if hText == "" {
			continue
		}
		// 1. Explicit opposing cluster match.
		for _, cl := range hardConflictClusters {
			pA, pB := cl.poleA.MatchString(pText), cl.poleB.MatchString(pText)
			hA, hB := cl.poleA.MatchString(hText), cl.poleB.MatchString(hText)
			if (pA && !pB && hB && !hA) || (pB && !pA && hA && !hB) {
				return true, h.ID
			}
		}
		// 2. Direct polarity flip on a closely overlapping topic (one prohibitive, the other purely affirmative).
		hProhib := prohibitiveCueRe.MatchString(hText)
		hAffirm := affirmativeCueRe.MatchString(hText)
		oppositePolarity := (hProhib && !pProhib && pAffirm) || (pProhib && !hProhib && hAffirm)
		if !oppositePolarity {
			continue
		}
		if !pCoreReady {
			pCore := strings.TrimSpace(negStripRe.ReplaceAllString(pText, ""))
			pCoreSet = norm.NewBigramSet(pCore)
			pCoreReady = true
		}
		hCore := strings.TrimSpace(negStripRe.ReplaceAllString(hText, ""))
		hCoreSet := norm.NewBigramSet(hCore)
		if pCoreSet.Len() >= 5 && hCoreSet.Len() >= 5 {
			inter := norm.SharedSets(pCoreSet, hCoreSet)
			if inter >= 5 && float64(inter)/float64(min(pCoreSet.Len(), hCoreSet.Len())) >= 0.45 {
				return true, h.ID
			}
		}
	}
	return false, ""
}

// coldAlike says whether two cold-start lines state the same rule: Jaccard misses a short sighting inside a longer
// one, so overlap (|A∩B| / min) counts, with enough shared bigrams that a short line is not a copy by chance.
func coldAlike(a, b string) bool {
	return coldAlikeSets(norm.NewBigramSet(coldCore(a)), norm.NewBigramSet(coldCore(b)))
}

// dedupCold keeps the best line of each cluster of near-duplicate cold-start lines in a sorted pool.
func dedupCold(pool []Candidate) []Candidate {
	return dedupColdWithCap(pool, coldDedupCacheMaxEntries, residentBigramCacheMaxBytes)
}

func dedupColdWithCap(pool []Candidate, maxEntries, maxBytes int) []Candidate {
	n := min(len(pool), coldDedupTop)
	if n < 2 {
		return pool
	}
	cacheCap := min(n, maxEntries)
	var coldSets []norm.BigramSet
	if cacheCap > 0 && maxBytes > 0 {
		coldSets = make([]norm.BigramSet, 0, cacheCap)
		estBytes := 0
		for i := 0; i < cacheCap; i++ {
			bs := norm.NewBigramSet(coldCore(pool[i].Text))
			sz := estimateBigramSetBytes("", bs)
			if estBytes+sz > maxBytes {
				break
			}
			coldSets = append(coldSets, bs)
			estBytes += sz
		}
	}
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	for i := 0; i < n; i++ {
		var si norm.BigramSet
		if i < len(coldSets) {
			si = coldSets[i]
		} else {
			si = norm.NewBigramSet(coldCore(pool[i].Text))
		}
		for j := i + 1; j < n; j++ {
			var sj norm.BigramSet
			if j < len(coldSets) {
				sj = coldSets[j]
			} else {
				sj = norm.NewBigramSet(coldCore(pool[j].Text))
			}
			if coldAlikeSets(si, sj) {
				ri, rj := find(i), find(j)
				if ri != rj {
					parent[max(ri, rj)] = min(ri, rj)
				}
			}
		}
	}
	out := make([]Candidate, 0, len(pool))
	for i := 0; i < n; i++ {
		if find(i) == i {
			out = append(out, pool[i])
		}
	}
	return append(out, pool[n:]...)
}

func coldCore(s string) string {
	s = StripStandingTag(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "原则：")
	for _, lead := range []string{"用户要求助手", "用户要求", "用户希望助手", "用户希望", "助手应", "助手"} {
		if rest, ok := strings.CutPrefix(s, lead); ok {
			return rest
		}
	}
	return s
}

func sortHot(cs []Candidate) {
	sort.SliceStable(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if a.Pinned != b.Pinned {
			return a.Pinned
		}
		// 7-day Fast-Path / transitional hot entries precede ledger recent-violation promotions.
		aFast := !a.FromLedger
		bFast := !b.FromLedger
		if aFast != bFast {
			return aFast
		}
		if a.RecentViol14d != b.RecentViol14d {
			return a.RecentViol14d > b.RecentViol14d
		}
		if a.ViolationCount != b.ViolationCount {
			return a.ViolationCount > b.ViolationCount
		}
		if a.Last != b.Last {
			return a.Last > b.Last
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.ID < b.ID
	})
}

func sortGuardrails(cs []Candidate) {
	sort.SliceStable(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if a.FromLedger != b.FromLedger {
			return a.FromLedger
		}
		if a.L1 != b.L1 {
			return a.L1
		}
		if a.UserOwned != b.UserOwned {
			return a.UserOwned
		}
		if a.SeedConfirmed != b.SeedConfirmed {
			return a.SeedConfirmed
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.Last != b.Last {
			return a.Last > b.Last
		}
		if a.Days != b.Days {
			return a.Days > b.Days
		}
		return a.ID < b.ID
	})
}

func hardReasonRank(reason string) int {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "user_confirmed":
		return 3
	case "seed_hard":
		return 2
	case "violation_promoted":
		return 1
	default:
		return 0
	}
}

func sortContracts(cs []Candidate) {
	sort.SliceStable(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if a.Hard != b.Hard {
			return a.Hard
		}
		if a.Hard && b.Hard {
			if ra, rb := hardReasonRank(a.HardReason), hardReasonRank(b.HardReason); ra != rb {
				return ra > rb
			}
			if a.RecentViol14d != b.RecentViol14d {
				return a.RecentViol14d > b.RecentViol14d
			}
			if a.ViolationDays != b.ViolationDays {
				return a.ViolationDays > b.ViolationDays
			}
			if a.ViolationCount != b.ViolationCount {
				return a.ViolationCount > b.ViolationCount
			}
			if a.DemotedByConflict != b.DemotedByConflict {
				return !a.DemotedByConflict
			}
			aHardCheck := a.Polarity == "check"
			bHardCheck := b.Polarity == "check"
			if aHardCheck != bHardCheck {
				return aHardCheck
			}
		} else {
			if a.DemotedByConflict != b.DemotedByConflict {
				return !a.DemotedByConflict
			}
			aHighViol := a.ViolationCount >= 2
			bHighViol := b.ViolationCount >= 2
			if aHighViol != bHighViol {
				return aHighViol
			}
			if aHighViol && a.ViolationCount != b.ViolationCount {
				return a.ViolationCount > b.ViolationCount
			}
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.RankScore != b.RankScore {
			return a.RankScore > b.RankScore
		}
		if a.UserOwned != b.UserOwned {
			return a.UserOwned
		}
		if a.SeedConfirmed != b.SeedConfirmed {
			return a.SeedConfirmed
		}
		if a.Last != b.Last {
			return a.Last > b.Last
		}
		if a.Days != b.Days {
			return a.Days > b.Days
		}
		return a.ID < b.ID
	})
}

func sortPrinciples(cs []Candidate) {
	sort.SliceStable(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.UserOwned != b.UserOwned {
			return a.UserOwned
		}
		if a.SeedConfirmed != b.SeedConfirmed {
			return a.SeedConfirmed
		}
		if a.Last != b.Last {
			return a.Last > b.Last
		}
		if a.Days != b.Days {
			return a.Days > b.Days
		}
		return a.ID < b.ID
	})
}

// redundantExceptionSuffix reports whether suffix is an exception clause ("（例外：…）") whose core wording already
// overlaps heavily with body (Jaccard >= 0.45 or core phrase containment), so standing lines never repeat the same
// rule twice.
func redundantExceptionSuffix(body, suffix string) bool {
	inner := ""
	if s, ok := strings.CutPrefix(suffix, "（例外："); ok {
		inner = strings.TrimSpace(strings.TrimSuffix(s, "）"))
	} else if s, ok := strings.CutPrefix(suffix, "(exception:"); ok {
		inner = strings.TrimSpace(strings.TrimSuffix(s, ")"))
	}
	if inner == "" {
		return false
	}
	if strings.Contains(body, inner) {
		return true
	}
	qBody, qInner := norm.Q(body), norm.Q(inner)
	if qInner != "" && strings.Contains(qBody, qInner) {
		return true
	}
	if norm.Jaccard(body, inner) >= 0.45 || norm.Overlap(body, inner) >= 0.55 {
		return true
	}
	parts := strings.FieldsFunc(inner, func(r rune) bool {
		switch r {
		case '，', '。', '；', '、', '：', '！', '？', ',', '.', ';', ':', '!', '?':
			return true
		}
		return false
	})
	totalRunes, matchedRunes := 0, 0
	for _, part := range parts {
		p := strings.TrimSpace(part)
		n := utf8.RuneCountInString(p)
		if n == 0 {
			continue
		}
		totalRunes += n
		if n >= 6 && (strings.Contains(body, p) || (norm.Q(p) != "" && strings.Contains(qBody, norm.Q(p)))) {
			matchedRunes += n
		}
	}
	return totalRunes > 0 && matchedRunes*2 >= totalRunes
}

// trimToNaturalBoundary shortens s to at most maxBytes at a complete sentence or clause boundary without ever cutting
// mid-word or appending "…". Returns "" if not even the first complete sentence/clause fits within maxBytes.
func trimToNaturalBoundary(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	lastSentenceEnd := 0
	lastClauseEnd := 0
	for i, r := range s {
		end := i + utf8.RuneLen(r)
		if end > maxBytes {
			break
		}
		switch r {
		case '。', '！', '？', '；', '.', '!', '?', ';':
			lastSentenceEnd = end
		case '，', '、', ',':
			lastClauseEnd = i
		}
	}
	if lastSentenceEnd > 0 {
		return strings.TrimSpace(s[:lastSentenceEnd])
	}
	if lastClauseEnd > 0 {
		return strings.TrimSpace(s[:lastClauseEnd])
	}
	return ""
}

const residentTruncMarker = "[已截断]"

func trimUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := 0
	for i, r := range s {
		end := i + utf8.RuneLen(r)
		if end > maxBytes {
			break
		}
		cut = end
	}
	return strings.TrimSpace(s[:cut])
}

// FormatResidentLine formats a standing line as body+suffix within maxBytes, dropping redundant exception suffixes,
// never silently dropping non-redundant suffixes, and never emitting bare "…" truncation. When no natural sentence
// boundary fits, body is shortened at a UTF-8 rune boundary with a visible truncation marker while preserving suffix;
// if suffix itself leaves fewer than minBodyBytes, "" is returned so callers record line_over_budget.
func FormatResidentLine(body, suffix string, maxBytes int) string {
	body = strings.TrimSpace(body)
	suffix = strings.TrimSpace(suffix)
	if body == "" {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = residentTextMost
	}
	if redundantExceptionSuffix(body, suffix) {
		suffix = ""
	}
	if len(body)+len(suffix) <= maxBytes {
		return body + suffix
	}
	const minBodyBytes = 30
	if maxBytes-len(suffix) >= minBodyBytes {
		if trimmed := trimToNaturalBoundary(body, maxBytes-len(suffix)); len(trimmed) >= minBodyBytes {
			return trimmed + suffix
		}
	}
	avail := maxBytes - len(suffix) - len(residentTruncMarker)
	if avail < minBodyBytes {
		return ""
	}
	trimmed := trimUTF8Bytes(body, avail)
	if len(trimmed) < minBodyBytes {
		return ""
	}
	return trimmed + residentTruncMarker + suffix
}

// ResidentText is the standing line for an L0 entry (hot slot, uncovered high-priority fallback, or cold-start):
// for understanding, its principle first then the choice it shows; for a rule, what the assistant does.
func ResidentText(e *entry.Entry) string {
	line := strings.TrimSpace(recall.Head(e))
	if p := e.Principle(); p != "" && entry.KindOf(e) == entry.KindUnderstanding && e.User == nil && e.Facet != entry.Persona {
		ex := strings.TrimSpace(e.Choice)
		if s := strings.TrimSpace(e.Situation); s != "" && ex != "" {
			ex = s + "：" + ex
		}
		if ex == "" {
			ex = line
		}
		line = "原则：" + strings.TrimRight(p, "。.") + "（如 " + strings.TrimRight(ex, "。.") + "）"
	}
	return FormatResidentLine(line, recall.Exception(e), HotTextMost)
}

func isSeedConfirmedEntry(e *entry.Entry) bool {
	if e == nil || e.Origin != entry.Seed {
		return false
	}
	return entry.NormalizeSeedTrustLevel(e.TrustLevel) == entry.SeedTrustUserConfirmed
}

func isSeedHypothesisEntry(e *entry.Entry) bool {
	if e == nil || e.Origin != entry.Seed {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustHypothesis)
}

// standingForbiddenReason returns the first safety exclusion; allowOps exempts only ops-runbook classification.
func standingForbiddenReason(st *store.State, e *entry.Entry, allowOps bool) string {
	if e == nil || !e.Live() || !Pool(st, e) {
		return entry.Band0ExcludeInactive
	}
	if isSeedHypothesisEntry(e) {
		return entry.ExitReasonPendingUserConfirm
	}
	if entry.IsOpsRunbookEntry(e) && !allowOps {
		return entry.ExitReasonOpsRunbookRecallOnly
	}
	if entry.IsAssistantNote(e.Origin) || entry.IsAssistantReportingScript(e) {
		return entry.ExitReasonUntrustedAgentOnly
	}
	if entry.IsEphemeral(e) || entry.IsAdhocIncidentShell(e) {
		return entry.ExitReasonEphemeralExpired
	}
	if entry.IsGuardrailExempt(e) && entry.CanExemptGuardrail(e) {
		for _, c := range e.Categories {
			if c.By == entry.ByUser && entry.CategoryOf(c.Name) != "" && !slices.Contains(e.CatsRemoved, entry.CategoryOf(c.Name)) {
				return entry.ExitReasonSensitiveSceneGated
			}
		}
		return ""
	}
	cats, space, _ := Tags(st, e)
	if len(cats) > 0 || (space != "" && !entry.IsWorkMethodFacet(e.Facet)) {
		return entry.ExitReasonSensitiveSceneGated
	}
	if st != nil && !entry.IsWorkMethodFacet(e.Facet) {
		if ms := st.MemberSummaryOf(e); ms != nil && ms.ColdSensitiveLive {
			return entry.ExitReasonSensitiveSceneGated
		}
		for _, mid := range e.Members {
			if m := st.Entries[mid]; m != nil && m.Live() {
				if mc, ms, _ := Tags(st, m); len(mc) > 0 || ms != "" {
					return entry.ExitReasonSensitiveSceneGated
				}
			}
		}
	}
	return ""
}

// CuratedCandidate converts e into an L0 standing Candidate for one of the bands (Hot, Guardrail, Profile,
// Principle, or Contract), or returns false when e is forbidden or ineligible for standing.
func CuratedCandidate(st *store.State, e *entry.Entry, tpl map[string]bool) (Candidate, bool) {
	return curatedCandidateWithMode(st, e, tpl, false)
}

// templateOnlyFast matches entry.TemplateOnlyWith(e, tpl, st.QuoteOf) exactly
// while short-circuiting on Source != SrcAgent, empty quotes, redacted quote
// refs, and inline non-template quotes before touching QuoteSidecar or lazy evidence.
func templateOnlyFast(st *store.State, e *entry.Entry, tpl map[string]bool) bool {
	if len(tpl) == 0 || e == nil || st.EntryEvidenceCount(e) == 0 {
		return false
	}
	evList := st.EntryResidentEvidence(e)
	if st != nil && st.IsEvidenceLazy(e) {
		// Fast negative check on the resident representative row to avoid disk reads
		// whenever a single visible self-evidence row already disproves template-only.
		for _, ev := range evList {
			if ev.Who != entry.WhoSelf || ev.Reported {
				continue
			}
			if ev.Source != entry.SrcAgent || !ev.HasQuote() {
				return false
			}
			if ev.Quote != "" {
				if !tpl[entry.TemplateKey(ev.Quote)] {
					return false
				}
			} else if st.IsQuoteRedacted(ev.QuoteRef) {
				return false
			}
		}
		evList = st.EntryEvidence(e)
	}
	n := 0
	needSidecar := false
	for _, ev := range evList {
		if ev.Who != entry.WhoSelf || ev.Reported {
			continue
		}
		if ev.Source != entry.SrcAgent || !ev.HasQuote() {
			return false
		}
		if ev.Quote != "" {
			if !tpl[entry.TemplateKey(ev.Quote)] {
				return false
			}
		} else {
			if st != nil && st.IsQuoteRedacted(ev.QuoteRef) {
				return false
			}
			needSidecar = true
		}
		n++
	}
	if n == 0 {
		return false
	}
	if !needSidecar {
		return true
	}
	for _, ev := range evList {
		if ev.Who != entry.WhoSelf || ev.Reported || ev.Quote != "" {
			continue
		}
		if !tpl[entry.TemplateKey(st.QuoteOf(ev))] {
			return false
		}
	}
	return true
}

func curatedCandidateWithMode(st *store.State, e *entry.Entry, tpl map[string]bool, unifiedLine bool) (Candidate, bool) {
	return curatedCandidateWithModeCached(st, e, tpl, unifiedLine, nil)
}

func curatedCandidateWithModeCached(st *store.State, e *entry.Entry, tpl map[string]bool, unifiedLine bool, cache *standingClassifyCache) (Candidate, bool) {
	if standingForbiddenReason(st, e, false) != "" {
		return Candidate{}, false
	}
	if e.Facet == entry.World || e.Facet == entry.People || e.Facet == entry.Tools {
		return Candidate{}, false
	}
	if e.Facet == entry.Persona && st.EntryIsUntrustedAgentOnly(e) {
		return Candidate{}, false
	}
	guardExempt := entry.IsGuardrailExempt(e) && entry.CanExemptGuardrail(e)
	k := entry.KindOf(e)
	if k == "" && (e.Pinned || guardExempt) {
		if k = entry.KindOfFacet(string(e.Facet)); k == "" {
			k = entry.KindUnderstanding
		}
	}
	if k == "" || !export.Usable(st, e) || (!e.Pinned && !guardExempt && templateOnlyFast(st, e, tpl)) ||
		(!e.Pinned && !guardExempt && entry.CoveredBy(e) != "" && coverLive(st, e)) {
		return Candidate{}, false
	}
	evDays := st.EntryEvidenceDays(e)
	bucket := BucketPrinciple
	switch {
	case e.Pinned && entry.IsTrueUserOwned(e):
		bucket = BucketHot
	case guardExempt:
		bucket = BucketGuardrail
	case e.Facet == entry.Persona:
		bucket = BucketProfile
	case k == entry.KindRules:
		bucket = BucketContract
	}
	var text string
	if unifiedLine {
		text = strings.TrimSpace(recall.Head(e))
	} else {
		text = ResidentText(e)
		if bucket == BucketGuardrail && text != "" && !strings.HasPrefix(text, GuardrailTag) {
			text = FormatResidentLine(GuardrailTag+StripStandingTag(text), "", GuardrailTextMost)
		}
	}
	if text == "" {
		return Candidate{}, false
	}
	dim := ""
	if e.Leverage != nil {
		dim = e.Leverage.Dimension
	}
	grp := GroupOf(st, e)
	if genericTypes[strings.ToLower(strings.TrimSpace(e.Type))] {
		grp = ""
	}
	seedConf := isSeedConfirmedEntry(e)
	hardReason := ""
	if seedConf && e.Seed != nil && e.Seed.Hard {
		hardReason = "seed_hard"
	} else if entry.IsTrueUserOwned(e) && st.EntryHard(e) {
		hardReason = "user_confirmed"
	}
	traceKind := TraceKindEntry
	if guardExempt {
		traceKind = TraceKindGuardrail
	}
	evIDs := normalizeBaseLineageIDs(append([]string{e.ID}, e.Members...))
	return Candidate{
		ID:                 e.ID,
		Text:               text,
		Kind:               k,
		Bucket:             bucket,
		Facet:              string(e.Facet),
		UserOwned:          entry.IsTrueUserOwned(e),
		UserEdited:         e.User != nil && strings.TrimSpace(e.User.Text) != "",
		Pinned:             e.Pinned,
		Hard:               st.EntryHard(e),
		Score:              st.EntryScore(e),
		Days:               evDays,
		Last:               e.Last,
		Dimension:          dim,
		Group:              grp,
		SeedConfirmed:      seedConf,
		GuardrailExempt:    guardExempt,
		HardReason:         hardReason,
		TraceKind:          traceKind,
		LedgerRef:          strings.TrimSpace(e.LedgerRef),
		EvidenceIDs:        evIDs,
		MemoryClassV06:     string(cache.memoryClassV06(e)),
		PermissionPolarity: cache.entryPermissionPolarity(e),
		AnchorTerms:        core15EntryAnchorTerms(e),
		Domain:             deriveWireDomain(e, Entry{}),
	}, true
}

// HotSlotCandidate returns e as a Band 0 candidate when it is user-pinned or an
// unresolved fast-path correction, enforcing the shared standing safety gates.
func HotSlotCandidate(st *store.State, e *entry.Entry, tpl map[string]bool, now time.Time) (Candidate, bool) {
	c, reason := hotSlotCandidateCached(st, e, tpl, now, nil, false)
	return c, reason == ""
}

func hotSlotCandidateCached(st *store.State, e *entry.Entry, tpl map[string]bool, now time.Time, cache *standingClassifyCache, pendingSegment bool) (Candidate, string) {
	if e == nil {
		return Candidate{}, entry.Band0ExcludeInactive
	}
	pinnedOwned := e.Pinned && entry.IsTrueUserOwned(e)
	pending := pendingSegment && entry.IsPendingDisposition(e)
	if !pinnedOwned {
		if pendingSegment {
			if !entry.IsPendingDisposition(e) {
				return Candidate{}, entry.Band0ExcludeInactive
			}
		} else if !entry.IsFastHot(e, now, HotSlotTTLDays) {
			return Candidate{}, "fast_hot_expired"
		}
	}
	if reason := standingForbiddenReason(st, e, pendingSegment); reason != "" {
		return Candidate{}, reason
	}
	evIDs := normalizeBaseLineageIDs(append([]string{e.ID}, e.Members...))
	permPol := cache.entryPermissionPolarity(e)
	if pinnedOwned {
		k := entry.KindOf(e)
		if k == "" {
			if k = entry.KindOfFacet(string(e.Facet)); k == "" {
				k = entry.KindUnderstanding
			}
		}
		return Candidate{
			ID:                 e.ID,
			Text:               ResidentText(e),
			Kind:               k,
			Bucket:             BucketHot,
			Pending:            pending,
			Facet:              string(e.Facet),
			UserOwned:          true,
			UserEdited:         e.User != nil && strings.TrimSpace(e.User.Text) != "",
			Pinned:             true,
			Score:              st.EntryScore(e),
			Last:               e.Last,
			TraceKind:          TraceKindEntry,
			LedgerRef:          strings.TrimSpace(e.LedgerRef),
			EvidenceIDs:        evIDs,
			MemoryClassV06:     string(cache.memoryClassV06(e)),
			PermissionPolarity: permPol,
			AnchorTerms:        core15EntryAnchorTerms(e),
		}, ""
	}
	if permPol == entry.PermissionGrantOrRelax {
		return Candidate{}, entry.Band0ExcludeGrantOrRelax
	}
	if reason := st.EntryBand0ExclusionReason(e); reason != "" && (!pendingSegment || reason != entry.Band0ExcludeNotCorrectionOrDur) {
		return Candidate{}, reason
	}
	if templateOnlyFast(st, e, tpl) {
		return Candidate{}, "template_only"
	}
	if !pending && entry.CoveredBy(e) != "" && coverLive(st, e) {
		return Candidate{}, "covered_by_standing"
	}
	return Candidate{
		ID:                 e.ID,
		Text:               ResidentText(e),
		Kind:               entry.KindRules,
		Bucket:             BucketHot,
		Pending:            pending,
		Facet:              string(e.Facet),
		Hard:               true,
		Score:              st.EntryScore(e),
		Last:               entry.FastHotDay(e),
		TraceKind:          TraceKindEntry,
		LedgerRef:          strings.TrimSpace(e.LedgerRef),
		EvidenceIDs:        evIDs,
		MemoryClassV06:     string(cache.memoryClassV06(e)),
		PermissionPolarity: permPol,
		AnchorTerms:        core15EntryAnchorTerms(e),
	}, ""
}

// UnabsorbedRuleHotCandidate promotes a high-certainty universal rule (UserOwned, Hard, or cross-month Abstract with
// Count >= 3) first seen strictly after the latest L1 build day (l1LatestDay, YYYY-MM-DD) into Band 0 (Hot Slot)
// within HotSlotTTLDays of now, excluding all ops_runbook, assistant_note, ephemeral, grant_or_relax, and sensitive entries.
func UnabsorbedRuleHotCandidate(st *store.State, e *entry.Entry, tpl map[string]bool, l1LatestDay string, now time.Time) (Candidate, bool) {
	return unabsorbedRuleHotCandidateCached(st, e, tpl, l1LatestDay, now, nil)
}

func unabsorbedRuleHotCandidateCached(st *store.State, e *entry.Entry, tpl map[string]bool, l1LatestDay string, now time.Time, cache *standingClassifyCache) (Candidate, bool) {
	if e == nil || l1LatestDay == "" || e.First == "" || e.First <= l1LatestDay {
		return Candidate{}, false
	}
	if firstTime, err := time.Parse("2006-01-02", e.First); err != nil || now.Sub(firstTime) > time.Duration(HotSlotTTLDays)*24*time.Hour {
		return Candidate{}, false
	}
	isUserOwned := entry.IsTrueUserOwned(e)
	highAbstract := e.Grain == entry.Abstract && e.Count >= 3 && e.Facet == entry.Interaction
	hard := st.EntryHard(e)
	if !isUserOwned && !hard && !highAbstract {
		return Candidate{}, false
	}
	k := entry.KindOf(e)
	if k == "" {
		k = entry.KindOfFacet(string(e.Facet))
	}
	if k != entry.KindRules {
		return Candidate{}, false
	}
	if standingForbiddenReason(st, e, false) != "" {
		return Candidate{}, false
	}
	permPol := cache.entryPermissionPolarity(e)
	if permPol == entry.PermissionGrantOrRelax {
		return Candidate{}, false
	}
	if !(e.Pinned && isUserOwned) && !st.EntryPassesBand0SecondaryGate(e) {
		return Candidate{}, false
	}
	if !export.Usable(st, e) || templateOnlyFast(st, e, tpl) || (entry.CoveredBy(e) != "" && coverLive(st, e)) {
		return Candidate{}, false
	}
	evIDs := normalizeBaseLineageIDs(append([]string{e.ID}, e.Members...))
	return Candidate{
		ID:                 e.ID,
		Text:               ResidentText(e),
		Kind:               k,
		Bucket:             BucketHot,
		Facet:              string(e.Facet),
		UserOwned:          isUserOwned,
		Hard:               hard,
		Score:              st.EntryScore(e),
		Last:               e.Last,
		TraceKind:          TraceKindEntry,
		LedgerRef:          strings.TrimSpace(e.LedgerRef),
		EvidenceIDs:        evIDs,
		MemoryClassV06:     string(cache.memoryClassV06(e)),
		PermissionPolarity: permPol,
	}, true
}

// IsUserOwned delegates to entry.IsTrueUserOwned (single source of truth): only genuinely user-sovereign
// entries (SelfReport, FromOnboarding, Pinned, or non-empty User edit) qualify; S6 assistant notes never do.
func IsUserOwned(e *entry.Entry) bool {
	return entry.IsTrueUserOwned(e)
}

// coverLive: the rule that covers e is still there to stand in its place (when it went, e stands again).
func coverLive(st *store.State, e *entry.Entry) bool {
	x := st.Entries[entry.CoveredBy(e)]
	return x != nil && x.Live()
}

// GroupOf is the class an entry's line counts towards in the standing set: its facet and its type as the type table
// names it now (a renamed type under its new name); "" without a type.
func GroupOf(st *store.State, e *entry.Entry) string {
	if e == nil {
		return ""
	}
	resolved, ok := st.ResolveTypeGroup(e.Facet, e.Type)
	if !ok {
		return ""
	}
	return string(e.Facet) + ":" + resolved
}

// Quote is a line of the user's own words behind e, for recall on demand ("原话：「…」（day）"); "" when it rests on
// no line of the user's.
func Quote(e *entry.Entry) string {
	return QuoteWith(nil, e)
}

// QuoteWith is like Quote, resolving externalized Evidence quotes via st when provided.
func QuoteWith(st *store.State, e *entry.Entry) string {
	findQuote := func(evs []entry.Evidence) string {
		for i := len(evs) - 1; i >= 0; i-- {
			ev := evs[i]
			if ev.Who != entry.WhoSelf || entry.IsExcludedOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
				continue
			}
			raw := st.QuoteOf(ev)
			if strings.TrimSpace(raw) == "" {
				continue
			}
			q := clip(strings.Join(strings.Fields(raw), " "), quoteMost)
			return "原话：「" + q + "」（" + ev.Day + "）"
		}
		return ""
	}
	if q := findQuote(st.EntryResidentEvidence(e)); q != "" {
		return q
	}
	if st != nil && st.IsEvidenceLazy(e) {
		return findQuote(st.EntryEvidence(e))
	}
	return ""
}

// quoteMost is the longest quote a recalled line carries, in characters.
const quoteMost = 80

// HubRulebookDuplicate reports whether standing candidate c duplicates an active Hub managed rulebook rule (the
// same check the pre-compilation dedup gate applies), with the matched rule reference. Offline audits (migrate-v06)
// use it to verify that compiled standing carries 0 managed-rulebook duplicates.
func HubRulebookDuplicate(c Candidate, rules []RulebookRule) (bool, string) {
	return matchesHubRulebook(c, rules)
}

// ---------------------------------------------------------------------------
// Core15 standing nucleus selector.
//
// This is a deterministic, I/O-free selector: it only ranks the Candidate metadata the compilation
// already projected (pin/edit flags, guardrail band, hard+user-confirmed, structured subjects anchors,
// violation counters). The chosen roster is runtime data and must never be statically written into
// the repository. The legacy v05/v06 path above is unchanged for the default "legacy" profile.
// ---------------------------------------------------------------------------

// core15IsRuleCandidate reports whether c belongs to the core-nucleus candidate universe: current
// rules and anti-misread boundaries (plus pinned/hard sovereign entries), excluding pure [画] profile
// and [原] principle lines, which the self-card and atlas surface projects into the self card and memory map.
func core15IsRuleCandidate(c Candidate) bool {
	if c.Pinned || c.GuardrailExempt || c.Hard {
		return true
	}
	switch c.bucket() {
	case BucketHot, BucketGuardrail, BucketContract:
		return true
	}
	if c.Kind == entry.KindRules {
		return true
	}
	t := strings.TrimSpace(c.Text)
	return strings.HasPrefix(t, GuardrailTag) || strings.HasPrefix(t, hardTagPrefix) || strings.HasPrefix(t, "[契]")
}

// core15IsGuardrail identifies the existing [界] anti-misread band (tag, bucket, or exemption flag).
func core15IsGuardrail(c Candidate) bool {
	return c.Bucket == BucketGuardrail || c.GuardrailExempt ||
		strings.HasPrefix(strings.TrimSpace(c.Text), GuardrailTag)
}

// core15HardUserConfirmed reports a hard rule that carries a user confirmation signal: a confirmed
// seed, the user_confirmed hard reason, or a genuinely user-owned projection (ledger user-edited /
// user-authored, curated IsTrueUserOwned).
func core15HardUserConfirmed(c Candidate) bool {
	if !c.Hard && !strings.HasPrefix(strings.TrimSpace(c.Text), hardTagPrefix) {
		return false
	}
	return c.SeedConfirmed ||
		strings.EqualFold(strings.TrimSpace(c.HardReason), "user_confirmed") ||
		c.UserOwned
}

// core15HasObjectAnchor reports whether the candidate carries structured object terms (tool, project,
// person alias, or other tag), either projected on Subjects (ledger/L1 tags or direct callers) or on
// AnchorTerms (curated entry fields). Anchored rules are deferred out of the unanchored core and reach
// the Hub per-turn entity segment through their welded subjects.
func core15HasObjectAnchor(c Candidate) bool {
	return len(Core15AnchorTerms(c)) > 0
}

// Core15AnchorTerms merges the candidate's structured subject tags and curated-entry anchor projection,
// bounded/deduped by the same core15 subject-welding rules.
func Core15AnchorTerms(c Candidate) []string {
	return Core15WeldSubjects(c.Subjects, c.AnchorTerms)
}

// core15Violations60 returns the recorded violation/counter-example count for the last 60 days.
// RecentViol60d is the explicit window projection; when the legacy compiler only populated the
// cumulative/14-day counters, RecentViol14d is a strict subset of the 60-day window and serves as a
// deterministic lower-bound key. Zero means no recorded recent counter; the stable input order then
// decides ties deterministically.
func core15Violations60(c Candidate) int {
	if c.RecentViol60d > 0 {
		return c.RecentViol60d
	}
	return c.RecentViol14d
}

// core15Less implements the five-level priority cascade as a lexicographic descending key:
//
//	1a. user-pinned; 1b. user hand-edited / user-authored / user-owned;
//	2. [界] guardrail band;
//	3. hard rule confirmed by the user;
//	4. no concrete object anchor first (anchored rules defer to the subjects tail);
//	5. last-60-day violation count descending.
//
// sort.SliceStable preserves the candidate input order for fully equal keys, giving a reproducible
// total order without any clock or randomness.
func core15Less(a, b Candidate) bool {
	if a.Pinned != b.Pinned {
		return a.Pinned
	}
	if a.UserOwned != b.UserOwned {
		return a.UserOwned
	}
	ag, bg := core15IsGuardrail(a), core15IsGuardrail(b)
	if ag != bg {
		return ag
	}
	ah, bh := core15HardUserConfirmed(a), core15HardUserConfirmed(b)
	if ah != bh {
		return ah
	}
	an, bn := core15HasObjectAnchor(a), core15HasObjectAnchor(b)
	if an != bn {
		return !an // unanchored (anchor=false) ranks before anchored (anchor=true)
	}
	av, bv := core15Violations60(a), core15Violations60(b)
	if av != bv {
		return av > bv
	}
	// Final deterministic tiebreak by ID: the candidate assembly order on the wantTrace=false page
	// path comes from map iteration and is not stable across runs. Equal priority/violation keys must
	// still yield a reproducible roster for identical state.
	if a.ID != b.ID {
		return a.ID < b.ID
	}
	return false
}

// core15EntryAnchorTerms projects the structured object anchors of a curated entry (the same fields
// Subjects() reads for the wire subjects) into candidate metadata for the core15 no-anchor key. It is
// a read-only projection used solely by the core15 selector.
func core15EntryAnchorTerms(e *entry.Entry) []string {
	if e == nil {
		return nil
	}
	var terms []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || slices.Contains(terms, s) {
			return
		}
		terms = append(terms, clipUTF8Bytes(s, MaxSubject))
	}
	add(e.Object)
	if o := strings.TrimSpace(e.Impact.Object); utf8.RuneCountInString(o) <= 24 {
		add(o)
	}
	for _, sc := range e.Scopes {
		if sc.Kind != entry.ScopeGlobal {
			add(sc.Name)
		}
	}
	if e.Facet == entry.World {
		add(e.Subject)
		add(e.Target)
	}
	return terms
}

func core15LineSize(c Candidate) int { return len(c.Text) + residentOverhead }

// Core15RuleBytes sums the rendered wire size (line bytes plus the Hub's "- " / newline overhead)
// of the chosen core-rule lines — the 1,600 B rule-segment budget measure.
func Core15RuleBytes(cs []Candidate) int {
	n := 0
	for _, c := range cs {
		n += core15LineSize(c)
	}
	return n
}

// Core15TotalBytes is the total standing-set byte measure under the 8,192 B outer cap. For core15
// the core nucleus is the whole standing set (self card and map are separate surfaces), so it equals
// Core15RuleBytes today; the separate helper keeps the outer cap explicit.
func Core15TotalBytes(cs []Candidate) int { return Core15RuleBytes(cs) }

// core15OtherSectionTag reports the leading non-hard section tag of a rendered
// core line ("[界]", "[画]", "[原]", "[契]", "[热]" and the legacy Chinese
// bracket forms), or "" when the line has no such prefix. A line carrying one of
// these belongs to another layer and must never receive a [硬] prefix.
func core15OtherSectionTag(text string) string {
	t := strings.TrimSpace(text)
	for _, tag := range []string{
		GuardrailTag, ProfileTag, PrincipleTag, "[契]", "[热]",
		"【边界】", "【护栏】", "【画像】", "【原则】",
	} {
		if strings.HasPrefix(t, tag) {
			return tag
		}
	}
	return ""
}

// core15IsHardMarked reports whether c belongs to the hard-rule layer: the Hard flag
// (a ledger rule projected with status="hard", including violation-promoted extracted
// rules) or a leading [硬] marker already present in the rendered line (hard rules
// produced by overview/state carriers).
//
// The anti-misread guardrail layer is excluded FIRST: production assembly can project
// a kind="guardrail", status="hard" ledger boundary with Bucket=BucketGuardrail,
// GuardrailExempt=true, a "[界]" line AND Hard=true (and SeedConfirmed=true). Such a
// line is a [界] boundary, not a [硬] hard rule; counting it as hard would both
// saturate the floor quota with guardrails (disabling the swap for real hard rules)
// and make tag alignment emit a "[硬] [界]" double tag.
func core15IsHardMarked(c Candidate) bool {
	t := strings.TrimSpace(c.Text)
	// The [界] anti-misread layer owns the line even when its ledger carrier has
	// status="hard" and Hard=true; reclassifying it as a hard rule would saturate
	// the floor quota with guardrails and make tag alignment emit a "[硬] [界]"
	// double tag. Other non-hard section prefixes ("[契]", "[画]", "[原]", ...)
	// likewise keep their layer.
	if core15IsGuardrail(c) || core15OtherSectionTag(t) != "" {
		return false
	}
	return c.Hard || strings.HasPrefix(t, hardTagPrefix) || strings.HasPrefix(t, "【硬】")
}

// core15ProtectedHard is the generic hard-rule floor class. It covers every ACTIVE hard
// rule that carries a sovereignty or violation signal: user-confirmed hard rules
// (seed/user-owned/user_confirmed), hard rules with a recent 14-day violation
// (RecentViol14d > 0), or hard rules with a high cumulative violation count
// (ViolationCount >= Core15HardViolationPromoteCount). High-frequency violation-promoted
// extracted rules with SeedConfirmed=false/UserOwned=false qualify here even though the
// plain cascade ranks them below the user-confirmed hard tier; without this floor, a
// repeatedly violated hard boundary could be pushed out of the 15-seat nucleus by a
// monopoly of [界] guardrail lines.
//
// The predicate is purely structural over projected metadata: it contains no personal
// wording and applies uniformly to any ledger.
func core15ProtectedHard(c Candidate) bool {
	if !core15IsHardMarked(c) {
		return false
	}
	return core15HardUserConfirmed(c) || c.RecentViol14d > 0 || c.ViolationCount >= Core15HardViolationPromoteCount
}

// IsCore15ProtectedHard reports whether c qualifies for the core15 hard-rule
// floor quota. It is a pure read-only observation helper wrapping
// core15ProtectedHard without altering any production selection behavior.
func IsCore15ProtectedHard(c Candidate) bool {
	return core15ProtectedHard(c)
}

// core15HardFloorViolations is the deterministic violation-frequency key for ordering
// the reserved hard seats: the strongest projected recent/cumulative counter.
func core15HardFloorViolations(c Candidate) int {
	return max(c.RecentViol60d, c.RecentViol14d, c.ViolationCount)
}

// core15HardFloorLess orders the guaranteed hard-floor candidates by the task-locked
// key: violation frequency descending, then no-object-anchor first (unanchored hub
// rules reach the per-turn segment through the nucleus; anchored ones defer to subjects),
// then stable ID ascending. sort.SliceStable is not relied upon for the final tie because
// ID is the explicit last key.
func core15HardFloorLess(a, b Candidate) bool {
	if av, bv := core15HardFloorViolations(a), core15HardFloorViolations(b); av != bv {
		return av > bv
	}
	an, bn := core15HasObjectAnchor(a), core15HasObjectAnchor(b)
	if an != bn {
		return !an
	}
	return a.ID < b.ID
}

// core15QuotaCut applies the count cap (Core15MaxRules) with the hard-rule floor.
// ranked is the deduped pool in priority cascade order. The returned roster is
// kept in cascade order so the existing priority presentation (pinned -> user-owned ->
// [界] -> confirmed hard -> anchor/violation keys) is unchanged whenever no floor swap
// is needed. When the plain top-15 would admit fewer than Core15HardFloorSeats
// protected hard rules, the highest-priority hard-floor candidates outside the cut are
// swapped in for the lowest-priority non-protected tail members (pinned lines are never
// displaced). The result never exceeds Core15MaxRules.
func core15QuotaCut(ranked []Candidate) []Candidate {
	if len(ranked) <= Core15MaxRules {
		return slices.Clone(ranked)
	}
	base := slices.Clone(ranked[:Core15MaxRules])
	protectedInBase := map[string]bool{}
	for _, c := range base {
		if core15ProtectedHard(c) {
			protectedInBase[c.ID] = true
		}
	}
	need := Core15HardFloorSeats - len(protectedInBase)
	if need <= 0 {
		return base
	}
	// Hard candidates outside the plain cut, ordered by the dedicated floor key.
	var outside []Candidate
	for _, c := range ranked[Core15MaxRules:] {
		if core15ProtectedHard(c) {
			outside = append(outside, c)
		}
	}
	sort.SliceStable(outside, func(i, j int) bool { return core15HardFloorLess(outside[i], outside[j]) })
	// Choose the floor winners first; only actual swaps displace base members.
	winners := make([]Candidate, 0, need)
	winnerIDs := map[string]bool{}
	for _, c := range outside {
		if len(winners) >= need {
			break
		}
		if protectedInBase[c.ID] || winnerIDs[c.ID] {
			continue
		}
		winnerIDs[c.ID] = true
		winners = append(winners, c)
	}
	if len(winners) == 0 {
		return base
	}
	// Removable base members, tail-first: never a pinned line or an already
	// admitted protected hard rule.
	var removable []int
	for i := len(base) - 1; i >= 0; i-- {
		c := base[i]
		if c.Pinned || core15ProtectedHard(c) {
			continue
		}
		removable = append(removable, i)
	}
	if len(removable) < len(winners) {
		winners = winners[:len(removable)]
	}
	if len(winners) == 0 {
		return base
	}
	remove := map[string]bool{}
	for k := 0; k < len(winners); k++ {
		remove[base[removable[k]].ID] = true
	}
	chosen := make([]Candidate, 0, Core15MaxRules)
	for _, c := range base {
		if remove[c.ID] {
			continue
		}
		chosen = append(chosen, c)
	}
	chosen = append(chosen, winners...)
	// Restore the locked cascade presentation order for the merged roster.
	sort.SliceStable(chosen, func(i, j int) bool { return core15Less(chosen[i], chosen[j]) })
	if len(chosen) > Core15MaxRules {
		chosen = slices.Clone(chosen[:Core15MaxRules])
	}
	return chosen
}

// core15ApplyHardTags deterministically prefixes the [硬] marker to chosen hard-layer
// lines that the assembly projected without one (ledger status=hard contract lines get
// their tag in the legacy allocator, not in the core15 assembly). Candidates already
// carrying the marker (or a legacy 【硬】 form normalized by StripStandingTag) are left
// alone; the byte budgets are measured after tagging so the caps stay exact.
func core15ApplyHardTags(chosen []Candidate) {
	for i := range chosen {
		c := &chosen[i]
		t := strings.TrimSpace(c.Text)
		if !core15IsHardMarked(*c) {
			continue
		}
		if strings.HasPrefix(t, hardTagPrefix) {
			continue
		}
		if strings.HasPrefix(t, "【硬】") {
			c.Text = hardTagPrefix + strings.TrimSpace(strings.TrimPrefix(t, "【硬】"))
			continue
		}
		c.Text = hardTagPrefix + t
	}
}

// SelectCore15 is the pure core15 nucleus selector with the hard-rule floor. It
// filters to current rule/guardrail candidates, sorts by the priority cascade, collapses
// cross-carrier duplicates, applies the count cap with the generic hard-rule quota
// balance (core15QuotaCut), stamps the [硬] layer marker, then enforces the 1,600 B
// rule-segment and 8,192 B total caps by dropping lowest-priority tail lines while
// preserving protected hard rules as long as any non-protected tail remains. A single
// oversize head line is clipped UTF-8-safely so the hard byte invariants always hold
// (production candidate lines are already section-clipped). It performs no I/O and reads
// no clock.
func SelectCore15(cands []Candidate) []Candidate {
	pool := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		if strings.TrimSpace(c.Text) == "" || !core15IsRuleCandidate(c) {
			continue
		}
		pool = append(pool, c)
	}
	sort.SliceStable(pool, func(i, j int) bool { return core15Less(pool[i], pool[j]) })
	// Collapse the same rule arriving through multiple carriers
	// (a curated state entry and a ledger item with verbatim-identical text)
	// before the count/byte caps, so a duplicate cannot occupy two of the 15
	// nucleus slots. The first (highest-priority) occurrence is kept.
	pool = core15DedupCarriers(pool)

	chosen := core15QuotaCut(pool)
	core15ApplyHardTags(chosen)
	// Byte caps are inviolable hard invariants. Tiered tail removal protects
	// user pins and the hard-rule floor as long as possible; only a single
	// oversize surviving line is clipped UTF-8-safely.
	chosen = core15EnforceByteCap(chosen, Core15RuleBudgetBytes)
	chosen = core15EnforceByteCap(chosen, Core15TotalBudgetBytes)
	return chosen
}

// core15ByteTailIndex selects the index of the lowest-priority line to remove
// when a core15 byte cap is exceeded. The tiered policy is:
//
//  1. the tail-most line that is neither user-Pinned nor a protected hard rule
//     (ordinary cascade tail; the quota floor and pins survive budget pressure);
//  2. the tail-most line that is not Pinned (under extreme size pressure a
//     protected hard rule may be dropped before any user pin);
//  3. the tail-most line overall (every remaining line is Pinned: the byte cap
//     is an inviolable invariant and outranks pin retention in this pathological
//     case).
//
// It returns -1 only for an empty set.
func core15ByteTailIndex(chosen []Candidate) int {
	for i := len(chosen) - 1; i >= 0; i-- {
		c := chosen[i]
		if !c.Pinned && !core15ProtectedHard(c) {
			return i
		}
	}
	for i := len(chosen) - 1; i >= 0; i-- {
		if !chosen[i].Pinned {
			return i
		}
	}
	if len(chosen) > 0 {
		return len(chosen) - 1
	}
	return -1
}

// core15EnforceByteCap shrinks chosen until its rendered wire measure is at
// most budget bytes, removing one tier-selected tail line per iteration. When a
// single line remains and itself exceeds the budget it is clipped UTF-8-safely
// to budget-residentOverhead so the returned roster always satisfies the cap.
func core15EnforceByteCap(chosen []Candidate, budget int) []Candidate {
	for Core15RuleBytes(chosen) > budget {
		if len(chosen) > 1 {
			if idx := core15ByteTailIndex(chosen); idx >= 0 {
				chosen = append(chosen[:idx], chosen[idx+1:]...)
				continue
			}
		}
		if len(chosen) == 1 {
			chosen[0].Text = clipUTF8Bytes(chosen[0].Text, budget-residentOverhead)
		}
		break
	}
	return chosen
}

// core15DedupCarriers removes cross-carrier duplicates from a priority-sorted
// candidate list, keeping the first (highest-priority) occurrence. Two
// candidates are the same rule when their rendered bodies match after stripping
// leading section tags and normalizing whitespace / full-half-width
// punctuation, or when they share a non-empty LedgerRef. This fixes the
// offline-drill defect where the state and ledger carriers of one rule were
// both selected and occupied two of the 15 slots.
func core15DedupCarriers(cs []Candidate) []Candidate {
	bodySeen := map[string]bool{}
	refSeen := map[string]bool{}
	out := make([]Candidate, 0, len(cs))
	for _, c := range cs {
		bodyKey := core15DedupBodyKey(c.Text)
		refKey := strings.ToLower(strings.TrimSpace(c.LedgerRef))
		if bodyKey != "" && bodySeen[bodyKey] {
			continue
		}
		if refKey != "" && refSeen[refKey] {
			continue
		}
		if bodyKey != "" {
			bodySeen[bodyKey] = true
		}
		if refKey != "" {
			refSeen[refKey] = true
		}
		out = append(out, c)
	}
	return out
}

// core15DedupBodyKey normalizes a rendered rule line for duplicate detection:
// repeated leading section tags ([界]/[硬]/[原]/[契]/[画]) are stripped,
// full-width punctuation and the ideographic space are folded to ASCII,
// whitespace runs collapse and the result is lower-cased.
func core15DedupBodyKey(text string) string {
	t := strings.TrimSpace(text)
	tags := []string{GuardrailTag, HardTag, PrincipleTag, ProfileTag, "[契]"}
	for {
		stripped := false
		for _, tag := range tags {
			if strings.HasPrefix(t, tag) {
				t = strings.TrimSpace(strings.TrimPrefix(t, tag))
				stripped = true
			}
		}
		if !stripped {
			break
		}
	}
	var b strings.Builder
	for _, r := range t {
		switch r {
		case '　':
			r = ' '
		case '（':
			r = '('
		case '）':
			r = ')'
		case '：':
			r = ':'
		case '，':
			r = ','
		case '。':
			r = '.'
		case '；':
			r = ';'
		case '！':
			r = '!'
		case '？':
			r = '?'
		case '、':
			r = ','
		case '【':
			r = '['
		case '】':
			r = ']'
		case '“', '”':
			r = '"'
		case '‘', '’':
			r = '\''
		}
		b.WriteRune(r)
	}
	return strings.ToLower(strings.Join(strings.Fields(b.String()), " "))
}

// Core15WeldSubjects deterministically welds subject terms onto a rule or fact record for the
// Hub per-turn entity segment. Inputs are existing structured fields/tags (object, tool,
// project, person aliases). The result strictly satisfies the wire limits: at most MaxSubjects
// (16) terms, each at most MaxSubject (80) bytes, UTF-8 safe, trimmed, non-empty, deduplicated
// case-insensitively with first-occurrence order preserved. It never invents terms.
//
// Project-scope protection: when any input carries a valid
// "scope:project:<slug>" marker, one of the 16 slots is reserved for it exactly as
// collectBoundedSubjects does, so a prefix of 16 ordinary terms can never crowd the project
// scope tag out of the final list.
func Core15WeldSubjects(raws ...[]string) []string {
	// Find the first valid project-scope marker up front and canonicalize it (slug normalization
	// + 80-byte bound), mirroring collectBoundedSubjects' reservedProjectScope scan.
	var reservedScope string
	for _, list := range raws {
		for _, raw := range list {
			if isProjectScopeSubject(strings.TrimSpace(raw)) {
				reservedScope = ProjectScopeSubject(raw)
				break
			}
		}
		if reservedScope != "" {
			break
		}
	}

	out := make([]string, 0, MaxSubjects)
	seen := make(map[string]bool)
	ordinaryCount := 0
	hasScope := false
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" || len(out) >= MaxSubjects {
			return
		}
		isScope := isProjectScopeSubject(s)
		if isScope {
			s = ProjectScopeSubject(s)
		} else {
			s = clipUTF8Bytes(s, MaxSubject)
		}
		if strings.TrimSpace(s) == "" {
			return
		}
		key := strings.ToLower(s)
		if seen[key] {
			return
		}
		// While the reserved scope has not been placed yet, ordinary terms may use at most
		// MaxSubjects-1 slots so the final slot stays free for the project-scope marker.
		if !isScope && reservedScope != "" && !hasScope && ordinaryCount >= MaxSubjects-1 {
			return
		}
		seen[key] = true
		out = append(out, s)
		if isScope {
			hasScope = true
		} else {
			ordinaryCount++
		}
	}
	for _, list := range raws {
		for _, raw := range list {
			add(raw)
		}
	}
	// Ensure the reserved scope marker is present even if its occurrence was deduplicated or the
	// reservation window was consumed; make room by dropping the last ordinary term if full.
	if reservedScope != "" && !hasScope {
		key := strings.ToLower(reservedScope)
		if !seen[key] {
			if len(out) >= MaxSubjects {
				out = out[:MaxSubjects-1]
			}
			seen[key] = true
			out = append(out, reservedScope)
		}
	}
	return out
}

// core15Resident runs the core15 profile over the already-assembled candidate pool: it applies the
// same shared safety gates as the legacy compiler (lineage tombstones, Hub rulebook dedup,
// workflow_policy 60-day decay, Band 0 hot-slot safety), then the pure SelectCore15 ordering/caps.
// With wantTrace it returns deterministic ExitTraceItems for every input candidate, mirroring the
// legacy trace dispositions so ExitTrace audits and the exits CLI keep working in core15 mode.
func core15Resident(cands []Candidate, asOfDay string, wantTrace bool, opts ResidentOptions) ([]Candidate, []entry.ExitTraceItem) {
	blockedAdmitDisp := map[string]string{}
	blockedAdmitReason := map[string]string{}
	blockedAdmitCoveredBy := map[string]string{}
	blockedHotDisp := map[string]string{}
	blockedHotReason := map[string]string{}

	gated := make([]Candidate, 0, len(cands))
	allInput := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		if strings.TrimSpace(c.Text) == "" {
			continue
		}
		c.Bucket = c.bucket()
		if wantTrace {
			allInput = append(allInput, c)
		}
		if ok, disp, reason, covBy := admitStandingCandidate(c, opts, asOfDay, GateSetLegacyCandidate); !ok {
			if c.ID != "" {
				blockedAdmitDisp[c.ID] = disp
				blockedAdmitReason[c.ID] = reason
				blockedAdmitCoveredBy[c.ID] = covBy
			}
			continue
		}
		// Hot-slot safety gates identical to the legacy Band 0 entry.
		if c.Bucket == BucketHot && !c.IsConfirmedHard() {
			stripped := StripStandingTag(c.Text)
			if strings.EqualFold(strings.TrimSpace(c.MemoryClassV06), string(entry.ClassEphemeral)) ||
				entry.IsAdhocIncidentShellText(stripped) {
				if c.ID != "" {
					blockedHotDisp[c.ID] = entry.ExitDispExcluded
					if c.IsAutoHard() {
						blockedHotReason[c.ID] = entry.ExitReasonAutoHardSafetyBlocked
					} else {
						blockedHotReason[c.ID] = entry.ExitReasonEphemeralExpired
					}
				}
				continue
			}
			if entry.IsAssistantReportingScriptText(stripped) {
				if c.ID != "" {
					blockedHotDisp[c.ID] = entry.ExitDispExcluded
					if c.IsAutoHard() {
						blockedHotReason[c.ID] = entry.ExitReasonAutoHardSafetyBlocked
					} else {
						blockedHotReason[c.ID] = entry.ExitReasonUntrustedAgentOnly
					}
				}
				continue
			}
			if !(c.Pinned && c.UserOwned) {
				effPol := opts.classifyCache.permissionPolarity(stripped, c.PermissionPolarity)
				if effPol == entry.PermissionGrantOrRelax {
					if c.ID != "" {
						blockedHotDisp[c.ID] = entry.ExitDispRecallOnly
						if c.IsAutoHard() {
							blockedHotReason[c.ID] = entry.ExitReasonAutoHardSafetyBlocked
						} else {
							blockedHotReason[c.ID] = entry.ExitReasonPendingUserConfirm
						}
					}
					continue
				}
			}
		}
		gated = append(gated, c)
	}

	chosen := SelectCore15(gated)
	chosenIDs := make(map[string]bool, len(chosen))
	for _, c := range chosen {
		chosenIDs[c.ID] = true
	}

	if !wantTrace {
		return chosen, nil
	}

	traces := make([]entry.ExitTraceItem, 0, len(allInput))
	tracedID := map[string]bool{}
	for _, c := range allInput {
		if c.ID == "" || tracedID[c.ID] {
			continue
		}
		tracedID[c.ID] = true
		kind := c.TraceKind
		if kind == "" {
			switch {
			case c.Bucket == BucketGuardrail || c.GuardrailExempt:
				kind = TraceKindGuardrail
			case c.FromLedger:
				kind = TraceKindLedgerRule
			default:
				kind = TraceKindEntry
			}
		}
		tr := entry.ExitTraceItem{ID: c.ID, Kind: kind, Text: tracePreview(c.Text)}
		switch {
		case chosenIDs[c.ID]:
			tr.Disposition = entry.ExitDispStanding
			tr.Slot = Core15Slot
		case blockedAdmitDisp[c.ID] != "":
			tr.Disposition = blockedAdmitDisp[c.ID]
			tr.ExcludeReason = blockedAdmitReason[c.ID]
			tr.CoveredBy = blockedAdmitCoveredBy[c.ID]
		case blockedHotReason[c.ID] != "":
			tr.Disposition = blockedHotDisp[c.ID]
			if tr.Disposition == "" {
				tr.Disposition = entry.ExitDispRecallOnly
			}
			tr.ExcludeReason = blockedHotReason[c.ID]
		default:
			tr.Disposition = entry.ExitDispRecallOnly
			tr.ExcludeReason = entry.ExitReasonBudgetFull
		}
		traces = append(traces, tr)
	}
	return chosen, traces
}
