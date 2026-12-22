package curate

// Settle v2 wiring bridge:
// the switchable orchestration layer between the persisted entry model and the
// zero-I/O pure settler in internal/settle, using the entry envelope and
// contract-v2 fields.
//
//   - Config.SettleV2Mode resolves off|shadow|on with ENKEEP_SETTLE_V2 env
//     precedence; unknown values normalize to off (config.go holds the field).
//   - ResolveEntrySlot is the single deterministic entry -> slot-key inference
//     shared by the daily bridge, the fast correction detector and the
//     mark-wrong tombstone writer, so the same entry always yields the same
//     slot key and value fingerprint.
//   - RunSettleV2 runs once per daily pass after consolidation: off is a total
//     no-op; shadow only computes the old-vs-new StructuredReport and writes a
//     content-free latest summary; on persists the settler's closures and current
//     statuses through c.mutateEntry (COW + cold dirty tracking) and retires
//     bootstrap transition seeds once the regular pipeline owns a core slot.
//
// The package never calls a model and never reads the clock except for event
// timestamps; settlement AsOf is the run's day so replay is deterministic.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Settle v2 switch values and the environment override (same convention as
// StandingProfile / ENKEEP_STANDING_PROFILE).
const (
	SettleV2Off    = "off"
	SettleV2Shadow = "shadow"
	SettleV2On     = "on"
	SettleV2Env    = "ENKEEP_SETTLE_V2"

	// SettleShadowSummaryFile is the latest content-free old-vs-new summary in the
	// state directory. It never contains quotes or evidence text.
	SettleShadowSummaryFile = "settle-v2-shadow.json"

	// flagSettleV2TransitionSeedRetired marks a transition seed retired by the v2 pass.
	flagSettleV2TransitionSeedRetired = "settle_v2:w0_seed_retired"
)

// NormalizeSettleV2 canonicalizes a switch value; empty or unknown values fall
// back to off (the locked default and the safe rollback position).
func NormalizeSettleV2(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case SettleV2Shadow:
		return SettleV2Shadow
	case SettleV2On:
		return SettleV2On
	default:
		return SettleV2Off
	}
}

// SettleV2Mode resolves the effective mode: the ENKEEP_SETTLE_V2 environment
// override (offline/shadow evaluation) wins over the saved Persona setting.
func (c Config) SettleV2Mode() string {
	if env := strings.TrimSpace(os.Getenv(SettleV2Env)); env != "" {
		return NormalizeSettleV2(env)
	}
	return NormalizeSettleV2(c.SettleV2)
}

// SettleV2Active reports whether the bridge runs at all (shadow or on). In off
// the daily hook returns before touching anything and the fast path skips the
// fact-cue expansion, so non-correction traffic pays zero extra cost.
func (c Config) SettleV2Active() bool {
	m := c.SettleV2Mode()
	return m == SettleV2Shadow || m == SettleV2On
}

// SettleV2ManagesEntry reports whether the on-mode legacy frequency promotion
// must skip an entry because the v2 settler owns its state. rule/trait keep the
// old promotion channel; non-slot and untyped ordinary entries stay legacy.
func SettleV2ManagesEntry(e *entry.Entry, mode string) bool {
	if mode != SettleV2On || e == nil {
		return false
	}
	if e.Kind == entry.KindRule || e.Kind == entry.KindTrait {
		return false
	}
	res, ok := ResolveEntrySlot(e)
	if !ok {
		return false
	}
	return res.Core || e.Kind == entry.KindState || e.Kind == entry.KindEvent || e.Kind == entry.KindPlan
}

// SlotResolution is the deterministic slot projection of one entry (shared with
// internal/settle so live curation and history-lane settlement use one resolver).
type SlotResolution = settle.SlotResolution

// ResolveEntrySlot derives the slot resolution for one entry using the shared
// settle.ResolveEntrySlot resolver. The boolean is false when the entry carries
// no deterministic slot identity (callers keep it on the legacy promotion channel).
func ResolveEntrySlot(e *entry.Entry) (SlotResolution, bool) {
	return settle.ResolveEntrySlot(e)
}

// primaryEvidenceCoord returns the first evidence line carrying a coordinate
// (the locked "主证据坐标 Ref/Day/N" for correction events). Evidence order is
// append-stable, so mark and unmark derive the identical double-key coordinate.
func primaryEvidenceCoord(e *entry.Entry) (settle.CorrectionRef, *entry.Evidence) {
	return primaryEvidenceCoordFrom(e.Evidence)
}

func primaryEvidenceCoordFrom(evs []entry.Evidence) (settle.CorrectionRef, *entry.Evidence) {
	for i := range evs {
		ev := &evs[i]
		if strings.TrimSpace(ev.Ref) != "" && strings.TrimSpace(ev.Day) != "" {
			return settle.CorrectionRef{Source: ev.Source, Ref: ev.Ref, Day: ev.Day, N: ev.N}, ev
		}
	}
	return settle.CorrectionRef{}, nil
}

// clipCorrectionQuote truncates a quote to the locked 120-rune short-quote
// limit (settle.ValidateCorrection rejects longer quotes).
func clipCorrectionQuote(q string) string {
	q = strings.TrimSpace(q)
	if utf8.RuneCountInString(q) <= settle.MaxCorrectionQuoteRunes {
		return q
	}
	runes := []rune(q)
	return string(runes[:settle.MaxCorrectionQuoteRunes])
}

// NewCorrectionEventID returns a unique append-event id with a kind prefix and
// UTC timestamp plus 8 random hex bytes.
func NewCorrectionEventID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s-%s", prefix, time.Now().UTC().Format("20060102T150405Z"), hex.EncodeToString(b[:]))
}

