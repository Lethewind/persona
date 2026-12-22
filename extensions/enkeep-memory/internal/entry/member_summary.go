package entry

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
)

// ColdClaimsSummaryVersion is the current schema version for MemberSummary.ColdClaims.
// A hot container with ColdClaimsVersion >= ColdClaimsSummaryVersion carries a complete
// pre-aggregated cold-member claims projection, reliably distinguishing "computed and
// empty" from legacy state.json snapshots where ColdClaimsVersion == 0.
const ColdClaimsSummaryVersion = 1

// ColdClaimsMaxDepth matches settle.claimsMemberMaxDepth (6 levels deep).
const ColdClaimsMaxDepth = 6

// QuoteNormHash returns a compact 16-hex-char deterministic hash of a normalized quote string
// for cross-tier deduplication without persisting raw quote text inside MemberSummary.
func QuoteNormHash(normQ string) string {
	if normQ == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(normQ))
	return hex.EncodeToString(sum[:8])
}

// MemberSummary is a compact read-only projection of a class or abstract entry's
// members (and counters), materialized on hot entries when cold tiering moves
// referenced lower-grain entries off the hot heap.
//
// It is persisted with omitempty (ignored by older readers; wire format unchanged)
// and cleared whenever the full corpus is loaded back into memory (AcquireCold,
// Load, Rehydrate), preserving 0-loss single-file round-trips.
type MemberSummary struct {
	// Tagging & sensitivity (memsrc.Tagged, memsrc.Tags, resident.standingForbidden).
	Resolved          int      `json:"resolved,omitempty"`
	AllTagged         bool     `json:"all_tagged,omitempty"`
	BackfillCats      []string `json:"backfill_cats,omitempty"`
	BackfillSpace     string   `json:"backfill_space,omitempty"`
	ColdSensitiveLive bool     `json:"cold_sensitive_live,omitempty"`

	// Lineage & liveness (memsrc.expandLineageIDs, overview.expandedCoveredIDs, counters).
	DeadMembers     []string `json:"dead_members,omitempty"`
	GrandLineageIDs []string `json:"grand_lineage_ids,omitempty"`
	LiveCounters    int      `json:"live_counters,omitempty"`
	DeadCounters    []string `json:"dead_counters,omitempty"`

	// Portrait quote hydration from cold members up to depth 3 (portrait.hydrateQuotesForClaim).
	PortraitQuotes []MemberPortraitQuote `json:"portrait_quotes,omitempty"`

	// People card line summary (people.lineOf; populated only for Facet==People && Grain!=Action).
	People *MemberPeopleSummary `json:"people,omitempty"`

	// Overview recount / contractHard / violations summary from cold descendants up to depth 2.
	Overview *MemberOverviewSummary `json:"overview,omitempty"`

	// Ledger provenance, hydration, and class scoring summary from cold direct members.
	Ledger *MemberLedgerSummary `json:"ledger,omitempty"`

	// Cold-member applicability claims projection (up to ColdClaimsMaxDepth = 6).
	// ColdClaimsVersion >= ColdClaimsSummaryVersion distinguishes a computed (possibly
	// empty) projection from legacy state.json where ColdClaimsVersion == 0.
	ColdClaimsVersion int               `json:"cold_claims_version,omitempty"`
	ColdClaims        []ColdClaimMember `json:"cold_claims,omitempty"`
}

// ColdClaimMember captures the minimal lossless applicability projection of one
// non-hot member (or nested cold container subtree) referenced by a hot container.
// Large prose fields (Text, Quotes, Why, Pitfall, Fix, etc.) are omitted.
type ColdClaimMember struct {
	RefID      string             `json:"r,omitempty"`
	ID         string             `json:"id,omitempty"`
	HotRefID   string             `json:"hr,omitempty"`
	DeadCause  string             `json:"dc,omitempty"`
	Groups     []ClaimGroup       `json:"g,omitempty"`
	Members    []ColdClaimMember  `json:"m,omitempty"`
	Seed       *SeedInfo          `json:"sd,omitempty"`
	Fallback   *ColdClaimFallback `json:"fb,omitempty"`
	Dead       bool               `json:"d,omitempty"`
	PersonFact bool               `json:"pf,omitempty"`
	Container  bool               `json:"ct,omitempty"`
	CycleRef   bool               `json:"cy,omitempty"`
}

// MemberRefID returns the parent-referenced member ID for m (RefID when m was
// resolved across a merge chain, otherwise ID).
func (m ColdClaimMember) MemberRefID() string {
	if m.RefID != "" {
		return m.RefID
	}
	return m.ID
}

