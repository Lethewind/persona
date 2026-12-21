package closeoutgate

import (
	"fmt"
	"strings"
	"time"
)

// Kind identifies one closeout gap. It is a plain string constant set rather
// than a named primitive type, so the new package adds no app-named-primitive.
type Kind = string

const (
	KindFindingsReviewRequired Kind = "findings_review_required"
	KindFindingOpen            Kind = "finding_open"
	KindDoneUnscoped           Kind = "done_unscoped"
	KindDoneEvidenceWeak       Kind = "done_evidence_weak"
	KindFollowUpUnbound        Kind = "follow_up_unbound"
	KindFollowUpUnsupervised   Kind = "follow_up_unsupervised"
	KindDecisionMissing        Kind = "decision_missing"
	KindDropMissing            Kind = "drop_missing"
	KindAcceptanceGap          Kind = "acceptance_gap"
)

// Gap is one concrete, independently actionable closeout problem. Its fields
// stay unexported: the application ratchet counts exported-field records, and
// this value is produced and consumed inside the library via constructors and
// accessors only.
type Gap struct {
	kind      Kind
	findingID string
	subject   string
	next      string
	fix       string
}

// NewGap builds a gap.
func NewGap(kind, findingID, subject, next, fix string) Gap {
	return Gap{kind: kind, findingID: findingID, subject: subject, next: next, fix: fix}
}

func (g Gap) Kind() string      { return g.kind }
func (g Gap) FindingID() string { return g.findingID }
func (g Gap) Subject() string   { return g.subject }
func (g Gap) Next() string      { return g.next }
func (g Gap) Fix() string       { return g.fix }

// followUpFact is one follow-up target's live state.
type followUpFact struct {
	id           string
	known        bool
	open         bool
	supervised   bool
	linked       bool
	boundNext    bool
	completedMet bool
}

// Facts is the live fact set for one finding. Fields are unexported with a
// builder so the package stays free of exported-field records while callers in
// the assistant root still construct it readably.
type Facts struct {
	id, summary, next string

	hasDone, doneEvidenceNonEmpty         bool
	hasFollowUp                           bool
	followUps                             []followUpFact
	hasDecision, decisionOK               bool
	hasDrop, dropOK                       bool
	doneScoped, doneCriteriaMet           bool
	doneFollowUpCovered, doneFindingBound bool
	doneContradiction                     bool
	briefClosed                           bool
}

// FactsBuilder constructs Facts.
type FactsBuilder struct{ f Facts }

func NewFacts(id, summary, next string) *FactsBuilder {
	return &FactsBuilder{f: Facts{id: id, summary: summary, next: next}}
}
func (b *FactsBuilder) Done(evidence string) *FactsBuilder {
	b.f.hasDone = true
	b.f.doneEvidenceNonEmpty = strings.TrimSpace(evidence) != ""
	return b
}
func (b *FactsBuilder) FollowUp(id string, known, open, supervised, linked, boundNext, completedMet bool) *FactsBuilder {
	b.f.hasFollowUp = true
	b.f.followUps = append(b.f.followUps, followUpFact{
		id: id, known: known, open: open, supervised: supervised,
		linked: linked, boundNext: boundNext, completedMet: completedMet,
	})
	return b
}
func (b *FactsBuilder) Decision(ok bool) *FactsBuilder {
	b.f.hasDecision, b.f.decisionOK = true, ok
	return b
}
func (b *FactsBuilder) Drop(ok bool) *FactsBuilder { b.f.hasDrop, b.f.dropOK = true, ok; return b }
func (b *FactsBuilder) Scope(scoped, criteriaMet, followCovered, findingBound bool) *FactsBuilder {
	b.f.doneScoped, b.f.doneCriteriaMet = scoped, criteriaMet
	b.f.doneFollowUpCovered, b.f.doneFindingBound = followCovered, findingBound
	return b
}
func (b *FactsBuilder) Contradiction() *FactsBuilder {
	b.f.doneContradiction = true
	return b
}
func (b *FactsBuilder) BriefClosed(closed bool) *FactsBuilder {
	b.f.briefClosed = closed
	return b
}
func (b *FactsBuilder) Build() Facts { return b.f }

// ReviewFacts describes the report version state.
type ReviewFacts struct {
	present, current, confirmed bool
	supervisor                  string
}