// CorrectionEventForVerdict builds the corrections.jsonl event for a page/tool
// verdict transition on one slot-identifiable entry:
//   - ActWrong  -> CorrectionTombstone with ValueFP=Fingerprint(slot,value)
//     and the primary evidence coordinate (the double-key tombstone), By=tool;
//   - ActRight  -> CorrectionUntombstone carrying the same two keys so the
//     earlier tombstone is revoked in append order.
//
// Entries without a slot yield ok=false. Entries whose evidence lacks a
// Ref/Day coordinate (e.g. imported transition seeds) get a stable deterministic
// fallback coordinate derived from the entry identity, so marking a seed
// core-slot entry wrong still persists the tombstone; the value fingerprint
// remains the strong key and is identical across the paired tombstone and
// untombstone events.
func CorrectionEventForVerdict(e *entry.Entry, mark, at string, by settle.CorrectionBy) (settle.CorrectionEvent, bool) {
	return CorrectionEventForVerdictInState(nil, e, mark, at, by)
}

// CorrectionEventForVerdictInState is the lazy-evidence-aware equivalent of CorrectionEventForVerdict.
func CorrectionEventForVerdictInState(st *store.State, e *entry.Entry, mark, at string, by settle.CorrectionBy) (settle.CorrectionEvent, bool) {
	res, ok := ResolveEntrySlot(e)
	if !ok {
		return settle.CorrectionEvent{}, false
	}
	coord, row := primaryEvidenceCoordFrom(st.EntryEvidence(e))
	if strings.TrimSpace(coord.Ref) == "" || strings.TrimSpace(coord.Day) == "" {
		coord = fallbackVerdictCoord(e, at)
		row = nil
	}
	if strings.TrimSpace(coord.Ref) == "" || strings.TrimSpace(coord.Day) == "" {
		return settle.CorrectionEvent{}, false
	}
	ev := settle.CorrectionEvent{
		ID:      NewCorrectionEventID("ct"),
		At:      at,
		Slot:    res.Slot,
		ValueFP: settle.Fingerprint(res.Slot, res.Value),
		Ref:     coord,
		By:      by,
	}
	switch mark {
	case ActWrong:
		ev.Type = settle.CorrectionTombstone
		if row != nil {
			ev.Quote = clipCorrectionQuote(row.Quote)
		}
	case ActRight:
		ev.Type = settle.CorrectionUntombstone
	default:
		return settle.CorrectionEvent{}, false
	}
	if reason := settle.ValidateCorrection(ev); reason != "" {
		return settle.CorrectionEvent{}, false
	}
	return ev, true
}

// firstCoordDate returns the first YYYY-MM-DD prefix among the given date
// strings (empty when none carries a day-precision prefix).
func firstCoordDate(vals ...string) string {
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if len(v) >= 10 && v[4] == '-' && v[7] == '-' {
			return v[:10]
		}
	}
	return ""
}

// fallbackVerdictCoord synthesizes the stable double-key coordinate for
// entries that have no chat evidence coordinate (imported seeds and legacy
// rows). Seed entries use the "seed/<id>" namespace (matching seed evidence
// Ref convention "seed/<source>/<id>"); other entries use "entry/<id>".
// The day prefers the entry's First/Last dates and falls back to the event
// timestamp day.
func fallbackVerdictCoord(e *entry.Entry, at string) settle.CorrectionRef {
	refPrefix := "entry/"
	source := ""
	if e != nil && e.Origin == entry.Seed {
		refPrefix = "seed/"
		source = "seed"
	}
	id := ""
	if e != nil {
		id = strings.TrimSpace(e.ID)
	}
	day := ""
	if e != nil {
		day = firstCoordDate(e.First, e.Last)
	}
	if day == "" && len(strings.TrimSpace(at)) >= 10 {
		day = strings.TrimSpace(at)[:10]
	}
	return settle.CorrectionRef{Source: source, Ref: refPrefix + id, Day: day}
}

// EntryToSettleRecord is the pure entry -> settle.Record projection. The
// Evidence slice and the ValidTime block are copied so the settler's read-only
// adjudication never aliases persisted state. The legacy frozen ValidTo field
// (which every exit and Entry.Live honor) is back-filled into the envelope
// Vt.T when the new block lacks an end bound, so an interval closed by the
// legacy/v2 path is time-excluded on every later settlement (without this,
// a closed entry re-entered as an open record and oscillated).
func EntryToSettleRecord(e *entry.Entry, res SlotResolution) settle.Record {
	return entryToSettleRecordWithEvidence(e, e.Evidence, res)
}

// EntryToSettleRecordInState is the lazy-evidence-aware equivalent of EntryToSettleRecord.
func EntryToSettleRecordInState(st *store.State, e *entry.Entry, res SlotResolution) settle.Record {
	return entryToSettleRecordWithEvidence(e, st.EntryEvidence(e), res)
}

func entryToSettleRecordWithEvidence(e *entry.Entry, evs []entry.Evidence, res SlotResolution) settle.Record {
	rec := settle.Record{
		ID:    e.ID,
		Slot:  res.Slot,
		Value: res.Value,
		Kind:  e.Kind,
		Qual:  e.Qual,
		Evs:   slices.Clone(evs),
	}
	if e.Vt != nil {
		vt := *e.Vt
		rec.Vt = &vt
	}
	if end := strings.TrimSpace(e.ValidTo); end != "" {
		bound, prec := normalizeVTBound(end)
		if bound == "" {
			bound, prec = end, entry.VTPrecDay
		}
		if rec.Vt == nil {
			rec.Vt = &entry.ValidTime{T: bound, P: prec}
		} else if strings.TrimSpace(rec.Vt.T) == "" {
			rec.Vt.T = bound
			if strings.TrimSpace(rec.Vt.P) == "" {
				rec.Vt.P = prec
			}
		}
	}
	return rec
}

