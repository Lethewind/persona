package history

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// History answer projection: the raw daily model answer (archived
// verbatim in the monthly gzip archive) is parsed leniently into history
// entries and settle records. Every produced evidence row is stamped
// entry.EraHistory. The projection is pure apart from the caller-supplied
// timestamp and never calls a model or touches state.json; the executor and
// the zero-model replay path share it.

// contractObsWire is the subset of schema.Observation plus the v2 contract
// envelope fields the history executor projects. Unknown fields are ignored;
// per-observation decoding keeps one malformed item from sinking the batch.
type contractObsWire struct {
	Facet      string `json:"facet"`
	Type       string `json:"type"`
	Text       string `json:"text"`
	Situation  string `json:"situation"`
	Choice     string `json:"choice"`
	Rejected   string `json:"rejected"`
	Why        string `json:"why"`
	Exception  string `json:"exception"`
	Object     string `json:"object"`
	Pitfall    string `json:"pitfall"`
	Fix        string `json:"fix"`
	Person     string `json:"person"`
	Part       string `json:"part"`
	Inferred   bool   `json:"inferred"`
	Reported   bool   `json:"reported"`
	ReportedBy string `json:"reported_by"`
	Domain     string `json:"domain"`
	Sensitive  string `json:"sensitive"`
	Impact     struct {
		Moment string `json:"moment"`
		Action string `json:"action"`
		Object string `json:"object"`
	} `json:"impact"`
	Evidence []struct {
		N       int    `json:"n"`
		Quote   string `json:"quote"`
		Speaker string `json:"speaker,omitempty"`
	} `json:"evidence"`

	// Contract v2 envelope fields.
	Kind string          `json:"kind"`
	Vt   *contractVTWire `json:"vt"`
	Qual string          `json:"qual"`
	Ctx  string          `json:"ctx"`
	Chg  bool            `json:"chg"`
	Unc  bool            `json:"unc"`
}

type contractVTWire struct {
	F string `json:"f,omitempty"`
	T string `json:"t,omitempty"`
	P string `json:"p,omitempty"`
	B string `json:"b,omitempty"`
}

// SlotSettlement is one slot's pure settlement result for a unit/population.
type SlotSettlement struct {
	Slot     string          `json:"slot"`
	Core     bool            `json:"core"`
	Spec     settle.SlotSpec `json:"spec"`
	Records  []settle.Record `json:"records"`
	Decision settle.Decision `json:"decision"`
}

// UnitProjection is the deterministic result of projecting one archived or
// fresh contract answer.
type UnitProjection struct {
	Item            QueueItem        `json:"item"`
	AsOf            string           `json:"as_of"`
	RawAnswer       string           `json:"-"`
	AnswerBytes     int              `json:"answer_bytes"`
	Observations    int              `json:"observations"`
	NonRealFiltered int              `json:"non_real_filtered"`
	Entries         []*entry.Entry   `json:"entries"`
	SlotResults     []SlotSettlement `json:"slot_results,omitempty"`
}

// unitRef returns the curate-style evidence unit reference for a queue chat id.
func unitRef(chat string) string {
	chat = strings.TrimSpace(chat)
	if strings.HasPrefix(chat, "chats/") || strings.HasPrefix(chat, "recordings/") {
		return chat
	}
	return "chats/" + chat
}

// whoFromSpeaker maps an answer-cited speaker label to the entry attribution
// vocabulary. It is a deterministic label map, not a speaker-resolution
// authority; the production sink may enrich rows through the curator speaker
// layer.
func whoFromSpeaker(speaker string) (who, role string) {
	switch strings.ToLower(strings.TrimSpace(speaker)) {
	case "我", "本人", "自己", "俺", "i", "me", "my", "myself", "the user", "user":
		return entry.WhoSelf, "user"
	case "助手", "助理", "ai", "assistant", "persona":
		return "", "assistant"
	default:
		return "", ""
	}
}

