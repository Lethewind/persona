package curate

import (
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Resettling (the enkeep_resettle tool): settle every entry's status again, as of today, on the user's real active
// days. Every daily pass already settles all live entries (dormant ones too), so after the days a broken model left
// empty are digested again the statuses follow by themselves; this is the one-off check and repair an Agent can run
// and read: it says what would move, and moves it only when asked to.
//
// A real active day is one the daily pass really read with the model. A day the ledger proves was not (it has daily
// runs and none of them called the model) and no entry has evidence on is not counted: before 0.2.0-beta.21 such
// days were recorded as active and put entries to sleep early. A day without any run in the ledger is kept, since
// nothing proves it empty.

// ResettleReport is what a resettle found (dry run) or did.
type ResettleReport struct {
	AsOf         string
	Applied      bool
	ActiveDays   int      // active days before
	DroppedDays  []string // active days that were not real (removed when applied)
	Before       map[entry.Status]int
	After        map[entry.Status]int
	StableBefore map[entry.Facet]int // live stable entries per facet
	StableAfter  map[entry.Facet]int
	Moves        map[string]int // "dormant→candidate": how many entries
}

// Changed is how many entries changed status.
func (r ResettleReport) Changed() int {
	n := 0
	for _, v := range r.Moves {
		n += v
	}
	return n
}

// Resettle settles every entry again as of today on the real active days; apply=false changes nothing, not even the
// event log. It is idempotent: a second call finds nothing to move. It takes the store's lock.
func (c *Curator) Resettle(today string, apply bool) (ResettleReport, error) {
	return c.ResettleWithin(today, apply, 0)
}

// ResettleWithin is Resettle waiting at most wait for the store's lock (0: as long as it takes); ErrBusy when a run
// holds it longer.
func (c *Curator) ResettleWithin(today string, apply bool, wait time.Duration) (ResettleReport, error) {
	if wait <= 0 {
		c.St.Lock()
	} else if !c.St.LockWithin(wait) {
		return ResettleReport{}, ErrBusy
	}
	defer c.St.Unlock()
	if c.DailyInFlight() {
		return ResettleReport{}, ErrBusy // the daily pass's commit has not happened yet: a change now could be lost
	}
	releaseCold, cerr := c.holdCold()
	if cerr != nil {
		return ResettleReport{}, cerr
	}
	defer releaseCold()
	releaseLedgers, lerr := c.holdLedgers(store.LedgerDomainGraph, store.LedgerDomainSeenSessions, store.LedgerDomainTelemetry)
	if lerr != nil {
		return ResettleReport{}, lerr
	}
	defer releaseLedgers()
	if err := c.St.HydrateAllEntriesLocked(); err != nil {
		return ResettleReport{}, err
	}
	r := ResettleReport{AsOf: today, Applied: apply, ActiveDays: len(c.St.S.ActiveDays)}
	r.Before, r.StableBefore = statusCounts(c.St.S)
	before := map[string]entry.Status{}
	for id, e := range c.St.S.Entries {
		before[id] = e.Status
	}
	r.DroppedDays = emptyActiveDays(c.St.S)
	r.Moves = map[string]int{}

	if !apply {
		// Pure read-only dry-run simulation without State.Clone() or JSON serialization.
		simActive := slices.DeleteFunc(slices.Clone(c.St.S.ActiveDays), func(d string) bool {
			return slices.Contains(r.DroppedDays, d)
		})
		simState := *c.St.S
		simState.ActiveDays = simActive
		effectiveToday := maxDay(today, latestActiveDayOf(&simState))
		simStatus := make(map[string]entry.Status, len(c.St.S.Entries))
		for id, e := range c.St.S.Entries {
			simStatus[id] = e.Status
		}
		ids := sortedKeys(c.St.S.Entries)
		for _, g := range []entry.Grain{entry.Action, entry.Class, entry.Abstract} {
			for _, id := range ids {
				e := c.St.S.Entries[id]
				if e.Grain != g || !e.Live() || e.Status == entry.Retired {
					continue
				}
				t := tally(c.St.S, e)
				probe := e
				if g != entry.Action {
					simE := *e
					applyTallyPreview(&simE, t)
					probe = &simE
				}
				d, _ := Settle(&simState, probe, t, effectiveToday)
				if g == entry.Abstract && d.Status == entry.Stable && !abstractStableSim(c.St.S, e, simStatus) {
					d = Decision{entry.Candidate, "fewer than two stable member classes"}
				}
				if d.Status == entry.Stable && slices.Contains(e.Flags, flagImpactNone+basis(e)) && !userTouched(e) {
					d = Decision{entry.Candidate, "no impact found by the weekly review"}
				}
				simStatus[id] = d.Status
			}
		}
		r.After, r.StableAfter = statusCountsSim(c.St.S, simStatus)
		for id := range c.St.S.Entries {
			if from, to := before[id], simStatus[id]; from != to {
				r.Moves[fmt.Sprintf("%s→%s", from, to)]++
			}
		}
		return r, nil
	}

	s := c.St.S
	s.ActiveDays = slices.DeleteFunc(s.ActiveDays, func(d string) bool { return slices.Contains(r.DroppedDays, d) })
	run := &store.Run{ID: "resettle-" + today, Counts: map[string]int{}}
	c.St.BeginEventBatch()
	c.settleAll(today, run)
	_ = c.St.EndEventBatch()

	r.After, r.StableAfter = statusCounts(s)
	for id, e := range s.Entries {
		if from := before[id]; from != e.Status {
			r.Moves[fmt.Sprintf("%s→%s", from, e.Status)]++
		}
	}
	if r.Changed() > 0 || len(r.DroppedDays) > 0 {
		if err := c.St.Save(); err != nil {
			return r, err
		}
		c.Publish()
	}
	return r, nil
}

// statusCounts counts all entries by status (as the state reading does) and the live stable ones by facet.
func statusCounts(s *store.State) (map[entry.Status]int, map[entry.Facet]int) {
	st, fa := map[entry.Status]int{}, map[entry.Facet]int{}
	for _, e := range s.Entries {
		st[e.Status]++
		if e.Status == entry.Stable && e.Live() {
			fa[e.Facet]++
		}
	}
	return st, fa
}

// emptyActiveDays are the active days the ledger proves were not read with the model and no entry rests on.
func emptyActiveDays(s *store.State) []string {
	runs, called := map[string]bool{}, map[string]bool{}
	for _, r := range s.Runs {
		if r.Kind != "daily" || r.DryRun {
			continue
		}
		runs[r.Period] = true
		if r.Counts["model_calls"]+r.Counts["digested"]+r.Counts["digest_unchanged"]+r.Counts["digest_replayed"] > 0 {
			called[r.Period] = true
		}
	}
	seen := map[string]bool{}
	for _, e := range s.Entries {
		for _, d := range s.EntryActiveDays(e) {
			seen[d] = true
		}
		for _, ev := range s.EntryEvidence(e) {
			seen[ev.Day] = true
		}
	}
	var out []string
	for _, d := range s.ActiveDays {
		if runs[d] && !called[d] && !seen[d] {
			out = append(out, d)
		}
	}
	return out
}

func applyTallyPreview(e *entry.Entry, t Tally) {
	e.Count = len(t.For)
	e.Chances = len(t.For) + len(t.Against)
	var days []string
	for _, o := range t.For {
		if !slices.Contains(days, o.day) {
			days = append(days, o.day)
		}
	}
	slices.Sort(days)
	if len(days) > 0 {
		e.First, e.Last = days[0], days[len(days)-1]
	}
}

func abstractStableSim(s *store.State, e *entry.Entry, simStatus map[string]entry.Status) bool {
	n := 0
	for _, id := range e.Members {
		if m := s.Entries[id]; m != nil && m.Live() && simStatus[id] == entry.Stable {
			n++
		}
	}
	return n >= 2 || e.Origin != entry.Behavior && (e.Origin != entry.Seed || simStatus[e.ID] == entry.Stable)
}

func statusCountsSim(s *store.State, simStatus map[string]entry.Status) (map[entry.Status]int, map[entry.Facet]int) {
	st, fa := map[entry.Status]int{}, map[entry.Facet]int{}
	for id, e := range s.Entries {
		cur := simStatus[id]
		st[cur]++
		if cur == entry.Stable && e.Live() {
			fa[e.Facet]++
		}
	}
	return st, fa
}