// EntryToSettleRecordWithClaimsSource projects e onto a settle.Record using a
// pre-built ClaimsSource (carrying an O(1) ApplicabilityCorrectionIndex and
// hot+cold entry lookup). When every claim group is excluded everywhere
// (FoldForWire.NoSend), the on-mode record carries an exclusive end at today
// so an excluded-everywhere entry never occupies a current core slot.
func EntryToSettleRecordWithClaimsSource(
	e *entry.Entry,
	res SlotResolution,
	today, claimsReadMode string,
	src *exitline.ClaimsSource,
) (rec settle.Record, vtMismatch bool) {
	evs := e.Evidence
	if src != nil && src.EntryEvidence != nil {
		evs = src.EntryEvidence(e)
	}
	mode := NormalizeClaimsRead(claimsReadMode)
	if mode == ClaimsReadOff || src == nil || !src.Active() {
		return entryToSettleRecordWithEvidence(e, evs, res), false
	}
	legacy := entryToSettleRecordWithEvidence(e, evs, res)
	reading, ownCorr := ReadStateEntryClaimsWithSource(src, e)
	claimsVt, _, _ := settle.ClaimsEffectiveValidTime(reading, ownCorr, today)
	noSend := settle.FoldForWire(reading, ownCorr, today, true).NoSend
	if noSend && strings.TrimSpace(today) != "" {
		claimsVt = &entry.ValidTime{T: strings.TrimSpace(today), P: entry.VTPrecDay}
	}
	vtMismatch = !validTimeBoundsEqual(e.Vt, claimsVt)
	if mode == ClaimsReadShadow {
		return legacy, vtMismatch
	}
	rec = legacy
	rec.Vt = nil
	if claimsVt != nil {
		vt := *claimsVt
		rec.Vt = &vt
	}
	// Preserve an already-started entry-level Vt.F when claims omitted F
	// because NormalizeClaimKey strips F <= firstDay. Evaluate against the
	// entry's own earliest evidence day (never today) and skip member
	// containers so a reopened future Vt.F never resurrects on later days,
	// historical AsOf queries retain Vt.F, and containers never leak their
	// own entry-level Vt.F. When rec.Vt already carries a claims-derived
	// upper bound (Vt.T), never overwrite rec.Vt.P with a coarser e.Vt.P.
	if !noSend && !settle.EntryIsMemberContainer(e) && e.Vt != nil {
		if f := strings.TrimSpace(e.Vt.F); f != "" && (rec.Vt == nil || strings.TrimSpace(rec.Vt.F) == "") {
			if obsDay := entryFirstEvidenceDayFrom(evs); obsDay != "" &&
				settle.Valid(&entry.ValidTime{F: f, P: e.Vt.P}, settle.TimePoint(obsDay)) {
				if rec.Vt == nil {
					rec.Vt = &entry.ValidTime{
						F: f,
						P: e.Vt.P,
						B: e.Vt.B,
					}
				} else {
					rec.Vt.F = f
					if strings.TrimSpace(rec.Vt.T) == "" && strings.TrimSpace(rec.Vt.P) == "" {
						rec.Vt.P = e.Vt.P
					}
					if strings.TrimSpace(rec.Vt.B) == "" {
						rec.Vt.B = e.Vt.B
					}
				}
			}
		}
	}
	if end := strings.TrimSpace(e.ValidTo); end != "" {
		bound, prec := normalizeVTBound(end)
		if bound == "" {
			bound, prec = end, entry.VTPrecDay
		}
		if rec.Vt == nil {
			rec.Vt = &entry.ValidTime{T: bound, P: prec}
		} else if strings.TrimSpace(rec.Vt.T) == "" || bound < strings.TrimSpace(rec.Vt.T) {
			rec.Vt.T = bound
			if strings.TrimSpace(rec.Vt.P) == "" {
				rec.Vt.P = prec
			}
		}
	}
	return rec, vtMismatch
}

// entryFirstEvidenceDay returns the earliest valid calendar date among e's
// evidence rows, matching the firstDay basis of entry.LegacyClaims.
func entryFirstEvidenceDay(e *entry.Entry) string {
	if e == nil {
		return ""
	}
	return entryFirstEvidenceDayFrom(e.Evidence)
}

func entryFirstEvidenceDayFrom(evs []entry.Evidence) string {
	first := ""
	for _, ev := range evs {
		d := strings.TrimSpace(ev.Day)
		if len(d) > 10 && (d[10] == 'T' || d[10] == ' ') {
			d = d[:10]
		}
		bound, _ := normalizeVTBound(d)
		if bound == "" {
			continue
		}
		if first == "" || bound < first {
			first = bound
		}
	}
	return first
}

func validTimeBoundsEqual(a, b *entry.ValidTime) bool {
	var af, at, bf, bt string
	if a != nil {
		af = strings.TrimSpace(a.F)
		at = strings.TrimSpace(a.T)
	}
	if b != nil {
		bf = strings.TrimSpace(b.F)
		bt = strings.TrimSpace(b.T)
	}
	return af == bf && at == bt
}

// SettleV2CurrentSnapshot is the legacy-pipeline incumbent used as the Old
// side of the shadow diff. It is a deterministic proxy: the old pipeline has no
// slot projection, so the incumbent is the highest-ranked live entry resolving
// to the slot (user-owned/confirmed first, then status rank, then recency).
type SettleV2CurrentSnapshot struct {
	EntryID string `json:"entry_id"`
	Value   string `json:"value"`
	Status  string `json:"status"`
	Kind    string `json:"kind,omitempty"`
	Pinned  bool   `json:"pinned,omitempty"`
}

// SettleV2SlotReport is one slot's structured old-vs-new comparison.
type SettleV2SlotReport struct {
	Slot       string                   `json:"slot"`
	Core       bool                     `json:"core"`
	Records    int                      `json:"records"`
	OldCurrent *SettleV2CurrentSnapshot `json:"old_current,omitempty"`
	NewCurrent []settle.CurrentValue    `json:"new_current"`
	Flipped    bool                     `json:"flipped"`
	Filled     bool                     `json:"filled"`
	Disputed   []settle.DisputedValue   `json:"disputed"`
	Closed     []settle.ClosedInterval  `json:"closed"`
	Dropped    []settle.DroppedRecord   `json:"dropped"`
}

// SettleV2Totals aggregates the per-slot report.
type SettleV2Totals struct {
	Slots                  int `json:"slots"`
	CoreSlots              int `json:"core_slots"`
	Records                int `json:"records"`
	Flips                  int `json:"flips"`
	Filled                 int `json:"filled"`
	Disputed               int `json:"disputed"`
	Closed                 int `json:"closed"`
	Dropped                int `json:"dropped"`
	AppliedClosed          int `json:"applied_closed,omitempty"`
	TransitionSeedsRetired int `json:"w0_retired,omitempty"`
	SkippedUserOwned       int `json:"skipped_user_owned,omitempty"`
	CorrectionIssues       int `json:"correction_issues,omitempty"`
	ClaimsVtMismatch       int `json:"claims_vt_mismatch,omitempty"`
}