// historyEntryID builds the stable deterministic entry id for one observation.
// The same archived answer replayed after a rule change yields the same ids,
// which keeps purge, idempotent commits and replay alignment deterministic.
func historyEntryID(item QueueItem, obsIndex int, text string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(QueueKey(item.Chat, item.Day, item.Fingerprint)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strconv.Itoa(obsIndex)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(text))
	return "h3-" + hex.EncodeToString(h.Sum(nil))[:24]
}

// mapFacet validates the model's facet token against the seven entry facets;
// an unknown facet falls back to World (the assertion/fact channel).
func mapFacet(f string) entry.Facet {
	fc := entry.Facet(strings.TrimSpace(f))
	for _, known := range entry.Facets {
		if fc == known {
			return fc
		}
	}
	return entry.World
}

func mapDomain(d string) string {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case entry.Work:
		return entry.Work
	case entry.Life:
		return entry.Life
	default:
		return ""
	}
}

// projectObservation builds one history entry (or nil when the observation is
// non-real context). Every evidence row is stamped EraHistory.
func projectObservation(item QueueItem, idx int, o contractObsWire, nowRFC, promptVersion string) *entry.Entry {
	evs := make([]entry.Evidence, 0, len(o.Evidence))
	for _, ce := range o.Evidence {
		who, role := whoFromSpeaker(ce.Speaker)
		ev := entry.Evidence{
			Source:  entry.SrcChat,
			Ref:     unitRef(item.Chat),
			Day:     item.Day,
			N:       ce.N,
			Speaker: strings.TrimSpace(ce.Speaker),
			Who:     who,
			Role:    role,
			Quote:   ce.Quote,
			Era:     entry.EraHistory, // stamp every history evidence row with EraHistory
			Chg:     o.Chg,
			Unc:     o.Unc,
		}
		evs = append(evs, ev)
	}
	e := &entry.Entry{
		ID:           historyEntryID(item, idx, o.Text),
		Facet:        mapFacet(o.Facet),
		Grain:        entry.Action,
		Type:         strings.TrimSpace(o.Type),
		Text:         strings.TrimSpace(o.Text),
		Situation:    strings.TrimSpace(o.Situation),
		Choice:       strings.TrimSpace(o.Choice),
		Rejected:     strings.TrimSpace(o.Rejected),
		Why:          strings.TrimSpace(o.Why),
		Exception:    strings.TrimSpace(o.Exception),
		Object:       strings.TrimSpace(o.Object),
		Pitfall:      strings.TrimSpace(o.Pitfall),
		Fix:          strings.TrimSpace(o.Fix),
		Person:       strings.TrimSpace(o.Person),
		Part:         strings.TrimSpace(o.Part),
		Inferred:     o.Inferred,
		ReportedOnly: o.Reported,
		Domain:       mapDomain(o.Domain),
		Sensitive:    strings.TrimSpace(o.Sensitive),
		Impact: entry.Impact{
			Moment: strings.TrimSpace(o.Impact.Moment),
			Action: strings.TrimSpace(o.Impact.Action),
			Object: strings.TrimSpace(o.Impact.Object),
		},
		Evidence:      evs,
		First:         item.Day,
		Last:          item.Day,
		Count:         0, // Count tracks live (non-history) sightings only.
		Status:        entry.Candidate,
		Origin:        entry.Behavior,
		OriginVersion: historyOriginVersion(promptVersion),
		Updated:       nowRFC,
	}
	if k := entry.EntryKind(strings.TrimSpace(o.Kind)); k.Valid() {
		e.Kind = k
	}
	if o.Vt != nil && (strings.TrimSpace(o.Vt.F) != "" || strings.TrimSpace(o.Vt.T) != "") {
		e.Vt = &entry.ValidTime{
			F: strings.TrimSpace(o.Vt.F),
			T: strings.TrimSpace(o.Vt.T),
			P: strings.TrimSpace(o.Vt.P),
			B: strings.TrimSpace(o.Vt.B),
		}
	}
	e.Qual = strings.TrimSpace(o.Qual)
	return e
}

