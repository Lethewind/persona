package settle

import (
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// splitNamespace splits a canonical slot key into namespace and bare attribute.
// A key without '|' returns ("", key).
func splitNamespace(canonical string) (ns, bare string) {
	if i := strings.Index(canonical, "|"); i >= 0 {
		return canonical[:i], canonical[i+1:]
	}
	return "", canonical
}

// SpecForSlot resolves the effective spec for a request. An explicit non-zero
// Spec wins. Otherwise the static 15-row table applies only to bare attribute
// keys and the "self" namespace (the core table is the user's self core table);
// any other namespace (e.g. "team|career.level", "person:<id>|...") gets the
// zero generic multi-value spec, preserving namespace isolation.
func SpecForSlot(slot string, explicit SlotSpec) SlotSpec {
	if explicit.Slot != "" {
		return explicit
	}
	k := CanonicalSlotKey(slot)
	ns, bare := splitNamespace(k)
	if ns == "" || ns == "self" {
		if s, ok := CoreSlot(bare); ok {
			return s
		}
	}
	return SlotSpec{Slot: bare, Cardinality: CardinalityMulti}
}

// IsSelfSlot reports whether the request targets the user's own slot, where
// speaker/context attribution binding is enforced.
func IsSelfSlot(slot string, spec SlotSpec) bool {
	k := CanonicalSlotKey(slot)
	if ns, _ := splitNamespace(k); ns != "" {
		return ns == "self"
	}
	return spec.IsCore()
}

// tombstoneState is the active double-key tombstone set after replaying the
// correction log in append order. Untombstone deletes the matching keys.
type tombstoneState struct {
	fpEvent    map[string]int   // value fingerprint → index of the adding event
	coordEvent map[coordKey]int // (ref,day,n) → index of the adding event
}

func buildTombstoneState(corrections []CorrectionEvent) tombstoneState {
	st := tombstoneState{fpEvent: map[string]int{}, coordEvent: map[coordKey]int{}}
	for i, c := range corrections {
		switch c.Type {
		case CorrectionTombstone:
			// An explicit tombstone targets both the value fingerprint and the
			// exact evidence line coordinate it was raised against.
			if strings.TrimSpace(c.ValueFP) != "" {
				st.fpEvent[c.ValueFP] = i
			}
			if strings.TrimSpace(c.Ref.Ref) != "" && strings.TrimSpace(c.Ref.Day) != "" {
				st.coordEvent[coordKey{ref: c.Ref.Ref, day: c.Ref.Day, n: c.Ref.N}] = i
			}
		case CorrectionCorrect:
			// A correct event implicitly tombstones its OLD value via ValueFP.
			// Its Ref points at the correction utterance itself (the ≤120-rune
			// quote's line), which becomes the C1 candidate evidence coordinate;
			// registering that coordinate as a tombstone would kill the new
			// value's own anchor. The coordinate double-key for wrong lines is
			// carried by explicit tombstone events.
			if strings.TrimSpace(c.ValueFP) != "" {
				st.fpEvent[c.ValueFP] = i
			}
		case CorrectionUntombstone:
			if strings.TrimSpace(c.ValueFP) != "" {
				delete(st.fpEvent, c.ValueFP)
			}
			if strings.TrimSpace(c.Ref.Ref) != "" && strings.TrimSpace(c.Ref.Day) != "" {
				delete(st.coordEvent, coordKey{ref: c.Ref.Ref, day: c.Ref.Day, n: c.Ref.N})
			}
		}
	}
	return st
}

// hits reports whether rec matches an active tombstone by either key.
// The value key is checked for both the raw normalized value and the
// entity-alias-normalized value, so an alias surface form cannot bypass a
// fingerprint tombstone written under the canonical value.
// It returns the matched event index and true when hit.
func (st tombstoneState) hit(slot string, rec Record, aliases map[string]string) (int, bool) {
	if idx, ok := st.fpEvent[Fingerprint(slot, rec.Value)]; ok {
		return idx, true
	}
	if idx, ok := st.fpEvent[Fingerprint(slot, NormalizeValue(rec.Value, aliases))]; ok {
		return idx, true
	}
	for _, ev := range rec.Evs {
		if idx, ok := st.coordEvent[coordOf(ev)]; ok {
			return idx, true
		}
	}
	return 0, false
}

// correctionsForSlot scopes the append-only correction log to one settlement
// slot. A full corrections.jsonl is shared by every slot; without this filter
// another slot's correct event would inject a C1 candidate here and a
// cross-slot coordinate tombstone could kill this slot's line.
// An event with an empty Slot is treated as unscoped and kept, matching
// recordInSlot's convention.
func correctionsForSlot(corrections []CorrectionEvent, slot string) []CorrectionEvent {
	out := make([]CorrectionEvent, 0, len(corrections))
	for _, c := range corrections {
		if recordInSlot(c.Slot, slot) {
			out = append(out, c)
		}
	}
	return out
}

// eventDay returns the deterministic day coordinate of a correction event:
// Ref.Day when it is a date, else the date prefix of At.
func eventDay(c CorrectionEvent) string {
	if d := strings.TrimSpace(c.Ref.Day); len(d) >= 10 && d[4] == '-' && d[7] == '-' {
		return d[:10]
	}
	if a := strings.TrimSpace(c.At); len(a) >= 10 && a[4] == '-' && a[7] == '-' {
		return a[:10]
	}
	return strings.TrimSpace(c.At)
}

// IsNonRealContext classifies the extraction context tag. The English enum is
// authoritative; a few Chinese tokens are accepted as deterministic aliases
// for synthetic/upstream fixtures. An empty tag means an ordinary utterance.
func IsNonRealContext(ctx string) bool {
	switch strings.ToLower(strings.TrimSpace(ctx)) {
	case "hypothetical", "quote", "test", "joke", "fiction",
		"假设", "假想", "引述", "引用", "测试", "玩笑", "虚构":
		return true
	default:
		return false
	}
}

// isDerivedArtifact reports whether a C4 row is a derived artifact with known
// provenance (topic/project page, assistant/agent line, AI inference, memory
// note, tool segment, or ledger row). Such rows are legitimate low-tier challengers
// and flow into Disputed rather than the unbound-attribution entry rejection.
func isDerivedArtifact(ev entry.Evidence) bool {
	if ev.Authority == entry.AuthAIInferred || ev.Authority == entry.AuthAutomatedDispatch {
		return true
	}
	switch ev.Role {
	case "assistant", "agent_draft", "bot":
		return true
	}
	switch ev.Source {
	case entry.SrcMemory, entry.SrcTools, entry.SrcLedger, entry.SrcAgent:
		return true
	}
	if strings.HasPrefix(ev.Ref, "topics/") || strings.HasPrefix(ev.Ref, "projects/") {
		return true
	}
	return false
}

// unboundAttributionRow classifies one evidence row as an attribution-isolation
// failure for a self slot: a non-direct-human or automated session,
// a resolved speaker who is not the user, explicitly relayed third-party
// speech, or a user-role line whose speaker could not be resolved and which is
// neither a structured C0 credential nor a known derived artifact.
func unboundAttributionRow(ev entry.Evidence, ch entry.Channel) bool {
	if ev.SessionClass.IsUntrusted() {
		return true
	}
	if ev.Who != "" && ev.Who != entry.WhoSelf {
		return true
	}
	if ev.Reported || ev.Authority == entry.AuthReportedByOther {
		return true
	}
	if ev.Who == "" && (ev.Role == "" || ev.Role == "user") {
		if ch == entry.ChannelConfirm {
			return false // structured ask/todo/seed/calendar/kb.owner credential
		}
		if isDerivedArtifact(ev) {
			return false // known derived challenger, handled by the channel fuse
		}
		return true // unresolved human speaker in a plain unit
	}
	return false
}

// selfSlotUnbound reports whether a self-slot record must be rejected with
// reason "unbound": it has no evidence row that is either self-bound or a
// known-provenance derived challenger. A record with no evidence at all is
// unbound as well.
func selfSlotUnbound(rec Record) bool {
	if len(rec.Evs) == 0 {
		return true
	}
	for _, ev := range rec.Evs {
		ch := ChannelOf(ev, rec.Meta)
		if !unboundAttributionRow(ev, ch) {
			return false
		}
	}
	return true
}

// isSingleUncertainASR implements the empty-core-slot rule: one C3 row carrying
// unc=true must not write a slot alone (DropUncertain).
func isSingleUncertainASR(rec Record) bool {
	if len(rec.Evs) != 1 || !rec.Evs[0].Unc {
		return false
	}
	return ChannelOf(rec.Evs[0], rec.Meta) == entry.ChannelASR
}

// isDateBoundKey reports whether s is a valid YYYY, YYYY-MM, or YYYY-MM-DD
// calendar date (or a YYYY-MM-DD date-time prefix), checking month (01..12)
// and day (01..31) ranges to match entry.claimDateShape.
func isDateBoundKey(s string) bool {
	s = strings.TrimSpace(s)
	digits := func(t string) bool {
		for i := 0; i < len(t); i++ {
			if t[i] < '0' || t[i] > '9' {
				return false
			}
		}
		return true
	}
	switch {
	case len(s) >= 10 && s[4] == '-' && s[7] == '-':
		if len(s) > 10 && s[10] != 'T' && s[10] != ' ' {
			return false
		}
		return digits(s[:4]) &&
			digits(s[5:7]) && s[5:7] >= "01" && s[5:7] <= "12" &&
			digits(s[8:10]) && s[8:10] >= "01" && s[8:10] <= "31"
	case len(s) == 7 && s[4] == '-':
		return digits(s[:4]) &&
			digits(s[5:7]) && s[5:7] >= "01" && s[5:7] <= "12"
	case len(s) == 4:
		return digits(s)
	default:
		return false
	}
}

// recordValidFrom returns rec's stated valid-from bound normalized to day
// precision, or "" when rec has no valid date start bound.
func recordValidFrom(rec Record) string {
	if rec.Vt == nil {
		return ""
	}
	f := strings.TrimSpace(rec.Vt.F)
	if f == "" || !isDateBoundKey(f) {
		return ""
	}
	return truncateToPrecision(f, precDay)
}

// recordObservedDay returns the latest valid evidence observation day on rec
// normalized to day precision, or "" when no evidence row carries a valid date.
func recordObservedDay(rec Record) string {
	latest := ""
	for _, ev := range rec.Evs {
		d := strings.TrimSpace(ev.Day)
		if !isDateBoundKey(d) {
			continue
		}
		d = truncateToPrecision(d, precDay)
		if d > latest {
			latest = d
		}
	}
	return latest
}

// recordStart returns the comparable day key of a live record's claim time for
// chronological adjudication order: the later of its valid-from bound (when
// present) and its latest observation day. Empty when no date is available.
//
// Records reaching adjudication have already passed Valid(rec.Vt, asOf), so
// valid-from <= asOf and the interval is open/active at asOf. Taking
// max(validFrom, observedDay) preserves both bi-temporal axes:
//   - a forward-scheduled effective date (validFrom > observedDay, now reached
//     at asOf) orders at validFrom, when the new state took effect;
//   - a retroactive/historical valid-from on a newer confirmation or correction
//     (validFrom <= observedDay, e.g. from e.Vt.F or claims-derived seed
//     effective date) orders at observedDay so an older record never overrides
//     and closes a newer user confirmation/correction.
func recordStart(rec Record) string {
	vtFrom := recordValidFrom(rec)
	obs := recordObservedDay(rec)
	if vtFrom > obs {
		return vtFrom
	}
	return obs
}

// rowClaim is one flattened evidence row with its derived channel.
type rowClaim struct {
	recID string
	ev    entry.Evidence
	meta  entry.UnitMeta
	ch    entry.Channel
}

// valueGroup is the set of records/rows asserting one normalized slot value.
type valueGroup struct {
	key          string
	value        string
	recs         []Record
	recIDs       []string
	rows         []rowClaim
	bestCh       entry.Channel
	bestWeight   int
	hasC0        bool
	hasC1        bool
	chgC2        bool
	hasChgAny    bool
	hasStrongRow bool
	indepCoords  map[indepCoord]bool
	rep          *Record
	start        string
	validFrom    string
}

type indepCoord struct {
	ref string
	day string
}

func newGroup(key, value string, rec Record) *valueGroup {
	g := &valueGroup{
		key:         key,
		value:       value,
		recs:        []Record{rec},
		recIDs:      []string{rec.ID},
		indepCoords: map[indepCoord]bool{},
		start:       recordStart(rec),
		validFrom:   recordValidFrom(rec),
	}
	r := rec
	g.rep = &r
	return g
}

func (g *valueGroup) addRecord(rec Record, aliases map[string]string) {
	g.recs = append(g.recs, rec)
	g.recIDs = append(g.recIDs, rec.ID)
	if st := recordStart(rec); st != "" && (g.start == "" || st < g.start) {
		g.start = st
	}
	if vf := recordValidFrom(rec); vf != "" && (g.validFrom == "" || vf < g.validFrom) {
		g.validFrom = vf
	}
	// Representative = record carrying the strongest channel row; ties keep the
	// first. Channel aggregation happens in addRow, so rep selection is refined
	// there via maybePromoteRep.
}

func (g *valueGroup) addRow(rc rowClaim) {
	g.rows = append(g.rows, rc)
	w := rc.ch.Weight()
	if w > g.bestWeight {
		g.bestWeight = w
		g.bestCh = rc.ch
		if rc.recID != "" {
			for i := range g.recs {
				if g.recs[i].ID == rc.recID {
					r := g.recs[i]
					g.rep = &r
					break
				}
			}
		}
	}
	switch rc.ch {
	case entry.ChannelConfirm:
		g.hasC0 = true
	case entry.ChannelCorrect:
		g.hasC1 = true
	case entry.ChannelTyped:
		if rc.ev.Chg {
			g.chgC2 = true
		}
	}
	if rc.ev.Chg {
		g.hasChgAny = true
	}
	if w >= entry.ChannelTyped.Weight() {
		g.hasStrongRow = true
	}
	if strings.TrimSpace(rc.ev.Ref) != "" || strings.TrimSpace(rc.ev.Day) != "" {
		g.indepCoords[indepCoord{ref: rc.ev.Ref, day: rc.ev.Day}] = true
	}
}

// confirmed reports whether the group carries a C0/C1/C2-grade claim.
func (g *valueGroup) confirmed() bool { return g.bestWeight >= entry.ChannelTyped.Weight() }

// successionStart returns the ValidTo for a closure produced by this winner:
// the representative record's stated valid-from when present and valid (the
// exact Succeed(old,new) write), else the group's earliest comparable claim day.
func (g *valueGroup) successionStart() string {
	if g.rep != nil && g.rep.Vt != nil {
		if f := strings.TrimSpace(g.rep.Vt.F); f != "" && isDateBoundKey(f) {
			return f
		}
	}
	return g.start
}

// groupRecords merges kept records into normalized-value groups in input order.
func groupRecords(records []Record, aliases map[string]string) []*valueGroup {
	groups := make(map[string]*valueGroup)
	order := make([]string, 0)
	for _, rec := range records {
		display := NormalizeValue(rec.Value, aliases)
		key := strings.ToLower(display)
		g, ok := groups[key]
		if !ok {
			g = newGroup(key, display, rec)
			groups[key] = g
			order = append(order, key)
		} else {
			g.addRecord(rec, aliases)
		}
		for _, ev := range rec.Evs {
			g.addRow(rowClaim{recID: rec.ID, ev: ev, meta: rec.Meta, ch: ChannelOf(ev, rec.Meta)})
		}
	}
	out := make([]*valueGroup, 0, len(order))
	for _, k := range order {
		out = append(out, groups[k])
	}
	return out
}

// effectiveValidFrom returns the group's earliest explicit valid-from day, or
// its claim day when no explicit valid-from bound is present.
func (g *valueGroup) effectiveValidFrom() string {
	if g.validFrom != "" {
		return g.validFrom
	}
	return g.start
}

// groupLaterThan reports whether a chronologically succeeds b under the
// bi-temporal claim order (start, effectiveValidFrom).
func groupLaterThan(a, b *valueGroup) bool {
	if a.start != b.start {
		return a.start > b.start
	}
	return a.effectiveValidFrom() > b.effectiveValidFrom()
}

// sortGroupsChronological orders groups by earliest claim time ascending, then
// places same-day C1 corrections after non-C1 groups (so a direct correction
// carrying a retroactive valid-from is not closed by a same-day C0/C2 record),
// then by effective valid-from ascending (so same-day retrospective intervals
// still order from earlier to later start), then by value key, giving the
// deterministic claim fold order.
func sortGroupsChronological(groups []*valueGroup) []*valueGroup {
	out := append([]*valueGroup(nil), groups...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].start != out[j].start {
			if out[i].start == "" {
				return false
			}
			if out[j].start == "" {
				return true
			}
			return out[i].start < out[j].start
		}
		if out[i].hasC1 != out[j].hasC1 {
			return !out[i].hasC1
		}
		if vfi, vfj := out[i].effectiveValidFrom(), out[j].effectiveValidFrom(); vfi != vfj {
			return vfi < vfj
		}
		return out[i].key < out[j].key
	})
	return out
}