// SettleV2Report is the structured ShadowReport for one daily pass.
type SettleV2Report struct {
	Mode                string               `json:"mode"`
	AsOf                string               `json:"as_of"`
	RanAt               string               `json:"ran_at"`
	Slots               []SettleV2SlotReport `json:"slots"`
	Totals              SettleV2Totals       `json:"totals"`
	ClaimsVtMismatchIDs []string             `json:"claims_vt_mismatch_ids,omitempty"`
}

type settleSlotGroup struct {
	slot    string
	res     SlotResolution
	entries []*entry.Entry
	recs    []settle.Record
}

// legacySlotIncumbent picks the old-pipeline incumbent for a slot group.
func legacySlotIncumbent(es []*entry.Entry) *entry.Entry {
	var best *entry.Entry
	bestRank := -1
	for _, e := range es {
		if e == nil || !e.Live() {
			continue
		}
		rank := 0
		switch e.Status {
		case entry.Stable:
			rank = 4
		case entry.Shifting:
			rank = 3
		case entry.Candidate:
			rank = 2
		case entry.Dormant:
			rank = 1
		}
		if e.Pinned {
			rank += 10
		}
		if userConfirmed(e) {
			rank += 5
		}
		if e.Origin == entry.Seed && strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustUserConfirmed) {
			rank += 5
		}
		if best == nil || rank > bestRank ||
			(rank == bestRank && (e.Last > best.Last || (e.Last == best.Last && e.ID < best.ID))) {
			best, bestRank = e, rank
		}
	}
	return best
}

// isTransitionSeed identifies a user-confirmed imported seed on a core slot:
// the bootstrap stopgap entries that the v2 pipeline retires once regular
// extracted evidence deterministically owns the slot.
func isTransitionSeed(e *entry.Entry) bool {
	return e != nil && e.Origin == entry.Seed && e.Seed != nil &&
		strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustUserConfirmed) &&
		e.Kind != entry.KindRule && e.Kind != entry.KindTrait
}

// regularSupportsCurrent reports whether at least one non-seed record in the
// slot group asserts one of the adjudicated current values. This is the
// "regular pipeline recovered the slot" gate for transition seed retirement: a
// seed whose only support is itself stays in place (recovery failed -> retain),
// and a stale closed challenger does not count.
func regularSupportsCurrent(st *store.State, g *settleSlotGroup, d settle.Decision) bool {
	current := map[string]bool{}
	for _, cv := range d.Current {
		if strings.TrimSpace(cv.Era) == entry.EraHistory {
			continue
		}
		current[settle.NormalizeValue(cv.Value, nil)] = true
	}
	if len(current) == 0 {
		return false
	}
	for _, e := range g.entries {
		if e == nil || e.Origin == entry.Seed || st.EntryAllHistoryEvidence(e) {
			continue
		}
		res, ok := ResolveEntrySlot(e)
		if !ok {
			continue
		}
		if current[settle.NormalizeValue(res.Value, nil)] {
			return true
		}
	}
	return false
}

// RunSettleV2 runs the settle_v2 bridge over the current hot state. It is invoked
// from RunDaily after consolidation while the store lock and run mutex are held.
// mode off returns (nil, nil) with zero side effects. shadow is strictly
// read-only on entries; on applies decisions through the COW entry API. The
// returned report is the structured ShadowReport; telemetry is merged into run.
// settleV2EntryEligible reports whether a persisted entry may participate in
// the v2 settlement population. Historical counter-examples (deleted, last
// verdict wrong, retired/merged/interval-ended) and transition seeds already retired by
// the v2 pass are excluded so they cannot be resurrected as current values on
// a later run. The correction-log tombstone path still drops
// live replayed records that match an active double-key tombstone inside
// settle.Settle.
func settleV2EntryEligible(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if e.Deleted {
		return false
	}
	if slices.Contains(e.Flags, flagSettleV2TransitionSeedRetired) {
		return false
	}
	if n := len(e.Verdicts); n > 0 && e.Verdicts[n-1].Mark == ActWrong {
		return false
	}
	// Live() covers Deleted/Retired/MergedInto/ValidTo!="" and a last wrong
	// verdict; the explicit checks above give precise intent and cover the
	// retired-seed flag before status flips.
	return e.Live()
}