// extractContractJSON extracts the outermost balanced JSON object from a model
// answer that may be wrapped in a ```json fence or surrounded by prose. It
// scans from the first '{' and respects JSON strings, escapes and nested
// braces (unlike a naive first-'{'/last-'}' slice, a '}' inside a string does
// not close the object). When no balanced object is found it returns the
// trimmed raw text so the caller's Unmarshal reports the failure.
func extractContractJSON(raw string) string {
	s := strings.TrimSpace(raw)
	// Strip a leading markdown code fence if present (```json ... ``` or ```).
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = strings.TrimSpace(s[nl+1:])
		}
		if strings.HasSuffix(s, "```") {
			s = strings.TrimSpace(s[:len(s)-3])
		}
	}
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return strings.TrimSpace(raw)
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1]
			}
		}
	}
	// No balanced object: fall back to the first-brace-to-last-brace slice.
	end := strings.LastIndexByte(s, '}')
	if end > start {
		return s[start : end+1]
	}
	return strings.TrimSpace(raw)
}

// parseContractObservations decodes the observations array leniently.
func parseContractObservations(raw string) ([]contractObsWire, int, error) {
	var head struct {
		Observations []json.RawMessage `json:"observations"`
	}
	if err := json.Unmarshal([]byte(extractContractJSON(raw)), &head); err != nil {
		return nil, 0, err
	}
	out := make([]contractObsWire, 0, len(head.Observations))
	for _, msg := range head.Observations {
		var o contractObsWire
		if err := json.Unmarshal(msg, &o); err != nil {
			// Skip one malformed observation; the raw answer stays archived.
			continue
		}
		out = append(out, o)
	}
	return out, len(head.Observations), nil
}

// historyOriginVersion labels a projected history entry with the prompt that actually
// produced the answer. Legacy replays without prompt metadata pass an empty string: the
// unknown prompt segment is omitted rather than stamping the current version. The ruleset
// has no per-answer archive field, so the binary's current ruleset remains the best
// available label for that suffix.
func historyOriginVersion(promptVersion string) string {
	promptVersion = strings.TrimSpace(promptVersion)
	if promptVersion == "" {
		return schema.Ruleset + "+history-h3"
	}
	return promptVersion + "@" + schema.Ruleset + "+history-h3"
}

// ProjectUnit parses one raw contract answer and builds the history entries using the
// current daily prompt version. Callers replaying an archived answer should use
// ProjectUnitWithPrompt with the answer's stored version instead.
func ProjectUnit(item QueueItem, rawAnswer, nowRFC string) (*UnitProjection, error) {
	return ProjectUnitWithPrompt(item, rawAnswer, nowRFC, schema.DailyPrompt)
}

// ProjectUnitWithPrompt is ProjectUnit with the answer's original prompt version. An
// empty promptVersion means the version is unknown and is omitted from OriginVersion.
// Non-real ctx observations (hypothetical/quote/test/joke/fiction) are counted and
// excluded from entries exactly as the daily pipeline filters them; the raw answer
// remains in the archive for audit.
func ProjectUnitWithPrompt(item QueueItem, rawAnswer, nowRFC, promptVersion string) (*UnitProjection, error) {
	obs, total, err := parseContractObservations(rawAnswer)
	if err != nil {
		return nil, err
	}
	p := &UnitProjection{
		Item:         item,
		AsOf:         asOfDay(nowRFC),
		RawAnswer:    rawAnswer,
		AnswerBytes:  len(rawAnswer),
		Observations: total,
		Entries:      []*entry.Entry{},
	}
	for i, o := range obs {
		if settle.IsNonRealContext(o.Ctx) {
			p.NonRealFiltered++
			continue
		}
		if strings.TrimSpace(o.Text) == "" && len(o.Evidence) == 0 {
			continue
		}
		p.Entries = append(p.Entries, projectObservation(item, i, o, nowRFC, promptVersion))
	}
	return p, nil
}

