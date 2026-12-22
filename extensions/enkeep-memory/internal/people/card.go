package people

// Cards (design 5.7, ⑤′): one card per person entry, or per group of entries the user merged. A card is a portrait,
// not a pile of single facts: the card pass (curate/cards.go) folds the person's action entries into a few class
// lines per part, and this file assembles what the page, the exits and the knowledge base read:
//
//  1. facts: role, what they are responsible for, their relation to the user, the projects they are in;
//  2. how they work with the user: what they deal with each other about, who reaches out, how fast each answers
//     (counted from the direct chats, Rhythm), where they tend to disagree;
//  3. what the user said about them, in the user's words, with where it was said;
//  4. inferred profile and judgements (way of working, way of speaking, tendencies, reliability…): always labelled
//     inferred, with the evidence count; "few" when it rests on little, "reported only" when only others said it;
//  5. promises either way: what they promised the user, what the user promised them, due or possibly overdue.
//
// When there is little to go on the card is mostly facts and has few inferred lines: that is the right result.

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
)

// PartAdvice is a card's one tip on how to communicate with the person: the only card text meant for an outward
// exit (E). It carries no evaluation and no quote; it is model-made, so it is marked Inferred and follows K15.
const PartAdvice = "advice"

// PartPortraitSummary is a card's 2–4 sentence comprehensive portrait summary (v0.5), always marked
// "for reference only" and gated by K15.
const PartPortraitSummary = "portrait_summary"

// Flags of card lines.
const (
	FlagCard     = "card"           // made by the card pass (not merged by the generic weekly merge)
	FlagConflict = "card_conflict:" // shown side by side with that line: newer evidence disagrees
)

// FewEvidence: a line resting on fewer occurrences than this says "few (N)".
const FewEvidence = 3

// Sections of a card, in display order.
const (
	SecFacts       = "facts"
	SecCollab      = "collaboration"
	SecUserEval    = "user_eval"
	SecInferred    = "inferred"
	SecCommitments = "commitments"
)

// Sections in display order.
var Sections = []string{SecFacts, SecCollab, SecUserEval, SecInferred, SecCommitments}

// collabDims are the dimensions of the "how they work with the user" part. Other dimensions are open: facts go to
// the facts part, inferred lines to the inferred part.
var collabDims = []string{"collaboration", "initiation", "responsiveness", "disagreement", "dealings", "communication"}

// FactDims and InferredDims are the generic dimensions the card pass offers the model (it may name others): none is
// tied to work; work dimensions appear only when there is work content.
var (
	FactDims     = []string{"role", "responsibility", "relation", "projects", "background", "shared_focus", "interests"}
	CollabDims   = collabDims
	InferredDims = []string{
		"communication_style",
		"thinking_style",
		"decision_style",
		"cares_about",
		"how_to_collaborate",
		"reliability",
		"style",
		"tendency",
		"working_style",
		"overall",
	}
	// DeepInferredDims are the v0.5 deep portrait dimensions (always labelled "for reference only" with evidence counts).
	DeepInferredDims = []string{
		"communication_style",
		"thinking_style",
		"decision_style",
		"cares_about",
		"how_to_collaborate",
		"reliability",
	}
)

// SectionOf is the part of the card an entry goes in.
func SectionOf(e *entry.Entry) string {
	switch {
	case e.Commitment != nil || e.Part == entry.PartCommitment:
		return SecCommitments
	case e.Part == entry.PartUserEval:
		return SecUserEval
	case slices.Contains(collabDims, strings.ToLower(strings.TrimSpace(e.Type))):
		return SecCollab
	case e.Part == entry.PartInferred || e.Inferred:
		return SecInferred
	}
	return SecFacts
}

// Quote is one original line a card line rests on, with where it was said.
type Quote struct {
	Text        string `json:"text"`
	Ref         string `json:"ref"`
	Day         string `json:"day"`
	N           int    `json:"n,omitempty"`
	Who         string `json:"who,omitempty"`          // self | person:<id> | ""
	SpeakerName string `json:"speaker_name,omitempty"` // resolved speaker name for reported attribution
	Reported    bool   `json:"reported,omitempty"`
}

// Line is one line of a card.
type Line struct {
	ID           string            `json:"id"`
	Section      string            `json:"section"`
	Part         string            `json:"part"`
	Dim          string            `json:"dim,omitempty"`
	Grain        string            `json:"grain"`
	Text         string            `json:"text"`
	Evidence     int               `json:"evidence"`              // occurrences (one per unit and day)
	Reported     int               `json:"reported"`              // evidence lines said by others about them
	ReportedBy   []string          `json:"reported_by,omitempty"` // distinct resolved speaker names for reported mentions
	Lines        int               `json:"lines"`                 // evidence lines in all
	Few          bool              `json:"few,omitempty"`         // fewer than FewEvidence occurrences
	ReportedOnly bool              `json:"reported_only,omitempty"`
	Inferred     bool              `json:"inferred,omitempty"`
	UserEdited   bool              `json:"user_edited,omitempty"`
	Pending      bool              `json:"pending,omitempty"` // an action not folded into a line yet
	Conflicts    []string          `json:"conflicts,omitempty"`
	Sensitive    string            `json:"sensitive,omitempty"`
	First        string            `json:"first,omitempty"`
	Last         string            `json:"last,omitempty"`
	ValidFrom    string            `json:"valid_from,omitempty"`
	ValidTo      string            `json:"valid_to,omitempty"`
	Quotes       []Quote           `json:"quotes,omitempty"`
	Commitment   *entry.Commitment `json:"commitment,omitempty"`
	Direction    string            `json:"direction,omitempty"` // they_owe | user_owes
	DueSoon      bool              `json:"due_soon,omitempty"`
	Overdue      bool              `json:"possibly_overdue,omitempty"`
}

// Card is one person's card (or one merged group's).
type Card struct {
	Person            string   `json:"person"`                     // the card's key: the first person entry of a merge
	Persons           []string `json:"persons"`                    // every person entry it covers
	Merge             string   `json:"merge,omitempty"`            // the plugin-side merge id, when several
	Name              string   `json:"name"`                       // display name
	Aliases           []string `json:"aliases,omitempty"`          // bound aliases aggregated into this card
	PortraitTier      string   `json:"portrait_tier,omitempty"`    // focus | standard | normal | excluded
	LocalOnly         bool     `json:"local_only,omitempty"`       // plugin-local contact without a KB person yet
	PortraitSummary   string   `json:"portrait_summary,omitempty"` // 2–4 sentence summary marked "for reference only"
	PortraitSummaryID string   `json:"portrait_summary_id,omitempty"`
	// PortraitSummarySuppressed marks that a cached synthesized PortraitSummary
	// was omitted by claims_read=on synthesis filtering so BuildPortraitSummary
	// does not silently regenerate a fallback summary.
	PortraitSummarySuppressed bool              `json:"-"`
	Contact                   *entry.Contact    `json:"contact,omitempty"` // dealings, summed over the persons
	Rhythm                    *Rhythm           `json:"rhythm,omitempty"`
	Parts                     map[string][]Line `json:"parts"`
	Advice                    string            `json:"advice,omitempty"` // how to communicate with them: tips only, no evaluation
	AdviceID                  string            `json:"advice_id,omitempty"`
	Actions                   int               `json:"actions"` // action entries about them (the evidence before folding)
	Pending                   int               `json:"pending"` // actions not folded yet
	Hidden                    int               `json:"hidden"`  // lines left out by a switch (K13 category off, K15 off)
}

// Count is the number of lines in a part.
func (c *Card) Count(sec string) int { return len(c.Parts[sec]) }

// ClaimsFilterAudit records count- and ID-only telemetry (never raw entry
// text) for entries excluded from person summary cards under claims_read=on.
type ClaimsFilterAudit struct {
	Total       int            `json:"total,omitempty"`
	ByReason    map[string]int `json:"by_reason,omitempty"`
	ExcludedIDs []string       `json:"excluded_ids,omitempty"`
	seen        map[string]bool
}

// Record logs one excluded entry ID under reason, deduplicating by entry ID so
// repeated card builds never double-count the same backing entry.
func (a *ClaimsFilterAudit) Record(reason, id string) {
	if a == nil {
		return
	}
	id = strings.TrimSpace(id)
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "excluded"
	}
	if a.seen == nil {
		a.seen = map[string]bool{}
	}
	if id != "" {
		if a.seen[id] {
			return
		}
		a.seen[id] = true
		a.ExcludedIDs = append(a.ExcludedIDs, id)
	}
	if a.ByReason == nil {
		a.ByReason = map[string]int{}
	}
	a.ByReason[reason]++
	a.Total++
}