func (c *Curator) RunSettleV2(day string, run *store.Run) (*SettleV2Report, error) {
	mode := c.Config().SettleV2Mode()
	if mode == SettleV2Off {
		return nil, nil
	}
	if c == nil || c.St == nil || c.St.S == nil {
		return nil, nil
	}
	// The correction log and shadow summary are durable state-dir artifacts;
	// a store without a directory (ephemeral staging) has nothing to wire.
	if strings.TrimSpace(c.St.Dir) == "" {
		return nil, nil
	}
	if strings.TrimSpace(day) == "" {
		day = c.now().Format("2006-01-02")
	}
	ranAt := c.now().UTC().Format(time.RFC3339)
	rep := &SettleV2Report{Mode: mode, AsOf: day, RanAt: ranAt, Slots: []SettleV2SlotReport{}}

	corrections, corrIssues, err := store.LoadCorrections(c.St.Dir)
	if err != nil {
		c.logf("settle_v2: load corrections.jsonl: %v", err)
		corrections, corrIssues = nil, 0
	}
	rep.Totals.CorrectionIssues = corrIssues

	claimsMode := c.Config().ClaimsReadMode()
	var claimsSrc *exitline.ClaimsSource
	if claimsMode != ClaimsReadOff {
		loaded, issues, ok, lerr := store.LoadApplicabilityCorrectionsStrict(c.St.Dir)
		if !ok {
			cnt, stopped, reason := store.FormatApplicabilityLogIssues(issues, lerr)
			c.logf("settle_v2: applicability-corrections.jsonl unreadable (issues=%d stopped=%t reason=%s); falling back to claims_read=off", cnt, stopped, reason)
			claimsMode = ClaimsReadOff
		} else {
			corrIdx := settle.NewApplicabilityCorrectionIndex(loaded)
			claimsSrc = BuildClaimsSource(c.St.S, ClaimsReadOn, loaded, corrIdx, true, nil, nil)
			lookupCache := store.NewEntryLookupCache(c.St.S)
			defer lookupCache.Close()
			if claimsSrc != nil {
				claimsSrc.Lookup = lookupCache.Func()
				claimsSrc.LookupUncached = false
			}
		}
	}

	// Deterministic slot groups over the hot entry map (sorted IDs). Only
	// currently-live entries are settlement candidates: Deleted entries,
	// entries carrying a wrong verdict (legacy counter-examples that may
	// have no corrections.jsonl event), Retired/merged/interval-ended rows and
	// already-retired transition seeds must never be re-adjudicated back into a current
	// value (resurrection guard). This mirrors the legacy settleSubset
	// population guard.
	groups := map[string]*settleSlotGroup{}
	var slotOrder []string
	for _, id := range sortedKeys(c.St.S.Entries) {
		e := c.St.S.Entries[id]
		if !settleV2EntryEligible(e) {
			continue
		}
		// rule/trait keep the legacy promotion channel entirely.
		if e.Kind == entry.KindRule || e.Kind == entry.KindTrait {
			continue
		}
		res, ok := ResolveEntrySlot(e)
		if !ok {
			continue
		}
		// Population rule: core-slot entries, or explicitly typed
		// state/event/plan entries; non-core untyped ordinary entries stay legacy.
		if !res.Core && e.Kind != entry.KindState && e.Kind != entry.KindEvent && e.Kind != entry.KindPlan {
			continue
		}
		g, ok := groups[res.Slot]
		if !ok {
			g = &settleSlotGroup{slot: res.Slot, res: res}
			groups[res.Slot] = g
			slotOrder = append(slotOrder, res.Slot)
		}
		g.entries = append(g.entries, e)
		rec, vtMismatch := EntryToSettleRecordWithClaimsSource(e, res, day, claimsMode, claimsSrc)
		if vtMismatch {
			rep.Totals.ClaimsVtMismatch++
			rep.ClaimsVtMismatchIDs = append(rep.ClaimsVtMismatchIDs, e.ID)
		}
		g.recs = append(g.recs, rec)
	}
	sort.Strings(slotOrder)

	addCount := func(key string, n int) {
		if run != nil && run.Counts != nil && n > 0 {
			run.Counts[key] += n
		}
	}
	addCount("claims_read_settle_v2_vt_mismatch", rep.Totals.ClaimsVtMismatch)

	for _, slot := range slotOrder {
		g := groups[slot]
		rep.Totals.Slots++
		if g.res.Core {
			rep.Totals.CoreSlots++
		}
		rep.Totals.Records += len(g.recs)

		sr := SettleV2SlotReport{
			Slot:       slot,
			Core:       g.res.Core,
			Records:    len(g.recs),
			NewCurrent: []settle.CurrentValue{},
			Disputed:   []settle.DisputedValue{},
			Closed:     []settle.ClosedInterval{},
			Dropped:    []settle.DroppedRecord{},
		}
		if old := legacySlotIncumbent(g.entries); old != nil {
			ores, _ := ResolveEntrySlot(old)
			sr.OldCurrent = &SettleV2CurrentSnapshot{
				EntryID: old.ID, Value: ores.Value, Status: string(old.Status),
				Kind: string(old.Kind), Pinned: old.Pinned,
			}
		}

		d := settle.Settle(settle.Input{
			Slot:        slot,
			Spec:        g.res.Spec,
			Records:     g.recs,
			Corrections: corrections,
			AsOf:        day,
		})
		sr.NewCurrent = d.Current
		sr.Disputed = d.Disputed
		sr.Closed = d.Closed
		sr.Dropped = d.Dropped

		// Old-vs-new flip/fill marker. Single-cardinality slots have exactly one
		// current; multi slots compare the sorted value sets.
		if len(d.Current) > 0 {
			if g.res.Spec.IsSingle() {
				newValue := d.Current[0].Value
				switch {
				case sr.OldCurrent == nil:
					sr.Filled = true
					rep.Totals.Filled++
				case settle.NormalizeValue(sr.OldCurrent.Value, nil) != settle.NormalizeValue(newValue, nil):
					sr.Flipped = true
					rep.Totals.Flips++
				}
			} else if sr.OldCurrent != nil {
				oldSet := map[string]bool{settle.NormalizeValue(sr.OldCurrent.Value, nil): true}
				for _, cv := range d.Current {
					if !oldSet[settle.NormalizeValue(cv.Value, nil)] {
						sr.Flipped = true
						rep.Totals.Flips++
						break
					}
				}
			} else {
				sr.Filled = true
				rep.Totals.Filled++
			}
		}

		rep.Totals.Disputed += len(d.Disputed)
		rep.Totals.Closed += len(d.Closed)
		rep.Totals.Dropped += len(d.Dropped)
		for _, dr := range d.Dropped {
			addCount("settle_v2_dropped_"+string(dr.Reason), 1)
		}

		if mode == SettleV2On {
			c.applySettleDecision(g, d, day, run, rep)
		}
		rep.Slots = append(rep.Slots, sr)
	}

	if run != nil && run.Counts != nil {
		run.Counts["settle_v2_mode_"+mode] = 1
		run.Counts["settle_v2_slots"] = rep.Totals.Slots
		run.Counts["settle_v2_core_slots"] = rep.Totals.CoreSlots
		run.Counts["settle_v2_records"] = rep.Totals.Records
		run.Counts["settle_v2_flips"] = rep.Totals.Flips
		run.Counts["settle_v2_filled"] = rep.Totals.Filled
		run.Counts["settle_v2_disputed"] = rep.Totals.Disputed
		run.Counts["settle_v2_closed"] = rep.Totals.Closed
		run.Counts["settle_v2_dropped"] = rep.Totals.Dropped
		if rep.Totals.AppliedClosed > 0 {
			run.Counts["settle_v2_applied_closed"] = rep.Totals.AppliedClosed
		}
		if rep.Totals.TransitionSeedsRetired > 0 {
			run.Counts["settle_v2_w0_seed_retired"] = rep.Totals.TransitionSeedsRetired
		}
		if rep.Totals.SkippedUserOwned > 0 {
			run.Counts["settle_v2_closure_skipped_user_owned"] = rep.Totals.SkippedUserOwned
		}
		if corrIssues > 0 {
			run.Counts["settle_v2_correction_issues"] = corrIssues
		}
	}

	if err := WriteSettleShadowSummary(c.St.Dir, rep); err != nil {
		c.logf("settle_v2: write %s: %v", SettleShadowSummaryFile, err)
	}
	return rep, nil
}