// NewReviewFacts builds the report-version fact set.
func NewReviewFacts(present, current, confirmed bool, supervisor string) ReviewFacts {
	return ReviewFacts{present: present, current: current, confirmed: confirmed, supervisor: supervisor}
}

// UnreportedInvestigation reports whether an investigation_findings payload is
// an empty legacy placeholder without an active opt-in or report (no version,
// confirmation, round, stale or required marker, report timestamp, reporting
// worker, or finding items). Closeout-rejection bookkeeping alone does not
// constitute a findings report.
func UnreportedInvestigation(version, confirmed uint64, round int, stale, required bool, reportedAt time.Time, workerMachine, workerSession string, itemCount int) bool {
	return version == 0 &&
		confirmed == 0 &&
		round == 0 &&
		!stale &&
		!required &&
		reportedAt.IsZero() &&
		workerMachine == "" &&
		workerSession == "" &&
		itemCount == 0
}

// ReviewRequired returns the single version gate gap when the findings report
// itself must be reviewed before closeout state is judged; zero Gap otherwise.
func ReviewRequired(in ReviewFacts) Gap {
	if !in.present || in.current && in.confirmed {
		return Gap{}
	}
	who := ""
	if in.supervisor != "" {
		who = " by " + in.supervisor
	}
	if !in.current {
		return NewGap(KindFindingsReviewRequired, "", "investigation findings report is stale or changed", "",
			fmt.Sprintf("Call task_review(verdict=%q, findings_review={version:<current>, dispositions:[...]}) to re-confirm the current report%s; or have the worker re-report fresh findings.", "findings", who))
	}
	return NewGap(KindFindingsReviewRequired, "", "investigation findings were reported but not reviewed", "",
		fmt.Sprintf("Call task_review(verdict=%q, findings_review={version:<report version>, dispositions:[...]}) and dispose of every finding%s.", "findings", who))
}

// ForFinding evaluates one finding against every disposition rule and returns
// ALL of its gaps rather than stopping at the first.
func ForFinding(f Facts) []Gap {
	var out []Gap
	label := f.id
	if f.summary != "" {
		label = fmt.Sprintf("%s (%s)", f.id, f.summary)
	}
	add := func(kind, fix string) {
		out = append(out, NewGap(kind, f.id, label, f.next, fix))
	}

	switch {
	case f.hasDone:
		if f.doneContradiction {
			add(KindDoneEvidenceWeak,
				fmt.Sprintf("Finding %q conflicts with a met: false check for %q; remove the contradiction before recording done_evidence.", f.id, f.next))
		}
		if !f.doneEvidenceNonEmpty {
			add(KindDoneEvidenceWeak,
				fmt.Sprintf("Re-send the disposition for %q with non-empty done_evidence (what was observed and where).", f.id))
		}
		if !(f.doneScoped && f.doneCriteriaMet) && !f.doneFollowUpCovered && !f.doneFindingBound {
			if !f.doneScoped {
				if f.briefClosed {
					add(KindDoneUnscoped,
						fmt.Sprintf("The parent task is already closed so its done_when is frozen (do not call task_scope). Retry task_review(verdict=%q, findings_review=...) with non-empty done_evidence for %q to bind the evidence directly on the finding (finding-scoped), or reassign the finding to a supervised follow-up.", "findings", f.next))
				} else {
					add(KindDoneUnscoped,
						fmt.Sprintf("The next action %q is not bound to the task's done_when. Retry task_review with the done_evidence disposition and the gate auto-adds the exact next action to done_when; if done_when already holds six criteria, the evidence is recorded on the finding itself (finding-scoped). Do not use free text alone.", f.next))
				}
			} else {
				add(KindDoneEvidenceWeak,
					fmt.Sprintf("Mark the exact done_when criterion %q met with the done_evidence and a supervisor check.", f.next))
			}
		}
	case f.hasFollowUp:
		for _, fu := range f.followUps {
			if !fu.known {
				add(KindFollowUpUnbound,
					fmt.Sprintf("follow_up_todo_id %q does not exist. Create the independent follow-up to-do first (todo_create with part_of=<this task>) and pass its id.", fu.id))
				continue
			}
			switch {
			case !fu.supervised:
				add(KindFollowUpUnsupervised,
					fmt.Sprintf("Follow-up %q must have a supervisor. Supervise it with task_plan/task_review before handing the finding to it.", fu.id))
			case fu.open && !fu.boundNext:
				add(KindFollowUpUnbound,
					fmt.Sprintf("Follow-up %q must carry the exact next action %q in its part_of/done_when/title/notes. Retry with the structured follow_up_todo_id disposition and the gate auto-sets part_of and appends the action to its notes.", fu.id, f.next))
			case !fu.open && !fu.completedMet:
				add(KindFollowUpUnsupervised,
					fmt.Sprintf("Follow-up %q is completed but does not prove the exact next action %q: give it a supervisor-met criterion or a bound completion.", fu.id, f.next))
			}
		}
	case f.hasDecision:
		if !f.decisionOK {
			add(KindDecisionMissing,
				fmt.Sprintf("Create a separate child to-do (needs_user_todo_id) with an open or answered owner decision whose question/headline is exactly %q.", f.next))
		}
	case f.hasDrop:
		if !f.dropOK {
			add(KindDropMissing,
				fmt.Sprintf("Obtain a current explicit owner-app drop decision for finding %q (Drop investigation finding %s?), then pass its owner_drop_decision_id.", f.id, f.id))
		}
	default:
		add(KindFindingOpen,
			fmt.Sprintf("Dispose of finding %q with exactly one of: follow_up_todo_id (an existing, open or completed-and-supervisor-verified, supervised follow-up todo that binds the exact next action), done_evidence (non-empty proof/observation for %q), owner_drop_decision_id (a current explicit owner drop decision), needs_user_todo_id (a separate child decision todo), or wait_target. wait_target must exactly equal the external target named in the same task_review parked evidence (evidence.target / the watch target): a real external actor, object or date the supervisor is waiting on, not an arbitrary marker and not an unrelated open todo id; at most one finding may use wait_target per review, and the matching park needs valid evidence (kind watch/external_event with wake and watch, or person_reply with the reply).", f.id, f.next))
	}
	return out
}

