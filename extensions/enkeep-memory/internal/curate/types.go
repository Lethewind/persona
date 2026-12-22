package curate

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// The open type tables (design 5.2, 5.4): each facet's types grow from the user's own data. The starter pack, chosen
// by the first-run answer (work, life or both), is only a hint to the model; a type the model proposes joins the
// table once it has been seen twice; the user may rename and merge types. No pack names anything that holds for one
// user only. ⑤'s relation types are the graph's (internal/graph packs, learned there).

// Origins of a type.
const (
	typeSeed     = "seed"     // the starter pack
	typeModel    = "model"    // proposed by the model and seen ≥2 times
	typeProposed = "proposed" // proposed once: not in the table yet
	typeUser     = "user"     // the user named it
	minTypeSeen  = 2
)

// typePack is a starter pack in one language: facet → work types and life types.
type typePack map[entry.Facet][2][]string

var typePacks = map[string]typePack{
	"zh": {
		entry.Interaction: {{"请示", "汇报", "派活", "打扰时机", "格式和语气", "纠正方式"}, {"提醒", "日常问答", "格式和语气"}},
		entry.Tools:       {{"机器", "工具", "运行环境", "模型", "网关", "服务"}, {"设备", "应用", "账号和服务"}},
		entry.Judgement:   {{"技术选型", "范围取舍", "优先级", "风险取舍", "质量和速度", "找谁做"}, {"花钱", "时间安排", "取舍偏好"}},
		entry.Workflow:    {{"排查问题", "评审", "调研", "写文档", "安排协作", "发布上线"}, {"出行安排", "日常事务", "采购"}},
		entry.People:      {{"角色", "职责", "合作方式", "回应快慢", "说话风格", "靠不靠谱"}, {"角色", "相处方式", "说话风格"}},
		entry.Persona:     {{"角色", "职责", "能力", "处境", "在做的事", "目标", "看重什么", "沟通偏好"}, {"生活偏好", "看法", "目标", "看重什么"}},
	},
	"en": {
		entry.Interaction: {{"asking", "reporting", "delegating", "when to interrupt", "format and tone", "corrections"}, {"reminders", "everyday questions", "format and tone"}},
		entry.Tools:       {{"machine", "tool", "runtime", "model", "gateway", "service"}, {"device", "app", "account and service"}},
		entry.Judgement:   {{"technology choice", "scope", "priority", "risk", "quality vs speed", "who does it"}, {"spending", "scheduling", "trade-offs"}},
		entry.Workflow:    {{"troubleshooting", "review", "research", "writing", "coordinating", "release"}, {"travel", "errands", "purchases"}},
		entry.People:      {{"role", "responsibility", "collaboration", "responsiveness", "style", "reliability"}, {"role", "how to get along", "style"}},
		entry.Persona:     {{"role", "responsibilities", "abilities", "situation", "current work", "goals", "values", "communication"}, {"preferences", "views", "goals", "values"}},
	},
}