// canFlip evaluates the core single-slot fuse together with channel-order and
// valid-time rules. It returns the refusal reason when the challenger must not
// close the incumbent.
//
// Order of checks:
//  1. A pure C3/C4 challenger (no C0/C1/C2 row) can never close any current,
//     regardless of date or count (the speech/derived floor).
//  2. One of the four sufficient fuse conditions must hold: one C0, one C1,
//     one chg=true C2, or two independent (ref/day) evidences with at least
//     one C2+ row.
//  3. For a strictly lower channel tier than the incumbent, channel order
//     blocks a same-period contradiction; however, a LATER effective interval
//     succeeds by valid time (e.g. a later C2+chg replacing an old C0 seed),
//     and a direct C1 correction may override a same-period C0 credential.
func canFlip(challenger, incumbent *valueGroup) (bool, string) {
	// 1. Pure speech/derived claims are permanent challengers only.
	if !challenger.hasStrongRow {
		return false, "lower_channel"
	}
	// 2. Four sufficient fuse conditions.
	fuseOK := challenger.hasC0 || challenger.hasC1 || challenger.chgC2 ||
		(len(challenger.indepCoords) >= 2) // hasStrongRow already guarantees a C2+ row
	if !fuseOK {
		return false, "fuse_not_met"
	}
	// 3. Channel-order guard for a strictly lower tier.
	if challenger.bestWeight < incumbent.bestWeight {
		if groupLaterThan(challenger, incumbent) || challenger.hasC1 {
			return true, ""
		}
		return false, "lower_channel"
	}
	return true, ""
}