// Input is what assembling a card reads.
type Input struct {
	Entries  map[string]*entry.Entry
	Contacts map[string]*entry.Contact
	Merges   []entry.PersonMerge
	// GraphMerges carries canonical person groups derived from graph merges (graph.PersonMergesFromGraph) so
	// cards consume merged canonical entities alongside user-declared PersonMerges.
	GraphMerges []entry.PersonMerge
	Switches    map[string]entry.SwitchSetting
	Rhythm      map[string]*Rhythm
	Names       func(person string) string
	// QuoteOf (optional) resolves externalized entry.Evidence quotes from the quote sidecar.
	QuoteOf func(entry.Evidence) string
	// EvidenceOf (optional) resolves lazy entry.Evidence slices on demand from the evidence sidecar.
	EvidenceOf func(*entry.Entry) []entry.Evidence
	// MemberSummaryOf (optional) resolves lazy entry.MemberSummary pointers on demand from the member-summary sidecar.
	MemberSummaryOf func(*entry.Entry) *entry.MemberSummary
	// QuoteHint (optional) resolves session-level provenance metadata for owner-quote guardrails.
	QuoteHint entry.SessionHintLookup
	// Today (optional YYYY-MM-DD) enables age-based ephemeral decay checks when building cards.
	Today string
	// Due and Overdue are the open commitments due soon and possibly overdue (curate.CommitmentsDue): the ledger is
	// kept there, the card only shows it.
	Due, Overdue map[string]bool
	// ColdForPerson (optional) loads cold-tier entries belonging to persons or aliasTokens (plus cold members of
	// those cold classes) on demand via the v2 cold person_index without retaining them in memory.
	ColdForPerson func(persons []string, aliasTokens map[string]bool) []*entry.Entry
	// ColdEntryByID (optional) resolves a single cold entry by ID when not present in Entries or ColdForPerson.
	ColdEntryByID func(id string) *entry.Entry
	// ClaimsSource (optional) filters out entries that are excluded everywhere,
	// expired, or carry any user-grade partial exclusion (where/who/when) when
	// claims_read is "on", so person summary cards never surface excluded text.
	// Entries with reading-grade-only restrictions remain included.
	ClaimsSource *exitline.ClaimsSource
	// ClaimsBase carries the optional base ClaimsContext paired with ClaimsSource.
	ClaimsBase settle.ClaimsContext
	// ClaimsAudit (optional) collects count- and ID-only counts of entries
	// withheld from person cards by ClaimsSource.
	ClaimsAudit *ClaimsFilterAudit
}

func (in Input) quoteOf(ev entry.Evidence) string {
	if ev.Quote != "" {
		return ev.Quote
	}
	if in.QuoteOf != nil {
		return in.QuoteOf(ev)
	}
	return ""
}

func (in Input) evidenceOf(e *entry.Entry) []entry.Evidence {
	if e == nil {
		return nil
	}
	if in.EvidenceOf != nil {
		return in.EvidenceOf(e)
	}
	return e.Evidence
}

func (in Input) memberSummaryOf(e *entry.Entry) *entry.MemberSummary {
	if e == nil {
		return nil
	}
	if e.MemberSummary != nil {
		return e.MemberSummary
	}
	if in.MemberSummaryOf != nil {
		return in.MemberSummaryOf(e)
	}
	if in.ClaimsSource != nil && in.ClaimsSource.MemberSummaryOf != nil {
		return in.ClaimsSource.MemberSummaryOf(e)
	}
	return nil
}

// allMerges combines user-declared PersonMerges (taking precedence for display name and ID) with GraphMerges.
func allMerges(in Input) []entry.PersonMerge {
	if len(in.GraphMerges) == 0 {
		return in.Merges
	}
	if len(in.Merges) == 0 {
		return in.GraphMerges
	}
	out := make([]entry.PersonMerge, 0, len(in.Merges)+len(in.GraphMerges))
	for _, m := range in.Merges {
		m.Persons = slices.Clone(m.Persons)
		out = append(out, m)
	}
	for _, gm := range in.GraphMerges {
		mergedIdx := -1
		for i := range out {
			for _, p := range gm.Persons {
				if slices.Contains(out[i].Persons, p) {
					mergedIdx = i
					break
				}
			}
			if mergedIdx >= 0 {
				break
			}
		}
		if mergedIdx >= 0 {
			for _, p := range gm.Persons {
				if !slices.Contains(out[mergedIdx].Persons, p) {
					out[mergedIdx].Persons = append(out[mergedIdx].Persons, p)
				}
			}
			if out[mergedIdx].Name == "" && gm.Name != "" {
				out[mergedIdx].Name = gm.Name
			}
		} else {
			gm.Persons = slices.Clone(gm.Persons)
			out = append(out, gm)
		}
	}
	return out
}

// Group is the person entries a person's card covers: the merge it is in, else itself. The first is the card key.
func Group(merges []entry.PersonMerge, person string) (persons []string, merge string) {
	for _, m := range merges {
		if slices.Contains(m.Persons, person) {
			return slices.Clone(m.Persons), m.ID
		}
	}
	return []string{person}, ""
}

// Key is the card key of a person: the first person entry of its merge.
func Key(merges []entry.PersonMerge, person string) string {
	g, _ := Group(merges, person)
	return g[0]
}

// Of says whether an entry is about one of the persons (its card line, or a promise either way with them).
func Of(e *entry.Entry, persons []string) bool {
	if e.Facet == entry.People && slices.Contains(persons, e.Person) {
		return true
	}
	if cm := e.Commitment; cm != nil {
		return (cm.From == entry.WhoSelf && slices.Contains(persons, cm.To)) || (cm.To == entry.WhoSelf && slices.Contains(persons, cm.From))
	}
	return false
}

// Shows says whether an entry may be on the card at all under the switches: a line in a category only when the
// user let it into the resident exits (K22, entry.Resident), inferred lines, portrait summaries, and the tip only with K15.
func Shows(e *entry.Entry, sw map[string]entry.SwitchSetting) bool {
	if !e.Resident(sw) {
		return false
	}
	if (e.Part == entry.PartInferred || e.Inferred || e.Part == PartAdvice || e.Part == PartPortraitSummary) && !entry.On(sw, entry.K15Inferred) {
		return false
	}
	return true
}

// OfWithAliases reports whether e belongs to persons directly or via any canonical alias token bound to those persons.
func OfWithAliases(e *entry.Entry, persons []string, aliasTokens map[string]bool) bool {
	if Of(e, persons) {
		return true
	}
	if len(aliasTokens) == 0 {
		return false
	}
	matchRef := func(ref string) bool {
		q := norm.Q(CanonicalName(ref))
		return q != "" && aliasTokens[q]
	}
	if e.Facet == entry.People && matchRef(e.Person) {
		return true
	}
	if cm := e.Commitment; cm != nil {
		return (cm.From == entry.WhoSelf && matchRef(cm.To)) || (cm.To == entry.WhoSelf && matchRef(cm.From))
	}
	return false
}

// expandAliasGroup gathers all person refs and bound alias tokens belonging to person's canonical card.
func expandAliasGroup(in Input, merges []entry.PersonMerge, person string) (persons []string, aliases []string, aliasTokens map[string]bool, mergeID string) {
	resolved := person
	if _, direct := in.Contacts[resolved]; !direct {
		if key, ok := ResolveMention(in.Contacts, merges, person); ok {
			resolved = key
		}
	}
	persons, mergeID = Group(merges, resolved)
	aliasTokens = map[string]bool{}
	addAlias := func(raw string) {
		clean := CanonicalName(raw)
		q := norm.Q(clean)
		if q == "" {
			return
		}
		if !slices.ContainsFunc(aliases, func(x string) bool { return norm.Q(x) == q }) {
			aliases = append(aliases, clean)
		}
		aliasTokens[q] = true
	}
	for _, p := range persons {
		if x := in.Contacts[p]; x != nil {
			for _, al := range x.Aliases {
				addAlias(al)
			}
		}
	}
	// If any other non-removed contact's name or person ID unambiguously matches one of this group's explicit aliases,
	// fold that contact into the same primary card (e.g. a local or shadow alias contact).
	if len(aliasTokens) > 0 {
		for who, other := range in.Contacts {
			if other == nil || slices.Contains(persons, who) || strings.EqualFold(strings.TrimSpace(other.Manual), Removed) {
				continue
			}
			qn := norm.Q(CanonicalName(other.Name))
			qid := norm.Q(speaker.PersonID(who))
			if (qn != "" && aliasTokens[qn]) || (qid != "" && aliasTokens[qid]) {
				persons = append(persons, who)
				for _, al := range other.Aliases {
					addAlias(al)
				}
			}
		}
	}
	return persons, aliases, aliasTokens, mergeID
}

// Standalone is the consolidation's flag of an action looked at and left alone (a one-off, or dropped).
const Standalone = "standalone"

type indexedEntry struct {
	id string
	e  *entry.Entry
}

