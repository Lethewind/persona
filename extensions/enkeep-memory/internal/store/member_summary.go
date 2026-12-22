package store

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
)

// summaryContractHardCue mirrors overview.contractHardCue for cross-entry L1 contract hard-rule detection.
var summaryContractHardCue = regexp.MustCompile(`以后(都|一律|别|不要|不许)|一律|永远不|绝不|再也不|别再|不要再|不许|他妈|我操|傻逼|[？?]{3,}|(?i)\bnever (do|ask)|\bstop (doing|asking)`)

const (
	summaryMaxPortraitQuotes = 12
	summaryMaxPeopleTail     = 6
	summaryMaxLedgerQuoteIDs = 8
)

// materializeMemberSummariesLocked populates entry.MemberSummary on hot entries whose Members (up to depth 3)
// or Counters include at least one entry leaving the hot tier. Uses MutateEntry so published CoW snapshots
// are never mutated in place. Call with the store lock held while the full entry set is in memory.
func (s *Store) materializeMemberSummariesLocked(hot map[string]bool) {
	if s == nil || s.S == nil {
		return
	}
	st := s.S
	var graphMerges []entry.PersonMerge
	graphMergesLoaded := false
	getGraphMerges := func() []entry.PersonMerge {
		if !graphMergesLoaded {
			graphMerges = graphPersonMerges(st)
			graphMergesLoaded = true
		}
		return graphMerges
	}
	var allMerges []entry.PersonMerge
	allMergesLoaded := false
	getAllMerges := func() []entry.PersonMerge {
		if !allMergesLoaded {
			allMerges = mergePersonGroups(st.PersonMerges, getGraphMerges())
			allMergesLoaded = true
		}
		return allMerges
	}

	// Deterministic ID order for reproducible summaries.
	hotIDs := make([]string, 0, len(hot))
	for id := range hot {
		if e := st.Entries[id]; e != nil && (len(e.Members) > 0 || len(e.Counters) > 0) {
			hotIDs = append(hotIDs, id)
		}
	}
	sort.Strings(hotIDs)

	lookup := func(id string) *entry.Entry { return st.Entries[id] }
	for _, id := range hotIDs {
		e := st.Entries[id]
		if e == nil {
			continue
		}
		if !hasColdMemberOrCounterWith(lookup, hot, e) && !containerNeedsColdClaimsSummary(e, hot, st.Entries) {
			if st.HasMemberSummary(e) {
				s.MutateEntry(id).MemberSummary = nil
			}
			continue
		}
		ms := buildEntryMemberSummaryWith(st, hot, e, getAllMerges, lookup)
		if ms != nil && !ms.IsEmpty() {
			internMemberSummary(ms)
			s.MutateEntry(id).MemberSummary = ms
		} else if st.HasMemberSummary(e) {
			s.MutateEntry(id).MemberSummary = nil
		}
	}
}

// clearMemberSummariesLocked clears MemberSummary on all in-memory entries (CoW-safe) when cold entries
// are loaded back into memory (AcquireCold, Load, Rehydrate).
func (s *Store) clearMemberSummariesLocked() {
	if s == nil || s.S == nil {
		return
	}
	for id, e := range s.S.Entries {
		if e != nil && s.S.HasMemberSummary(e) {
			s.MutateEntry(id).MemberSummary = nil
		}
	}
}

func hasColdMemberOrCounterWith(lookup func(string) *entry.Entry, hot map[string]bool, root *entry.Entry) bool {
	for _, cid := range root.Counters {
		if !hot[cid] && lookup(cid) != nil {
			return true
		}
	}
	if len(root.Members) == 0 {
		return false
	}
	type node struct {
		e     *entry.Entry
		depth int
	}
	seen := map[string]bool{root.ID: true}
	q := []node{{e: root, depth: 0}}
	for len(q) > 0 {
		cur := q[0]
		q = q[1:]
		if cur.depth >= 3 {
			continue
		}
		for _, mid := range cur.e.Members {
			if mid == "" || seen[mid] {
				continue
			}
			m := lookup(mid)
			if m == nil {
				continue
			}
			if !hot[mid] {
				return true
			}
			seen[mid] = true
			if cur.depth+1 < 3 && len(m.Members) > 0 {
				q = append(q, node{e: m, depth: cur.depth + 1})
			}
		}
	}
	return false
}