// groupAllowsSuccession wires the six-kind lifecycle policy into the
// single-slot fold: closing the incumbent's interval is only
// allowed when CanSucceed permits the old kind to be succeeded by the
// challenger. Event and plan intervals are never closed by a successor; a
// trait without a change cue coexists. For traits the change cue may live on
// any supporting row of the challenger group, not only its representative.
func groupAllowsSuccession(cur, challenger *valueGroup) bool {
	if CanSucceed(cur.rep.Kind, challenger.rep) {
		return true
	}
	if cur.rep.Kind == entry.KindTrait && challenger.hasChgAny {
		return true
	}
	return false
}

func coordsOfGroup(g *valueGroup) []EvidenceCoord {
	return sortedCoords(g.rows)
}

func currentFromGroup(slot string, g *valueGroup) CurrentValue {
	cv := CurrentValue{
		Slot:      slot,
		Value:     g.value,
		RecordID:  g.rep.ID,
		Channel:   g.bestCh,
		Confirmed: g.confirmed(),
		Sources:   coordsOfGroup(g),
	}
	if g.rep != nil {
		cv.Kind = g.rep.Kind
		cv.Vt = cloneValidTime(g.rep.Vt)
		cv.Qual = g.rep.Qual
	}
	if !cv.Confirmed && g.bestCh == entry.ChannelASR {
		cv.SingleASR = true
	}
	return cv
}

