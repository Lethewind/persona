package exitaudit

import (
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// LogReport is what the audit finds in the applicability correction log.
type LogReport struct {
	Events int `json:"events"`
	// Unreadable are the lines the reader skipped; Stopped is set when it
	// could not read past one of them.
	Unreadable []settle.ApplicabilityLogIssue `json:"unreadable"`
	Stopped    bool                           `json:"stopped"`
	// Grade counts.
	User     int `json:"user"`
	Reading  int `json:"reading"`
	Periodic int `json:"periodic"`
	// ReadingRevokesOfUser counts reading revokes aimed at a user event;
	// the replay ignores them.
	ReadingRevokesOfUser int `json:"reading_revokes_of_user"`
	// ImportedWholeSystemExclusions counts bare system-root place exclusions
	// written with origin="import". Omitted when zero to preserve existing JSON
	// output when no imported whole-system exclusions exist.
	ImportedWholeSystemExclusions int `json:"imported_whole_system_exclusions,omitempty"`
	// MissingGroups lists events whose group no live entry or active carrier
	// maps to.
	MissingGroups []EventRef `json:"missing_groups"`
	// BrokenCarrierChains lists events whose carrier or entry merge chain hit
	// a cycle or exceeded the hop bound (hard check carrier_chain_broken).
	BrokenCarrierChains []BrokenCarrierChainRef `json:"broken_carrier_chains,omitempty"`
	// OrphanedCorrections lists active user-grade exclusions on terminally
	// inactive carriers whose original backing entries overlap an active
	// carrier lacking a matching user-grade correction (hard check
	// correction_orphaned).
	OrphanedCorrections []OrphanedCorrectionRef `json:"orphaned_corrections,omitempty"`
	// InactiveCarriers lists events targeting transitioned or non-overlapping
	// inactive carriers/entries (informational, excluded from missing_groups).
	InactiveCarriers []InactiveCarrierRef `json:"inactive_carriers,omitempty"`
	// ReimportCandidates lists non-revoked events on transitioned groups with
	// an active successor for operator review and re-import.
	ReimportCandidates []ReimportCandidate `json:"reimport_candidates,omitempty"`
	// UserNotMain lists user events whose basis is neither the main
	// conversation nor a phone confirmation; SupervisorRelayed lists the
	// user events a supervisor relayed. Both are reported, not failures.
	UserNotMain       []EventRef `json:"user_not_main"`
	SupervisorRelayed []EventRef `json:"supervisor_relayed"`
}

// ReimportCandidateOverExcludesWarning warns operators before re-importing an
// inherited user-grade exclusion onto a many-to-one merged successor.
const ReimportCandidateOverExcludesWarning = "re-importing onto new_group makes over-exclusion permanent in the log; review before applying"

// BrokenCarrierChainRef records a log event whose carrier or entry merge chain
// hit a cycle or exceeded the hop limit.
type BrokenCarrierChainRef struct {
	Event  string `json:"event"`
	Group  string `json:"group"`
	Type   string `json:"type"`
	By     string `json:"by"`
	Reason string `json:"reason"`
}

// OrphanedCorrectionRef records an active user-grade exclusion left on a
// terminally inactive carrier whose original backing entries overlap one or
// more active carriers lacking a matching user-grade correction.
type OrphanedCorrectionRef struct {
	Event         string   `json:"event"`
	Group         string   `json:"group"`
	Type          string   `json:"type"`
	Reason        string   `json:"reason"`
	ActiveTargets []string `json:"active_targets"`
}

// InactiveCarrierRef records a log event targeting an inactive or transitioned
// carrier or entry group.
type InactiveCarrierRef struct {
	Event     string `json:"event"`
	Group     string `json:"group"`
	Type      string `json:"type"`
	By        string `json:"by"`
	Reason    string `json:"reason"`
	Successor string `json:"successor,omitempty"`
}

// ReimportCandidate lists an active correction on a transitioned carrier or
// entry group that can be reviewed and re-imported onto its live successor.
type ReimportCandidate struct {
	Event              string `json:"event"`
	OldGroup           string `json:"old_group"`
	NewGroup           string `json:"new_group"`
	Type               string `json:"type"`
	By                 string `json:"by"`
	Reason             string `json:"reason"`
	OverExcludes       bool   `json:"over_excludes,omitempty"`
	OtherMergedSources int    `json:"other_merged_sources,omitempty"`
	Warning            string `json:"warning,omitempty"`
}

// EventRef points at one log event and its basis.
type EventRef struct {
	Event  string `json:"event"`
	Group  string `json:"group"`
	Type   string `json:"type"`
	Kind   string `json:"basis_kind,omitempty"`
	Source string `json:"basis_source,omitempty"`
	Ref    string `json:"basis_ref,omitempty"`
	Day    string `json:"basis_day,omitempty"`
}

// mainConversationSource is the evidence source of the user's chats with
// the assistant.
const mainConversationSource = entry.SrcAssistant

func eventRef(ev settle.ApplicabilityLogEvent) EventRef {
	return EventRef{
		Event:  strings.TrimSpace(ev.ID),
		Group:  strings.TrimSpace(ev.Group),
		Type:   string(ev.Type),
		Kind:   strings.TrimSpace(ev.Basis.Kind),
		Source: strings.TrimSpace(ev.Basis.Source),
		Ref:    strings.TrimSpace(ev.Basis.Ref),
		Day:    strings.TrimSpace(ev.Basis.Day),
	}
}

func (a *auditor) log() LogReport {
	r := LogReport{
		Events:            len(a.in.Log),
		Unreadable:        make([]settle.ApplicabilityLogIssue, 0, len(a.in.LogIssues)),
		MissingGroups:     make([]EventRef, 0),
		UserNotMain:       make([]EventRef, 0),
		SupervisorRelayed: make([]EventRef, 0),
	}
	for _, is := range a.in.LogIssues {
		r.Unreadable = append(r.Unreadable, is)
		if is.Stopped {
			r.Stopped = true
		}
	}
	by := gradeIndex(a.in.Log)
	revoked := revokedLogIndices(a.in.Log, by)
	superseded := a.supersededAnswerIndices(by)
	for idx, ev := range a.in.Log {
		switch ev.By {
		case settle.ApplicabilityByUser:
			r.User++
		case settle.ApplicabilityByReading:
			r.Reading++
			if ev.Type == settle.ApplicabilityRevoke && by[strings.TrimSpace(ev.Revokes)] == settle.ApplicabilityByUser {
				r.ReadingRevokesOfUser++
			}
		case settle.ApplicabilityByPeriodic:
			r.Periodic++
		}
		if isImportedWholeSystemExclusion(ev) {
			r.ImportedWholeSystemExclusions++
		}
		if g := strings.TrimSpace(ev.Group); !a.isActiveGroup(g) {
			a.classifyInactiveLogEvent(&r, ev, g, revoked[idx], superseded[idx])
		}
		if ev.By != settle.ApplicabilityByUser {
			continue
		}
		switch strings.TrimSpace(ev.Basis.Kind) {
		case settle.BasisPhoneConfirmed:
		case settle.BasisSupervisorRelayed:
			r.SupervisorRelayed = append(r.SupervisorRelayed, eventRef(ev))
		case settle.BasisUserSaid:
			if !strings.EqualFold(strings.TrimSpace(ev.Basis.Source), mainConversationSource) {
				r.UserNotMain = append(r.UserNotMain, eventRef(ev))
			}
		default:
			r.UserNotMain = append(r.UserNotMain, eventRef(ev))
		}
	}
	return r
}

func (a *auditor) isActiveGroup(g string) bool {
	return len(a.groups[g]) > 0 || len(a.carriers[g]) > 0
}

func (a *auditor) classifyInactiveLogEvent(r *LogReport, ev settle.ApplicabilityLogEvent, g string, isRevoked, isSuperseded bool) {
	tr, hasTr := a.in.CarrierTransitions[g]
	if !hasTr {
		r.MissingGroups = append(r.MissingGroups, eventRef(ev))
		return
	}
	evID := strings.TrimSpace(ev.ID)
	if tr.ChainBroken {
		r.BrokenCarrierChains = append(r.BrokenCarrierChains, BrokenCarrierChainRef{
			Event:  evID,
			Group:  g,
			Type:   string(ev.Type),
			By:     string(ev.By),
			Reason: tr.Reason,
		})
		return
	}
	succ := strings.TrimSpace(tr.Successor)
	if succ != "" && a.isActiveGroup(succ) {
		r.InactiveCarriers = append(r.InactiveCarriers, InactiveCarrierRef{
			Event:     evID,
			Group:     g,
			Type:      string(ev.Type),
			By:        string(ev.By),
			Reason:    tr.Reason,
			Successor: succ,
		})
		candidate := !isRevoked && !isSuperseded && (ev.Type == settle.ApplicabilityNotHere || ev.Type == settle.ApplicabilityHereToo)
		if tr.HasMergeHop {
			// Many-to-one merges inherit only user exclusions/revokes, so the
			// re-import list likewise offers only active user exclusions.
			candidate = candidate && ev.By == settle.ApplicabilityByUser && ev.Type == settle.ApplicabilityNotHere
		}
		if candidate {
			cand := ReimportCandidate{
				Event:    evID,
				OldGroup: g,
				NewGroup: succ,
				Type:     string(ev.Type),
				By:       string(ev.By),
				Reason:   tr.Reason,
			}
			if tr.HasMergeHop && tr.OtherMergedSources > 0 {
				cand.OverExcludes = true
				cand.OtherMergedSources = tr.OtherMergedSources
				cand.Warning = ReimportCandidateOverExcludesWarning
			}
			r.ReimportCandidates = append(r.ReimportCandidates, cand)
		}
		return
	}
	if !isRevoked && !isSuperseded && ev.By == settle.ApplicabilityByUser && ev.Type == settle.ApplicabilityNotHere {
		if unprotected := a.unprotectedOverlappingActiveCarriers(tr.OrigBacking, ev); len(unprotected) > 0 {
			r.OrphanedCorrections = append(r.OrphanedCorrections, OrphanedCorrectionRef{
				Event:         evID,
				Group:         g,
				Type:          string(ev.Type),
				Reason:        tr.Reason,
				ActiveTargets: unprotected,
			})
			return
		}
	}
	r.InactiveCarriers = append(r.InactiveCarriers, InactiveCarrierRef{
		Event:  evID,
		Group:  g,
		Type:   string(ev.Type),
		By:     string(ev.By),
		Reason: tr.Reason,
	})
}

func revokedLogIndices(evs []settle.ApplicabilityLogEvent, by map[string]settle.ApplicabilityLogBy) []bool {
	out := make([]bool, len(evs))
	if len(evs) == 0 {
		return out
	}
	byGroup := map[string][]int{}
	for i, ev := range evs {
		g := strings.TrimSpace(ev.Group)
		if g == "" || ev.By == settle.ApplicabilityByPeriodic {
			continue
		}
		if ev.By == settle.ApplicabilityByReading && ev.Type == settle.ApplicabilityRevoke && by[strings.TrimSpace(ev.Revokes)] == settle.ApplicabilityByUser {
			continue
		}
		byGroup[g] = append(byGroup[g], i)
	}
	for _, idxs := range byGroup {
		groupEvs := make([]settle.ApplicabilityLogEvent, len(idxs))
		for j, orig := range idxs {
			groupEvs[j] = evs[orig]
		}
		rev := settle.ApplicabilityLogRevoked(groupEvs)
		for j, orig := range idxs {
			if rev[j] {
				out[orig] = true
			}
		}
	}
	return out
}

// supersededAnswerIndices reports log indices of user exclusions for which a
// later opposite user answer covers every session the exclusion named. It uses
// the same supersededAt predicate as regression probes, so orphan checks and
// re-import candidates do not resurrect a choice the user already changed.
func (a *auditor) supersededAnswerIndices(by map[string]settle.ApplicabilityLogBy) map[int]bool {
	out := map[int]bool{}
	byGroup := map[string][]int{}
	for i, ev := range a.in.Log {
		g := strings.TrimSpace(ev.Group)
		if g == "" || ev.By == settle.ApplicabilityByPeriodic {
			continue
		}
		byGroup[g] = append(byGroup[g], i)
	}
	for _, idxs := range byGroup {
		answers := a.answers(idxs, by)
		for i, an := range answers {
			if an.ev.Type != settle.ApplicabilityNotHere || len(an.probes) == 0 {
				continue
			}
			later := answers[i+1:]
			all := true
			for _, p := range an.probes {
				if !supersededAt(later, an, p) {
					all = false
					break
				}
			}
			if all {
				out[an.logIdx] = true
			}
		}
	}
	return out
}

func (a *auditor) unprotectedOverlappingActiveCarriers(origBacking []string, ev settle.ApplicabilityLogEvent) []string {
	if len(origBacking) == 0 || len(a.carriers) == 0 {
		return nil
	}
	origSet := make(map[string]bool, len(origBacking))
	for _, id := range origBacking {
		if id = strings.TrimSpace(id); id != "" {
			origSet[id] = true
		}
	}
	if len(origSet) == 0 {
		return nil
	}
	cids := make([]string, 0, len(a.carriers))
	for cid := range a.carriers {
		cids = append(cids, cid)
	}
	sort.Strings(cids)
	var unprotected []string
	for _, cid := range cids {
		overlaps := false
		for _, eid := range a.carriers[cid] {
			if origSet[eid] {
				overlaps = true
				break
			}
		}
		if !overlaps {
			continue
		}
		if !a.activeGroupCoversUserExclusion(cid, ev) {
			unprotected = append(unprotected, cid)
		}
	}
	return unprotected
}

func (a *auditor) activeGroupCoversUserExclusion(cid string, ev settle.ApplicabilityLogEvent) bool {
	corrs := a.corrIdx.SelectWithAliases(cid, a.in.GroupOf, a.in.CarrierAliases)
	var userEvents []settle.ApplicabilityCorrection
	for _, c := range corrs {
		if !c.Reading {
			userEvents = append(userEvents, c.Event)
		}
	}
	if len(userEvents) == 0 {
		return false
	}
	dim, ok := settle.ApplicabilityLogDimension(ev)
	if !ok {
		return false
	}
	var places []settle.Place
	if ev.Place != nil {
		places = []settle.Place{*ev.Place}
	}
	probes := a.probes(ev, dim, places)
	if len(probes) == 0 {
		return false
	}
	app := settle.ComputeApplicability(settle.ApplicabilityInput{
		ID:             cid,
		Scopes:         []entry.Scope{{Kind: entry.ScopeGlobal}},
		Corrections:    userEvents,
		KnownProjects:  a.in.Base.KnownProjects,
		MainSpaceNames: a.in.Base.MainSpaceNames,
	})
	for _, p := range probes {
		m := settle.Match(app, p)
		if m.Shown || !sameDimension(dim, m.Reason) {
			return false
		}
	}
	return true
}

// isImportedWholeSystemExclusion reports whether ev is an imported bare
// system-root place exclusion (origin="import", not_applicable_here, place
// naming only a system).
func isImportedWholeSystemExclusion(ev settle.ApplicabilityLogEvent) bool {
	if !strings.EqualFold(strings.TrimSpace(ev.Origin), settle.OriginImport) || ev.Type != settle.ApplicabilityNotHere || ev.Dimension != settle.CorrectionDimensionPlace || ev.Place == nil {
		return false
	}
	p := ev.Place
	return strings.TrimSpace(p.System) != "" && strings.TrimSpace(p.Space) == "" && strings.TrimSpace(p.Project) == "" && strings.TrimSpace(p.Task) == ""
}

// gradeIndex maps each event id to the grade of its first line.
func gradeIndex(evs []settle.ApplicabilityLogEvent) map[string]settle.ApplicabilityLogBy {
	by := make(map[string]settle.ApplicabilityLogBy, len(evs))
	for _, ev := range evs {
		id := strings.TrimSpace(ev.ID)
		if _, seen := by[id]; !seen && id != "" {
			by[id] = ev.By
		}
	}
	return by
}

// RegressionReport is the check of the user's past corrections: every
// correction the user made themselves, still in force, is a standard answer
// for the occasion it names, and the current reading must still give it.
type RegressionReport struct {
	// Answers is the number of standard answers checked; Probes the number
	// of (answer, entry, session) readings made.
	Answers int `json:"answers"`
	Probes  int `json:"probes"`
	// Violations are readings that no longer give the user's answer.
	Violations []RegressionFinding `json:"violations"`
	// Unverifiable are answers that cannot be checked: their group has no
	// live entry, their dimension is unknown, or they name no session.
	Unverifiable []RegressionFinding `json:"unverifiable"`
	// Expired are readings stopped by the entry's time, Undetermined those
	// stopped in the other dimension first: the answer's own dimension could
	// not be read there. Both are reported, not failures.
	Expired      []RegressionFinding `json:"expired"`
	Undetermined []RegressionFinding `json:"undetermined"`
	// Superseded counts probes skipped because a later user answer of the
	// opposite kind reaches the same session.
	Superseded int `json:"superseded"`
	// RetiredCarriers lists user answers targeting terminally inactive
	// non-orphaned carriers/entries or non-inherited applies_here_too events
	// on merged predecessors (informational, excluded from unverifiable).
	RetiredCarriers []RegressionFinding `json:"retired_carriers,omitempty"`
}

// RegressionFinding is one answer at one session.
type RegressionFinding struct {
	Event   string               `json:"event"`
	Group   string               `json:"group"`
	Entry   string               `json:"entry,omitempty"`
	Type    string               `json:"type"`
	Session *settle.SessionFacts `json:"session,omitempty"`
	Expect  string               `json:"expect"`
	Got     string               `json:"got,omitempty"`
	// Why says why an unverifiable answer could not be checked.
	Why string `json:"why,omitempty"`
}

// answer is one standard answer with the sessions it names. why is set when
// the answer cannot be checked at all.
type answer struct {
	logIdx int
	ev     settle.ApplicabilityLogEvent
	dim    settle.CorrectionDimension
	probes []settle.SessionFacts
	why    string
}

// Reasons an answer cannot be checked.
const (
	whyGroupGone        = "no live entry in the group"
	whyUnknownDimension = "unknown dimension"
	whyNoSession        = "names no session"
)

// Synthetic coordinates for the sessions an answer implies but does not
// name: a project under a bare system, and a system other than the
// assistant's own.
const (
	probeProject = "exit-audit-probe-project"
	probeSystem  = "exit-audit-probe-system"
)

func (a *auditor) regression() RegressionReport {
	r := RegressionReport{
		Violations:   make([]RegressionFinding, 0),
		Unverifiable: make([]RegressionFinding, 0),
		Expired:      make([]RegressionFinding, 0),
		Undetermined: make([]RegressionFinding, 0),
	}
	byGroup := map[string][]int{}
	var order []string
	for i, ev := range a.in.Log {
		g := strings.TrimSpace(ev.Group)
		if g == "" || ev.By == settle.ApplicabilityByPeriodic {
			continue
		}
		if _, ok := byGroup[g]; !ok {
			order = append(order, g)
		}
		byGroup[g] = append(byGroup[g], i)
	}
	sort.Strings(order)
	by := gradeIndex(a.in.Log)
	superseded := a.supersededAnswerIndices(by)
	answersByGroup := make(map[string][]answer, len(order))
	for _, g := range order {
		answersByGroup[g] = a.answers(byGroup[g], by)
	}
	for _, g := range order {
		answers := answersByGroup[g]
		r.Answers += len(answers)
		ids := a.groups[g]
		carrierBacking := a.carriers[g]
		if len(ids) == 0 && len(carrierBacking) == 0 {
			a.regressionInactiveGroup(&r, g, answers, answersByGroup, superseded)
			continue
		}
		for i, an := range answers {
			base := RegressionFinding{Event: strings.TrimSpace(an.ev.ID), Group: g, Type: string(an.ev.Type), Expect: expectOf(an.ev.Type)}
			if an.why != "" {
				appendRegressionWithWhy(&r.Unverifiable, base, an.probes, an.why)
				continue
			}
			for _, p := range an.probes {
				if supersededAt(answers[i+1:], an, p) {
					r.Superseded++
					continue
				}
				for _, id := range ids {
					r.Probes++
					m := a.match(a.live(id), p)
					recordVerdict(&r, base, id, p, an, m)
				}
				if len(ids) == 0 && len(carrierBacking) > 0 {
					r.Probes++
					m := settle.MatchClaims(a.membersReading(g, a.liveEntries(carrierBacking)), p)
					recordVerdict(&r, base, g, p, an, m)
				}
			}
		}
	}
	return r
}

func appendRegressionWithWhy(dst *[]RegressionFinding, base RegressionFinding, probes []settle.SessionFacts, why string) {
	if len(probes) == 0 {
		f := base
		f.Why = why
		*dst = append(*dst, f)
		return
	}
	for _, p := range probes {
		f := base
		f.Session, f.Why = sessionCopy(p), why
		*dst = append(*dst, f)
	}
}

func recordVerdict(r *RegressionReport, base RegressionFinding, entryID string, p settle.SessionFacts, an answer, m settle.MatchResult) string {
	v := verdict(an, m)
	f := base
	f.Entry, f.Session, f.Got = entryID, sessionCopy(p), gotOf(m)
	switch v {
	case verdictViolation:
		r.Violations = append(r.Violations, f)
	case verdictExpired:
		r.Expired = append(r.Expired, f)
	case verdictUndetermined:
		r.Undetermined = append(r.Undetermined, f)
	}
	return v
}

func (a *auditor) regressionInactiveGroup(r *RegressionReport, g string, answers []answer, answersByGroup map[string][]answer, superseded map[int]bool) {
	tr, hasTr := a.in.CarrierTransitions[g]
	if !hasTr {
		for _, an := range answers {
			base := RegressionFinding{Event: strings.TrimSpace(an.ev.ID), Group: g, Type: string(an.ev.Type), Expect: expectOf(an.ev.Type)}
			why := an.why
			if why == "" {
				why = whyGroupGone
			}
			appendRegressionWithWhy(&r.Unverifiable, base, an.probes, why)
		}
		return
	}
	if tr.ChainBroken {
		for _, an := range answers {
			base := RegressionFinding{Event: strings.TrimSpace(an.ev.ID), Group: g, Type: string(an.ev.Type), Expect: expectOf(an.ev.Type)}
			why := an.why
			if why == "" {
				why = "carrier chain broken (" + tr.Reason + ")"
			}
			appendRegressionWithWhy(&r.Unverifiable, base, an.probes, why)
		}
		return
	}
	succ := strings.TrimSpace(tr.Successor)
	if succ != "" && a.isActiveGroup(succ) {
		succIDs := a.groups[succ]
		succBacking := a.carriers[succ]
		succAnswers := answersByGroup[succ]
		for i, an := range answers {
			base := RegressionFinding{Event: strings.TrimSpace(an.ev.ID), Group: g, Type: string(an.ev.Type), Expect: expectOf(an.ev.Type)}
			if an.why != "" {
				appendRegressionWithWhy(&r.Unverifiable, base, an.probes, an.why)
				continue
			}
			if tr.HasMergeHop && an.ev.Type == settle.ApplicabilityHereToo {
				appendRegressionWithWhy(&r.RetiredCarriers, base, an.probes, "applies_here_too not inherited on merge (successor "+succ+")")
				continue
			}
			later := make([]answer, 0, len(answers[i+1:])+len(succAnswers))
			later = append(later, answers[i+1:]...)
			for _, sa := range succAnswers {
				if sa.logIdx > an.logIdx {
					later = append(later, sa)
				}
			}
			wireOffTargets := map[string]bool{}
			for _, p := range an.probes {
				if supersededAt(later, an, p) {
					r.Superseded++
					continue
				}
				for _, sid := range succIDs {
					r.Probes++
					m := a.match(a.live(sid), p)
					if recordVerdict(r, base, sid, p, an, m) != verdictExpired {
						wireOffTargets[sid] = true
					}
				}
				if len(succIDs) == 0 && len(succBacking) > 0 {
					r.Probes++
					m := settle.MatchClaims(a.membersReading(succ, a.liveEntries(succBacking)), p)
					if recordVerdict(r, base, succ, p, an, m) != verdictExpired {
						wireOffTargets[succ] = true
					}
				}
			}
			// Dual-mode successor check: when wire applicability is disabled,
			// user-grade exclusions must also trigger ReadingUserPartialExclusionReasons
			// so the extension conservatively withholds the successor line.
			if an.ev.Type == settle.ApplicabilityNotHere && len(wireOffTargets) > 0 {
				tids := make([]string, 0, len(wireOffTargets))
				for tid := range wireOffTargets {
					tids = append(tids, tid)
				}
				sort.Strings(tids)
				for _, tid := range tids {
					r.Probes++
					var rd settle.ClaimsReading
					if len(succIDs) > 0 {
						rd = a.reading(a.live(tid))
					} else {
						rd = a.membersReading(succ, a.liveEntries(succBacking))
					}
					corrs := a.corrections(tid)
					if len(settle.ReadingUserPartialExclusionReasons(rd, corrs, a.today)) == 0 {
						f := base
						f.Entry = tid
						f.Expect = "wire_off:omit_user_partial_exclusion"
						f.Got = "wire_off:would_send"
						f.Why = "wire-off conservative guard did not flag user exclusion on successor"
						r.Violations = append(r.Violations, f)
					}
				}
			}
		}
		return
	}
	for _, an := range answers {
		base := RegressionFinding{Event: strings.TrimSpace(an.ev.ID), Group: g, Type: string(an.ev.Type), Expect: expectOf(an.ev.Type)}
		if an.why != "" {
			appendRegressionWithWhy(&r.Unverifiable, base, an.probes, an.why)
			continue
		}
		if superseded[an.logIdx] {
			r.Superseded += len(an.probes)
			continue
		}
		if an.ev.Type == settle.ApplicabilityNotHere && len(a.unprotectedOverlappingActiveCarriers(tr.OrigBacking, an.ev)) > 0 {
			// The log report already records correction_orphaned for this event.
			// Do not also count the same answer as correction_unverifiable.
			continue
		}
		appendRegressionWithWhy(&r.RetiredCarriers, base, an.probes, tr.Reason)
	}
}

const (
	verdictHolds        = "holds"
	verdictViolation    = "violation"
	verdictExpired      = "expired"
	verdictUndetermined = "undetermined"
)

// verdict judges one reading against an answer in the answer's own
// dimension only. "Not applicable here" holds when that dimension stops the
// entry here; "applies here too" holds when the entry is shown with that
// dimension proven, and is undetermined when it is shown only because that
// dimension could not be read at the session. A stop for the entry's time is
// reported apart, and a stop in the other dimension leaves the answer's own
// dimension unread.
func verdict(an answer, m settle.MatchResult) string {
	if m.Shown {
		if an.ev.Type == settle.ApplicabilityNotHere {
			return verdictViolation
		}
		if an.dim == settle.CorrectionDimensionPlace && m.PlaceUnverified || an.dim == settle.CorrectionDimensionActor && m.ActorUnverified {
			return verdictUndetermined
		}
		return verdictHolds
	}
	if m.Reason == settle.HideExpired {
		return verdictExpired
	}
	if !sameDimension(an.dim, m.Reason) {
		return verdictUndetermined
	}
	if an.ev.Type == settle.ApplicabilityHereToo {
		return verdictViolation
	}
	return verdictHolds
}

func sessionCopy(p settle.SessionFacts) *settle.SessionFacts { return &p }

func expectOf(t settle.ApplicabilityCorrectionType) string {
	if t == settle.ApplicabilityNotHere {
		return "hidden"
	}
	return "shown"
}

func gotOf(m settle.MatchResult) string {
	if m.Shown {
		return "shown"
	}
	return "hidden:" + string(m.Reason)
}

// sameDimension says whether a hide reason belongs to the answer's
// dimension: an "applies here too" for a place is only contradicted by a
// place reason, one for an actor only by an actor reason.
func sameDimension(dim settle.CorrectionDimension, why settle.HideReason) bool {
	switch why {
	case settle.HidePlaceMismatch, settle.HidePlaceCorrected:
		return dim == settle.CorrectionDimensionPlace
	case settle.HideActorMismatch, settle.HideActorCorrected:
		return dim == settle.CorrectionDimensionActor
	}
	return false
}

// answers are the group's user events still in force, in file order, with
// their sessions. Revoke chains resolve as the replay resolves them
// (settle.ApplicabilityLogRevoked); a reading revoke of a user event has no
// effect. Reading events are never an answer. An answer whose dimension the
// replay would ignore, or that names no session, is kept with why set.
func (a *auditor) answers(idx []int, by map[string]settle.ApplicabilityLogBy) []answer {
	var evs []settle.ApplicabilityLogEvent
	var origIdx []int
	for _, i := range idx {
		ev := a.in.Log[i]
		if ev.By == settle.ApplicabilityByReading && ev.Type == settle.ApplicabilityRevoke && by[strings.TrimSpace(ev.Revokes)] == settle.ApplicabilityByUser {
			continue
		}
		evs = append(evs, ev)
		origIdx = append(origIdx, i)
	}
	revoked := settle.ApplicabilityLogRevoked(evs)
	var places []settle.Place
	for _, ev := range evs {
		if ev.Place != nil {
			places = append(places, *ev.Place)
		}
	}
	var out []answer
	for i, ev := range evs {
		if revoked[i] || ev.By != settle.ApplicabilityByUser {
			continue
		}
		if ev.Type != settle.ApplicabilityNotHere && ev.Type != settle.ApplicabilityHereToo {
			continue
		}
		dim, ok := settle.ApplicabilityLogDimension(ev)
		if !ok {
			out = append(out, answer{logIdx: origIdx[i], ev: ev, why: whyUnknownDimension})
			continue
		}
		an := answer{logIdx: origIdx[i], ev: ev, dim: dim, probes: a.probes(ev, dim, places)}
		if len(an.probes) == 0 {
			an.why = whyNoSession
		}
		out = append(out, an)
	}
	return out
}

// knownActors are the four actor roles, in a fixed order.
var knownActors = []settle.ActorRole{settle.ActorMain, settle.ActorLeader, settle.ActorWorker, settle.ActorBackground}

// mainSession is the user's main conversation in system with the actor left
// unknown.
func (a *auditor) mainSession(system string) settle.SessionFacts {
	return settle.SessionFacts{Place: settle.Place{System: system}, MainConversation: true, Now: a.today}
}

// placeSessions are the sessions a named place stands for. A bare system is
// read as its main conversation and as a project in it (a session at a
// system alone has no place to judge by); any other place as itself.
func (a *auditor) placeSessions(p settle.Place) []settle.SessionFacts {
	if strings.TrimSpace(p.Space) == "" && strings.TrimSpace(p.Project) == "" && strings.TrimSpace(p.Task) == "" {
		sys := strings.TrimSpace(p.System)
		if sys == "" {
			return nil
		}
		return []settle.SessionFacts{
			a.mainSession(sys),
			{Place: settle.Place{System: sys, Project: probeProject}, Now: a.today},
		}
	}
	return []settle.SessionFacts{{Place: p, Now: a.today}}
}

// probes are the sessions an answer names, with the other dimension left
// unknown so that it neither stops nor lets through. A place answer names
// its place; a whole-dimension place answer names the main conversation,
// every place the group's events name and a project in another system. An
// actor answer names that actor at no known place; a whole-dimension one
// every actor.
func (a *auditor) probes(ev settle.ApplicabilityLogEvent, dim settle.CorrectionDimension, places []settle.Place) []settle.SessionFacts {
	var out []settle.SessionFacts
	seen := map[string]bool{}
	add := func(fs ...settle.SessionFacts) {
		for _, f := range fs {
			k := sessionKey(f)
			if !seen[k] {
				seen[k] = true
				out = append(out, f)
			}
		}
	}
	if dim == settle.CorrectionDimensionActor {
		if ev.All {
			for _, r := range knownActors {
				add(settle.SessionFacts{Actor: r, Now: a.today})
			}
			return out
		}
		if r := settle.ActorRole(strings.ToLower(strings.TrimSpace(string(ev.Actor)))); r != "" {
			add(settle.SessionFacts{Actor: r, Now: a.today})
		}
		return out
	}
	if ev.All {
		add(a.mainSession(settle.SystemPersona))
		for _, p := range places {
			add(a.placeSessions(p)...)
		}
		add(settle.SessionFacts{Place: settle.Place{System: probeSystem, Project: probeProject}, Now: a.today})
		return out
	}
	if ev.Place != nil {
		add(a.placeSessions(*ev.Place)...)
	}
	return out
}

func sessionKey(f settle.SessionFacts) string {
	main := ""
	if f.MainConversation {
		main = "main"
	}
	return strings.Join([]string{
		strings.ToLower(strings.TrimSpace(f.Place.System)), strings.TrimSpace(f.Place.Space),
		strings.TrimSpace(f.Place.Project), strings.TrimSpace(f.Place.Task), main, string(f.Actor),
	}, "\x1f")
}

// supersededAt says whether a later answer of the opposite kind in the same
// dimension reaches session p: the user changed their mind there. A
// whole-dimension answer reaches every session; a place answer reaches the
// places it covers on the place line (settle.PlaceCovers), and a later
// "applies here too" also reaches the main conversation of its system
// when the earlier answer excluded every place (settle.PlaceSameLine); an
// actor answer reaches its actor.
func supersededAt(later []answer, an answer, p settle.SessionFacts) bool {
	for _, l := range later {
		if l.why == whyUnknownDimension || l.dim != an.dim || l.ev.Type == an.ev.Type {
			continue
		}
		if l.ev.All {
			return true
		}
		if l.dim == settle.CorrectionDimensionActor {
			if strings.EqualFold(strings.TrimSpace(string(l.ev.Actor)), strings.TrimSpace(string(p.Actor))) {
				return true
			}
			continue
		}
		if l.ev.Place == nil {
			continue
		}
		if settle.PlaceCovers(*l.ev.Place, p.Place) {
			return true
		}
		// In the main conversation a later "applies here too" anywhere in its
		// system lifts an earlier exclusion of every place, as the match lifts
		// it there; an exclusion of a named place is lifted only where the
		// later place covers the session (above).
		if p.MainConversation && an.ev.All && l.ev.Type == settle.ApplicabilityHereToo && settle.PlaceSameLine(*l.ev.Place, p.Place) {
			return true
		}
	}
	return false
}
