package settle

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// ErrHubSystemMismatch is returned by CheckHubSystemMapping and
// FoldForWireForHub when a Hub reports a non-empty current system id that does
// not match HubSystemPersona ("persona").
var ErrHubSystemMismatch = errors.New("hub system id does not match persona")

// CheckHubSystemMapping verifies that the Hub's reported current system id
// matches HubSystemPersona. An empty hubSystemID indicates the Hub did not
// advertise a system id and passes conservatively; any non-empty mismatched id
// returns ErrHubSystemMismatch.
func CheckHubSystemMapping(hubSystemID string) error {
	s := strings.ToLower(strings.TrimSpace(hubSystemID))
	if s == "" || s == HubSystemPersona {
		return nil
	}
	return fmt.Errorf("%w: got %q, want %q", ErrHubSystemMismatch, hubSystemID, HubSystemPersona)
}

// FoldForWireForHub validates the Hub system mapping before folding r via
// FoldForWire. If CheckHubSystemMapping fails, it returns a NoSend result and
// the mismatch error so no mis-addressed wire block is ever emitted.
// hubReincluded must come from an explicit Hub capability (default false;
// callers never infer it from Hub version or build numbers).
func FoldForWireForHub(
	r ClaimsReading,
	corrections []ClaimsCorrection,
	now string,
	hubReincluded bool,
	hubSystemID string,
) (WireApplicability, error) {
	if err := CheckHubSystemMapping(hubSystemID); err != nil {
		return WireApplicability{NoSend: true}, err
	}
	return FoldForWire(r, corrections, now, hubReincluded), nil
}