// CardIndex pre-indexes entries, merged person groups, and contact alias tokens in a single O(N) pass
// so repeated BuildCard calls (ExportPersonPortraits, List, UI tabs, review-bundle) avoid O(N*M) full scans.
type CardIndex struct {
	in            Input
	merges        []entry.PersonMerge
	groupByWho    map[string]int
	byPerson      map[string][]indexedEntry
	byNormRef     map[string][]indexedEntry
	contactsByTok map[string][]string
	hasAnyAlias   bool
}

// NewCardIndex builds a reusable O(N) lookup index for assembling multiple person cards from in.
func NewCardIndex(in Input) *CardIndex {
	merges := allMerges(in)
	groupByWho := make(map[string]int, len(merges)*2)
	for i, m := range merges {
		for _, p := range m.Persons {
			if _, exists := groupByWho[p]; !exists {
				groupByWho[p] = i
			}
		}
	}

	hasAnyAlias := false
	for _, ct := range in.Contacts {
		if ct != nil && len(ct.Aliases) > 0 {
			hasAnyAlias = true
			break
		}
	}

	var contactsByTok map[string][]string
	if hasAnyAlias {
		contactsByTok = make(map[string][]string, len(in.Contacts))
		for who, other := range in.Contacts {
			if other == nil || strings.EqualFold(strings.TrimSpace(other.Manual), Removed) {
				continue
			}
			qn := norm.Q(CanonicalName(other.Name))
			qid := norm.Q(speaker.PersonID(who))
			if qn != "" {
				contactsByTok[qn] = append(contactsByTok[qn], who)
			}
			if qid != "" && qid != qn {
				contactsByTok[qid] = append(contactsByTok[qid], who)
			}
		}
		for tok := range contactsByTok {
			sort.Strings(contactsByTok[tok])
		}
	}

	byPerson := make(map[string][]indexedEntry, len(in.Contacts))
	var byNormRef map[string][]indexedEntry
	if hasAnyAlias {
		byNormRef = make(map[string][]indexedEntry, len(in.Contacts))
	}

	var refsBuf [3]string
	var toksBuf [3]string
	for id, e := range in.Entries {
		if e == nil {
			continue
		}
		nRefs := 0
		if e.Facet == entry.People && e.Person != "" {
			refsBuf[nRefs] = e.Person
			nRefs++
		}
		if cm := e.Commitment; cm != nil {
			if cm.From == entry.WhoSelf && cm.To != "" && (nRefs == 0 || refsBuf[0] != cm.To) {
				refsBuf[nRefs] = cm.To
				nRefs++
			}
			if cm.To == entry.WhoSelf && cm.From != "" {
				dup := false
				for i := 0; i < nRefs; i++ {
					if refsBuf[i] == cm.From {
						dup = true
						break
					}
				}
				if !dup {
					refsBuf[nRefs] = cm.From
					nRefs++
				}
			}
		}
		if nRefs == 0 {
			continue
		}
		ie := indexedEntry{id: id, e: e}
		nToks := 0
		for i := 0; i < nRefs; i++ {
			ref := refsBuf[i]
			byPerson[ref] = append(byPerson[ref], ie)
			if hasAnyAlias {
				q := norm.Q(CanonicalName(ref))
				if q == "" {
					continue
				}
				dup := false
				for j := 0; j < nToks; j++ {
					if toksBuf[j] == q {
						dup = true
						break
					}
				}
				if !dup {
					toksBuf[nToks] = q
					nToks++
					byNormRef[q] = append(byNormRef[q], ie)
				}
			}
		}
	}

	return &CardIndex{
		in:            in,
		merges:        merges,
		groupByWho:    groupByWho,
		byPerson:      byPerson,
		byNormRef:     byNormRef,
		contactsByTok: contactsByTok,
		hasAnyAlias:   hasAnyAlias,
	}
}

// Group returns the merged person entries and merge ID covering person in O(1).
func (idx *CardIndex) Group(person string) ([]string, string) {
	if idx == nil {
		return []string{person}, ""
	}
	if i, ok := idx.groupByWho[person]; ok {
		m := idx.merges[i]
		return slices.Clone(m.Persons), m.ID
	}
	return []string{person}, ""
}

// Key returns the canonical card key (first person entry of its merge) in O(1).
func (idx *CardIndex) Key(person string) string {
	if idx == nil {
		return person
	}
	if i, ok := idx.groupByWho[person]; ok && len(idx.merges[i].Persons) > 0 {
		return idx.merges[i].Persons[0]
	}
	return person
}

// ExpandGroup gathers all person refs and bound alias tokens belonging to person's canonical card without scanning all contacts.
func (idx *CardIndex) ExpandGroup(person string) (persons []string, aliases []string, aliasTokens map[string]bool, mergeID string) {
	if idx == nil {
		return []string{person}, nil, nil, ""
	}
	resolved := person
	if _, direct := idx.in.Contacts[resolved]; !direct {
		if key, ok := ResolveMention(idx.in.Contacts, idx.merges, person); ok {
			resolved = key
		}
	}
	persons, mergeID = idx.Group(resolved)
	if !idx.hasAnyAlias {
		return persons, nil, nil, mergeID
	}
	aliasTokens = map[string]bool{}
	var queue []string
	addAlias := func(raw string) {
		clean := CanonicalName(raw)
		q := norm.Q(clean)
		if q == "" {
			return
		}
		if !slices.ContainsFunc(aliases, func(x string) bool { return norm.Q(x) == q }) {
			aliases = append(aliases, clean)
		}
		if !aliasTokens[q] {
			aliasTokens[q] = true
			queue = append(queue, q)
		}
	}
	for _, p := range persons {
		if x := idx.in.Contacts[p]; x != nil {
			for _, al := range x.Aliases {
				addAlias(al)
			}
		}
	}
	for len(queue) > 0 {
		tok := queue[0]
		queue = queue[1:]
		for _, who := range idx.contactsByTok[tok] {
			if slices.Contains(persons, who) {
				continue
			}
			other := idx.in.Contacts[who]
			if other == nil || strings.EqualFold(strings.TrimSpace(other.Manual), Removed) {
				continue
			}
			persons = append(persons, who)
			for _, al := range other.Aliases {
				addAlias(al)
			}
		}
	}
	return persons, aliases, aliasTokens, mergeID
}

// DisplayName resolves the canonical display name of person's card in O(1) without scanning entries.
func (idx *CardIndex) DisplayName(person string) string {
	if idx == nil {
		return ""
	}
	persons, _, _, mergeID := idx.ExpandGroup(person)
	if mergeID != "" {
		if i, ok := idx.groupByWho[persons[0]]; ok && idx.merges[i].ID == mergeID && idx.merges[i].Name != "" {
			return CanonicalName(idx.merges[i].Name)
		}
	}
	for _, p := range persons {
		if x := idx.in.Contacts[p]; x != nil {
			if clean := CanonicalName(x.Name); clean != "" {
				return clean
			}
		}
	}
	if idx.in.Names != nil {
		return CanonicalName(idx.in.Names(persons[0]))
	}
	return ""
}

// BuildCard assembles the card of person using the pre-built O(N) entry index.
func (idx *CardIndex) BuildCard(person string) *Card {
	if idx == nil {
		return nil
	}
	persons, aliases, aliasTokens, merge := idx.ExpandGroup(person)
	var matched []indexedEntry
	seen := map[string]bool{}
	for _, p := range persons {
		for _, ie := range idx.byPerson[p] {
			if !seen[ie.id] {
				seen[ie.id] = true
				matched = append(matched, ie)
			}
		}
	}
	if len(aliasTokens) > 0 {
		for tok := range aliasTokens {
			for _, ie := range idx.byNormRef[tok] {
				if !seen[ie.id] {
					seen[ie.id] = true
					matched = append(matched, ie)
				}
			}
		}
	}
	var coldByID map[string]*entry.Entry
	if idx.in.ColdForPerson != nil {
		if coldEntries := idx.in.ColdForPerson(persons, aliasTokens); len(coldEntries) > 0 {
			coldByID = make(map[string]*entry.Entry, len(coldEntries))
			for _, ce := range coldEntries {
				if ce == nil || ce.ID == "" || idx.in.Entries[ce.ID] != nil {
					continue // hot wins
				}
				coldByID[ce.ID] = ce
				if !seen[ce.ID] && OfWithAliases(ce, persons, aliasTokens) {
					seen[ce.ID] = true
					matched = append(matched, indexedEntry{id: ce.ID, e: ce})
				}
			}
		}
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].id < matched[j].id })
	return buildCardWithMatched(idx.in, idx.merges, persons, aliases, merge, matched, coldByID)
}

