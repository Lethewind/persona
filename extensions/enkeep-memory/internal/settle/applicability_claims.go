package settle

import (
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// Test-only atomic call counters (nil in production for near-zero overhead).
var (
	claimCountingCounter       atomic.Pointer[atomic.Int64]
	claimsSelfCheckFullCounter atomic.Pointer[atomic.Int64]
)

// This file reads the three applicability readings from a claims store
// (entry.Claims): every group is fed to the
// merged ComputeApplicability unchanged, then the groups are combined per
// session. It is pure and not wired anywhere yet.

// ClaimsSupersession is the supersession switch: a later, direct, change-marked,
// limited group with the same condition stops the everywhere group from
// counting outside its limited line. Off until the change mark is evaluated.
const ClaimsSupersession = false

// HubSystemPersona is the Hub's id for this system (the Hub's
// SystemPersona constant). The fold maps SystemPersona to it; the wiring
// checks the Hub's current system id against it.
const HubSystemPersona = "persona"

// ClaimsCorrection is one correction event with its grade. The main-line
// correction type has no grade field yet; Reading marks a rule-booked
// (by=reading) event, false a user (by=user) event. The wiring fills it from
// the correction log's read function once that carries the grade.
type ClaimsCorrection struct {
	Event   ApplicabilityCorrection
	Reading bool
}

// ClaimsContext is what a reading needs besides the groups.
type ClaimsContext struct {
	ID string
	// PersonFact marks a fact about the user (see ApplicabilityInput). It is
	// used only when there is no entry to derive it from: a member without
	// Entry, or a direct ClaimGroupInput call. Wherever an entry is at hand
	// (ReadEntryClaims, a member with Entry) the entry's own value wins.
	PersonFact    bool
	KnownProjects []string
	// KnownProjectSet is an optional normalized lookup set bound to
	// KnownProjects via BindKnownProjectSet. Callers must NOT mutate elements
	// of KnownProjects in place after binding; assign a new slice instead.
	KnownProjectSet BoundStringSet `json:"-"`
	MainSpaceNames  []string
	// MainSpaceNameSet is an optional normalized lookup set bound to
	// MainSpaceNames via BindMainSpaceNameSet. Callers must NOT mutate elements
	// of MainSpaceNames in place after binding; assign a new slice instead.
	MainSpaceNameSet BoundStringSet `json:"-"`
	// Seed is the entry's seed record; it is given to seed-born groups only.
	Seed *entry.SeedInfo
	// TodoClosed maps a to-do id to its close day, for groups ending with a to-do.
	TodoClosed map[string]string
	// Corrections are the entry's correction events in log order.
	Corrections []ClaimsCorrection
	// MemberCache optionally caches pure (zero-correction) resident hot member
	// and resident-host cold member group readings across containers within one
	// immutable read pass. Callers must guarantee snapshot immutability for the
	// pass lifetime and must not mutate nested slices of returned readings.
	MemberCache *MemberReadCache `json:"-"`
	// MemberCacheCtxDigest identifies the pass's (KnownProjects, MainSpaceNames,
	// TodoClosed) context for MemberCache lookups.
	MemberCacheCtxDigest [32]byte `json:"-"`
	// MemberCacheResident gates hot-entry caching in MemberCache: only entries
	// for which MemberCacheResident(e) returns true (snapshot-resident hot
	// entries) may enter MemberCache. When nil, hot entries are never cached so
	// transient cold-decoded *entry.Entry pointers can never be pinned.
	MemberCacheResident func(*entry.Entry) bool `json:"-"`
	// ClaimsReadable, when non-nil, overrides c.ReadableFor(e.Evidence) so
	// lazy-evidence states validate c.Seen against the precomputed full-evidence
	// digest without reading the evidence sidecar on disk.
	ClaimsReadable func(*entry.Entry, *entry.Claims) (bool, string) `json:"-"`
	// EntryEvidence, when non-nil, resolves full evidence rows on demand strictly
	// when Claims is absent or unreadable and the legacy fallback runs (never called
	// on the regular readable-Claims path).
	EntryEvidence func(*entry.Entry) []entry.Evidence `json:"-"`
	// EntrySelfFact, when non-nil, evaluates entry.SelfFact(e) in O(1) against lazy
	// evidence metadata without reading the evidence sidecar on disk.
	EntrySelfFact func(*entry.Entry) bool `json:"-"`
	// EntryEvidenceCount, when non-nil, returns e's complete evidence row count in O(1)
	// without reading the evidence sidecar on disk (used for cache keying).
	EntryEvidenceCount func(*entry.Entry) int `json:"-"`
}

func ctxEntryPersonFact(ctx ClaimsContext, e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if e.MemoryClass == entry.ClassCoreProfile {
		return true
	}
	if ctx.EntrySelfFact != nil {
		return ctx.EntrySelfFact(e)
	}
	if ctx.EntryEvidence != nil {
		return entry.SelfFactWithEvidence(e, ctx.EntryEvidence(e))
	}
	return entry.SelfFact(e)
}

func ctxEntryEvidenceCount(ctx ClaimsContext, e *entry.Entry) int {
	if e == nil {
		return 0
	}
	if ctx.EntryEvidenceCount != nil {
		return ctx.EntryEvidenceCount(e)
	}
	return len(e.Evidence)
}

// ClaimGroupReading is one group with its computed readings.
type ClaimGroupReading struct {
	Group entry.ClaimGroup
	Input ApplicabilityInput
	App   Applicability
}

// NoGroupReason values explain why a claims reading produced no stored or
// member applicability groups before synthesis or blocking.
const (
	NoGroupNone         = ""
	NoGroupUnstated     = "no_group_unstated"      // live leaves/containers carry no structured applicability -> synthesize 1 unstated group
	NoGroupUserRejected = "no_group_user_rejected" // any member marked wrong or deleted by user -> block (HideUserRejected / NoSend)
	NoGroupExpired      = "no_group_expired"       // no user rejection, all dead members expired by valid-time -> HideExpired
)

// DeadCause values classify why a dead ClaimsMember is not live.
const (
	DeadCauseUserRejected = "user_rejected"
	DeadCauseExpired      = "expired"
)

// DeadCauseOfEntry classifies a non-live entry into a DeadCause constant, or ""
// when e is nil, live, or non-live for another reason (such as an unresolved merge).
func DeadCauseOfEntry(e *entry.Entry) string {
	if e == nil || e.Live() {
		return ""
	}
	if e.Deleted {
		return DeadCauseUserRejected
	}
	if n := len(e.Verdicts); n > 0 && strings.EqualFold(strings.TrimSpace(e.Verdicts[n-1].Mark), "wrong") {
		return DeadCauseUserRejected
	}
	if strings.TrimSpace(e.ValidTo) != "" || (e.Status == entry.Retired && strings.TrimSpace(e.MergedInto) == "") {
		return DeadCauseExpired
	}
	return ""
}

// ClaimsReading is an entry's groups, read.
type ClaimsReading struct {
	ID     string
	Groups []ClaimGroupReading
	// NoGroupReason classifies why no stored/member group was produced before
	// synthesis or blocking (NoGroupNone, NoGroupUnstated, NoGroupUserRejected,
	// or NoGroupExpired).
	NoGroupReason string
	// Fallback is set when the stored groups could not be trusted and the
	// entry was read through the legacy freeze (an entry.ClaimsUnreadable* value).
	Fallback string
	// MemberWidensDropped lists the ids of members' "applies here too" events
	// that were not passed on to the member's groups: one that reopened nothing
	// the member still excludes, or one whose lift is already folded into the
	// member's exclusions (for the exit audit's shadow comparison).
	MemberWidensDropped []string
	supersede           bool
}

// ClaimsMember is one member of a class or abstract entry.
type ClaimsMember struct {
	// ID optionally identifies this member or container node for path-scoped
	// cycle detection during member traversal.
	ID string
	// Entry and Born are the member's own entry and birth channel. With Entry
	// set the member is read like ReadEntryClaims: its store when that can be
	// trusted for its evidence, else the legacy freeze of its fields; whether
	// it is a fact about the user comes from that entry, never from the
	// parent's context. Without Entry the store is read only when its version
	// is known and no sighting was refused, with the PersonFact of the
	// top-level context given to ReadClaimsMembers (at every depth, never that
	// of the member it sits under); otherwise the member counts as a live
	// unstructured leaf and adds no stored group.
	Entry  *entry.Entry
	Born   string
	Claims *entry.Claims
	// ColdSummary carries a pre-aggregated cold leaf projection from
	// MemberSummary.ColdClaims so online container reads produce byte-identical
	// ClaimGroupReadings without touching cold segment files. Never set on
	// container nodes (which populate Members instead).
	ColdSummary *entry.ColdClaimMember
	// ColdSummaryResident reports that ColdSummary is backed by a
	// snapshot-resident hot container entry, so caching its reading in a
	// pass-scoped MemberReadCache cannot pin a cold-decoded ColdClaims slice.
	ColdSummaryResident bool
	// Dead marks a deleted, merged, wrong-marked, or expired member; it is skipped.
	Dead bool
	// DeadCause classifies why Dead is true: DeadCauseUserRejected ("user_rejected"),
	// DeadCauseExpired ("expired"), or "" when unknown/other.
	DeadCause string
	// Corrections are the member's own events in log order. Only user-grade
	// events act, only on the member's own groups, and only through the
	// exclusions still in force after the member's own log is replayed (a
	// later "applies here too" that lifts one of them lifts it; one that
	// widens nothing of the member's is not passed on). A revocation acts
	// inside its own log only.
	Corrections []ClaimsCorrection
	Members     []ClaimsMember
}

// claimsMemberMaxDepth is the maximum nesting depth read for member trees.
const claimsMemberMaxDepth = 6

func claimHasGlobal(k entry.ClaimKey) bool {
	for _, s := range k.Sc {
		if s.K == entry.ScopeGlobal {
			return true
		}
	}
	return false
}

func claimCoordRef(c entry.ClaimCoord) string {
	if c.T != "" {
		return c.T
	}
	if c.S == "" && c.RK != "" {
		return c.RK + "/"
	}
	return ""
}

// claimCoordSystem is the system key of a coordinate.
func claimCoordSystem(c entry.ClaimCoord) string {
	ref := claimCoordRef(c)
	if ref == "" && c.RK != "" {
		ref = c.RK + "/"
	}
	return SystemOfSource(c.S, ref)
}

// claimChannelHolds is the read-time birth channel test.
func claimChannelHolds(g entry.ClaimGroup) bool {
	if !claimHasGlobal(g.K) {
		return false
	}
	switch g.K.B {
	case entry.ClaimBornAboutMe, entry.ClaimBornOnboarding:
		return true
	case entry.ClaimBornSeedConfirmed:
		// A legacy seed group cannot tell an imported global from the old
		// code fill of an empty seed scope: it reads as unknown.
		if g.K.Ss == entry.ClaimDefaulted || g.K.Ss == entry.ClaimLegacy || len(g.P) == 0 {
			return false
		}
		for _, p := range g.P {
			if claimCoordSystem(p) != SystemPersona {
				return false
			}
		}
		return true
	}
	return false
}

// claimSeedOnly reports whether g comes solely from seed provenance (either by
// birth channel or because every coordinate in g has a seed/ ref kind).
func claimSeedOnly(g entry.ClaimGroup) bool {
	if g.K.B == entry.ClaimBornSeedConfirmed || g.K.B == entry.ClaimBornSeedOther {
		return true
	}
	if len(g.P) == 0 {
		return false
	}
	for _, p := range g.P {
		if !strings.HasPrefix(p.RK, "seed/") {
			return false
		}
	}
	return true
}

// claimGroupDirect reports whether g carries direct-user standing for reading
// purposes: a seed-only group never widens applicability via the direct flag.
func claimGroupDirect(g entry.ClaimGroup) bool {
	return g.K.D && !claimSeedOnly(g)
}

// ClaimGroupLegacyDefaultGlobal is the group's LegacyDefaultGlobal:
// false (the global counts) when the birth channel holds, or, without a
// channel, when the user directly stated a written global; true otherwise. A
// degraded legacy group's global never counts; its concrete scopes still bind.
func ClaimGroupLegacyDefaultGlobal(g entry.ClaimGroup) bool {
	if !claimHasGlobal(g.K) {
		return false
	}
	if g.Dg {
		return true
	}
	if claimChannelHolds(g) {
		return false
	}
	if g.K.Ss == entry.ClaimLegacy {
		return true
	}
	return !(claimGroupDirect(g) && g.K.Ss == entry.ClaimStated)
}

// claimResolve resolves the revocations of one correction log and returns
// the events still in force, in log order, without the revocations. A
// revocation cancels earlier events of the same log only; a reading-grade
// revocation cancels only reading-grade events, a user-grade
// one any event. A revocation cancelled by a later one does not act.
func claimResolve(cs []ClaimsCorrection) []ClaimsCorrection {
	if len(cs) == 0 {
		return nil
	}
	hasRevoke := false
	for i := range cs {
		if normalizeCorrectionType(cs[i].Event.Type) == ApplicabilityRevoke {
			hasRevoke = true
			break
		}
	}
	if !hasRevoke {
		return cs
	}
	byID := map[string][]int{}
	for i, c := range cs {
		if id := strings.TrimSpace(c.Event.ID); id != "" {
			byID[id] = append(byID[id], i)
		}
	}
	revoked := map[int]bool{}
	for i := len(cs) - 1; i >= 0; i-- {
		c := cs[i]
		if revoked[i] || normalizeCorrectionType(c.Event.Type) != ApplicabilityRevoke {
			continue
		}
		for _, ti := range byID[strings.TrimSpace(c.Event.Revokes)] {
			if ti < i && (!c.Reading || cs[ti].Reading) {
				revoked[ti] = true
			}
		}
	}
	out := make([]ClaimsCorrection, 0, len(cs))
	for i, c := range cs {
		if revoked[i] || normalizeCorrectionType(c.Event.Type) == ApplicabilityRevoke {
			continue
		}
		out = append(out, c)
	}
	return out
}

// claimEvents prepares a log for the readings: revocations resolved
// (claimResolve), then the events stably ordered reading-grade first, so a
// user-grade event always has the last word over a reading-grade one. The
// result holds no revocation; preparing it again changes nothing.
func claimEvents(cs []ClaimsCorrection) []ClaimsCorrection {
	if len(cs) == 0 {
		return nil
	}
	live := claimResolve(cs)
	if len(live) == 0 {
		return nil
	}
	out := make([]ClaimsCorrection, 0, len(live))
	for _, c := range live {
		if c.Reading {
			out = append(out, c)
		}
	}
	for _, c := range live {
		if !c.Reading {
			out = append(out, c)
		}
	}
	return out
}

// claimGroupCorrections picks the events a group receives: user-grade events
// all go through; a reading-grade exclusion reaches only groups the user did
// not state directly.
func claimGroupCorrections(g entry.ClaimGroup, cs []ClaimsCorrection) []ApplicabilityCorrection {
	if len(cs) == 0 {
		return nil
	}
	cs = claimEvents(cs)
	if len(cs) == 0 {
		return nil
	}
	out := make([]ApplicabilityCorrection, 0, len(cs))
	for _, c := range cs {
		if c.Reading && claimGroupDirect(g) && normalizeCorrectionType(c.Event.Type) == ApplicabilityNotHere {
			continue
		}
		out = append(out, c.Event)
	}
	return out
}

// ClaimGroupInput builds the ComputeApplicability input of one group.
func ClaimGroupInput(g entry.ClaimGroup, ctx ClaimsContext) ApplicabilityInput {
	in := ApplicabilityInput{
		ID:                  ctx.ID + "#" + g.ID,
		LegacyDefaultGlobal: ClaimGroupLegacyDefaultGlobal(g),
		PersonFact:          ctx.PersonFact,
		KnownProjects:       ctx.KnownProjects,
		KnownProjectSet:     ctx.KnownProjectSet,
		MainSpaceNames:      ctx.MainSpaceNames,
		MainSpaceNameSet:    ctx.MainSpaceNameSet,
		Reach:               g.K.R,
		Corrections:         claimGroupCorrections(g, ctx.Corrections),
		Evidence:            make([]entry.Evidence, 0, len(g.P)),
	}
	for i, s := range g.K.Sc {
		name := s.N
		if i < len(g.SN) && strings.TrimSpace(g.SN[i]) != "" {
			name = g.SN[i]
		}
		if s.K == entry.ScopeGlobal {
			name = ""
		}
		in.Scopes = append(in.Scopes, entry.Scope{Kind: s.K, Name: name})
	}
	if t := g.K.T; t != nil {
		in.Horizon = t.H
		in.TimeUnlimitedStated = t.Lt && claimGroupDirect(g)
		if t.F != "" || t.U != "" {
			in.Vt = &entry.ValidTime{F: t.F, T: t.U}
		}
		if t.Todo != "" {
			in.TodoEnd = &TodoEndRef{TodoID: t.Todo, ResolvedAt: ctx.TodoClosed[t.Todo]}
		}
	}
	// A legacy group keeps the seed record too: only for the
	// provenance and the seed's project binding; a seed never makes a reading
	// unlimited.
	if g.K.B == entry.ClaimBornSeedConfirmed || g.K.B == entry.ClaimBornSeedOther || g.K.Ss == entry.ClaimLegacy {
		in.Seed = ctx.Seed
	}
	for _, r := range g.K.To {
		in.AddressedActors = append(in.AddressedActors, ActorRole(r))
	}
	for i, p := range g.P {
		_, last := g.CoordDays(i)
		in.Evidence = append(in.Evidence, entry.Evidence{
			Source:       p.S,
			Ref:          claimCoordRef(p),
			Day:          last,
			Workspace:    p.Ws,
			Space:        p.Sp,
			SessionClass: entry.SessionClass(p.Cls),
			Authority:    entry.SpeakerAuthority(p.Au),
			Role:         p.Ro,
			Era:          p.Era,
		})
	}
	return in
}

// ReadClaims reads every group of a store.
func ReadClaims(c *entry.Claims, ctx ClaimsContext) ClaimsReading {
	return readClaims(c, ctx, ClaimsSupersession)
}

func ensureClaimsContextSets(ctx *ClaimsContext) {
	if !ctx.MainSpaceNameSet.ValidFor(ctx.MainSpaceNames) {
		ctx.MainSpaceNameSet = BindMainSpaceNameSet(ctx.MainSpaceNames)
	}
	if len(ctx.KnownProjects) > 0 && !ctx.KnownProjectSet.ValidFor(ctx.KnownProjects) {
		ctx.KnownProjectSet = BindKnownProjectSet(ctx.KnownProjects)
	}
}

func readClaims(c *entry.Claims, ctx ClaimsContext, supersede bool) ClaimsReading {
	r := ClaimsReading{ID: ctx.ID, supersede: supersede}
	if c == nil {
		return r
	}
	ensureClaimsContextSets(&ctx)
	for _, g := range c.G {
		in := ClaimGroupInput(g, ctx)
		r.Groups = append(r.Groups, ClaimGroupReading{Group: g, Input: in, App: ComputeApplicability(in)})
	}
	return r
}

// ReadEntryClaims reads an entry: its stored groups when they can be trusted
// for its evidence, otherwise the legacy freeze of its entry-level fields
// (born as for entry.LegacyClaims).
func ReadEntryClaims(e *entry.Entry, c *entry.Claims, born string, ctx ClaimsContext) ClaimsReading {
	return readEntryClaims(e, c, born, ctx, ClaimsSupersession)
}

func syntheticUnstatedGroup(ctx ClaimsContext) ClaimGroupReading {
	ensureClaimsContextSets(&ctx)
	g := entry.ClaimGroup{
		ID: entry.ClaimGroupID(entry.ClaimKey{}),
	}
	in := ClaimGroupInput(g, ctx)
	return ClaimGroupReading{
		Group: g,
		Input: in,
		App:   ComputeApplicability(in),
	}
}

func readEntryClaims(e *entry.Entry, c *entry.Claims, born string, ctx ClaimsContext, supersede bool) ClaimsReading {
	r := readEntryClaimsRaw(e, c, born, ctx, supersede)
	if len(r.Groups) > 0 {
		return r
	}
	if e != nil && !e.Live() {
		switch DeadCauseOfEntry(e) {
		case DeadCauseUserRejected:
			r.NoGroupReason = NoGroupUserRejected
		case DeadCauseExpired:
			r.NoGroupReason = NoGroupExpired
		}
		return r
	}
	if e != nil {
		if ctx.ID == "" {
			ctx.ID = e.ID
		}
		ctx.PersonFact = ctxEntryPersonFact(ctx, e)
		r.Groups = []ClaimGroupReading{syntheticUnstatedGroup(ctx)}
		r.NoGroupReason = NoGroupUnstated
	}
	return r
}

func readEntryClaimsRaw(e *entry.Entry, c *entry.Claims, born string, ctx ClaimsContext, supersede bool) ClaimsReading {
	var ev []entry.Evidence
	personFact := ctx.PersonFact
	if e != nil {
		ev = e.Evidence
		personFact = ctxEntryPersonFact(ctx, e)
		ctx.PersonFact = personFact
	}
	useCache := ctx.MemberCache != nil &&
		ctx.MemberCacheResident != nil &&
		len(ctx.Corrections) == 0 &&
		e != nil &&
		ctx.MemberCacheCtxDigest != ([32]byte{}) &&
		ctx.MemberCacheResident(e)
	var cacheKey hotMemberCacheKey
	if useCache {
		cacheKey = hotMemberCacheKey{
			entryPtr:   e,
			claimsPtr:  c,
			seedPtr:    ctx.Seed,
			born:       born,
			status:     e.Status,
			mergedInto: e.MergedInto,
			deleted:    e.Deleted,
			validFrom:  e.ValidFrom,
			validTo:    e.ValidTo,
			scopesLen:  len(e.Scopes),
			evLen:      ctxEntryEvidenceCount(ctx, e),
			personFact: personFact,
			supersede:  supersede,
			ctxDigest:  ctx.MemberCacheCtxDigest,
		}
		if c != nil {
			cacheKey.claimsVer = c.V
			cacheKey.claimsSeen = c.Seen
			cacheKey.claimsLen = len(c.G)
		}
		if groups, fallback, hit := ctx.MemberCache.getHot(cacheKey, ctx.ID); hit {
			return ClaimsReading{
				ID:        ctx.ID,
				Groups:    groups,
				Fallback:  fallback,
				supersede: supersede,
			}
		}
	}
	var r ClaimsReading
	var ok bool
	var why string
	if ctx.ClaimsReadable != nil {
		ok, why = ctx.ClaimsReadable(e, c)
	} else {
		ok, why = c.ReadableFor(ev)
	}
	if ok {
		r = readClaims(c, ctx, supersede)
	} else {
		evEntry := e
		if e != nil && ctx.EntryEvidence != nil {
			if full := ctx.EntryEvidence(e); len(full) != len(e.Evidence) {
				cp := *e
				cp.Evidence = full
				evEntry = &cp
			}
		}
		lc, err := entry.LegacyClaims(evEntry, born)
		if err != nil {
			// The entry's own fields hold a value the key cannot (a date outside
			// the domain): read those fields as before, with the global unknown.
			ensureClaimsContextSets(&ctx)
			in := ApplicabilityFromEntry(evEntry, true, allEvents(ctx.Corrections), ctx.KnownProjects)
			in.ID = ctx.ID
			in.KnownProjectSet = ctx.KnownProjectSet
			in.MainSpaceNames = ctx.MainSpaceNames
			in.MainSpaceNameSet = ctx.MainSpaceNameSet
			r = ClaimsReading{ID: ctx.ID, supersede: supersede, Fallback: ClaimsFallbackEntryFields}
			r.Groups = []ClaimGroupReading{{Input: in, App: ComputeApplicability(in)}}
		} else {
			r = readClaims(lc, ctx, supersede)
			r.Fallback = why
		}
	}
	if useCache {
		ctx.MemberCache.putHot(cacheKey, r.Groups, r.Fallback, ctx.ID)
	}
	return r
}

// ClaimsFallbackEntryFields is the Fallback of an entry whose legacy freeze was
// refused (a key value out of the domain): it is read from its own fields.
const ClaimsFallbackEntryFields = "legacy_freeze_refused"

type memberCollectStats struct {
	anyUserRejected bool
	anyExpired      bool
	anyDeadOther    bool
	anyLiveUnstated bool
}

// ReadClaimsMembers reads a class or abstract entry from its live members:
// the entry-level fields are not used; the entry's own corrections act on
// every member group; a member's own user-grade exclusions act on that
// member's groups only. Members are expanded up to claimsMemberMaxDepth levels
// with path-scoped cycle detection.
//
// When no live structured group is produced, mixed non-live reasons resolve in
// strict deterministic precedence:
//  1. any live structured group -> NoGroupNone;
//  2. any dead member marked wrong or deleted by user -> empty + NoGroupUserRejected;
//  3. all dead members expired by valid-time -> empty + NoGroupExpired;
//  4. any live leaf or container without structured claims -> synthesize 1
//     TriUnstated group + NoGroupUnstated (never reading container Scopes).
type memberMemoKey struct {
	id         string
	entryPtr   *entry.Entry
	claimsPtr  *entry.Claims
	coldPtr    *entry.ColdClaimMember
	born       string
	membersLen int
	membersPtr *ClaimsMember
	depth      int
	ownCorr    string
}

type memberMemoEntry struct {
	descendants map[string]bool
}

func writeKeyStr(b *strings.Builder, s string) {
	b.WriteString(strconv.Itoa(len(s)))
	b.WriteByte(':')
	b.WriteString(s)
	b.WriteByte(';')
}

func writeKeyBool(b *strings.Builder, v bool) {
	if v {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	b.WriteByte(';')
}

func writeKeyInt(b *strings.Builder, v int) {
	b.WriteString(strconv.Itoa(v))
	b.WriteByte(';')
}

func writeKeyPlace(b *strings.Builder, p Place) {
	writeKeyStr(b, p.System)
	writeKeyStr(b, p.Space)
	writeKeyStr(b, p.Project)
	writeKeyStr(b, p.Task)
}

func writeKeyPlaces(b *strings.Builder, ps []Place) {
	writeKeyInt(b, len(ps))
	for _, p := range ps {
		writeKeyPlace(b, p)
	}
}

func writeKeyStrings(b *strings.Builder, ss []string) {
	writeKeyInt(b, len(ss))
	for _, s := range ss {
		writeKeyStr(b, s)
	}
}

func writeKeyRoles(b *strings.Builder, rs []ActorRole) {
	writeKeyInt(b, len(rs))
	for _, r := range rs {
		writeKeyStr(b, string(r))
	}
}

// ClaimsCorrectionsDigest returns a canonical, collision-free digest string
// covering every field of cs (grade and event fields including Dimension,
// DirectUser, and explicit Place presence).
func ClaimsCorrectionsDigest(cs []ClaimsCorrection) string {
	if len(cs) == 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(len(cs) * 64)
	writeKeyInt(&b, len(cs))
	for _, c := range cs {
		writeKeyBool(&b, c.Reading)
		writeKeyStr(&b, c.Event.ID)
		writeKeyStr(&b, c.Event.At)
		writeKeyStr(&b, string(c.Event.Type))
		writeKeyStr(&b, string(c.Event.Dimension))
		writeKeyStr(&b, c.Event.Revokes)
		writeKeyBool(&b, c.Event.All)
		writeKeyBool(&b, c.Event.DirectUser)
		writeKeyBool(&b, c.Event.Place != nil)
		if c.Event.Place != nil {
			writeKeyPlace(&b, *c.Event.Place)
		}
		writeKeyStr(&b, string(c.Event.Actor))
	}
	return b.String()
}

func claimsCorrectionsDigest(cs []ClaimsCorrection) string {
	return ClaimsCorrectionsDigest(cs)
}

func writeClaimGroupReadingKey(b *strings.Builder, g ClaimGroupReading) {
	// Group (entry.ClaimGroup).
	writeKeyStr(b, g.Group.ID)
	writeKeyInt(b, len(g.Group.K.Sc))
	for _, sc := range g.Group.K.Sc {
		writeKeyStr(b, sc.K)
		writeKeyStr(b, sc.N)
	}
	writeKeyStr(b, g.Group.K.Ss)
	writeKeyBool(b, g.Group.K.D)
	writeKeyStr(b, g.Group.K.B)
	writeKeyStr(b, g.Group.K.R)
	writeKeyStrings(b, g.Group.K.To)
	writeKeyBool(b, g.Group.K.T != nil)
	if g.Group.K.T != nil {
		writeKeyStr(b, g.Group.K.T.F)
		writeKeyStr(b, g.Group.K.T.U)
		writeKeyStr(b, g.Group.K.T.Todo)
		writeKeyBool(b, g.Group.K.T.Lt)
		writeKeyStr(b, g.Group.K.T.H)
	}
	writeKeyStr(b, g.Group.K.C)
	writeKeyStrings(b, g.Group.SN)
	writeKeyStr(b, g.Group.Sit)
	writeKeyStr(b, g.Group.Exc)
	writeKeyInt(b, len(g.Group.P))
	for _, p := range g.Group.P {
		writeKeyStr(b, p.S)
		writeKeyStr(b, p.RK)
		writeKeyStr(b, p.T)
		writeKeyStr(b, p.Sp)
		writeKeyStr(b, p.Ws)
		writeKeyStr(b, p.Cls)
		writeKeyStr(b, p.Au)
		writeKeyStr(b, p.Ro)
		writeKeyStr(b, p.Era)
	}
	writeKeyInt(b, len(g.Group.U))
	for _, u := range g.Group.U {
		writeKeyStr(b, u.R)
		writeKeyInt(b, len(u.X))
		for _, x := range u.X {
			writeKeyInt(b, x.I)
			writeKeyStr(b, x.D)
		}
		writeKeyStr(b, u.C)
	}
	writeKeyInt(b, g.Group.Tr)
	writeKeyBool(b, g.Group.Dg)

	// App (Applicability).
	writeKeyStr(b, g.App.ID)
	writeKeyStr(b, string(g.App.Place.Value))
	writeKeyPlaces(b, g.App.Place.LimitedTo)
	writeKeyPlaces(b, g.App.Place.UsedAt)
	writeKeyStrings(b, g.App.Place.MainRootSystems)
	writeKeyPlaces(b, g.App.Place.NotApplicableAt)
	writeKeyPlaces(b, g.App.Place.WidenedTo)
	writeKeyBool(b, g.App.Place.ExcludeAll)
	writeKeyBool(b, g.App.Place.SystemUnknown)
	writeKeyStrings(b, g.App.Place.Basis)

	writeKeyStr(b, string(g.App.Actor.Value))
	writeKeyRoles(b, g.App.Actor.LimitedTo)
	writeKeyRoles(b, g.App.Actor.SeenAt)
	writeKeyRoles(b, g.App.Actor.Excluded)
	writeKeyRoles(b, g.App.Actor.WidenedTo)
	writeKeyBool(b, g.App.Actor.ExcludeAll)
	writeKeyStrings(b, g.App.Actor.Basis)

	writeKeyStr(b, string(g.App.Time.Value))
	writeKeyBool(b, g.App.Time.Vt != nil)
	if g.App.Time.Vt != nil {
		writeKeyStr(b, g.App.Time.Vt.F)
		writeKeyStr(b, g.App.Time.Vt.T)
		writeKeyStr(b, g.App.Time.Vt.P)
		writeKeyStr(b, g.App.Time.Vt.B)
	}
	writeKeyBool(b, g.App.Time.TodoEnd != nil)
	if g.App.Time.TodoEnd != nil {
		writeKeyStr(b, g.App.Time.TodoEnd.TodoID)
		writeKeyStr(b, g.App.Time.TodoEnd.ResolvedAt)
	}
	writeKeyStr(b, g.App.Time.RoughHorizon)
	writeKeyStr(b, g.App.Time.SeedExpiring)
	writeKeyStrings(b, g.App.Time.Basis)

	writeKeyInt(b, len(g.App.Citations))
	for _, c := range g.App.Citations {
		writeKeyStr(b, c.System)
		writeKeyPlace(b, c.Place)
		writeKeyStr(b, c.Day)
		writeKeyStr(b, c.Source)
		writeKeyStr(b, c.Ref)
		writeKeyInt(b, c.N)
	}

	// Input fields consumed by claims reading and folding.
	writeKeyBool(b, g.Input.PersonFact)
	writeKeyStrings(b, g.Input.MainSpaceNames)
}

// ClaimsReadingFoldDigest returns a canonical, collision-free digest string
// covering every field of r that can influence FoldForWire output.
func ClaimsReadingFoldDigest(r ClaimsReading) string {
	var b strings.Builder
	b.Grow(64 + len(r.Groups)*128)
	writeKeyStr(&b, r.ID)
	writeKeyStr(&b, r.NoGroupReason)
	writeKeyStr(&b, r.Fallback)
	writeKeyBool(&b, r.supersede)
	writeKeyInt(&b, len(r.Groups))
	for _, g := range r.Groups {
		writeClaimGroupReadingKey(&b, g)
	}
	return b.String()
}

func dedupClaimGroupReadings(groups []ClaimGroupReading) []ClaimGroupReading {
	return dedupClaimGroupReadingsWithHash(groups, hashClaimGroupReading)
}

var leafMemoEntry = &memberMemoEntry{}

func visitedPathContains(path []string, id string) bool {
	for _, v := range path {
		if v == id {
			return true
		}
	}
	return false
}

func ReadClaimsMembers(members []ClaimsMember, ctx ClaimsContext) ClaimsReading {
	ensureClaimsContextSets(&ctx)
	r := ClaimsReading{ID: ctx.ID, supersede: ClaimsSupersession}
	var stats memberCollectStats
	var visitedBuf [claimsMemberMaxDepth + 2]string
	entryOwn := claimResolve(ctx.Corrections)
	var memo map[memberMemoKey]*memberMemoEntry
	var seenDropped map[string]bool
	collectMembers(&r, members, ctx, entryOwn, nil, 1, visitedBuf[:0], &stats, &memo, &seenDropped)
	if len(r.Groups) > 1 {
		r.Groups = dedupClaimGroupReadings(r.Groups)
	}
	if len(r.Groups) > 0 {
		r.NoGroupReason = NoGroupNone
		return r
	}
	if stats.anyUserRejected {
		r.NoGroupReason = NoGroupUserRejected
		return r
	}
	if stats.anyExpired && !stats.anyDeadOther {
		r.NoGroupReason = NoGroupExpired
		return r
	}
	if stats.anyLiveUnstated {
		r.Groups = []ClaimGroupReading{syntheticUnstatedGroup(ctx)}
		r.NoGroupReason = NoGroupUnstated
	}
	return r
}

func collectMembers(
	r *ClaimsReading,
	members []ClaimsMember,
	ctx ClaimsContext,
	entryOwn []ClaimsCorrection,
	inherited []ClaimsCorrection,
	depth int,
	visited []string,
	stats *memberCollectStats,
	memoPtr *map[memberMemoKey]*memberMemoEntry,
	seenDroppedPtr *map[string]bool,
) (bool, map[string]bool) {
	if depth > claimsMemberMaxDepth {
		return false, nil
	}
	anyCycle := false
	needDesc := depth > 1
	var allDesc map[string]bool
	addDesc := func(id string) {
		if !needDesc || id == "" {
			return
		}
		if allDesc == nil {
			allDesc = map[string]bool{}
		}
		allDesc[id] = true
	}
	mergeDesc := func(src map[string]bool) {
		if !needDesc || len(src) == 0 {
			return
		}
		if allDesc == nil {
			allDesc = make(map[string]bool, len(src))
		}
		for k := range src {
			allDesc[k] = true
		}
	}
	for _, m := range members {
		if m.Dead || (m.Entry != nil && !m.Entry.Live()) {
			cause := strings.TrimSpace(m.DeadCause)
			if cause == "" && m.Entry != nil && !m.Entry.Live() {
				cause = DeadCauseOfEntry(m.Entry)
			}
			switch cause {
			case DeadCauseUserRejected:
				stats.anyUserRejected = true
			case DeadCauseExpired:
				stats.anyExpired = true
			default:
				stats.anyDeadOther = true
			}
			continue
		}
		mid := strings.TrimSpace(m.ID)
		if mid == "" && m.Entry != nil {
			mid = strings.TrimSpace(m.Entry.ID)
		}
		if mid != "" && visitedPathContains(visited, mid) {
			anyCycle = true
			continue
		}
		// The member's events and those it inherits from its parent member
		// are resolved in their own logs, then merged by time with the
		// entry's own (the entry's own go after on a tie).
		kept, dropped := memberExclusions(m.Corrections)
		own := mergeCorrectionsByAt(kept, inherited)
		if len(dropped) > 0 {
			seenDropped := *seenDroppedPtr
			if seenDropped == nil {
				seenDropped = make(map[string]bool, len(dropped))
				*seenDroppedPtr = seenDropped
			}
			for _, d := range dropped {
				if !seenDropped[d] {
					seenDropped[d] = true
					r.MemberWidensDropped = append(r.MemberWidensDropped, d)
				}
			}
		}

		var mkey memberMemoKey
		canMemo := mid != ""
		hasSub := len(m.Members) > 0
		if canMemo {
			memoDepth := 0
			var mPtr *ClaimsMember
			if hasSub {
				memoDepth = depth
				mPtr = &m.Members[0]
			}
			mkey = memberMemoKey{
				id:         mid,
				entryPtr:   m.Entry,
				claimsPtr:  m.Claims,
				coldPtr:    m.ColdSummary,
				born:       m.Born,
				membersLen: len(m.Members),
				membersPtr: mPtr,
				depth:      memoDepth,
				ownCorr:    claimsCorrectionsDigest(own),
			}
			if memo := *memoPtr; memo != nil {
				if cached, ok := memo[mkey]; ok {
					conflict := false
					if len(cached.descendants) > 0 {
						for _, vid := range visited {
							if cached.descendants[vid] {
								conflict = true
								break
							}
						}
					}
					if !conflict {
						if len(cached.descendants) > 0 {
							mergeDesc(cached.descendants)
						} else {
							addDesc(mid)
						}
						continue
					}
				}
			}
		}

		nextVisited := visited
		if mid != "" {
			nextVisited = append(visited, mid)
		}
		mctx := ctx
		mctx.Corrections = mergeCorrectionsByAt(own, entryOwn)
		if m.Entry != nil {
			// A member read from its own entry never inherits the parent's
			// seed or whether the parent is a fact about the user.
			mctx.Seed = m.Entry.Seed
			mctx.PersonFact = ctxEntryPersonFact(mctx, m.Entry)
		} else if m.ColdSummary != nil {
			mctx.Seed = m.ColdSummary.Seed
			mctx.PersonFact = m.ColdSummary.PersonFact
		}
		baseCtx := mctx
		baseCtx.Corrections = entryOwn
		groups := readMember(m, mctx, r.supersede)
		if len(own) == 0 {
			r.Groups = append(r.Groups, groups...)
		} else {
			for _, g := range groups {
				r.Groups = append(r.Groups, memberWidenWithinRange(g, baseCtx, own))
			}
		}
		if len(groups) == 0 {
			stats.anyLiveUnstated = true
		}
		// Nested members get the top-level context: one without Entry reads
		// with the top-level PersonFact, not this member's.
		var subCycle bool
		var subDesc map[string]bool
		if hasSub {
			subCycle, subDesc = collectMembers(r, m.Members, ctx, entryOwn, own, depth+1, nextVisited, stats, memoPtr, seenDroppedPtr)
		}
		if subCycle {
			anyCycle = true
		}
		var nodeDesc map[string]bool
		if canMemo && !subCycle {
			memo := *memoPtr
			if memo == nil {
				memo = make(map[memberMemoKey]*memberMemoEntry, max(len(members), 8))
				*memoPtr = memo
			}
			if !hasSub || len(subDesc) == 0 {
				memo[mkey] = leafMemoEntry
			} else {
				nodeDesc = make(map[string]bool, len(subDesc)+1)
				nodeDesc[mid] = true
				for k := range subDesc {
					nodeDesc[k] = true
				}
				memo[mkey] = &memberMemoEntry{descendants: nodeDesc}
			}
		}
		if nodeDesc != nil {
			mergeDesc(nodeDesc)
		} else {
			addDesc(mid)
			mergeDesc(subDesc)
		}
	}
	return anyCycle, allDesc
}

// readMember reads one member's groups (see ClaimsMember.Entry and ColdSummary).
func readMember(m ClaimsMember, ctx ClaimsContext, supersede bool) []ClaimGroupReading {
	if m.Entry != nil {
		return readEntryClaimsRaw(m.Entry, m.Claims, m.Born, ctx, supersede).Groups
	}
	if m.ColdSummary != nil {
		return readColdClaimMember(m.ColdSummary, ctx, supersede, m.ColdSummaryResident)
	}
	if m.Claims == nil || m.Claims.Rejected() || m.Claims.V < 1 || m.Claims.V > entry.ClaimsVersion || !m.Claims.GroupsWellFormed() {
		return nil
	}
	return readClaims(m.Claims, ctx, supersede).Groups
}

func readColdClaimMember(cm *entry.ColdClaimMember, ctx ClaimsContext, supersede bool, resident bool) []ClaimGroupReading {
	if cm == nil {
		return nil
	}
	useCache := resident && ctx.MemberCache != nil && len(ctx.Corrections) == 0 && ctx.MemberCacheCtxDigest != ([32]byte{})
	var cacheKey coldMemberCacheKey
	if useCache {
		cacheKey = coldMemberCacheKey{
			coldPtr:   cm,
			groupsLen: len(cm.Groups),
			supersede: supersede,
			ctxDigest: ctx.MemberCacheCtxDigest,
		}
		if groups, hit := ctx.MemberCache.getCold(cacheKey, ctx.ID); hit {
			return groups
		}
	}
	ctx.PersonFact = cm.PersonFact
	ctx.Seed = cm.Seed
	var out []ClaimGroupReading
	if cm.Fallback != nil {
		ensureClaimsContextSets(&ctx)
		in := ApplicabilityInput{
			ID:                  ctx.ID,
			Scopes:              cm.Fallback.Scopes,
			PersonFact:          cm.PersonFact,
			Evidence:            cm.Fallback.Evidence,
			Seed:                cm.Seed,
			Vt:                  cm.Fallback.Vt,
			Reach:               cm.Fallback.Reach,
			Horizon:             cm.Fallback.Horizon,
			LegacyDefaultGlobal: true,
			KnownProjects:       ctx.KnownProjects,
			KnownProjectSet:     ctx.KnownProjectSet,
			MainSpaceNames:      ctx.MainSpaceNames,
			MainSpaceNameSet:    ctx.MainSpaceNameSet,
			Corrections:         allEvents(ctx.Corrections),
		}
		out = []ClaimGroupReading{{Input: in, App: ComputeApplicability(in)}}
	} else if len(cm.Groups) > 0 {
		ensureClaimsContextSets(&ctx)
		out = make([]ClaimGroupReading, 0, len(cm.Groups))
		for _, g := range cm.Groups {
			in := ClaimGroupInput(g, ctx)
			out = append(out, ClaimGroupReading{Group: g, Input: in, App: ComputeApplicability(in)})
		}
	}
	if useCache {
		ctx.MemberCache.putCold(cacheKey, out, ctx.ID)
	}
	return out
}

// memberWidenWithinRange keeps a member's "applies here too" from adding
// places or roles to its group: it may only lift the member's own exclusions.
// The group's range is read again with the entry's own events only (base);
// a limit node or role that came from a member widening survives only inside
// that range (narrowed to the base nodes below it), and a group left with no
// node counts nowhere.
func memberWidenWithinRange(g ClaimGroupReading, base ClaimsContext, member []ClaimsCorrection) ClaimGroupReading {
	if len(member) == 0 {
		return g
	}
	var places map[string]bool
	var roles map[ActorRole]bool
	for _, c := range member {
		e := c.Event
		if normalizeCorrectionType(e.Type) != ApplicabilityHereToo || e.All {
			continue
		}
		if e.Place != nil {
			if places == nil {
				places = map[string]bool{}
			}
			places[placeKey(cleanPlace(*e.Place))] = true
		}
		if r := normalizeActorRole(e.Actor); r != "" {
			if roles == nil {
				roles = map[ActorRole]bool{}
			}
			roles[r] = true
		}
	}
	if len(places) == 0 && len(roles) == 0 {
		return g
	}
	in := g.Input
	in.Corrections = claimGroupCorrections(g.Group, base.Corrections)
	b := ComputeApplicability(in)
	if len(places) > 0 {
		g.App.Place = placeWithinRange(g.App.Place, b.Place, places)
	}
	if len(roles) > 0 {
		g.App.Actor = actorWithinRange(g.App.Actor, b.Actor, roles)
	}
	return g
}

func placeWithinRange(full, base PlaceApplicability, member map[string]bool) PlaceApplicability {
	if base.ExcludeAll && len(base.WidenedTo) == 0 {
		return base
	}
	if full.Value != TriLimited {
		return full
	}
	baseLimited := base.Value == TriLimited
	inBase := map[string]bool{}
	for _, b := range base.LimitedTo {
		inBase[placeKey(cleanPlace(b))] = true
	}
	var out []Place
	for _, n := range full.LimitedTo {
		k := placeKey(cleanPlace(n))
		if !member[k] || inBase[k] || !baseLimited {
			out = append(out, n)
			continue
		}
		nn := explicitPlaceNode(n)
		for _, b := range base.LimitedTo {
			bn := explicitPlaceNode(b)
			switch {
			case placeCovers(bn, nn):
				out = append(out, n)
			case placeCovers(nn, bn):
				out = append(out, b)
			}
		}
	}
	out = dedupPlaces(out)
	if len(out) == 0 {
		full.Value = TriUnstated
		full.LimitedTo = []Place{}
		full.WidenedTo = nil
		full.ExcludeAll = true
		return full
	}
	full.LimitedTo = out
	return full
}

func actorWithinRange(full, base ActorApplicability, member map[ActorRole]bool) ActorApplicability {
	if base.ExcludeAll && len(base.WidenedTo) == 0 {
		return base
	}
	if full.Value != TriLimited || base.Value != TriLimited {
		return full
	}
	inBase := map[ActorRole]bool{}
	for _, r := range base.LimitedTo {
		inBase[r] = true
	}
	out := []ActorRole{}
	for _, r := range full.LimitedTo {
		if !member[r] || inBase[r] {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		full.Value = TriUnstated
		full.LimitedTo = []ActorRole{}
		full.WidenedTo = nil
		full.ExcludeAll = true
		return full
	}
	full.LimitedTo = out
	return full
}

// mergeCorrectionsByAt merges a member's events with the entry's own events,
// each list in log order, by their At time. An event without a time takes the
// time of the nearest later timed event of its own list; when the order still
// cannot be told (no time on either side, or the same time) the entry's own
// event goes after the member's.
func mergeCorrectionsByAt(member, own []ClaimsCorrection) []ClaimsCorrection {
	if len(member) == 0 {
		return own
	}
	if len(own) == 0 {
		return member
	}
	mk, ok := correctionMergeKeys(member), correctionMergeKeys(own)
	out := make([]ClaimsCorrection, 0, len(member)+len(own))
	i, j := 0, 0
	for i < len(member) && j < len(own) {
		ma, oa := mk[i], ok[j]
		if ma != "" && oa != "" && oa < ma {
			out = append(out, own[j])
			j++
			continue
		}
		out = append(out, member[i])
		i++
	}
	out = append(out, member[i:]...)
	return append(out, own[j:]...)
}

// correctionMergeKeys is each event's merge time: its own At, else the At of
// the nearest later event in the list that has one ("" when none does).
func correctionMergeKeys(cs []ClaimsCorrection) []string {
	keys := make([]string, len(cs))
	next := ""
	for i := len(cs) - 1; i >= 0; i-- {
		if at := strings.TrimSpace(cs[i].Event.At); at != "" {
			next = at
		}
		keys[i] = next
	}
	return keys
}

// memberExclusions replays a member's own user-grade log and keeps, in log
// order, the events that make up its exclusions still in force: the last
// exclusion of each target that no later event lifted, and an "applies here
// too" only where it reopens a node below one of those exclusions. A
// revocation acts inside the member's log only (it is resolved here), and an
// "applies here too" that widens nothing excluded is the member's own and is
// not passed on.
func memberExclusions(cs []ClaimsCorrection) ([]ClaimsCorrection, []string) {
	if len(cs) == 0 {
		return nil, nil
	}
	var user []ClaimsCorrection
	for _, c := range cs {
		if !c.Reading {
			user = append(user, c)
		}
	}
	if len(user) == 0 {
		return nil, nil
	}
	live := claimResolve(user)
	if len(live) == 0 {
		return nil, nil
	}
	events := make([]ApplicabilityCorrection, 0, len(live))
	for _, c := range live {
		events = append(events, c.Event)
	}
	st := replayApplicabilityCorrections(events)
	underExclusion := func(p Place) bool {
		if st.placeExcludeAll {
			return true
		}
		pn := explicitPlaceNode(p)
		for _, x := range st.placeExcluded {
			if placeCompare(explicitPlaceNode(x), pn) == placeRelAncestor {
				return true
			}
		}
		return false
	}
	keep := make([]bool, len(live))
	lastExcl := map[string]int{}
	for i, c := range live {
		e := c.Event
		dim, ok := correctionDimension(e)
		if !ok {
			continue
		}
		typ := normalizeCorrectionType(e.Type)
		switch {
		case dim == CorrectionDimensionActor && typ == ApplicabilityNotHere:
			r := normalizeActorRole(e.Actor)
			if (e.All && st.actorExcludeAll) || (!e.All && r != "" && st.actorExcluded[r]) {
				lastExcl["actor\x1f"+string(r)+boolKey(e.All)] = i
			}
		case dim == CorrectionDimensionActor && typ == ApplicabilityHereToo:
			r := normalizeActorRole(e.Actor)
			keep[i] = !e.All && r != "" && st.actorExcludeAll && st.actorWidened[r]
		case typ == ApplicabilityNotHere && e.All:
			if st.placeExcludeAll {
				lastExcl["place\x1fall"] = i
			}
		case typ == ApplicabilityNotHere && e.Place != nil:
			k := placeKey(cleanPlace(*e.Place))
			if _, in := st.placeExcluded[k]; in {
				lastExcl["place\x1f"+k] = i
			}
		case typ == ApplicabilityHereToo && !e.All && e.Place != nil:
			p := cleanPlace(*e.Place)
			if rec, in := st.placeWidened[placeKey(p)]; in && rec.id == strings.TrimSpace(e.ID) && underExclusion(p) {
				keep[i] = true
			}
		}
	}
	for _, i := range lastExcl {
		keep[i] = true
	}
	var out []ClaimsCorrection
	var dropped []string
	for i, c := range live {
		switch {
		case keep[i]:
			out = append(out, c)
		case normalizeCorrectionType(c.Event.Type) == ApplicabilityHereToo:
			dropped = append(dropped, strings.TrimSpace(c.Event.ID))
		}
	}
	return out, dropped
}

func boolKey(b bool) string {
	if b {
		return "\x1fall"
	}
	return ""
}

// claimGroupCoversSession reports whether a group has a coordinate or a limit
// node on the session's place line.
func claimGroupCoversSession(a Applicability, sess placeNode) bool {
	// A said place is read as the citation rule reads it: a bare origin is the
	// system root only when it is a main origin, never a bare seed origin.
	mainRoots := mainRootSystemSet(a.Place.MainRootSystems)
	for _, u := range a.Place.UsedAt {
		if placeSameLine(usedPlaceNode(u, mainRoots), sess) {
			return true
		}
	}
	for _, l := range a.Place.LimitedTo {
		if placeSameLine(explicitPlaceNode(l), sess) {
			return true
		}
	}
	return false
}

// claimOnLimitedLine reports whether the session is on (or cannot be told
// apart from) the limited line of a group.
func claimOnLimitedLine(a Applicability, sess placeNode) bool {
	for _, l := range a.Place.LimitedTo {
		ln := explicitPlaceNode(l)
		if placeSameLine(ln, sess) || placeIndeterminate(ln, sess) {
			return true
		}
	}
	return false
}

// claimLastDirectDay is the last day the user directly said a group.
func claimLastDirectDay(g entry.ClaimGroup) string {
	if !claimGroupDirect(g) {
		return ""
	}
	return g.LastDay()
}

// claimSuperseded reports, for each group, whether supersession stops it from counting
// at this session. Returns nil when no group is superseded (O(1) zero-allocation
// fast path when supersession is disabled or no direct TriLimited candidate exists).
func claimSuperseded(r ClaimsReading, sess placeNode, now string) []bool {
	if !r.supersede || len(r.Groups) < 2 {
		return nil
	}
	var byCond map[string][]int
	for j, gl := range r.Groups {
		if gl.App.Place.Value == TriLimited && claimGroupDirect(gl.Group) && gl.Group.ChangeDay() != "" {
			if byCond == nil {
				byCond = make(map[string][]int)
			}
			byCond[gl.Group.K.C] = append(byCond[gl.Group.K.C], j)
		}
	}
	if byCond == nil {
		return nil
	}
	var out []bool
	for i, ge := range r.Groups {
		if ge.App.Place.Value != TriUnlimited {
			continue
		}
		cands := byCond[ge.Group.K.C]
		if len(cands) == 0 {
			continue
		}
		last := claimLastDirectDay(ge.Group)
		for _, j := range cands {
			if i == j {
				continue
			}
			gl := r.Groups[j]
			if gl.Group.ChangeDay() <= last {
				continue
			}
			if active, _ := timeDimensionActive(gl.App.Time, now); !active {
				continue // the limited group expired: the everywhere group is back
			}
			if !claimOnLimitedLine(gl.App, sess) {
				if out == nil {
					out = make([]bool, len(r.Groups))
				}
				out[i] = true
				break
			}
		}
	}
	return out
}

// claimCounting reports, per group, whether it counts at this session before
// the time reading: its place and actor readings let it through here and supersession
// does not stop it. It also returns each group's result without time.
func claimCounting(r ClaimsReading, f SessionFacts) ([]bool, []MatchResult) {
	if c := claimCountingCounter.Load(); c != nil {
		c.Add(1)
	}
	superseded := claimSuperseded(r, sessionPlaceNode(f), f.Now)
	counts := make([]bool, len(r.Groups))
	res := make([]MatchResult, len(r.Groups))
	for i, g := range r.Groups {
		noTime := g.App
		noTime.Time = TimeApplicability{Value: TriUnstated}
		res[i] = matchApplicability(noTime, f, false)
		if res[i].Shown {
			mset, ok := g.Input.MainSpaceNameSet.Lookup(g.Input.MainSpaceNames)
			if !ok || len(mset) == 0 {
				mset = mainNameSet(g.Input.MainSpaceNames)
			}
			if claimMainNamedExcluded(g.App.Place, f, mset) {
				res[i] = hiddenResult(res[i], HidePlaceCorrected, "corrected as not applicable at the main space")
			}
		}
		counts[i] = res[i].Shown && (superseded == nil || !superseded[i])
	}
	return counts, res
}

// claimTimeChoose picks, for one session, the group whose time stance
// governs and the latest later direct group without a time stance (the
// one that restarts the rule), as indexes or -1. Only groups that count at
// the session (claimCounting) take part: a group that a role,
// an exclusion or supersession keeps out here never ends another group's window.
func claimTimeChoose(r ClaimsReading, sess placeNode, counts []bool) (int, int) {
	var counting, cands []int
	for i, g := range r.Groups {
		if !counts[i] {
			continue
		}
		counting = append(counting, i)
		if claimGroupCoversSession(g.App, sess) {
			cands = append(cands, i)
		}
	}
	if len(cands) == 0 {
		cands = counting
	}
	var direct []int
	for _, i := range cands {
		if claimGroupDirect(r.Groups[i].Group) {
			direct = append(direct, i)
		}
	}
	if len(direct) > 0 {
		cands = direct
	}
	later := func(a, b int) bool { // a said later than b
		ga, gb := &r.Groups[a].Group, &r.Groups[b].Group
		if la, lb := ga.LastDay(), gb.LastDay(); la != lb {
			return la > lb
		}
		if fa, fb := ga.FirstDay(), gb.FirstDay(); fa != fb {
			return fa > fb
		}
		return ga.ID > gb.ID
	}
	w := -1
	for _, i := range cands {
		if r.Groups[i].App.Time.Value == TriUnstated {
			continue
		}
		if w < 0 || later(i, w) {
			w = i
		}
	}
	if w < 0 {
		return -1, -1
	}
	wLast := r.Groups[w].Group.LastDay()
	n := -1
	for _, i := range cands {
		g := r.Groups[i]
		if !claimGroupDirect(g.Group) || g.App.Time.Value != TriUnstated || g.Group.LastDay() <= wLast {
			continue
		}
		if n < 0 || later(i, n) {
			n = i
		}
	}
	return w, n
}

// claimTimeActive is the per-group time reading at one session: the governing
// window, unless a later direct sighting without a time stance restarted the
// rule on or before now.
func claimTimeActive(r ClaimsReading, sess placeNode, now string, counts []bool) (bool, string) {
	w, n := claimTimeChoose(r, sess, counts)
	if w < 0 {
		return true, ""
	}
	active, why := timeDimensionActive(r.Groups[w].App.Time, now)
	if active {
		return true, ""
	}
	if n >= 0 && Valid(&entry.ValidTime{F: r.Groups[n].Group.LastDay()}, TimePoint(strings.TrimSpace(now))) {
		return true, ""
	}
	return false, why
}

// MatchClaims combines the groups at one session: a group
// counts when its place and actor readings let it through here (the user's
// exclusions reach every group, so they win over everything) and supersession does
// not stop it; the time reading is chosen per place across the groups; the
// widest counting group decides the citation tail.
func MatchClaims(r ClaimsReading, f SessionFacts) MatchResult {
	switch r.NoGroupReason {
	case NoGroupUserRejected:
		return MatchResult{Shown: false, Reason: HideUserRejected, Detail: "supporting members were marked wrong or deleted by user", Citations: []Citation{}}
	case NoGroupExpired:
		return MatchResult{Shown: false, Reason: HideExpired, Detail: "supporting members expired", Citations: []Citation{}}
	case NoGroupUnstated:
		if len(r.Groups) == 0 {
			r.Groups = []ClaimGroupReading{syntheticUnstatedGroup(ClaimsContext{ID: r.ID})}
		}
	}
	if len(r.Groups) == 0 {
		return MatchResult{Shown: false, Reason: HidePlaceMismatch, Detail: "the entry has no readable group", Citations: []Citation{}}
	}
	sess := sessionPlaceNode(f)
	bestIdx, best, firstHidden, counts, _ := claimWinningGroup(r, f)
	if bestIdx < 0 {
		return *firstHidden
	}
	if active, why := claimTimeActive(r, sess, f.Now, counts); !active {
		return hiddenResult(best, HideExpired, why)
	}
	if best.Cite && best.CitationNote == "" {
		best.CitationNote = RenderCitationNote(best.Citations)
	}
	return best
}

// claimWinningGroup selects the best counting group at f using
// claimResultBetter, returning its index (-1 when no group counts), its
// pre-time MatchResult, the first hidden result when nothing counts, and the
// per-group counting flags and pre-time results from claimCounting.
func claimWinningGroup(r ClaimsReading, f SessionFacts) (bestIdx int, best MatchResult, firstHidden *MatchResult, counts []bool, results []MatchResult) {
	counts, results = claimCounting(r, f)
	bestIdx = -1
	for i := range r.Groups {
		res := results[i]
		if !res.Shown {
			if firstHidden == nil {
				h := res
				firstHidden = &h
			}
			continue
		}
		if !counts[i] { // shown but superseded (claimCounting)
			if firstHidden == nil {
				h := hiddenResult(res, HidePlaceMismatch, "superseded by a later direct change limited elsewhere")
				firstHidden = &h
			}
			continue
		}
		if bestIdx < 0 || claimResultBetter(res, best) {
			bestIdx = i
			best = res
		}
	}
	return bestIdx, best, firstHidden, counts, results
}

// claimResultUnverified counts the unverified dimensions of a match result
// (the primary tier compared by claimResultBetter).
func claimResultUnverified(res MatchResult) int {
	return boolInt(res.PlaceUnverified) + boolInt(res.ActorUnverified)
}

// claimResultBetter prefers a verified result, then one without a tail.
func claimResultBetter(a, b MatchResult) bool {
	ua := claimResultUnverified(a)
	ub := claimResultUnverified(b)
	if ua != ub {
		return ua < ub
	}
	return !a.Cite && b.Cite
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------------------
// Fold for the Hub: one where/who/when block per entry.
// ---------------------------------------------------------------------------

// Wire modes of one applicability dimension (#25427).
const (
	WireModeLimited  = "limited"
	WireModeAny      = "any"
	WireModeUnstated = "unstated"
)

// Wire place kinds.
const (
	WirePlaceSystem  = "system"
	WirePlaceSpace   = "space"
	WirePlaceProject = "project"
	WirePlaceTask    = "task"
)

// Wire limits (#25427).
const (
	wireMaxPlaces    = 32
	wireMaxExecutors = 4
)

// Reasons the fold is not exact (counted by the exit audit).
const (
	FoldInexactActorPlace      = "actor_place_coupled"
	FoldInexactDeadlines       = "deadlines_differ"
	FoldInexactTooManyPlaces   = "places_over_32"
	FoldInexactSystemUnknown   = "system_unknown_sent_unstated"
	FoldInexactExternalInner   = "external_system_widened_inside"
	FoldInexactSameNameProject = "same_name_project_in_two_spaces"
	FoldInexactReadingBelow    = "reading_exclusion_direct_below"
	FoldInexactExclusionDrop   = "exclusion_not_expressible"
	FoldInexactActorExclusion  = "actor_exclusion_not_expressible"
	FoldInexactWider           = "fold_wider_at_some_session"
	// FoldInexactTooManyExcluded: more than 32 exclusions; reading-grade ones
	// were dropped (the fold is wider where they applied).
	FoldInexactTooManyExcluded = "excluded_over_32"
	// FoldInexactReadingActor: a reading-grade actor exclusion the wire cannot
	// carry (the who block has no exclusions).
	FoldInexactReadingActor = "reading_actor_exclusion_not_expressible"
	// FoldInexactLegacyLostBinding: a legacy group lost every unit to
	// forgetting and with them the evidence that bound its named scope; it
	// now reads wider than it was written.
	FoldInexactLegacyLostBinding = "legacy_group_lost_binding"
	// FoldInexactCiteDiffers: at some session where both sides carry, the
	// folded citation-tail decision differs from the per-group reading for a
	// structural wire limit (such as a limited group folded alongside an
	// unstated group, a non-counting group sharing the single where block,
	// or a bare seed origin with no representable wire place).
	FoldInexactCiteDiffers = "fold_cite_differs_at_some_session"
	// FoldInexactCiteNodeWithoutSpace: an unstated provenance citation node
	// for a space-qualified project or task is sent on the wire without its
	// space coordinate, so a hypothetical same-name project or task in another
	// space would also suppress the citation tail on the wire (distinct from
	// FoldInexactSameNameProject, which reports carry/hide widening or two
	// spaces sharing one project name in the reading).
	FoldInexactCiteNodeWithoutSpace = "cite_node_without_space"
)

// Hard self-check violations: the fold must never produce these (always empty
// when the fold is correct).
const (
	FoldViolationOffLine       = "limited_place_off_every_limited_line"
	FoldViolationReadingDirect = "reading_exclusion_where_direct_group_carries"
	FoldViolationNarrower      = "fold_narrower_at_some_session"
	// FoldViolationCiteMismatch: at some session where both sides carry, the
	// folded citation-tail decision disagrees with the per-group reading with
	// no structural wire limitation to account for it.
	FoldViolationCiteMismatch = "fold_cite_mismatch_at_some_session"
)

// Reasons WireApplicability.NoSend is set (always non-empty when NoSend is
// true, empty when NoSend is false). These are valid omission outcomes, not
// self-check violations.
const (
	// FoldNoSendNoGroups: the reading has no groups to fold.
	FoldNoSendNoGroups = "no_groups"
	// FoldNoSendExcludedEverywhere: every group in the reading is excluded
	// everywhere (in place or in actor, with no widening), leaving no live
	// group to carry.
	FoldNoSendExcludedEverywhere = "excluded_everywhere"
	// FoldNoSendUserExclusionsOver32: the user-grade exclusions alone exceed
	// the Hub's 32-node cap. They are never cut; foldForWire omits the entry
	// with wire blocks and sidecars cleared.
	FoldNoSendUserExclusionsOver32 = "user_exclusions_over_32"
)

// WirePlace is one node of the Hub place line.
type WirePlace struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// WireWhere is the where block.
type WireWhere struct {
	Mode     string      `json:"mode"`
	Places   []WirePlace `json:"places,omitempty"`
	Excluded []WirePlace `json:"excluded,omitempty"`
	// Reincluded are the nodes below an exclusion where the user said "this
	// applies here too" later. The Hub takes, at a session, the deepest
	// covering node of each list: a strictly deeper reincluded node lifts the
	// exclusions, at equal depth the exclusion holds. At most 32; sent only
	// when the Hub reads the field (FoldForWire's hubReincluded).
	Reincluded []WirePlace `json:"reincluded,omitempty"`
}

// WireWho is the who block.
type WireWho struct {
	Mode      string   `json:"mode"`
	Executors []string `json:"executors,omitempty"`
}

// WireWhenEnd is the end of a validity window.
type WireWhenEnd struct {
	Date  string `json:"date,omitempty"`
	Event string `json:"event,omitempty"`
	Ref   string `json:"ref,omitempty"`
	Label string `json:"label,omitempty"`
}

// WireWhen is the when block.
type WireWhen struct {
	Mode  string       `json:"mode"`
	Start string       `json:"start,omitempty"`
	End   *WireWhenEnd `json:"end,omitempty"`
}

// WireDeadline is one place's own window when the places disagree; the
// condition sentence lists them.
type WireDeadline struct {
	Place Place
	When  WireWhen
}

// WireReincludeParent records which surviving entries of Where.Excluded a
// surviving entry of Where.Reincluded reopens (sidecar metadata, never sent on
// the wire).
type WireReincludeParent struct {
	Node     WirePlace
	Excluded []WirePlace
}

// WireApplicability is the folded block plus the fold's own audit.
type WireApplicability struct {
	Where WireWhere `json:"where"`
	Who   WireWho   `json:"who"`
	When  WireWhen  `json:"when"`
	// Deadlines is set when the candidate places have different windows.
	Deadlines []WireDeadline `json:"-"`
	// Inexact lists why the fold differs from the per-group reading somewhere.
	Inexact []string `json:"-"`
	// Violations lists hard self-check failures (always empty when the fold is
	// correct). Omission reasons such as over-32 user exclusions are reported
	// via NoSend and NoSendReason, never Violations.
	Violations []string `json:"-"`
	// NoSend is set when the entry is not sent on the wire and all wire blocks
	// and sidecars are left empty. NoSendReason gives the exact cause
	// (FoldNoSend*) whenever NoSend is true, and is empty when NoSend is false.
	NoSend bool `json:"-"`
	// NoSendReason identifies why NoSend is true (one of the FoldNoSend*
	// constants), or "" when NoSend is false. Never serialized on the wire.
	NoSendReason string `json:"-"`
	// ReadingExcluded lists the surviving nodes in Where.Excluded that came
	// solely from reading-grade exclusions (sorted canonically). Every other
	// node in Where.Excluded is user-grade. Never serialized on the wire.
	ReadingExcluded []WirePlace `json:"-"`
	// ReadingReincluded lists the surviving nodes in Where.Reincluded that
	// came solely from reading-grade widenings (sorted canonically). Every
	// other node in Where.Reincluded has a user-grade widening. Never
	// serialized on the wire.
	ReadingReincluded []WirePlace `json:"-"`
	// ReincludedParents maps each surviving node in Where.Reincluded to the
	// surviving parent nodes in Where.Excluded that it reopens (ordered like
	// Where.Reincluded, with Excluded sorted canonically). Never serialized on
	// the wire.
	ReincludedParents []WireReincludeParent `json:"-"`
}

func wireSystemID(sys string) string {
	if normCoord(sys) == SystemPersona {
		return HubSystemPersona
	}
	return normCoord(sys)
}

// wireFinest projects a current-system place onto its finest Hub node.
func wireFinest(p Place) (WirePlace, bool) {
	switch {
	case strings.TrimSpace(p.Task) != "":
		return WirePlace{Kind: WirePlaceTask, ID: normCoord(p.Task), Name: strings.TrimSpace(p.Task)}, true
	case strings.TrimSpace(p.Project) != "":
		return WirePlace{Kind: WirePlaceProject, ID: normCoord(p.Project), Name: strings.TrimSpace(p.Project)}, true
	case strings.TrimSpace(p.Space) != "":
		return WirePlace{Kind: WirePlaceSpace, ID: normCoord(p.Space), Name: strings.TrimSpace(p.Space)}, true
	case normCoord(p.System) != "":
		return WirePlace{Kind: WirePlaceSystem, ID: wireSystemID(p.System)}, true
	}
	return WirePlace{}, false
}

func wirePlaceEmptyBelowSystem(p Place) bool {
	return strings.TrimSpace(p.Space) == "" && strings.TrimSpace(p.Project) == "" && strings.TrimSpace(p.Task) == ""
}

// wireLimitNode projects a limit node: current system to its finest node,
// another known system to its system node only, an unknown system to
// nothing.
func wireLimitNode(p Place) (node WirePlace, external, ok bool) {
	sys := normCoord(p.System)
	switch {
	case sys == "":
		return WirePlace{}, false, false
	case sys == SystemPersona:
		n, ok := wireFinest(p)
		return n, false, ok
	default:
		return WirePlace{Kind: WirePlaceSystem, ID: wireSystemID(sys)}, true, true
	}
}

// wireUsedNodeFn points to wireUsedNode; tests may replace it to verify that
// self-check invariants catch projection bugs instead of self-witnessing them.
var wireUsedNodeFn = wireUsedNode

// wireUsedNode projects a said/used place for the citation rule: a main
// origin to its system node, a located origin to its finest node (an external
// one to its system node), an unlocated current-system origin to its task
// node, an unlocated external origin to its system node. A bare current-system
// origin that is not main (a seed origin) suppresses no tail and is dropped.
func wireUsedNode(p Place, mainRoots map[string]bool) (WirePlace, bool) {
	sys := normCoord(p.System)
	if sys == "" {
		return WirePlace{}, false
	}
	if sys != SystemPersona {
		return WirePlace{Kind: WirePlaceSystem, ID: wireSystemID(sys)}, true
	}
	if wirePlaceEmptyBelowSystem(p) {
		if mainRoots[sys] {
			return WirePlace{Kind: WirePlaceSystem, ID: wireSystemID(sys)}, true
		}
		return WirePlace{}, false
	}
	return wireFinest(p)
}

func wireKindRank(kind string) int {
	switch kind {
	case WirePlaceSystem:
		return 0
	case WirePlaceSpace:
		return 1
	case WirePlaceProject:
		return 2
	}
	return 3
}

func wirePlaceKey(p WirePlace) string { return p.Kind + "\x1f" + p.ID }

// wireNodePlace turns a wire node back into a place, as the Hub reads it: a
// non-system node is in the current system.
func wireNodePlace(n WirePlace) Place {
	switch n.Kind {
	case WirePlaceSystem:
		if n.ID == HubSystemPersona {
			return Place{System: SystemPersona}
		}
		return Place{System: n.ID}
	case WirePlaceSpace:
		return Place{System: SystemPersona, Space: n.ID}
	case WirePlaceProject:
		return Place{System: SystemPersona, Project: n.ID}
	default:
		return Place{System: SystemPersona, Task: n.ID}
	}
}

const wireNodeSetInlineCap = 8

type wirePlaceKeyStruct struct {
	kind string
	id   string
}

type wireNodeEntry struct {
	place WirePlace
	last  string
}

// wireNodeSet deduplicates WirePlace nodes while preserving insertion order and
// tracking the newest last day per node. Small sets (<= 8 unique nodes) stay
// inline with zero map or key-string allocations and spill lazily to a map
// once the inline capacity is exceeded.
type wireNodeSet struct {
	inline [wireNodeSetInlineCap]wireNodeEntry
	n      int
	extra  []wireNodeEntry
	idx    map[wirePlaceKeyStruct]int
}

func newWireNodeSet() *wireNodeSet {
	return &wireNodeSet{}
}

func (s *wireNodeSet) entries() []wireNodeEntry {
	if s.idx != nil {
		return s.extra
	}
	return s.inline[:s.n]
}

func (s *wireNodeSet) add(n WirePlace, day string) {
	if s.idx == nil {
		for i := 0; i < s.n; i++ {
			e := &s.inline[i]
			if e.place.Kind == n.Kind && e.place.ID == n.ID {
				if day > e.last {
					e.last = day
				}
				return
			}
		}
		if s.n < wireNodeSetInlineCap {
			s.inline[s.n] = wireNodeEntry{place: n, last: day}
			s.n++
			return
		}
		s.extra = make([]wireNodeEntry, s.n+1, wireNodeSetInlineCap*2)
		copy(s.extra, s.inline[:s.n])
		s.idx = make(map[wirePlaceKeyStruct]int, wireNodeSetInlineCap*2)
		for i := 0; i < s.n; i++ {
			s.idx[wirePlaceKeyStruct{kind: s.inline[i].place.Kind, id: s.inline[i].place.ID}] = i
		}
		s.extra[s.n] = wireNodeEntry{place: n, last: day}
		s.idx[wirePlaceKeyStruct{kind: n.Kind, id: n.ID}] = s.n
		return
	}
	k := wirePlaceKeyStruct{kind: n.Kind, id: n.ID}
	if i, ok := s.idx[k]; ok {
		if day > s.extra[i].last {
			s.extra[i].last = day
		}
		return
	}
	s.idx[k] = len(s.extra)
	s.extra = append(s.extra, wireNodeEntry{place: n, last: day})
}

// sorted returns the nodes, system nodes first, then newest last day first,
// then by kind and id; and whether it had to drop nodes beyond the limit.
func (s *wireNodeSet) sorted(limit int) ([]WirePlace, bool) {
	src := s.entries()
	if len(src) == 0 {
		return []WirePlace{}, false
	}
	if len(src) == 1 {
		return []WirePlace{src[0].place}, false
	}
	var stackBuf [wireNodeSetInlineCap]wireNodeEntry
	var work []wireNodeEntry
	if len(src) <= len(stackBuf) {
		work = stackBuf[:len(src)]
		copy(work, src)
	} else {
		work = append([]wireNodeEntry(nil), src...)
	}
	sort.SliceStable(work, func(i, j int) bool {
		pi, pj := work[i].place, work[j].place
		si, sj := pi.Kind == WirePlaceSystem, pj.Kind == WirePlaceSystem
		if si != sj {
			return si
		}
		if work[i].last != work[j].last {
			return work[i].last > work[j].last
		}
		if pi.Kind != pj.Kind {
			return wireKindRank(pi.Kind) < wireKindRank(pj.Kind)
		}
		return pi.ID < pj.ID
	})
	dropped := false
	n := len(work)
	if limit > 0 && n > limit {
		n = limit
		dropped = true
	}
	out := make([]WirePlace, n)
	for i := 0; i < n; i++ {
		out[i] = work[i].place
	}
	return out, dropped
}

type projectSpaceEntry struct {
	proj  string
	space string
}

// projectSpaceTracker detects whether any single Persona project appears under
// more than one distinct space without allocating maps in the common <= 4 case.
type projectSpaceTracker struct {
	inline   [4]projectSpaceEntry
	n        int
	multi    bool
	overflow map[string]string
}

func (t *projectSpaceTracker) note(p Place) {
	if t.multi || normCoord(p.System) != SystemPersona || strings.TrimSpace(p.Project) == "" {
		return
	}
	k := normCoord(p.Project)
	sp := normCoord(p.Space)
	if t.overflow == nil {
		for i := 0; i < t.n; i++ {
			if t.inline[i].proj == k {
				if t.inline[i].space != sp {
					t.multi = true
				}
				return
			}
		}
		if t.n < len(t.inline) {
			t.inline[t.n] = projectSpaceEntry{proj: k, space: sp}
			t.n++
			return
		}
		t.overflow = make(map[string]string, 8)
		for i := 0; i < t.n; i++ {
			t.overflow[t.inline[i].proj] = t.inline[i].space
		}
	}
	if prev, ok := t.overflow[k]; ok {
		if prev != sp {
			t.multi = true
		}
		return
	}
	t.overflow[k] = sp
}

func sortWirePlaces(ps []WirePlace) []WirePlace {
	sort.SliceStable(ps, func(i, j int) bool {
		if ps[i].Kind != ps[j].Kind {
			return wireKindRank(ps[i].Kind) < wireKindRank(ps[j].Kind)
		}
		return ps[i].ID < ps[j].ID
	})
	return ps
}

// claimGroupSystemUnknown: a limited group whose limit or origin system is
// unknown is sent as unstated.
func claimGroupSystemUnknown(a Applicability) bool {
	if a.Place.SystemUnknown {
		return true
	}
	for _, l := range a.Place.LimitedTo {
		if normCoord(l.System) == "" {
			return true
		}
	}
	return false
}

func addInexact(w *WireApplicability, reason string) {
	for _, r := range w.Inexact {
		if r == reason {
			return
		}
	}
	w.Inexact = append(w.Inexact, reason)
}

func addViolation(w *WireApplicability, reason string) {
	for _, r := range w.Violations {
		if r == reason {
			return
		}
	}
	w.Violations = append(w.Violations, reason)
}

// FoldForWire folds a reading into the Hub's single block
// at the moment now, with the entry's correction log split by grade.
//
// hubReincluded is the one switch between the two Hub generations: true when
// the Hub reads where.reincluded (deepest covering node wins, an exclusion on
// a tie); false when it does not, and then an exclusion with a later "applies
// here too" below it is not sent (inexact). With true, when the narrowing check
// finds the fold narrower than the per-group reading somewhere, the fold is
// redone as for false.
//
// For online paths, FoldForWire runs equivalence-class compressed foldWhen and
// an equivalence-class compressed self-check over the minimal distinguishing
// place/actor set (skipping session probes entirely for trivial single-group
// entries). Offline audits and parity tests may invoke
// FoldForWireWithFullSelfCheck to run the exhaustive session matrix.
func FoldForWire(r ClaimsReading, corrections []ClaimsCorrection, now string, hubReincluded bool) WireApplicability {
	w := foldForWire(r, corrections, now, hubReincluded, false)
	if hubReincluded && len(w.Where.Reincluded) > 0 && hasViolation(w, FoldViolationNarrower) {
		w = foldForWire(r, corrections, now, false, false)
	}
	return w
}

// FoldForWireWithFullSelfCheck folds a reading into the Hub's single block and
// always executes the exhaustive candidate-session matrix (full foldWhen and
// full claimsFoldSelfCheck), intended for offline audits and parity tests.
func FoldForWireWithFullSelfCheck(r ClaimsReading, corrections []ClaimsCorrection, now string, hubReincluded bool) WireApplicability {
	w := foldForWire(r, corrections, now, hubReincluded, true)
	if hubReincluded && len(w.Where.Reincluded) > 0 && hasViolation(w, FoldViolationNarrower) {
		w = foldForWire(r, corrections, now, false, true)
	}
	return w
}

func hasViolation(w WireApplicability, reason string) bool {
	for _, v := range w.Violations {
		if v == reason {
			return true
		}
	}
	return false
}

func foldForWire(r ClaimsReading, corrections []ClaimsCorrection, now string, hubReincluded bool, fullSelfCheck bool) WireApplicability {
	var w WireApplicability
	switch r.NoGroupReason {
	case NoGroupUserRejected:
		w.NoSend = true
		w.NoSendReason = NoGroupUserRejected
		return w
	case NoGroupExpired:
		w.NoSend = true
		w.NoSendReason = NoGroupExpired
		return w
	case NoGroupUnstated:
		if len(r.Groups) == 0 {
			r.Groups = []ClaimGroupReading{syntheticUnstatedGroup(ClaimsContext{ID: r.ID, Corrections: corrections})}
		}
	}
	if len(r.Groups) == 0 {
		w.NoSend = true
		w.NoSendReason = FoldNoSendNoGroups
		return w
	}
	live := claimLiveGroups(r)
	if len(live.Groups) == 0 {
		w.NoSend = true
		w.NoSendReason = FoldNoSendExcludedEverywhere
		return w
	}
	foldWhere(&w, live, corrections, hubReincluded)
	if w.NoSend {
		// More than 32 user-grade exclusions cannot be expressed without
		// dropping user-stated exclusions or downgrading to unstated: omit the
		// entry from wire delivery with wire blocks and sidecars cleared
		// (Violations remains empty: this is not a self-check failure).
		w.Where = WireWhere{}
		w.Who = WireWho{}
		w.When = WireWhen{}
		w.Deadlines = nil
		w.ReadingExcluded = nil
		w.ReadingReincluded = nil
		w.ReincludedParents = nil
		if len(w.Inexact) > 1 {
			sort.Strings(w.Inexact)
		}
		if len(w.Violations) > 1 {
			sort.Strings(w.Violations)
		}
		return w
	}
	foldWho(&w, live, corrections)
	if fullSelfCheck {
		foldWhenFull(&w, live, corrections, now)
		claimsFoldSelfCheck(&w, r, corrections, now)
	} else {
		var rCtx *claimsEvalCtx
		var liveCtx *claimsEvalCtx
		getRCtx := func() *claimsEvalCtx {
			if rCtx == nil {
				rCtx = newClaimsEvalCtx(r)
			}
			return rCtx
		}
		getLiveCtx := func() *claimsEvalCtx {
			if len(live.Groups) == len(r.Groups) {
				return getRCtx()
			}
			if liveCtx == nil {
				liveCtx = newClaimsEvalCtx(live)
			}
			return liveCtx
		}
		foldWhenWithCtx(&w, live, corrections, now, getLiveCtx)
		if !isDefaultWireUsedNodeFn() {
			claimsFoldSelfCheck(&w, r, corrections, now)
		} else if !claimsFoldIsTrivialSingleGroup(&w, r, live, corrections) {
			claimsFoldCompressedSelfCheck(&w, r, live, corrections, now, hubReincluded, getRCtx, getLiveCtx)
		}
	}
	if len(w.Inexact) > 1 {
		sort.Strings(w.Inexact)
	}
	if len(w.Violations) > 1 {
		sort.Strings(w.Violations)
	}
	return w
}

func claimGroupLive(g ClaimGroupReading) bool {
	if g.App.Place.ExcludeAll && len(g.App.Place.WidenedTo) == 0 {
		return false
	}
	if g.App.Actor.ExcludeAll && len(g.App.Actor.WidenedTo) == 0 {
		return false
	}
	return true
}

// claimLiveGroups drops the groups excluded everywhere in place or in actor:
// the merged reading turns such a group into an unstated one, which the fold
// would otherwise send as unstated everywhere.
func claimLiveGroups(r ClaimsReading) ClaimsReading {
	allLive := true
	for _, g := range r.Groups {
		if !claimGroupLive(g) {
			allLive = false
			break
		}
	}
	if allLive {
		return r
	}
	out := r
	out.Groups = make([]ClaimGroupReading, 0, len(r.Groups))
	for _, g := range r.Groups {
		if !claimGroupLive(g) {
			continue
		}
		out.Groups = append(out.Groups, g)
	}
	return out
}

func foldWhere(w *WireApplicability, r ClaimsReading, corrections []ClaimsCorrection, hubReincluded bool) {
	anyUnlimited, anyUnstated := false, false
	var limitNodes wireNodeSet
	var usedNodes wireNodeSet
	var projectSpaces projectSpaceTracker
	for _, g := range r.Groups {
		a := g.App
		day := g.Group.LastDay()
		if claimLegacyLostBinding(g) {
			addInexact(w, FoldInexactLegacyLostBinding)
		}
		switch {
		case a.Place.Value == TriUnlimited:
			anyUnlimited = true
		case a.Place.Value == TriLimited && claimGroupSystemUnknown(a):
			anyUnstated = true
			addInexact(w, FoldInexactSystemUnknown)
		case a.Place.Value == TriLimited:
			for _, l := range a.Place.LimitedTo {
				n, external, ok := wireLimitNode(l)
				if !ok {
					continue
				}
				if external && !wirePlaceEmptyBelowSystem(l) {
					addInexact(w, FoldInexactExternalInner)
				}
				projectSpaces.note(l)
				limitNodes.add(n, day)
			}
		default:
			anyUnstated = true
		}
		// Only groups the wire reads as unstated lend their provenance to the
		// citation places: a limited group carries without a tail only on its
		// own line, which its limit nodes already cover.
		if (a.Place.Value == TriUnstated || (a.Place.Value == TriLimited && claimGroupSystemUnknown(a))) && len(a.Place.UsedAt) > 0 {
			mainRoots := mainRootSystemSet(a.Place.MainRootSystems)
			for _, u := range a.Place.UsedAt {
				if n, ok := wireUsedNodeFn(u, mainRoots); ok {
					if sys := normCoord(u.System); sys != SystemPersona && (!wirePlaceEmptyBelowSystem(u) || !mainRoots[sys]) {
						addInexact(w, FoldInexactExternalInner)
					}
					projectSpaces.note(u)
					usedNodes.add(n, day)
				}
			}
		}
	}
	if projectSpaces.multi {
		addInexact(w, FoldInexactSameNameProject)
	}

	switch {
	case anyUnlimited:
		w.Where.Mode = WireModeAny
	case anyUnstated:
		w.Where.Mode = WireModeUnstated
		// The limited groups' nodes join the citation places: those groups
		// carry there without a tail.
		for _, e := range limitNodes.entries() {
			usedNodes.add(e.place, e.last)
		}
		places, dropped := usedNodes.sorted(wireMaxPlaces)
		if dropped {
			addInexact(w, FoldInexactTooManyPlaces)
		}
		w.Where.Places = places
	default:
		places, dropped := limitNodes.sorted(0)
		if dropped || len(places) > wireMaxPlaces {
			// Dropping a limit node would narrow the entry: send it unstated,
			// with the limit nodes as citation places like any unstated fold.
			addInexact(w, FoldInexactTooManyPlaces)
			w.Where.Mode = WireModeUnstated
			for _, e := range limitNodes.entries() {
				usedNodes.add(e.place, e.last)
			}
			ps, _ := usedNodes.sorted(wireMaxPlaces)
			w.Where.Places = ps
		} else {
			w.Where.Mode = WireModeLimited
			w.Where.Places = sortWirePlaces(places)
		}
	}
	w.Where.Excluded, w.Where.Reincluded = foldExcluded(w, r, corrections, hubReincluded)
}

// claimLegacyLostBinding: a degraded legacy group with no coordinate left
// whose named scope no longer binds.
func claimLegacyLostBinding(g ClaimGroupReading) bool {
	k := g.Group.K
	if k.Ss != entry.ClaimLegacy || !g.Group.Dg || len(g.Group.P) != 0 || g.App.Place.Value == TriLimited {
		return false
	}
	for _, sc := range k.Sc {
		if sc.K != entry.ScopeGlobal {
			return true
		}
	}
	return false
}

// gradeEvents is the prepared log (claimEvents) of one grade only.
func gradeEvents(cs []ClaimsCorrection, reading bool) []ApplicabilityCorrection {
	if len(cs) == 0 {
		return nil
	}
	var out []ApplicabilityCorrection
	for _, c := range claimEvents(cs) {
		if c.Reading == reading {
			out = append(out, c.Event)
		}
	}
	return out
}

// allEvents is the prepared log (claimEvents) of both grades.
func allEvents(cs []ClaimsCorrection) []ApplicabilityCorrection {
	if len(cs) == 0 {
		return nil
	}
	prepared := claimEvents(cs)
	if len(prepared) == 0 {
		return nil
	}
	out := make([]ApplicabilityCorrection, 0, len(prepared))
	for _, c := range prepared {
		out = append(out, c.Event)
	}
	return out
}

// foldExcluded sends user-grade exclusions as they are and reading-grade ones
// only where no directly stated group would carry. An
// exclusion with a later "applies here too" below it goes out with those
// nodes in reincluded when the Hub reads that field (at most 32 nodes);
// otherwise it is not sent and the fold is marked inexact.
func foldExcluded(w *WireApplicability, r ClaimsReading, corrections []ClaimsCorrection, hubReincluded bool) ([]WirePlace, []WirePlace) {
	if len(corrections) == 0 {
		return []WirePlace{}, nil
	}
	user := replayApplicabilityCorrections(gradeEvents(corrections, false))
	all := replayApplicabilityCorrections(allEvents(corrections))
	out := newWireNodeSet()
	re := newWireNodeSet()
	type belowEntry struct {
		node WirePlace
		user bool
	}
	var lifted []WirePlace               // exclusions sent only because of reincluded
	belowOf := map[string][]belowEntry{} // exclusion key -> reincluded nodes under it
	userExclKeys := map[string]bool{}    // wire keys owned by user-grade exclusions
	readingExcl := newWireNodeSet()
	if user.placeExcludeAll && len(user.placeWidened) == 0 {
		root := WirePlace{Kind: WirePlaceSystem, ID: HubSystemPersona}
		out.add(root, "")
		userExclKeys[wirePlaceKey(root)] = true
	}
	type widenedEntry struct {
		place Place
		user  bool
	}
	widenedKeys := make([]string, 0, len(all.placeWidened))
	for k := range all.placeWidened {
		widenedKeys = append(widenedKeys, k)
	}
	sort.Strings(widenedKeys)
	widened := make([]widenedEntry, 0, len(widenedKeys))
	for _, k := range widenedKeys {
		_, isUser := user.placeWidened[k]
		widened = append(widened, widenedEntry{place: all.placeWidened[k].place, user: isUser})
	}
	addExcl := func(p Place) (WirePlace, bool) {
		sys := normCoord(p.System)
		switch {
		case sys == "":
			addInexact(w, FoldInexactExclusionDrop)
			return WirePlace{}, false
		case sys != SystemPersona && !wirePlaceEmptyBelowSystem(p):
			addInexact(w, FoldInexactExclusionDrop)
			return WirePlace{}, false
		}
		xn := explicitPlaceNode(p)
		var below []belowEntry
		for _, y := range widened {
			if placeCompare(xn, explicitPlaceNode(y.place)) != placeRelAncestor {
				continue
			}
			yn, ok := wireFinest(y.place)
			if !ok || (normCoord(y.place.System) != SystemPersona && !wirePlaceEmptyBelowSystem(y.place)) {
				// A reopened node the wire cannot name: the exclusion cannot go.
				addInexact(w, FoldInexactExclusionDrop)
				return WirePlace{}, false
			}
			below = append(below, belowEntry{node: yn, user: y.user})
		}
		if len(below) > 0 && !hubReincluded {
			addInexact(w, FoldInexactExclusionDrop)
			return WirePlace{}, false
		}
		n, _ := wireFinest(p)
		out.add(n, "")
		for _, y := range below {
			re.add(y.node, "")
		}
		belowOf[wirePlaceKey(n)] = append(belowOf[wirePlaceKey(n)], below...)
		if len(below) > 0 {
			lifted = append(lifted, n)
		}
		return n, true
	}
	for _, k := range sortedPlaceKeys(user.placeExcluded) {
		if n, ok := addExcl(user.placeExcluded[k]); ok {
			userExclKeys[wirePlaceKey(n)] = true
		}
	}
	for _, k := range sortedPlaceKeys(all.placeExcluded) {
		if _, isUser := user.placeExcluded[k]; isUser {
			continue
		}
		p := all.placeExcluded[k]
		switch claimDirectCarryAt(r, p) {
		case directCarryNone:
			if n, ok := addExcl(p); ok && !userExclKeys[wirePlaceKey(n)] {
				readingExcl.add(n, "")
			}
		case directCarryBelow:
			addInexact(w, FoldInexactReadingBelow)
		}
	}
	excl, _ := out.sorted(0)
	excl = sortWirePlaces(excl)
	readingList, _ := readingExcl.sorted(0)
	readingList = sortWirePlaces(readingList)
	reincluded, _ := re.sorted(0)
	if len(reincluded) > wireMaxPlaces {
		// Never cut the list: drop the exclusions that needed it instead.
		addInexact(w, FoldInexactExclusionDrop)
		excl = dropWirePlaces(excl, lifted)
		readingList = dropWirePlaces(readingList, lifted)
		reincluded = nil
	}
	if len(excl) > wireMaxPlaces {
		// Over the Hub's 32: reading-grade exclusions go first,
		// the finest first; user-grade ones are never cut.
		var drop []WirePlace
		for i := len(readingList) - 1; i >= 0 && len(excl)-len(drop) > wireMaxPlaces; i-- {
			drop = append(drop, readingList[i])
		}
		if len(drop) > 0 {
			addInexact(w, FoldInexactTooManyExcluded)
			excl = dropWirePlaces(excl, drop)
			readingList = dropWirePlaces(readingList, drop)
		}
		if len(excl) > wireMaxPlaces {
			w.NoSend = true
			w.NoSendReason = FoldNoSendUserExclusionsOver32
			return nil, nil
		}
	}
	// Derive surviving reincluded nodes, their grade, and their surviving
	// parent exclusions directly from excl and belowOf so every sidecar field
	// stays consistent with Where.Excluded and Where.Reincluded after any cap
	// drops (no orphan reincluded nodes or dropped parents).
	if len(reincluded) > 0 {
		// Preserve each reincluded node's canonical WirePlace (including Name)
		// from re so rebuilding from excl does not depend on excl sort order.
		reByKey := make(map[string]WirePlace, len(reincluded))
		for _, n := range reincluded {
			reByKey[wirePlaceKey(n)] = n
		}
		keep := newWireNodeSet()
		userReinc := map[string]bool{}
		parentsOf := map[string]*wireNodeSet{}
		for _, x := range excl {
			for _, y := range belowOf[wirePlaceKey(x)] {
				yk := wirePlaceKey(y.node)
				node := y.node
				if canon, ok := reByKey[yk]; ok {
					node = canon
				}
				keep.add(node, "")
				if y.user {
					userReinc[yk] = true
				}
				ps := parentsOf[yk]
				if ps == nil {
					ps = newWireNodeSet()
					parentsOf[yk] = ps
				}
				ps.add(x, "")
			}
		}
		reincluded, _ = keep.sorted(0)
		if len(reincluded) > 0 {
			w.ReincludedParents = make([]WireReincludeParent, 0, len(reincluded))
			for _, rn := range reincluded {
				rk := wirePlaceKey(rn)
				if !userReinc[rk] {
					w.ReadingReincluded = append(w.ReadingReincluded, rn)
				}
				ps, _ := parentsOf[rk].sorted(0)
				w.ReincludedParents = append(w.ReincludedParents, WireReincludeParent{
					Node:     rn,
					Excluded: sortWirePlaces(ps),
				})
			}
		}
	}
	if len(readingList) > 0 {
		w.ReadingExcluded = readingList
	}
	if len(reincluded) == 0 {
		reincluded = nil
	}
	return excl, reincluded
}

// dropWirePlaces removes the nodes of drop from ps, keeping the order.
func dropWirePlaces(ps, drop []WirePlace) []WirePlace {
	gone := map[string]bool{}
	for _, n := range drop {
		gone[wirePlaceKey(n)] = true
	}
	var out []WirePlace
	for _, n := range ps {
		if !gone[wirePlaceKey(n)] {
			out = append(out, n)
		}
	}
	return out
}

func sortedPlaceKeys(m map[string]Place) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

type directCarry int

const (
	directCarryNone directCarry = iota
	directCarryAt
	directCarryBelow
)

// claimDirectCarryAt tells whether a directly stated group would carry at x
// (or something above x covers it), only below x, or nowhere on x's line.
func claimDirectCarryAt(r ClaimsReading, x Place) directCarry {
	xn := explicitPlaceNode(x)
	res := directCarryNone
	for _, g := range r.Groups {
		if !claimGroupDirect(g.Group) {
			continue
		}
		switch g.App.Place.Value {
		case TriUnlimited, TriUnstated:
			return directCarryAt
		case TriLimited:
			for _, l := range g.App.Place.LimitedTo {
				ln := explicitPlaceNode(l)
				if placeCovers(ln, xn) || placeIndeterminate(ln, xn) {
					return directCarryAt
				}
				if placeCompare(xn, ln) == placeRelAncestor {
					res = directCarryBelow
				}
			}
		}
	}
	return res
}

func foldWho(w *WireApplicability, r ClaimsReading, corrections []ClaimsCorrection) {
	anyUnlimited, anyUnstated := false, false
	var roles map[ActorRole]bool
	for _, g := range r.Groups {
		a := g.App.Actor
		switch a.Value {
		case TriUnlimited:
			anyUnlimited = true
		case TriLimited:
			if len(a.LimitedTo) > 0 && roles == nil {
				roles = make(map[ActorRole]bool, len(a.LimitedTo))
			}
			for _, x := range a.LimitedTo {
				roles[x] = true
			}
		default:
			anyUnstated = true
		}
	}
	switch {
	case anyUnlimited:
		w.Who.Mode = WireModeAny
	case anyUnstated:
		w.Who.Mode = WireModeUnstated
	default:
		w.Who.Mode = WireModeLimited
		for x := range roles {
			w.Who.Executors = append(w.Who.Executors, string(x))
		}
		sort.Strings(w.Who.Executors)
		if len(w.Who.Executors) > wireMaxExecutors {
			w.Who.Mode, w.Who.Executors = WireModeUnstated, nil
		}
	}
	if len(corrections) > 0 {
		user := replayApplicabilityCorrections(gradeEvents(corrections, false))
		if len(user.actorExcluded) > 0 || user.actorExcludeAll {
			addInexact(w, FoldInexactActorExclusion)
		}
		all := replayApplicabilityCorrections(allEvents(corrections))
		for role := range all.actorExcluded {
			if !user.actorExcluded[role] {
				addInexact(w, FoldInexactReadingActor)
			}
		}
		if all.actorExcludeAll && !user.actorExcludeAll {
			addInexact(w, FoldInexactReadingActor)
		}
	}
	if len(r.Groups) <= 1 {
		return
	}
	// Fast check: when every group shares the same actor applicability (the common
	// case where every group is unstated with empty LimitedTo), len(actors) == 1
	// so the (place, actor) cross-product check below can never trigger.
	firstActorVal := r.Groups[0].App.Actor.Value
	firstActorLim := r.Groups[0].App.Actor.LimitedTo
	sameActor := true
	for i := 1; i < len(r.Groups); i++ {
		act := r.Groups[i].App.Actor
		if act.Value != firstActorVal || len(act.LimitedTo) != len(firstActorLim) {
			sameActor = false
			break
		}
		if len(firstActorLim) > 0 {
			sameActor = false
			break
		}
	}
	if sameActor {
		return
	}
	// Place and actor are folded separately: when groups differ in both, the
	// union may carry a (place, actor) pair no single group carries.
	type pa struct{ place, actor string }
	seen := map[pa]bool{}
	places, actors := map[string]bool{}, map[string]bool{}
	for _, g := range r.Groups {
		p := string(g.App.Place.Value) + placeSetKey(g.App.Place.LimitedTo)
		x := claimActorKey(g.App)
		seen[pa{p, x}] = true
		places[p], actors[x] = true, true
	}
	if len(places) > 1 && len(actors) > 1 && len(seen) < len(places)*len(actors) {
		addInexact(w, FoldInexactActorPlace)
	}
}

func claimActorKey(a Applicability) string {
	return string(a.Actor.Value) + roleSetKey(a.Actor.LimitedTo)
}

func placeSetKey(ps []Place) string {
	ks := make([]string, 0, len(ps))
	for _, p := range ps {
		ks = append(ks, placeKey(p))
	}
	sort.Strings(ks)
	return strings.Join(ks, "|")
}

func roleSetKey(rs []ActorRole) string {
	ks := make([]string, 0, len(rs))
	for _, r := range rs {
		ks = append(ks, string(r))
	}
	sort.Strings(ks)
	return strings.Join(ks, "|")
}

// wireWhenOf turns one group's time reading into a wire window.
func wireWhenOf(t TimeApplicability) WireWhen {
	switch t.Value {
	case TriUnlimited:
		return WireWhen{Mode: WireModeAny}
	case TriLimited:
		w := WireWhen{Mode: WireModeLimited}
		// The per-group reading hides once either end is reached
		// (timeDimensionActive): the end date is the earlier of the window's
		// end and a closed to-do's close day; an open to-do rides along as an
		// event end the Hub checks as well.
		end := WireWhenEnd{}
		if t.Vt != nil {
			w.Start = t.Vt.F
			end.Date = strings.TrimSpace(t.Vt.T)
		}
		if t.TodoEnd != nil {
			if c := strings.TrimSpace(t.TodoEnd.ResolvedAt); c != "" {
				end.Date = claimEarlierEnd(end.Date, c)
			} else {
				end.Event, end.Ref = "todo_closed", t.TodoEnd.TodoID
			}
		}
		if end != (WireWhenEnd{}) {
			w.End = &end
		}
		return w
	}
	return WireWhen{Mode: WireModeUnstated}
}

// claimEarlierEnd is the end reached first. An end is exclusive and read at
// its own precision (Valid), so a coarser end is reached when its period
// starts: "2026-12" comes before "2026-12-10", which is the byte order.
func claimEarlierEnd(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "" || a <= b:
		return a
	}
	return b
}

func wireWhenKey(w WireWhen) string {
	k := w.Mode + "\x1f" + w.Start
	if w.End != nil {
		k += "\x1f" + w.End.Date + "\x1f" + w.End.Event + "\x1f" + w.End.Ref
	}
	return k
}

// claimWindowAt is the wire window the per-group time reading gives at one session.
func claimWindowAt(r ClaimsReading, f SessionFacts) WireWhen {
	counts, _ := claimCounting(r, f)
	return claimWindowAtWithCounts(r, f, counts)
}

func claimWindowAtWithCounts(r ClaimsReading, f SessionFacts, counts []bool) WireWhen {
	now := f.Now
	w, n := claimTimeChoose(r, sessionPlaceNode(f), counts)
	if w < 0 {
		return WireWhen{Mode: WireModeUnstated}
	}
	if n >= 0 && Valid(&entry.ValidTime{F: r.Groups[n].Group.LastDay()}, TimePoint(strings.TrimSpace(now))) {
		return WireWhen{Mode: WireModeUnstated}
	}
	return wireWhenOf(r.Groups[w].App.Time)
}

// wireWidest is the widest of several windows.
func wireWidest(ws []WireWhen) WireWhen {
	out := WireWhen{Mode: WireModeLimited}
	noStart, noEnd := false, false
	var endDate string
	// Any wins over unstated whatever the order.
	sawUnstated := false
	for _, w := range ws {
		switch w.Mode {
		case WireModeAny:
			return WireWhen{Mode: WireModeAny}
		case WireModeUnstated:
			sawUnstated = true
		}
	}
	if sawUnstated {
		return WireWhen{Mode: WireModeUnstated}
	}
	for _, w := range ws {
		if w.Start == "" {
			noStart = true
		} else if out.Start == "" || w.Start < out.Start {
			out.Start = w.Start
		}
		switch {
		case w.End == nil || w.End.Date == "" || w.End.Event != "":
			noEnd = true
		case w.End.Date > endDate:
			endDate = w.End.Date
		}
	}
	if noStart {
		out.Start = ""
	}
	if !noEnd && endDate != "" {
		out.End = &WireWhenEnd{Date: endDate}
	}
	if out.Start == "" && out.End == nil {
		return WireWhen{Mode: WireModeUnstated}
	}
	return out
}

const (
	claimsUnrelatedPlace = "\x00unrelated"
	// claimsOtherSpace is a space no entry names: a project or task under it
	// shares its name with one the entry knows in another space.
	claimsOtherSpace = "\x00other-space"
)

// claimCandidateSessions lists the places the fold is checked at:
// every said/used place, limit, exclusion and widening (from the groups and
// from the correction log), their ancestors, the same project or task under
// a space no entry names, one unrelated place and the main conversation per
// system.
func claimCandidateSessions(r ClaimsReading, corrections []ClaimsCorrection) []Place {
	seen := map[string]bool{}
	var out []Place
	add := func(p Place) {
		p = cleanPlace(p)
		if normCoord(p.System) == "" {
			return
		}
		k := placeKey(p)
		if !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	withAncestors := func(p Place) {
		add(Place{System: p.System})
		if strings.TrimSpace(p.Space) != "" {
			add(Place{System: p.System, Space: p.Space})
		}
		if strings.TrimSpace(p.Project) != "" {
			add(Place{System: p.System, Project: p.Project})
			add(Place{System: p.System, Space: p.Space, Project: p.Project})
			add(Place{System: p.System, Space: claimsOtherSpace, Project: p.Project})
		}
		if strings.TrimSpace(p.Task) != "" {
			add(p)
			if strings.TrimSpace(p.Space) != "" {
				o := p
				o.Space = claimsOtherSpace
				add(o)
			}
		}
	}
	systems := map[string]bool{SystemPersona: true}
	for _, g := range r.Groups {
		pa := g.App.Place
		for _, set := range [][]Place{pa.UsedAt, pa.LimitedTo, pa.NotApplicableAt, pa.WidenedTo} {
			for _, p := range set {
				withAncestors(p)
				if s := normCoord(p.System); s != "" {
					systems[s] = true
				}
			}
		}
	}
	for _, c := range corrections {
		if c.Event.Place != nil {
			withAncestors(*c.Event.Place)
		}
	}
	for s := range systems {
		add(Place{System: s, Project: claimsUnrelatedPlace})
	}
	sort.SliceStable(out, func(i, j int) bool { return placeKey(out[i]) < placeKey(out[j]) })
	return out
}

var claimCheckActorsList = [5]ActorRole{ActorMain, ActorLeader, ActorWorker, ActorBackground, ""}

func claimSessionsForBuf(p Place, actor ActorRole, now string) ([2]SessionFacts, int) {
	f := SessionFacts{Place: p, Actor: actor, Now: now}
	if wirePlaceEmptyBelowSystem(p) {
		m := f
		m.MainConversation = true
		return [2]SessionFacts{m, f}, 2
	}
	return [2]SessionFacts{f}, 1
}

func claimCheckActors() [5]ActorRole {
	return claimCheckActorsList
}

func claimHasGuaranteedCountingGroup(r ClaimsReading) bool {
	for _, g := range r.Groups {
		pa := g.App.Place
		aa := g.App.Actor
		if pa.ExcludeAll || len(pa.NotApplicableAt) > 0 || aa.ExcludeAll || len(aa.Excluded) > 0 {
			continue
		}
		actorOK := aa.Value != TriLimited
		if !actorOK {
			for _, role := range aa.LimitedTo {
				if isKnownActorRole(role) {
					actorOK = true
					break
				}
			}
		}
		if !actorOK {
			continue
		}
		switch pa.Value {
		case TriUnstated:
			return true
		case TriUnlimited:
			if !r.supersede || len(r.Groups) < 2 {
				return true
			}
		case TriLimited:
			for _, l := range pa.LimitedTo {
				if normCoord(l.System) != "" {
					return true
				}
			}
		}
	}
	return false
}

// foldWhen computes the window at every candidate place the entry is carried
// at (ignoring time) and sends the common one, or the widest with the
// per-place deadlines for the condition sentence. It compresses equivalent
// unique-coordinate UsedAt places and non-explicit actor roles into minimal
// distinguishing sets while preserving exact Deadlines output when windows differ.
func foldWhen(w *WireApplicability, r ClaimsReading, corrections []ClaimsCorrection, now string) {
	foldWhenWithCtx(w, r, corrections, now, func() *claimsEvalCtx { return newClaimsEvalCtx(r) })
}

func foldWhenWithCtx(w *WireApplicability, r ClaimsReading, corrections []ClaimsCorrection, now string, getCtx func() *claimsEvalCtx) {
	hasLimited := false
	hasUnlimited := false
	hasUnstated := false
	for _, g := range r.Groups {
		switch g.App.Time.Value {
		case TriLimited:
			hasLimited = true
		case TriUnlimited:
			hasUnlimited = true
		default:
			hasUnstated = true
		}
	}
	if !hasLimited {
		if !hasUnlimited {
			w.When = WireWhen{Mode: WireModeUnstated}
			return
		}
		if !hasUnstated && claimHasGuaranteedCountingGroup(r) {
			w.When = WireWhen{Mode: WireModeAny}
			return
		}
	}
	ctx := getCtx()
	plan := buildDistinguishingPlacePlan(ctx, corrections, now, nil)
	actors := claimsDistinguishingActors(r)
	var countsBuf []bool
	var resBuf []MatchResult
	coversBuf := make([]bool, len(r.Groups))

	type placeWindows struct {
		places []Place
		whens  []WireWhen
	}
	var results []placeWindows
	keys := map[string]bool{}
	var firstWhen WireWhen
	hasAny := false

	evalPlace := func(p Place, members []Place) {
		var pWhens []WireWhen
		for _, actor := range actors {
			normActor := normalizeSessionActor(actor)
			sbuf, sn := claimSessionsForBuf(p, actor, now)
			for si := 0; si < sn; si++ {
				f := sbuf[si]
				sessNode := sessionPlaceNode(f)
				countsBuf, resBuf = claimCountingPrecomputed(ctx, f, sessNode, normActor, false, false, countsBuf, resBuf)
				shown := false
				for _, c := range countsBuf {
					if c {
						shown = true
						break
					}
				}
				if !shown {
					continue
				}
				ww := claimWindowAtPrecomputed(ctx, f, sessNode, countsBuf, coversBuf)
				if !hasAny {
					firstWhen = ww
					hasAny = true
				}
				keys[wireWhenKey(ww)] = true
				pWhens = append(pWhens, ww)
			}
		}
		if len(pWhens) > 0 {
			results = append(results, placeWindows{places: members, whens: pWhens})
		}
	}

	for i := range plan.anchors {
		evalPlace(plan.anchors[i], plan.anchors[i:i+1])
	}
	for i := range plan.classes {
		evalPlace(plan.classes[i].rep, plan.classes[i].members)
	}
	if !hasAny {
		w.When = WireWhen{Mode: WireModeUnstated}
		return
	}
	if len(keys) == 1 {
		w.When = firstWhen
		return
	}
	ws := make([]WireWhen, 0, len(results))
	for _, rw := range results {
		ws = append(ws, rw.whens...)
	}
	w.When = wireWidest(ws)
	addInexact(w, FoldInexactDeadlines)
	wk := wireWhenKey(w.When)
	type dlEntry struct {
		key string
		dl  WireDeadline
	}
	var dls []dlEntry
	for _, rw := range results {
		for _, ww := range rw.whens {
			if wireWhenKey(ww) == wk {
				continue
			}
			for _, pl := range rw.places {
				dls = append(dls, dlEntry{key: placeKey(pl), dl: WireDeadline{Place: pl, When: ww}})
			}
		}
	}
	sort.SliceStable(dls, func(i, j int) bool { return dls[i].key < dls[j].key })
	seen := map[string]bool{}
	for _, item := range dls {
		k := item.key + "\x1e" + wireWhenKey(item.dl.When)
		if seen[k] {
			continue
		}
		seen[k] = true
		w.Deadlines = append(w.Deadlines, item.dl)
	}
}

// foldWhenFull evaluates the full uncompressed claimCandidateSessions x
// claimCheckActorsList matrix as the offline/parity reference oracle.
func foldWhenFull(w *WireApplicability, r ClaimsReading, corrections []ClaimsCorrection, now string) {
	hasLimited := false
	hasUnlimited := false
	hasUnstated := false
	for _, g := range r.Groups {
		switch g.App.Time.Value {
		case TriLimited:
			hasLimited = true
		case TriUnlimited:
			hasUnlimited = true
		default:
			hasUnstated = true
		}
	}
	if !hasLimited {
		if !hasUnlimited {
			w.When = WireWhen{Mode: WireModeUnstated}
			return
		}
		if !hasUnstated && claimHasGuaranteedCountingGroup(r) {
			w.When = WireWhen{Mode: WireModeAny}
			return
		}
	}
	type at struct {
		place Place
		when  WireWhen
	}
	var all []at
	keys := map[string]bool{}
	ctx := newClaimsEvalCtx(r)
	var countsBuf []bool
	var resBuf []MatchResult
	coversBuf := make([]bool, len(r.Groups))
	for _, p := range claimCandidateSessions(r, corrections) {
		for _, actor := range claimCheckActorsList {
			normActor := normalizeSessionActor(actor)
			sbuf, sn := claimSessionsForBuf(p, actor, now)
			for si := 0; si < sn; si++ {
				f := sbuf[si]
				sessNode := sessionPlaceNode(f)
				countsBuf, resBuf = claimCountingPrecomputed(ctx, f, sessNode, normActor, false, false, countsBuf, resBuf)
				shown := false
				for _, c := range countsBuf {
					if c {
						shown = true
						break
					}
				}
				if !shown {
					continue
				}
				ww := claimWindowAtPrecomputed(ctx, f, sessNode, countsBuf, coversBuf)
				all = append(all, at{p, ww})
				keys[wireWhenKey(ww)] = true
			}
		}
	}
	if len(all) == 0 {
		w.When = WireWhen{Mode: WireModeUnstated}
		return
	}
	if len(keys) == 1 {
		w.When = all[0].when
		return
	}
	ws := make([]WireWhen, 0, len(all))
	for _, a := range all {
		ws = append(ws, a.when)
	}
	w.When = wireWidest(ws)
	addInexact(w, FoldInexactDeadlines)
	wk := wireWhenKey(w.When)
	seen := map[string]bool{}
	for _, a := range all {
		k := placeKey(a.place) + "\x1e" + wireWhenKey(a.when)
		if wireWhenKey(a.when) == wk || seen[k] {
			continue
		}
		seen[k] = true
		w.Deadlines = append(w.Deadlines, WireDeadline{Place: a.place, When: a.when})
	}
}

// claimsShownIgnoringTime: some group counts here before the time reading.
func claimsShownIgnoringTime(r ClaimsReading, f SessionFacts) bool {
	counts, _ := claimCounting(r, f)
	for _, c := range counts {
		if c {
			return true
		}
	}
	return false
}

// WireMatch is the Hub's reading of a folded block at one session, ported
// from the Hub matcher for the self-check: coordinates compared after
// trimming, lower-casing and collapsing inner white space; excluded and
// reincluded resolved by the deepest node of each that covers the session (a
// strictly deeper reincluded node lifts the exclusions, an exclusion wins a
// tie), then a limited place set, executors and the date window. A
// non-system node is read in the session's system; an uncomparable
// coordinate carries. A no-send block carries nowhere.
func WireMatch(w WireApplicability, f SessionFacts) bool {
	return wireMatch(w, f, mainNameSet(nil))
}

// wireMatch is WireMatch with the deployment's main space names (the same
// list the reading uses, see mainNamedDepth).
func wireMatch(w WireApplicability, f SessionFacts, mainNames map[string]bool) bool {
	if w.NoSend {
		return false
	}
	sess := hubSessionNode(f)
	maxExcl, maxReinc := -1, -1
	for _, x := range w.Where.Excluded {
		maxExcl = max(maxExcl, hubCoverDepth(x, f, sess, mainNames))
	}
	for _, n := range w.Where.Reincluded {
		maxReinc = max(maxReinc, hubCoverDepth(n, f, sess, mainNames))
	}
	if maxExcl >= 0 && maxExcl >= maxReinc {
		return false
	}
	if w.Where.Mode == WireModeLimited && len(w.Where.Places) > 0 {
		ok := false
		for _, p := range w.Where.Places {
			switch hubCompare(hubReferenceNode(p, HubSystemPersona), sess) {
			case hubPlaceEqual, hubPlaceAncestor, hubPlaceDescendant, hubPlaceUnknown:
				ok = true
			}
		}
		if !ok {
			return false
		}
	}
	if w.Who.Mode == WireModeLimited && len(w.Who.Executors) > 0 {
		role := hubCoord(string(f.Actor))
		switch role {
		case "main", "leader", "worker", "background":
			in := false
			for _, e := range w.Who.Executors {
				if e == role {
					in = true
				}
			}
			if !in {
				return false
			}
		}
	}
	if w.When.Mode == WireModeLimited {
		vt := &entry.ValidTime{F: w.When.Start}
		if w.When.End != nil {
			vt.T = w.When.End.Date
		}
		if !Valid(vt, TimePoint(strings.TrimSpace(f.Now))) {
			return false
		}
	}
	return true
}

// WireCite is the Hub's citation-tail reading of a folded block at one
// session: a tail is added only when the entry is carried, where.mode is
// unstated, where.places is non-empty, and no node in where.places covers
// the session (equal or ancestor).
func WireCite(w WireApplicability, f SessionFacts) bool {
	return wireCite(w, f, mainNameSet(nil))
}

// wireCite is WireCite with the deployment's main space names.
func wireCite(w WireApplicability, f SessionFacts, mainNames map[string]bool) bool {
	if !wireMatch(w, f, mainNames) {
		return false
	}
	return wireWhereCite(w.Where, f)
}

func wireWhereCite(where WireWhere, f SessionFacts) bool {
	if where.Mode != WireModeUnstated || len(where.Places) == 0 {
		return false
	}
	sess := hubSessionNode(f)
	for _, p := range where.Places {
		switch hubCompare(hubReferenceNode(p, HubSystemPersona), sess) {
		case hubPlaceEqual, hubPlaceAncestor:
			return false
		}
	}
	return true
}

// Place geometry of the Hub matcher (ported for WireMatch only).
const (
	hubPlaceUnknown = iota
	hubPlaceConflict
	hubPlaceEqual
	hubPlaceAncestor
	hubPlaceDescendant
)

type hubNode struct {
	coords        [4]string
	root          bool
	unlocated     bool
	systemUnknown bool
}

func hubCoord(s string) string {
	return normCoord(s)
}

func hubSessionNode(f SessionFacts) hubNode {
	sys := hubCoord(f.Place.System)
	if sys == SystemPersona {
		sys = HubSystemPersona
	}
	n := hubNode{coords: [4]string{sys, hubCoord(f.Place.Space), hubCoord(f.Place.Project), hubCoord(f.Place.Task)}}
	if sys == "" {
		n.systemUnknown = true
		return n
	}
	if f.MainConversation {
		n.root = true
		n.coords = [4]string{sys, "", "", ""}
		return n
	}
	if n.coords[1] == "" && n.coords[2] == "" && n.coords[3] == "" {
		n.unlocated = true
	}
	return n
}

func hubReferenceNode(p WirePlace, currentSystem string) hubNode {
	n := hubNode{}
	id := hubCoord(p.ID)
	switch p.Kind {
	case WirePlaceSystem:
		n.coords[0] = id
		n.root = true
	case WirePlaceSpace:
		n.coords = [4]string{currentSystem, id, "", ""}
	case WirePlaceProject:
		n.coords = [4]string{currentSystem, "", id, ""}
	case WirePlaceTask:
		n.coords = [4]string{currentSystem, "", "", id}
	default:
		n.systemUnknown = true
	}
	if n.coords[0] == "" {
		n.systemUnknown = true
	}
	return n
}

// hubCoverDepth is how specifically a node covers the session: 0 (system)
// to 3 (task), or -1 when it does not. The main conversation is the system
// root: only a same-system node or a node naming the main space or the
// session's own space or task covers it.
func hubCoverDepth(n WirePlace, f SessionFacts, sess hubNode, mainNames map[string]bool) int {
	if f.MainConversation {
		if n.Kind == WirePlaceSystem {
			if sys := sess.coords[0]; sys != "" && hubCoord(n.ID) == sys {
				return 0
			}
			return -1
		}
		// A node below the system root belongs to this system: it never
		// names the main conversation of another system.
		if sess.coords[0] != HubSystemPersona {
			return -1
		}
		switch n.Kind {
		case WirePlaceSpace:
			return mainNamedDepth(1, n.ID, f, mainNames)
		case WirePlaceTask:
			return mainNamedDepth(3, n.ID, f, mainNames)
		}
		return -1
	}
	// A node below the system root belongs to this system, whatever system
	// the session is in.
	rn := hubReferenceNode(n, HubSystemPersona)
	switch hubCompare(rn, sess) {
	case hubPlaceEqual, hubPlaceAncestor:
		return hubFinest(rn.coords)
	}
	return -1
}

// mainNamedDepth is how specifically a node one level name covers the main
// conversation, which is the system root: a space named as a main space (the
// deployment's list) or as the session's own space covers it at depth 1, the
// session's own task at depth 3; anything else does not (-1). An explicit
// exclusion of the main space therefore hides the entry from the main
// conversation, as on the Hub. The reading and the Hub simulation both use it.
func mainNamedDepth(level int, id string, f SessionFacts, mainNames map[string]bool) int {
	if !f.MainConversation {
		return -1
	}
	id = hubCoord(id)
	if id == "" {
		return -1
	}
	switch level {
	case 1:
		if mainNames[id] {
			return 1
		}
		if space := hubCoord(f.Place.Space); space != "" && id == space {
			return 1
		}
	case 3:
		if task := hubCoord(f.Place.Task); task != "" && id == task {
			return 3
		}
	}
	return -1
}

// mainNameSet is the normalized main space name list (["main"] when none is
// given), from the same source as ApplicabilityInput.MainSpaceNames.
func mainNameSet(names []string) map[string]bool {
	out := map[string]bool{}
	for n := range mainSpaceNameSet(names) {
		out[hubCoord(n)] = true
	}
	return out
}

// claimPlaceMainDepth places a reading Place against the main conversation:
// only a node in the session's system whose finest level is a space or a task
// can name it.
func claimPlaceMainDepth(p Place, f SessionFacts, mainNames map[string]bool) int {
	c := placeCoords(p)
	sys := hubCoord(f.Place.System)
	if c[0] == "" || sys == "" || c[0] != sys {
		return -1
	}
	switch {
	case c[3] != "":
		return mainNamedDepth(3, c[3], f, mainNames)
	case c[2] != "":
		return -1
	case c[1] != "":
		return mainNamedDepth(1, c[1], f, mainNames)
	}
	return -1
}

// claimMainNamedExcluded reports whether a group's exclusions name the main
// conversation more specifically than its widenings do (nearest wins, an
// exclusion wins a tie).
func claimMainNamedExcluded(pa PlaceApplicability, f SessionFacts, mainNames map[string]bool) bool {
	if !f.MainConversation {
		return false
	}
	maxExcl, maxReinc := -1, -1
	for _, x := range pa.NotApplicableAt {
		maxExcl = max(maxExcl, claimPlaceMainDepth(x, f, mainNames))
	}
	if maxExcl < 0 {
		return false
	}
	for _, w := range pa.WidenedTo {
		maxReinc = max(maxReinc, claimPlaceMainDepth(w, f, mainNames))
	}
	return maxExcl >= maxReinc
}

// claimReadingMainNames is the main space name list the reading was made with.
func claimReadingMainNames(r ClaimsReading) map[string]bool {
	var names []string
	for _, g := range r.Groups {
		names = append(names, g.Input.MainSpaceNames...)
	}
	return mainNameSet(names)
}

func hubCompare(a, b hubNode) int {
	if a.systemUnknown || b.systemUnknown {
		return hubPlaceUnknown
	}
	if a.coords[0] != b.coords[0] {
		return hubPlaceConflict
	}
	switch {
	case a.root && b.root:
		return hubPlaceEqual
	case a.root:
		return hubPlaceAncestor
	case b.root:
		return hubPlaceDescendant
	case a.unlocated || b.unlocated:
		return hubPlaceUnknown
	}
	for i := 1; i <= 3; i++ {
		if a.coords[i] != "" && b.coords[i] != "" && a.coords[i] != b.coords[i] {
			return hubPlaceConflict
		}
	}
	la, lb := hubFinest(a.coords), hubFinest(b.coords)
	if la == 0 || lb == 0 {
		return hubPlaceUnknown
	}
	aCoversB := la <= lb && b.coords[la] == a.coords[la]
	bCoversA := lb <= la && a.coords[lb] == b.coords[lb]
	switch {
	case aCoversB && bCoversA:
		return hubPlaceEqual
	case aCoversB:
		return hubPlaceAncestor
	case bCoversA:
		return hubPlaceDescendant
	}
	return hubPlaceUnknown
}

func hubFinest(c [4]string) int {
	for i := 3; i >= 1; i-- {
		if c[i] != "" {
			return i
		}
	}
	return 0
}

type liveWireFacts struct {
	anyUnstated         bool
	allPlaceKeys        map[string]bool
	externalUsedSystems map[string]bool
}

func computeLiveWireFacts(live ClaimsReading) liveWireFacts {
	f := liveWireFacts{
		allPlaceKeys:        map[string]bool{},
		externalUsedSystems: map[string]bool{},
	}
	for _, g := range live.Groups {
		a := g.App
		switch {
		case a.Place.Value == TriUnlimited:
		case a.Place.Value == TriLimited && claimGroupSystemUnknown(a):
			f.anyUnstated = true
		case a.Place.Value == TriLimited:
			for _, l := range a.Place.LimitedTo {
				if sys := normCoord(l.System); sys != "" && sys != SystemPersona && !wirePlaceEmptyBelowSystem(l) {
					f.externalUsedSystems[sys] = true
				}
				if n, _, ok := wireLimitNode(l); ok {
					f.allPlaceKeys[wirePlaceKey(n)] = true
				}
			}
		default:
			f.anyUnstated = true
		}
		if a.Place.Value == TriUnstated || (a.Place.Value == TriLimited && claimGroupSystemUnknown(a)) {
			mainRoots := mainRootSystemSet(a.Place.MainRootSystems)
			for _, u := range a.Place.UsedAt {
				if sys := normCoord(u.System); sys != "" && sys != SystemPersona && (!wirePlaceEmptyBelowSystem(u) || !mainRoots[sys]) {
					f.externalUsedSystems[sys] = true
				}
				if n, ok := wireUsedNodeFn(u, mainRoots); ok {
					f.allPlaceKeys[wirePlaceKey(n)] = true
				}
			}
		}
	}
	return f
}

// claimLiveOriginsAllUnrepresentable reports whether no live group carries a
// place fact that can be projected onto a wire place node. It inspects the
// reading's own place facts directly (usedPlaceNode and LimitedTo) without
// calling wireUsedNode or wireLimitNode, so a projection bug that drops a
// valid origin is caught rather than excused.
func claimLiveOriginsAllUnrepresentable(live ClaimsReading) bool {
	if len(live.Groups) == 0 {
		return false
	}
	for _, g := range live.Groups {
		a := g.App
		if a.Place.Value == TriUnlimited {
			return false
		}
		if a.Place.Value == TriLimited && !claimGroupSystemUnknown(a) {
			for _, l := range a.Place.LimitedTo {
				if normCoord(l.System) != "" {
					return false
				}
			}
		}
		if a.Place.Value == TriUnstated || (a.Place.Value == TriLimited && claimGroupSystemUnknown(a)) {
			mainRoots := mainRootSystemSet(a.Place.MainRootSystems)
			for _, u := range a.Place.UsedAt {
				un := usedPlaceNode(u, mainRoots)
				if un.kind == placeKindSystemUnknown {
					continue
				}
				if un.kind == placeKindUnlocated && un.coords[0] == SystemPersona {
					continue
				}
				return false
			}
		}
	}
	return true
}

// wireNodeCoversSession reports whether wire node n equals or is an ancestor
// of hub session node sess under the Hub's provenance comparison.
func wireNodeCoversSession(n WirePlace, sess hubNode) bool {
	switch hubCompare(hubReferenceNode(n, HubSystemPersona), sess) {
	case hubPlaceEqual, hubPlaceAncestor:
		return true
	}
	return false
}

// wireWhereTruncated reports whether where.Places holds a full wireMaxPlaces
// slice of distinct valid projected places while more than wireMaxPlaces
// distinct places exist across live groups. A duplicate-padded or tampered
// slice does not qualify.
func wireWhereTruncated(where WireWhere, facts liveWireFacts) bool {
	if len(facts.allPlaceKeys) <= wireMaxPlaces || len(where.Places) != wireMaxPlaces {
		return false
	}
	seen := make(map[string]bool, len(where.Places))
	for _, n := range where.Places {
		k := wirePlaceKey(n)
		if seen[k] || !facts.allPlaceKeys[k] {
			return false
		}
		seen[k] = true
	}
	return true
}

// claimGroupTruncatedCover reports whether group g projects to a wire place
// node that covers hubSess, so its omission from a full-cap where.Places slice
// accounts for the extra citation tail via truncation.
func claimGroupTruncatedCover(g ClaimGroupReading, hubSess hubNode) bool {
	a := g.App
	if a.Place.Value == TriLimited && !claimGroupSystemUnknown(a) {
		for _, l := range a.Place.LimitedTo {
			if n, _, ok := wireLimitNode(l); ok && wireNodeCoversSession(n, hubSess) {
				return true
			}
		}
		return false
	}
	if a.Place.Value == TriUnstated || (a.Place.Value == TriLimited && claimGroupSystemUnknown(a)) {
		mainRoots := mainRootSystemSet(a.Place.MainRootSystems)
		for _, u := range a.Place.UsedAt {
			if n, ok := wireUsedNodeFn(u, mainRoots); ok && wireNodeCoversSession(n, hubSess) {
				return true
			}
		}
	}
	return false
}

// claimSelfCheckPlaces returns claimCandidateSessions plus each place named
// directly in w.Where.Places so a spurious provenance node not present in the
// reading is still exercised by the self-check.
func claimSelfCheckPlaces(r ClaimsReading, corrections []ClaimsCorrection, w WireApplicability) []Place {
	base := claimCandidateSessions(r, corrections)
	seen := make(map[string]bool, len(base)+len(w.Where.Places))
	for _, p := range base {
		seen[placeKey(p)] = true
	}
	out := append([]Place{}, base...)
	for _, n := range w.Where.Places {
		p := cleanPlace(wireNodePlace(n))
		if normCoord(p.System) == "" {
			continue
		}
		k := placeKey(p)
		if !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	return out
}

// wirePlaceMatchesUnspaced reports whether any project or task node in places
// covers f (distinguishing a same-name project/task across spaces from a
// spurious system node or mode flip).
func wirePlaceMatchesUnspaced(places []WirePlace, f SessionFacts) bool {
	sess := hubSessionNode(f)
	for _, n := range places {
		if n.Kind != WirePlaceProject && n.Kind != WirePlaceTask {
			continue
		}
		if wireNodeCoversSession(n, sess) {
			return true
		}
	}
	return false
}

func wirePlacesHasSystem(places []WirePlace, sysID string) bool {
	for _, n := range places {
		if n.Kind == WirePlaceSystem && hubCoord(n.ID) == sysID {
			return true
		}
	}
	return false
}

// wireGroupSuppressesAt reports whether group g, if active on the wire, would
// legitimately suppress a citation tail at f under where.
func wireGroupSuppressesAt(g ClaimGroupReading, where WireWhere, f SessionFacts) bool {
	a := g.App
	if where.Mode == WireModeAny {
		return a.Place.Value == TriUnlimited
	}
	if where.Mode != WireModeUnstated {
		return false
	}
	inPlaces := make(map[string]bool, len(where.Places))
	for _, n := range where.Places {
		inPlaces[wirePlaceKey(n)] = true
	}
	sess := hubSessionNode(f)
	covers := func(n WirePlace) bool {
		return inPlaces[wirePlaceKey(n)] && wireNodeCoversSession(n, sess)
	}
	if a.Place.Value == TriLimited && !claimGroupSystemUnknown(a) {
		for _, l := range a.Place.LimitedTo {
			if n, _, ok := wireLimitNode(l); ok && covers(n) {
				return true
			}
		}
	}
	if a.Place.Value == TriUnstated || (a.Place.Value == TriLimited && claimGroupSystemUnknown(a)) {
		mainRoots := mainRootSystemSet(a.Place.MainRootSystems)
		for _, u := range a.Place.UsedAt {
			if n, ok := wireUsedNodeFn(u, mainRoots); ok && covers(n) {
				return true
			}
		}
	}
	return false
}

// claimSuppressIsActorPlaceCoupled reports whether a suppressing group failed
// to win at f because of actor-place coupling (either hidden by actor mismatch
// or losing claimResultBetter on the actor-unverified dimension with a
// distinct actor key from the winning group). Pure place-dimension unverified
// losses stay out of this category and fall into the generic cite-differs
// bucket.
func claimSuppressIsActorPlaceCoupled(counted bool, app Applicability, res MatchResult, hasBest bool, bestActorKey string, bestRes MatchResult) bool {
	if hasBest && claimActorKey(app) == bestActorKey {
		return false
	}
	if counted {
		return res.ActorUnverified && !bestRes.ActorUnverified
	}
	return !res.Shown && res.Reason == HideActorMismatch
}

// claimMissingCiteInexact checks whether a missing citation tail on the wire
// (wantCite && !gotCite) is accounted for by a structural wire limitation.
func claimMissingCiteInexact(w *WireApplicability, r, live ClaimsReading, facts liveWireFacts, p Place, f SessionFacts, otherSpace bool) (string, bool) {
	if otherSpace && w.Where.Mode == WireModeUnstated && wirePlaceMatchesUnspaced(w.Where.Places, f) {
		fNoSpace := f
		fNoSpace.Place.Space = ""
		if resNoSpace := MatchClaims(r, fNoSpace); resNoSpace.Shown && !resNoSpace.Cite {
			return FoldInexactCiteNodeWithoutSpace, true
		}
	}
	if sys := normCoord(p.System); sys != SystemPersona && w.Where.Mode == WireModeUnstated &&
		facts.externalUsedSystems[sys] && wirePlacesHasSystem(w.Where.Places, wireSystemID(sys)) {
		return FoldInexactExternalInner, true
	}
	if w.Where.Mode == WireModeUnstated && len(w.Where.Places) == 0 && claimLiveOriginsAllUnrepresentable(live) {
		return "", true
	}
	// A live group that did not win at f -- either because it did not count
	// (different actor, superseded, member/reading exclusion) or because it
	// counted in a worse unverified tier than the winner under
	// claimResultBetter -- shares the single wire where block and may suppress
	// the tail here. Same-tier counting groups are skipped.
	bestIdx, bestRes, _, counts, results := claimWinningGroup(r, f)
	bestUnverified := claimResultUnverified(bestRes)
	var bestActorKey string
	if bestIdx >= 0 {
		bestActorKey = claimActorKey(r.Groups[bestIdx].App)
	}
	matched := false
	for i, g := range r.Groups {
		if !claimGroupLive(g) {
			continue
		}
		if counts[i] && claimResultUnverified(results[i]) <= bestUnverified {
			continue
		}
		if !wireGroupSuppressesAt(g, w.Where, f) {
			continue
		}
		matched = true
		if claimSuppressIsActorPlaceCoupled(counts[i], g.App, results[i], bestIdx >= 0, bestActorKey, bestRes) {
			return FoldInexactActorPlace, true
		}
	}
	if matched {
		return "", true
	}
	return "", false
}

// claimExtraCiteInexact checks whether an extra citation tail on the wire
// (!wantCite && gotCite) is accounted for by a structural wire limitation:
// every counting group that produced Cite=false at f must be explained.
func claimExtraCiteInexact(w *WireApplicability, live ClaimsReading, facts liveWireFacts, f SessionFacts) (string, bool) {
	if w.Where.Mode != WireModeUnstated {
		return "", false
	}
	truncated := wireWhereTruncated(w.Where, facts)
	sess := sessionPlaceNode(f)
	hubSess := hubSessionNode(f)
	counts, results := claimCounting(live, f)
	foundNoCite := false
	usedTruncated := false
	usedSysUnknown := false
	for i, g := range live.Groups {
		if !counts[i] || results[i].Cite {
			continue
		}
		foundNoCite = true
		a := g.App
		switch a.Place.Value {
		case TriUnlimited:
			return "", false
		case TriLimited:
			if claimGroupSystemUnknown(a) {
				if citationEvidencedHere(a.Place, sess) {
					if truncated && claimGroupTruncatedCover(g, hubSess) {
						usedTruncated = true
						continue
					}
					return "", false
				}
				usedSysUnknown = true
				continue
			}
			if truncated && claimGroupTruncatedCover(g, hubSess) {
				usedTruncated = true
				continue
			}
			if !facts.anyUnstated && !truncated {
				return "", false
			}
			for _, l := range a.Place.LimitedTo {
				if placeCovers(explicitPlaceNode(l), sess) {
					return "", false
				}
			}
		case TriUnstated:
			if truncated && claimGroupTruncatedCover(g, hubSess) {
				usedTruncated = true
				continue
			}
			if len(a.Citations) == 0 && len(a.Place.UsedAt) == 0 {
				continue
			}
			return "", false
		}
	}
	if !foundNoCite {
		return "", false
	}
	if usedTruncated {
		return FoldInexactTooManyPlaces, true
	}
	if usedSysUnknown {
		return FoldInexactSystemUnknown, true
	}
	return "", true
}

var defaultWireUsedNodePtr = reflect.ValueOf(wireUsedNode).Pointer()

func isDefaultWireUsedNodeFn() bool {
	return wireUsedNodeFn != nil && reflect.ValueOf(wireUsedNodeFn).Pointer() == defaultWireUsedNodePtr
}

// claimsFoldSelfCheck compares the fold with the per-group reading at every
// candidate session (both carry/hide and citation tail) and runs the hard
// static checks.
func claimsFoldSelfCheck(w *WireApplicability, r ClaimsReading, corrections []ClaimsCorrection, now string) {
	if c := claimsSelfCheckFullCounter.Load(); c != nil {
		c.Add(1)
	}
	// The static checks look at the groups the fold folded (excluded-
	// everywhere groups left out); the per-session check reads every group.
	live := claimLiveGroups(r)
	mainNames := claimReadingMainNames(r)
	if w.Where.Mode == WireModeLimited {
		for _, n := range w.Where.Places {
			nn := explicitPlaceNode(wireNodePlace(n))
			on := false
			for _, g := range live.Groups {
				if g.App.Place.Value != TriLimited {
					continue
				}
				for _, l := range g.App.Place.LimitedTo {
					if placeSameLine(explicitPlaceNode(l), nn) {
						on = true
					}
				}
			}
			if !on {
				addViolation(w, FoldViolationOffLine)
			}
		}
	}
	for _, n := range w.ReadingExcluded {
		if claimDirectCarryAt(live, wireNodePlace(n)) != directCarryNone {
			addViolation(w, FoldViolationReadingDirect)
		}
	}
	wider := false
	citeInexact := false
	facts := computeLiveWireFacts(live)
	evalReading := r
	if evalReading.NoGroupReason == NoGroupUnstated && len(evalReading.Groups) == 0 {
		evalReading.Groups = []ClaimGroupReading{syntheticUnstatedGroup(ClaimsContext{ID: evalReading.ID})}
	}
	ctx := newClaimsEvalCtx(evalReading)
	pw := newPrecomputedWire(*w)
	var countsBuf []bool
	var resBuf []MatchResult
	coversBuf := make([]bool, len(evalReading.Groups))
	for _, p := range claimSelfCheckPlaces(r, corrections, *w) {
		otherSpace := normCoord(p.Space) == claimsOtherSpace
		for _, a := range claimCheckActorsList {
			normActor := normalizeSessionActor(a)
			sbuf, sn := claimSessionsForBuf(p, a, now)
			for si := 0; si < sn; si++ {
				f := sbuf[si]
				hubSess := hubSessionNode(f)
				got := wireMatchPrecomputed(&pw, f, hubSess, mainNames, false)
				sessNode := sessionPlaceNode(f)
				var wantRes MatchResult
				wantRes, countsBuf, resBuf = matchClaimsPrecomputed(ctx, f, sessNode, normActor, true, countsBuf, resBuf, coversBuf)
				want := wantRes.Shown
				switch {
				case got == want:
					if !got {
						continue
					}
					gotCite := wireWhereCitePrecomputed(&pw, hubSess)
					wantCite := wantRes.Cite
					switch {
					case gotCite == wantCite:
					case wantCite:
						if reason, ok := claimMissingCiteInexact(w, r, live, facts, p, f, otherSpace); ok {
							if reason != "" {
								addInexact(w, reason)
							} else {
								citeInexact = true
							}
						} else {
							addViolation(w, FoldViolationCiteMismatch)
						}
					default:
						if reason, ok := claimExtraCiteInexact(w, live, facts, f); ok {
							if reason != "" {
								addInexact(w, reason)
							} else {
								citeInexact = true
							}
						} else {
							addViolation(w, FoldViolationCiteMismatch)
						}
					}
				case otherSpace && (!want || wireMatchPrecomputed(&pw, f, hubSess, mainNames, true)):
					// The wire names a project or task without its space: a
					// same-name one in another space reads like it. Only the
					// place exclusion is excused; a time or role narrowing at
					// the same session stays a violation.
					addInexact(w, FoldInexactSameNameProject)
				case want:
					addViolation(w, FoldViolationNarrower)
				default:
					wider = true
				}
			}
		}
	}
	if wider && len(w.Inexact) == 0 {
		addInexact(w, FoldInexactWider)
	}
	if citeInexact && len(w.Inexact) == 0 {
		addInexact(w, FoldInexactCiteDiffers)
	}
}