// NormalizeMainSpaceNames returns the sorted, normalized main space name list
// from the same source used by ComputeApplicability and MatchClaims (["main"]
// when names is empty). Callers across packages share this single helper so
// main-conversation origin detection and wire projection never diverge.
func NormalizeMainSpaceNames(names []string) []string {
	set := mainNameSet(names)
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// KnownProjectsFromKB projects the knowledge-base projects' ids, names, and
// aliases into the flat KnownProjects list accepted by ClaimsContext and
// ApplicabilityInput. Production service paths, curate, and offline audits
// share this single helper so project scope resolution never diverges.
func KnownProjectsFromKB(projects []entry.KBProject) []string {
	if len(projects) == 0 {
		return nil
	}
	var out []string
	for _, p := range projects {
		for _, n := range append([]string{p.ID, p.Name}, p.Aliases...) {
			if n = strings.TrimSpace(n); n != "" {
				out = append(out, n)
			}
		}
	}
	return out
}

// EntryIsMemberContainer reports whether e is a class or abstract entry read
// through its live members rather than its own entry-level fields.
func EntryIsMemberContainer(e *entry.Entry) bool {
	return e != nil && (e.Grain == entry.Class || e.Grain == entry.Abstract) && len(e.Members) > 0
}

// ContractTopEntries prunes any entry in tops that is already reachable as a
// descendant of a retained class/abstract container in tops within
// claimsMemberMaxDepth (with path-scoped cycle detection and merge-chain
// resolution). Entries beyond claimsMemberMaxDepth from retained roots are
// preserved so deep chains are never over-pruned.
func ContractTopEntries(tops []*entry.Entry, lookup func(string) *entry.Entry) []*entry.Entry {
	return ContractTopEntriesWithHotLookup(tops, lookup, nil)
}

// ContractTopEntriesWithHotLookup is ContractTopEntries with an optional
// hot-tier-only lookup paired with MemberSummary.ColdClaims so containers with
// ready ColdClaims projections never touch cold segment files.
func ContractTopEntriesWithHotLookup(tops []*entry.Entry, lookup, hotLookup func(string) *entry.Entry) []*entry.Entry {
	return ContractTopEntriesWithMemberSummary(tops, lookup, hotLookup, nil)
}

// ContractTopEntriesWithMemberSummary is ContractTopEntriesWithHotLookup with an optional
// memberSummaryOf resolver for lazy MemberSummary states.
func ContractTopEntriesWithMemberSummary(
	tops []*entry.Entry,
	lookup, hotLookup func(string) *entry.Entry,
	memberSummaryOf func(*entry.Entry) *entry.MemberSummary,
) []*entry.Entry {
	msOf := func(e *entry.Entry) *entry.MemberSummary {
		if e == nil {
			return nil
		}
		if memberSummaryOf != nil {
			return memberSummaryOf(e)
		}
		return e.MemberSummary
	}
	if len(tops) < 2 {
		return tops
	}
	topByID := make(map[string]*entry.Entry, len(tops))
	uniq := make([]*entry.Entry, 0, len(tops))
	seenTop := make(map[string]bool, len(tops))
	for _, e := range tops {
		if e == nil {
			continue
		}
		id := strings.TrimSpace(e.ID)
		if id != "" {
			if seenTop[id] {
				continue
			}
			seenTop[id] = true
			topByID[id] = e
		}
		uniq = append(uniq, e)
	}
	if len(uniq) < 2 {
		if len(uniq) == 0 {
			return tops
		}
		return uniq
	}
	rawCache := make(map[string]*entry.Entry, len(uniq))
	resolveRaw := func(id string) *entry.Entry {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		if e, ok := rawCache[id]; ok {
			return e
		}
		var e *entry.Entry
		if lookup != nil {
			e = lookup(id)
		}
		if e == nil {
			e = topByID[id]
		}
		rawCache[id] = e
		return e
	}
	liveCache := make(map[string]*entry.Entry, len(uniq))
	resolveLive := func(id string) *entry.Entry {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		if e, ok := liveCache[id]; ok {
			return e
		}
		e := resolveRaw(id)
		var out *entry.Entry
		if e != nil {
			if e.Live() {
				out = e
			} else if resolved, ok := ResolveEntryMergeChain(e, resolveRaw); ok && resolved != nil && resolved.Live() {
				out = resolved
			}
		}
		liveCache[id] = out
		return out
	}
	resolveHotRaw := func(id string) *entry.Entry {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		if hotLookup != nil {
			if e := hotLookup(id); e != nil {
				return e
			}
		}
		return topByID[id]
	}

	type topDescKey struct {
		id    string
		depth int
	}
	descMemo := map[topDescKey]map[string]bool{}

	desc := make([]map[string]bool, len(uniq))
	for i, root := range uniq {
		if !EntryIsMemberContainer(root) {
			continue
		}
		rootID := strings.TrimSpace(root.ID)
		found := make(map[string]bool)
		pathVisited := map[string]bool{}
		if rootID != "" {
			pathVisited[rootID] = true
		}
		var walk func(cur *entry.Entry, depth int) (map[string]bool, bool)
		var walkCold func(cm *entry.ColdClaimMember, depth int, localFound map[string]bool) bool
		walkLiveChild := func(child *entry.Entry, depth int, localFound map[string]bool) bool {
			if child == nil {
				return false
			}
			cid := strings.TrimSpace(child.ID)
			if cid == "" {
				return false
			}
			if pathVisited[cid] {
				return true
			}
			found[cid] = true
			localFound[cid] = true
			if EntryIsMemberContainer(child) && depth < claimsMemberMaxDepth {
				pathVisited[cid] = true
				subFound, subCycle := walk(child, depth)
				delete(pathVisited, cid)
				for sid := range subFound {
					localFound[sid] = true
				}
				return subCycle
			}
			return false
		}
		walkCold = func(cm *entry.ColdClaimMember, depth int, localFound map[string]bool) bool {
			if cm == nil || cm.Dead {
				return false
			}
			if cm.CycleRef {
				return true
			}
			if cm.HotRefID != "" {
				var child *entry.Entry
				if hotLookup != nil {
					if he := resolveHotRaw(cm.HotRefID); he != nil {
						if he.Live() {
							child = he
						} else if res, ok, inHot := resolveHotMergeChain(he, resolveHotRaw); inHot {
							if ok && res != nil && res.Live() {
								child = res
							}
						} else {
							child = resolveLive(cm.HotRefID)
						}
					}
				} else {
					child = resolveLive(cm.HotRefID)
				}
				return walkLiveChild(child, depth, localFound)
			}
			if hotLookup != nil && cm.ID != "" {
				if he := resolveHotRaw(cm.ID); he != nil {
					var child *entry.Entry
					if he.Live() {
						child = he
					} else if res, ok, inHot := resolveHotMergeChain(he, resolveHotRaw); inHot {
						if ok && res != nil && res.Live() {
							child = res
						}
					} else {
						child = resolveLive(cm.ID)
					}
					return walkLiveChild(child, depth, localFound)
				}
			}
			cid := strings.TrimSpace(cm.ID)
			if cid == "" {
				return false
			}
			if pathVisited[cid] {
				return true
			}
			found[cid] = true
			localFound[cid] = true
			cycleHit := false
			if cm.Container && depth < claimsMemberMaxDepth {
				pathVisited[cid] = true
				for k := range cm.Members {
					if walkCold(&cm.Members[k], depth+1, localFound) {
						cycleHit = true
					}
				}
				delete(pathVisited, cid)
			}
			return cycleHit
		}
		walk = func(cur *entry.Entry, depth int) (map[string]bool, bool) {
			if depth >= claimsMemberMaxDepth || cur == nil || !EntryIsMemberContainer(cur) {
				return nil, false
			}
			curID := strings.TrimSpace(cur.ID)
			var mkey topDescKey
			if curID != "" {
				mkey = topDescKey{id: curID, depth: depth}
				if cached, ok := descMemo[mkey]; ok {
					conflict := false
					for pid := range pathVisited {
						if pid != curID && cached[pid] {
							conflict = true
							break
						}
					}
					if !conflict {
						for id := range cached {
							found[id] = true
						}
						return cached, false
					}
				}
			}
			localFound := make(map[string]bool)
			cycleHit := false
			seenSibling := map[string]bool{}
			if curID != "" {
				seenSibling[curID] = true
			}
			curMS := msOf(cur)
			useColdSummary := curMS.ColdClaimsReady()
			var coldByRef map[string]*entry.ColdClaimMember
			if useColdSummary && len(curMS.ColdClaims) > 8 {
				coldByRef = make(map[string]*entry.ColdClaimMember, len(curMS.ColdClaims))
				for k := range curMS.ColdClaims {
					if ref := curMS.ColdClaims[k].MemberRefID(); ref != "" {
						coldByRef[ref] = &curMS.ColdClaims[k]
					}
				}
			}
			findCold := func(ref string) *entry.ColdClaimMember {
				if coldByRef != nil {
					return coldByRef[ref]
				}
				return curMS.ColdClaimByRef(ref)
			}
			for _, rawID := range cur.Members {
				mid := strings.TrimSpace(rawID)
				if mid == "" || seenSibling[mid] {
					continue
				}
				seenSibling[mid] = true
				if useColdSummary {
					if hotLookup != nil {
						if he := resolveHotRaw(mid); he != nil {
							if he.Live() {
								if walkLiveChild(he, depth+1, localFound) {
									cycleHit = true
								}
								continue
							}
							if res, ok, inHot := resolveHotMergeChain(he, resolveHotRaw); inHot {
								if ok && res != nil && res.Live() {
									if walkLiveChild(res, depth+1, localFound) {
										cycleHit = true
									}
								}
								continue
							}
							if cm := findCold(mid); cm != nil {
								if walkCold(cm, depth+1, localFound) {
									cycleHit = true
								}
								continue
							}
							if walkLiveChild(resolveLive(mid), depth+1, localFound) {
								cycleHit = true
							}
							continue
						}
						if cm := findCold(mid); cm != nil {
							if walkCold(cm, depth+1, localFound) {
								cycleHit = true
							}
						}
						continue
					}
					if cm := findCold(mid); cm != nil {
						if walkCold(cm, depth+1, localFound) {
							cycleHit = true
						}
						continue
					}
				}
				if walkLiveChild(resolveLive(mid), depth+1, localFound) {
					cycleHit = true
				}
			}
			if curID != "" && !cycleHit {
				descMemo[mkey] = localFound
			}
			return localFound, cycleHit
		}
		walk(root, 1)
		if len(found) > 0 {
			desc[i] = found
		}
	}

	// Identify non-dominated container roots first so a pruned intermediate
	// container cannot hide a descendant beyond a retained root's depth limit.
	dominated := make([]bool, len(uniq))
	for j, ej := range uniq {
		idj := strings.TrimSpace(ej.ID)
		if idj == "" {
			continue
		}
		for i, ei := range uniq {
			if i == j || len(desc[i]) == 0 || !desc[i][idj] {
				continue
			}
			idi := strings.TrimSpace(ei.ID)
			mutual := idi != "" && len(desc[j]) > 0 && desc[j][idi]
			if !mutual || i < j {
				dominated[j] = true
				break
			}
		}
	}

	covered := make([]bool, len(uniq))
	for j, ej := range uniq {
		idj := strings.TrimSpace(ej.ID)
		if idj == "" {
			continue
		}
		for i := range uniq {
			if i == j || dominated[i] || len(desc[i]) == 0 {
				continue
			}
			if desc[i][idj] {
				covered[j] = true
				break
			}
		}
	}

	out := make([]*entry.Entry, 0, len(uniq))
	for i, e := range uniq {
		if covered[i] {
			continue
		}
		out = append(out, e)
	}
	if len(out) == 0 {
		return uniq
	}
	return out
}

// Machine-readable reasons returned by ReadingHasUserPartialExclusion when a
// context-unaware exit omits an entry whose user-grade partial exclusions or
// pure-seed scope limits cannot be enforced on the wire (or merged into
// synthesized text).
const (
	UserPartialExclusionWhere = "user_partial_exclusion_where"
	UserPartialExclusionWho   = "user_partial_exclusion_who"
	UserPartialExclusionWhen  = "user_partial_exclusion_when"
	SeedLimitedScopeWhere     = "seed_limited_scope_where"
)

type claimRestrictionGrade uint8

const (
	claimGradeReading claimRestrictionGrade = iota
	claimGradeUser
	claimGradeSeedScope
)

type claimRestrictionDim uint8

const (
	claimDimWhere claimRestrictionDim = iota
	claimDimWho
	claimDimWhen
)

// claimGroupRestrictionGrade is the single shared classification for group-
// carried restrictions across where, who, and when when wire enforcement is
// unavailable (or before merging into synthesized summaries):
//   - where: only pure seed groups (main's claimSeedOnly) trigger protection
//     under the separate SeedLimitedScopeWhere reason so a project-scoped seed
//     never widens to unlimited; direct, birth-channel, inferred, and legacy
//     group place scopes stay wide (user-grade log exclusions are handled
//     separately via By=user log replay).
//   - who: group keys carry no actor exclusions (only correction log events do).
//   - when: only directly stated non-seed groups (main's claimGroupDirect) and
//     user-authored birth-channel groups (about_me / onboarding) count as
//     user-grade time windows; inferred, seed, and legacy windows stay
//     reading-grade.
func claimGroupRestrictionGrade(g entry.ClaimGroup, dim claimRestrictionDim) claimRestrictionGrade {
	switch dim {
	case claimDimWhere:
		if claimSeedOnly(g) {
			return claimGradeSeedScope
		}
		return claimGradeReading
	case claimDimWho:
		return claimGradeReading
	case claimDimWhen:
		if claimGroupDirect(g) || g.K.B == entry.ClaimBornAboutMe || g.K.B == entry.ClaimBornOnboarding {
			return claimGradeUser
		}
		return claimGradeReading
	default:
		return claimGradeReading
	}
}

// ReadingHasUserPartialExclusion reports whether r (with its per-entry
// corrections at moment now) carries an active user-grade partial exclusion in
// where, who, or when, or a pure-seed limited place scope (reported under the
// separate SeedLimitedScopeWhere reason), returning the first reason code.
// Use ReadingUserPartialExclusionReasons when every active dimension must be
// checked individually (e.g., at the wire boundary where one dimension may be
// enforced while another degrades).
func ReadingHasUserPartialExclusion(r ClaimsReading, corrections []ClaimsCorrection, now string) (bool, string) {
	reasons := ReadingUserPartialExclusionReasons(r, corrections, now)
	if len(reasons) == 0 {
		return false, ""
	}
	return true, reasons[0]
}

// ReadingHasUserGradeDeadline reports whether any live group in r carries a
// user-grade bounded time window (direct statement, about_me, or onboarding).
func ReadingHasUserGradeDeadline(r ClaimsReading) bool {
	live := claimLiveGroups(r)
	for _, g := range live.Groups {
		if claimGroupRestrictionGrade(g.Group, claimDimWhen) == claimGradeUser &&
			g.App.Time.Value == TriLimited {
			return true
		}
	}
	return false
}

// ReadingUserPartialExclusionReasons evaluates all three applicability
// dimensions (where, who, when) independently and returns every active
// user-grade partial exclusion or pure-seed limited place scope reason code
// in deterministic order without stopping at the first hit:
//   - where: any active user-grade place exclusion (own log or member-inherited),
//     plus a separate SeedLimitedScopeWhere when a pure seed group is limited
//     to concrete places and no live group makes place unlimited;
//   - who: any active user-grade actor exclusion (own log or member-inherited);
//   - when: any user-grade group (direct statement, about_me, or onboarding)
//     carrying an unresolved to-do close event bound, OR differing effective
//     user-grade windows at `now` where at least one counting occasion is
//     currently active AND at least one counting occasion is currently inactive
//     (differing windows that are all currently active at `now` can be decided
//     locally by the extension and emit normally).
func ReadingUserPartialExclusionReasons(r ClaimsReading, corrections []ClaimsCorrection, now string) []string {
	live := claimLiveGroups(r)
	if len(live.Groups) == 0 {
		return nil
	}
	var user, all correctionState
	if len(corrections) > 0 {
		user = replayApplicabilityCorrections(gradeEvents(corrections, false))
		all = replayApplicabilityCorrections(allEvents(corrections))
	}

	var reasons []string
	addReason := func(reason string) {
		if reason != "" && !slices.Contains(reasons, reason) {
			reasons = append(reasons, reason)
		}
	}

	// 1. Where: any active user-grade place exclusion (own log or member-
	// inherited), plus pure seed group limited to concrete places when no live
	// group makes the reading unlimited.
	hasUserWhere := len(user.placeExcluded) > 0 || user.placeExcludeAll
	var readingOnlyPlaces map[string]bool
	if len(all.placeExcluded) > 0 {
		readingOnlyPlaces = make(map[string]bool, len(all.placeExcluded))
		for k := range all.placeExcluded {
			if _, isUser := user.placeExcluded[k]; !isUser {
				readingOnlyPlaces[k] = true
			}
		}
	}
	readingOnlyPlaceAll := all.placeExcludeAll && !user.placeExcludeAll
	anyUnlimitedPlace := false
	hasSeedLimitedPlace := false
	for _, g := range live.Groups {
		if g.App.Place.ExcludeAll && !readingOnlyPlaceAll {
			hasUserWhere = true
		}
		for _, p := range g.App.Place.NotApplicableAt {
			if !readingOnlyPlaces[placeKey(cleanPlace(p))] {
				hasUserWhere = true
			}
		}
		if g.App.Place.Value == TriUnlimited {
			anyUnlimitedPlace = true
		} else if claimGroupRestrictionGrade(g.Group, claimDimWhere) == claimGradeSeedScope &&
			g.App.Place.Value == TriLimited && len(g.App.Place.LimitedTo) > 0 {
			hasSeedLimitedPlace = true
		}
	}
	if hasUserWhere {
		addReason(UserPartialExclusionWhere)
	}
	if hasSeedLimitedPlace && !anyUnlimitedPlace {
		addReason(SeedLimitedScopeWhere)
	}

	// 2. Who: any active user-grade actor exclusion (own log or member-
	// inherited). Group keys carry no actor exclusions.
	hasUserWho := len(user.actorExcluded) > 0 || user.actorExcludeAll
	var readingOnlyActors map[ActorRole]bool
	if len(all.actorExcluded) > 0 {
		readingOnlyActors = make(map[ActorRole]bool, len(all.actorExcluded))
		for role := range all.actorExcluded {
			if !user.actorExcluded[role] {
				readingOnlyActors[role] = true
			}
		}
	}
	readingOnlyActorAll := all.actorExcludeAll && !user.actorExcludeAll
	for _, g := range live.Groups {
		if g.App.Actor.ExcludeAll && !readingOnlyActorAll {
			hasUserWho = true
		}
		for _, role := range g.App.Actor.Excluded {
			if !readingOnlyActors[role] {
				hasUserWho = true
			}
		}
	}
	if hasUserWho {
		addReason(UserPartialExclusionWho)
	}

	// 3. When: only user-grade time groups (claimGroupRestrictionGrade(..., claimDimWhen)
	// == claimGradeUser, i.e., main's claimGroupDirect plus about_me/onboarding
	// birth channels) trigger UserPartialExclusionWhen, and only for the two
	// cases the extension cannot decide locally at `now`:
	//   (a) an unresolved to-do close event bound;
	//   (b) at `now`, at least one counting occasion is currently active AND at
	//       least one counting occasion is currently inactive under user-grade
	//       time bounds (when all occasions are currently active, the entry
	//       applies everywhere right now and emits normally; when all are
	//       inactive, ClaimsAllExpired handles it locally).
	hasUserWhen := false
	hasUserLimitedTime := false
	for _, g := range live.Groups {
		if claimGroupRestrictionGrade(g.Group, claimDimWhen) == claimGradeUser {
			if g.App.Time.TodoEnd != nil && strings.TrimSpace(g.App.Time.TodoEnd.ResolvedAt) == "" {
				hasUserWhen = true
				break
			}
			if g.App.Time.Value == TriLimited {
				hasUserLimitedTime = true
			}
		}
	}
	now = strings.TrimSpace(now)
	if !hasUserWhen && hasUserLimitedTime && now != "" {
		tp := TimePoint(now)
		hasUserBoundedWindow := false
		anyActive := false
		anyInactive := false
		ctx := newClaimsEvalCtx(live)
		plan := buildDistinguishingPlacePlan(ctx, corrections, now, nil)
		actors := claimsDistinguishingActors(live)
		var countsBuf []bool
		var resBuf []MatchResult
		coversBuf := make([]bool, len(live.Groups))
		scanPlace := func(p Place) bool {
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
					wIdx, nIdx := claimTimeChoosePrecomputed(ctx, sessNode, countsBuf, coversBuf)
					uw := WireWhen{Mode: WireModeUnstated}
					if wIdx >= 0 && !(nIdx >= 0 && Valid(&entry.ValidTime{F: ctx.groups[nIdx].lastDay}, tp)) {
						if claimGroupRestrictionGrade(live.Groups[wIdx].Group, claimDimWhen) == claimGradeUser {
							uw = wireWhenOf(live.Groups[wIdx].App.Time)
							if uw.Mode == WireModeLimited {
								hasUserBoundedWindow = true
							}
						}
					}
					active := true
					if uw.Mode == WireModeLimited {
						endDate := ""
						if uw.End != nil {
							endDate = strings.TrimSpace(uw.End.Date)
						}
						wvt := &entry.ValidTime{F: strings.TrimSpace(uw.Start), T: endDate}
						active = Valid(wvt, tp)
					}
					if active {
						anyActive = true
					} else {
						anyInactive = true
					}
					if hasUserBoundedWindow && anyActive && anyInactive {
						hasUserWhen = true
						return true
					}
				}
			}
			return false
		}
		done := false
		for _, p := range plan.anchors {
			if scanPlace(p) {
				done = true
				break
			}
		}
		if !done {
			for i := range plan.classes {
				if scanPlace(plan.classes[i].rep) {
					break
				}
			}
		}
		if hasUserBoundedWindow && anyActive && anyInactive {
			hasUserWhen = true
		}
	}
	if hasUserWhen {
		addReason(UserPartialExclusionWhen)
	}
	return reasons
}