// pack is the starter types of a facet for the first-run answer ("" or both: both halves) and the language.
func pack(f entry.Facet, use, lang string) []string {
	p := typePacks["en"]
	if strings.HasPrefix(lang, "zh") {
		p = typePacks["zh"]
	}
	var out []string
	for i, half := range p[f] {
		if use == entry.Work && i == 1 || use == entry.Life && i == 0 {
			continue
		}
		for _, t := range half {
			if !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	return out
}

// seedTypes starts the tables of the facets that have none from the starter packs.
func (c *Curator) seedTypes() {
	s := c.St.S
	use := ""
	if s.Onboarding != nil {
		use = s.Onboarding.Use
	}
	for _, f := range entry.Facets {
		if f == entry.World || len(s.Types[f]) > 0 {
			continue
		}
		for _, t := range pack(f, use, c.language()) {
			s.Types[f] = append(s.Types[f], entry.TypeDef{Name: t, Origin: typeSeed})
		}
	}
}

// inTable says whether a type definition is in the table: a seed, the user's, or the model's seen twice; not one
// renamed or merged away.
func inTable(t entry.TypeDef) bool {
	return t.Renamed == "" && (t.Origin != typeProposed || t.Seen >= minTypeSeen)
}

// typeNames lists the facet's table for the model.
func (c *Curator) typeNames(f entry.Facet) []string {
	out := []string{}
	for _, t := range c.St.S.Types[f] {
		if inTable(t) {
			out = append(out, t.Name)
		}
	}
	return out
}

// resolveType follows renames and merges to the name in use.
func resolveType(s *store.State, f entry.Facet, name string) string {
	for i := 0; i < 8; i++ {
		j := slices.IndexFunc(s.Types[f], func(t entry.TypeDef) bool { return norm.Q(t.Name) == norm.Q(name) })
		if j < 0 || s.Types[f][j].Renamed == "" {
			return name
		}
		name = s.Types[f][j].Renamed
	}
	return name
}

// noteType counts one use of a type by a class the consolidation made: a new name is proposed, and joins the table
// at its second use.
func (c *Curator) noteType(f entry.Facet, name string) {
	name = strings.TrimSpace(name)
	if name == "" || f == entry.World {
		return
	}
	s := c.St.S
	i := slices.IndexFunc(s.Types[f], func(t entry.TypeDef) bool { return norm.Q(t.Name) == norm.Q(name) })
	if i < 0 {
		s.Types[f] = append(s.Types[f], entry.TypeDef{Name: name, Origin: typeProposed, Seen: 1})
		return
	}
	t := &s.Types[f][i]
	t.Seen++
	if t.Origin == typeProposed && t.Seen >= minTypeSeen {
		t.Origin = typeModel
	}
}

// learnTypes counts the types the action entries carry too (the daily extraction proposes them), once per entry, so
// a type the extraction keeps using joins the table.
func (c *Curator) learnTypes(run *store.Run) {
	s := c.St.S
	seen := map[entry.Facet]map[string]int{}
	for _, e := range s.Entries {
		if e.Type == "" || e.Facet == entry.World || !e.Live() {
			continue
		}
		if seen[e.Facet] == nil {
			seen[e.Facet] = map[string]int{}
		}
		seen[e.Facet][resolveType(s, e.Facet, e.Type)]++
	}
	for f, byName := range seen {
		for _, name := range sortedKeys(byName) {
			i := slices.IndexFunc(s.Types[f], func(t entry.TypeDef) bool { return norm.Q(t.Name) == norm.Q(name) })
			if i < 0 {
				s.Types[f] = append(s.Types[f], entry.TypeDef{Name: name, Origin: typeProposed})
				i = len(s.Types[f]) - 1
			}
			t := &s.Types[f][i]
			t.Seen = max(t.Seen, byName[name])
			if t.Origin == typeProposed && t.Seen >= minTypeSeen {
				t.Origin = typeModel
				run.Counts["types_learned"]++
			}
		}
	}
}

// RenameType is the user renaming a type (or merging it into another, when the new name is one already): the
// entries of the old type take the new one, and the old one is kept, pointing at it.
func (c *Curator) RenameType(f entry.Facet, from, to string) error {
	s := c.St.S
	from, to = strings.TrimSpace(from), strings.TrimSpace(to)
	if from == "" || to == "" || norm.Q(from) == norm.Q(to) {
		return fmt.Errorf("rename %q to %q: nothing to do", from, to)
	}
	i := slices.IndexFunc(s.Types[f], func(t entry.TypeDef) bool { return norm.Q(t.Name) == norm.Q(from) })
	if i < 0 {
		return fmt.Errorf("no type %q in %s", from, f)
	}
	seen := s.Types[f][i].Seen
	s.Types[f][i].Renamed = to
	if j := slices.IndexFunc(s.Types[f], func(t entry.TypeDef) bool { return norm.Q(t.Name) == norm.Q(to) }); j >= 0 {
		s.Types[f][j].Seen += seen
		s.Types[f][j].Origin, s.Types[f][j].Renamed = typeUser, ""
	} else {
		s.Types[f] = append(s.Types[f], entry.TypeDef{Name: to, Origin: typeUser, Seen: seen})
	}
	s.InvalidateTypeRenameCache()
	for _, id := range sortedKeys(s.Entries) {
		e := s.Entries[id]
		if e.Facet == f && norm.Q(e.Type) == norm.Q(from) {
			e = c.mutateEntry(id)
			now := c.stamp()
			e.Type, e.Updated = to, now
			c.commitPatchAt(entry.EvUser, e, "", "type", "", now, &entry.EventPatch{
				Type: entry.StrPtr(to),
			})
		}
	}
	return nil
}

// MergeTypes is the user saying several types are one: each is renamed into the first.
func (c *Curator) MergeTypes(f entry.Facet, into string, from ...string) error {
	for _, x := range from {
		if err := c.RenameType(f, x, into); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Daily extraction schema v2: optional
// structured fields on daily observations — kind / vt / qual / ctx / chg / unc —
// plus the deterministic recording-unit lexicon injection.
//
// Every new wire field is optional. Parsing is tolerant by construction: an
// unknown enum value normalizes to the empty/safe default and a malformed item
// never fails the whole answer batch, so old model answers and already-cached
// raw answers (which lack every field) deserialize and ingest exactly as before.
// The new fields are projected onto entry.Entry / entry.Evidence only after the
// existing observation checks pass; the settle_v2 wiring is untouched.
// ---------------------------------------------------------------------------

// Context tags. Only the five
// non-real tags are hard-filtered before an Entry is written; "real" and an
// absent/invalid tag default to the real context.
const (
	extractCtxReal         = "real"
	extractCtxHypothetical = "hypothetical"
	extractCtxQuote        = "quote"
	extractCtxTest         = "test"
	extractCtxJoke         = "joke"
	extractCtxFiction      = "fiction"
)

// DefaultRecordingLexiconBytes is the hard budget for the recording-only entity
// lexicon block injected into the daily extraction user message.
const DefaultRecordingLexiconBytes = 1024

// recordingLexSeparator joins lexicon terms; the Chinese enumeration comma is
// three UTF-8 bytes and keeps the block readable for ASR correction.
const recordingLexSeparator = "、"

// extractVTWire is the wire shape of an observation's optional vt block; its JSON
// tags mirror entry.ValidTime exactly (f/t bounds, p precision, b basis).
type extractVTWire struct {
	F string `json:"f,omitempty"`
	T string `json:"t,omitempty"`
	P string `json:"p,omitempty"`
	B string `json:"b,omitempty"`
}

// extractObsV2Wire is the optional v2 envelope of one daily observation.
type extractObsV2Wire struct {
	Kind string         `json:"kind"`
	Vt   *extractVTWire `json:"vt"`
	Qual string         `json:"qual"`
	Ctx  string         `json:"ctx"`
	Chg  bool           `json:"chg"`
	Unc  bool           `json:"unc"`
}

// extractObsNorm is the validated, normalized v2 view aligned to one
// schema.Observation index. Zero values mean "not annotated / legacy behavior".
type extractObsNorm struct {
	Kind    entry.EntryKind  // one of the six envelope kinds; "" when absent/invalid
	Vt      *entry.ValidTime // nil when no usable time block
	Qual    string           // caliber qualifier, kept verbatim apart from outer trim
	Ctx     string           // normalized ctx token ("" = absent/invalid -> real default)
	NonReal bool             // Ctx is one of hypothetical|quote|test|joke|fiction
	Chg     bool             // the line explicitly frames a change A -> B
	Unc     bool             // a proper name/number in the value is transcription-uncertain
}

// parseExtractV2Observations extracts the optional v2 fields from a raw daily
// answer, aligned by index with schema.DailyOutput.Observations (n is that
// slice's length). It never returns an error: observations are decoded one by
// one from raw messages so a single malformed item cannot sink the batch.
func parseExtractV2Observations(text string, n int) []extractObsNorm {
	out := make([]extractObsNorm, n)
	var raw struct {
		Observations []json.RawMessage `json:"observations"`
	}
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return out
	}
	for i, msg := range raw.Observations {
		if i >= n {
			break
		}
		out[i] = normalizeExtractObs(msg)
	}
	return out
}

// normalizeExtractObs decodes one observation's v2 envelope with a lenient
// fallback for type-mismatched fields (e.g. "chg": "yes").
func normalizeExtractObs(msg json.RawMessage) extractObsNorm {
	var w extractObsV2Wire
	if err := json.Unmarshal(msg, &w); err != nil {
		return lenientExtractObs(msg)
	}
	ctx := normalizeExtractCtx(w.Ctx)
	return extractObsNorm{
		Kind:    normalizeExtractKind(w.Kind),
		Vt:      normalizeExtractVT(w.Vt),
		Qual:    strings.TrimSpace(w.Qual),
		Ctx:     ctx,
		NonReal: ctxNonReal(ctx),
		Chg:     w.Chg,
		Unc:     w.Unc,
	}
}

// lenientExtractObs best-effort reads the v2 fields from a loosely typed object
// when the strict struct decode failed.
func lenientExtractObs(msg json.RawMessage) extractObsNorm {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(msg, &m); err != nil {
		return extractObsNorm{}
	}
	var n extractObsNorm
	if raw, ok := m["kind"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			n.Kind = normalizeExtractKind(s)
		}
	}
	if raw, ok := m["qual"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			n.Qual = strings.TrimSpace(s)
		}
	}
	if raw, ok := m["ctx"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			n.Ctx = normalizeExtractCtx(s)
			n.NonReal = ctxNonReal(n.Ctx)
		}
	}
	if raw, ok := m["chg"]; ok {
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			n.Chg = b
		}
	}
	if raw, ok := m["unc"]; ok {
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			n.Unc = b
		}
	}
	if raw, ok := m["vt"]; ok {
		var vt extractVTWire
		if json.Unmarshal(raw, &vt) == nil {
			n.Vt = normalizeExtractVT(&vt)
		}
	}
	return n
}