// resolveHistorySlot delegates deterministic slot inference to the shared
// settle.ResolveEntrySlot resolver so history-lane projection uses the exact
// same explicit slot: flag, Subject+Predicate, weak-alias narrowing, and
// Subject/Person ownership guards as curate.ResolveEntrySlot.
func resolveHistorySlot(e *entry.Entry) (string, settle.SlotSpec, bool) {
	res, ok := settle.ResolveEntrySlot(e)
	if !ok {
		return "", settle.SlotSpec{}, false
	}
	return res.Slot, res.Spec, true
}

// asOfDay extracts the YYYY-MM-DD settlement day from an RFC3339 timestamp or
// accepts a bare YYYY-MM-DD string.
func asOfDay(nowRFC string) string {
	s := strings.TrimSpace(nowRFC)
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return s[:10]
	}
	return s
}

// HistoryEntryToRecord projects one persisted/produced entry into a settle
// Record, copying the evidence and valid-time block so settlement never aliases
// the entry. It is the history-package counterpart of curate.EntryToSettleRecord.
//
// Intentional legacy valid-time reading: history-lane entries carry no
// post-hoc applicability corrections; claims wiring for history projection is
// tracked separately (listed in exit-audit not_seen).
func HistoryEntryToRecord(e *entry.Entry, slot string, spec settle.SlotSpec) settle.Record {
	val := settle.NormalizeValue(e.Target, nil)
	if strings.TrimSpace(val) == "" {
		val = settle.NormalizeValue(e.Text, nil)
	}
	return historyEntryToRecordWithValue(e, slot, val)
}

func historyEntryToRecord(e *entry.Entry, res settle.SlotResolution) settle.Record {
	val := strings.TrimSpace(res.Value)
	if val == "" {
		val = settle.NormalizeValue(e.Target, nil)
	}
	if strings.TrimSpace(val) == "" {
		val = settle.NormalizeValue(e.Text, nil)
	}
	return historyEntryToRecordWithValue(e, res.Slot, val)
}

func historyEntryToRecordWithValue(e *entry.Entry, slot, value string) settle.Record {
	rec := settle.Record{
		ID:    e.ID,
		Slot:  slot,
		Value: value,
		Kind:  e.Kind,
		Qual:  e.Qual,
		Evs:   append([]entry.Evidence(nil), e.Evidence...),
	}
	if e.Vt != nil {
		vt := *e.Vt
		rec.Vt = &vt
	}
	return rec
}

// populationSlotIndex caches resolved settle records per slot for a fixed
// existing population so multi-unit replays do not re-scan the entire store
// per unit.
type populationSlotIndex struct {
	bySlot map[string][]settle.Record
}

func indexPopulationBySlot(population []*entry.Entry) *populationSlotIndex {
	idx := &populationSlotIndex{bySlot: make(map[string][]settle.Record)}
	idx.appendEntries(population)
	return idx
}

func (idx *populationSlotIndex) appendEntries(entries []*entry.Entry) {
	if idx == nil || len(entries) == 0 {
		return
	}
	if idx.bySlot == nil {
		idx.bySlot = make(map[string][]settle.Record)
	}
	for _, e := range entries {
		res, ok := settle.ResolveEntrySlot(e)
		if !ok {
			continue
		}
		idx.bySlot[res.Slot] = append(idx.bySlot[res.Slot], historyEntryToRecord(e, res))
	}
}