// ExportAllowsReadingAtSession evaluates a claims reading for an occasion-aware
// static file exit (such as instructions.md or projects/<slug>.md):
//   - globally dead entries (no groups, excluded everywhere, >32 user
//     exclusions, all expired / not yet started) are always blocked;
//   - user-grade exclusions and directly stated constraints covering sess are
//     enforced (never breached);
//   - reading-grade-only restrictions (reading-grade NotHere or non-direct
//     model-inferred scope limits) are widened and allowed.
//
// ExportPrecheckReading runs the session-independent checks shared by
// ExportAllowsReadingAtSession (no groups, wire NoSend, all expired at now)
// so callers checking one reading across many project sessions run them once.
func ExportPrecheckReading(r ClaimsReading, corrections []ClaimsCorrection, now string) (blocked bool, reason string) {
	switch r.NoGroupReason {
	case NoGroupUserRejected:
		return true, NoGroupUserRejected
	case NoGroupExpired:
		return true, string(HideExpired)
	case NoGroupUnstated:
		// Live reading with synthesized unstated group passes the no-group gate
		// and still enforces entry-level wire exclusions via FoldForWire below.
	default:
		if len(r.Groups) == 0 {
			return true, FoldNoSendNoGroups
		}
	}
	if noSend, reason := CheckFoldNoSend(r, corrections, true); noSend {
		if reason != "" {
			return true, reason
		}
		return true, FoldNoSendExcludedEverywhere
	}
	if exp, notYet := ClaimsAllExpired(r, corrections, now); exp || notYet {
		return true, string(HideExpired)
	}
	return false, ""
}

