package curate

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// isExpiredRetired reports whether e is retired strictly due to valid-time
// expiry or supersession (not deleted, not marked wrong, not merged away, not
// a settle-v2 migration retirement, and carrying a valid-time end bound via
// ValidTo or Vt.T). Manual user retirements (Delete, MarkWrong, hypothesis
// rejection, Merge, person split) never populate ValidTo or Vt.T.
func isExpiredRetired(e *entry.Entry) bool {
	if e == nil || e.Deleted || markedWrong(e) || e.MergedInto != "" {
		return false
	}
	if slices.Contains(e.Flags, flagSettleV2TransitionSeedRetired) {
		return false
	}
	if e.Status != entry.Retired && strings.TrimSpace(e.ValidTo) == "" {
		return false
	}
	return strings.TrimSpace(e.ValidTo) != "" || (e.Vt != nil && strings.TrimSpace(e.Vt.T) != "")
}

// claimScopeStatus returns the scope statement status for a fresh sighting e.
func claimScopeStatus(e *entry.Entry) string {
	if e == nil || !hasGlobalScope(e.Scopes) {
		return entry.ClaimStated
	}
	if e.ScopeDefaulted {
		return entry.ClaimDefaulted
	}
	if (e.Origin == "" || e.Origin == entry.Behavior) &&
		strings.HasPrefix(strings.TrimSpace(e.OriginVersion), "daily/") &&
		!originVersionDailyAtLeast(e.OriginVersion, 21) {
		return entry.ClaimPre21
	}
	return entry.ClaimStated
}

func claimTimeFromEntry(e *entry.Entry, durable bool) *entry.ClaimTime {
	if e == nil {
		return nil
	}
	var t entry.ClaimTime
	if e.Vt != nil {
		t.F = strings.TrimSpace(e.Vt.F)
		t.U = strings.TrimSpace(e.Vt.T)
	} else {
		t.F = strings.TrimSpace(e.ValidFrom)
		t.U = strings.TrimSpace(e.ValidTo)
	}
	if e.Leverage != nil {
		t.H = strings.TrimSpace(e.Leverage.Horizon)
	}
	t.Lt = durable
	if t == (entry.ClaimTime{}) {
		return nil
	}
	return &t
}

type claimEvidenceBucket struct {
	ref string
	day string
	evs []entry.Evidence
}