// SettleUnitProjection runs the shared pure settler strictly for the slots
// touched by p.Entries, combining each touched slot's new records with any
// matching incumbents from population. Slots not referenced by p.Entries are
// skipped so per-unit settlement stays bounded regardless of population size.
// corrections is the shared corrections.jsonl log scoped by the settler itself.
// asOf is the deterministic settlement day (YYYY-MM-DD).
func SettleUnitProjection(p *UnitProjection, population []*entry.Entry, corrections []settle.CorrectionEvent, asOf string, aliases map[string]string) {
	if p == nil {
		return
	}
	type slotBucket struct {
		slot     string
		spec     settle.SlotSpec
		recs     []settle.Record
		unitRecs []settle.Record
	}
	buckets := map[string]*slotBucket{}
	var order []string
	for _, e := range p.Entries {
		res, ok := settle.ResolveEntrySlot(e)
		if !ok {
			continue
		}
		b, exists := buckets[res.Slot]
		if !exists {
			b = &slotBucket{slot: res.Slot, spec: res.Spec}
			buckets[res.Slot] = b
			order = append(order, res.Slot)
		}
		b.unitRecs = append(b.unitRecs, historyEntryToRecord(e, res))
	}
	if len(order) == 0 {
		p.SlotResults = []SlotSettlement{}
		return
	}
	for _, e := range population {
		res, ok := settle.ResolveEntrySlot(e)
		if !ok {
			continue
		}
		b, exists := buckets[res.Slot]
		if !exists {
			continue
		}
		b.recs = append(b.recs, historyEntryToRecord(e, res))
	}
	sort.Strings(order)
	p.SlotResults = make([]SlotSettlement, 0, len(order))
	for _, slot := range order {
		b := buckets[slot]
		recs := append(b.recs, b.unitRecs...)
		d := settle.Settle(settle.Input{
			Slot:          slot,
			Spec:          b.spec,
			Records:       recs,
			Corrections:   corrections,
			AsOf:          asOf,
			EntityAliases: aliases,
		})
		p.SlotResults = append(p.SlotResults, SlotSettlement{
			Slot:     slot,
			Core:     b.spec.IsCore(),
			Spec:     b.spec,
			Records:  recs,
			Decision: d,
		})
	}
}

func settleUnitProjectionWithIndex(p *UnitProjection, popIdx *populationSlotIndex, corrections []settle.CorrectionEvent, asOf string, aliases map[string]string) {
	if p == nil {
		return
	}
	type slotBucket struct {
		slot     string
		spec     settle.SlotSpec
		unitRecs []settle.Record
	}
	buckets := map[string]*slotBucket{}
	var order []string
	for _, e := range p.Entries {
		res, ok := settle.ResolveEntrySlot(e)
		if !ok {
			continue
		}
		b, exists := buckets[res.Slot]
		if !exists {
			b = &slotBucket{slot: res.Slot, spec: res.Spec}
			buckets[res.Slot] = b
			order = append(order, res.Slot)
		}
		b.unitRecs = append(b.unitRecs, historyEntryToRecord(e, res))
	}
	if len(order) == 0 {
		p.SlotResults = []SlotSettlement{}
		return
	}
	sort.Strings(order)
	p.SlotResults = make([]SlotSettlement, 0, len(order))
	for _, slot := range order {
		b := buckets[slot]
		var popRecs []settle.Record
		if popIdx != nil {
			popRecs = popIdx.bySlot[slot]
		}
		recs := make([]settle.Record, 0, len(popRecs)+len(b.unitRecs))
		recs = append(recs, popRecs...)
		recs = append(recs, b.unitRecs...)
		d := settle.Settle(settle.Input{
			Slot:          slot,
			Spec:          b.spec,
			Records:       recs,
			Corrections:   corrections,
			AsOf:          asOf,
			EntityAliases: aliases,
		})
		p.SlotResults = append(p.SlotResults, SlotSettlement{
			Slot:     slot,
			Core:     b.spec.IsCore(),
			Spec:     b.spec,
			Records:  recs,
			Decision: d,
		})
	}
}