// BuildCard assembles the card of a person (and of everyone merged or alias-bound with them).
func BuildCard(in Input, person string) *Card {
	merges := allMerges(in)
	persons, aliases, aliasTokens, merge := expandAliasGroup(in, merges, person)
	var matched []indexedEntry
	seen := map[string]bool{}
	for id, e := range in.Entries {
		if e == nil || !OfWithAliases(e, persons, aliasTokens) {
			continue
		}
		seen[id] = true
		matched = append(matched, indexedEntry{id: id, e: e})
	}
	var coldByID map[string]*entry.Entry
	if in.ColdForPerson != nil {
		if coldEntries := in.ColdForPerson(persons, aliasTokens); len(coldEntries) > 0 {
			coldByID = make(map[string]*entry.Entry, len(coldEntries))
			for _, ce := range coldEntries {
				if ce == nil || ce.ID == "" || in.Entries[ce.ID] != nil {
					continue // hot wins
				}
				coldByID[ce.ID] = ce
				if !seen[ce.ID] && OfWithAliases(ce, persons, aliasTokens) {
					seen[ce.ID] = true
					matched = append(matched, indexedEntry{id: ce.ID, e: ce})
				}
			}
		}
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].id < matched[j].id })
	return buildCardWithMatched(in, merges, persons, aliases, merge, matched, coldByID)
}

func buildCardWithMatched(in Input, merges []entry.PersonMerge, persons, aliases []string, merge string, matched []indexedEntry, coldByID map[string]*entry.Entry) *Card {
	c := &Card{Person: persons[0], Persons: persons, Merge: merge, Aliases: aliases, Parts: map[string][]Line{}}
	for _, m := range merges {
		if m.ID == merge && m.Name != "" {
			c.Name = CanonicalName(m.Name)
		}
	}
	var ct *entry.Contact
	var rs []*Rhythm
	localOnly := true
	anyContact := false
	for _, p := range persons {
		if x := in.Contacts[p]; x != nil {
			anyContact = true
			if !x.LocalOnly {
				localOnly = false
			}
			cleanName := CanonicalName(x.Name)
			if ct == nil {
				ct = &entry.Contact{
					Person:       c.Person,
					Name:         cleanName,
					Source:       x.Source,
					Ties:         map[string]int{},
					Manual:       x.Manual,
					First:        x.First,
					Last:         x.Last,
					PortraitTier: x.PortraitTier,
					Aliases:      slices.Clone(aliases),
					LocalOnly:    x.LocalOnly,
				}
			}
			for k, v := range x.Ties {
				ct.Ties[k] += v
			}
			if x.First != "" && (ct.First == "" || x.First < ct.First) {
				ct.First = x.First
			}
			if x.Last > ct.Last {
				ct.Last = x.Last
			}
			if strings.EqualFold(x.Manual, Added) {
				ct.Manual = Added
			}
			if strings.EqualFold(x.PortraitTier, entry.PortraitTierFocus) && !strings.EqualFold(ct.PortraitTier, entry.PortraitTierExcluded) {
				ct.PortraitTier = entry.PortraitTierFocus
			} else if strings.EqualFold(x.PortraitTier, entry.PortraitTierExcluded) {
				ct.PortraitTier = entry.PortraitTierExcluded
			} else if ct.PortraitTier == "" {
				ct.PortraitTier = x.PortraitTier
			}
			if c.Name == "" && cleanName != "" {
				c.Name = cleanName
			}
		}
		rs = append(rs, in.Rhythm[p])
	}
	if ct != nil {
		ct.LocalOnly = anyContact && localOnly
		ct.Aliases = slices.Clone(aliases)
		ct.Score = Score(ct)
		c.PortraitTier = ct.PortraitTier
		c.LocalOnly = ct.LocalOnly
	}
	c.Contact, c.Rhythm = ct, MergeRhythm(rs...)
	if c.Name == "" && in.Names != nil {
		c.Name = CanonicalName(in.Names(c.Person))
	}
	// Pass 1: filter non-summary/non-advice entries through the shared
	// exitline synthesis rule directly on each already-loaded *entry.Entry and
	// collect the card's full input entry set so synthesized
	// PartPortraitSummary / PartAdvice entries without explicit Members fall
	// back to checking every card input entry.
	claimsSrc := peopleClaimsSource(in, coldByID)
	var synthAudit *exitline.SynthesisFilterAudit
	if in.ClaimsAudit != nil {
		synthAudit = &exitline.SynthesisFilterAudit{}
	}
	var pass1Checks map[string]pass1SynthCheck
	if claimsSrc != nil && claimsSrc.Active() {
		pass1Checks = make(map[string]pass1SynthCheck, len(matched))
	}
	var otherMatchedIDs []string
	var deferred []*entry.Entry
	for _, ie := range matched {
		e := ie.e
		if e.Facet == entry.People && e.Grain == entry.Action && e.Commitment == nil {
			c.Actions++
		}
		if !e.Live() {
			continue
		}
		// v0.4.0: filter short-lived ephemeral chatter and generic HR/nameless noise from durable person cards
		// (structured commitments, pinned entries, and user-edited lines are kept).
		if e.Commitment == nil && !e.Pinned && e.User == nil {
			if entry.IsEphemeral(e) {
				continue
			}
			if entry.IsGenericPeopleNoise(e, c.Name) {
				continue
			}
		}
		if !Shows(e, in.Switches) {
			c.Hidden++
			continue
		}
		if e.Part == PartAdvice || e.Part == PartPortraitSummary {
			deferred = append(deferred, e)
			continue
		}
		otherMatchedIDs = append(otherMatchedIDs, e.ID)
		if claimsSrc != nil && claimsSrc.Active() {
			eid := strings.TrimSpace(e.ID)
			if eid == "" {
				synthAudit.Record(exitline.SynthesisReasonUntraceable, e.ID)
				c.Hidden++
				continue
			}
			ok, reason := exitline.EntryAllowedInSynthesis(claimsSrc, e, in.ClaimsBase, in.Today)
			if _, exists := pass1Checks[eid]; !exists {
				pass1Checks[eid] = pass1SynthCheck{allowed: ok, reason: reason}
			}
			if !ok {
				synthAudit.Record(reason, e.ID)
				c.Hidden++
				continue
			}
		}
		folded := e.Grain != entry.Action || e.Commitment != nil
		if !folded && (e.Parent != "" || slices.Contains(e.Flags, Standalone)) {
			continue // in a line already, or left alone
		}
		if !folded {
			c.Pending++
		}
		l := lineOf(in, e, persons, coldByID)
		l.Pending = !folded
		c.Parts[l.Section] = append(c.Parts[l.Section], l)
	}
	// Pass 2: evaluate cached PartPortraitSummary and PartAdvice entries under
	// the unified synthesis traceability rule:
	//   - check e itself first (so direct exclusions on e always hold);
	//   - user-authored/edited lines (e.User != nil) are NOT synthesized and emit;
	//   - otherwise check e.Members, or fall back to otherMatchedIDs, reusing
	//     Pass 1 results, in-memory matched/hot/coldByID entries, and ready
	//     MemberSummary.ColdClaims before any cold fallback lookup; if any
	//     source is blocked or untraceable, omit whole summary/advice and
	//     suppress fallback BuildPortraitSummary regeneration.
	for _, e := range deferred {
		if claimsSrc != nil && claimsSrc.Active() {
			if okSelf, reasonSelf := exitline.EntryAllowedInSynthesis(claimsSrc, e, in.ClaimsBase, in.Today); !okSelf {
				synthAudit.Record(reasonSelf, e.ID)
				if e.Part == PartPortraitSummary {
					c.PortraitSummarySuppressed = true
				}
				c.Hidden++
				continue
			}
			userAuthored := e.User != nil && strings.TrimSpace(e.User.Text) != ""
			if !userAuthored {
				if okSrc, reasonSrc := checkDeferredSynthesisSources(in, claimsSrc, e, otherMatchedIDs, coldByID, pass1Checks); !okSrc {
					synthAudit.Record(reasonSrc, e.ID)
					if e.Part == PartPortraitSummary {
						c.PortraitSummarySuppressed = true
					}
					c.Hidden++
					continue
				}
			}
		}
		if e.Part == PartAdvice {
			if e.Person == c.Person || c.Advice == "" {
				c.Advice, c.AdviceID = e.Shown(), e.ID
			}
			continue
		}
		if e.Part == PartPortraitSummary {
			if e.Person == c.Person || c.PortraitSummary == "" {
				c.PortraitSummary = EnsureReferenceOnly(e.Shown(), "")
				c.PortraitSummaryID = e.ID
			}
			continue
		}
	}
	if in.ClaimsAudit != nil && synthAudit != nil {
		mergeSynthesisAuditIntoPeopleAudit(in.ClaimsAudit, synthAudit)
	}
	for _, sec := range Sections {
		ls := c.Parts[sec]
		sort.SliceStable(ls, func(i, j int) bool {
			if sec == SecCommitments {
				di, dj := ls[i].Commitment.Due, ls[j].Commitment.Due
				if di != dj {
					return di != "" && (dj == "" || di < dj)
				}
			}
			if ls[i].Pending != ls[j].Pending {
				return !ls[i].Pending
			}
			if ls[i].Evidence != ls[j].Evidence {
				return ls[i].Evidence > ls[j].Evidence
			}
			return ls[i].ID < ls[j].ID
		})
	}
	return c
}