func buildEntryMemberSummaryWith(st *State, hot map[string]bool, e *entry.Entry, getAllMerges func() []entry.PersonMerge, lookup func(string) *entry.Entry) *entry.MemberSummary {
	ms := &entry.MemberSummary{}

	// 1. Tagging & backfill & sensitivity (memsrc.Tagged / memsrc.Tags / standingForbidden).
	if len(e.Members) > 0 {
		resolved := 0
		allTagged := true
		for _, mid := range e.Members {
			m := lookup(mid)
			if m == nil {
				continue
			}
			resolved++
			if !summaryTagged(lookup, m, 1) {
				allTagged = false
			}
		}
		ms.Resolved = resolved
		if resolved > 0 {
			ms.AllTagged = allTagged
		}
		workMethod := entry.IsWorkMethodFacet(e.Facet)
		if !workMethod {
			if !summaryTagged(lookup, e, 0) {
				var cats []string
				space := ""
				for _, mid := range e.Members {
					m := lookup(mid)
					if m == nil {
						continue
					}
					mc, msp := summaryTags(lookup, m, 1)
					for _, c := range mc {
						if c != "" && !slices.Contains(cats, c) {
							cats = append(cats, c)
						}
					}
					if space == "" {
						space = msp
					}
				}
				ms.BackfillCats = cats
				ms.BackfillSpace = space
			}
			for _, mid := range e.Members {
				if hot[mid] {
					continue
				}
				m := lookup(mid)
				if m == nil || !m.Live() {
					continue
				}
				mc, msp := summaryTags(lookup, m, 0)
				if len(mc) > 0 || msp != "" {
					ms.ColdSensitiveLive = true
					break
				}
			}
		}
	}

	// 2. Lineage & liveness (expandLineageIDs, overview.expandedCoveredIDs, counters).
	for _, mid := range e.Members {
		if hot[mid] {
			continue
		}
		m := lookup(mid)
		if m == nil || !m.Live() {
			if !slices.Contains(ms.DeadMembers, mid) {
				ms.DeadMembers = append(ms.DeadMembers, mid)
			}
		}
		if m != nil {
			if ref := strings.TrimSpace(m.LedgerRef); ref != "" && !slices.Contains(ms.GrandLineageIDs, ref) {
				ms.GrandLineageIDs = append(ms.GrandLineageIDs, ref)
			}
			for _, gmid := range m.Members {
				if gmid != "" && !slices.Contains(ms.GrandLineageIDs, gmid) {
					ms.GrandLineageIDs = append(ms.GrandLineageIDs, gmid)
				}
			}
		}
	}
	if len(e.Counters) > 0 {
		for _, cid := range e.Counters {
			c := lookup(cid)
			if c != nil && c.Live() {
				ms.LiveCounters++
			} else if !hot[cid] && !slices.Contains(ms.DeadCounters, cid) {
				ms.DeadCounters = append(ms.DeadCounters, cid)
			}
		}
	}

	// 3. Portrait quote hydration from cold direct members (depth 1..3).
	if e.Facet != entry.People && e.Facet != entry.World && e.Facet != entry.Tools && len(e.Members) > 0 {
		ms.PortraitQuotes = buildPortraitMemberQuotes(st, hot, e, lookup)
	}

	// 4. People card line projection (Facet==People && Grain!=Action).
	if e.Facet == entry.People && e.Grain != entry.Action && hasDirectColdMember(lookup, hot, e) {
		ms.People = buildPeopleMemberSummary(st, e, getAllMerges(), lookup)
	}

	// 5. Overview recount / contractHard / violations projection (cold descendants within depth 2).
	if (e.Facet != entry.People || e.Part == entry.PartFact || e.Part == entry.PartCommitment) && len(e.Members) > 0 {
		ms.Overview = buildOverviewMemberSummary(st, hot, e, lookup)
	}

	// 6. Ledger provenance & hydration & class scoring projection (direct cold members).
	if (e.Grain == entry.Class || e.Grain == entry.Abstract) && hasDirectColdMember(lookup, hot, e) {
		ms.Ledger = buildLedgerMemberSummary(st, hot, e, lookup)
	}

	// 7. Cold-member applicability claims projection (up to ColdClaimsMaxDepth).
	// Always stamp ColdClaimsVersion when root is a container with any non-hot
	// direct member or hot dead merge chain leaving hot, so online readers
	// distinguish a computed-empty container from an uncomputed legacy snapshot.
	if containerNeedsColdClaimsSummary(e, hot, st.Entries) {
		ms.ColdClaimsVersion = entry.ColdClaimsSummaryVersion
		ms.ColdClaims = buildColdClaimsForContainerWithState(st, e, hot, lookup)
	}

	return ms
}

func hasDirectColdMember(lookup func(string) *entry.Entry, hot map[string]bool, e *entry.Entry) bool {
	for _, mid := range e.Members {
		if !hot[mid] && lookup(mid) != nil {
			return true
		}
	}
	return false
}

// --- 1. Tagging helpers mirroring memsrc.Tagged / memsrc.Tags ---

func summaryTagged(lookup func(string) *entry.Entry, e *entry.Entry, depth int) bool {
	if len(e.Members) == 0 || depth > 2 {
		return e.Tagged
	}
	n := 0
	for _, id := range e.Members {
		m := lookup(id)
		if m == nil {
			continue
		}
		if !summaryTagged(lookup, m, depth+1) {
			return false
		}
		n++
	}
	return n > 0 || e.Tagged
}

func summaryTags(lookup func(string) *entry.Entry, e *entry.Entry, depth int) ([]string, string) {
	if summaryTagged(lookup, e, 0) {
		return e.Cats(), e.OriginSpace
	}
	return summaryBackfill(lookup, e, depth)
}

