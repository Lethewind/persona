package exitaudit

import (
	"strings"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// ExitReport is one exit's findings.
type ExitReport struct {
	Name string `json:"name"`
	// Lines and Bytes are measured on the lines as carried: each line's
	// bytes plus one for its line break. Room is the exit's budget.
	Lines int `json:"lines"`
	Bytes int `json:"bytes"`
	Room  int `json:"room,omitempty"`
	// Checked counts the lines read; Unchecked lists the lines that rest on
	// entries none of which is live, and empty lines: nothing could be read
	// for them.
	Checked   int      `json:"checked"`
	Unchecked []string `json:"unchecked"`
	// Mismatch lists lines the readings do not let through at this exit's
	// session for a place or actor reason.
	Mismatch []LineFinding `json:"mismatch"`
	// MemberDetail lists, for lines resting on several entries, the members
	// that would be hidden here read alone. It is reported, not a failure.
	MemberDetail []LineFinding `json:"member_detail"`
	// Expired lists lines past their time here.
	Expired []LineFinding `json:"expired"`
	// Dangling lists lines carrying a place reference that names no place;
	// DanglingMarked those that carry one with the unresolved-place note.
	Dangling       []LineFinding `json:"dangling"`
	DanglingMarked []LineFinding `json:"dangling_marked"`
	// ConditionDropped lists lines whose entry, or a member entry of a line
	// resting on several, has a situation or an exception the line does not
	// carry.
	ConditionDropped []LineFinding `json:"condition_dropped"`
	// ContractMismatch lists the lines read from members whose reading by
	// the claims contract differs from the exits' own reading of them (an
	// entry with members read from its own fields, members side by side
	// without their corrections). Reported, not a failure: it falls to zero
	// once the exits build their members as the contract does.
	ContractMismatch []LineFinding `json:"members_contract_mismatch"`
	// NoEntry lists the lines that rest on no curated entry (fixed hints,
	// indexes, a project's relation skeleton, the contacts line): nothing is
	// read for them, and they are checked for dangling references only.
	NoEntry []string `json:"no_entry"`
	// NoGroupByReason counts checked lines whose contract reading carried a
	// non-empty settle.ClaimsReading.NoGroupReason (no_group_unstated,
	// no_group_user_rejected, no_group_expired). Reported, not a failure.
	NoGroupByReason map[string]int `json:"no_group_by_reason,omitempty"`
	// NoGroupUnstatedIDs lists checked line IDs whose contract reading
	// synthesized an unstated group (NoGroupUnstated) for review.
	NoGroupUnstatedIDs []string `json:"no_group_unstated_ids,omitempty"`
}

// LineFinding is one line and why it was listed.
type LineFinding struct {
	Line    string   `json:"line"`
	Entries []string `json:"entries,omitempty"`
	Reason  string   `json:"reason,omitempty"`
	Detail  string   `json:"detail,omitempty"`
}

func newExitReport(x Exit) ExitReport {
	return ExitReport{
		Name:             x.Name,
		Room:             x.Room,
		Mismatch:         make([]LineFinding, 0),
		MemberDetail:     make([]LineFinding, 0),
		Unchecked:        make([]string, 0),
		Expired:          make([]LineFinding, 0),
		Dangling:         make([]LineFinding, 0),
		DanglingMarked:   make([]LineFinding, 0),
		ConditionDropped: make([]LineFinding, 0),
		ContractMismatch: make([]LineFinding, 0),
		NoEntry:          make([]string, 0),
	}
}

func (a *auditor) exit(x Exit) ExitReport {
	r := newExitReport(x)
	f := x.Facts
	if strings.TrimSpace(f.Now) == "" {
		f.Now = a.today
	}
	for _, l := range x.Lines {
		r.Lines++
		r.Bytes += len(l.Text) + 1
		if x.QuoteList {
			// A phrase the assistant must not quote is carried to be avoided,
			// not followed: it is counted, not read.
			continue
		}
		if strings.TrimSpace(l.Text) == "" {
			r.Unchecked = append(r.Unchecked, l.ID)
			continue
		}
		if strings.TrimSpace(l.ID) == "" && len(l.Entries) == 0 {
			r.NoEntry = append(r.NoEntry, l.Text)
		} else {
			a.checkLine(&r, l, f)
		}
		if p, marked := danglingPhrase(l.Text); p != "" {
			fd := LineFinding{Line: l.ID, Entries: liveIDs(a, l.Entries), Detail: p}
			if fd.Line == "" {
				fd.Line = l.Text
			}
			if marked {
				r.DanglingMarked = append(r.DanglingMarked, fd)
			} else {
				r.Dangling = append(r.Dangling, fd)
			}
		}
	}
	return r
}

// liveIDs keeps the ids of live entries, first seen first, without repeats.
func liveIDs(a *auditor, ids []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] || a.live(id) == nil {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// liveEntries are the live entries with the given ids, first seen first,
// without repeats.
func (a *auditor) liveEntries(ids []string) []*entry.Entry {
	live := liveIDs(a, ids)
	out := make([]*entry.Entry, 0, len(live))
	for _, id := range live {
		out = append(out, a.live(id))
	}
	return out
}

// lookupRaw returns the entry with id from state without filtering non-live
// entries, so claims_read=on can follow MergedInto chains and classify dead
// members into user_rejected vs expired.
func (a *auditor) lookupRaw(id string) *entry.Entry {
	return a.in.Entries[strings.TrimSpace(id)]
}

// rawEntries returns all entries present in state for ids (live or non-live),
// first seen first, without repeats.
func (a *auditor) rawEntries(ids []string) ([]string, []*entry.Entry) {
	var outIDs []string
	var out []*entry.Entry
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		e := a.lookupRaw(id)
		if e == nil {
			continue
		}
		seen[id] = true
		outIDs = append(outIDs, id)
		out = append(out, e)
	}
	return outIDs, out
}

func recordNoGroup(r *ExitReport, lineID, reason string) {
	if reason == settle.NoGroupNone {
		return
	}
	if r.NoGroupByReason == nil {
		r.NoGroupByReason = map[string]int{}
	}
	r.NoGroupByReason[reason]++
	if reason == settle.NoGroupUnstated {
		if id := strings.TrimSpace(lineID); id != "" {
			r.NoGroupUnstatedIDs = append(r.NoGroupUnstatedIDs, id)
		}
	}
}

// hasMembers says whether an entry is read from its members: a class or an
// abstract entry with members.
func hasMembers(e *entry.Entry) bool {
	return (e.Grain == entry.Class || e.Grain == entry.Abstract) && len(e.Members) > 0
}

// checkLine reads a line at the exit's session as the claims contract reads
// it. A line that is a curated entry without members is read through that
// entry. A class or abstract entry with members, and any other line, is read
// from the entries under it with settle.ReadClaimsMembers, built by
// ContractMembers; each member's own reading is listed beside it for
// reference, and a line the exits read otherwise is listed apart. A line
// with no entry to read is unchecked.
func (a *auditor) checkLine(r *ExitReport, l Line, f settle.SessionFacts) {
	id := strings.TrimSpace(l.ID)
	self := a.live(id)
	if self != nil && !hasMembers(self) {
		r.Checked++
		rd := a.reading(self)
		recordNoGroup(r, l.ID, rd.NoGroupReason)
		judge(r, l, []string{id}, settle.MatchClaims(rd, f))
		a.conditions(r, l, []*entry.Entry{self})
		return
	}
	if a.useClaims {
		a.checkLineClaimsOn(r, l, id, self, f)
		return
	}
	var ids []string
	if self != nil {
		ids = liveIDs(a, self.Members)
	} else {
		ids = liveIDs(a, l.Entries)
	}
	if len(ids) == 0 {
		r.Unchecked = append(r.Unchecked, l.ID)
		return
	}
	r.Checked++
	tops := a.liveEntries(ids)
	contractReading := a.membersReading(id, tops)
	recordNoGroup(r, l.ID, contractReading.NoGroupReason)
	contract := settle.MatchClaims(contractReading, f)
	judge(r, l, ids, contract)
	exitTops := tops
	if len(l.ExitEntries) > 0 {
		exitTops = a.liveEntries(l.ExitEntries)
	}
	if exit := settle.MatchClaims(a.exitReading(id, self, exitTops), f); exit.Shown != contract.Shown || exit.Reason != contract.Reason {
		r.ContractMismatch = append(r.ContractMismatch, LineFinding{Line: l.ID, Entries: ids, Detail: "contract=" + gotOf(contract) + " exit=" + gotOf(exit)})
	}
	if self != nil {
		// The line is the entry's own text: its own conditions must be on it.
		a.conditions(r, l, []*entry.Entry{self})
	} else {
		a.conditions(r, l, tops)
	}
	var alone []string
	for _, m := range tops {
		var res settle.MatchResult
		if hasMembers(m) {
			// A member with members of its own is read from them, as a line.
			res = settle.MatchClaims(a.membersReading(m.ID, a.liveEntries(m.Members)), f)
		} else {
			res = a.match(m, f)
		}
		if !res.Shown {
			alone = append(alone, m.ID+":"+string(res.Reason))
		}
	}
	if len(alone) > 0 {
		r.MemberDetail = append(r.MemberDetail, LineFinding{Line: l.ID, Entries: ids, Detail: strings.Join(alone, ",")})
	}
}

func (a *auditor) checkLineClaimsOn(r *ExitReport, l Line, id string, self *entry.Entry, f settle.SessionFacts) {
	var ids []string
	var rawTops []*entry.Entry
	if self != nil {
		ids = liveIDs(a, self.Members)
		if len(ids) == 0 {
			ids = []string{id}
		}
		rawTops = []*entry.Entry{self}
	} else {
		ids, rawTops = a.rawEntries(l.Entries)
		if len(rawTops) == 0 {
			if rawSelf := a.lookupRaw(id); rawSelf != nil {
				ids = []string{id}
				rawTops = []*entry.Entry{rawSelf}
			}
		}
	}
	if len(rawTops) == 0 {
		r.Unchecked = append(r.Unchecked, l.ID)
		return
	}
	r.Checked++
	contractReading := a.membersReadingFor(id, self, rawTops)
	recordNoGroup(r, l.ID, contractReading.NoGroupReason)
	contract := settle.MatchClaims(contractReading, f)
	judge(r, l, ids, contract)
	exitTops := rawTops
	if len(l.ExitEntries) > 0 {
		_, exitTops = a.rawEntries(l.ExitEntries)
	}
	if exit := settle.MatchClaims(a.exitReading(id, self, exitTops), f); exit.Shown != contract.Shown || exit.Reason != contract.Reason {
		r.ContractMismatch = append(r.ContractMismatch, LineFinding{Line: l.ID, Entries: ids, Detail: "contract=" + gotOf(contract) + " exit=" + gotOf(exit)})
	}
	if self != nil {
		a.conditions(r, l, []*entry.Entry{self})
	} else {
		a.conditions(r, l, a.liveEntries(ids))
	}
	var alone []string
	aloneTops := a.liveEntries(ids)
	if self != nil {
		aloneTops = a.liveEntries(self.Members)
	}
	for _, m := range aloneTops {
		var res settle.MatchResult
		if hasMembers(m) {
			res = settle.MatchClaims(a.membersReadingFor(m.ID, m, []*entry.Entry{m}), f)
		} else {
			res = a.match(m, f)
		}
		if !res.Shown {
			alone = append(alone, m.ID+":"+string(res.Reason))
		}
	}
	if len(alone) > 0 {
		r.MemberDetail = append(r.MemberDetail, LineFinding{Line: l.ID, Entries: ids, Detail: strings.Join(alone, ",")})
	}
}

// membersReading reads a line independently from state according to the member
// contract (without delegating to exitline or settle.ContractTopEntries):
// under claims_read=on, any member already reached inside a class/abstract
// container in tops within depth 6 is evaluated only under its container with
// container exclusions intact while entries beyond depth 6 stay top-level so
// deep chains are never over-pruned. Under claims_read=off and shadow, raw
// tops pass straight to ContractMembers identically to the pre-wiring baseline.
func (a *auditor) membersReading(id string, tops []*entry.Entry) settle.ClaimsReading {
	return a.membersReadingFor(id, nil, tops)
}

func (a *auditor) membersReadingFor(id string, self *entry.Entry, tops []*entry.Entry) settle.ClaimsReading {
	ctx := a.in.Base
	ctx.ID = id
	ctx.Corrections = a.corrections(id)
	if a.useClaims {
		ctx.MainSpaceNames = settle.NormalizeMainSpaceNames(ctx.MainSpaceNames)
		skipRootID := ""
		if self != nil {
			skipRootID = strings.TrimSpace(self.ID)
		}
		raw := a.buildIndependentContractMembers(tops, skipRootID)
		return settle.ReadClaimsMembers(pruneReachedTopMembers(raw), ctx)
	}
	return settle.ReadClaimsMembers(ContractMembers(tops, a.live, a.corrections, entry.ClaimBirthChannel), ctx)
}

// pruneReachedTopMembers drops top-level members that are already present as
// descendants inside a retained top-level container member, without calling
// settle.ContractTopEntries. Non-dominated container roots are identified first
// so a pruned intermediate container cannot hide a descendant beyond a root's
// depth limit, and mutual cycles retain the earlier member deterministically.
func pruneReachedTopMembers(members []settle.ClaimsMember) []settle.ClaimsMember {
	if len(members) < 2 {
		return members
	}
	memberID := func(m settle.ClaimsMember) string {
		if id := strings.TrimSpace(m.ID); id != "" {
			return id
		}
		if m.Entry != nil {
			return strings.TrimSpace(m.Entry.ID)
		}
		return ""
	}
	desc := make([]map[string]bool, len(members))
	var collect func(ms []settle.ClaimsMember, out map[string]bool)
	collect = func(ms []settle.ClaimsMember, out map[string]bool) {
		for _, m := range ms {
			if m.Dead {
				continue
			}
			if id := memberID(m); id != "" {
				out[id] = true
			}
			if len(m.Members) > 0 {
				collect(m.Members, out)
			}
		}
	}
	for i, m := range members {
		if !m.Dead && m.Entry == nil && len(m.Members) > 0 {
			found := make(map[string]bool)
			collect(m.Members, found)
			if len(found) > 0 {
				desc[i] = found
			}
		}
	}
	dominated := make([]bool, len(members))
	for j, mj := range members {
		if mj.Dead {
			continue
		}
		idj := memberID(mj)
		if idj == "" {
			continue
		}
		for i, mi := range members {
			if i == j || len(desc[i]) == 0 || !desc[i][idj] {
				continue
			}
			idi := memberID(mi)
			mutual := idi != "" && len(desc[j]) > 0 && desc[j][idi]
			if !mutual || i < j {
				dominated[j] = true
				break
			}
		}
	}
	covered := make([]bool, len(members))
	for j, mj := range members {
		if mj.Dead {
			continue
		}
		idj := memberID(mj)
		if idj == "" {
			continue
		}
		for i := range members {
			if i == j || dominated[i] || len(desc[i]) == 0 {
				continue
			}
			if desc[i][idj] {
				covered[j] = true
				break
			}
		}
	}
	out := make([]settle.ClaimsMember, 0, len(members))
	for i, m := range members {
		if covered[i] {
			continue
		}
		out = append(out, m)
	}
	if len(out) == 0 {
		return members
	}
	return out
}

// buildIndependentContractMembers builds the member contract tree up to depth 6
// with path-scoped cycle detection, merge-chain tracing, and dead-cause
// classification independently from state entries for the audit's contract side
// (never sharing exitline's reading path) so members_contract_mismatch genuinely
// checks the exit against the state-derived member contract.
func (a *auditor) buildIndependentContractMembers(tops []*entry.Entry, skipRootCorrID string) []settle.ClaimsMember {
	const maxDepth = 6
	pathVisited := map[string]bool{}
	var build func(e *entry.Entry, depth int) (settle.ClaimsMember, bool)
	build = func(e *entry.Entry, depth int) (settle.ClaimsMember, bool) {
		if e == nil {
			return settle.ClaimsMember{}, false
		}
		if !e.Live() {
			resolved, ok := settle.ResolveEntryMergeChain(e, a.lookupRaw)
			if !ok || resolved == nil {
				return settle.ClaimsMember{ID: strings.TrimSpace(e.ID), Dead: true}, true
			}
			if !resolved.Live() {
				return settle.ClaimsMember{
					ID:        strings.TrimSpace(resolved.ID),
					Dead:      true,
					DeadCause: settle.DeadCauseOfEntry(resolved),
				}, true
			}
			e = resolved
		}
		id := strings.TrimSpace(e.ID)
		if id != "" {
			if pathVisited[id] {
				return settle.ClaimsMember{}, false
			}
			pathVisited[id] = true
			defer delete(pathVisited, id)
		}
		var mc []settle.ClaimsCorrection
		if skipRootCorrID == "" || id != skipRootCorrID {
			mc = a.corrections(e.ID)
		}
		m := settle.ClaimsMember{ID: id, Corrections: mc}
		if !hasMembers(e) {
			m.Entry = e
			m.Born = entry.ClaimBirthChannel(e)
			m.Claims = e.Claims
			return m, true
		}
		if depth < maxDepth {
			seenSibling := map[string]bool{}
			if id != "" {
				seenSibling[id] = true
			}
			for _, mid := range e.Members {
				mid = strings.TrimSpace(mid)
				if mid == "" || seenSibling[mid] {
					continue
				}
				seenSibling[mid] = true
				if child := a.lookupRaw(mid); child != nil {
					if built, ok := build(child, depth+1); ok {
						m.Members = append(m.Members, built)
					}
				}
			}
		}
		return m, true
	}
	out := make([]settle.ClaimsMember, 0, len(tops))
	seenTop := map[string]bool{}
	for _, e := range tops {
		if e == nil {
			continue
		}
		if e.Live() {
			eid := strings.TrimSpace(e.ID)
			if eid != "" {
				if seenTop[eid] {
					continue
				}
				seenTop[eid] = true
			}
		}
		if built, ok := build(e, 1); ok {
			out = append(out, built)
		}
	}
	return out
}

// ContractMembers builds the members settle.ReadClaimsMembers reads for a
// line resting on the given entries by delegating to the shared
// settle.BuildContractMembers implementation (up to 6 levels deep with cycle
// detection, container fields omitted, per-member corrections preserved).
func ContractMembers(tops []*entry.Entry, live func(string) *entry.Entry, corrections func(string) []settle.ClaimsCorrection, born func(*entry.Entry) string) []settle.ClaimsMember {
	return settle.BuildContractMembers(tops, live, corrections, born, false)
}

// exitReading is the line read as the exits read it: when claims_read is on,
// exits resolve members through exitline.ReadingFromEntriesResolved using the
// exit's own backing list (ExitEntries when supplied); when off, the
// pre-wiring exit model is preserved byte-identically.
func (a *auditor) exitReading(id string, self *entry.Entry, tops []*entry.Entry) settle.ClaimsReading {
	if a.useClaims {
		src := &exitline.ClaimsSource{
			Mode:              exitline.ClaimsReadOn,
			Lookup:            a.lookupRaw,
			Corrections:       a.in.Log,
			CorrectionIndex:   a.corrIdx,
			CorrectionsLoaded: true,
			GroupOf:           a.in.GroupOf,
			CarrierAliases:    a.in.CarrierAliases,
			KnownProjects:     a.in.Base.KnownProjects,
			MainSpaceNames:    a.in.Base.MainSpaceNames,
			TodoClosed:        a.in.Base.TodoClosed,
		}
		if self != nil {
			return exitline.ReadingFromEntriesResolved(src, id, []*entry.Entry{self}, a.in.Base).Reading
		}
		return exitline.ReadingFromEntriesResolved(src, id, tops, a.in.Base).Reading
	}
	if self != nil {
		return a.reading(self)
	}
	if len(tops) == 1 {
		return a.reading(tops[0])
	}
	members := make([]settle.ClaimsMember, 0, len(tops))
	for _, e := range tops {
		members = append(members, settle.ClaimsMember{Entry: e, Born: entry.ClaimBirthChannel(e)})
	}
	ctx := a.in.Base
	ctx.ID = id
	ctx.Corrections = a.corrections(id)
	return settle.ReadClaimsMembers(members, ctx)
}

// judge files a line's reading: hidden for a place or actor reason is a
// mismatch, hidden for its time is expired.
func judge(r *ExitReport, l Line, ids []string, m settle.MatchResult) {
	switch {
	case m.Shown:
	case m.Reason == settle.HideExpired:
		r.Expired = append(r.Expired, LineFinding{Line: l.ID, Entries: ids, Reason: string(m.Reason), Detail: m.Detail})
	default:
		r.Mismatch = append(r.Mismatch, LineFinding{Line: l.ID, Entries: ids, Reason: string(m.Reason), Detail: m.Detail})
	}
}

// conditions lists the entries whose conditions the line drops.
func (a *auditor) conditions(r *ExitReport, l Line, es []*entry.Entry) {
	for _, e := range es {
		if missing := droppedConditions(e, l.Text); missing != "" {
			r.ConditionDropped = append(r.ConditionDropped, LineFinding{Line: l.ID, Entries: []string{e.ID}, Detail: missing})
		}
	}
}

// droppedConditions names the entry's condition fields (situation,
// exception, situations) that are set but not carried by the line, compared
// without spacing and punctuation. A condition the line carries cut short or
// in other words is listed too: the check errs toward listing.
func droppedConditions(e *entry.Entry, text string) string {
	line := squash(text)
	var missing []string
	conds := []struct{ name, value string }{{"situation", e.Situation}, {"exception", e.Exception}}
	for _, s := range e.Situations {
		conds = append(conds, struct{ name, value string }{"situations", s})
	}
	for _, c := range conds {
		v := squash(c.value)
		if v != "" && !strings.Contains(line, v) && !contains(missing, c.name) {
			missing = append(missing, c.name)
		}
	}
	return strings.Join(missing, ",")
}

// squash lower-cases s and drops spacing and punctuation.
func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func squash(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// danglingPhrases are place references that name no place once a line is
// read outside the session it was said in: the extraction prompt's list and
// their close variants. Latin phrases match as whole words only. This is the
// audit's only copy of the list.
var danglingPhrases = []string{
	"本系统", "这个系统", "该系统",
	"这个工作区", "本工作区", "该工作区", "当前工作区",
	"这个项目", "本项目", "该项目", "当前项目",
	"在任务中", "这个任务", "本任务", "当前任务",
	"这里",
	"本仓库", "这个仓库", "当前仓库", "这台机器", "当前环境",
	"this system", "this workspace", "the current workspace",
	"this project", "the current project",
	"in this task", "this task", "the current task",
	"this repo", "this repository", "this machine",
	"here",
}

// unresolvedNotes are the notes the extraction appends after a place
// reference it could not resolve. A line carrying one still has a dangling
// reference.
var unresolvedNotes = []string{"（出处不明）", "(source place unspecified)", "（出典不明）", "(출처 불명)"}

// danglingPhrase returns the first dangling place reference in text and
// whether the text carries the unresolved-place note. The note is looked for
// on its own and without regard to case: a line carrying it has a dangling
// reference even when the reference is not on the list, and the note itself
// is then returned.
func danglingPhrase(text string) (string, bool) {
	low := strings.ToLower(text)
	note := ""
	for _, n := range unresolvedNotes {
		if strings.Contains(low, strings.ToLower(n)) {
			note = n
			break
		}
	}
	for _, p := range danglingPhrases {
		if containsPhrase(low, p) {
			return p, note != ""
		}
	}
	if note != "" {
		return note, true
	}
	return "", false
}

// containsPhrase finds p in s; a phrase starting or ending with a Latin
// letter must not touch another letter or digit on that side.
func containsPhrase(s, p string) bool {
	for from := 0; ; {
		i := strings.Index(s[from:], p)
		if i < 0 {
			return false
		}
		i += from
		j := i + len(p)
		if (!asciiWordByte(p[0]) || i == 0 || !asciiWordByte(s[i-1])) && (!asciiWordByte(p[len(p)-1]) || j == len(s) || !asciiWordByte(s[j])) {
			return true
		}
		from = i + 1
	}
}

func asciiWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}