func disputedFromGroup(slot string, g *valueGroup, reason string) DisputedValue {
	ids := append([]string(nil), g.recIDs...)
	sort.Strings(ids)
	return DisputedValue{
		Slot:      slot,
		Value:     g.value,
		RecordIDs: ids,
		Channel:   g.bestCh,
		Reason:    reason,
		Sources:   coordsOfGroup(g),
	}
}

// correctionCandidates synthesizes C1-grade records from `correct` events that
// carry a NewValue. They are authoritative correction claims replayed on every
// settlement (the log is the event source); their channel is derived through
// ChannelOf from the synthesized evidence, so channel-order and fuse rules still apply.
func correctionCandidates(corrections []CorrectionEvent) []Record {
	out := make([]Record, 0)
	for _, c := range corrections {
		if c.Type != CorrectionCorrect || strings.TrimSpace(c.NewValue) == "" {
			continue
		}
		day := eventDay(c)
		out = append(out, Record{
			ID:    "correction:" + c.ID,
			Slot:  c.Slot,
			Value: c.NewValue,
			Kind:  entry.KindState,
			Vt:    &entry.ValidTime{F: day, P: entry.VTPrecDay, B: entry.VTBasisStated},
			Ctx:   "",
			Evs: []entry.Evidence{{
				Source:    c.Ref.Source,
				Ref:       c.Ref.Ref,
				Day:       c.Ref.Day,
				N:         c.Ref.N,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfCorrection,
				Ch:        entry.ChannelCorrect,
				Chg:       true,
				Quote:     c.Quote,
			}},
		})
	}
	return out
}