// applySettleDecision persists one slot's adjudication in on mode. Every write
// goes through c.mutateEntry (COW snapshot isolation + cold dirty tracking) and
// is recorded as a v2 event for replay consistency.
func (c *Curator) applySettleDecision(g *settleSlotGroup, d settle.Decision, day string, run *store.Run, rep *SettleV2Report) {
	runID := "settle-v2-" + day

	// 1. Closures implied by the fold and by active tombstones (intervals end;
	//    records are never deleted). All-history entries are skipped here so
	//    history-to-history competition does not mutate persisted history rows
	//    during live settle_v2 execution.
	closedIDs := map[string]bool{}
	for _, ci := range d.Closed {
		closedIDs[ci.ID] = true
		if e := c.St.S.Entries[ci.ID]; e != nil && c.St.S.EntryAllHistoryEvidence(e) {
			continue
		}
		switch c.applySettleClosure(ci, runID, "") {
		case settleClosureApplied:
			rep.Totals.AppliedClosed++
		case settleClosureSkippedUserOwned:
			rep.Totals.SkippedUserOwned++
		}
	}

	// 2. Current winners map to status. Promote every input record asserting
	//    the same winning value (a value group can merge several entries, e.g.
	//    the transition seed and the regular line that now corroborates it). A C3-only
	//    unconfirmed candidate stays Candidate (it must not reach the self card).
	//    History-era winners are skipped outright so an empty-slot history fill
	//    never mutates live/mixed entries or promotes history records; for live
	//    winners, all-history entries still stay Candidate so settle_v2 never
	//    bypasses thresholds.go history-era isolation.
	//    Records closed in step 1 or already carrying the retired-seed flag are
	//    never promoted back (oscillation guard).
	for _, cv := range d.Current {
		if strings.TrimSpace(cv.Era) == entry.EraHistory {
			continue
		}
		target := entry.Stable
		if !cv.Confirmed {
			target = entry.Candidate
		}
		for _, rec := range g.recs {
			if settle.NormalizeValue(rec.Value, nil) != settle.NormalizeValue(cv.Value, nil) {
				continue
			}
			if closedIDs[rec.ID] {
				continue
			}
			e := c.St.S.Entries[rec.ID]
			if e == nil || slices.Contains(e.Flags, flagSettleV2TransitionSeedRetired) {
				continue
			}
			recTarget := target
			if c.St.S.EntryAllHistoryEvidence(e) {
				recTarget = entry.Candidate
			}
			if e.Status == recTarget {
				continue
			}
			c.setStatusWithPatch(e, recTarget, "settle_v2 adjudicated current", runID, nil)
			addRunCount(run, "settle_v2_status_"+string(recTarget))
		}
	}

	// 3. Transition seed retirement: once the slot has a deterministic
	//    current that regular (non-seed) evidence also asserts, the
	//    user-confirmed transition seed's bootstrap job is done; close its interval at
	//    the as-of day and keep the record. If regular evidence never
	//    corroborates the adjudicated value, the seed stays (recovery failed).
	if len(d.Current) > 0 && regularSupportsCurrent(c.St.S, g, d) {
		for _, e := range g.entries {
			if !isTransitionSeed(e) {
				continue
			}
			ci := settle.ClosedInterval{ID: e.ID, ValidTo: day}
			switch c.applySettleClosure(ci, runID, flagSettleV2TransitionSeedRetired) {
			case settleClosureApplied:
				rep.Totals.TransitionSeedsRetired++
			case settleClosureSkippedUserOwned:
				rep.Totals.SkippedUserOwned++
			}
		}
	}
}

func addRunCount(run *store.Run, key string) {
	if run != nil && run.Counts != nil {
		run.Counts[key]++
	}
}

// settleClosureStatus is the outcome of one v2 closure attempt.
type settleClosureStatus int

const (
	settleClosureMissing settleClosureStatus = iota
	settleClosureNoop
	settleClosureApplied
	settleClosureSkippedUserOwned
)

// applySettleClosure ends one entry's interval. It syncs BOTH the legacy
// ValidTo field (which Entry.Live() and every exit honor) and the envelope
// Vt.T block (the settler's time slice reads only Vt), sets Status=retired and
// records a v2 EvInvalid patch, so a closed entry is time-excluded and cannot
// oscillate or be pulled back to Stable on the next run.
// User-pinned or user-edited entries are never auto-closed by the curator
// (same guard as Curator.Invalidate); the skip is reported for telemetry.
func (c *Curator) applySettleClosure(ci settle.ClosedInterval, runID, addFlag string) settleClosureStatus {
	e := c.St.S.Entries[ci.ID]
	if e == nil {
		return settleClosureMissing
	}
	if e.Pinned || e.User != nil {
		return settleClosureSkippedUserOwned
	}
	validTo := strings.TrimSpace(ci.ValidTo)
	if validTo == "" {
		validTo = c.now().Format("2006-01-02")
	}
	bound, prec := normalizeVTBound(validTo)
	if bound == "" {
		bound, prec = validTo, entry.VTPrecDay
	}
	if e.ValidTo == bound && e.Status == entry.Retired && e.Vt != nil && strings.TrimSpace(e.Vt.T) == bound {
		return settleClosureNoop
	}
	e = c.mutateEntry(ci.ID)
	if e == nil {
		return settleClosureMissing
	}
	now := c.stamp()
	patch := &entry.EventPatch{
		ValidTo:  entry.StrPtr(bound),
		Status:   entry.StatusPtr(entry.Retired),
		StatusAt: entry.StrPtr(now),
	}
	if addFlag != "" && !slices.Contains(e.Flags, addFlag) {
		e.Flags = append(e.Flags, addFlag)
		patch.FlagsAdd = []string{addFlag}
	}
	// Sync the envelope valid-time end so EntryToSettleRecord and settle.Valid
	// exclude this interval on every later settlement.
	if e.Vt == nil {
		e.Vt = &entry.ValidTime{T: bound, P: prec}
	} else {
		vt := *e.Vt
		vt.T = bound
		if strings.TrimSpace(vt.P) == "" {
			vt.P = prec
		}
		e.Vt = &vt
	}
	e.ValidTo = bound
	e.Status = entry.Retired
	e.StatusAt = now
	e.Updated = now
	c.commitPatchAt(entry.EvInvalid, e, "", "settle_v2 closure", runID, now, patch)
	return settleClosureApplied
}

