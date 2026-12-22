package ovmigrate

import (
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// CompileInput is one standing compilation, assembled the way the live memory source assembles its trace extras.
type CompileInput struct {
	St       *store.State
	Overview *overview.State
	Ledger   *ledger.State
	Portrait *portrait.Portrait
	Policy   ledger.Policy
	AsOfDay  string // ledger export day ("" = the ledger's latest day, as the live source does)
	Room     int
	Rulebook []memsrc.RulebookRule
	// SingleSource keeps every overview pattern recall-only (v0.7); false is the 0.6 standing set.
	SingleSource bool
	// UnifiedLine enables unified exit-line formatting when compiling shadow exits.
	UnifiedLine bool
}

// Extras builds the memsrc extras of in.
func Extras(in CompileInput) []memsrc.Extra {
	var extras []memsrc.Extra
	if in.Overview != nil {
		extras = overview.ExitsWithOptions(in.St, in.Overview, overview.ExitOptions{
			UnifiedLine: in.UnifiedLine,
			RecallOnly:  in.SingleSource,
		})
	}
	var carrier memsrc.Extra
	if in.Ledger != nil {
		carrier.LedgerItems = in.Ledger.ExportAllWithPolicy(in.St, in.AsOfDay, in.Policy)
	}
	if in.Portrait != nil {
		pv := in.Portrait.ExportView()
		if pv.BioOverview != "" || len(pv.Claims) > 0 {
			carrier.Portrait = &pv
		}
	}
	if len(carrier.LedgerItems) > 0 || carrier.Portrait != nil {
		extras = append(extras, carrier)
	}
	if len(in.Rulebook) > 0 {
		extras = append(extras, memsrc.RulebookDedupExtras(in.Rulebook)...)
	}
	var tombstones []entry.LineageTombstone
	if in.Ledger != nil {
		tombstones = append(tombstones, in.Ledger.RejectedLineages...)
	}
	if in.Portrait != nil {
		tombstones = append(tombstones, in.Portrait.RejectedLineages...)
	}
	if len(tombstones) > 0 {
		extras = append(extras, memsrc.LineageTombstoneExtras(tombstones)...)
	}
	return extras
}

// Compile compiles the standing set of in.
func Compile(in CompileInput) ([]memsrc.Candidate, []entry.ExitTraceItem) {
	if in.St == nil {
		return nil, nil
	}
	return memsrc.CompileResident(in.St, Extras(in), in.Room)
}

// Diff line operations.
const (
	OpKept    = "kept"
	OpRemoved = "removed"
	OpAdded   = "added"
	OpMoved   = "moved" // an overview line now carried by the ledger rule or portrait claim it was handed to
)

// DiffLine is one standing line of either compilation, by opaque ID only (never its wording).
type DiffLine struct {
	Op      string `json:"op"`
	ID      string `json:"id"`
	Anon    string `json:"anon"`
	Bucket  string `json:"bucket"`
	Source  string `json:"source"` // overview | ledger | portrait | entry
	Hard    bool   `json:"hard,omitempty"`
	Bytes   int    `json:"bytes"`
	MovedTo string `json:"moved_to,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// StandingDiff is the line-by-line anonymous comparison of the 0.6 and the single-source standing sets.
type StandingDiff struct {
	Day         string     `json:"day,omitempty"`
	Room        int        `json:"room"`
	OldLines    int        `json:"old_lines"`
	NewLines    int        `json:"new_lines"`
	OldBytes    int        `json:"old_bytes"`
	NewBytes    int        `json:"new_bytes"`
	OvDirectOld int        `json:"ov_direct_old"`
	OvDirectNew int        `json:"ov_direct_new"` // must be 0 in the single-source set
	Kept        int        `json:"kept"`
	Moved       int        `json:"moved"`
	Removed     int        `json:"removed"`
	Added       int        `json:"added"`
	Lines       []DiffLine `json:"lines"`
}

// SourceOf names where a standing line comes from by its ID.
func SourceOf(id string) string {
	switch {
	case strings.HasPrefix(id, "ov:"):
		return "overview"
	case strings.HasPrefix(id, "lr-"), strings.HasPrefix(id, "lg-"), strings.HasPrefix(id, "lp-"), strings.HasPrefix(id, "ledger:"):
		return "ledger"
	case strings.HasPrefix(id, "pt-"), strings.HasPrefix(id, "portrait:"):
		return "portrait"
	default:
		return "entry"
	}
}

func lineOf(c memsrc.Candidate, op string) DiffLine {
	return DiffLine{Op: op, ID: c.ID, Anon: AnonID(c.ID), Bucket: c.Bucket, Source: SourceOf(c.ID), Hard: c.Hard,
		Bytes: len(c.Text)}
}

// Diff compares the 0.6 standing set (oldC) with the single-source one (newC, newTraces). mig, when given, maps
// overview lines to the products they were handed to, so a line carried over is "moved", not "removed".
func Diff(oldC, newC []memsrc.Candidate, newTraces []entry.ExitTraceItem, mig *Result) StandingDiff {
	var d StandingDiff
	inNew := map[string]memsrc.Candidate{}
	for _, c := range newC {
		inNew[c.ID] = c
		d.NewLines++
		d.NewBytes += len(c.Text)
		if strings.HasPrefix(c.ID, "ov:") {
			d.OvDirectNew++
		}
	}
	inOld := map[string]bool{}
	trace := map[string]entry.ExitTraceItem{}
	for _, t := range newTraces {
		if _, ok := trace[t.ID]; !ok {
			trace[t.ID] = t
		}
	}
	var outcomes map[string]Outcome
	if mig != nil {
		outcomes = mig.OutcomeByExitID()
	}
	carried := map[string]bool{}
	for _, c := range oldC {
		inOld[c.ID] = true
		d.OldLines++
		d.OldBytes += len(c.Text)
		if strings.HasPrefix(c.ID, "ov:") {
			d.OvDirectOld++
		}
		if _, ok := inNew[c.ID]; ok {
			d.Lines = append(d.Lines, lineOf(c, OpKept))
			d.Kept++
			continue
		}
		ln := lineOf(c, OpRemoved)
		if o, ok := outcomes[c.ID]; ok {
			if _, stands := inNew[o.TargetID]; stands && o.TargetID != "" {
				ln.Op = OpMoved
				ln.MovedTo = o.TargetID
				carried[o.TargetID] = true
				d.Lines = append(d.Lines, ln)
				d.Moved++
				continue
			}
			ln.Reason = outcomeReason(o, trace)
		} else if t, ok := trace[c.ID]; ok {
			ln.Reason = traceReason(t)
		}
		d.Lines = append(d.Lines, ln)
		d.Removed++
	}
	for _, c := range newC {
		if inOld[c.ID] || carried[c.ID] {
			continue
		}
		d.Lines = append(d.Lines, lineOf(c, OpAdded))
		d.Added++
	}
	sort.SliceStable(d.Lines, func(i, j int) bool {
		if d.Lines[i].Op != d.Lines[j].Op {
			return opOrder(d.Lines[i].Op) < opOrder(d.Lines[j].Op)
		}
		return d.Lines[i].Anon < d.Lines[j].Anon
	})
	return d
}

func opOrder(op string) int {
	return slices.Index([]string{OpRemoved, OpMoved, OpAdded, OpKept}, op)
}

func traceReason(t entry.ExitTraceItem) string {
	r := t.Disposition
	if t.ExcludeReason != "" {
		r += ":" + t.ExcludeReason
	}
	if t.CoveredBy != "" {
		r += ":covered_by:" + SourceOf(t.CoveredBy)
	}
	return r
}

func outcomeReason(o Outcome, trace map[string]entry.ExitTraceItem) string {
	parts := []string{o.Target}
	if o.Status != "" {
		parts = append(parts, o.Status)
	}
	if o.SchemeAReason != "" {
		parts = append(parts, o.SchemeAReason)
	}
	if o.GrantOrRelax {
		parts = append(parts, "grant_or_relax")
	}
	if t, ok := trace[o.TargetID]; ok && o.TargetID != "" {
		parts = append(parts, traceReason(t))
	}
	return strings.Join(parts, ":")
}

// Checks are the single-source invariants of one dry run (all must be 0 except the legacy counts).
type Checks struct {
	OvDirectNew          int `json:"ov_direct_standing_new"`       // overview lines standing directly in the new set
	I1BypassNew          int `json:"i1_bypass_new"`                // new standing lines from the overview's products bypassing the qualification gate
	I1BypassLegacy       int `json:"i1_bypass_legacy"`             // 0.6 overview lines standing without passing the same gate
	SchemeASwallowedNew  int `json:"scheme_a_swallowed_new"`       // qualified ledger rules covered away by a synth product
	SchemeASwallowedOld  int `json:"scheme_a_swallowed_legacy"`    // qualified ledger rules covered away by an overview line
	AbstractBoundRules   int `json:"abstract_bound_rules"`         // live rules resting on an abstract entry after migration
	DayWeekViolations    int `json:"day_week_violations"`          // same-source accounting violations
	GrantOrRelaxStanding int `json:"grant_or_relax_auto_standing"` // auto-promoted grant_or_relax products standing
	BackdatedVersions    int `json:"backdated_versions"`           // versions valid before their pattern was created
	SingleDayPromotions  int `json:"single_day_promotions"`        // synth rules standing on one evidence day
}

// Evaluate computes the invariants over a migration and the two compilations.
func Evaluate(st *store.State, before *ledger.State, mig *Result, pol ledger.Policy, asOf string,
	oldC []memsrc.Candidate, oldTraces []entry.ExitTraceItem, newC []memsrc.Candidate, newTraces []entry.ExitTraceItem) Checks {
	var ch Checks
	synthRules := mig.SynthRuleIDs()
	synthClaims := mig.SynthClaimIDs()
	gatePass := map[string]bool{}
	for _, o := range mig.Outcomes {
		if o.TargetID != "" {
			gatePass[o.TargetID] = o.SchemeA && !o.GrantOrRelax
		}
	}
	for _, c := range newC {
		if strings.HasPrefix(c.ID, "ov:") {
			ch.OvDirectNew++
		}
		if synthRules[c.ID] {
			r := mig.Ledger.Rules[c.ID]
			if r == nil || !mig.Ledger.StandingQualified(r, st, asOf, pol) {
				ch.I1BypassNew++
			}
			if r != nil && ledger.EffectivePermissionPolarity(r) == ledger.PermissionGrantOrRelax {
				ch.GrantOrRelaxStanding++
			}
			if r != nil && len(ledger.CollectRuleProvenanceV07(r, st).Days) <= 1 {
				ch.SingleDayPromotions++
			}
		}
		if synthClaims[c.ID] && !gatePass[c.ID] {
			ch.I1BypassNew++
		}
	}
	// Legacy: overview lines standing in the 0.6 set whose own same-source evidence fails the gate.
	outcomes := mig.OutcomeByExitID()
	for _, c := range oldC {
		if !strings.HasPrefix(c.ID, "ov:") {
			continue
		}
		if o, ok := outcomes[c.ID]; ok && o.Target != TargetCovered && !o.SchemeA {
			ch.I1BypassLegacy++
		}
	}
	// Automatic standing promotion rules (qualified before the migration) covered away from the standing set.
	qualified := map[string]bool{}
	if before != nil {
		for id, r := range before.Rules {
			if r != nil && before.StandingQualified(r, st, asOf, pol) {
				qualified[id] = true
			}
		}
	}
	standsNew := map[string]bool{}
	for _, c := range newC {
		standsNew[c.ID] = true
	}
	standsOld := map[string]bool{}
	for _, c := range oldC {
		standsOld[c.ID] = true
	}
	for _, t := range newTraces {
		if qualified[t.ID] && !standsNew[t.ID] && (synthRules[t.CoveredBy] || synthClaims[t.CoveredBy] || strings.HasPrefix(t.CoveredBy, "ov:")) {
			ch.SchemeASwallowedNew++
		}
	}
	for _, t := range oldTraces {
		if qualified[t.ID] && !standsOld[t.ID] && strings.HasPrefix(t.CoveredBy, "ov:") {
			ch.SchemeASwallowedOld++
		}
	}
	ch.AbstractBoundRules = mig.Stats.AbstractBoundAfter
	ch.DayWeekViolations = mig.Stats.AuditViolations
	ch.BackdatedVersions = mig.Stats.BackdatedVersions
	return ch
}

// Zero reports whether every v0.7 invariant holds (the legacy counts are informational).
func (c Checks) Zero() bool {
	return c.OvDirectNew == 0 && c.I1BypassNew == 0 && c.SchemeASwallowedNew == 0 && c.AbstractBoundRules == 0 &&
		c.DayWeekViolations == 0 && c.GrantOrRelaxStanding == 0 && c.BackdatedVersions == 0 && c.SingleDayPromotions == 0
}