// ColdClaimFallback preserves minimal entry-level applicability fields for the rare
// legacy_freeze_refused case where LegacyClaims rejects an out-of-domain date.
type ColdClaimFallback struct {
	Scopes   []Scope    `json:"sc,omitempty"`
	Vt       *ValidTime `json:"vt,omitempty"`
	Reach    string     `json:"r,omitempty"`
	Horizon  string     `json:"h,omitempty"`
	Evidence []Evidence `json:"ev,omitempty"`
}

// ColdClaimsReady reports whether ms carries an up-to-date ColdClaims projection
// (distinguishing a computed-empty container from an uncomputed legacy snapshot).
func (ms *MemberSummary) ColdClaimsReady() bool {
	return ms != nil && ms.ColdClaimsVersion >= ColdClaimsSummaryVersion
}

// InvalidateColdClaimsSummary clears the pre-aggregated ColdClaims projection and
// resets ColdClaimsVersion to 0 so subsequent reads fall back to live lookup until
// the next Retier or backfill refreshes it.
func (e *Entry) InvalidateColdClaimsSummary() {
	if e == nil || e.MemberSummary == nil {
		return
	}
	if e.MemberSummary.ColdClaimsVersion == 0 && len(e.MemberSummary.ColdClaims) == 0 {
		return
	}
	e.MemberSummary.ColdClaimsVersion = 0
	e.MemberSummary.ColdClaims = nil
	if e.MemberSummary.IsEmpty() {
		e.MemberSummary = nil
	}
}