// AcceptanceGap is a task-level (non-finding) gap from the ordinary gates.
type AcceptanceGap struct {
	source, text, fix string
}

// NewAcceptanceGap builds one.
func NewAcceptanceGap(source, text, fix string) AcceptanceGap {
	return AcceptanceGap{source: source, text: text, fix: fix}
}

// Aggregate groups gaps with findings first and renders one complete,
// copy-ready refusal. It returns "" when there are no gaps.
func Aggregate(reviewGap Gap, findingGaps []Gap, acceptance []AcceptanceGap) string {
	return AggregateFor(reviewGap, findingGaps, acceptance, false)
}

// AggregateFor renders one complete refusal with state-accurate retry guidance:
// when briefClosed is true, the parent task is already closed so the footer
// points to task_review(verdict="findings") and never suggests task_scope or accepted.
func AggregateFor(reviewGap Gap, findingGaps []Gap, acceptance []AcceptanceGap, briefClosed bool) string {
	total := len(findingGaps) + len(acceptance)
	if reviewGap.kind != "" {
		total++
	}
	if total == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Closeout refused: %d unresolved item(s). Fix them in one pass; every item is listed together so you do not have to rediscover them one rejection at a time.\n", total)
	n := 0
	if reviewGap.kind != "" {
		n++
		fmt.Fprintf(&b, "%d. [%s] %s\n   Fix: %s\n", n, reviewGap.kind, reviewGap.subject, reviewGap.fix)
	}
	for _, g := range findingGaps {
		n++
		fmt.Fprintf(&b, "%d. [finding:%s] %s\n   Next: %s\n   Fix: %s\n", n, g.findingID, g.subject, g.next, g.fix)
	}
	for _, g := range acceptance {
		n++
		fmt.Fprintf(&b, "%d. [acceptance:%s] %s\n   Fix: %s\n", n, g.source, g.text, g.fix)
	}
	if briefClosed {
		b.WriteString("Then call task_review(verdict=\"findings\", findings_review=...) again with the matching disposition. The parent task is already closed, so do not call task_scope. Nothing was written by this refusal.")
	} else {
		b.WriteString("Then call task_review(verdict=\"accepted\") again with the matching disposition and checks. Nothing was written by this refusal.")
	}
	return b.String()
}