type pass1SynthCheck struct {
	allowed bool
	reason  string
}

func checkDeferredSynthesisSources(
	in Input,
	claimsSrc *exitline.ClaimsSource,
	e *entry.Entry,
	otherMatchedIDs []string,
	coldByID map[string]*entry.Entry,
	pass1Checks map[string]pass1SynthCheck,
) (bool, string) {
	raw := e.Members
	usingMembers := false
	for _, id := range raw {
		if strings.TrimSpace(id) != "" {
			usingMembers = true
			break
		}
	}
	if !usingMembers {
		raw = otherMatchedIDs
	}
	var ids []string
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return false, exitline.SynthesisReasonUntraceable
	}
	eMS := in.memberSummaryOf(e)
	useColdSummary := usingMembers && eMS.ColdClaimsReady()
	resolved := 0
	for _, id := range ids {
		if chk, ok := pass1Checks[id]; ok {
			resolved++
			if !chk.allowed {
				return false, chk.reason
			}
			continue
		}
		var srcEntry *entry.Entry
		if in.Entries != nil {
			srcEntry = in.Entries[id]
		}
		if srcEntry == nil && coldByID != nil {
			srcEntry = coldByID[id]
		}
		if srcEntry == nil && useColdSummary {
			if cm := eMS.ColdClaimByRef(id); cm != nil {
				// Match CheckSynthesisSources semantics: non-live or redirected
				// (merged-away) source IDs are skipped rather than treated as live.
				if cm.Dead || cm.CycleRef || (cm.RefID != "" && cm.RefID != cm.ID) {
					continue
				}
				if cm.HotRefID != "" {
					hid := strings.TrimSpace(cm.HotRefID)
					var he *entry.Entry
					if in.Entries != nil {
						he = in.Entries[hid]
					}
					if he == nil && claimsSrc.HotLookup != nil {
						he = claimsSrc.HotLookup(hid)
					}
					if he == nil || !he.Live() {
						continue
					}
					resolved++
					if ok, reason := exitline.EntryAllowedInSynthesis(claimsSrc, he, in.ClaimsBase, in.Today); !ok {
						return false, reason
					}
					continue
				}
				resolved++
				if ok, reason := exitline.ColdClaimMemberAllowedInSynthesis(claimsSrc, cm, in.ClaimsBase, in.Today); !ok {
					return false, reason
				}
			}
			continue
		}
		if srcEntry == nil && claimsSrc.Lookup != nil {
			srcEntry = claimsSrc.Lookup(id)
		}
		if srcEntry == nil || !srcEntry.Live() {
			continue
		}
		resolved++
		if ok, reason := exitline.EntryAllowedInSynthesis(claimsSrc, srcEntry, in.ClaimsBase, in.Today); !ok {
			return false, reason
		}
	}
	if resolved == 0 {
		return false, exitline.SynthesisReasonUntraceable
	}
	return true, ""
}

// peopleClaimsSource wraps in.ClaimsSource so card-local hot entries and
// already-loaded coldByID entries are always checked in memory before falling
// back to any outer cold lookup, and ensures HotLookup is populated for
// zero-I/O MemberSummary.ColdClaims reads.
func peopleClaimsSource(in Input, coldByID map[string]*entry.Entry) *exitline.ClaimsSource {
	if in.ClaimsSource == nil || !in.ClaimsSource.Active() {
		return nil
	}
	cp := *in.ClaimsSource
	origLookup := cp.Lookup
	cp.Lookup = func(id string) *entry.Entry {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		if x := in.Entries[id]; x != nil {
			return x
		}
		if x := coldByID[id]; x != nil {
			return x
		}
		if origLookup != nil {
			return origLookup(id)
		}
		if in.ColdEntryByID != nil {
			return in.ColdEntryByID(id)
		}
		return nil
	}
	cp.LookupUncached = false
	if cp.HotLookup == nil && in.Entries != nil {
		cp.HotLookup = func(id string) *entry.Entry {
			id = strings.TrimSpace(id)
			if id == "" {
				return nil
			}
			return in.Entries[id]
		}
	}
	return &cp
}

func mergeSynthesisAuditIntoPeopleAudit(dst *ClaimsFilterAudit, src *exitline.SynthesisFilterAudit) {
	if dst == nil || src == nil || src.Total == 0 {
		return
	}
	for _, id := range src.ExcludedIDs {
		if r := src.ReasonFor(id); r != "" {
			dst.Record(r, id)
		}
	}
	sort.Strings(dst.ExcludedIDs)
}

// IsReportedEvidence reports whether ev is a third-party mention of the card's subject (not spoken by the subject
// themself and not the user's direct evaluation), requiring explicit [转述 · 来自 <SpeakerName>] attribution.
func IsReportedEvidence(ev entry.Evidence, subjectPersons []string) bool {
	if ev.Reported {
		return true
	}
	if ev.Who != "" && slices.Contains(subjectPersons, ev.Who) {
		return false
	}
	if ev.Who == entry.WhoSelf {
		return false
	}
	return strings.TrimSpace(ev.ReportedBy) != "" || ev.Authority == entry.AuthReportedByOther
}

func resolveSpeakerName(in Input, ev entry.Evidence) string {
	if s := CanonicalName(ev.ReportedBy); s != "" {
		return s
	}
	if s := CanonicalName(ev.Speaker); s != "" {
		return s
	}
	if ev.Who != "" && ev.Who != entry.WhoSelf {
		if c := in.Contacts[ev.Who]; c != nil {
			if s := CanonicalName(c.Name); s != "" {
				return s
			}
		}
		if in.Names != nil {
			if s := CanonicalName(in.Names(ev.Who)); s != "" {
				return s
			}
		}
		if s := CanonicalName(ev.Who); s != "" {
			return s
		}
	}
	if ev.Who == entry.WhoSelf {
		return "用户"
	}
	return "他人"
}

// FormatReportedTag formats the mandatory explicit third-party attribution tag: [转述 · 来自 <SpeakerName>].
func FormatReportedTag(speakers []string) string {
	var clean []string
	for _, s := range speakers {
		s = CanonicalName(s)
		if s == "" || slices.Contains(clean, s) {
			continue
		}
		clean = append(clean, s)
	}
	if len(clean) == 0 {
		clean = []string{"他人"}
	}
	return "[转述 · 来自 " + strings.Join(clean, "、") + "]"
}

// FormatReportedQuote formats a Quote's source string, always preserving [转述 · 来自 <SpeakerName>] when reported.
func FormatReportedQuote(q Quote) string {
	src := strings.TrimSpace(source(q))
	if !q.Reported {
		return src
	}
	tag := FormatReportedTag([]string{q.SpeakerName})
	if src == "" {
		return tag
	}
	return tag + " · " + src
}