// normalizeExtractKind maps a wire kind to the locked six-kind enum; anything
// else (including the legacy fact-subtype words) degrades to empty.
func normalizeExtractKind(s string) entry.EntryKind {
	k := entry.EntryKind(strings.ToLower(strings.TrimSpace(s)))
	if k.Valid() {
		return k
	}
	return ""
}

// normalizeExtractCtx lowercases/trims the context tag and accepts only the six
// locked tokens; an absent or invalid value becomes "" which the filter treats
// as the real default (fail open for ingestion, preserving legacy behavior).
func normalizeExtractCtx(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case extractCtxReal, extractCtxHypothetical, extractCtxQuote, extractCtxTest, extractCtxJoke, extractCtxFiction:
		return strings.ToLower(strings.TrimSpace(s))
	default:
		return ""
	}
}

// ctxNonReal reports whether a normalized context token is one of the five
// non-real contexts that must never become an Entry.
func ctxNonReal(ctx string) bool {
	switch ctx {
	case extractCtxHypothetical, extractCtxQuote, extractCtxTest, extractCtxJoke, extractCtxFiction:
		return true
	default:
		return false
	}
}

// normalizeExtractVT validates and canonicalizes the time block. Malformed date
// bounds are dropped individually; an invalid precision is inferred from the
// finest surviving bound; an invalid basis is dropped. A block with no usable
// content returns nil so the entry keeps Vt unset (legacy serialization).
func normalizeExtractVT(v *extractVTWire) *entry.ValidTime {
	if v == nil {
		return nil
	}
	out := &entry.ValidTime{}
	f, fp := normalizeVTBound(v.F)
	t, tp := normalizeVTBound(v.T)
	out.F, out.T = f, t
	out.P = normalizeVTPrec(v.P, fp, tp)
	out.B = normalizeVTBasis(v.B)
	if out.F == "" && out.T == "" && out.P == "" && out.B == "" {
		return nil
	}
	return out
}

