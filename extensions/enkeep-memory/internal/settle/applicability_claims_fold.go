package settle

import (
	"sort"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// precomputedGroup holds normalized place nodes and group metadata derived once
// per ClaimsReading so repeated session evaluations avoid re-normalizing
// coordinates, rebuilding mainRootSystemSet, or cloning citations.
type precomputedGroup struct {
	limitedTo       []placeNode
	notApplicableAt []placeNode
	widenedTo       []placeNode
	usedAt          []placeNode
	mainRoots       map[string]bool
	mainSpaceNames  map[string]bool
	direct          bool
	lastDay         string
	firstDay        string
	changeDay       string
	lastDirectDay   string
}

// claimsEvalCtx is a per-evaluation precomputed view over a ClaimsReading.
// It is never persisted on exported structs (preserving reflect.DeepEqual and
// JSON output) and eliminates repeated coordinate normalization and O(G^2)
// supersession scans across session loops.
type claimsEvalCtx struct {
	r                      ClaimsReading
	groups                 []precomputedGroup
	supersedeLimitedByCond map[string][]int
}

func newClaimsEvalCtx(r ClaimsReading) *claimsEvalCtx {
	ctx := &claimsEvalCtx{
		r:      r,
		groups: make([]precomputedGroup, len(r.Groups)),
	}
	checkSupersede := r.supersede && len(r.Groups) >= 2
	for i, g := range r.Groups {
		pa := g.App.Place
		pg := &ctx.groups[i]
		if len(pa.LimitedTo) > 0 {
			pg.limitedTo = make([]placeNode, len(pa.LimitedTo))
			for j, l := range pa.LimitedTo {
				pg.limitedTo[j] = explicitPlaceNode(l)
			}
		}
		if len(pa.NotApplicableAt) > 0 {
			pg.notApplicableAt = make([]placeNode, len(pa.NotApplicableAt))
			for j, x := range pa.NotApplicableAt {
				pg.notApplicableAt[j] = explicitPlaceNode(x)
			}
		}
		if len(pa.WidenedTo) > 0 {
			pg.widenedTo = make([]placeNode, len(pa.WidenedTo))
			for j, w := range pa.WidenedTo {
				pg.widenedTo[j] = explicitPlaceNode(w)
			}
		}
		if len(pa.MainRootSystems) > 0 {
			pg.mainRoots = mainRootSystemSet(pa.MainRootSystems)
		}
		if len(pa.UsedAt) > 0 {
			pg.usedAt = make([]placeNode, len(pa.UsedAt))
			for j, u := range pa.UsedAt {
				pg.usedAt[j] = usedPlaceNode(u, pg.mainRoots)
			}
		}
		if len(pa.NotApplicableAt) > 0 {
			mset, ok := g.Input.MainSpaceNameSet.Lookup(g.Input.MainSpaceNames)
			if !ok || len(mset) == 0 {
				mset = mainNameSet(g.Input.MainSpaceNames)
			}
			pg.mainSpaceNames = mset
		}
		pg.direct = claimGroupDirect(g.Group)
		pg.lastDay = g.Group.LastDay()
		pg.firstDay = g.Group.FirstDay()
		pg.changeDay = g.Group.ChangeDay()
		if pg.direct {
			pg.lastDirectDay = pg.lastDay
		}
		if checkSupersede && pa.Value == TriLimited && pg.direct && pg.changeDay != "" {
			if ctx.supersedeLimitedByCond == nil {
				ctx.supersedeLimitedByCond = make(map[string][]int)
			}
			ctx.supersedeLimitedByCond[g.Group.K.C] = append(ctx.supersedeLimitedByCond[g.Group.K.C], i)
		}
	}
	return ctx
}

func claimOnLimitedLineNodes(limitedTo []placeNode, sess placeNode) bool {
	for _, ln := range limitedTo {
		if placeSameLine(ln, sess) || placeIndeterminate(ln, sess) {
			return true
		}
	}
	return false
}

func claimGroupCoversSessionNodes(pg *precomputedGroup, sess placeNode) bool {
	for _, un := range pg.usedAt {
		if placeSameLine(un, sess) {
			return true
		}
	}
	for _, ln := range pg.limitedTo {
		if placeSameLine(ln, sess) {
			return true
		}
	}
	return false
}

func claimPlaceNodeMainDepth(n placeNode, f SessionFacts, sessSys string, mainNames map[string]bool) int {
	c := n.coords
	if c[0] == "" || sessSys == "" || c[0] != sessSys {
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

func claimMainNamedExcludedNodes(pg *precomputedGroup, f SessionFacts, sessSys string) bool {
	if !f.MainConversation || len(pg.notApplicableAt) == 0 {
		return false
	}
	maxExcl := -1
	for _, xn := range pg.notApplicableAt {
		maxExcl = max(maxExcl, claimPlaceNodeMainDepth(xn, f, sessSys, pg.mainSpaceNames))
	}
	if maxExcl < 0 {
		return false
	}
	maxReinc := -1
	for _, wn := range pg.widenedTo {
		maxReinc = max(maxReinc, claimPlaceNodeMainDepth(wn, f, sessSys, pg.mainSpaceNames))
	}
	return maxExcl >= maxReinc
}

func claimSupersededPrecomputed(ctx *claimsEvalCtx, sess placeNode, now string) []bool {
	if ctx.supersedeLimitedByCond == nil {
		return nil
	}
	var out []bool
	for i, ge := range ctx.r.Groups {
		if ge.App.Place.Value != TriUnlimited {
			continue
		}
		cands := ctx.supersedeLimitedByCond[ge.Group.K.C]
		if len(cands) == 0 {
			continue
		}
		last := ctx.groups[i].lastDirectDay
		for _, j := range cands {
			if i == j {
				continue
			}
			if ctx.groups[j].changeDay <= last {
				continue
			}
			if active, _ := timeDimensionActive(ctx.r.Groups[j].App.Time, now); !active {
				continue
			}
			if !claimOnLimitedLineNodes(ctx.groups[j].limitedTo, sess) {
				if out == nil {
					out = make([]bool, len(ctx.r.Groups))
				}
				out[i] = true
				break
			}
		}
	}
	return out
}

func normalizeSessionActor(raw ActorRole) ActorRole {
	actor := normalizeActorRole(raw)
	if actor != "" && !isKnownActorRole(actor) {
		return ""
	}
	return actor
}

func claimCountingPrecomputed(
	ctx *claimsEvalCtx,
	f SessionFacts,
	sessNode placeNode,
	actor ActorRole,
	evalCite bool,
	needCitations bool,
	counts []bool,
	res []MatchResult,
) ([]bool, []MatchResult) {
	if c := claimCountingCounter.Load(); c != nil {
		c.Add(1)
	}
	n := len(ctx.r.Groups)
	if len(counts) != n {
		counts = make([]bool, n)
	}
	if len(res) != n {
		res = make([]MatchResult, n)
	}
	superseded := claimSupersededPrecomputed(ctx, sessNode, f.Now)
	var sessSys string
	if f.MainConversation {
		sessSys = normCoord(f.Place.System)
	}
	for i, g := range ctx.r.Groups {
		noTime := g.App
		noTime.Time = TimeApplicability{Value: TriUnstated}
		r := matchApplicabilityPrecomputed(noTime, &ctx.groups[i], f, sessNode, actor, evalCite, needCitations, false)
		if r.Shown && f.MainConversation && len(ctx.groups[i].notApplicableAt) > 0 {
			if claimMainNamedExcludedNodes(&ctx.groups[i], f, sessSys) {
				r = hiddenResult(r, HidePlaceCorrected, "corrected as not applicable at the main space")
			}
		}
		res[i] = r
		counts[i] = r.Shown && (superseded == nil || !superseded[i])
	}
	return counts, res
}

func laterPrecomputed(ctx *claimsEvalCtx, a, b int) bool {
	pa, pb := &ctx.groups[a], &ctx.groups[b]
	if pa.lastDay != pb.lastDay {
		return pa.lastDay > pb.lastDay
	}
	if pa.firstDay != pb.firstDay {
		return pa.firstDay > pb.firstDay
	}
	return ctx.r.Groups[a].Group.ID > ctx.r.Groups[b].Group.ID
}

func claimTimeChoosePrecomputed(ctx *claimsEvalCtx, sessNode placeNode, counts []bool, coversBuf []bool) (int, int) {
	n := len(ctx.r.Groups)
	if len(coversBuf) != n {
		coversBuf = make([]bool, n)
	}
	anyCovering := false
	for i := 0; i < n; i++ {
		if !counts[i] {
			coversBuf[i] = false
			continue
		}
		if claimGroupCoversSessionNodes(&ctx.groups[i], sessNode) {
			coversBuf[i] = true
			anyCovering = true
		} else {
			coversBuf[i] = false
		}
	}
	anyDirect := false
	for i := 0; i < n; i++ {
		if !counts[i] || (anyCovering && !coversBuf[i]) {
			continue
		}
		if ctx.groups[i].direct {
			anyDirect = true
			break
		}
	}
	w := -1
	for i := 0; i < n; i++ {
		if !counts[i] || (anyCovering && !coversBuf[i]) || (anyDirect && !ctx.groups[i].direct) {
			continue
		}
		if ctx.r.Groups[i].App.Time.Value == TriUnstated {
			continue
		}
		if w < 0 || laterPrecomputed(ctx, i, w) {
			w = i
		}
	}
	if w < 0 {
		return -1, -1
	}
	wLast := ctx.groups[w].lastDay
	nIdx := -1
	for i := 0; i < n; i++ {
		if !counts[i] || (anyCovering && !coversBuf[i]) || (anyDirect && !ctx.groups[i].direct) {
			continue
		}
		if !ctx.groups[i].direct || ctx.r.Groups[i].App.Time.Value != TriUnstated || ctx.groups[i].lastDay <= wLast {
			continue
		}
		if nIdx < 0 || laterPrecomputed(ctx, i, nIdx) {
			nIdx = i
		}
	}
	return w, nIdx
}

func claimWindowAtPrecomputed(ctx *claimsEvalCtx, f SessionFacts, sessNode placeNode, counts []bool, coversBuf []bool) WireWhen {
	w, n := claimTimeChoosePrecomputed(ctx, sessNode, counts, coversBuf)
	if w < 0 {
		return WireWhen{Mode: WireModeUnstated}
	}
	if n >= 0 && Valid(&entry.ValidTime{F: ctx.groups[n].lastDay}, TimePoint(strings.TrimSpace(f.Now))) {
		return WireWhen{Mode: WireModeUnstated}
	}
	return wireWhenOf(ctx.r.Groups[w].App.Time)
}

func claimEffectiveWindowAtPrecomputed(ctx *claimsEvalCtx, f SessionFacts, sessNode placeNode, counts []bool, coversBuf []bool) WireWhen {
	w, n := claimTimeChoosePrecomputed(ctx, sessNode, counts, coversBuf)
	if w < 0 {
		return WireWhen{Mode: WireModeUnstated}
	}
	now := strings.TrimSpace(f.Now)
	if n >= 0 && (now == "" || Valid(&entry.ValidTime{F: ctx.groups[n].lastDay}, TimePoint(now))) {
		return WireWhen{Mode: WireModeUnstated}
	}
	return wireWhenOf(ctx.r.Groups[w].App.Time)
}

func claimTimeActivePrecomputed(ctx *claimsEvalCtx, sessNode placeNode, now string, counts []bool, coversBuf []bool) (bool, string) {
	w, n := claimTimeChoosePrecomputed(ctx, sessNode, counts, coversBuf)
	if w < 0 {
		return true, ""
	}
	active, why := timeDimensionActive(ctx.r.Groups[w].App.Time, now)
	if active {
		return true, ""
	}
	if n >= 0 && Valid(&entry.ValidTime{F: ctx.groups[n].lastDay}, TimePoint(strings.TrimSpace(now))) {
		return true, ""
	}
	return false, why
}

// matchClaimsPrecomputed evaluates MatchClaims against a precomputed context.
// When evalCite is false, only Shown/Reason/PlaceUnverified/ActorUnverified are
// guaranteed exact (Cite is left false, saving UsedAt citation checks).
func matchClaimsPrecomputed(
	ctx *claimsEvalCtx,
	f SessionFacts,
	sessNode placeNode,
	actor ActorRole,
	evalCite bool,
	countsBuf []bool,
	resBuf []MatchResult,
	coversBuf []bool,
) (MatchResult, []bool, []MatchResult) {
	switch ctx.r.NoGroupReason {
	case NoGroupUserRejected:
		return MatchResult{Shown: false, Reason: HideUserRejected, Detail: "supporting members were marked wrong or deleted by user"}, countsBuf, resBuf
	case NoGroupExpired:
		return MatchResult{Shown: false, Reason: HideExpired, Detail: "supporting members expired"}, countsBuf, resBuf
	}
	if len(ctx.r.Groups) == 0 {
		return MatchResult{Shown: false, Reason: HidePlaceMismatch, Detail: "the entry has no readable group"}, countsBuf, resBuf
	}
	countsBuf, resBuf = claimCountingPrecomputed(ctx, f, sessNode, actor, evalCite, false, countsBuf, resBuf)
	bestIdx := -1
	var best MatchResult
	var firstHidden *MatchResult
	for i := range ctx.r.Groups {
		res := resBuf[i]
		if !res.Shown {
			if firstHidden == nil {
				h := res
				firstHidden = &h
			}
			continue
		}
		if !countsBuf[i] {
			if firstHidden == nil {
				h := hiddenResult(res, HidePlaceMismatch, "superseded by a later direct change limited elsewhere")
				firstHidden = &h
			}
			continue
		}
		if bestIdx < 0 || (evalCite && claimResultBetter(res, best)) {
			bestIdx = i
			best = res
		}
	}
	if bestIdx < 0 {
		return *firstHidden, countsBuf, resBuf
	}
	if active, why := claimTimeActivePrecomputed(ctx, sessNode, f.Now, countsBuf, coversBuf); !active {
		return hiddenResult(best, HideExpired, why), countsBuf, resBuf
	}
	return best, countsBuf, resBuf
}

// CheckFoldNoSend is the O(G) pure predicate that reports whether FoldForWire
// would omit the entry (w.NoSend) and its exact FoldNoSend* / NoGroup* reason,
// without building wire blocks, running foldWhen, or running any session matrix.
//
// Semantic equivalence with FoldForWire(r, corrections, now, hubReincluded):
//   - NoGroupUserRejected / NoGroupExpired / empty groups match foldForWire
//     directly;
//   - all groups excluded everywhere -> FoldNoSendExcludedEverywhere;
//   - >32 user-grade exclusions (via foldExcluded) -> FoldNoSendUserExclusionsOver32;
//   - foldWho, foldWhen, claimsFoldSelfCheck, and the hubReincluded narrowing
//     fallback never flip NoSend (downgrading hubReincluded from true to false
//     can only drop exclusions, never push surviving user exclusions over 32).
func CheckFoldNoSend(r ClaimsReading, corrections []ClaimsCorrection, hubReincluded bool) (noSend bool, reason string) {
	switch r.NoGroupReason {
	case NoGroupUserRejected:
		return true, NoGroupUserRejected
	case NoGroupExpired:
		return true, NoGroupExpired
	case NoGroupUnstated:
		if len(r.Groups) == 0 {
			r.Groups = []ClaimGroupReading{syntheticUnstatedGroup(ClaimsContext{ID: r.ID, Corrections: corrections})}
		}
	}
	if len(r.Groups) == 0 {
		return true, FoldNoSendNoGroups
	}
	anyLive := false
	for _, g := range r.Groups {
		if claimGroupLive(g) {
			anyLive = true
			break
		}
	}
	if !anyLive {
		return true, FoldNoSendExcludedEverywhere
	}
	if len(corrections) == 0 {
		return false, ""
	}
	live := claimLiveGroups(r)
	var w WireApplicability
	foldExcluded(&w, live, corrections, hubReincluded)
	return w.NoSend, w.NoSendReason
}

// ---------------------------------------------------------------------------
// Distinguishing actor and place equivalence-class compression
// ---------------------------------------------------------------------------

// claimsDistinguishingActors returns the minimal set of session actors that
// exercises every distinct actor-matching behavior across r.Groups:
//   - when no group has any actor constraint or exclusion, a single known role
//     suffices (all 5 roles yield identical counting sets);
//   - otherwise, every explicitly referenced known role, plus at most one
//     representative unreferenced known role, plus the unknown empty role "".
func claimsDistinguishingActors(r ClaimsReading) []ActorRole {
	return claimsDistinguishingActorsForWire(r, nil)
}

func claimsDistinguishingActorsForWire(r ClaimsReading, w *WireApplicability) []ActorRole {
	hasConstraint := false
	var explicit [4]bool // main, leader, worker, background
	mark := func(role ActorRole) {
		switch normalizeActorRole(role) {
		case ActorMain:
			explicit[0] = true
		case ActorLeader:
			explicit[1] = true
		case ActorWorker:
			explicit[2] = true
		case ActorBackground:
			explicit[3] = true
		}
	}
	for _, g := range r.Groups {
		aa := g.App.Actor
		if aa.ExcludeAll || len(aa.Excluded) > 0 || (aa.Value == TriLimited && len(aa.LimitedTo) > 0) {
			hasConstraint = true
		}
		for _, x := range aa.LimitedTo {
			mark(x)
		}
		for _, x := range aa.Excluded {
			mark(x)
		}
		for _, x := range aa.WidenedTo {
			mark(x)
		}
	}
	if w != nil && w.Who.Mode == WireModeLimited && len(w.Who.Executors) > 0 {
		hasConstraint = true
		for _, e := range w.Who.Executors {
			mark(ActorRole(e))
		}
	}
	if !hasConstraint {
		return []ActorRole{ActorMain}
	}
	known := [4]ActorRole{ActorMain, ActorLeader, ActorWorker, ActorBackground}
	out := make([]ActorRole, 0, 5)
	addedOther := false
	for i, role := range known {
		if explicit[i] {
			out = append(out, role)
		} else if !addedOther {
			out = append(out, role)
			addedOther = true
		}
	}
	out = append(out, "")
	return out
}

type placeEquivClass struct {
	rep     Place
	members []Place
}

type distinguishingPlacePlan struct {
	anchors []Place
	classes []placeEquivClass
}

func placeCoordMask(c [4]string) byte {
	var m byte
	if c[1] != "" {
		m |= 1
	}
	if c[2] != "" {
		m |= 2
	}
	if c[3] != "" {
		m |= 4
	}
	return m
}

func addCoordSet(m map[string]map[string]bool, sys, val string) {
	if sys == "" || val == "" {
		return
	}
	sub := m[sys]
	if sub == nil {
		sub = make(map[string]bool)
		m[sys] = sub
	}
	sub[val] = true
}

func hasCoordSet(m map[string]map[string]bool, sys, val string) bool {
	if sys == "" || val == "" {
		return false
	}
	return m[sys][val]
}

func markOwnerCoord(m map[string]map[string]int, sys, val string, owner int) {
	if sys == "" || val == "" {
		return
	}
	sub := m[sys]
	if sub == nil {
		sub = make(map[string]int)
		m[sys] = sub
	}
	if cur, ok := sub[val]; !ok {
		sub[val] = owner
	} else if cur != owner {
		sub[val] = -1
	}
}

func ownerOfCoord(m map[string]map[string]int, sys, val string) int {
	if sys == "" || val == "" {
		return 0
	}
	return m[sys][val]
}

func groupPlaceConstraintSig(pa PlaceApplicability) string {
	if pa.Value == TriUnstated && !pa.ExcludeAll && !pa.SystemUnknown &&
		len(pa.LimitedTo) == 0 && len(pa.NotApplicableAt) == 0 && len(pa.WidenedTo) == 0 &&
		len(pa.MainRootSystems) == 0 {
		return "U"
	}
	var b strings.Builder
	b.WriteString(string(pa.Value))
	if pa.ExcludeAll {
		b.WriteString("|EA")
	}
	if pa.SystemUnknown {
		b.WriteString("|SU")
	}
	if len(pa.LimitedTo) > 0 {
		b.WriteString("|L:")
		b.WriteString(placeSetKey(pa.LimitedTo))
	}
	if len(pa.NotApplicableAt) > 0 {
		b.WriteString("|N:")
		b.WriteString(placeSetKey(pa.NotApplicableAt))
	}
	if len(pa.WidenedTo) > 0 {
		b.WriteString("|W:")
		b.WriteString(placeSetKey(pa.WidenedTo))
	}
	if len(pa.MainRootSystems) > 0 {
		ms := make([]string, 0, len(pa.MainRootSystems))
		for _, s := range pa.MainRootSystems {
			if ns := normCoord(s); ns != "" {
				ms = append(ms, ns)
			}
		}
		if len(ms) > 0 {
			sort.Strings(ms)
			b.WriteString("|MR:")
			for i, s := range ms {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteString(s)
			}
		}
	}
	return b.String()
}

func groupActorConstraintSig(aa ActorApplicability) string {
	if aa.Value == TriUnstated && !aa.ExcludeAll &&
		len(aa.LimitedTo) == 0 && len(aa.Excluded) == 0 && len(aa.WidenedTo) == 0 {
		return "U"
	}
	var b strings.Builder
	b.WriteString(string(aa.Value))
	if aa.ExcludeAll {
		b.WriteString("|EA")
	}
	if len(aa.LimitedTo) > 0 {
		b.WriteString("|L:")
		b.WriteString(roleSetKey(aa.LimitedTo))
	}
	if len(aa.Excluded) > 0 {
		b.WriteString("|X:")
		b.WriteString(roleSetKey(aa.Excluded))
	}
	if len(aa.WidenedTo) > 0 {
		b.WriteString("|W:")
		b.WriteString(roleSetKey(aa.WidenedTo))
	}
	return b.String()
}

func markCoordSig(m map[string]map[string]string, sys, val, sig string) {
	if sys == "" || val == "" {
		return
	}
	sub := m[sys]
	if sub == nil {
		sub = make(map[string]string)
		m[sys] = sub
	}
	if cur, ok := sub[val]; !ok {
		sub[val] = sig
	} else if cur != sig {
		sub[val] = "\x00mixed"
	}
}

func coordSigOf(m map[string]map[string]string, sys, val string) string {
	if sys == "" || val == "" {
		return ""
	}
	return m[sys][val]
}

func markCoordShape(m map[string]map[string]uint8, sys, val string, mask byte) {
	if sys == "" || val == "" {
		return
	}
	sub := m[sys]
	if sub == nil {
		sub = make(map[string]uint8)
		m[sys] = sub
	}
	sub[val] |= uint8(1) << mask
}

func coordShapeOf(m map[string]map[string]uint8, sys, val string) uint8 {
	if sys == "" || val == "" {
		return 0
	}
	return m[sys][val]
}

// buildDistinguishingPlacePlan partitions claimCandidateSessions(ctx.r, corrections)
// (plus any extraAnchors such as w.Where.Places for self-check) into exact anchor
// places (evaluated individually) and equivalence classes of non-anchor UsedAt
// places (where every member of a class is mathematically guaranteed to yield
// the identical counting set, citation status, and winning time window for
// every actor).
func buildDistinguishingPlacePlan(
	ctx *claimsEvalCtx,
	corrections []ClaimsCorrection,
	now string,
	extraAnchors []Place,
) distinguishingPlacePlan {
	return buildDistinguishingPlacePlanEx(ctx, corrections, now, extraAnchors, nil, false)
}

// buildDistinguishingPlacePlanEx is buildDistinguishingPlacePlan with optional
// coordinate-only anchors (extraCoordPlaces, e.g. w.Where.Excluded,
// w.Where.Reincluded, and mainNames, which refine equivalence classes without
// adding candidate places or systems) and selfCheckTruncated (which refines
// otherSpace classes when w.Where.Places is cap-truncated).
//
// Invariants matching claimCandidateSessions exactly:
//   - systems is populated from group places only (plus default SystemPersona),
//     never from corrections, extraAnchors, or extraCoordPlaces;
//   - Place{System: s} is added only via withAncestors when a group or correction
//     names a place in system s (never unconditionally for default SystemPersona);
//   - places are deduplicated in exact claimCandidateSessions order (UsedAt,
//     LimitedTo, NotApplicableAt, WidenedTo per group, then corrections, then
//     per-system unrelated, then extraAnchors) so display casing is identical.
func buildDistinguishingPlacePlanEx(
	ctx *claimsEvalCtx,
	corrections []ClaimsCorrection,
	now string,
	extraAnchors []Place,
	extraCoordPlaces []Place,
	selfCheckTruncated bool,
) distinguishingPlacePlan {
	systems := map[string]bool{SystemPersona: true}
	anchorSpaces := map[string]map[string]bool{}
	anchorProjects := map[string]map[string]bool{}
	anchorTasks := map[string]map[string]bool{}

	usedSpaceOwner := map[string]map[string]int{}
	usedProjectOwner := map[string]map[string]int{}
	usedSpaceSig := map[string]map[string]string{}
	usedProjectSig := map[string]map[string]string{}
	usedTaskSig := map[string]map[string]string{}
	usedSpaceShape := map[string]map[string]uint8{}
	usedProjectShape := map[string]map[string]uint8{}
	usedTaskShape := map[string]map[string]uint8{}
	usedProjectEmptySpace := map[string]map[string]bool{}
	usedTaskEmptySpace := map[string]map[string]bool{}
	sysHasRootGroup := map[string]bool{}

	markAnchorCoords := func(p Place, addSystem bool) {
		c := placeCoords(p)
		if c[0] == "" {
			return
		}
		if addSystem {
			systems[c[0]] = true
		}
		addCoordSet(anchorSpaces, c[0], c[1])
		addCoordSet(anchorProjects, c[0], c[2])
		addCoordSet(anchorTasks, c[0], c[3])
	}

	tp := TimePoint(strings.TrimSpace(now))
	timeDaySet := map[string]bool{}
	timeDayCounts := map[string]int{}
	anyFutureDirectUnstated := false

	for i, g := range ctx.r.Groups {
		pa := g.App.Place
		pg := &ctx.groups[i]
		for _, set := range [][]Place{pa.LimitedTo, pa.NotApplicableAt, pa.WidenedTo} {
			for _, p := range set {
				markAnchorCoords(p, true)
			}
		}
		// LimitedTo system-root nodes cover every concrete session in their
		// system via claimGroupCoversSessionNodes and can compete in claimTimeChoose.
		for _, ln := range pg.limitedTo {
			if ln.kind == placeKindSystemRoot && ln.coords[0] != "" {
				sysHasRootGroup[ln.coords[0]] = true
			}
		}
		if g.App.Time.Value != TriUnstated {
			timeDaySet[pg.lastDay] = true
			timeDayCounts[pg.lastDay]++
		} else if pg.direct && strings.TrimSpace(now) != "" && !Valid(&entry.ValidTime{F: pg.lastDay}, tp) {
			anyFutureDirectUnstated = true
		}
	}
	for _, c := range corrections {
		if c.Event.Place != nil {
			markAnchorCoords(*c.Event.Place, false)
		}
	}
	for _, p := range extraAnchors {
		markAnchorCoords(p, false)
	}
	for _, p := range extraCoordPlaces {
		markAnchorCoords(p, false)
	}

	timeBearingDays := make([]string, 0, len(timeDaySet))
	for d := range timeDaySet {
		timeBearingDays = append(timeBearingDays, d)
	}
	sort.Strings(timeBearingDays)

	// Per-group equivalence signature (without mayCompete day suffix).
	groupBaseSig := make([]string, len(ctx.r.Groups))
	for gi, g := range ctx.r.Groups {
		pg := &ctx.groups[gi]
		var b strings.Builder
		b.WriteString(groupPlaceConstraintSig(g.App.Place))
		b.WriteByte('\x1e')
		b.WriteString(groupActorConstraintSig(g.App.Actor))
		b.WriteByte('\x1e')
		if pg.direct {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
		b.WriteByte('\x1e')
		b.WriteString(string(g.App.Time.Value))
		b.WriteByte('\x1e')
		b.WriteString(strconv.Itoa(int(claimGroupRestrictionGrade(g.Group, claimDimWhen))))
		b.WriteByte('\x1e')
		if g.App.Time.Value != TriUnstated {
			b.WriteString(wireWhenKey(wireWhenOf(g.App.Time)))
		} else if pg.direct {
			validNow := strings.TrimSpace(now) == "" || Valid(&entry.ValidTime{F: pg.lastDay}, tp)
			if validNow {
				b.WriteByte('V')
			} else {
				b.WriteByte('F')
			}
			beats := sort.SearchStrings(timeBearingDays, pg.lastDay)
			b.WriteString(strconv.Itoa(beats))
			if anyFutureDirectUnstated {
				b.WriteByte(':')
				b.WriteString(pg.lastDay)
			}
		}
		if ctx.supersedeLimitedByCond != nil && g.App.Place.Value == TriUnlimited {
			b.WriteByte('\x1e')
			b.WriteString(g.Group.K.C)
			b.WriteByte(':')
			b.WriteString(pg.lastDirectDay)
		}
		groupBaseSig[gi] = b.String()

		for _, un := range pg.usedAt {
			c := un.coords
			if c[0] == "" {
				continue
			}
			systems[c[0]] = true
			if un.kind == placeKindSystemRoot {
				sysHasRootGroup[c[0]] = true
			}
			markOwnerCoord(usedSpaceOwner, c[0], c[1], gi+1)
			markOwnerCoord(usedProjectOwner, c[0], c[2], gi+1)
			sigForCoord := groupBaseSig[gi]
			if g.App.Time.Value != TriUnstated {
				sigForCoord = sigForCoord + "\x1eD:" + pg.lastDay
			}
			markCoordSig(usedSpaceSig, c[0], c[1], sigForCoord)
			markCoordSig(usedProjectSig, c[0], c[2], sigForCoord)
			markCoordSig(usedTaskSig, c[0], c[3], sigForCoord)
			mask := placeCoordMask(c)
			markCoordShape(usedSpaceShape, c[0], c[1], mask)
			markCoordShape(usedProjectShape, c[0], c[2], mask)
			markCoordShape(usedTaskShape, c[0], c[3], mask)
			if c[1] == "" {
				addCoordSet(usedProjectEmptySpace, c[0], c[2])
				addCoordSet(usedTaskEmptySpace, c[0], c[3])
			}
		}
	}

	seen := map[string]bool{}
	var anchors []Place
	addAnchor := func(p Place) {
		p = cleanPlace(p)
		if normCoord(p.System) == "" {
			return
		}
		k := placeKey(p)
		if !seen[k] {
			seen[k] = true
			anchors = append(anchors, p)
		}
	}
	addWithAncestors := func(p Place, sink func(Place)) {
		sink(Place{System: p.System})
		if strings.TrimSpace(p.Space) != "" {
			sink(Place{System: p.System, Space: p.Space})
		}
		if strings.TrimSpace(p.Project) != "" {
			sink(Place{System: p.System, Project: p.Project})
			sink(Place{System: p.System, Space: p.Space, Project: p.Project})
			sink(Place{System: p.System, Space: claimsOtherSpace, Project: p.Project})
		}
		if strings.TrimSpace(p.Task) != "" {
			sink(p)
			if strings.TrimSpace(p.Space) != "" {
				o := p
				o.Space = claimsOtherSpace
				sink(o)
			}
		}
	}

	classIdxByKey := map[string]int{}
	var classes []placeEquivClass
	addToClass := func(ck string, p Place) {
		idx, ok := classIdxByKey[ck]
		if !ok {
			idx = len(classes)
			classIdxByKey[ck] = idx
			classes = append(classes, placeEquivClass{})
		}
		classes[idx].members = append(classes[idx].members, p)
	}

	// Iterate in exact claimCandidateSessions order so every placeKey keeps the
	// identical first-seen display casing:
	//   for each group: UsedAt, LimitedTo, NotApplicableAt, WidenedTo
	//   then corrections
	//   then per-system unrelated
	//   then extraAnchors (w.Where.Places).
	for gi, g := range ctx.r.Groups {
		owner := gi + 1
		pg := &ctx.groups[gi]
		pa := g.App.Place
		for _, u := range pa.UsedAt {
			addWithAncestors(u, func(q Place) {
				q = cleanPlace(q)
				if normCoord(q.System) == "" {
					return
				}
				qk := placeKey(q)
				if seen[qk] {
					return
				}
				if wirePlaceEmptyBelowSystem(q) {
					addAnchor(q)
					return
				}
				qc := placeCoords(q)
				sys := qc[0]
				if qc[1] == claimsOtherSpace {
					if (qc[2] != "" && (hasCoordSet(anchorProjects, sys, qc[2]) ||
						hasCoordSet(usedProjectEmptySpace, sys, qc[2]))) ||
						(qc[3] != "" && (hasCoordSet(anchorTasks, sys, qc[3]) ||
							hasCoordSet(usedTaskEmptySpace, sys, qc[3]))) {
						addAnchor(q)
						return
					}
					if selfCheckTruncated {
						var oSig string
						var oShape uint8
						if qc[3] != "" {
							oSig = coordSigOf(usedTaskSig, sys, qc[3])
							oShape = coordShapeOf(usedTaskShape, sys, qc[3])
						} else {
							oSig = coordSigOf(usedProjectSig, sys, qc[2])
							oShape = coordShapeOf(usedProjectShape, sys, qc[2])
						}
						if oSig == "" || oSig == "\x00mixed" {
							addAnchor(q)
							return
						}
						sharedPr := ""
						if qc[3] != "" && qc[2] != "" && ownerOfCoord(usedProjectOwner, sys, qc[2]) != owner {
							sharedPr = qc[2]
						}
						seen[qk] = true
						ck := "other\x1f" + sys + "\x1f" + sharedPr + "\x1f" +
							strconv.Itoa(int(placeCoordMask(qc))) + "\x1f" +
							strconv.Itoa(int(oShape)) + "\x1f" + oSig
						addToClass(ck, q)
						return
					}
					seen[qk] = true
					ck := "other\x1f" + sys + "\x1f" + strconv.Itoa(int(placeCoordMask(qc)))
					addToClass(ck, q)
					return
				}

				finest := finestLevel(qc)
				var finestAnchor bool
				var finestSig string
				var finestShape uint8
				switch finest {
				case 1:
					finestAnchor = hasCoordSet(anchorSpaces, sys, qc[1])
					finestSig = coordSigOf(usedSpaceSig, sys, qc[1])
					finestShape = coordShapeOf(usedSpaceShape, sys, qc[1])
				case 2:
					finestAnchor = hasCoordSet(anchorProjects, sys, qc[2])
					finestSig = coordSigOf(usedProjectSig, sys, qc[2])
					finestShape = coordShapeOf(usedProjectShape, sys, qc[2])
				case 3:
					finestAnchor = hasCoordSet(anchorTasks, sys, qc[3])
					finestSig = coordSigOf(usedTaskSig, sys, qc[3])
					finestShape = coordShapeOf(usedTaskShape, sys, qc[3])
				default:
					addAnchor(q)
					return
				}
				if finestAnchor || finestSig == "" || finestSig == "\x00mixed" {
					addAnchor(q)
					return
				}

				sharedSp := ""
				if qc[1] != "" && (hasCoordSet(anchorSpaces, sys, qc[1]) || ownerOfCoord(usedSpaceOwner, sys, qc[1]) != owner) {
					sharedSp = qc[1]
				}
				sharedPr := ""
				if qc[2] != "" && (hasCoordSet(anchorProjects, sys, qc[2]) || ownerOfCoord(usedProjectOwner, sys, qc[2]) != owner) {
					sharedPr = qc[2]
				}
				mayCompete := sysHasRootGroup[sys] || sharedSp != "" || sharedPr != ""
				if mayCompete && g.App.Time.Value != TriUnstated && timeDayCounts[pg.lastDay] > 1 {
					// Tie-breaking between equal LastDays depends on (FirstDay, ID).
					addAnchor(q)
					return
				}
				sig := groupBaseSig[gi]
				if mayCompete && g.App.Time.Value != TriUnstated {
					sig = sig + "\x1eD:" + pg.lastDay
				}
				seen[qk] = true
				ck := "used\x1f" + sys + "\x1f" + sharedSp + "\x1f" + sharedPr + "\x1f" +
					strconv.Itoa(int(placeCoordMask(qc))) + "\x1f" +
					strconv.Itoa(int(finestShape)) + "\x1f" + sig
				addToClass(ck, q)
			})
		}
		for _, set := range [][]Place{pa.LimitedTo, pa.NotApplicableAt, pa.WidenedTo} {
			for _, p := range set {
				addWithAncestors(p, addAnchor)
			}
		}
	}
	for _, c := range corrections {
		if c.Event.Place != nil {
			addWithAncestors(*c.Event.Place, addAnchor)
		}
	}
	for s := range systems {
		addAnchor(Place{System: s, Project: claimsUnrelatedPlace})
	}
	for _, p := range extraAnchors {
		addAnchor(p)
	}

	sort.SliceStable(anchors, func(i, j int) bool { return placeKey(anchors[i]) < placeKey(anchors[j]) })
	for i := range classes {
		sort.SliceStable(classes[i].members, func(a, b int) bool {
			return placeKey(classes[i].members[a]) < placeKey(classes[i].members[b])
		})
		classes[i].rep = classes[i].members[0]
	}
	return distinguishingPlacePlan{
		anchors: anchors,
		classes: classes,
	}
}

// ---------------------------------------------------------------------------
// Precomputed Hub wire matcher for narrowing & full self-checks
// ---------------------------------------------------------------------------

type precomputedWire struct {
	w          WireApplicability
	excluded   []hubNode
	reincluded []hubNode
	places     []hubNode
	exclIDs    []string
	reincIDs   []string
}

func newPrecomputedWire(w WireApplicability) precomputedWire {
	pw := precomputedWire{w: w}
	if len(w.Where.Excluded) > 0 {
		pw.excluded = make([]hubNode, len(w.Where.Excluded))
		pw.exclIDs = make([]string, len(w.Where.Excluded))
		for i, x := range w.Where.Excluded {
			pw.excluded[i] = hubReferenceNode(x, HubSystemPersona)
			pw.exclIDs[i] = hubCoord(x.ID)
		}
	}
	if len(w.Where.Reincluded) > 0 {
		pw.reincluded = make([]hubNode, len(w.Where.Reincluded))
		pw.reincIDs = make([]string, len(w.Where.Reincluded))
		for i, n := range w.Where.Reincluded {
			pw.reincluded[i] = hubReferenceNode(n, HubSystemPersona)
			pw.reincIDs[i] = hubCoord(n.ID)
		}
	}
	if len(w.Where.Places) > 0 {
		pw.places = make([]hubNode, len(w.Where.Places))
		for i, p := range w.Where.Places {
			pw.places[i] = hubReferenceNode(p, HubSystemPersona)
		}
	}
	return pw
}

func hubCoverDepthPrecomputed(n WirePlace, rn hubNode, id string, f SessionFacts, sess hubNode, mainNames map[string]bool) int {
	if f.MainConversation {
		if n.Kind == WirePlaceSystem {
			if sys := sess.coords[0]; sys != "" && id == sys {
				return 0
			}
			return -1
		}
		if sess.coords[0] != HubSystemPersona {
			return -1
		}
		switch n.Kind {
		case WirePlaceSpace:
			return mainNamedDepth(1, id, f, mainNames)
		case WirePlaceTask:
			return mainNamedDepth(3, id, f, mainNames)
		}
		return -1
	}
	switch hubCompare(rn, sess) {
	case hubPlaceEqual, hubPlaceAncestor:
		return hubFinest(rn.coords)
	}
	return -1
}

func wireMatchPrecomputed(pw *precomputedWire, f SessionFacts, sess hubNode, mainNames map[string]bool, ignoreExcl bool) bool {
	w := &pw.w
	if w.NoSend {
		return false
	}
	if !ignoreExcl {
		maxExcl, maxReinc := -1, -1
		for i, x := range w.Where.Excluded {
			maxExcl = max(maxExcl, hubCoverDepthPrecomputed(x, pw.excluded[i], pw.exclIDs[i], f, sess, mainNames))
		}
		for i, n := range w.Where.Reincluded {
			maxReinc = max(maxReinc, hubCoverDepthPrecomputed(n, pw.reincluded[i], pw.reincIDs[i], f, sess, mainNames))
		}
		if maxExcl >= 0 && maxExcl >= maxReinc {
			return false
		}
	}
	if w.Where.Mode == WireModeLimited && len(pw.places) > 0 {
		ok := false
		for _, rn := range pw.places {
			switch hubCompare(rn, sess) {
			case hubPlaceEqual, hubPlaceAncestor, hubPlaceDescendant, hubPlaceUnknown:
				ok = true
			}
			if ok {
				break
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
					break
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

func wireWhereCitePrecomputed(pw *precomputedWire, sess hubNode) bool {
	if pw.w.Where.Mode != WireModeUnstated || len(pw.places) == 0 {
		return false
	}
	for _, rn := range pw.places {
		switch hubCompare(rn, sess) {
		case hubPlaceEqual, hubPlaceAncestor:
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Online trivial fast-path and equivalence-class compressed self-check
// ---------------------------------------------------------------------------

// knownActorRoleMask encodes a non-empty slice of known actor roles into a
// 4-bit mask; returns (0, false) if roles is empty or contains an unknown role.
func knownActorRoleMask(roles []ActorRole) (uint8, bool) {
	if len(roles) == 0 {
		return 0, false
	}
	var mask uint8
	for _, r := range roles {
		switch normalizeActorRole(r) {
		case ActorMain:
			mask |= 1 << 0
		case ActorLeader:
			mask |= 1 << 1
		case ActorWorker:
			mask |= 1 << 2
		case ActorBackground:
			mask |= 1 << 3
		default:
			return 0, false
		}
	}
	return mask, mask != 0
}

func wireExecutorsMask(executors []string) (uint8, bool) {
	if len(executors) == 0 {
		return 0, false
	}
	var mask uint8
	for _, e := range executors {
		switch hubCoord(e) {
		case string(ActorMain):
			mask |= 1 << 0
		case string(ActorLeader):
			mask |= 1 << 1
		case string(ActorWorker):
			mask |= 1 << 2
		case string(ActorBackground):
			mask |= 1 << 3
		default:
			return 0, false
		}
	}
	return mask, mask != 0
}

func hasPersonaMainRoot(roots []string) bool {
	for _, s := range roots {
		if normCoord(s) == SystemPersona {
			return true
		}
	}
	return false
}

// isSimplePersonaPlace reports whether p lies in SystemPersona with at most one
// sub-system coordinate (root, space-only, project-only, or task-only) and no
// synthetic claimsOtherSpace sentinel. For such places, wireFinest/hubCompare
// is provably isomorphic to explicitPlaceNode/placeCompare on every session.
func isSimplePersonaPlace(p Place) bool {
	c := placeCoords(p)
	if c[0] != SystemPersona {
		return false
	}
	sub := 0
	if c[1] != "" {
		if c[1] == claimsOtherSpace {
			return false
		}
		sub++
	}
	if c[2] != "" {
		sub++
	}
	if c[3] != "" {
		sub++
	}
	return sub <= 1
}

// isSimplePersonaUsedPlace reports whether a UsedAt origin place projects
// losslessly to a Hub citation place (simple SystemPersona place, and when
// bare system-only, backed by SystemPersona in MainRootSystems).
func isSimplePersonaUsedPlace(p Place, mainRootPersona bool) bool {
	if !isSimplePersonaPlace(p) {
		return false
	}
	if wirePlaceEmptyBelowSystem(p) && !mainRootPersona {
		return false
	}
	return true
}

// claimsFoldIsTrivialSingleGroup reports whether a fold is provably exact at
// every candidate session with zero session probes:
//  1. a clean single-group or actor-uniform multi-group fold with no
//     corrections, exclusions, widenings, time limits, or lossy wire
//     projections where all groups share one exact place kind (all
//     TriUnlimited, all TriLimited over simple SystemPersona places, or all
//     TriUnstated either all citation-free or all over simple SystemPersona
//     UsedAt places); or
//  2. an unconditional all-persona / unlimited fold with no corrections,
//     exclusions, widenings, or time limits where an unsuperseded unrestricted
//     guarantor group guarantees got==want==true and gotCite==wantCite==false
//     at every candidate session.
func claimsFoldIsTrivialSingleGroup(w *WireApplicability, r, live ClaimsReading, corrections []ClaimsCorrection) bool {
	if !isDefaultWireUsedNodeFn() || len(r.Groups) == 0 || len(live.Groups) == 0 {
		return false
	}
	if len(corrections) != 0 || len(w.Where.Excluded) != 0 || len(w.Where.Reincluded) != 0 ||
		len(w.ReadingExcluded) != 0 || w.When.Mode == WireModeLimited {
		return false
	}

	// Fast Path 1: clean single-group or actor-uniform multi-group fold with
	// zero pre-existing inexactness and uniform place kind.
	if len(r.Groups) == len(live.Groups) && len(w.Inexact) == 0 {
		g0 := live.Groups[0]
		firstPlaceVal := g0.App.Place.Value
		firstActorLimited := g0.App.Actor.Value == TriLimited
		var expectedActorMask uint8
		actorOK := true
		if firstActorLimited {
			var okA bool
			expectedActorMask, okA = knownActorRoleMask(g0.App.Actor.LimitedTo)
			wireMask, okW := wireExecutorsMask(w.Who.Executors)
			if !okA || !okW || w.Who.Mode != WireModeLimited || expectedActorMask != wireMask {
				actorOK = false
			}
		} else if w.Who.Mode == WireModeLimited {
			actorOK = false
		}

		if actorOK {
			uniform := true
			allCitationFree := firstPlaceVal == TriUnstated
			allHaveUsedAt := firstPlaceVal == TriUnstated
			for _, g := range live.Groups {
				pa := g.App.Place
				aa := g.App.Actor
				ta := g.App.Time
				if pa.ExcludeAll || len(pa.NotApplicableAt) != 0 || len(pa.WidenedTo) != 0 || pa.SystemUnknown ||
					aa.ExcludeAll || len(aa.Excluded) != 0 || len(aa.WidenedTo) != 0 ||
					ta.Value == TriLimited {
					uniform = false
					break
				}
				if pa.Value != firstPlaceVal {
					uniform = false
					break
				}
				if firstActorLimited {
					if aa.Value != TriLimited {
						uniform = false
						break
					}
					mask, ok := knownActorRoleMask(aa.LimitedTo)
					if !ok || mask != expectedActorMask {
						uniform = false
						break
					}
				} else if aa.Value == TriLimited {
					uniform = false
					break
				}
				switch firstPlaceVal {
				case TriUnlimited:
					if w.Where.Mode != WireModeAny {
						uniform = false
					}
				case TriLimited:
					if w.Where.Mode != WireModeLimited || len(pa.LimitedTo) == 0 || len(w.Where.Places) == 0 {
						uniform = false
						break
					}
					for _, l := range pa.LimitedTo {
						if !isSimplePersonaPlace(l) {
							uniform = false
							break
						}
					}
				default: // TriUnstated
					if w.Where.Mode != WireModeUnstated {
						uniform = false
						break
					}
					if len(pa.UsedAt) != 0 || len(g.App.Citations) != 0 {
						allCitationFree = false
					}
					if len(pa.UsedAt) == 0 {
						allHaveUsedAt = false
					} else {
						mainRootPersona := hasPersonaMainRoot(pa.MainRootSystems)
						for _, u := range pa.UsedAt {
							if !isSimplePersonaUsedPlace(u, mainRootPersona) {
								allHaveUsedAt = false
								break
							}
						}
					}
				}
				if !uniform {
					break
				}
			}
			if uniform {
				switch firstPlaceVal {
				case TriUnlimited, TriLimited:
					return true
				default: // TriUnstated
					if (allCitationFree && len(w.Where.Places) == 0) ||
						(allHaveUsedAt && len(w.Where.Places) > 0) {
						return true
					}
				}
			}
		}
	}

	// Fast Path 2: unconditional guarantor fold. When every group has no
	// exclusions, widenings, unknown systems, or time limits and at least one
	// unrestricted guarantor group guarantees got==want==true and
	// gotCite==wantCite==false across all candidate sessions.
	if w.Who.Mode == WireModeLimited {
		return false
	}
	wireAny := w.Where.Mode == WireModeAny
	wireAllPersona := w.Where.Mode == WireModeUnstated && wirePlacesHasSystem(w.Where.Places, HubSystemPersona)
	if !wireAny && !wireAllPersona {
		return false
	}
	anyLimited := false
	hasUnlimitedGuarantor := false
	hasPersonaRootGuarantor := false
	allPersonaSystems := true
	for _, g := range r.Groups {
		pa := g.App.Place
		aa := g.App.Actor
		if g.App.Time.Value == TriLimited || pa.ExcludeAll || pa.SystemUnknown ||
			len(pa.NotApplicableAt) != 0 || len(pa.WidenedTo) != 0 ||
			aa.ExcludeAll || len(aa.Excluded) != 0 || len(aa.WidenedTo) != 0 {
			return false
		}
		if pa.Value == TriLimited {
			anyLimited = true
		}
		if allPersonaSystems {
			for _, p := range pa.UsedAt {
				if s := normCoord(p.System); s != "" && s != SystemPersona {
					allPersonaSystems = false
					break
				}
			}
		}
		if allPersonaSystems {
			for _, p := range pa.LimitedTo {
				if s := normCoord(p.System); s != "" && s != SystemPersona {
					allPersonaSystems = false
					break
				}
			}
		}
		if aa.Value == TriLimited {
			continue
		}
		if wireAny && pa.Value == TriUnlimited {
			hasUnlimitedGuarantor = true
		}
		if wireAllPersona && !hasPersonaRootGuarantor && pa.Value == TriUnstated && hasPersonaMainRoot(pa.MainRootSystems) {
			for _, u := range pa.UsedAt {
				if normCoord(u.System) == SystemPersona && wirePlaceEmptyBelowSystem(u) {
					hasPersonaRootGuarantor = true
					break
				}
			}
		}
	}
	if wireAny && hasUnlimitedGuarantor && (!r.supersede || !anyLimited) {
		return true
	}
	return wireAllPersona && allPersonaSystems && hasPersonaRootGuarantor
}

func wirePlaceMatchesUnspacedPrecomputed(pw *precomputedWire, hubSess hubNode) bool {
	for i, n := range pw.w.Where.Places {
		if n.Kind != WirePlaceProject && n.Kind != WirePlaceTask {
			continue
		}
		switch hubCompare(pw.places[i], hubSess) {
		case hubPlaceEqual, hubPlaceAncestor:
			return true
		}
	}
	return false
}

func wireGroupSuppressesAtPrecomputed(pg *precomputedGroup, g ClaimGroupReading, mode string, inPlaces map[string]bool, hubSess hubNode) bool {
	a := g.App
	if mode == WireModeAny {
		return a.Place.Value == TriUnlimited
	}
	if mode != WireModeUnstated {
		return false
	}
	covers := func(n WirePlace) bool {
		return inPlaces[wirePlaceKey(n)] && wireNodeCoversSession(n, hubSess)
	}
	if a.Place.Value == TriLimited && !claimGroupSystemUnknown(a) {
		for _, l := range a.Place.LimitedTo {
			if n, _, ok := wireLimitNode(l); ok && covers(n) {
				return true
			}
		}
	}
	if a.Place.Value == TriUnstated || (a.Place.Value == TriLimited && claimGroupSystemUnknown(a)) {
		for _, u := range a.Place.UsedAt {
			if n, ok := wireUsedNodeFn(u, pg.mainRoots); ok && covers(n) {
				return true
			}
		}
	}
	return false
}

func claimGroupTruncatedCoverPrecomputed(pg *precomputedGroup, g ClaimGroupReading, hubSess hubNode) bool {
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
		for _, u := range a.Place.UsedAt {
			if n, ok := wireUsedNodeFn(u, pg.mainRoots); ok && wireNodeCoversSession(n, hubSess) {
				return true
			}
		}
	}
	return false
}

func claimMissingCiteInexactPrecomputed(
	w *WireApplicability,
	pw *precomputedWire,
	ctx *claimsEvalCtx,
	inPlaces map[string]bool,
	allUnrep bool,
	facts liveWireFacts,
	p Place,
	f SessionFacts,
	hubSess hubNode,
	normActor ActorRole,
	otherSpace bool,
	counts []bool,
	results []MatchResult,
	auxCounts *[]bool,
	auxRes *[]MatchResult,
	coversBuf []bool,
) (string, bool) {
	if otherSpace && w.Where.Mode == WireModeUnstated && wirePlaceMatchesUnspacedPrecomputed(pw, hubSess) {
		fNoSpace := f
		fNoSpace.Place.Space = ""
		var resNoSpace MatchResult
		resNoSpace, *auxCounts, *auxRes = matchClaimsPrecomputed(ctx, fNoSpace, sessionPlaceNode(fNoSpace), normActor, true, *auxCounts, *auxRes, coversBuf)
		if resNoSpace.Shown && !resNoSpace.Cite {
			return FoldInexactCiteNodeWithoutSpace, true
		}
	}
	if sys := normCoord(p.System); sys != SystemPersona && w.Where.Mode == WireModeUnstated &&
		facts.externalUsedSystems[sys] && wirePlacesHasSystem(w.Where.Places, wireSystemID(sys)) {
		return FoldInexactExternalInner, true
	}
	if w.Where.Mode == WireModeUnstated && len(w.Where.Places) == 0 && allUnrep {
		return "", true
	}
	bestIdx := -1
	var bestRes MatchResult
	for i := range ctx.r.Groups {
		if !counts[i] {
			continue
		}
		if bestIdx < 0 || claimResultBetter(results[i], bestRes) {
			bestIdx = i
			bestRes = results[i]
		}
	}
	bestUnverified := claimResultUnverified(bestRes)
	var bestActorKey string
	if bestIdx >= 0 {
		bestActorKey = claimActorKey(ctx.r.Groups[bestIdx].App)
	}
	matched := false
	for i, g := range ctx.r.Groups {
		if !claimGroupLive(g) {
			continue
		}
		if counts[i] && claimResultUnverified(results[i]) <= bestUnverified {
			continue
		}
		if !wireGroupSuppressesAtPrecomputed(&ctx.groups[i], g, w.Where.Mode, inPlaces, hubSess) {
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

func claimExtraCiteInexactPrecomputed(
	w *WireApplicability,
	liveCtx *claimsEvalCtx,
	sameAsR bool,
	truncated bool,
	facts liveWireFacts,
	f SessionFacts,
	sess placeNode,
	hubSess hubNode,
	normActor ActorRole,
	rCounts []bool,
	rResults []MatchResult,
	auxCounts *[]bool,
	auxRes *[]MatchResult,
) (string, bool) {
	if w.Where.Mode != WireModeUnstated {
		return "", false
	}
	var counts []bool
	var results []MatchResult
	if sameAsR {
		counts = rCounts
		results = rResults
	} else {
		*auxCounts, *auxRes = claimCountingPrecomputed(liveCtx, f, sess, normActor, true, false, *auxCounts, *auxRes)
		counts = *auxCounts
		results = *auxRes
	}
	foundNoCite := false
	usedTruncated := false
	usedSysUnknown := false
	for i, g := range liveCtx.r.Groups {
		if !counts[i] || results[i].Cite {
			continue
		}
		foundNoCite = true
		a := g.App
		pg := &liveCtx.groups[i]
		switch a.Place.Value {
		case TriUnlimited:
			return "", false
		case TriLimited:
			if claimGroupSystemUnknown(a) {
				if citationEvidencedHereNodes(pg.usedAt, sess) {
					if truncated && claimGroupTruncatedCoverPrecomputed(pg, g, hubSess) {
						usedTruncated = true
						continue
					}
					return "", false
				}
				usedSysUnknown = true
				continue
			}
			if truncated && claimGroupTruncatedCoverPrecomputed(pg, g, hubSess) {
				usedTruncated = true
				continue
			}
			if !facts.anyUnstated && !truncated {
				return "", false
			}
			for _, ln := range pg.limitedTo {
				if placeCovers(ln, sess) {
					return "", false
				}
			}
		case TriUnstated:
			if truncated && claimGroupTruncatedCoverPrecomputed(pg, g, hubSess) {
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

// claimsFoldCompressedSelfCheck executes the exact same static and per-session
// verification as claimsFoldSelfCheck, but over the equivalence-class compressed
// distinguishing place plan (aligned strictly with claimSelfCheckPlaces: only
// w.Where.Places are added as extra anchors; w.Where.Excluded, w.Where.Reincluded,
// and mainNames refine equivalence classes without adding candidate places) and
// distinguishing actor set. This preserves 100% parity with claimsFoldSelfCheck
// on Inexact, Violations, and hubReincluded narrowing downgrades without the
// exhaustive O(P * 5 * G) session scan.
func claimsFoldCompressedSelfCheck(
	w *WireApplicability,
	r, live ClaimsReading,
	corrections []ClaimsCorrection,
	now string,
	hubReincluded bool,
	getRCtx func() *claimsEvalCtx,
	getLiveCtx func() *claimsEvalCtx,
) {
	ctx := getRCtx()
	sameAsR := len(live.Groups) == len(r.Groups)
	var liveCtx *claimsEvalCtx
	ensureLiveCtx := func() *claimsEvalCtx {
		if sameAsR {
			return ctx
		}
		if liveCtx == nil {
			liveCtx = getLiveCtx()
		}
		return liveCtx
	}

	if w.Where.Mode == WireModeLimited {
		lc := ensureLiveCtx()
		for _, n := range w.Where.Places {
			nn := explicitPlaceNode(wireNodePlace(n))
			on := false
			for i, g := range lc.r.Groups {
				if g.App.Place.Value != TriLimited {
					continue
				}
				for _, ln := range lc.groups[i].limitedTo {
					if placeSameLine(ln, nn) {
						on = true
						break
					}
				}
				if on {
					break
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

	mainNames := claimReadingMainNames(r)
	facts := computeLiveWireFacts(live)
	truncated := wireWhereTruncated(w.Where, facts)
	allUnrep := w.Where.Mode == WireModeUnstated && len(w.Where.Places) == 0 && claimLiveOriginsAllUnrepresentable(live)
	pw := newPrecomputedWire(*w)

	inPlaces := make(map[string]bool, len(w.Where.Places))
	extraAnchors := make([]Place, 0, len(w.Where.Places))
	for _, n := range w.Where.Places {
		inPlaces[wirePlaceKey(n)] = true
		extraAnchors = append(extraAnchors, wireNodePlace(n))
	}
	extraCoordPlaces := make([]Place, 0, len(w.Where.Excluded)+len(w.Where.Reincluded)+len(mainNames))
	for _, n := range w.Where.Excluded {
		extraCoordPlaces = append(extraCoordPlaces, wireNodePlace(n))
	}
	for _, n := range w.Where.Reincluded {
		extraCoordPlaces = append(extraCoordPlaces, wireNodePlace(n))
	}
	for mn := range mainNames {
		if mn != "" {
			extraCoordPlaces = append(extraCoordPlaces, Place{System: SystemPersona, Space: mn})
		}
	}

	plan := buildDistinguishingPlacePlanEx(ctx, corrections, now, extraAnchors, extraCoordPlaces, truncated)
	actors := claimsDistinguishingActorsForWire(r, w)
	stopOnNarrower := hubReincluded && len(w.Where.Reincluded) > 0

	var countsBuf []bool
	var resBuf []MatchResult
	var auxCounts []bool
	var auxRes []MatchResult
	coversBuf := make([]bool, len(ctx.r.Groups))
	wider := false
	citeInexact := false

	checkPlace := func(p Place) bool {
		otherSpace := normCoord(p.Space) == claimsOtherSpace
		for _, a := range actors {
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
						if reason, ok := claimMissingCiteInexactPrecomputed(
							w, &pw, ctx, inPlaces, allUnrep, facts, p, f, hubSess, normActor, otherSpace,
							countsBuf, resBuf, &auxCounts, &auxRes, coversBuf,
						); ok {
							if reason != "" {
								addInexact(w, reason)
							} else {
								citeInexact = true
							}
						} else {
							addViolation(w, FoldViolationCiteMismatch)
						}
					default:
						if reason, ok := claimExtraCiteInexactPrecomputed(
							w, ensureLiveCtx(), sameAsR, truncated, facts, f, sessNode, hubSess, normActor,
							countsBuf, resBuf, &auxCounts, &auxRes,
						); ok {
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
					addInexact(w, FoldInexactSameNameProject)
				case want:
					addViolation(w, FoldViolationNarrower)
					if stopOnNarrower {
						return true
					}
				default:
					wider = true
				}
			}
		}
		return false
	}

	for _, p := range plan.anchors {
		if checkPlace(p) {
			return
		}
	}
	for i := range plan.classes {
		if checkPlace(plan.classes[i].rep) {
			return
		}
	}
	if wider && len(w.Inexact) == 0 {
		addInexact(w, FoldInexactWider)
	}
	if citeInexact && len(w.Inexact) == 0 {
		addInexact(w, FoldInexactCiteDiffers)
	}
}