// lineOf turns an entry into a card line: its counts from its own evidence and its members'.
func lineOf(in Input, e *entry.Entry, persons []string, coldByID map[string]*entry.Entry) Line {
	l := Line{ID: e.ID, Section: SectionOf(e), Part: e.Part, Dim: e.Type, Grain: string(e.Grain), Text: e.Shown(),
		Evidence: max(e.Count, 1), Inferred: e.Inferred || e.Part == entry.PartInferred, UserEdited: e.User != nil,
		Sensitive: strings.Join(e.Cats(), ","), First: e.First, Last: e.Last, ValidFrom: e.ValidFrom, ValidTo: e.ValidTo, Commitment: e.Commitment}
	if l.Part == "" {
		l.Part = entry.PartFact
	}
	lookupLocal := func(id string) *entry.Entry {
		if id == "" {
			return nil
		}
		if x := in.Entries[id]; x != nil {
			return x
		}
		if coldByID != nil {
			return coldByID[id]
		}
		return nil
	}
	useMemberSummary := false
	var lineMS *entry.MemberSummary
	if e.Grain != entry.Action {
		for _, id := range e.Members {
			if lookupLocal(id) == nil {
				lineMS = in.memberSummaryOf(e)
				if lineMS != nil && lineMS.People != nil {
					useMemberSummary = true
				}
				break
			}
		}
	}
	addSpeaker := func(sp string) {
		sp = CanonicalName(sp)
		if sp != "" && !slices.Contains(l.ReportedBy, sp) {
			l.ReportedBy = append(l.ReportedBy, sp)
		}
	}
	appendQuote := func(ev entry.Evidence) {
		qText := in.quoteOf(ev)
		if strings.TrimSpace(qText) == "" {
			return
		}
		if l.Part == entry.PartUserEval && (ev.Who != entry.WhoSelf || entry.IsExcludedOwnerQuoteAllowSeed(ev, entry.LookupSessionHint(in.QuoteHint, ev.Ref), entry.ProfileDefault)) {
			return
		}
		isRep := IsReportedEvidence(ev, persons)
		sp := ""
		if isRep || strings.TrimSpace(ev.Speaker) != "" || strings.TrimSpace(ev.ReportedBy) != "" {
			sp = resolveSpeakerName(in, ev)
		}
		l.Quotes = append(l.Quotes, Quote{
			Text:        qText,
			Ref:         ev.Ref,
			Day:         ev.Day,
			N:           ev.N,
			Who:         ev.Who,
			SpeakerName: sp,
			Reported:    isRep,
		})
	}
	limit := 3
	entryEv := in.evidenceOf(e)
	if useMemberSummary {
		mp := lineMS.People
		for _, ev := range entryEv {
			l.Lines++
			if IsReportedEvidence(ev, persons) {
				l.Reported++
				addSpeaker(resolveSpeakerName(in, ev))
			}
		}
		l.Lines += mp.Lines
		l.Reported += mp.Reported
		for _, sp := range mp.ReportedBy {
			addSpeaker(sp)
		}
		allReported := mp.AllReported
		l.ReportedOnly = allReported || (l.Lines > 0 && l.Reported == l.Lines)
		if (l.ReportedOnly || l.Reported > 0) && len(l.ReportedBy) == 0 {
			for _, ev := range entryEv {
				if sp := resolveSpeakerName(in, ev); sp != "" {
					addSpeaker(sp)
				}
			}
			for _, sp := range mp.FallbackSpeakers {
				addSpeaker(sp)
			}
			if len(l.ReportedBy) == 0 {
				l.ReportedBy = []string{"他人"}
			}
		}
		for i := len(mp.TailQuotes) - 1; i >= 0 && len(l.Quotes) < limit; i-- {
			appendQuote(mp.TailQuotes[i])
		}
		for i := len(entryEv) - 1; i >= 0 && len(l.Quotes) < limit; i-- {
			appendQuote(entryEv[i])
		}
	} else {
		evs := slices.Clone(entryEv)
		allReported := e.Grain == entry.Action && e.ReportedOnly
		if e.Grain != entry.Action {
			allReported = len(e.Members) > 0
			for _, id := range e.Members {
				m := lookupLocal(id)
				if m == nil || m.Deleted {
					continue
				}
				mevs := in.evidenceOf(m)
				evs = append(evs, mevs...)
				if !m.ReportedOnly && !slices.ContainsFunc(mevs, func(ev entry.Evidence) bool { return IsReportedEvidence(ev, persons) }) {
					allReported = false
				} else if !m.ReportedOnly {
					// Member has at least one non-reported evidence line? Check explicitly.
					for _, mev := range mevs {
						if !IsReportedEvidence(mev, persons) {
							allReported = false
							break
						}
					}
				}
			}
		}
		for _, ev := range evs {
			l.Lines++
			if IsReportedEvidence(ev, persons) {
				l.Reported++
				addSpeaker(resolveSpeakerName(in, ev))
			}
		}
		l.ReportedOnly = allReported || (l.Lines > 0 && l.Reported == l.Lines)
		if (l.ReportedOnly || l.Reported > 0) && len(l.ReportedBy) == 0 {
			for _, ev := range evs {
				if sp := resolveSpeakerName(in, ev); sp != "" {
					addSpeaker(sp)
				}
			}
			if len(l.ReportedBy) == 0 {
				l.ReportedBy = []string{"他人"}
			}
		}
		// The user's words are shown as said; other lines show a few of the lines they rest on.
		for i := len(evs) - 1; i >= 0 && len(l.Quotes) < limit; i-- {
			appendQuote(evs[i])
		}
	}
	l.Few = l.Evidence < FewEvidence
	for _, f := range e.Flags {
		if id, ok := strings.CutPrefix(f, FlagConflict); ok {
			x := lookupLocal(id)
			if x == nil && in.ColdEntryByID != nil {
				x = in.ColdEntryByID(id)
			}
			if x != nil && x.Live() {
				l.Conflicts = append(l.Conflicts, id)
			}
		}
	}
	if cm := e.Commitment; cm != nil {
		switch {
		case cm.To == entry.WhoSelf:
			l.Direction = "they_owe"
		case cm.From == entry.WhoSelf:
			l.Direction = "user_owes"
		}
		l.DueSoon, l.Overdue = in.Due[e.ID], in.Overdue[e.ID]
	}
	return l
}

// Summary is one row of the card list.
type Summary struct {
	Person          string         `json:"person"`
	Persons         []string       `json:"persons"`
	Merge           string         `json:"merge,omitempty"`
	Name            string         `json:"name"`
	Aliases         []string       `json:"aliases,omitempty"`
	PortraitTier    string         `json:"portrait_tier,omitempty"`
	LocalOnly       bool           `json:"local_only,omitempty"`
	PortraitSummary string         `json:"portrait_summary,omitempty"`
	Score           int            `json:"score"`
	Manual          string         `json:"manual,omitempty"`
	Counts          map[string]int `json:"counts"` // lines per part
	Actions         int            `json:"actions"`
	Pending         int            `json:"pending"`
	Reported        int            `json:"reported"` // lines resting only on what others said
	Advice          bool           `json:"advice"`
}

// List is the cards in the order of the intersection list (merged groups once, at their best rank).
func List(in Input) []Summary {
	idx := NewCardIndex(in)
	var out []Summary
	seen := map[string]bool{}
	for _, ct := range Ranked(in.Contacts) {
		key := idx.Key(ct.Person)
		if seen[key] {
			continue
		}
		seen[key] = true
		c := idx.BuildCard(ct.Person)
		s := Summary{
			Person:          c.Person,
			Persons:         c.Persons,
			Merge:           c.Merge,
			Name:            c.Name,
			Aliases:         c.Aliases,
			PortraitTier:    c.PortraitTier,
			LocalOnly:       c.LocalOnly,
			PortraitSummary: c.PortraitSummary,
			Score:           ct.Score,
			Manual:          ct.Manual,
			Counts:          map[string]int{},
			Actions:         c.Actions,
			Pending:         c.Pending,
			Advice:          c.Advice != "",
		}
		if c.Contact != nil {
			s.Score = c.Contact.Score
		}
		for _, sec := range Sections {
			s.Counts[sec] = c.Count(sec)
			for _, l := range c.Parts[sec] {
				if l.ReportedOnly {
					s.Reported++
				}
			}
		}
		out = append(out, s)
	}
	return out
}

// PersonID is the knowledge-base id of a "person:<id>" reference.
func PersonID(ref string) string { return speaker.PersonID(ref) }

// ---- the knowledge base's person page (exit C) ----------------------------------------------------------------

// Words of the lines written into the knowledge base, in the output language: the knowledge base is read by the
// assistant and the user in their language.
type Words struct {
	Heading, Facts, Collab, UserEval, Inferred, Commitments           string
	Fact, Said, Guess, Stat                                           string
	Evidence, Few, ReportedOnly, Conflict, NotForward                 string
	TheyOwe, UserOwes, Due, Overdue, DueSoon, Open, Close, Sep, Quote string
	StartedBy, Answers, Minutes, Log                                  string
}

// WordsFor gives the words of a language (BCP 47).
func WordsFor(lang string) Words {
	switch {
	case strings.HasPrefix(lang, "zh"):
		return Words{Heading: "画像（插件整理，截至 %s）", Facts: "事实", Collab: "和用户的合作", UserEval: "用户原话评价", Inferred: "推断（仅供参考，不对外转述）",
			Commitments: "双向承诺", Fact: "事实：", Said: "用户原话：", Guess: "推断：", Stat: "统计：",
			Evidence: "证据 %d 条", Few: "证据少（%d 条）", ReportedOnly: "只来自转述", Conflict: "与另一条说法冲突，并排列出", NotForward: "",
			TheyOwe: "对方答应用户：", UserOwes: "用户答应对方：", Due: "到期 %s", Overdue: "可能逾期", DueSoon: "快到期",
			Open: "（", Close: "）", Sep: "；", Quote: "「%s」",
			StartedBy: "私聊 %d 天，对方先开口 %d 天，用户先开口 %d 天", Answers: "%s回复中位 %d 分钟（%d 次）", Minutes: "分钟",
			Log: "画像更新：事实 %d、合作 %d、用户评价 %d、推断 %d、承诺 %d"}
	case strings.HasPrefix(lang, "ja"):
		return Words{Heading: "人物像（プラグイン整理、%s 時点）", Facts: "事実", Collab: "ユーザーとの協働", UserEval: "ユーザー自身の評価", Inferred: "推定（参考のみ、転送しない）",
			Commitments: "約束", Fact: "事実：", Said: "ユーザーの言葉：", Guess: "推定：", Stat: "集計：",
			Evidence: "根拠 %d 件", Few: "根拠少（%d 件）", ReportedOnly: "伝聞のみ", Conflict: "別の記述と矛盾、並記",
			TheyOwe: "相手の約束：", UserOwes: "ユーザーの約束：", Due: "期限 %s", Overdue: "期限切れの可能性", DueSoon: "期限間近",
			Open: "（", Close: "）", Sep: "、", Quote: "「%s」",
			StartedBy: "個別チャット %d 日、相手から %d 日、ユーザーから %d 日", Answers: "%sの返信 中央値 %d 分（%d 回）", Minutes: "分",
			Log: "人物像を更新：事実 %d、協働 %d、評価 %d、推定 %d、約束 %d"}
	}
	return Words{Heading: "Profile (curated by the plugin, as of %s)", Facts: "Facts", Collab: "Working with the user", UserEval: "The user's own words",
		Inferred: "Inferred (for reference only, not to be passed on)", Commitments: "Promises", Fact: "Fact: ", Said: "The user said: ",
		Guess: "Inferred: ", Stat: "Counted: ", Evidence: "%d pieces of evidence", Few: "little evidence (%d)", ReportedOnly: "only from what others said",
		Conflict: "conflicts with another line, shown side by side", TheyOwe: "They promised the user: ", UserOwes: "The user promised them: ",
		Due: "due %s", Overdue: "possibly overdue", DueSoon: "due soon", Open: " (", Close: ")", Sep: "; ", Quote: "\"%s\"",
		StartedBy: "%d days of direct chat; they started %d, the user %d", Answers: "%s answers in a median %d minutes (%d times)", Minutes: "minutes",
		Log: "profile updated: facts %d, working together %d, the user's words %d, inferred %d, promises %d"}
}