func summaryBackfill(lookup func(string) *entry.Entry, e *entry.Entry, depth int) ([]string, string) {
	if entry.IsGuardrailExempt(e) && entry.CanExemptGuardrail(e) {
		var cats []string
		for _, c := range e.Categories {
			if c.By != entry.ByUser {
				continue
			}
			if cn := entry.CategoryOf(c.Name); cn != "" && !slices.Contains(cats, cn) && !slices.Contains(e.CatsRemoved, cn) {
				cats = append(cats, cn)
			}
		}
		return cats, ""
	}
	workMethod := entry.IsWorkMethodFacet(e.Facet)
	var cats []string
	space := ""
	if !workMethod {
		space = e.OriginSpace
	}
	add := func(list []string) {
		for _, c := range list {
			if c != "" && !slices.Contains(cats, c) && !slices.Contains(e.CatsRemoved, c) {
				cats = append(cats, c)
			}
		}
	}
	ownPayload := entry.PayloadCategories(e.Facet, e.PayloadTexts()...)
	add(ownPayload)
	for _, c := range e.Categories {
		cn := entry.CategoryOf(c.Name)
		if cn == "" {
			continue
		}
		if c.By == entry.ByUser || (!workMethod && (c.By == entry.BySpaceDefault || slices.Contains(ownPayload, cn))) {
			add([]string{cn})
		}
	}
	if !workMethod {
		if cn := entry.CategoryOf(e.Sensitive); cn != "" && slices.Contains(ownPayload, cn) {
			add([]string{cn})
		}
	}
	if !workMethod && depth < 2 {
		for _, id := range e.Members {
			m := lookup(id)
			if m == nil {
				continue
			}
			var mc []string
			var msp string
			if summaryTagged(lookup, m, 0) {
				mc, msp = m.Cats(), m.OriginSpace
			} else {
				mc, msp = summaryBackfill(lookup, m, depth+1)
			}
			add(mc)
			if space == "" {
				space = msp
			}
		}
	}
	if !workMethod {
		for _, c := range entry.SpaceDefaults(space) {
			add([]string{c})
		}
	}
	return cats, space
}

// --- 3. Portrait quotes mirroring portrait.hydrateQuotesForClaim ---

func summaryCleanLine(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	return s
}

func summaryClipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

func buildPortraitMemberQuotes(st *State, hot map[string]bool, root *entry.Entry, lookup func(string) *entry.Entry) []entry.MemberPortraitQuote {
	type qnode struct {
		id    string
		depth int
	}
	var queue []qnode
	enqueued := map[string]bool{root.ID: true}
	for _, mid := range root.Members {
		if mid == "" || hot[mid] || enqueued[mid] || lookup(mid) == nil {
			continue
		}
		enqueued[mid] = true
		queue = append(queue, qnode{id: mid, depth: 1})
	}
	if len(queue) == 0 {
		return nil
	}

	type cand struct {
		q       entry.MemberPortraitQuote
		cleaned string
		normQ   string
	}
	var cands []cand
	seenNorm := map[string]int{}

	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		e := lookup(cur.id)
		if e == nil {
			continue
		}
		for _, ev := range st.EntryEvidence(e) {
			rawQ := strings.TrimSpace(st.QuoteOf(ev))
			if rawQ == "" {
				continue
			}
			tier := -1
			hint := st.QuoteHint(ev.Ref)
			switch {
			case entry.IsOwnerQuote(ev, hint, entry.ProfileDefault):
				tier = 0
			case !entry.IsExcludedOwnerQuoteAllowSeed(ev, hint, entry.ProfileDefault) &&
				(ev.Authority == entry.AuthUserConfirmedSeed || ev.Who == entry.WhoSelf || e.Origin == entry.SelfReport):
				tier = 1
			default:
				continue
			}
			cleaned := summaryClipRunes(summaryCleanLine(rawQ), 180)
			nq := norm.Q(cleaned)
			if nq == "" {
				continue
			}
			mpq := entry.MemberPortraitQuote{
				Tier:   tier,
				Depth:  cur.depth,
				Ref:    ev.Ref,
				Day:    ev.Day,
				Source: ev.Source,
			}
			if ev.QuoteRef != "" {
				mpq.QuoteRef = ev.QuoteRef
			} else {
				mpq.Quote = ev.Quote
			}
			if idx, dup := seenNorm[nq]; dup {
				prev := cands[idx]
				if tier < prev.q.Tier || (tier == prev.q.Tier && mpq.Day > prev.q.Day) ||
					(tier == prev.q.Tier && mpq.Day == prev.q.Day && mpq.Depth < prev.q.Depth) {
					cands[idx] = cand{q: mpq, cleaned: cleaned, normQ: nq}
				}
				continue
			}
			seenNorm[nq] = len(cands)
			cands = append(cands, cand{q: mpq, cleaned: cleaned, normQ: nq})
		}
		if cur.depth < 3 && len(e.Members) > 0 {
			for _, mid := range e.Members {
				if mid == "" || enqueued[mid] || lookup(mid) == nil {
					continue
				}
				enqueued[mid] = true
				queue = append(queue, qnode{id: mid, depth: cur.depth + 1})
			}
		}
	}
	if len(cands) == 0 {
		return nil
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].q.Tier != cands[j].q.Tier {
			return cands[i].q.Tier < cands[j].q.Tier
		}
		if cands[i].q.Day != cands[j].q.Day {
			return cands[i].q.Day > cands[j].q.Day
		}
		if cands[i].q.Ref != cands[j].q.Ref {
			return cands[i].q.Ref < cands[j].q.Ref
		}
		return cands[i].cleaned < cands[j].cleaned
	})
	limit := min(summaryMaxPortraitQuotes, len(cands))
	out := make([]entry.MemberPortraitQuote, 0, limit)
	used := make([]bool, len(cands))
	seenSrcRef := map[string]bool{}
	for i, c := range cands {
		if len(out) >= limit {
			break
		}
		sr := c.q.Source + "|" + c.q.Ref
		if sr != "|" && seenSrcRef[sr] {
			continue
		}
		if sr != "|" {
			seenSrcRef[sr] = true
		}
		used[i] = true
		out = append(out, c.q)
	}
	for i, c := range cands {
		if len(out) >= limit {
			break
		}
		if used[i] {
			continue
		}
		out = append(out, c.q)
	}
	return out
}

// --- 4. People card line summary mirroring people.lineOf ---