// ExportAllowsReadingAtSessionPrechecked evaluates the per-session part of
// ExportAllowsReadingAtSession after ExportPrecheckReading returned blocked=false.
func ExportAllowsReadingAtSessionPrechecked(r ClaimsReading, corrections []ClaimsCorrection, sess SessionFacts) (bool, string) {
	m := MatchClaims(r, sess)
	if m.Shown {
		return true, ""
	}
	switch m.Reason {
	case HideExpired:
		return false, string(HideExpired)
	case HidePlaceCorrected:
		if sessionBlockedByUserPlaceExclusion(r, corrections, sess) {
			return false, string(HidePlaceCorrected)
		}
		// Hidden solely by a reading-grade place exclusion: widen.
		return true, ""
	case HideActorCorrected:
		if sessionBlockedByUserActorExclusion(r, corrections, sess) {
			return false, string(HideActorCorrected)
		}
		// Hidden solely by a reading-grade actor exclusion: widen.
		return true, ""
	case HidePlaceMismatch, HideActorMismatch:
		for _, g := range claimLiveGroups(r).Groups {
			if claimGroupDirect(g.Group) {
				return false, string(m.Reason)
			}
		}
		// Only non-direct reading-inferred limits exist: widen.
		return true, ""
	default:
		return false, string(m.Reason)
	}
}

func ExportAllowsReadingAtSession(r ClaimsReading, corrections []ClaimsCorrection, sess SessionFacts) (bool, string) {
	if blocked, reason := ExportPrecheckReading(r, corrections, sess.Now); blocked {
		return false, reason
	}
	return ExportAllowsReadingAtSessionPrechecked(r, corrections, sess)
}

func sessionBlockedByUserPlaceExclusion(r ClaimsReading, corrections []ClaimsCorrection, sess SessionFacts) bool {
	user := replayApplicabilityCorrections(gradeEvents(corrections, false))
	all := replayApplicabilityCorrections(allEvents(corrections))
	sessNode := sessionPlaceNode(sess)
	if user.placeExcludeAll {
		lifted := false
		for _, w := range user.placeWidened {
			if placeSameLine(explicitPlaceNode(w.place), sessNode) {
				lifted = true
				break
			}
		}
		if !lifted {
			return true
		}
	}
	for _, x := range user.placeExcluded {
		xn := explicitPlaceNode(x)
		if !placeCovers(xn, sessNode) {
			continue
		}
		var widened []Place
		for _, w := range user.placeWidened {
			widened = append(widened, w.place)
		}
		lifted, _ := widenedLiftsExclusion(xn, widened, sessNode)
		if !lifted {
			return true
		}
	}
	// Check member-inherited user place exclusions on live groups (member
	// propagation only carries user-grade exclusions).
	readingOnlyPlaces := make(map[string]bool)
	for k := range all.placeExcluded {
		if _, isUser := user.placeExcluded[k]; !isUser {
			readingOnlyPlaces[k] = true
		}
	}
	readingOnlyAll := all.placeExcludeAll && !user.placeExcludeAll
	for _, g := range claimLiveGroups(r).Groups {
		if g.App.Place.ExcludeAll && !readingOnlyAll {
			lifted := false
			for _, w := range g.App.Place.WidenedTo {
				if placeSameLine(explicitPlaceNode(w), sessNode) {
					lifted = true
					break
				}
			}
			if !lifted {
				return true
			}
		}
		for _, x := range g.App.Place.NotApplicableAt {
			if readingOnlyPlaces[placeKey(cleanPlace(x))] {
				continue
			}
			xn := explicitPlaceNode(x)
			if !placeCovers(xn, sessNode) {
				continue
			}
			lifted, _ := widenedLiftsExclusion(xn, g.App.Place.WidenedTo, sessNode)
			if !lifted {
				return true
			}
		}
	}
	return false
}