// Page is a card as written to a person page: the pinned fact lines (each a line of its own, with provenance) and
// the summary block with the three kinds of content labelled apart, plus one log line.
type Page struct {
	Facts   []PageFact `json:"facts"`
	Summary string     `json:"summary"`
	Log     string     `json:"log"`
	Counts  map[string]int
}

// PageFact is one fact line and the entry it comes from.
type PageFact struct {
	Entry string `json:"entry"`
	Line  string `json:"line"`
}

// Options of the page: K15 off leaves inferred lines out; the date is the card's "as of".
type Options struct {
	Inferred bool
	Today    string
	Lang     string
}

// RenderPage writes a card for the knowledge base. Lines resting only on others' words are marked with explicit
// [转述 · 来自 <SpeakerName>] attribution; facts resting only on others' words are not pinned (they stay in the summary, marked).
func RenderPage(c *Card, o Options) Page {
	w := WordsFor(o.Lang)
	p := Page{Counts: map[string]int{}}
	var b strings.Builder
	fmt.Fprintf(&b, "## "+w.Heading+"\n", o.Today)
	marks := func(l Line) string {
		var ms []string
		if l.Few {
			ms = append(ms, fmt.Sprintf(w.Few, l.Evidence))
		} else {
			ms = append(ms, fmt.Sprintf(w.Evidence, l.Evidence))
		}
		if l.ReportedOnly {
			ms = append(ms, w.ReportedOnly)
		}
		if l.Reported > 0 || l.ReportedOnly || len(l.ReportedBy) > 0 {
			ms = append(ms, FormatReportedTag(l.ReportedBy))
		}
		if len(l.Conflicts) > 0 {
			ms = append(ms, w.Conflict)
		}
		if q := firstSource(l); q != "" {
			ms = append(ms, q)
		}
		return w.Open + strings.Join(ms, w.Sep) + w.Close
	}
	section := func(title string, lines []string) {
		if len(lines) == 0 {
			return
		}
		b.WriteString("### " + title + "\n")
		for _, l := range lines {
			b.WriteString("- " + l + "\n")
		}
	}
	if o.Inferred && strings.TrimSpace(c.PortraitSummary) != "" {
		sumTitle := "综合画像（仅供参考）"
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(o.Lang)), "en") {
			sumTitle = "Portrait summary (for reference only)"
		} else if strings.HasPrefix(strings.ToLower(strings.TrimSpace(o.Lang)), "ja") {
			sumTitle = "人物像サマリー（参考のみ）"
		}
		section(sumTitle, []string{EnsureReferenceOnly(c.PortraitSummary, o.Lang)})
	}
	var facts, collab, evals, guesses, promises []string
	for _, l := range c.Parts[SecFacts] {
		if l.Pending {
			continue
		}
		line := w.Fact + l.Text + marks(l)
		facts = append(facts, line)
		if !l.ReportedOnly && len(l.Conflicts) == 0 && l.Sensitive == "" {
			p.Facts = append(p.Facts, PageFact{Entry: l.ID, Line: "- " + line})
		}
	}
	if r := c.Rhythm; r != nil && r.Days > 0 {
		collab = append(collab, w.Stat+fmt.Sprintf(w.StartedBy, r.Days, r.ByThem, r.ByUser))
		them, user := theyUser(o.Lang)
		if m, n := Median(r.TheirGaps); n > 0 {
			collab = append(collab, w.Stat+fmt.Sprintf(w.Answers, them, m, n))
		}
		if m, n := Median(r.UserGaps); n > 0 {
			collab = append(collab, w.Stat+fmt.Sprintf(w.Answers, user, m, n))
		}
	}
	for _, l := range c.Parts[SecCollab] {
		if l.Pending || (l.Inferred && !o.Inferred) {
			continue
		}
		label := w.Fact
		if l.Inferred {
			label = w.Guess
		}
		collab = append(collab, label+l.Text+marks(l))
	}
	for _, l := range c.Parts[SecUserEval] {
		if l.Pending {
			continue
		}
		var qs []string
		for _, q := range l.Quotes {
			qs = append(qs, fmt.Sprintf(w.Quote, q.Text)+w.Open+source(q)+w.Close)
		}
		if len(qs) == 0 {
			continue // the user's evaluation is shown in their words or not at all
		}
		evals = append(evals, w.Said+strings.Join(qs, w.Sep))
	}
	if o.Inferred {
		for _, l := range c.Parts[SecInferred] {
			if l.Pending {
				continue
			}
			guesses = append(guesses, w.Guess+l.Text+marks(l))
		}
	}
	for _, l := range c.Parts[SecCommitments] {
		if l.Commitment == nil || l.Commitment.Done != "" {
			continue
		}
		head := w.TheyOwe
		if l.Direction == "user_owes" {
			head = w.UserOwes
		}
		var ms []string
		if l.Commitment.Due != "" {
			ms = append(ms, fmt.Sprintf(w.Due, l.Commitment.Due))
		}
		if l.Overdue {
			ms = append(ms, w.Overdue)
		} else if l.DueSoon {
			ms = append(ms, w.DueSoon)
		}
		if l.Reported > 0 || l.ReportedOnly || len(l.ReportedBy) > 0 {
			ms = append(ms, FormatReportedTag(l.ReportedBy))
		}
		if q := firstSource(l); q != "" {
			ms = append(ms, q)
		}
		promises = append(promises, head+l.Commitment.What+w.Open+strings.Join(ms, w.Sep)+w.Close)
	}
	section(w.Facts, facts)
	section(w.Collab, collab)
	section(w.UserEval, evals)
	section(w.Inferred, guesses)
	section(w.Commitments, promises)
	p.Summary = strings.TrimRight(b.String(), "\n") + "\n"
	p.Counts = map[string]int{SecFacts: len(facts), SecCollab: len(collab), SecUserEval: len(evals), SecInferred: len(guesses), SecCommitments: len(promises)}
	p.Log = fmt.Sprintf(w.Log, len(facts), len(collab), len(evals), len(guesses), len(promises))
	return p
}

func theyUser(lang string) (string, string) {
	switch {
	case strings.HasPrefix(lang, "zh"):
		return "对方", "用户"
	case strings.HasPrefix(lang, "ja"):
		return "相手", "ユーザー"
	}
	return "They", "The user"
}

// source is where a quote was said: "<ref> <day> #<n>".
func source(q Quote) string {
	s := strings.TrimSpace(q.Ref + " " + q.Day)
	if q.N > 0 {
		s += fmt.Sprintf(" #%d", q.N)
	}
	return strings.TrimSpace(s)
}

func firstSource(l Line) string {
	for _, q := range l.Quotes {
		if q.Ref != "" {
			return source(q)
		}
	}
	return ""
}

// ---- v0.5 PortraitSummary & dual-channel PersonPortraitExport ------------------------------------------

// EnsureReferenceOnly ensures a comprehensive person portrait summary explicitly carries the "仅供参考" /
// "for reference only" qualifier so inferred portraits are never mistaken for confirmed facts.
func EnsureReferenceOnly(text, lang string) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if text == "" {
		return ""
	}
	low := strings.ToLower(text)
	if strings.Contains(text, "仅供参考") || strings.Contains(low, "for reference only") || strings.Contains(text, "参考のみ") {
		return text
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "en") {
		return strings.TrimRight(text, ".") + " (for reference only)."
	}
	return strings.TrimRight(text, "。") + "（仅供参考）。"
}