func graphPersonMerges(st *State) []entry.PersonMerge {
	if st == nil {
		return nil
	}
	if st.Graph == nil {
		if gh := st.GraphHotIndex(); gh != nil {
			return gh.PersonMerges
		}
		return nil
	}
	g := st.Graph
	ids := make([]string, 0, len(g.Nodes))
	for id := range g.Nodes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	groups := map[string][]string{}
	names := map[string]string{}
	for _, id := range ids {
		n := g.Nodes[id]
		if n == nil || n.Type != "person" || n.Status == "archived" || n.Status == "not_entity" {
			continue
		}
		root := g.Resolve(id)
		rn := g.Nodes[root]
		if rn == nil || rn.Type != "person" || root == "n-me" {
			continue
		}
		if names[root] == "" {
			names[root] = people.CanonicalName(rn.Name)
		}
		for _, ref := range n.Refs {
			if kbID, ok := strings.CutPrefix(ref, "people/"); ok && kbID != "" {
				pk := "person:" + kbID
				if !slices.Contains(groups[root], pk) {
					groups[root] = append(groups[root], pk)
				}
			}
		}
	}
	var roots []string
	for root, ps := range groups {
		if len(ps) >= 2 {
			roots = append(roots, root)
		}
	}
	sort.Strings(roots)
	out := make([]entry.PersonMerge, 0, len(roots))
	for _, root := range roots {
		ps := groups[root]
		sort.Strings(ps)
		out = append(out, entry.PersonMerge{ID: "graph:" + root, Persons: ps, Name: names[root]})
	}
	return out
}

func mergePersonGroups(userMerges, gMerges []entry.PersonMerge) []entry.PersonMerge {
	if len(gMerges) == 0 {
		return userMerges
	}
	if len(userMerges) == 0 {
		return gMerges
	}
	out := make([]entry.PersonMerge, 0, len(userMerges)+len(gMerges))
	for _, m := range userMerges {
		m.Persons = slices.Clone(m.Persons)
		out = append(out, m)
	}
	for _, gm := range gMerges {
		mergedIdx := -1
		for i := range out {
			for _, p := range gm.Persons {
				if slices.Contains(out[i].Persons, p) {
					mergedIdx = i
					break
				}
			}
			if mergedIdx >= 0 {
				break
			}
		}
		if mergedIdx >= 0 {
			for _, p := range gm.Persons {
				if !slices.Contains(out[mergedIdx].Persons, p) {
					out[mergedIdx].Persons = append(out[mergedIdx].Persons, p)
				}
			}
			if out[mergedIdx].Name == "" && gm.Name != "" {
				out[mergedIdx].Name = gm.Name
			}
		} else {
			gm.Persons = slices.Clone(gm.Persons)
			out = append(out, gm)
		}
	}
	return out
}

func expandPersonGroupForSummary(st *State, merges []entry.PersonMerge, person string) []string {
	resolved := person
	if _, direct := st.Contacts[resolved]; !direct {
		if key, ok := people.ResolveMention(st.Contacts, merges, person); ok {
			resolved = key
		}
	}
	persons, _ := people.Group(merges, resolved)
	aliasTokens := map[string]bool{}
	addAlias := func(raw string) {
		if q := norm.Q(people.CanonicalName(raw)); q != "" {
			aliasTokens[q] = true
		}
	}
	for _, p := range persons {
		if x := st.Contacts[p]; x != nil {
			for _, al := range x.Aliases {
				addAlias(al)
			}
		}
	}
	if len(aliasTokens) > 0 {
		for who, other := range st.Contacts {
			if other == nil || slices.Contains(persons, who) || strings.EqualFold(strings.TrimSpace(other.Manual), people.Removed) {
				continue
			}
			qn := norm.Q(people.CanonicalName(other.Name))
			qid := norm.Q(people.PersonID(who))
			if (qn != "" && aliasTokens[qn]) || (qid != "" && aliasTokens[qid]) {
				persons = append(persons, who)
				for _, al := range other.Aliases {
					addAlias(al)
				}
			}
		}
	}
	return persons
}

func summaryResolveSpeakerName(st *State, ev entry.Evidence) string {
	if s := people.CanonicalName(ev.ReportedBy); s != "" {
		return s
	}
	if s := people.CanonicalName(ev.Speaker); s != "" {
		return s
	}
	if ev.Who != "" && ev.Who != entry.WhoSelf {
		if c := st.Contacts[ev.Who]; c != nil {
			if s := people.CanonicalName(c.Name); s != "" {
				return s
			}
		}
		if s := people.CanonicalName(ev.Who); s != "" {
			return s
		}
	}
	if ev.Who == entry.WhoSelf {
		return "用户"
	}
	return "他人"
}