// Settle is the pure settlement entry point. It is
// deterministic and performs no I/O, no model call and no clock read: all time
// comes from in.AsOf. The same Input always yields byte-identical Decision
// content (slices are sorted before return).
func Settle(in Input) Decision {
	d := Decision{
		Current:    []CurrentValue{},
		Closed:     []ClosedInterval{},
		Disputed:   []DisputedValue{},
		Dropped:    []DroppedRecord{},
		Historical: []HistoricalValue{},
	}
	asOf := TimePoint(in.AsOf)
	spec := SpecForSlot(in.Slot, in.Spec)

	// 1. Scope to this slot, then apply the in-window final-word normalization.
	scoped := make([]Record, 0, len(in.Records))
	for _, rec := range in.Records {
		if recordInSlot(rec.Slot, in.Slot) {
			scoped = append(scoped, rec)
		}
	}
	working := collapseWindowRecasts(scoped)

	// 2. Scope the shared correction log to this slot first, then replay
	//    it into active double-key tombstones in append order.
	slotCorr := correctionsForSlot(in.Corrections, in.Slot)
	ts := buildTombstoneState(slotCorr)

	// 3. Entry filters (tombstone, non-real context, attribution binding, and uncertain single-ASR).
	kept := make([]Record, 0, len(working)+len(slotCorr))
	tombstoned := make([]Record, 0)
	for _, rec := range working {
		if _, hit := ts.hit(in.Slot, rec, in.EntityAliases); hit {
			d.Dropped = append(d.Dropped, DroppedRecord{ID: rec.ID, Reason: DropTombstone})
			tombstoned = append(tombstoned, rec)
			continue
		}
		if IsNonRealContext(rec.Ctx) {
			d.Dropped = append(d.Dropped, DroppedRecord{ID: rec.ID, Reason: DropNonReal})
			continue
		}
		if IsSelfSlot(in.Slot, spec) && selfSlotUnbound(rec) {
			d.Dropped = append(d.Dropped, DroppedRecord{ID: rec.ID, Reason: DropUnbound})
			continue
		}
		if isSingleUncertainASR(rec) {
			d.Dropped = append(d.Dropped, DroppedRecord{ID: rec.ID, Reason: DropUncertain})
			continue
		}
		kept = append(kept, rec)
	}

	// 4. Correction `correct` events contribute their new value as C1 claims.
	//    A candidate whose new value is itself under an active (e.g. later)
	//    tombstone is suppressed and reported as a tombstone drop.
	for _, cand := range correctionCandidates(slotCorr) {
		if _, hit := ts.hit(in.Slot, cand, in.EntityAliases); hit {
			d.Dropped = append(d.Dropped, DroppedRecord{ID: cand.ID, Reason: DropTombstone})
			continue
		}
		kept = append(kept, cand)
	}

	// 5. Partition history-era records first: records stamped
	// era=history by the history executor are adjudicated separately under the
	// history isolation policy (see history_era.go). The live lane then
	// time-slices BEFORE grouping: future (not yet effective) and
	// expired records must not contribute their channel weight, independent
	// coordinates, chg cue or representative to a current-as-of group.
	normalKept, historyKept := partitionHistoryRecords(kept)
	liveRecords := make([]Record, 0, len(normalKept))
	for _, rec := range normalKept {
		if Valid(rec.Vt, asOf) {
			liveRecords = append(liveRecords, rec)
		}
	}
	live := groupRecords(liveRecords, in.EntityAliases)

	// 6. Adjudicate the live lane by cardinality.
	if spec.IsSingle() {
		adjudicateSingle(in.Slot, live, &d)
	} else {
		adjudicateMulti(in.Slot, live, &d)
	}

	// 6b. History-era adjudication: volatile history never becomes current;
	//     stable empty slots may be filled with an era-stamped historical value.
	adjudicateHistoryEra(&d, in.Slot, spec, historyKept, in.AsOf, in.EntityAliases)

	// 7. Closures implied by active correction tombstones: the tombstoned
	//    records' intervals end at the correcting event day. Indices
	//    refer to the slot-scoped correction slice.
	for _, rec := range tombstoned {
		if idx, ok := ts.hit(in.Slot, rec, in.EntityAliases); ok && idx >= 0 && idx < len(slotCorr) {
			d.Closed = append(d.Closed, ClosedInterval{ID: rec.ID, ValidTo: eventDay(slotCorr[idx])})
		}
	}

	// 8. Deterministic output ordering.
	sort.Slice(d.Current, func(i, j int) bool { return d.Current[i].Value < d.Current[j].Value })
	sort.Slice(d.Closed, func(i, j int) bool { return d.Closed[i].ID < d.Closed[j].ID })
	sort.Slice(d.Disputed, func(i, j int) bool {
		if d.Disputed[i].Value != d.Disputed[j].Value {
			return d.Disputed[i].Value < d.Disputed[j].Value
		}
		return d.Disputed[i].Reason < d.Disputed[j].Reason
	})
	sort.Slice(d.Dropped, func(i, j int) bool { return d.Dropped[i].ID < d.Dropped[j].ID })
	sortHistorical(d.Historical)
	return d
}