// BuildPortraitSummary deterministically synthesizes a 2–4 sentence comprehensive summary marked "for reference only"
// when a card has at least 3 live non-pending lines (or facts+collab+inferred lines) and no model-authored summary yet.
// Never includes raw SecUserEval model labels.
func BuildPortraitSummary(c *Card, lang string) string {
	if c == nil || c.PortraitSummarySuppressed {
		return ""
	}
	if strings.TrimSpace(c.PortraitSummary) != "" {
		return EnsureReferenceOnly(c.PortraitSummary, lang)
	}
	zh := !strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "en")
	sep := "；"
	end := "。"
	if !zh {
		sep = "; "
		end = "."
	}
	var sentences []string
	liveCount := 0
	collect := func(sec string, limit int) []string {
		var parts []string
		for _, l := range c.Parts[sec] {
			if l.Pending {
				continue
			}
			liveCount++
			if len(parts) < limit {
				t := strings.TrimRight(strings.TrimSpace(l.Text), "。.;；")
				if t != "" {
					if l.Reported > 0 || l.ReportedOnly || len(l.ReportedBy) > 0 {
						t += " " + FormatReportedTag(l.ReportedBy)
					}
					parts = append(parts, t)
				}
			}
		}
		return parts
	}
	facts := collect(SecFacts, 2)
	collab := collect(SecCollab, 2)
	inf := collect(SecInferred, 2)
	for _, l := range c.Parts[SecCommitments] {
		if l.Commitment != nil && l.Commitment.Done == "" {
			liveCount++
		}
	}
	if liveCount < 3 {
		return ""
	}
	if len(facts) > 0 {
		sentences = append(sentences, strings.Join(facts, sep)+end)
	}
	if len(collab) > 0 {
		sentences = append(sentences, strings.Join(collab, sep)+end)
	}
	if len(inf) > 0 {
		sentences = append(sentences, strings.Join(inf, sep)+end)
	}
	if len(sentences) == 0 {
		return ""
	}
	if len(sentences) > 4 {
		sentences = sentences[:4]
	}
	joined := strings.Join(sentences, "")
	if !zh {
		joined = strings.Join(sentences, " ")
	}
	return EnsureReferenceOnly(joined, lang)
}

func formatLineWithReported(text string, l Line) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if l.Reported > 0 || l.ReportedOnly || len(l.ReportedBy) > 0 {
		tag := FormatReportedTag(l.ReportedBy)
		if !strings.Contains(text, tag) {
			if l.ReportedOnly {
				text += "（仅他人转述 " + tag + "）"
			} else {
				text += " " + tag
			}
		}
	}
	return text
}

// ExportPersonPortrait converts a single person's Card into the Stage-0 frozen entry.PersonPortraitExport
// dual-channel read-only view consumed by internal/memsrc (person:fact:<id> general + person:portrait:<id>
// Standing=false Categories=["relationships"]) without importing internal/people.
//
// Invariants:
//   - Subjects includes Name and every bound alias for recall resolution.
//   - Reported mentions retain explicit [转述 · 来自 <SpeakerName>] in Facts, Commitments, Inferred, and ReportedMentions.
//   - PortraitSummary carries the "仅供参考" / "for reference only" marker.
func ExportPersonPortrait(c *Card, lang string) entry.PersonPortraitExport {
	if c == nil {
		return entry.PersonPortraitExport{}
	}
	exp := entry.PersonPortraitExport{
		Person:          c.Person,
		Name:            c.Name,
		Aliases:         slices.Clone(c.Aliases),
		PortraitTier:    c.PortraitTier,
		LocalOnly:       c.LocalOnly,
		PortraitSummary: BuildPortraitSummary(c, lang),
		Advice:          strings.TrimSpace(c.Advice),
	}

	addSubject := func(s string) {
		s = CanonicalName(s)
		if s == "" || slices.Contains(exp.Subjects, s) {
			return
		}
		exp.Subjects = append(exp.Subjects, s)
	}
	addSubject(c.Name)
	for _, al := range c.Aliases {
		addSubject(al)
	}

	evSet := map[string]bool{}
	addEvID := func(id string) {
		if id != "" && !evSet[id] {
			evSet[id] = true
			exp.EvidenceIDs = append(exp.EvidenceIDs, id)
		}
	}
	latest := ""
	noteDay := func(day string) {
		if len(day) >= 10 && day[:10] > latest {
			latest = day[:10]
		}
	}
	if c.Contact != nil {
		noteDay(c.Contact.Last)
	}
	if c.AdviceID != "" {
		addEvID(c.AdviceID)
	}
	if c.PortraitSummaryID != "" {
		addEvID(c.PortraitSummaryID)
	}

	addReportedMention := func(l Line) {
		if l.Reported == 0 && !l.ReportedOnly && len(l.ReportedBy) == 0 {
			return
		}
		tag := FormatReportedTag(l.ReportedBy)
		src := firstSource(l)
		body := strings.TrimSpace(l.Text)
		if l.Commitment != nil && body == "" {
			body = strings.TrimSpace(l.Commitment.What)
		}
		entryLine := tag + " " + body
		if src != "" {
			entryLine += "（" + src + "）"
		}
		if !slices.Contains(exp.ReportedMentions, entryLine) {
			exp.ReportedMentions = append(exp.ReportedMentions, entryLine)
		}
	}

	for _, l := range c.Parts[SecFacts] {
		addEvID(l.ID)
		noteDay(l.Last)
		addReportedMention(l)
		if l.Pending {
			continue
		}
		exp.Facts = append(exp.Facts, formatLineWithReported(l.Text, l))
	}
	for _, l := range c.Parts[SecCollab] {
		addEvID(l.ID)
		noteDay(l.Last)
		addReportedMention(l)
		if l.Pending {
			continue
		}
		if l.Inferred {
			txt := l.Text
			if l.Dim != "" {
				txt = l.Dim + "：" + txt
			}
			exp.Inferred = append(exp.Inferred, formatLineWithReported(txt+"（仅供参考）", l))
		} else {
			exp.Facts = append(exp.Facts, formatLineWithReported(l.Text, l))
		}
	}
	for _, l := range c.Parts[SecInferred] {
		addEvID(l.ID)
		noteDay(l.Last)
		addReportedMention(l)
		if l.Pending {
			continue
		}
		txt := l.Text
		if l.Dim != "" {
			txt = l.Dim + "：" + txt
		}
		txt += fmt.Sprintf("（证据 %d 条，仅供参考）", l.Evidence)
		exp.Inferred = append(exp.Inferred, formatLineWithReported(txt, l))
	}
	for _, l := range c.Parts[SecUserEval] {
		addEvID(l.ID)
		noteDay(l.Last)
		if l.Pending {
			continue
		}
		if len(l.Quotes) > 0 {
			for _, q := range l.Quotes {
				line := "「" + strings.TrimSpace(q.Text) + "」"
				if s := source(q); s != "" {
					line += "（" + s + "）"
				}
				exp.UserEvals = append(exp.UserEvals, line)
			}
		} else if l.UserEdited && strings.TrimSpace(l.Text) != "" {
			exp.UserEvals = append(exp.UserEvals, "「"+strings.TrimSpace(l.Text)+"」")
		}
	}
	for _, l := range c.Parts[SecCommitments] {
		addEvID(l.ID)
		noteDay(l.Last)
		addReportedMention(l)
		if l.Commitment == nil || l.Commitment.Done != "" {
			continue
		}
		prefix := "对方答应用户："
		if l.Direction == "user_owes" {
			prefix = "用户答应对方："
		}
		txt := prefix + strings.TrimSpace(l.Commitment.What)
		if l.Commitment.Due != "" {
			txt += "（到期 " + l.Commitment.Due + "）"
		}
		exp.Commitments = append(exp.Commitments, formatLineWithReported(txt, l))
	}

	sort.Strings(exp.EvidenceIDs)
	exp.UpdatedAt = latest
	return exp
}

// ExportPersonPortraitsWithIndex builds dual-channel Focus Roster exports reusing a pre-built CardIndex.
func ExportPersonPortraitsWithIndex(idx *CardIndex, focusLimit int, lang string) []entry.PersonPortraitExport {
	if idx == nil {
		return nil
	}
	roster := FocusRoster(idx.in.Contacts, focusLimit, idx.in.Today)
	if len(roster) == 0 {
		return nil
	}
	var out []entry.PersonPortraitExport
	seen := map[string]bool{}
	for _, ct := range roster {
		key := idx.Key(ct.Person)
		if seen[key] {
			continue
		}
		seen[key] = true
		card := idx.BuildCard(ct.Person)
		if card == nil {
			continue
		}
		// Ensure Focus tier is reflected on exported Focus Roster contacts even before RefreshFocusTiers mutates state.
		if card.PortraitTier == "" {
			card.PortraitTier = entry.PortraitTierFocus
		}
		exp := ExportPersonPortrait(card, lang)
		if exp.PortraitTier == "" {
			exp.PortraitTier = entry.PortraitTierFocus
		}
		out = append(out, exp)
	}
	return out
}