func buildPeopleMemberSummary(st *State, e *entry.Entry, merges []entry.PersonMerge, lookup func(string) *entry.Entry) *entry.MemberPeopleSummary {
	persons := expandPersonGroupForSummary(st, merges, e.Person)
	allReported := len(e.Members) > 0
	var evs []entry.Evidence
	for _, id := range e.Members {
		m := lookup(id)
		if m == nil || m.Deleted {
			continue
		}
		mEvs := st.EntryEvidence(m)
		evs = append(evs, mEvs...)
		if !m.ReportedOnly && !slices.ContainsFunc(mEvs, func(ev entry.Evidence) bool { return people.IsReportedEvidence(ev, persons) }) {
			allReported = false
		} else if !m.ReportedOnly {
			for _, mev := range mEvs {
				if !people.IsReportedEvidence(mev, persons) {
					allReported = false
					break
				}
			}
		}
	}
	mp := &entry.MemberPeopleSummary{
		Lines:       len(evs),
		AllReported: allReported,
	}
	addSpeaker := func(dst *[]string, sp string) {
		sp = people.CanonicalName(sp)
		if sp != "" && !slices.Contains(*dst, sp) {
			*dst = append(*dst, sp)
		}
	}
	for _, ev := range evs {
		sp := summaryResolveSpeakerName(st, ev)
		if people.IsReportedEvidence(ev, persons) {
			mp.Reported++
			addSpeaker(&mp.ReportedBy, sp)
		}
		addSpeaker(&mp.FallbackSpeakers, sp)
	}
	if len(mp.ReportedBy) > 0 {
		// FallbackSpeakers is only used when ReportedBy is empty.
		mp.FallbackSpeakers = nil
	}
	part := e.Part
	if part == "" {
		part = entry.PartFact
	}
	var tailRev []entry.Evidence
	for i := len(evs) - 1; i >= 0 && len(tailRev) < summaryMaxPeopleTail; i-- {
		ev := evs[i]
		if strings.TrimSpace(st.QuoteOf(ev)) == "" {
			continue
		}
		if part == entry.PartUserEval && (ev.Who != entry.WhoSelf || entry.IsExcludedOwnerQuoteAllowSeed(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault)) {
			continue
		}
		cp := ev
		if cp.QuoteRef != "" {
			cp.Quote = ""
		}
		tailRev = append(tailRev, cp)
	}
	if len(tailRev) > 0 {
		slices.Reverse(tailRev)
		mp.TailQuotes = tailRev
	}
	return mp
}

// --- 5. Overview summary mirroring overview.evidenceOf / contractHard / countCorrectionsInRange ---

func summaryOverviewUserQuote(st *State, ev entry.Evidence) bool {
	if strings.TrimSpace(st.QuoteOf(ev)) == "" {
		return false
	}
	return !entry.IsExcludedOwnerQuoteAllowSeed(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault)
}

func summarySourceGroup(code string) string {
	switch code {
	case entry.SrcAssistant:
		return "chat"
	case entry.SrcAsk, entry.SrcTodo, entry.SrcLedger:
		return "card"
	case entry.SrcAgent, entry.SrcTools:
		return "agent"
	case entry.SrcChat, entry.SrcSent:
		return "messages"
	case entry.SrcMemory, entry.SrcAbout:
		return "self"
	case entry.SrcKB:
		return "kb"
	case entry.SrcRecording:
		return "recording"
	}
	return strings.ToLower(code)
}

func summaryLastUserMarkRight(e *entry.Entry) bool {
	for i := len(e.Verdicts) - 1; i >= 0; i-- {
		if e.Verdicts[i].By == "user" {
			return e.Verdicts[i].Mark == "right"
		}
	}
	return false
}

func buildOverviewMemberSummary(st *State, hot map[string]bool, root *entry.Entry, lookup func(string) *entry.Entry) *entry.MemberOverviewSummary {
	var ov entry.MemberOverviewSummary
	seenWalk := map[string]bool{root.ID: true}
	seenSrc := map[entry.MemberOverviewSource]bool{}
	projMin := map[string]string{}
	pplMin := map[string]string{}
	corrDays := map[string]bool{}
	cueDays := map[string]bool{}
	corrRefs := map[string]bool{}

	recordTag := func(m map[string]string, name, day string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if prev, ok := m[name]; !ok || (day != "" && (prev == "" || day < prev)) {
			m[name] = day
		}
	}

	var walk func(x *entry.Entry, depth int, unreachableHot, inAssist bool)
	walk = func(x *entry.Entry, depth int, unreachableHot, inAssist bool) {
		if x == nil || !x.Live() || seenWalk[x.ID] {
			return
		}
		seenWalk[x.ID] = true
		assistNow := inAssist || entry.IsAssistantNote(x.Origin)
		emit := unreachableHot || !hot[x.ID]
		if emit {
			xEvs := st.EntryEvidence(x)
			minDay := ""
			for _, ev := range xEvs {
				if ev.Day == "" {
					continue
				}
				if minDay == "" || ev.Day < minDay {
					minDay = ev.Day
				}
				if summaryOverviewUserQuote(st, ev) {
					qh := entry.QuoteNormHash(norm.Q(strings.TrimSpace(st.QuoteOf(ev))))
					src := entry.MemberOverviewSource{
						Day:       ev.Day,
						Ref:       ev.Ref,
						Group:     summarySourceGroup(ev.Source),
						QuoteHash: qh,
					}
					if !seenSrc[src] {
						seenSrc[src] = true
						ov.Sources = append(ov.Sources, src)
					}
				}
			}
			if minDay != "" {
				for _, sc := range x.Scopes {
					if sc.Kind == entry.ScopeProject {
						recordTag(projMin, sc.Name, minDay)
					}
				}
				if x.Person != "" {
					recordTag(pplMin, x.Person, minDay)
				}
			}
			if !assistNow {
				if entry.IsTrueUserOwned(x) || summaryLastUserMarkRight(x) {
					ov.HasUserConfirmed = true
				}
				isCorrHard := (x.Facet == entry.Interaction || x.Facet == entry.Tools) &&
					strings.EqualFold(x.Type, "correction")
				if isCorrHard {
					for _, ev := range xEvs {
						if ev.Day == "" || ev.Who != entry.WhoSelf || entry.IsExcludedOwnerQuoteAllowSeed(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
							continue
						}
						corrDays[ev.Day] = true
						if summaryContractHardCue.MatchString(st.QuoteOf(ev)) {
							cueDays[ev.Day] = true
						}
					}
				}
			}
			isCorrViol := (x.Facet == entry.Interaction || x.Facet == entry.Tools) &&
				(strings.EqualFold(x.Type, "correction") || entry.FastHotDay(x) != "")
			if isCorrViol {
				for _, ev := range xEvs {
					if ev.Day == "" || entry.IsExcludedOwnerQuoteAllowSeed(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
						continue
					}
					corrRefs[ev.Ref+"@"+ev.Day] = true
				}
			}
		}
		if depth >= 2 {
			return
		}
		childUnreach := unreachableHot || !hot[x.ID]
		for _, mid := range x.Members {
			if m := lookup(mid); m != nil && m.Live() {
				walk(m, depth+1, childUnreach, assistNow)
			}
		}
	}
	rootAssist := entry.IsAssistantNote(root.Origin)
	for _, mid := range root.Members {
		if m := lookup(mid); m != nil && m.Live() {
			walk(m, 1, !hot[mid], rootAssist)
		}
	}

	if len(projMin) > 0 {
		ov.Projects = make([]entry.MemberDayTag, 0, len(projMin))
		for n, d := range projMin {
			ov.Projects = append(ov.Projects, entry.MemberDayTag{Name: n, MinDay: d})
		}
		sort.Slice(ov.Projects, func(i, j int) bool { return ov.Projects[i].Name < ov.Projects[j].Name })
	}
	if len(pplMin) > 0 {
		ov.People = make([]entry.MemberDayTag, 0, len(pplMin))
		for n, d := range pplMin {
			ov.People = append(ov.People, entry.MemberDayTag{Name: n, MinDay: d})
		}
		sort.Slice(ov.People, func(i, j int) bool { return ov.People[i].Name < ov.People[j].Name })
	}
	if len(corrDays) > 0 {
		ov.CorrDays = mapKeysSorted(corrDays)
	}
	if len(cueDays) > 0 {
		ov.CueDays = mapKeysSorted(cueDays)
	}
	if len(corrRefs) > 0 {
		ov.CorrRefs = mapKeysSorted(corrRefs)
	}
	if len(ov.Sources) == 0 && len(ov.Projects) == 0 && len(ov.People) == 0 &&
		!ov.HasUserConfirmed && len(ov.CorrDays) == 0 && len(ov.CueDays) == 0 && len(ov.CorrRefs) == 0 {
		return nil
	}
	return &ov
}