func sessionBlockedByUserActorExclusion(r ClaimsReading, corrections []ClaimsCorrection, sess SessionFacts) bool {
	actor := normalizeActorRole(sess.Actor)
	if actor == "" || !isKnownActorRole(actor) {
		return false
	}
	user := replayApplicabilityCorrections(gradeEvents(corrections, false))
	all := replayApplicabilityCorrections(allEvents(corrections))
	if user.actorExcludeAll && !user.actorWidened[actor] {
		return true
	}
	if user.actorExcluded[actor] {
		return true
	}
	readingOnlyActors := make(map[ActorRole]bool)
	for role := range all.actorExcluded {
		if !user.actorExcluded[role] {
			readingOnlyActors[role] = true
		}
	}
	readingOnlyAll := all.actorExcludeAll && !user.actorExcludeAll
	for _, g := range claimLiveGroups(r).Groups {
		if g.App.Actor.ExcludeAll && !readingOnlyAll {
			lifted := false
			for _, w := range g.App.Actor.WidenedTo {
				if w == actor {
					lifted = true
					break
				}
			}
			if !lifted {
				return true
			}
		}
		for _, role := range g.App.Actor.Excluded {
			if role == actor && !readingOnlyActors[role] {
				return true
			}
		}
	}
	return false
}

// maxEntryMergeHops bounds MergedInto chain traversal to prevent infinite loops
// on malformed cycles while covering multi-hop merge chains.
const maxEntryMergeHops = 16

// ResolveEntryMergeChain follows e.MergedInto links via lookup with cycle
// detection until reaching either a live survivor or a terminal non-live entry.
// It returns (resolved, true) when a live entry or terminal non-live entry is
// reached, or (nil, false) when e is nil, lookup is nil, a target is missing,
// or a cycle/hop limit is hit.
func ResolveEntryMergeChain(e *entry.Entry, lookup func(string) *entry.Entry) (*entry.Entry, bool) {
	if e == nil {
		return nil, false
	}
	if e.Live() {
		return e, true
	}
	nextID := strings.TrimSpace(e.MergedInto)
	if nextID == "" {
		return e, true
	}
	if lookup == nil {
		return nil, false
	}
	seen := map[string]bool{}
	if id := strings.TrimSpace(e.ID); id != "" {
		seen[id] = true
	}
	for hops := 0; hops < maxEntryMergeHops; hops++ {
		if nextID == "" || seen[nextID] {
			return nil, false
		}
		seen[nextID] = true
		cur := lookup(nextID)
		if cur == nil {
			return nil, false
		}
		if cur.Live() {
			return cur, true
		}
		nextID = strings.TrimSpace(cur.MergedInto)
		if nextID == "" {
			return cur, true
		}
	}
	return nil, false
}

// resolveHotMergeChain follows e.MergedInto strictly inside hotLookup.
// It returns inHot=true when the chain terminates (live, terminal dead, cycle,
// or hop limit) without ever stepping onto a non-hot ID, and inHot=false as
// soon as a target ID is absent from hotLookup.
func resolveHotMergeChain(e *entry.Entry, hotLookup func(string) *entry.Entry) (resolved *entry.Entry, ok bool, inHot bool) {
	if e == nil {
		return nil, false, true
	}
	if e.Live() {
		return e, true, true
	}
	nextID := strings.TrimSpace(e.MergedInto)
	if nextID == "" {
		return e, true, true
	}
	if hotLookup == nil {
		return nil, false, false
	}
	seen := map[string]bool{}
	if id := strings.TrimSpace(e.ID); id != "" {
		seen[id] = true
	}
	for hops := 0; hops < maxEntryMergeHops; hops++ {
		if nextID == "" || seen[nextID] {
			return nil, false, true
		}
		seen[nextID] = true
		cur := hotLookup(nextID)
		if cur == nil {
			return nil, false, false
		}
		if cur.Live() {
			return cur, true, true
		}
		nextID = strings.TrimSpace(cur.MergedInto)
		if nextID == "" {
			return cur, true, true
		}
	}
	return nil, false, true
}

// BuildContractMembers constructs the ClaimsMember tree for a line or container
// resting on tops, shared by exitline, exitaudit.ContractMembers, and
// applicability-import so every reader obeys one exact contract:
//   - class/abstract entries with members are read only from their members
//     (never from their own entry-level fields), up to claimsMemberMaxDepth
//     levels deep with path-scoped cycle detection;
//   - non-live entries with MergedInto are traced along their merge chain via
//     lookup to a live survivor when reachable, otherwise marked Dead with
//     DeadCause classified via DeadCauseOfEntry;
//   - each live member carries its own corrections from corrections(id);
//   - leaf members carry Entry and Born, and persisted Claims when useClaims
//     is true.
func BuildContractMembers(
	tops []*entry.Entry,
	lookup func(string) *entry.Entry,
	corrections func(string) []ClaimsCorrection,
	born func(*entry.Entry) string,
	useClaims bool,
) []ClaimsMember {
	return BuildContractMembersWithHotLookup(tops, lookup, nil, corrections, born, useClaims)
}

// BuildContractMembersWithHotLookup is BuildContractMembers with an optional
// hot-tier-only lookup. When useClaims is true and a container carries a ready
// MemberSummary.ColdClaims projection, non-hot members are resolved directly
// from MemberSummary.ColdClaims (and hot members from hotLookup) with zero
// calls to lookup (zero cold segment I/O). Uncomputed legacy containers
// (ColdClaimsVersion == 0) fall back transparently to lookup.
func BuildContractMembersWithHotLookup(
	tops []*entry.Entry,
	lookup func(string) *entry.Entry,
	hotLookup func(string) *entry.Entry,
	corrections func(string) []ClaimsCorrection,
	born func(*entry.Entry) string,
	useClaims bool,
) []ClaimsMember {
	return BuildContractMembersWithMemberSummary(tops, lookup, hotLookup, nil, corrections, born, useClaims)
}