// normalizeVTBound accepts exactly YYYY, YYYY-MM or YYYY-MM-DD with a real
// calendar date and returns the canonical string plus its precision.
func normalizeVTBound(s string) (string, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	layouts := []struct {
		layout    string
		precision string
	}{
		{"2006-01-02", entry.VTPrecDay},
		{"2006-01", entry.VTPrecMonth},
		{"2006", entry.VTPrecYear},
	}
	for _, l := range layouts {
		if len(s) == len(l.layout) {
			if _, err := time.Parse(l.layout, s); err == nil {
				return s, l.precision
			}
		}
	}
	return "", ""
}

// normalizeVTPrec validates the precision enum; on an invalid/empty explicit
// value it infers the precision from the finest bound present.
func normalizeVTPrec(p string, boundPrec ...string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case entry.VTPrecDay, entry.VTPrecMonth, entry.VTPrecYear, entry.VTPrecUnknown:
		return strings.ToLower(strings.TrimSpace(p))
	}
	for _, want := range []string{entry.VTPrecDay, entry.VTPrecMonth, entry.VTPrecYear} {
		if slices.Contains(boundPrec, want) {
			return want
		}
	}
	return ""
}

// normalizeVTBasis validates the time-basis enum.
func normalizeVTBasis(b string) string {
	switch strings.ToLower(strings.TrimSpace(b)) {
	case entry.VTBasisStated, entry.VTBasisEvent, entry.VTBasisCalendar, entry.VTBasisObserved:
		return strings.ToLower(strings.TrimSpace(b))
	default:
		return ""
	}
}

// applyExtractV2 projects the normalized v2 envelope onto a checked entry and
// stamps the observation-level chg/unc flags onto every evidence row the entry
// carries. It is a pure field projection: empty normalized values leave the
// legacy entry and its evidence untouched, so old answers have zero regression.
func applyExtractV2(e *entry.Entry, nv extractObsNorm) {
	if e == nil {
		return
	}
	if nv.Kind != "" {
		e.Kind = nv.Kind
	}
	if nv.Vt != nil {
		e.Vt = nv.Vt
	}
	if nv.Qual != "" {
		e.Qual = nv.Qual
	}
	for i := range e.Evidence {
		e.Evidence[i].Chg = nv.Chg
		e.Evidence[i].Unc = nv.Unc
	}
}