// --- 6. Ledger provenance & hydration summary mirroring ledger.v06_engine & ledger.v07_provenance ---

func summaryDayPrefix(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

func summaryClassText(e *entry.Entry) string {
	var parts []string
	for _, s := range []string{e.Text, e.Situation, e.Choice} {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

func buildLedgerMemberSummary(st *State, hot map[string]bool, root *entry.Entry, lookup func(string) *entry.Entry) *entry.MemberLedgerSummary {
	var lg entry.MemberLedgerSummary

	switch root.Grain {
	case entry.Class:
		seenID := map[string]bool{}
		mids := make([]string, 0, len(root.Members))
		for _, mid := range root.Members {
			if mid == "" || hot[mid] || seenID[mid] {
				continue
			}
			seenID[mid] = true
			mids = append(mids, mid)
		}
		sort.Strings(mids)
		for _, mid := range mids {
			m := lookup(mid)
			if m == nil || !m.Live() || m.Grain == entry.Abstract {
				continue
			}
			isCorr := (m.Facet == entry.Interaction || m.Facet == entry.Tools) &&
				(strings.EqualFold(m.Type, "correction") || entry.FastHotDay(m) != "")
			seenLeafKey := map[string]bool{}
			for _, ev := range st.EntryEvidence(m) {
				if !entry.IsOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
					continue
				}
				d := summaryDayPrefix(ev.Day)
				if len(d) != 10 {
					continue
				}
				ref := strings.TrimSpace(ev.Ref)
				qh := entry.QuoteNormHash(norm.Q(st.QuoteOf(ev)))
				k := d + "|" + ref + "|" + qh
				if seenLeafKey[k] {
					continue
				}
				seenLeafKey[k] = true
				lg.Leaves = append(lg.Leaves, entry.MemberLeafEvent{
					Day:       d,
					Ref:       ref,
					LeafID:    m.ID,
					SceneType: entry.SceneTypeOfEvidenceWithHint(ev, st.QuoteHint(ev.Ref)),
					Domain:    m.Domain,
					Workspace: strings.TrimSpace(ev.Workspace),
					QuoteRef:  ev.QuoteRef,
					QuoteHash: qh,
					IsCorr:    isCorr,
				})
			}
		}

	case entry.Abstract:
		seenID := map[string]bool{}
		for _, mid := range root.Members {
			if mid == "" || hot[mid] || seenID[mid] {
				continue
			}
			seenID[mid] = true
			m := lookup(mid)
			if m == nil {
				continue
			}
			if m.Grain == entry.Class && m.Live() {
				lg.ClassCands = append(lg.ClassCands, entry.MemberClassCand{
					ID:   m.ID,
					Text: summaryClassText(m),
				})
			}
		}
		if st.EntryEvidenceCount(root) == 0 {
			hyd := buildAbstractHydrateSummary(st, hot, root, lookup)
			if hyd != nil {
				lg.Hydrate = hyd
			}
		}
	}

	if len(lg.Leaves) == 0 && len(lg.ClassCands) == 0 && lg.Hydrate == nil {
		return nil
	}
	return &lg
}

func buildAbstractHydrateSummary(st *State, hot map[string]bool, root *entry.Entry, lookup func(string) *entry.Entry) *entry.MemberLedgerHydrate {
	days := map[string]bool{}
	weeks := map[string]bool{}
	scenes := map[string]bool{}
	workspaces := map[string]bool{}
	dayPairs := map[string]bool{}
	domainByEvent := map[string]string{}
	var quoteIDs []string
	nonS6Quotes := 0
	highStart := false

	seen := map[string]bool{root.ID: true}
	for _, mid := range root.Members {
		if mid == "" || hot[mid] || seen[mid] {
			continue
		}
		m := lookup(mid)
		if m == nil {
			continue
		}
		seen[mid] = true
		for _, d := range m.ActiveDays {
			if dp := summaryDayPrefix(d); dp != "" {
				days[dp] = true
				dayPairs[m.ID+"|"+dp] = true
			}
		}
		if dp := summaryDayPrefix(m.First); dp != "" {
			days[dp] = true
		}
		if dp := summaryDayPrefix(m.Last); dp != "" {
			days[dp] = true
		}
		for _, w := range m.ObservedUserWeeks {
			if w != "" {
				weeks[w] = true
			}
		}
		for _, sc := range m.ObservedSceneTypes {
			if sc != "" {
				scenes[sc] = true
			}
		}
		recordedDomainEv := false
		for _, ev := range st.EntryEvidence(m) {
			if dp := summaryDayPrefix(ev.Day); dp != "" {
				days[dp] = true
				dayPairs[m.ID+"|"+dp] = true
			}
			if entry.IsOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
				nonS6Quotes++
				if w := entry.ISOWeekOfDay(ev.Day); w != "" {
					weeks[w] = true
				}
				qid := m.ID
				if ev.QuoteRef != "" {
					qid = ev.QuoteRef
				}
				if len(quoteIDs) < summaryMaxLedgerQuoteIDs && !slices.Contains(quoteIDs, qid) {
					quoteIDs = append(quoteIDs, qid)
				}
				if ev.Authority == entry.AuthDirectSelfCorrection && strings.EqualFold(m.Type, "correction") {
					highStart = true
				}
			}
			hint := st.QuoteHint(ev.Ref)
			if sc := entry.SceneTypeOfEvidenceWithHint(ev, hint); sc != "" {
				scenes[sc] = true
			}
			ws := strings.TrimSpace(ev.Workspace)
			if ws != "" && ev.Source != entry.SrcMemory && !ev.Reported &&
				!entry.IsAutomatedOwnerQuote(ev, hint, entry.ProfileDefault) {
				workspaces[ws] = true
			}
			if (m.Domain == entry.Work || m.Domain == entry.Life) &&
				!ev.Reported && ev.Source != entry.SrcMemory &&
				!entry.IsAutomatedOwnerQuote(ev, hint, entry.ProfileDefault) {
				d := summaryDayPrefix(ev.Day)
				ref := strings.TrimSpace(ev.Ref)
				nq := norm.Q(st.QuoteOf(ev))
				var evKey string
				switch {
				case nq != "":
					evKey = "q|" + d + "|" + ref + "|" + entry.QuoteNormHash(nq)
				case ref != "" && ev.N > 0:
					evKey = fmt.Sprintf("n|%s|%s|%d", d, ref, ev.N)
				case d != "" || ref != "":
					evKey = "e|" + m.ID + "|" + d + "|" + ref
				}
				if evKey != "" {
					if prev, ok := domainByEvent[evKey]; !ok {
						domainByEvent[evKey] = m.Domain
					} else if prev != entry.Work && m.Domain == entry.Work {
						domainByEvent[evKey] = entry.Work
					}
					recordedDomainEv = true
				}
			}
		}
		if !recordedDomainEv && (m.Domain == entry.Work || m.Domain == entry.Life) {
			evKey := "entry|" + m.ID + "|" + summaryDayPrefix(m.First) + "|" + summaryDayPrefix(m.Last)
			if prev, ok := domainByEvent[evKey]; !ok {
				domainByEvent[evKey] = m.Domain
			} else if prev != entry.Work && m.Domain == entry.Work {
				domainByEvent[evKey] = entry.Work
			}
		}
	}

	if len(days) == 0 && len(weeks) == 0 && len(scenes) == 0 && len(workspaces) == 0 &&
		len(quoteIDs) == 0 && nonS6Quotes == 0 && !highStart && len(domainByEvent) == 0 {
		return nil
	}
	var domEvents []entry.MemberDomainEvent
	if len(domainByEvent) > 0 {
		keys := make([]string, 0, len(domainByEvent))
		for k := range domainByEvent {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		domEvents = make([]entry.MemberDomainEvent, 0, len(keys))
		for _, k := range keys {
			domEvents = append(domEvents, entry.MemberDomainEvent{Key: k, Domain: domainByEvent[k]})
		}
	}
	return &entry.MemberLedgerHydrate{
		Days:         mapKeysSorted(days),
		Weeks:        mapKeysSorted(weeks),
		Scenes:       mapKeysSorted(scenes),
		Workspaces:   mapKeysSorted(workspaces),
		QuoteIDs:     quoteIDs,
		NonS6Quotes:  nonS6Quotes,
		HighStart:    highStart,
		DayPairs:     mapKeysSorted(dayPairs),
		DomainEvents: domEvents,
	}
}

func mapKeysSorted(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func internMemberSummary(ms *entry.MemberSummary) {
	internMemberSummaryWithPool(ms, nil)
}

func internMemberSummaryWithPool(ms *entry.MemberSummary, coldPool stringPool) {
	if ms == nil {
		return
	}
	ms.BackfillSpace = internStr(ms.BackfillSpace)
	ms.BackfillCats = compactSlice(ms.BackfillCats)
	for i := range ms.BackfillCats {
		ms.BackfillCats[i] = internStr(ms.BackfillCats[i])
	}
	ms.DeadMembers = compactSlice(ms.DeadMembers)
	ms.GrandLineageIDs = compactSlice(ms.GrandLineageIDs)
	ms.DeadCounters = compactSlice(ms.DeadCounters)
	ms.PortraitQuotes = compactSlice(ms.PortraitQuotes)
	for i := range ms.PortraitQuotes {
		ms.PortraitQuotes[i].Ref = internStr(ms.PortraitQuotes[i].Ref)
		ms.PortraitQuotes[i].Day = internStr(ms.PortraitQuotes[i].Day)
		ms.PortraitQuotes[i].Source = internStr(ms.PortraitQuotes[i].Source)
	}
	if p := ms.People; p != nil {
		p.ReportedBy = compactSlice(p.ReportedBy)
		for i := range p.ReportedBy {
			p.ReportedBy[i] = internStr(p.ReportedBy[i])
		}
		p.FallbackSpeakers = compactSlice(p.FallbackSpeakers)
		for i := range p.FallbackSpeakers {
			p.FallbackSpeakers[i] = internStr(p.FallbackSpeakers[i])
		}
		p.TailQuotes = compactSlice(p.TailQuotes)
		for i := range p.TailQuotes {
			ev := &p.TailQuotes[i]
			ev.Source = internStr(ev.Source)
			ev.Ref = internStr(ev.Ref)
			ev.Day = internStr(ev.Day)
			ev.Speaker = internStr(ev.Speaker)
			ev.Who = internStr(ev.Who)
			ev.Role = internStr(ev.Role)
			ev.ReportedBy = internStr(ev.ReportedBy)
			ev.Authority = entry.SpeakerAuthority(internStr(string(ev.Authority)))
		}
	}
	if ov := ms.Overview; ov != nil {
		ov.Sources = compactSlice(ov.Sources)
		for i := range ov.Sources {
			ov.Sources[i].Day = internStr(ov.Sources[i].Day)
			ov.Sources[i].Ref = internStr(ov.Sources[i].Ref)
			ov.Sources[i].Group = internStr(ov.Sources[i].Group)
		}
		ov.Projects = compactSlice(ov.Projects)
		for i := range ov.Projects {
			ov.Projects[i].Name = internStr(ov.Projects[i].Name)
			ov.Projects[i].MinDay = internStr(ov.Projects[i].MinDay)
		}
		ov.People = compactSlice(ov.People)
		for i := range ov.People {
			ov.People[i].Name = internStr(ov.People[i].Name)
			ov.People[i].MinDay = internStr(ov.People[i].MinDay)
		}
		ov.CorrDays = compactSlice(ov.CorrDays)
		for i := range ov.CorrDays {
			ov.CorrDays[i] = internStr(ov.CorrDays[i])
		}
		ov.CueDays = compactSlice(ov.CueDays)
		for i := range ov.CueDays {
			ov.CueDays[i] = internStr(ov.CueDays[i])
		}
		ov.CorrRefs = compactSlice(ov.CorrRefs)
	}
	if lg := ms.Ledger; lg != nil {
		lg.Leaves = compactSlice(lg.Leaves)
		for i := range lg.Leaves {
			lg.Leaves[i].Day = internStr(lg.Leaves[i].Day)
			lg.Leaves[i].Ref = internStr(lg.Leaves[i].Ref)
			lg.Leaves[i].SceneType = internStr(lg.Leaves[i].SceneType)
			lg.Leaves[i].Domain = internStr(lg.Leaves[i].Domain)
			lg.Leaves[i].Workspace = internStr(lg.Leaves[i].Workspace)
		}
		lg.ClassCands = compactSlice(lg.ClassCands)
		if h := lg.Hydrate; h != nil {
			h.Days = compactSlice(h.Days)
			for i := range h.Days {
				h.Days[i] = internStr(h.Days[i])
			}
			h.Weeks = compactSlice(h.Weeks)
			for i := range h.Weeks {
				h.Weeks[i] = internStr(h.Weeks[i])
			}
			h.Scenes = compactSlice(h.Scenes)
			for i := range h.Scenes {
				h.Scenes[i] = internStr(h.Scenes[i])
			}
			h.Workspaces = compactSlice(h.Workspaces)
			for i := range h.Workspaces {
				h.Workspaces[i] = internStr(h.Workspaces[i])
			}
			h.QuoteIDs = compactSlice(h.QuoteIDs)
			h.DayPairs = compactSlice(h.DayPairs)
			h.DomainEvents = compactSlice(h.DomainEvents)
			for i := range h.DomainEvents {
				h.DomainEvents[i].Domain = internStr(h.DomainEvents[i].Domain)
			}
		}
	}
	if len(ms.ColdClaims) > 0 {
		pool := coldPool
		if pool == nil {
			pool = make(stringPool, 16)
		}
		ms.ColdClaims = internColdClaimsWith(ms.ColdClaims, pool.intern)
	}
}