// adjudicateSingle runs the chronological claim fold with the single-slot fuse
// and channel-order checks for one-value (core single) slots.
func adjudicateSingle(slot string, live []*valueGroup, d *Decision) {
	ordered := sortGroupsChronological(live)
	var cur *valueGroup
	for _, g := range ordered {
		if cur == nil {
			switch {
			case g.confirmed():
				cur = g
			case g.bestCh == entry.ChannelASR:
				// Empty core slot: a single C3 claim is a candidate only.
				cur = g
			default:
				// C4-derived-only claim cannot fill a slot (low_channel).
				for _, id := range g.recIDs {
					d.Dropped = append(d.Dropped, DroppedRecord{ID: id, Reason: DropLowChannel})
				}
			}
			continue
		}
		// An unconfirmed C3 candidate is not an established current: any
		// C0/C1/C2 claim fills the slot and the candidate is recorded as a
		// refused challenger.
		if !cur.confirmed() && g.confirmed() {
			d.Disputed = append(d.Disputed, disputedFromGroup(slot, cur, "candidate_replaced"))
			cur = g
			continue
		}
		ok, reason := canFlip(g, cur)
		if ok && !groupAllowsSuccession(cur, g) {
			// The fuse passed but the incumbent kind's lifecycle policy forbids
			// succession (event/plan never closed; trait without a change cue
			// coexists): keep cur as Current and surface the newcomer as a
			// lifecycle-refused challenger instead of writing Closed.
			d.Disputed = append(d.Disputed, disputedFromGroup(slot, g, "lifecycle_policy"))
			continue
		}
		if ok {
			validTo := g.successionStart()
			for _, id := range cur.recIDs {
				d.Closed = append(d.Closed, ClosedInterval{ID: id, ValidTo: validTo})
			}
			cur = g
		} else {
			d.Disputed = append(d.Disputed, disputedFromGroup(slot, g, reason))
		}
	}
	if cur != nil {
		d.Current = append(d.Current, currentFromGroup(slot, cur))
	}
}

// adjudicateMulti lets distinct values coexist. C0/C1/C2 groups are
// confirmed currents; C3-only groups are SingleASR candidates; C4-only groups
// are recorded as low-tier candidates in Disputed. No interval closures are
// produced by coexistence.
func adjudicateMulti(slot string, live []*valueGroup, d *Decision) {
	ordered := sortGroupsChronological(live)
	for _, g := range ordered {
		switch {
		case g.confirmed():
			d.Current = append(d.Current, currentFromGroup(slot, g))
		case g.bestCh == entry.ChannelASR:
			d.Current = append(d.Current, currentFromGroup(slot, g))
		default:
			d.Disputed = append(d.Disputed, disputedFromGroup(slot, g, "c4_candidate"))
		}
	}
}