// --- content-free on-disk shadow summary -------------------------------------

type shadowSummaryValue struct {
	Value     string `json:"value"` // truncated display only
	ValueFP   string `json:"value_fp"`
	Channel   string `json:"channel,omitempty"`
	RecordID  string `json:"record_id,omitempty"`
	Confirmed bool   `json:"confirmed"`
}

type shadowSummaryDispute struct {
	Value     string   `json:"value"`
	ValueFP   string   `json:"value_fp"`
	Reason    string   `json:"reason"`
	Channel   string   `json:"channel"`
	RecordIDs []string `json:"record_ids"`
}

type shadowSummarySlot struct {
	Slot            string                 `json:"slot"`
	Core            bool                   `json:"core"`
	Records         int                    `json:"records"`
	Flipped         bool                   `json:"flipped"`
	Filled          bool                   `json:"filled"`
	OldValue        string                 `json:"old_value,omitempty"`
	OldValueFP      string                 `json:"old_value_fp,omitempty"`
	NewValues       []shadowSummaryValue   `json:"new_values"`
	Disputed        []shadowSummaryDispute `json:"disputed"`
	ClosedIDs       []string               `json:"closed_ids"`
	DroppedByReason map[string]int         `json:"dropped_by_reason"`
}

type shadowSummaryFile struct {
	Schema string              `json:"schema"`
	Mode   string              `json:"mode"`
	AsOf   string              `json:"as_of"`
	RanAt  string              `json:"ran_at"`
	Totals SettleV2Totals      `json:"totals"`
	Slots  []shadowSummarySlot `json:"slots"`
}

// shadowValueLimit runes for the truncated display value in the on-disk summary.
const shadowValueLimit = 48

func shadowDisplayValue(v string) string {
	v = strings.TrimSpace(v)
	if utf8.RuneCountInString(v) <= shadowValueLimit {
		return v
	}
	return string([]rune(v)[:shadowValueLimit]) + "…"
}

// WriteSettleShadowSummary writes the latest content-free comparison to
// <dir>/settle-v2-shadow.json (0600, atomic rename). It deliberately omits
// quotes, evidence text and source coordinates: the structured in-memory report
// and corrections.jsonl carry those for the manual gate-1 review, while this
// file is the privacy-safe artifact for per-slot human triage.
func WriteSettleShadowSummary(dir string, rep *SettleV2Report) error {
	if rep == nil || dir == "" {
		return nil
	}
	out := shadowSummaryFile{
		Schema: "enkeep-settle-v2-shadow/1", Mode: rep.Mode, AsOf: rep.AsOf, RanAt: rep.RanAt,
		Totals: rep.Totals, Slots: []shadowSummarySlot{},
	}
	for _, sr := range rep.Slots {
		ss := shadowSummarySlot{
			Slot: sr.Slot, Core: sr.Core, Records: sr.Records, Flipped: sr.Flipped, Filled: sr.Filled,
			NewValues:       []shadowSummaryValue{},
			Disputed:        []shadowSummaryDispute{},
			ClosedIDs:       []string{},
			DroppedByReason: map[string]int{},
		}
		if sr.OldCurrent != nil {
			ss.OldValue = shadowDisplayValue(sr.OldCurrent.Value)
			ss.OldValueFP = settle.Fingerprint(sr.Slot, sr.OldCurrent.Value)
		}
		for _, cv := range sr.NewCurrent {
			ss.NewValues = append(ss.NewValues, shadowSummaryValue{
				Value: shadowDisplayValue(cv.Value), ValueFP: settle.Fingerprint(sr.Slot, cv.Value),
				Channel: string(cv.Channel), RecordID: cv.RecordID, Confirmed: cv.Confirmed,
			})
		}
		for _, dp := range sr.Disputed {
			ss.Disputed = append(ss.Disputed, shadowSummaryDispute{
				Value: shadowDisplayValue(dp.Value), ValueFP: settle.Fingerprint(sr.Slot, dp.Value),
				Reason: dp.Reason, Channel: string(dp.Channel), RecordIDs: slices.Clone(dp.RecordIDs),
			})
		}
		for _, cl := range sr.Closed {
			ss.ClosedIDs = append(ss.ClosedIDs, cl.ID)
		}
		for _, dr := range sr.Dropped {
			ss.DroppedByReason[string(dr.Reason)]++
		}
		out.Slots = append(out.Slots, ss)
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal shadow summary: %w", err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return err
	}
	final := filepath.Join(abs, SettleShadowSummaryFile)
	tmp := final + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("write shadow summary tmp: %w", err)
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename shadow summary: %w", err)
	}
	return nil
}

// --- fast-path fact correction detection -----------------------------------