// recordingLexTerm is one candidate lexicon surface with its deterministic
// importance weight (higher first).
type recordingLexTerm struct {
	text   string
	weight int
}

// buildRecordingLexicon builds the deterministic recording-unit entity lexicon
// block from the persisted state: contact names and aliases (ranked by the
// contact's computed Score, falling back to total dealing ties) and known
// project names/aliases (ranked by how many entries reference the project).
// Terms are de-duplicated by normalized key and sorted by (weight desc, text
// asc), then packed as WHOLE terms in priority order: a term is appended only
// when it together with its leading separator fits budgetBytes, and packing
// stops at the first term that does not fit. The output therefore never
// contains a truncated half name that could mislead ASR proper-noun correction;
// it is always valid UTF-8 and never exceeds the budget. Only in the degenerate
// case where the first (highest-priority) term alone exceeds the budget and
// nothing was packed does a rune-boundary prefix fallback keep the block
// non-empty and UTF-8 legal (with the production 1024-byte budget and the
// per-term rune cap this never triggers). A non-positive budget defaults to
// DefaultRecordingLexiconBytes (1024). The function is pure over the given
// state and never invokes a model or touches the network.
func buildRecordingLexicon(st *store.State, budgetBytes int) string {
	if budgetBytes <= 0 {
		budgetBytes = DefaultRecordingLexiconBytes
	}
	terms := collectRecordingLexTerms(st)
	if len(terms) == 0 {
		return ""
	}
	var b strings.Builder
	used := 0
	for _, t := range terms {
		termBytes := len(t.text)
		need := termBytes
		if b.Len() > 0 {
			need += len(recordingLexSeparator)
		}
		if used+need > budgetBytes {
			// Stop at the first term that cannot fit whole: later terms have
			// lower priority and the budget is exhausted for this ordering.
			break
		}
		if b.Len() > 0 {
			b.WriteString(recordingLexSeparator)
			used += len(recordingLexSeparator)
		}
		b.WriteString(t.text)
		used += termBytes
	}
	if out := b.String(); out != "" {
		return out
	}
	// Degenerate fallback: the first term alone is larger than the budget.
	return truncateUTF8AtBytes(terms[0].text, budgetBytes)
}

// recordingLexNormFn is norm.Q in production; tests replace it to assert normalization call counts.
var recordingLexNormFn = norm.Q

// collectRecordingLexTerms gathers, de-duplicates and deterministically orders
// the lexicon candidates. Each live entry in st.Entries and each project term
// (name, >=2-rune ID, alias) is normalized at most once by inverting the
// project-vs-entry scan from O(|Projects|*|Entries|*|needles|) to
// O(|Entries| + |Projects|*|needles|) normalizations.
func collectRecordingLexTerms(st *store.State) []recordingLexTerm {
	if st == nil {
		return nil
	}
	byKey := map[string]*recordingLexTerm{}
	addWithKey := func(text, key string, weight int) {
		if text == "" || utf8.RuneCountInString(text) > maxRecordingLexRunes {
			return
		}
		if key == "" {
			key = strings.ToLower(text)
		}
		if t, ok := byKey[key]; ok {
			if weight > t.weight {
				t.weight = weight
			}
			return
		}
		if weight <= 0 {
			weight = 1
		}
		byKey[key] = &recordingLexTerm{text: text, weight: weight}
	}
	addContact := func(raw string, weight int) {
		text := strings.TrimSpace(raw)
		if text == "" || utf8.RuneCountInString(text) > maxRecordingLexRunes {
			return
		}
		addWithKey(text, recordingLexNormFn(text), weight)
	}
	// Contacts: the focus roster / address book with names and bound aliases.
	for _, id := range sortedKeys(st.Contacts) {
		c := st.Contacts[id]
		if c == nil {
			continue
		}
		w := c.Score
		if w <= 0 {
			for _, n := range c.Ties {
				w += n
			}
		}
		addContact(c.Name, w)
		for _, alias := range c.Aliases {
			addContact(alias, w)
		}
	}
	// Projects: score all KB projects in a single inverted pass over live entries.
	if st.Exits != nil && len(st.Exits.Projects) > 0 {
		prep, weights := scoreRecordingProjects(st, st.Exits.Projects)
		for i := range prep {
			w := weights[i]
			addWithKey(prep[i].name, prep[i].qName, w)
			for _, al := range prep[i].aliases {
				addWithKey(al.text, al.key, w)
			}
		}
	}
	terms := make([]recordingLexTerm, 0, len(byKey))
	for _, t := range byKey {
		terms = append(terms, *t)
	}
	slices.SortFunc(terms, func(a, b recordingLexTerm) int {
		if a.weight != b.weight {
			return b.weight - a.weight
		}
		return strings.Compare(a.text, b.text)
	})
	return terms
}