// BuildContractMembersWithMemberSummary is BuildContractMembersWithHotLookup with an optional
// memberSummaryOf resolver for lazy MemberSummary states.
func BuildContractMembersWithMemberSummary(
	tops []*entry.Entry,
	lookup func(string) *entry.Entry,
	hotLookup func(string) *entry.Entry,
	memberSummaryOf func(*entry.Entry) *entry.MemberSummary,
	corrections func(string) []ClaimsCorrection,
	born func(*entry.Entry) string,
	useClaims bool,
) []ClaimsMember {
	if len(tops) == 0 {
		return nil
	}
	// Fast zero-map path for a single live non-container entry.
	if len(tops) == 1 {
		e := tops[0]
		if e == nil {
			return nil
		}
		if e.Live() && !EntryIsMemberContainer(e) {
			if born == nil {
				born = entry.ClaimBirthChannel
			}
			var mc []ClaimsCorrection
			if corrections != nil {
				mc = corrections(e.ID)
			}
			m := ClaimsMember{
				ID:          strings.TrimSpace(e.ID),
				Entry:       e,
				Born:        born(e),
				Corrections: mc,
			}
			if useClaims {
				m.Claims = e.Claims
			}
			return []ClaimsMember{m}
		}
	}
	build, _ := newContractMemberBuilder(lookup, hotLookup, memberSummaryOf, corrections, born, useClaims, len(tops) > 1)
	out := make([]ClaimsMember, 0, len(tops))
	for _, e := range tops {
		if m, ok, _, _ := build(e, 1); ok {
			out = append(out, m)
		}
	}
	return out
}

// BuildColdClaimMemberWithHotLookup converts a single pre-aggregated
// entry.ColdClaimMember subtree into a ClaimsMember using the same hot-lookup,
// depth, and cycle-detection rules as BuildContractMembersWithHotLookup, with
// zero cold segment I/O for non-hot descendants.
func BuildColdClaimMemberWithHotLookup(
	cm *entry.ColdClaimMember,
	lookup func(string) *entry.Entry,
	hotLookup func(string) *entry.Entry,
	corrections func(string) []ClaimsCorrection,
	born func(*entry.Entry) string,
) (ClaimsMember, bool) {
	return BuildColdClaimMemberWithMemberSummary(cm, lookup, hotLookup, nil, corrections, born)
}

// BuildColdClaimMemberWithMemberSummary is BuildColdClaimMemberWithHotLookup with an optional
// memberSummaryOf resolver for lazy MemberSummary states.
func BuildColdClaimMemberWithMemberSummary(
	cm *entry.ColdClaimMember,
	lookup func(string) *entry.Entry,
	hotLookup func(string) *entry.Entry,
	memberSummaryOf func(*entry.Entry) *entry.MemberSummary,
	corrections func(string) []ClaimsCorrection,
	born func(*entry.Entry) string,
) (ClaimsMember, bool) {
	if cm == nil {
		return ClaimsMember{}, false
	}
	_, buildCold := newContractMemberBuilder(lookup, hotLookup, memberSummaryOf, corrections, born, true, false)
	m, ok, _, _ := buildCold(cm, 1, false)
	return m, ok
}