// groupEvidenceForClaims groups valid (ref, calendar day) evidence rows in
// deterministic sorted order. Rows missing ref or a valid calendar day are
// skipped because they cannot be keyed in the unit layer.
func groupEvidenceForClaims(ev []entry.Evidence) []claimEvidenceBucket {
	if len(ev) == 0 {
		return nil
	}
	byKey := map[string]*claimEvidenceBucket{}
	var order []string
	for _, row := range ev {
		ref := strings.TrimSpace(row.Ref)
		day := claimRereadDay(row.Day)
		if ref == "" || !claimRereadValidDay(day) {
			continue
		}
		key := ref + "\x00" + day
		b := byKey[key]
		if b == nil {
			b = &claimEvidenceBucket{ref: ref, day: day}
			byKey[key] = b
			order = append(order, key)
		}
		b.evs = append(b.evs, row)
	}
	if len(order) == 0 {
		return nil
	}
	sort.Strings(order)
	out := make([]claimEvidenceBucket, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out
}

// buildClaimObservations converts an incoming sighting entry into one or more
// ClaimObs records (one per distinct (unit, calendar day) bucket in e.Evidence).
// It inspects e's own per-sighting fields (including per-sighting durable flag
// in e.Flags for t.lt) BEFORE 60-line evidence trimming. If any key field is
// outside its domain (ErrClaimKeyDomain), rejected=true is returned and no
// observation is emitted.
func buildClaimObservations(e *entry.Entry) (obs []entry.ClaimObs, rejected bool) {
	if e == nil {
		return nil, false
	}
	return buildClaimObservationsForEvidence(e, e.Evidence)
}

// buildClaimObservationsForEvidence builds ClaimObs records strictly for the
// supplied evidence rows using e's current sighting fields. Callers updating a
// single unit (such as seed refresh or proposal confirmation) filter rows to
// that unit first so unrelated rows already on e are never re-observed under
// e's updated fields.
func buildClaimObservationsForEvidence(e *entry.Entry, ev []entry.Evidence) (obs []entry.ClaimObs, rejected bool) {
	if e == nil {
		return nil, false
	}
	buckets := groupEvidenceForClaims(ev)
	if len(buckets) == 0 {
		return nil, false
	}
	ss := claimScopeStatus(e)
	born := entry.ClaimBirthChannel(e)
	durable := entry.IsDurableEntry(e)

	base := entry.ClaimKey{
		Ss: ss,
		T:  claimTimeFromEntry(e, durable),
	}
	for _, sc := range e.Scopes {
		base.Sc = append(base.Sc, entry.ClaimScope{K: sc.Kind, N: sc.Name})
	}
	if e.Leverage != nil {
		base.R = e.Leverage.Reach
	}

	out := make([]entry.ClaimObs, 0, len(buckets))
	for _, b := range buckets {
		raw := base
		raw.D = slices.ContainsFunc(b.evs, evidenceIsDirectUser)
		if born != "" && entry.ClaimBornRowsOnly(born, b.evs) {
			raw.B = born
		} else {
			raw.B = ""
		}
		rows := make([]entry.ClaimCoord, 0, len(b.evs))
		chg := false
		for _, ev := range b.evs {
			if ev.Chg {
				chg = true
			}
			rows = append(rows, entry.ClaimCoord{
				S:   ev.Source,
				Sp:  ev.Space,
				Ws:  ev.Workspace,
				Cls: string(ev.SessionClass),
				Au:  string(ev.Authority),
				Ro:  ev.Role,
				Era: ev.Era,
			})
		}
		o, err := entry.NewClaimObs(raw, e.Situation, e.Exception, b.ref, b.day, chg, rows)
		if err != nil {
			if errors.Is(err, entry.ErrClaimKeyDomain) {
				return nil, true
			}
			continue
		}
		out = append(out, o)
	}
	return out, false
}

func filterEvidenceByUnit(ev []entry.Evidence, unit string) []entry.Evidence {
	unit = strings.TrimSpace(unit)
	if unit == "" || len(ev) == 0 {
		return nil
	}
	var out []entry.Evidence
	for _, row := range ev {
		if strings.TrimSpace(row.Ref) == unit {
			out = append(out, row)
		}
	}
	return out
}

// claimObserveOpts controls how per-group claims are derived and filtered when
// observing a sighting (e.g. draining a LiveDelta fast-path event).
type claimObserveOpts struct {
	explicitObs     []entry.ClaimObs
	hasExplicitObs  bool
	deltaOnly       bool
	authEpochs      map[string]uint64
	baseForgetEpoch uint64
}

// initNewEntryClaims populates e.Claims for a newly created entry carrying
// evidence rows. Entries without evidence (e.g. member-only classes or
// unconfirmed hypothesis seeds) keep Claims=nil.
func initNewEntryClaims(e *entry.Entry) []entry.ClaimObs {
	return initNewEntryClaimsWithOpts(e, claimObserveOpts{})
}

func initNewEntryClaimsWithOpts(e *entry.Entry, opts claimObserveOpts) []entry.ClaimObs {
	if e == nil || len(e.Evidence) == 0 {
		return nil
	}
	if e.Claims != nil {
		if e.Claims.V < 1 || e.Claims.V > entry.ClaimsVersion {
			return nil
		}
		e.Claims.SetSeen(e.Evidence)
		return nil
	}
	var obsList []entry.ClaimObs
	rejected := false
	suppressedByAuthRead := false
	if opts.hasExplicitObs {
		obsList = opts.explicitObs
		if len(obsList) == 0 {
			suppressedByAuthRead = true
		}
	} else {
		obsList, rejected = buildClaimObservations(e)
		if !rejected && len(obsList) > 0 && len(opts.authEpochs) > 0 {
			filtered := store.FilterClaimObsForAuthoritativeRead(obsList, opts.authEpochs, opts.baseForgetEpoch)
			if len(filtered) == 0 {
				suppressedByAuthRead = true
			}
			obsList = filtered
		}
	}
	if rejected {
		c := entry.NewClaims()
		c.Reject()
		e.Claims = c
		return nil
	}
	if len(obsList) == 0 {
		if suppressedByAuthRead {
			c := entry.NewClaims()
			c.SetSeen(e.Evidence)
			e.Claims = c
		}
		return nil
	}
	c := entry.NewClaims()
	for _, obs := range obsList {
		_, _ = c.Observe(obs)
	}
	c.SetSeen(e.Evidence)
	e.Claims = c
	return obsList
}

// prepareHostClaimsForMutation captures or freezes old's pre-mutation Claims
// BEFORE old.Evidence, old.Scopes, or old.Count are modified. When an
// authoritative re-read pass is active and old was just frozen from legacy
// fields, any (unit, day) already marked forgotten in this round is removed
// from the freshly frozen legacy group and the frozen store is registered in
// the pass index so later units in the same round also find it.
// skip=true means old holds an unknown future version and must never be rewritten.
func prepareHostClaimsForMutation(old *entry.Entry, reread *claimsRereadPass) (base *entry.Claims, froze bool, skip bool) {
	if old == nil {
		return nil, false, true
	}
	if old.Claims != nil {
		if old.Claims.V < 1 || old.Claims.V > entry.ClaimsVersion {
			return nil, false, true
		}
		return old.Claims, false, false
	}
	lc, err := entry.LegacyClaims(old, entry.ClaimBirthChannel(old))
	if err != nil {
		return nil, false, false
	}
	if reread != nil {
		reread.ForgetMarkedInClaims(old.ID, lc)
		reread.RegisterFrozen(old.ID, lc)
	}
	return lc, true, false
}

// finishSightingClaims applies incoming's sighting(s) onto base AFTER
// old.Evidence has been updated/trimmed, updates Seen, installs old.Claims,
// and returns the EventPatch payload (either incremental cl_obs or full cl_set).
func finishSightingClaims(old, incoming *entry.Entry, base *entry.Claims, froze bool) (clObs []entry.ClaimObs, clSet *entry.Claims) {
	clObs, clSet, _ = finishSightingClaimsWithOpts(old, incoming, base, froze, claimObserveOpts{}, nil)
	return clObs, clSet
}

// finishSightingClaimsWithOpts applies explicitObs (when supplied, e.g. from a
// LiveDelta fast-path event) or observations derived from deltaEv / incoming
// onto base. It never unions incoming.Claims whole-cloth so stale fast-path
// snapshots cannot resurrect overwritten or forgotten groups.
func finishSightingClaimsWithOpts(old, incoming *entry.Entry, base *entry.Claims, froze bool, opts claimObserveOpts, deltaEv []entry.Evidence) (clObs []entry.ClaimObs, clSet *entry.Claims, rawObs []entry.ClaimObs) {
	if old == nil || incoming == nil {
		return nil, nil, nil
	}
	if incoming.Claims != nil && incoming.Claims.Rejected() {
		if base == nil {
			base = entry.NewClaims()
		}
		base.Reject()
		old.Claims = base
		return nil, old.Claims.Clone(), nil
	}

	var obsList []entry.ClaimObs
	rejected := false
	suppressedByAuthRead := false
	switch {
	case opts.hasExplicitObs:
		obsList = opts.explicitObs
		if len(obsList) == 0 {
			suppressedByAuthRead = true
		}
	case deltaEv != nil:
		obsList, rejected = buildClaimObservationsForEvidence(incoming, deltaEv)
		if !rejected && len(obsList) > 0 && len(opts.authEpochs) > 0 {
			filtered := store.FilterClaimObsForAuthoritativeRead(obsList, opts.authEpochs, opts.baseForgetEpoch)
			if len(filtered) == 0 {
				suppressedByAuthRead = true
			}
			obsList = filtered
		}
	default:
		obsList, rejected = buildClaimObservations(incoming)
		if !rejected && len(obsList) > 0 && len(opts.authEpochs) > 0 {
			filtered := store.FilterClaimObsForAuthoritativeRead(obsList, opts.authEpochs, opts.baseForgetEpoch)
			if len(filtered) == 0 {
				suppressedByAuthRead = true
			}
			obsList = filtered
		}
	}
	if rejected {
		if base == nil {
			base = entry.NewClaims()
		}
		base.Reject()
		old.Claims = base
		return nil, old.Claims.Clone(), nil
	}
	if len(obsList) == 0 {
		if !froze && old.Claims != nil && old.Claims.V >= 1 && old.Claims.V <= entry.ClaimsVersion {
			old.Claims.SetSeen(old.Evidence)
			return nil, old.Claims.Clone(), nil
		}
		if suppressedByAuthRead && base != nil && base.V >= 1 && base.V <= entry.ClaimsVersion {
			base.SetSeen(old.Evidence)
			old.Claims = base
			return nil, old.Claims.Clone(), nil
		}
		return nil, nil, nil
	}
	if base == nil {
		return nil, nil, nil
	}
	patches := make([]entry.ClaimObs, 0, len(obsList))
	for _, obs := range obsList {
		p, err := base.Observe(obs)
		if err != nil {
			continue
		}
		patches = append(patches, p)
	}
	base.SetSeen(old.Evidence)
	old.Claims = base
	if froze {
		return nil, old.Claims.Clone(), obsList
	}
	return patches, nil, obsList
}

// mergeClaimsForEntryMerge unions from's Claims into into's pre-captured base
// during Curator.Merge. Member-only classes with neither Claims nor Evidence
// remain Claims=nil.
func mergeClaimsForEntryMerge(into, from *entry.Entry, intoBase *entry.Claims, intoFroze, intoSkip bool, reread *claimsRereadPass) *entry.Claims {
	if into == nil || from == nil || intoSkip {
		return nil
	}
	if from.Claims != nil && (from.Claims.V < 1 || from.Claims.V > entry.ClaimsVersion) {
		return nil
	}
	var fromClaims *entry.Claims
	if from.Claims != nil {
		fromClaims = from.Claims
	} else if len(from.Evidence) > 0 {
		if lc, err := entry.LegacyClaims(from, entry.ClaimBirthChannel(from)); err == nil {
			if reread != nil {
				reread.ForgetMarkedInClaims(into.ID, lc)
			}
			fromClaims = lc
		}
	}
	// If neither side has Claims or own Evidence (e.g. pure member-backed classes), keep Claims=nil.
	if into.Claims == nil && fromClaims == nil && len(into.Evidence) == 0 && len(from.Evidence) == 0 {
		return nil
	}
	if fromClaims == nil {
		if into.Claims != nil {
			into.Claims.SetSeen(into.Evidence)
			return into.Claims.Clone()
		}
		return nil
	}
	if intoBase == nil {
		if len(into.Evidence) == 0 {
			intoBase = entry.NewClaims()
		} else {
			// Legacy freeze of into failed (out-of-domain date); leave Claims nil for legacy fallback.
			return nil
		}
	}
	merged, err := entry.MergeClaims(intoBase, fromClaims)
	if err != nil {
		return nil
	}
	merged.SetSeen(into.Evidence)
	into.Claims = merged
	if reread != nil {
		reread.RegisterFrozen(into.ID, merged)
	}
	return into.Claims.Clone()
}

// recordExpiredRetiredSighting appends a sighting's evidence and claims group
// to an expired-retired entry without reviving it (Status, ValidTo, Scopes,
// Flags, and Leverage remain unchanged).
func (c *Curator) recordExpiredRetiredSighting(old, incoming *entry.Entry, now, run string) {
	c.recordExpiredRetiredSightingWithOpts(old, incoming, now, run, claimObserveOpts{})
}

func (c *Curator) recordExpiredRetiredSightingWithOpts(old, incoming *entry.Entry, now, run string, opts claimObserveOpts) {
	base, froze, skip := prepareHostClaimsForMutation(old, c.claimsReread)

	prevEvLen := len(old.Evidence)
	prevEv := slices.Clone(old.Evidence)
	prevCount := old.Count
	lines := map[string]bool{}
	for _, ev := range old.Evidence {
		lines[fmt.Sprintf("%s@%s#%d#%d", ev.Ref, ev.Day, ev.N, ev.Seq)] = true
	}
	var deltaEv []entry.Evidence
	if opts.deltaOnly && !opts.hasExplicitObs {
		deltaEv = []entry.Evidence{}
	}
	for _, ev := range incoming.Evidence {
		k := fmt.Sprintf("%s@%s#%d#%d", ev.Ref, ev.Day, ev.N, ev.Seq)
		if !lines[k] {
			lines[k] = true
			old.Evidence = append(old.Evidence, ev)
			if opts.deltaOnly && !opts.hasExplicitObs {
				deltaEv = append(deltaEv, ev)
			}
		}
	}
	old.Evidence = trimEvidence(old.Evidence)
	old.Count = max(old.Count, len(HistoryFreeOccurrences(old)))

	patch := &entry.EventPatch{}
	if len(old.Evidence) >= prevEvLen && slices.Equal(old.Evidence[:prevEvLen], prevEv) {
		if len(old.Evidence) > prevEvLen {
			patch.EvAdd = slices.Clone(old.Evidence[prevEvLen:])
		}
	} else if len(old.Evidence) == 0 {
		patch.EvClear = true
	} else {
		patch.EvSet = slices.Clone(old.Evidence)
	}
	if !skip {
		patch.ClObs, patch.ClSet, _ = finishSightingClaimsWithOpts(old, incoming, base, froze, opts, deltaEv)
	}
	if old.Count != prevCount {
		patch.Count = entry.IntPtr(old.Count)
	}
	if patch.IsEmpty() {
		return
	}
	old.Updated = now
	c.commitPatchAt(entry.EvObserve, old, "", "expired retired sighting", run, now, patch)
	c.recordObservedForClaimsReread(old.ID, incoming.Evidence)
}

// curatorClaimsBank adapts Curator's hot+cold entry store to claimsBank for
// authoritative day re-read passes.
type curatorClaimsBank struct {
	c     *Curator
	runID string
}

func (b *curatorClaimsBank) RangeClaims(fn func(id string, cl *entry.Claims) error) error {
	s := b.c.St.S
	for id, e := range s.Entries {
		if e != nil && e.Claims != nil {
			if err := fn(id, e.Claims); err != nil {
				return err
			}
		}
	}
	if b.c.St.HasColdTier() && !b.c.St.ColdLoaded() {
		return s.StreamColdEntries(false, func(e *entry.Entry) error {
			if e == nil || e.Claims == nil {
				return nil
			}
			if _, inHot := s.Entries[e.ID]; inHot {
				return nil
			}
			return fn(e.ID, e.Claims)
		})
	}
	return nil
}

func (b *curatorClaimsBank) LoadClaims(id string) (*entry.Claims, error) {
	s := b.c.St.S
	if s.Entries[id] == nil && b.c.St.HasColdTier() && !b.c.St.ColdLoaded() {
		if _, err := b.c.St.FaultInBatch(map[string]bool{id: true}); err != nil {
			return nil, err
		}
		if e := s.Entries[id]; e != nil {
			store.InternEntry(e)
		}
	}
	if s.Entries[id] == nil {
		return nil, nil
	}
	e := b.c.mutateEntry(id)
	if e == nil {
		return nil, nil
	}
	return e.Claims, nil
}

func (b *curatorClaimsBank) AfterForget(id, unit, day string, cl *entry.Claims) error {
	e := b.c.St.S.Entries[id]
	if e == nil {
		return nil
	}
	cl.SetSeen(e.Evidence)
	b.c.commitPatch(entry.EvObserve, e, "", "claims reread forget", b.runID, &entry.EventPatch{
		ClForget:    []entry.ClaimForget{{R: unit, Day: day}},
		KeepUpdated: true,
	})
	return nil
}

func (b *curatorClaimsBank) RestoreBackup(id string, slice *entry.Claims) error {
	if slice == nil {
		return nil
	}
	s := b.c.St.S
	if s.Entries[id] == nil && b.c.St.HasColdTier() && !b.c.St.ColdLoaded() {
		if _, err := b.c.St.FaultInBatch(map[string]bool{id: true}); err != nil {
			return err
		}
		if e := s.Entries[id]; e != nil {
			store.InternEntry(e)
		}
	}
	if s.Entries[id] == nil {
		return nil
	}
	e := b.c.mutateEntry(id)
	if e == nil || e.Deleted {
		return nil
	}
	if e.Claims == nil {
		e.Claims = slice.Clone()
	} else {
		if e.Claims.V < 1 || e.Claims.V > entry.ClaimsVersion {
			return nil
		}
		merged, err := entry.MergeClaims(e.Claims, slice)
		if err != nil {
			return err
		}
		e.Claims = merged
	}
	e.Claims.SetSeen(e.Evidence)
	b.c.commitPatch(entry.EvObserve, e, "", "claims reread restore partial refusal", b.runID, &entry.EventPatch{
		ClSet:       e.Claims.Clone(),
		KeepUpdated: true,
	})
	return nil
}

func (c *Curator) beginDailyClaimsReread(day, prompt, ruleset, runID string) {
	if c == nil || c.St == nil || c.St.S == nil {
		return
	}
	forced := slices.Contains(c.St.S.ForceReruns, day)
	roundKey := claimsDailyRoundKey(day, prompt, ruleset, forced)
	claimsRereadPruneOtherDayRounds(c.St.S, day, roundKey)
	pass, err := newClaimsRereadPass(c.St.S, roundKey, day, &curatorClaimsBank{c: c, runID: runID})
	if err != nil {
		c.logf("claims reread init (%s): %v", day, err)
		return
	}
	c.claimsReread = pass
}

func (c *Curator) beginRevalidateClaimsReread(ruleset, runID string) {
	if c == nil || c.St == nil || c.St.S == nil {
		return
	}
	roundKey := claimsRevalidateRoundKey(ruleset)
	claimsRereadClearPrefix(c.St.S, "revalidate:")
	claimsRereadBackupClearPrefix(c.St.S, "revalidate:")
	pass, err := newClaimsRereadPass(c.St.S, roundKey, "", &curatorClaimsBank{c: c, runID: runID})
	if err != nil {
		c.logf("claims reread init (revalidate): %v", err)
		return
	}
	c.claimsReread = pass
}

func (c *Curator) setActiveClaimsRereadUnit(unit, day string) {
	if c == nil || c.claimsReread == nil {
		return
	}
	c.claimsReread.SetActiveUnit(unit, day)
}

func (c *Curator) forgetClaimsForUnitDayOnce(unit, day string) {
	if c == nil || c.claimsReread == nil {
		return
	}
	didForget, _, err := c.claimsReread.ForgetUnitDayOnce(unit, day)
	if err != nil {
		c.logf("claims reread forget (%s, %s): %v", unit, day, err)
		return
	}
	if didForget {
		ep, prevPersisted, prevMem := c.recordAuthoritativeReadEpochLocked(unit, day, c.claimsReread.roundEpoch)
		c.claimsReread.roundEpoch = ep
		tok := claimRereadToken(unit, day)
		if c.claimsReread.prevAuthEpoch == nil {
			c.claimsReread.prevAuthEpoch = map[string]prevAuthEpochRec{}
		}
		if _, exists := c.claimsReread.prevAuthEpoch[tok]; !exists {
			c.claimsReread.prevAuthEpoch[tok] = prevAuthEpochRec{
				persisted: prevPersisted,
				mem:       prevMem,
			}
		}
	}
}

func (c *Curator) finishUnitClaimsReread(unit, day string, hadRefusal bool) {
	if c == nil || c.claimsReread == nil {
		return
	}
	tok := claimRereadToken(unit, day)
	if hadRefusal {
		if err := c.claimsReread.RestorePartialRefusal(unit, day); err != nil {
			c.logf("claims reread restore (%s, %s): %v", unit, day, err)
		}
		if prev, ok := c.claimsReread.prevAuthEpoch[tok]; ok {
			c.restoreAuthoritativeReadEpochLocked(unit, day, prev.persisted, prev.mem)
			delete(c.claimsReread.prevAuthEpoch, tok)
		}
		return
	}
	c.claimsReread.CommitUnit(unit, day)
	delete(c.claimsReread.prevAuthEpoch, tok)
}

// forgetDroppedUnitsClaimsReread forgets prior per-group claims for units
// dropped by triage during an authoritative daily pass with a live model.
// Only entries that already hold Claims are updated; unfrozen legacy entries
// are not frozen, and units admitted (or skipped due to cache hit / refusal /
// unavailable model) are untouched here.
func (c *Curator) forgetDroppedUnitsClaimsReread(day string, decisions []triage.Decision) {
	if c == nil || c.claimsReread == nil {
		return
	}
	for _, d := range decisions {
		if d.Action == triage.Drop && strings.TrimSpace(d.Chat) != "" {
			c.forgetClaimsForUnitDayOnce(d.Chat, day)
			c.claimsReread.CommitUnit(d.Chat, day)
		}
	}
}

func (c *Curator) recordObservedForClaimsReread(id string, ev []entry.Evidence) {
	if c == nil || c.claimsReread == nil || id == "" {
		return
	}
	for _, row := range ev {
		if ref := strings.TrimSpace(row.Ref); ref != "" {
			if day := claimRereadDay(row.Day); claimRereadValidDay(day) {
				c.claimsReread.RecordObserved(id, ref, day)
			}
		}
	}
}

func (c *Curator) finishClaimsReread() {
	if c == nil || c.claimsReread == nil {
		return
	}
	c.claimsReread.Finish()
	c.claimsReread = nil
}

func (c *Curator) releaseClaimsReread() {
	if c == nil || c.claimsReread == nil {
		return
	}
	c.claimsReread.Release()
	c.claimsReread = nil
}

// updateEntryClaimsAfterProposalEvidence initializes or updates e.Claims strictly
// for the newly added proposalUnit evidence row(s) after a confirmation proposal.
// When the host entry already carried prior evidence or Count before confirmation,
// base was frozen from its pre-mutation fields so existing sightings stay in
// their own groups rather than being re-observed under the confirmed fields. If
// freezing a host with prior history failed (out-of-domain legacy date, base==nil),
// e.Claims remains nil so legacy fallback stays intact.
func updateEntryClaimsAfterProposalEvidence(e *entry.Entry, proposalUnit string, base *entry.Claims, hadPrior, skip bool) {
	if skip || e == nil || len(e.Evidence) == 0 {
		return
	}
	if base == nil && hadPrior {
		return
	}
	unitEv := filterEvidenceByUnit(e.Evidence, proposalUnit)
	obsList, rejected := buildClaimObservationsForEvidence(e, unitEv)
	if rejected {
		if base == nil {
			base = entry.NewClaims()
		}
		base.Reject()
		e.Claims = base
		return
	}
	if len(obsList) == 0 {
		if base != nil && base.V >= 1 && base.V <= entry.ClaimsVersion {
			base.SetSeen(e.Evidence)
			e.Claims = base
		}
		return
	}
	if base == nil {
		base = entry.NewClaims()
	}
	for _, obs := range obsList {
		_, _ = base.Observe(obs)
	}
	base.SetSeen(e.Evidence)
	e.Claims = base
}

func forgetClaimsUnits(c *entry.Claims, from func(ref string) bool) bool {
	if c == nil || from == nil || c.V < 1 || c.V > entry.ClaimsVersion {
		return false
	}
	changed := false
	for _, u := range c.Units() {
		if from(u) {
			if ok, err := c.ForgetUnit(u); err == nil && ok {
				changed = true
			}
		}
	}
	return changed
}