// maxRecordingLexRunes bounds a single lexicon surface: a "name" longer than
// this is a sentence fragment, not an entity alias.
const maxRecordingLexRunes = 40

type preparedRecordingSurface struct {
	text string
	key  string
}

type preparedRecordingProject struct {
	name    string
	qName   string
	aliases []preparedRecordingSurface
	needles []string
}

// scoreRecordingProjects normalizes every project term once and scans st.Entries once
// (inverted outer loop), scoring each project by how many live entries reference its
// name, >=2-rune ID, or aliases.
func scoreRecordingProjects(st *store.State, projects []entry.KBProject) ([]preparedRecordingProject, []int) {
	prep := make([]preparedRecordingProject, len(projects))
	weights := make([]int, len(projects))
	hasNeedles := false
	for i, p := range projects {
		weights[i] = 1
		seen := make(map[string]struct{}, 2+len(p.Aliases))
		addNeedle := func(q string) {
			if q == "" {
				return
			}
			if _, ok := seen[q]; ok {
				return
			}
			seen[q] = struct{}{}
			prep[i].needles = append(prep[i].needles, q)
			hasNeedles = true
		}
		if name := strings.TrimSpace(p.Name); name != "" {
			prep[i].name = name
			prep[i].qName = recordingLexNormFn(name)
			addNeedle(prep[i].qName)
		}
		if id := strings.TrimSpace(p.ID); utf8.RuneCountInString(id) >= 2 {
			addNeedle(recordingLexNormFn(id))
		}
		for _, raw := range p.Aliases {
			alias := strings.TrimSpace(raw)
			if alias == "" {
				continue
			}
			qAlias := recordingLexNormFn(alias)
			addNeedle(qAlias)
			prep[i].aliases = append(prep[i].aliases, preparedRecordingSurface{text: alias, key: qAlias})
		}
	}
	if !hasNeedles || st == nil || len(st.Entries) == 0 {
		return prep, weights
	}
	for _, e := range st.Entries {
		if e == nil || e.Deleted {
			continue
		}
		var blob strings.Builder
		blob.WriteString(e.Object)
		blob.WriteByte('\n')
		blob.WriteString(e.Subject)
		blob.WriteByte('\n')
		blob.WriteString(e.Target)
		blob.WriteByte('\n')
		blob.WriteString(e.Person)
		for _, sc := range e.Scopes {
			blob.WriteByte('\n')
			blob.WriteString(sc.Name)
		}
		q := recordingLexNormFn(blob.String())
		if q == "" {
			continue
		}
		for i := range prep {
			for _, qn := range prep[i].needles {
				if strings.Contains(q, qn) {
					weights[i]++
					break
				}
			}
		}
	}
	return prep, weights
}

// truncateUTF8AtBytes returns s cut to at most max bytes, backing off any
// incomplete UTF-8 rune at the cut so the result is always valid UTF-8.
func truncateUTF8AtBytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	cut := s[:max]
	for len(cut) > 0 {
		r, size := utf8.DecodeLastRuneInString(cut)
		if r == utf8.RuneError && size == 1 {
			cut = cut[:len(cut)-1]
			continue
		}
		break
	}
	return cut
}

// dailyInputWithLexicon wraps DailyInput with the recording-only lexicon block.
// Like dailyInputWithLedger it adds one omitempty JSON field; non-recording
// units never construct it, so their request JSON is unchanged.
type dailyInputWithLexicon struct {
	schema.DailyInput
	RecordingLexicon string `json:"recording_lexicon,omitempty"`
}

// dailyInputWithLedgerLexicon carries both the ledger digest and the recording
// lexicon when a recording unit also has active ledger rules.
type dailyInputWithLedgerLexicon struct {
	schema.DailyInput
	LedgerDigest     string `json:"ledger_digest,omitempty"`
	RecordingLexicon string `json:"recording_lexicon,omitempty"`
}