func newContractMemberBuilder(
	lookup func(string) *entry.Entry,
	hotLookup func(string) *entry.Entry,
	memberSummaryOf func(*entry.Entry) *entry.MemberSummary,
	corrections func(string) []ClaimsCorrection,
	born func(*entry.Entry) string,
	useClaims bool,
	multiTop bool,
) (
	build func(e *entry.Entry, depth int) (ClaimsMember, bool, bool, map[string]bool),
	buildCold func(cm *entry.ColdClaimMember, depth int, hostResident bool) (ClaimsMember, bool, bool, map[string]bool),
) {
	if born == nil {
		born = entry.ClaimBirthChannel
	}
	var lookupMemo map[string]*entry.Entry
	var cachedLookup func(string) *entry.Entry
	if lookup != nil {
		cachedLookup = func(id string) *entry.Entry {
			id = strings.TrimSpace(id)
			if id == "" {
				return nil
			}
			if lookupMemo != nil {
				if e, ok := lookupMemo[id]; ok {
					return e
				}
			}
			e := lookup(id)
			if lookupMemo == nil {
				lookupMemo = make(map[string]*entry.Entry, 8)
			}
			lookupMemo[id] = e
			return e
		}
	}
	var corrMemo map[string][]ClaimsCorrection
	cachedCorrectionsForContainer := func(id string) []ClaimsCorrection {
		if corrections == nil {
			return nil
		}
		if corrMemo != nil {
			if c, ok := corrMemo[id]; ok {
				return c
			}
		}
		c := corrections(id)
		if corrMemo == nil {
			corrMemo = make(map[string][]ClaimsCorrection, 4)
		}
		corrMemo[id] = c
		return c
	}

	type buildMemoKey struct {
		id    string
		depth int
	}
	type buildMemoVal struct {
		member      ClaimsMember
		descendants map[string]bool
	}
	var memo map[buildMemoKey]buildMemoVal
	var pathBuf [claimsMemberMaxDepth + 2]string
	pathVisited := pathBuf[:0]
	inPath := func(id string) bool {
		for _, pid := range pathVisited {
			if pid == id {
				return true
			}
		}
		return false
	}
	hasDescConflict := func(desc map[string]bool) bool {
		if len(desc) == 0 {
			return false
		}
		for _, pid := range pathVisited {
			if desc[pid] {
				return true
			}
		}
		return false
	}

	buildCold = func(cm *entry.ColdClaimMember, depth int, hostResident bool) (ClaimsMember, bool, bool, map[string]bool) {
		if cm == nil {
			return ClaimsMember{}, false, false, nil
		}
		if cm.CycleRef {
			return ClaimsMember{}, false, true, nil
		}
		if cm.Dead {
			return ClaimsMember{
				ID:        strings.TrimSpace(cm.ID),
				Dead:      true,
				DeadCause: cm.DeadCause,
			}, true, false, nil
		}
		if cm.HotRefID != "" {
			var he *entry.Entry
			if hotLookup != nil {
				he = hotLookup(cm.HotRefID)
			} else if cachedLookup != nil {
				he = cachedLookup(cm.HotRefID)
			}
			if he == nil {
				return ClaimsMember{}, false, false, nil
			}
			return build(he, depth)
		}
		cid := strings.TrimSpace(cm.ID)
		if hotLookup != nil && cid != "" {
			if he := hotLookup(cid); he != nil {
				return build(he, depth)
			}
		}
		if cid != "" {
			if inPath(cid) {
				return ClaimsMember{}, false, true, nil
			}
			if memo != nil {
				memoDepth := 0
				if cm.Container {
					memoDepth = depth
				}
				if cached, ok := memo[buildMemoKey{id: cid, depth: memoDepth}]; ok && !hasDescConflict(cached.descendants) {
					return cached.member, true, false, cached.descendants
				}
			}
		}
		if !cm.Container {
			var mc []ClaimsCorrection
			if corrections != nil {
				mc = corrections(cid)
			}
			m := ClaimsMember{ID: cid, Corrections: mc, ColdSummary: cm, ColdSummaryResident: hostResident}
			if cid != "" && (multiTop || depth > 2 || memo != nil) {
				if memo == nil {
					memo = make(map[buildMemoKey]buildMemoVal, 8)
				}
				memo[buildMemoKey{id: cid, depth: 0}] = buildMemoVal{member: m}
			}
			return m, true, false, nil
		}
		if cid != "" {
			pathVisited = append(pathVisited, cid)
			defer func() { pathVisited = pathVisited[:len(pathVisited)-1] }()
		}
		m := ClaimsMember{ID: cid, Corrections: cachedCorrectionsForContainer(cid)}
		cycleHit := false
		needDesc := multiTop || depth > 1
		var desc map[string]bool
		if needDesc && cid != "" {
			desc = map[string]bool{cid: true}
		}
		if depth < claimsMemberMaxDepth && len(cm.Members) > 0 {
			m.Members = make([]ClaimsMember, 0, len(cm.Members))
			for i := range cm.Members {
				child, ok, subCycle, subDesc := buildCold(&cm.Members[i], depth+1, hostResident)
				if subCycle {
					cycleHit = true
				}
				if ok {
					m.Members = append(m.Members, child)
					if needDesc {
						if len(subDesc) > 0 {
							if desc == nil {
								desc = make(map[string]bool, len(subDesc))
							}
							for did := range subDesc {
								desc[did] = true
							}
						} else if child.ID != "" {
							if desc == nil {
								desc = map[string]bool{}
							}
							desc[child.ID] = true
						}
					}
				}
			}
		}
		if cid != "" && !cycleHit && needDesc {
			if memo == nil {
				memo = make(map[buildMemoKey]buildMemoVal, 8)
			}
			memo[buildMemoKey{id: cid, depth: depth}] = buildMemoVal{member: m, descendants: desc}
		}
		return m, true, cycleHit, desc
	}

	build = func(e *entry.Entry, depth int) (ClaimsMember, bool, bool, map[string]bool) {
		if e == nil {
			return ClaimsMember{}, false, false, nil
		}
		if !e.Live() {
			if hotLookup != nil {
				if res, ok, inHot := resolveHotMergeChain(e, hotLookup); inHot {
					if !ok || res == nil {
						return ClaimsMember{ID: strings.TrimSpace(e.ID), Dead: true}, true, false, nil
					}
					if !res.Live() {
						return ClaimsMember{
							ID:        strings.TrimSpace(res.ID),
							Dead:      true,
							DeadCause: DeadCauseOfEntry(res),
						}, true, false, nil
					}
					e = res
					goto resolvedLive
				}
			}
			resolved, ok := ResolveEntryMergeChain(e, cachedLookup)
			if !ok || resolved == nil {
				return ClaimsMember{ID: strings.TrimSpace(e.ID), Dead: true}, true, false, nil
			}
			if !resolved.Live() {
				return ClaimsMember{
					ID:        strings.TrimSpace(resolved.ID),
					Dead:      true,
					DeadCause: DeadCauseOfEntry(resolved),
				}, true, false, nil
			}
			e = resolved
		}
	resolvedLive:
		id := strings.TrimSpace(e.ID)
		isContainer := EntryIsMemberContainer(e)
		if id != "" {
			if inPath(id) {
				return ClaimsMember{}, false, true, nil
			}
			if memo != nil {
				memoDepth := 0
				if isContainer {
					memoDepth = depth
				}
				if cached, ok := memo[buildMemoKey{id: id, depth: memoDepth}]; ok && !hasDescConflict(cached.descendants) {
					return cached.member, true, false, cached.descendants
				}
			}
		}
		if !isContainer {
			var mc []ClaimsCorrection
			if corrections != nil {
				mc = corrections(e.ID)
			}
			m := ClaimsMember{ID: id, Corrections: mc, Entry: e, Born: born(e)}
			if useClaims {
				m.Claims = e.Claims
			}
			if id != "" && (multiTop || depth > 2 || memo != nil) {
				if memo == nil {
					memo = make(map[buildMemoKey]buildMemoVal, 8)
				}
				memo[buildMemoKey{id: id, depth: 0}] = buildMemoVal{member: m}
			}
			return m, true, false, nil
		}
		if id != "" {
			pathVisited = append(pathVisited, id)
			defer func() { pathVisited = pathVisited[:len(pathVisited)-1] }()
		}
		m := ClaimsMember{ID: id, Corrections: cachedCorrectionsForContainer(e.ID)}
		cycleHit := false
		needDesc := multiTop || depth > 1
		var desc map[string]bool
		if needDesc && id != "" {
			desc = map[string]bool{id: true}
		}
		var eMS *entry.MemberSummary
		if useClaims {
			if memberSummaryOf != nil {
				eMS = memberSummaryOf(e)
			} else {
				eMS = e.MemberSummary
			}
		}
		useColdSummary := useClaims && eMS.ColdClaimsReady()
		hostResident := useColdSummary && hotLookup != nil && id != "" && hotLookup(id) == e
		if depth < claimsMemberMaxDepth && len(e.Members) > 0 && (cachedLookup != nil || hotLookup != nil || useColdSummary) {
			m.Members = make([]ClaimsMember, 0, len(e.Members))
			var coldByRef map[string]*entry.ColdClaimMember
			if useColdSummary && len(eMS.ColdClaims) > 8 {
				coldByRef = make(map[string]*entry.ColdClaimMember, len(eMS.ColdClaims))
				for i := range eMS.ColdClaims {
					if ref := eMS.ColdClaims[i].MemberRefID(); ref != "" {
						coldByRef[ref] = &eMS.ColdClaims[i]
					}
				}
			}
			findCold := func(ref string) *entry.ColdClaimMember {
				if coldByRef != nil {
					return coldByRef[ref]
				}
				return eMS.ColdClaimByRef(ref)
			}
			addChild := func(child ClaimsMember, ok, subCycle bool, subDesc map[string]bool) {
				if subCycle {
					cycleHit = true
				}
				if ok {
					m.Members = append(m.Members, child)
					if needDesc {
						if len(subDesc) > 0 {
							if desc == nil {
								desc = make(map[string]bool, len(subDesc))
							}
							for did := range subDesc {
								desc[did] = true
							}
						} else if child.ID != "" {
							if desc == nil {
								desc = map[string]bool{}
							}
							desc[child.ID] = true
						}
					}
				}
			}
			var seenSiblingMap map[string]bool
			var seenSiblingSmall [8]string
			seenSiblingSmallN := 0
			if len(e.Members) > len(seenSiblingSmall) {
				seenSiblingMap = make(map[string]bool, len(e.Members)+1)
				if id != "" {
					seenSiblingMap[id] = true
				}
			}
			isSeenSibling := func(sid string) bool {
				if sid == id {
					return true
				}
				if seenSiblingMap != nil {
					if seenSiblingMap[sid] {
						return true
					}
					seenSiblingMap[sid] = true
					return false
				}
				for i := 0; i < seenSiblingSmallN; i++ {
					if seenSiblingSmall[i] == sid {
						return true
					}
				}
				seenSiblingSmall[seenSiblingSmallN] = sid
				seenSiblingSmallN++
				return false
			}
			for _, sid := range e.Members {
				sid = strings.TrimSpace(sid)
				if sid == "" || isSeenSibling(sid) {
					continue
				}
				if useColdSummary {
					if hotLookup != nil {
						if he := hotLookup(sid); he != nil {
							if he.Live() {
								addChild(build(he, depth+1))
								continue
							}
							if res, ok, inHot := resolveHotMergeChain(he, hotLookup); inHot {
								if !ok || res == nil {
									addChild(ClaimsMember{ID: strings.TrimSpace(he.ID), Dead: true}, true, false, nil)
								} else if !res.Live() {
									addChild(ClaimsMember{
										ID:        strings.TrimSpace(res.ID),
										Dead:      true,
										DeadCause: DeadCauseOfEntry(res),
									}, true, false, nil)
								} else {
									addChild(build(res, depth+1))
								}
								continue
							}
							if cm := findCold(sid); cm != nil {
								addChild(buildCold(cm, depth+1, hostResident))
								continue
							}
							addChild(build(he, depth+1))
							continue
						}
						if cm := findCold(sid); cm != nil {
							addChild(buildCold(cm, depth+1, hostResident))
						}
						continue
					}
					if cm := findCold(sid); cm != nil {
						addChild(buildCold(cm, depth+1, hostResident))
						continue
					}
				}
				if cachedLookup == nil {
					continue
				}
				se := cachedLookup(sid)
				if se == nil {
					continue
				}
				addChild(build(se, depth+1))
			}
		}
		if id != "" && !cycleHit && needDesc {
			if memo == nil {
				memo = make(map[buildMemoKey]buildMemoVal, 8)
			}
			memo[buildMemoKey{id: id, depth: depth}] = buildMemoVal{member: m, descendants: desc}
		}
		return m, true, cycleHit, desc
	}
	return build, buildCold
}