// MemberPortraitQuote holds one deduplicated quote reference from a cold descendant entry.
type MemberPortraitQuote struct {
	Tier     int    `json:"tier,omitempty"`
	Depth    int    `json:"depth,omitempty"`
	QuoteRef string `json:"qr,omitempty"`
	Quote    string `json:"quote,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Day      string `json:"day,omitempty"`
	Source   string `json:"source,omitempty"`
}

// MemberPeopleSummary captures the member-derived line counters, attribution, and tail quotes
// for a people-facet class or abstract entry when any of its members live in the cold tier.
type MemberPeopleSummary struct {
	Lines            int        `json:"lines,omitempty"`
	Reported         int        `json:"reported,omitempty"`
	AllReported      bool       `json:"all_reported,omitempty"`
	ReportedBy       []string   `json:"reported_by,omitempty"`
	FallbackSpeakers []string   `json:"fallback_speakers,omitempty"`
	TailQuotes       []Evidence `json:"tail_quotes,omitempty"`
}

// MemberOverviewSource is one deduplicated user-quoted evidence sighting under cold descendants.
type MemberOverviewSource struct {
	Day       string `json:"d"`
	Ref       string `json:"r"`
	Group     string `json:"g"`
	QuoteHash string `json:"qh"`
}

// MemberDayTag associates a project or person tag with the earliest evidence day of a cold descendant carrying it.
type MemberDayTag struct {
	Name   string `json:"n"`
	MinDay string `json:"d,omitempty"`
}

// MemberOverviewSummary captures the cold-descendant contribution to overview.count, contractHard, and violations.
type MemberOverviewSummary struct {
	Sources          []MemberOverviewSource `json:"sources,omitempty"`
	Projects         []MemberDayTag         `json:"projects,omitempty"`
	People           []MemberDayTag         `json:"people,omitempty"`
	HasUserConfirmed bool                   `json:"user_confirmed,omitempty"`
	CorrDays         []string               `json:"corr_days,omitempty"`
	CueDays          []string               `json:"cue_days,omitempty"`
	CorrRefs         []string               `json:"corr_refs,omitempty"`
}

// MemberLeafEvent captures one non-S6 user-quote event from a cold live direct leaf member of a Class entry.
type MemberLeafEvent struct {
	Day       string `json:"d"`
	Ref       string `json:"r,omitempty"`
	LeafID    string `json:"l"`
	SceneType string `json:"sc,omitempty"`
	Domain    string `json:"dm,omitempty"`
	Workspace string `json:"ws,omitempty"`
	QuoteRef  string `json:"qr,omitempty"`
	QuoteHash string `json:"qh,omitempty"`
	IsCorr    bool   `json:"corr,omitempty"`
}

// MemberDomainEvent captures one canonical quote event key and primary domain for cross-domain checks.
type MemberDomainEvent struct {
	Key    string `json:"k"`
	Domain string `json:"d"`
}

// MemberLedgerHydrate captures 1-hop cold direct-member hydration fields for an Abstract entry without own Evidence.
type MemberLedgerHydrate struct {
	Days         []string            `json:"days,omitempty"`
	Weeks        []string            `json:"weeks,omitempty"`
	Scenes       []string            `json:"scenes,omitempty"`
	Workspaces   []string            `json:"workspaces,omitempty"`
	QuoteIDs     []string            `json:"quote_ids,omitempty"`
	NonS6Quotes  int                 `json:"non_s6_quotes,omitempty"`
	HighStart    bool                `json:"high_start,omitempty"`
	DayPairs     []string            `json:"day_pairs,omitempty"`
	DomainEvents []MemberDomainEvent `json:"domain_events,omitempty"`
}

// MemberClassCand holds a cold live depth-1 Class member's scoring wording under an Abstract root.
type MemberClassCand struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// MemberLedgerSummary captures cold direct-member provenance for ledger exits.
type MemberLedgerSummary struct {
	Leaves     []MemberLeafEvent    `json:"leaves,omitempty"`
	Hydrate    *MemberLedgerHydrate `json:"hydrate,omitempty"`
	ClassCands []MemberClassCand    `json:"class_cands,omitempty"`
}

// Clone returns a deep copy of ms with no shared mutable slices or sub-structs.
func (ms *MemberSummary) Clone() *MemberSummary {
	if ms == nil {
		return nil
	}
	cp := *ms
	if ms.BackfillCats != nil {
		cp.BackfillCats = slices.Clone(ms.BackfillCats)
	}
	if ms.DeadMembers != nil {
		cp.DeadMembers = slices.Clone(ms.DeadMembers)
	}
	if ms.GrandLineageIDs != nil {
		cp.GrandLineageIDs = slices.Clone(ms.GrandLineageIDs)
	}
	if ms.DeadCounters != nil {
		cp.DeadCounters = slices.Clone(ms.DeadCounters)
	}
	if ms.PortraitQuotes != nil {
		cp.PortraitQuotes = slices.Clone(ms.PortraitQuotes)
	}
	if ms.People != nil {
		p := *ms.People
		if p.ReportedBy != nil {
			p.ReportedBy = slices.Clone(p.ReportedBy)
		}
		if p.FallbackSpeakers != nil {
			p.FallbackSpeakers = slices.Clone(p.FallbackSpeakers)
		}
		if p.TailQuotes != nil {
			p.TailQuotes = slices.Clone(p.TailQuotes)
		}
		cp.People = &p
	}
	if ms.Overview != nil {
		ov := *ms.Overview
		if ov.Sources != nil {
			ov.Sources = slices.Clone(ov.Sources)
		}
		if ov.Projects != nil {
			ov.Projects = slices.Clone(ov.Projects)
		}
		if ov.People != nil {
			ov.People = slices.Clone(ov.People)
		}
		if ov.CorrDays != nil {
			ov.CorrDays = slices.Clone(ov.CorrDays)
		}
		if ov.CueDays != nil {
			ov.CueDays = slices.Clone(ov.CueDays)
		}
		if ov.CorrRefs != nil {
			ov.CorrRefs = slices.Clone(ov.CorrRefs)
		}
		cp.Overview = &ov
	}
	if ms.Ledger != nil {
		lg := *ms.Ledger
		if lg.Leaves != nil {
			lg.Leaves = slices.Clone(lg.Leaves)
		}
		if lg.ClassCands != nil {
			lg.ClassCands = slices.Clone(lg.ClassCands)
		}
		if lg.Hydrate != nil {
			h := *lg.Hydrate
			if h.Days != nil {
				h.Days = slices.Clone(h.Days)
			}
			if h.Weeks != nil {
				h.Weeks = slices.Clone(h.Weeks)
			}
			if h.Scenes != nil {
				h.Scenes = slices.Clone(h.Scenes)
			}
			if h.Workspaces != nil {
				h.Workspaces = slices.Clone(h.Workspaces)
			}
			if h.QuoteIDs != nil {
				h.QuoteIDs = slices.Clone(h.QuoteIDs)
			}
			if h.DayPairs != nil {
				h.DayPairs = slices.Clone(h.DayPairs)
			}
			if h.DomainEvents != nil {
				h.DomainEvents = slices.Clone(h.DomainEvents)
			}
			lg.Hydrate = &h
		}
		cp.Ledger = &lg
	}
	if ms.ColdClaims != nil {
		cp.ColdClaims = cloneColdClaimMembers(ms.ColdClaims)
	}
	return &cp
}

func cloneColdClaimMembers(src []ColdClaimMember) []ColdClaimMember {
	if src == nil {
		return nil
	}
	out := make([]ColdClaimMember, len(src))
	for i, m := range src {
		out[i] = cloneColdClaimMember(m)
	}
	return out
}

func cloneColdClaimMember(m ColdClaimMember) ColdClaimMember {
	if m.Groups != nil {
		gs := make([]ClaimGroup, len(m.Groups))
		for i, g := range m.Groups {
			gs[i] = cloneGroup(g)
		}
		m.Groups = gs
	}
	if m.Members != nil {
		m.Members = cloneColdClaimMembers(m.Members)
	}
	if m.Seed != nil {
		sd := *m.Seed
		m.Seed = &sd
	}
	if m.Fallback != nil {
		fb := *m.Fallback
		if fb.Scopes != nil {
			fb.Scopes = slices.Clone(fb.Scopes)
		}
		if fb.Vt != nil {
			vt := *fb.Vt
			fb.Vt = &vt
		}
		if fb.Evidence != nil {
			fb.Evidence = slices.Clone(fb.Evidence)
		}
		m.Fallback = &fb
	}
	return m
}

// ColdClaimMembersEqual reports whether two ColdClaimMember slices are deeply equal.
func ColdClaimMembersEqual(a, b []ColdClaimMember) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !coldClaimMemberEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func coldClaimMemberEqual(a, b ColdClaimMember) bool {
	if a.RefID != b.RefID || a.ID != b.ID || a.HotRefID != b.HotRefID ||
		a.DeadCause != b.DeadCause || a.Dead != b.Dead ||
		a.PersonFact != b.PersonFact || a.Container != b.Container ||
		a.CycleRef != b.CycleRef {
		return false
	}
	if (a.Seed == nil) != (b.Seed == nil) {
		return false
	}
	if a.Seed != nil && *a.Seed != *b.Seed {
		return false
	}
	if !coldClaimFallbackEqual(a.Fallback, b.Fallback) {
		return false
	}
	if !claimGroupsEqual(a.Groups, b.Groups) {
		return false
	}
	return ColdClaimMembersEqual(a.Members, b.Members)
}

func coldClaimFallbackEqual(a, b *ColdClaimFallback) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Reach != b.Reach || a.Horizon != b.Horizon {
		return false
	}
	if !slices.Equal(a.Scopes, b.Scopes) {
		return false
	}
	if (a.Vt == nil) != (b.Vt == nil) {
		return false
	}
	if a.Vt != nil && *a.Vt != *b.Vt {
		return false
	}
	return slices.Equal(a.Evidence, b.Evidence)
}

func claimGroupsEqual(a, b []ClaimGroup) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		ga, gb := a[i], b[i]
		if ga.ID != gb.ID || ga.Sit != gb.Sit || ga.Exc != gb.Exc || ga.Tr != gb.Tr || ga.Dg != gb.Dg {
			return false
		}
		if !slices.Equal(ga.SN, gb.SN) || !slices.Equal(ga.P, gb.P) {
			return false
		}
		if !claimKeyEqual(ga.K, gb.K) {
			return false
		}
		if len(ga.U) != len(gb.U) {
			return false
		}
		for j := range ga.U {
			if ga.U[j].R != gb.U[j].R || ga.U[j].C != gb.U[j].C || !slices.Equal(ga.U[j].X, gb.U[j].X) {
				return false
			}
		}
	}
	return true
}

func claimKeyEqual(a, b ClaimKey) bool {
	if a.Ss != b.Ss || a.D != b.D || a.B != b.B || a.R != b.R || a.C != b.C {
		return false
	}
	if !slices.Equal(a.Sc, b.Sc) || !slices.Equal(a.To, b.To) {
		return false
	}
	if (a.T == nil) != (b.T == nil) {
		return false
	}
	if a.T != nil && *a.T != *b.T {
		return false
	}
	return true
}

// ColdClaimByRef looks up a direct cold claim member by parent-referenced member ID.
func (ms *MemberSummary) ColdClaimByRef(refID string) *ColdClaimMember {
	if ms == nil || len(ms.ColdClaims) == 0 {
		return nil
	}
	refID = strings.TrimSpace(refID)
	if refID == "" {
		return nil
	}
	for i := range ms.ColdClaims {
		if ms.ColdClaims[i].MemberRefID() == refID {
			return &ms.ColdClaims[i]
		}
	}
	return nil
}

// IsEmpty reports whether ms holds no projection information.
func (ms *MemberSummary) IsEmpty() bool {
	if ms == nil {
		return true
	}
	return ms.Resolved == 0 && !ms.AllTagged && len(ms.BackfillCats) == 0 && ms.BackfillSpace == "" &&
		!ms.ColdSensitiveLive && len(ms.DeadMembers) == 0 && len(ms.GrandLineageIDs) == 0 &&
		ms.LiveCounters == 0 && len(ms.DeadCounters) == 0 && len(ms.PortraitQuotes) == 0 &&
		ms.People == nil && ms.Overview == nil && ms.Ledger == nil &&
		ms.ColdClaimsVersion == 0 && len(ms.ColdClaims) == 0
}