// FastFactCorrectionEvents compares the pre-fast effective state (base) with
// the entries the isolated fast digest produced (staged) and emits one
// CorrectionCorrect event per fuse-protected SINGLE core slot whose value a
// qualifying new self evidence row conflicts with. The event tombstones the
// old value fingerprint and carries the new value as a replay claim; the
// nightly settle replays the log and applies the fuse.
//
// Eligibility guards:
//   - only core single-cardinality slots are considered (multi slots coexist
//     and must not have an old member tombstoned by a new value);
//   - only this run's new output is inspected: a brand-new staged entry id, or
//     the trailing evidence rows appended to an id already in base; stock
//     entries with no new evidence are ignored;
//   - the backing row must be the user's own, in a trusted direct session,
//     non-speech, and derive via entry.ChannelOf to C1 correct or a
//     change-cued C2 typed row. C3 recordings (ASR floor), C4 derived and
//     untrusted-session rows, and a single non-chg C2 row never qualify.
func FastFactCorrectionEvents(base, staged *store.State, nowRFC string) []settle.CorrectionEvent {
	if base == nil || staged == nil {
		return []settle.CorrectionEvent{}
	}
	// Base slot incumbents: live eligible core-single entries only.
	baseIncumbent := map[string]*entry.Entry{}
	for _, id := range sortedKeys(base.Entries) {
		e := base.Entries[id]
		if !settleV2EntryEligible(e) {
			continue
		}
		res, ok := ResolveEntrySlot(e)
		if !ok || !res.Core || !res.Spec.IsSingle() {
			continue
		}
		if existing, ok := baseIncumbent[res.Slot]; !ok {
			baseIncumbent[res.Slot] = e
		} else if best := legacySlotIncumbent([]*entry.Entry{existing, e}); best != nil {
			baseIncumbent[res.Slot] = best
		}
	}

	type pending struct {
		ev  settle.CorrectionEvent
		key string
	}
	var out []pending
	seenSlot := map[string]bool{}
	for _, id := range sortedKeys(staged.Entries) {
		e := staged.Entries[id]
		if e == nil {
			continue
		}
		res, ok := ResolveEntrySlot(e)
		if !ok || !res.Core || !res.Spec.IsSingle() || seenSlot[res.Slot] {
			continue
		}
		// Only this fast run's new output: a new entry id, or newly appended
		// trailing evidence rows on an existing id.
		// Note: base may be an unlocked published snapshot with lazy evidence, so use
		// EntryEvidenceCount/EntryEvidence instead of reading raw slices directly.
		var newRows []entry.Evidence
		stagedEvs := staged.EntryEvidence(e)
		if baseE := base.Entries[id]; baseE == nil {
			newRows = stagedEvs
		} else if baseCnt := base.EntryEvidenceCount(baseE); len(stagedEvs) > baseCnt {
			newRows = stagedEvs[baseCnt:]
		} else {
			continue
		}
		qual := qualifyingFastCorrectionRow(newRows)
		if qual == nil || strings.TrimSpace(qual.Ref) == "" || strings.TrimSpace(qual.Day) == "" {
			continue
		}
		old := baseIncumbent[res.Slot]
		if old == nil {
			continue // empty core slot: the nightly fill path owns it
		}
		oldRes, _ := ResolveEntrySlot(old)
		if settle.NormalizeValue(oldRes.Value, nil) == settle.NormalizeValue(res.Value, nil) {
			continue // same value: no correction
		}
		ev := settle.CorrectionEvent{
			ID:       NewCorrectionEventID("fc"),
			At:       nowRFC,
			Type:     settle.CorrectionCorrect,
			Slot:     res.Slot,
			ValueFP:  settle.Fingerprint(res.Slot, oldRes.Value),
			NewValue: res.Value,
			Quote:    clipCorrectionQuote(qual.Quote),
			Ref: settle.CorrectionRef{
				Source: qual.Source, Ref: qual.Ref, Day: qual.Day, N: qual.N,
			},
			By: settle.CorrectionByUser,
		}
		if reason := settle.ValidateCorrection(ev); reason != "" {
			continue
		}
		seenSlot[res.Slot] = true
		out = append(out, pending{ev: ev, key: res.Slot})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	events := make([]settle.CorrectionEvent, 0, len(out))
	for _, p := range out {
		events = append(events, p.ev)
	}
	return events
}

// qualifyingFastCorrectionRow returns the first newly-added evidence row that
// is allowed to back a fast-path CorrectionCorrect event. ChannelOf is the
// single channel authority: it floors recording/transcript rows to ChannelASR
// (never C1) and caps relayed/AI/untrusted-session/derived locations to
// ChannelDerived. A plain single C2 typed row without a change cue does
// not satisfy the correction fuse and is rejected here.
func qualifyingFastCorrectionRow(rows []entry.Evidence) *entry.Evidence {
	for i := range rows {
		ev := &rows[i]
		if ev.Who != entry.WhoSelf {
			continue
		}
		if ev.SessionClass.IsUntrusted() {
			continue
		}
		src := strings.TrimSpace(ev.Source)
		ref := strings.TrimSpace(ev.Ref)
		if src == entry.SrcRecording || strings.HasPrefix(ref, "recordings/") {
			continue
		}
		ch := entry.ChannelOf(*ev, entry.UnitMeta{})
		if ch == entry.ChannelCorrect || (ch == entry.ChannelTyped && ev.Chg) {
			return ev
		}
	}
	return nil
}

// recordFastFactCorrections derives fast fact correction events and applies
// the settle_v2 mode gate:
//   - on:   persist the events to corrections.jsonl (best-effort) and count
//     them in run.Counts["fast_fact_corrections"];
//   - shadow: never touch the authoritative log; record only the derived count
//     in run.Counts["fast_fact_corrections_shadow"] so the shadow run's
//     telemetry can show what the on path would have written;
//   - off:  the caller does not invoke this (fact cue expansion is disabled).
//
// The explicit mark-wrong/page verdict events in marks.go bypass this gate and
// persist in every mode by design.
func (c *Curator) recordFastFactCorrections(base, staged *store.State, run *store.Run, nowRFC string) {
	corrEvs := FastFactCorrectionEvents(base, staged, nowRFC)
	switch c.Config().SettleV2Mode() {
	case SettleV2On:
		if len(corrEvs) == 0 {
			return
		}
		if _, err := store.AppendCorrectionEvents(c.St.Dir, corrEvs); err != nil {
			c.logf("fast path corrections.jsonl append: %v", err)
			return
		}
		if run != nil && run.Counts != nil {
			run.Counts["fast_fact_corrections"] = len(corrEvs)
		}
	case SettleV2Shadow:
		if run != nil && run.Counts != nil {
			run.Counts["fast_fact_corrections_shadow"] = len(corrEvs)
		}
	}
}