// ClaimsEffectiveValidTime is the single shared per-group time-window
// derivation used by both per-group retirement (curate/thresholds.go) and
// slot settlement (curate/settle_v2.go) when claims_read is enabled.
//
// Across every candidate session where at least one live group counts
// (ignoring time), it derives the governing per-group window (honoring later
// direct sightings without a time stance that reopen the entry) and returns:
//   - vt: the conservative union valid-time interval across those windows
//     (minimum start, maximum end; nil when any counting session is open,
//     unlimited, reopened, or carries an unresolved event end without a date
//     upper bound, so slot settlement never prematurely closes an active fact);
//   - expired: true at non-empty now when every counting session is past its
//     end (date or resolved to-do close);
//   - notYetStarted: true at non-empty now when no counting session is active
//     yet and at least one is waiting for its start date.
func ClaimsEffectiveValidTime(r ClaimsReading, corrections []ClaimsCorrection, now string) (vt *entry.ValidTime, expired, notYetStarted bool) {
	now = strings.TrimSpace(now)
	if len(r.Groups) == 0 {
		return nil, false, false
	}
	live := claimLiveGroups(r)
	if len(live.Groups) == 0 {
		return nil, false, false
	}
	hasLimitedTime := false
	for _, g := range live.Groups {
		if g.App.Time.Value == TriLimited {
			hasLimitedTime = true
			break
		}
	}
	if !hasLimitedTime {
		return nil, false, false
	}
	var windows []WireWhen
	ctx := newClaimsEvalCtx(r)
	plan := buildDistinguishingPlacePlan(ctx, corrections, now, nil)
	actors := claimsDistinguishingActors(r)
	var countsBuf []bool
	var resBuf []MatchResult
	coversBuf := make([]bool, len(r.Groups))
	evalPlace := func(p Place) {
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
				windows = append(windows, claimEffectiveWindowAtPrecomputed(ctx, f, sessNode, countsBuf, coversBuf))
			}
		}
	}
	for _, p := range plan.anchors {
		evalPlace(p)
	}
	for i := range plan.classes {
		evalPlace(plan.classes[i].rep)
	}
	if len(windows) == 0 {
		return nil, false, false
	}

	vt = claimsUnionValidTime(windows)
	if now == "" {
		return vt, false, false
	}

	tp := TimePoint(now)
	anyActive := false
	anyNotStarted := false
	anyPastEnd := false
	for _, ww := range windows {
		if ww.Mode != WireModeLimited {
			anyActive = true
			continue
		}
		endDate := ""
		if ww.End != nil {
			endDate = strings.TrimSpace(ww.End.Date)
		}
		wvt := &entry.ValidTime{F: strings.TrimSpace(ww.Start), T: endDate}
		if Valid(wvt, tp) {
			anyActive = true
			continue
		}
		if wvt.F != "" && !Valid(&entry.ValidTime{F: wvt.F}, tp) {
			anyNotStarted = true
		} else {
			anyPastEnd = true
		}
	}
	if anyActive {
		return vt, false, false
	}
	if anyNotStarted {
		return vt, false, true
	}
	return vt, anyPastEnd, false
}

// ClaimsAllExpired evaluates per-group time expiry at now via the shared
// ClaimsEffectiveValidTime derivation, checking NoGroupReason first.
func ClaimsAllExpired(r ClaimsReading, corrections []ClaimsCorrection, now string) (expired, notYetStarted bool) {
	switch r.NoGroupReason {
	case NoGroupExpired:
		return true, false
	case NoGroupUserRejected, NoGroupUnstated:
		return false, false
	}
	if strings.TrimSpace(now) == "" {
		return false, false
	}
	_, expired, notYetStarted = ClaimsEffectiveValidTime(r, corrections, now)
	return expired, notYetStarted
}

func claimEffectiveWindowAt(r ClaimsReading, f SessionFacts) WireWhen {
	counts, _ := claimCounting(r, f)
	return claimEffectiveWindowAtWithCounts(r, f, counts)
}

func claimEffectiveWindowAtWithCounts(r ClaimsReading, f SessionFacts, counts []bool) WireWhen {
	w, n := claimTimeChoose(r, sessionPlaceNode(f), counts)
	if w < 0 {
		return WireWhen{Mode: WireModeUnstated}
	}
	now := strings.TrimSpace(f.Now)
	if n >= 0 && (now == "" || Valid(&entry.ValidTime{F: r.Groups[n].Group.LastDay()}, TimePoint(now))) {
		return WireWhen{Mode: WireModeUnstated}
	}
	return wireWhenOf(r.Groups[w].App.Time)
}

func claimsUnionValidTime(ws []WireWhen) *entry.ValidTime {
	noStart := false
	noEnd := false
	minStart := ""
	maxEnd := ""
	for _, w := range ws {
		if w.Mode != WireModeLimited {
			return nil
		}
		start := strings.TrimSpace(w.Start)
		if start == "" {
			noStart = true
		} else if minStart == "" || start < minStart {
			minStart = start
		}
		endDate := ""
		if w.End != nil {
			endDate = strings.TrimSpace(w.End.Date)
		}
		if endDate == "" {
			noEnd = true
		} else if endDate > maxEnd {
			maxEnd = endDate
		}
	}
	if noStart {
		minStart = ""
	}
	if noEnd {
		maxEnd = ""
	}
	if minStart == "" && maxEnd == "" {
		return nil
	}
	return &entry.ValidTime{F: minStart, T: maxEnd}
}
