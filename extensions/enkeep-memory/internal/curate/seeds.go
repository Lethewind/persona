package curate

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// Seeds: the user's own profile and rules confirmed elsewhere
// (another assistant's memory, a notes file, a profile platform) imported as a source of their own. A user with none
// does nothing and has none: this source is then simply empty. The source's switch (K21) is on by default, the
// user's call.
//
// What an import does:
//   - every item goes through three category filters (its source label and category, keywords in its text, and a
//     model's reading); what they find tags the entry (health, finance, relationships, emotion, legal_id) and the
//     exits use it by category and scene (0.2.0-beta.40, E9): nothing is left out for its category. A credential in
//     its text leaves it out, as does an item its source does not mark confirmed;
//   - an item that says what a live entry of the same facet already says (the same text, or nearly: sameSeedText) is
//     merged: the entry is marked as one the user confirmed elsewhere (flag "seed:<source>/<id>") and keeps its own
//     status and evidence;
//   - every other item becomes a candidate entry of origin Seed. It goes into the exits only once the user's own
//     records bear it out (an action filed under it on an active day, thresholds.go), never on the import alone;
//   - importing the same source again updates an item whose text changed there, and counts the rest as the same.
//
// enkeep_seed_import previews by default (nothing written, the model's sensitive check included) and writes only with
// apply; enkeep_seed_status says what the seeds are now.

// SeedFormat is the general import format: any source converted to it can be imported.
type SeedFormat struct {
	Source string     `json:"source"` // where the items come from: "enkeep", "notes", another memory's name
	Items  []SeedItem `json:"items"`
}

// SeedItem is one item of the general import format (v0.5 two-tier controlled seed protocol).
type SeedItem struct {
	ID   string `json:"id"`   // the item's id at the source (an import of the same source again updates it)
	Kind string `json:"kind"` // rule | guardrail | preference | fact | person_note
	Text string `json:"text"`
	// Facet: interaction | tools | judgement | workflow | world | persona (or people for person_note);
	// empty: by kind (rule and guardrail interaction, preference judgement, fact persona, person_note people).
	Facet     string `json:"facet,omitempty"`
	Hard      bool   `json:"hard,omitempty"`      // a hard rule the user confirmed at the source
	Category  string `json:"category,omitempty"`  // the source's own category
	Scope     string `json:"scope,omitempty"`     // "global" (default), "project:<name>", or "runtime:<name>"
	Domain    string `json:"domain,omitempty"`    // work (default) | life
	Confirmed string `json:"confirmed,omitempty"` // YYYY-MM-DD the user confirmed it at the source; required for user_confirmed
	Effective string `json:"effective,omitempty"`
	Expiring  string `json:"expiring,omitempty"`  // recent | role | "" (see entry.SeedInfo)
	Sensitive string `json:"sensitive,omitempty"` // the source's own label, when it has one
	// v0.5 two-tier trust and routing metadata (all optional, backward compatible).
	TrustLevel   string `json:"trust_level,omitempty"`   // "user_confirmed" (default) | "hypothesis"
	PortraitDim  string `json:"portrait_dim,omitempty"`  // optional 10-dim portrait mapping
	TargetPerson string `json:"target_person,omitempty"` // target person ID or alias when Kind == "person_note"
	Provenance   string `json:"provenance,omitempty"`    // external provenance label (e.g. "notes/rules.md#L12")
}

// SeedReport is what an import did or would do (counts and per item an outcome, never the text).
type SeedReport struct {
	Source  string
	Applied bool
	New     int
	Merged  int
	Updated int
	Same    int
	Skipped map[string]int // reason → count
	Items   []SeedOutcome
}

// SeedOutcome is one item's outcome.
type SeedOutcome struct {
	ID         string `json:"id"`
	Outcome    string `json:"outcome"` // new | merged | updated | same | skipped
	Reason     string `json:"reason,omitempty"`
	Facet      string `json:"facet,omitempty"`
	Entry      string `json:"entry,omitempty"`
	TrustLevel string `json:"trust_level,omitempty"`
	RuleID     string `json:"rule_id,omitempty"`
	// Categories are the item's categories by the three filters (it is tagged with them, not left out).
	Categories []string `json:"categories,omitempty"`
}

// Reasons an item is left out.
const (
	SeedSensitive   = "sensitive"   // before 0.2.0-beta.40: an item in a K13 category (they are tagged now)
	SeedSecret      = "secret"      // a credential in the text
	SeedUnconfirmed = "unconfirmed" // the source does not say the user confirmed it
	SeedEmpty       = "empty"
	SeedBad         = "bad" // no id, an unknown kind, facet or scope
	SeedDuplicate   = "duplicate"
)

//go:embed seed_sensitive.md
var seedSensitivePrompt string

//go:embed seed_sensitive.schema.json
var seedSensitiveSchema []byte

// SeedSensitivePrompt is the version of the seeds' sensitive check.
const SeedSensitivePrompt = "seedsens/1"

// seedItemsMost bounds one import; seedBatch is the items per sensitive check.
const (
	seedItemsMost = 500
	seedBatch     = 40
	sameSeedText  = 0.85
)

// seedLabelRules maps a seed's explicit source category label for non-work facets (persona/world).
// Payload sensitivity is handled uniformly by entry.PayloadCategories.
var seedLabelRules = []struct {
	cat   string
	label *regexp.Regexp
}{
	{entry.CatEmotion, regexp.MustCompile(`(?i)情感|感情|心理|emotion|mental`)},
	{entry.CatRelationships, regexp.MustCompile(`(?i)恋爱|婚姻|伴侣|家庭|家人|亲属|亲子|relationship|romance|dating|family|parent`)},
	{entry.CatFinance, regexp.MustCompile(`(?i)财务|财产|理财|收入|薪|finance|money|salary|income`)},
	{entry.CatHealth, regexp.MustCompile(`(?i)健康|医疗|疾病|身体|health|medical`)},
	{entry.CatLegalID, regexp.MustCompile(`(?i)证件|法律|legal|identity`)},
}

// seedCats computes an imported seed's categories under Payload-First sensitivity: always applies
// entry.PayloadCategories(facet, it.Text); source sensitive/category labels are added only for non-work facets.
func seedCats(facet entry.Facet, it SeedItem) []string {
	var out []string
	add := func(n string) {
		if n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	for _, n := range entry.PayloadCategories(facet, it.Text) {
		add(n)
	}
	if !entry.IsWorkMethodFacet(facet) {
		add(entry.CategoryOf(it.Sensitive))
		for _, r := range seedLabelRules {
			if r.label.MatchString(it.Category) {
				add(r.cat)
			}
		}
	}
	return out
}

// seedFacet is an item's facet.
func seedFacet(it SeedItem) (entry.Facet, bool) {
	if it.Kind == "person_note" {
		if f := entry.Facet(strings.TrimSpace(it.Facet)); f != "" && f != entry.People {
			return "", false
		}
		return entry.People, true
	}
	if f := entry.Facet(strings.TrimSpace(it.Facet)); f != "" {
		return f, f.Valid() && f != entry.People
	}
	switch it.Kind {
	case "rule", "guardrail":
		return entry.Interaction, true
	case "preference":
		return entry.Judgement, true
	case "fact":
		return entry.Persona, true
	}
	return "", false
}

// seedScopes is an item's scope ("global", "project:<name>", or "runtime:<name>").
func seedScopes(scope string) ([]entry.Scope, bool) {
	scope = strings.TrimSpace(scope)
	if scope == "" || scope == "global" {
		return []entry.Scope{{Kind: entry.ScopeGlobal}}, true
	}
	if name, ok := strings.CutPrefix(scope, "project:"); ok && strings.TrimSpace(name) != "" {
		return []entry.Scope{{Kind: entry.ScopeProject, Name: strings.TrimSpace(name)}}, true
	}
	if name, ok := strings.CutPrefix(scope, "runtime:"); ok && strings.TrimSpace(name) != "" {
		return []entry.Scope{{Kind: entry.ScopeRuntime, Name: strings.TrimSpace(name)}}, true
	}
	return nil, false
}

func seedScopeString(sc []entry.Scope) string {
	if len(sc) == 0 || sc[0].Kind == "" || sc[0].Kind == entry.ScopeGlobal {
		return "global"
	}
	if strings.TrimSpace(sc[0].Name) == "" {
		return "global"
	}
	return sc[0].Kind + ":" + strings.TrimSpace(sc[0].Name)
}

// seedMark is the flag an entry merged with a seed carries.
func seedMark(source, id string) string { return "seed:" + source + "/" + id }

// ParseSeeds reads the general format.
func ParseSeeds(raw []byte) (SeedFormat, error) {
	var f SeedFormat
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return f, fmt.Errorf("seed format: %w", err)
	}
	return f, CheckSeeds(&f)
}

// CheckSeeds checks the format's frame: a source name, not too many items.
func CheckSeeds(f *SeedFormat) error {
	f.Source = strings.TrimSpace(f.Source)
	if f.Source == "" || strings.ContainsAny(f.Source, "/ ") || len(f.Source) > 40 {
		return errors.New("seed format: source is a short name without spaces or slashes")
	}
	if len(f.Items) == 0 {
		return errors.New("seed format: no items")
	}
	if len(f.Items) > seedItemsMost {
		return fmt.Errorf("seed format: at most %d items at a time (%d given)", seedItemsMost, len(f.Items))
	}
	return nil
}

// ImportSeeds previews (apply false) or writes the items of f under the v0.5 two-tier controlled seed protocol:
//   - TrustLevel == "user_confirmed" (default): rule/guardrail immediately enter ledger-state.json as Active/Hard
//     and state.json as Stable; non-sensitive facts/preferences become Stable on Clock B; person_note attaches to
//     a matched or newly created LocalOnly Focus contact.
//   - TrustLevel == "hypothesis": stays Candidate (0 resident injection) and StatusProposed in the ledger, enqueueing
//     a Tier 2 confirmation proposal until the user confirms or user evidence bears it out.
//   - Secret-bearing items are 100% rejected regardless of TrustLevel.
//
// The model reads every item that passed the other filters for the sensitive check, before the store's lock is taken;
// without a model nothing is imported. wait bounds the wait for the lock (0: as long as it takes).
func (c *Curator) ImportSeeds(ctx context.Context, f SeedFormat, apply bool, wait time.Duration) (SeedReport, error) {
	r := SeedReport{Source: f.Source, Applied: apply, Skipped: map[string]int{}}
	type cand struct {
		i          int
		it         SeedItem
		facet      entry.Facet
		sc         []entry.Scope
		cats       []string
		trustLevel string
	}
	var cands []cand
	seen := map[string]bool{}
	skip := func(it SeedItem, why string) {
		r.Skipped[why]++
		r.Items = append(r.Items, SeedOutcome{ID: it.ID, Outcome: "skipped", Reason: why})
	}
	for i, it := range f.Items {
		it.ID, it.Text, it.Kind = strings.TrimSpace(it.ID), strings.TrimSpace(it.Text), strings.TrimSpace(it.Kind)
		it.TargetPerson = strings.TrimSpace(it.TargetPerson)
		it.PortraitDim = strings.TrimSpace(it.PortraitDim)
		it.Provenance = strings.TrimSpace(it.Provenance)
		trust := entry.NormalizeSeedTrustLevel(it.TrustLevel)
		isHyp := trust == entry.SeedTrustHypothesis
		facet, okFacet := seedFacet(it)
		sc, okScope := seedScopes(it.Scope)
		validKind := slices.Contains([]string{"rule", "guardrail", "preference", "fact", "person_note"}, it.Kind)
		switch {
		case it.Text == "":
			skip(it, SeedEmpty)
		case it.ID == "" || !okFacet || !okScope || !validKind || trust == "" || (it.Kind == "person_note" && it.TargetPerson == ""):
			skip(it, SeedBad)
		case seen[it.ID]:
			skip(it, SeedDuplicate)
		case !isHyp && strings.TrimSpace(it.Confirmed) == "":
			skip(it, SeedUnconfirmed)
		case verify.Secret(it.Text):
			skip(it, SeedSecret)
		default:
			cands = append(cands, cand{i, it, facet, sc, seedCats(facet, it), trust})
		}
		seen[it.ID] = true
	}
	// The third filter: the model reads what is left, and its category tags non-work facets (work-methodology facets
	// stay Payload-First to avoid topic/tone mislabeling).
	if len(cands) > 0 {
		if c.Model == nil {
			return r, errors.New("the sensitive check needs the model, which is not available: nothing imported")
		}
		texts := make([]string, len(cands))
		for i, x := range cands {
			texts[i] = x.it.Text
		}
		cats, err := c.seedSensitive(ctx, texts)
		if err != nil {
			return r, fmt.Errorf("the sensitive check: %w: nothing imported", err)
		}
		for i := range cands {
			if entry.IsWorkMethodFacet(cands[i].facet) {
				continue
			}
			if n := entry.CategoryOf(cats[i]); n != "" && !slices.Contains(cands[i].cats, n) {
				cands[i].cats = append(cands[i].cats, n)
			}
		}
	}
	if wait <= 0 {
		c.St.Lock()
	} else if !c.St.LockWithin(wait) {
		return r, ErrBusy
	}
	defer c.St.Unlock()
	if c.DailyInFlight() {
		return r, ErrBusy // the daily pass's commit has not happened yet: an import now could be lost
	}
	releaseCold, cerr := c.holdCold()
	if cerr != nil {
		return r, cerr
	}
	defer releaseCold()
	releaseLedgers, lerr := c.holdLedgers(store.LedgerDomainGraph, store.LedgerDomainProposals, store.LedgerDomainTelemetry)
	if lerr != nil {
		return r, lerr
	}
	defer releaseLedgers()
	s := c.St.S
	now := c.stamp()
	today := c.today()
	var ls *ledger.State
	ledgerChanged := false
	absorbIntoLedger := func(e *entry.Entry, x cand) string {
		if x.it.Kind != "rule" && x.it.Kind != "guardrail" {
			return ""
		}
		if ls == nil {
			ls = c.loadLedger()
		}
		prov := x.it.Provenance
		if prov == "" {
			prov = seedMark(f.Source, x.it.ID)
		}
		isHyp := x.trustLevel == entry.SeedTrustHypothesis
		ar := ledger.AbsorbSeed(ls, e.ID, x.it.Kind, x.it.Text, seedScopeString(x.sc), "", x.it.Confirmed, prov, x.it.Hard, isHyp, x.cats, today)
		if ar.RuleID != "" {
			e.LedgerRef = ar.RuleID
			ledgerChanged = true
		}
		return ar.RuleID
	}

	for _, x := range cands {
		it := x.it
		isHyp := x.trustLevel == entry.SeedTrustHypothesis
		// The same item imported before: updated when its text changed at the source.
		if old := seedEntry(s, f.Source, it.ID); old != nil {
			hydratedOld := s.HydrateEntryView(old)
			if hydratedOld.Seed != nil && hydratedOld.Seed.Text == it.Text {
				r.Same++
				ruleID := old.LedgerRef
				if apply {
					old = c.mutateEntry(old.ID)
					tagSeed(old, x.cats)
					if ruleID == "" && (it.Kind == "rule" || it.Kind == "guardrail") {
						ruleID = absorbIntoLedger(old, x)
					}
				}
				r.Items = append(r.Items, SeedOutcome{ID: it.ID, Outcome: "same", Facet: string(old.Facet), Entry: old.ID,
					TrustLevel: x.trustLevel, RuleID: ruleID, Categories: x.cats})
				continue
			}
			r.Updated++
			ruleID := old.LedgerRef
			if apply {
				old = c.mutateEntry(old.ID)
				c.updateSeed(old, it, x.sc, x.cats, x.trustLevel, now, today)
				tagSeed(old, x.cats)
				if it.Kind == "rule" || it.Kind == "guardrail" {
					if ls == nil {
						ls = c.loadLedger()
					}
					if existing := ls.Resolve(old.LedgerRef); existing != nil && !existing.UserEdited {
						existing.Text = it.Text
						existing.CompactText = ""
						if !isHyp {
							if it.Hard {
								existing.Status = ledger.StatusHard
								if existing.HardReason == "" {
									existing.HardReason = ledger.HardSeedHard
								}
							} else if existing.Status == ledger.StatusProposed {
								existing.Status = ledger.StatusActive
							}
						}
						ledgerChanged = true
						ruleID = existing.ID
					} else {
						ruleID = absorbIntoLedger(old, x)
					}
				}
			}
			r.Items = append(r.Items, SeedOutcome{ID: it.ID, Outcome: "updated", Facet: string(old.Facet), Entry: old.ID,
				TrustLevel: x.trustLevel, RuleID: ruleID, Categories: x.cats})
			continue
		}
		if it.Kind != "person_note" {
			if t := seedTwin(s, x.facet, it.Text); t != nil {
				r.Merged++
				ruleID := t.LedgerRef
				if apply {
					t = c.mutateEntry(t.ID)
					tagSeed(t, x.cats)
					if !isHyp && (it.Kind == "rule" || it.Kind == "guardrail") {
						ruleID = absorbIntoLedger(t, x)
					}
					if !slices.Contains(t.Flags, seedMark(f.Source, it.ID)) {
						t.Flags = appendFlag(t.Flags, seedMark(f.Source, it.ID))
						t.Updated = now
						c.commitFullAt(entry.EvUser, t, "", "seed confirmed: "+f.Source, "", now)
					}
				}
				r.Items = append(r.Items, SeedOutcome{ID: it.ID, Outcome: "merged", Facet: string(x.facet), Entry: t.ID,
					TrustLevel: x.trustLevel, RuleID: ruleID, Categories: x.cats})
				continue
			}
		}
		r.New++
		personID := ""
		if it.Kind == "person_note" {
			if apply {
				c.St.MutateContacts()
			}
			personID = resolveSeedPerson(s, it.TargetPerson, today, apply)
		}
		e := seedNew(f.Source, it, x.facet, x.sc, x.cats, x.trustLevel, personID, now, today)
		tagSeed(e, x.cats)
		ruleID := ""
		if apply {
			if it.Kind == "rule" || it.Kind == "guardrail" {
				ruleID = absorbIntoLedger(e, x)
			}
			c.putNewEntry(e)
			c.commitFullAt(entry.EvCreate, e, "", "seed: "+f.Source, "", now)
			if isHyp {
				c.proposeSeedHypothesis(e, ruleID, it, today)
			}
		}
		r.Items = append(r.Items, SeedOutcome{ID: it.ID, Outcome: "new", Facet: string(x.facet), Entry: e.ID,
			TrustLevel: x.trustLevel, RuleID: ruleID, Categories: x.cats})
	}
	if apply {
		if ledgerChanged {
			c.saveLedger(ls, false)
		}
		s.SeedImports = append(s.SeedImports, store.SeedImport{At: now, Source: f.Source, New: r.New, Merged: r.Merged,
			Updated: r.Updated, Same: r.Same, Skipped: r.Skipped})
		if err := c.St.Save(); err != nil {
			return r, err
		}
		c.Publish()
	}
	return r, nil
}

// resolveSeedPerson finds an existing contact matching target (by ID or name) or creates a LocalOnly Focus contact
// when apply is true (person_note support).
func resolveSeedPerson(s *store.State, target, day string, apply bool) string {
	target = strings.TrimSpace(target)
	if target == "" {
		return ""
	}
	q := norm.Q(target)
	for _, k := range sortedKeys(s.Contacts) {
		ct := s.Contacts[k]
		if ct == nil {
			continue
		}
		if ct.Person == target || strings.TrimPrefix(ct.Person, "person:") == target ||
			(q != "" && (norm.Q(ct.Name) == q || norm.Q(ct.Person) == q)) {
			if apply && ct.Manual != "removed" && ct.PortraitTier != entry.PortraitTierExcluded && ct.PortraitTier == "" {
				ct.PortraitTier = entry.PortraitTierFocus
			}
			return ct.Person
		}
	}
	pid := "person:seed-" + hash("person_note", q)[:10]
	if apply {
		if s.Contacts == nil {
			s.Contacts = map[string]*entry.Contact{}
		}
		s.Contacts[pid] = &entry.Contact{
			Person:       pid,
			Name:         target,
			Manual:       "added",
			PortraitTier: entry.PortraitTierFocus,
			LocalOnly:    true,
			First:        day,
			Last:         day,
		}
	}
	return pid
}

func (c *Curator) proposeSeedHypothesis(e *entry.Entry, ruleID string, it SeedItem, today string) {
	if e == nil {
		return
	}
	detail := fmt.Sprintf("导入的历史假设（%s/%s），确认前不注入常驻；点「对」生效，点「拒」退场。", e.Seed.Source, it.ID)
	switch {
	case it.Kind == "guardrail" && ruleID != "":
		c.proposeLedgerAction(ledger.RuleProposal{
			Kind:   ledger.PropGuardrailNew,
			RuleID: ruleID,
			Title:  "确认防误读边界假设：" + clipSeedPreview(it.Text, 48),
			Detail: detail,
			Day:    today,
		}, e)
	case it.Kind == "rule" && it.Hard && ruleID != "":
		c.proposeLedgerAction(ledger.RuleProposal{
			Kind:   ledger.PropRulePromoteHard,
			RuleID: ruleID,
			Title:  "确认硬红线规则假设：" + clipSeedPreview(it.Text, 48),
			Detail: detail,
			Day:    today,
		}, e)
	default:
		c.proposePortraitFact(e, ruleID, "确认历史假设："+clipSeedPreview(it.Text, 48), detail)
	}
}

func clipSeedPreview(s string, maxRunes int) string {
	rs := []rune(strings.TrimSpace(s))
	if maxRunes <= 0 || len(rs) <= maxRunes {
		return string(rs)
	}
	return string(rs[:maxRunes-1]) + "…"
}

// seedEntry is the entry made from source's item id before, if any (deleted ones included: the user threw it away,
// and an import does not bring it back).
func seedEntry(s *store.State, source, id string) *entry.Entry {
	for _, k := range sortedKeys(s.Entries) {
		if e := s.Entries[k]; e.Origin == entry.Seed && e.Seed != nil && e.Seed.Source == source && e.Seed.ID == id {
			return e
		}
	}
	return nil
}

// seedTwin is a live entry of the facet saying the same as text: the same canonical text, or nearly the same.
func seedTwin(s *store.State, f entry.Facet, text string) *entry.Entry {
	q := norm.Q(text)
	var best *entry.Entry
	top := sameSeedText
	for _, k := range sortedKeys(s.Entries) {
		e := s.Entries[k]
		if e.Facet != f || !e.Live() || e.Origin == entry.Seed || e.Grain == entry.Action && e.Origin == entry.Behavior {
			continue
		}
		if norm.Q(e.Shown()) == q {
			return e
		}
		if j := norm.Jaccard(e.Shown(), text); j >= top {
			best, top = e, j
		}
	}
	return best
}

// seedNew constructs the entry for an imported seed item according to its two-tier TrustLevel:
//   - user_confirmed: starts Stable on Clock A (guardrail/rule) or Clock B (fact/preference/person_note) with
//     AuthUserConfirmedSeed evidence and user verdict; pure non-sensitive guardrails receive GuardrailExempt=true.
//   - hypothesis: starts Candidate on Clock C with Seed.Hard=false and zero resident injection until confirmed.
func seedNew(source string, it SeedItem, f entry.Facet, sc []entry.Scope, cats []string, trustLevel, personID, now, today string) *entry.Entry {
	isHyp := trustLevel == entry.SeedTrustHypothesis
	domain := entry.Work
	if it.Domain == entry.Life {
		domain = entry.Life
	}
	moment := "every_turn"
	switch {
	case sc[0].Kind == entry.ScopeProject:
		moment = "dispatch"
	case it.Kind == "fact" && f != entry.Persona:
		moment = "kb_lookup"
	case it.Kind == "person_note":
		moment = "reply_person"
	}
	typ := it.Category
	if typ == "" {
		typ = it.Kind
	}
	flags := []string{seedMark(source, it.ID)}
	if it.PortraitDim != "" {
		flags = appendFlag(flags, "portrait_dim:"+it.PortraitDim)
	}
	if it.Provenance != "" {
		flags = appendFlag(flags, "provenance:"+it.Provenance)
	}
	e := &entry.Entry{
		Facet:          f,
		Grain:          entry.Class,
		Type:           typ,
		Text:           it.Text,
		Person:         personID,
		Domain:         domain,
		Scopes:         sc,
		ScopeDefaulted: strings.TrimSpace(it.Scope) == "" && hasGlobalScope(sc),
		Impact:         entry.Impact{Moment: moment, Action: it.Text},
		Status:         entry.Candidate,
		StatusAt:       now,
		Origin:         entry.Seed,
		OriginVersion:  SeedSensitivePrompt,
		Updated:        now,
		Flags:          flags,
		TrustLevel:     trustLevel,
		Clock:          entry.ClockEphemeral,
		Seed: &entry.SeedInfo{
			Source:    source,
			ID:        it.ID,
			Kind:      it.Kind,
			Hard:      it.Hard && !isHyp,
			Category:  it.Category,
			Confirmed: it.Confirmed,
			Effective: it.Effective,
			Expiring:  it.Expiring,
			Imported:  now,
			Text:      it.Text,
		},
	}
	if it.Kind == "person_note" {
		e.Part = entry.PartUserEval
	}
	if !isHyp {
		e.Status = entry.Stable
		switch it.Kind {
		case "guardrail":
			e.Clock = entry.ClockGuardrail
			e.MemoryClass = entry.ClassUniversalContract
			if len(cats) == 0 && len(entry.PayloadCategories(entry.Persona, it.Text)) == 0 {
				e.GuardrailExempt = true
				e.Flags = appendFlag(e.Flags, entry.FlagGuardrailExempt)
			}
		case "rule":
			e.Clock = entry.ClockGuardrail
			e.MemoryClass = entry.ClassUniversalContract
		default:
			e.Clock = entry.ClockDeclaration
			if f == entry.Persona && len(cats) == 0 {
				e.MemoryClass = entry.ClassCoreProfile
			}
		}
		day := strings.TrimSpace(it.Confirmed)
		if day == "" {
			day = today
		}
		e.First, e.Last = day, day
		e.Evidence = []entry.Evidence{{
			Source:    "seed",
			Ref:       "seed/" + source + "/" + it.ID,
			Day:       day,
			Who:       entry.WhoSelf,
			Role:      voice.RoleUser,
			Quote:     it.Text,
			Authority: entry.AuthUserConfirmedSeed,
		}}
		e.Verdicts = []entry.Verdict{{Mark: "right", At: now, By: "user", Note: seedMark(source, it.ID)}}
		recountOwn(e)
		initNewEntryClaims(e)
	}
	e.ID = EntryID(f, entry.Class, it.Text, personID)
	return e
}

// updateSeed takes the source's new text of an item imported before. An entry the user edited keeps the user's text
// (Shown); the seed's own text follows the source.
func (c *Curator) updateSeed(e *entry.Entry, it SeedItem, sc []entry.Scope, cats []string, trustLevel, now, today string) {
	isHyp := trustLevel == entry.SeedTrustHypothesis
	hadPrior := e.Claims != nil || len(e.Evidence) > 0 || e.Count > 0
	var claimsBase *entry.Claims
	var claimsSkip bool
	if !isHyp && hadPrior {
		claimsBase, _, claimsSkip = prepareHostClaimsForMutation(e, c.claimsReread)
	}
	e.Text, e.Impact.Action = it.Text, it.Text
	e.Scopes = sc
	e.ScopeDefaulted = strings.TrimSpace(it.Scope) == "" && hasGlobalScope(sc)
	e.TrustLevel = trustLevel
	e.Seed.Text, e.Seed.Hard, e.Seed.Category, e.Seed.Confirmed = it.Text, it.Hard && !isHyp, it.Category, it.Confirmed
	e.Seed.Effective, e.Seed.Expiring, e.Seed.Imported = it.Effective, it.Expiring, now
	if !isHyp {
		if e.Status == entry.Candidate {
			e.Status = entry.Stable
			e.StatusAt = now
		}
		if it.Kind == "guardrail" {
			e.Clock = entry.ClockGuardrail
			if len(cats) == 0 && len(entry.PayloadCategories(entry.Persona, it.Text)) == 0 {
				e.GuardrailExempt = true
				e.Flags = appendFlag(e.Flags, entry.FlagGuardrailExempt)
			}
		} else if it.Kind == "rule" {
			e.Clock = entry.ClockGuardrail
		} else {
			e.Clock = entry.ClockDeclaration
		}
		seedUnit := "seed/" + e.Seed.Source + "/" + it.ID
		if len(e.Evidence) == 0 {
			day := strings.TrimSpace(it.Confirmed)
			if day == "" {
				day = today
			}
			e.Evidence = []entry.Evidence{{
				Source:    "seed",
				Ref:       seedUnit,
				Day:       day,
				Who:       entry.WhoSelf,
				Role:      voice.RoleUser,
				Quote:     it.Text,
				Authority: entry.AuthUserConfirmedSeed,
			}}
			recountOwn(e)
		}
		if !claimsSkip {
			if claimsBase == nil && hadPrior {
				// Freezing pre-existing host failed (out-of-domain legacy field): keep Claims=nil for legacy fallback.
			} else if claimsBase == nil {
				seedEv := filterEvidenceByUnit(e.Evidence, seedUnit)
				obsList, rejected := buildClaimObservationsForEvidence(e, seedEv)
				if rejected {
					cl := entry.NewClaims()
					cl.Reject()
					e.Claims = cl
				} else if len(obsList) > 0 {
					cl := entry.NewClaims()
					for _, obs := range obsList {
						_, _ = cl.Observe(obs)
					}
					cl.SetSeen(e.Evidence)
					e.Claims = cl
				}
			} else {
				seedEv := filterEvidenceByUnit(e.Evidence, seedUnit)
				_, _ = claimsBase.ForgetUnit(seedUnit)
				obsList, rejected := buildClaimObservationsForEvidence(e, seedEv)
				if rejected {
					claimsBase.Reject()
				} else {
					for _, obs := range obsList {
						_, _ = claimsBase.Observe(obs)
					}
					claimsBase.SetSeen(e.Evidence)
				}
				e.Claims = claimsBase
			}
		}
	}
	e.Updated = now
	c.commit(entry.EvUser, e, "", "seed updated: "+e.Seed.Source, "")
}

// tagSeed tags a seed's entry with the item's categories (by the plugin's filters: the model's reading and rules).
func tagSeed(e *entry.Entry, cats []string) {
	e.Tagged = true
	for _, n := range cats {
		e.AddCategory(n, entry.ByModel)
	}
}

// seedSensitive asks the model which texts are in one of the four categories: "" for none.
func (c *Curator) seedSensitive(ctx context.Context, texts []string) ([]string, error) {
	out := make([]string, len(texts))
	for from := 0; from < len(texts); from += seedBatch {
		to := min(from+seedBatch, len(texts))
		type item struct {
			I    int    `json:"i"`
			Text string `json:"text"`
		}
		var in []item
		for i := from; i < to; i++ {
			in = append(in, item{i - from, texts[i]})
		}
		user, _ := json.Marshal(map[string]any{"items": in})
		resp, err := c.Model.Complete(ctx, model.Request{Step: "seed_sensitive", Tier: model.Small, System: seedSensitivePrompt,
			User: string(user), MaxTokens: 2000, Schema: seedSensitiveSchema})
		if err != nil {
			return nil, err
		}
		var ans struct {
			Items []struct {
				I        int    `json:"i"`
				Category string `json:"category"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(extractJSON(resp.Text)), &ans); err != nil {
			return nil, fmt.Errorf("the answer is not JSON: %w", err)
		}
		answered := map[int]bool{}
		for _, a := range ans.Items {
			if a.I < 0 || a.I >= to-from {
				continue
			}
			answered[a.I] = true
			if cat := strings.ToLower(strings.TrimSpace(a.Category)); cat != "" {
				out[from+a.I] = cat
			}
		}
		for i := 0; i < to-from; i++ {
			if !answered[i] {
				out[from+i] = "unanswered" // not read: taken as sensitive, never imported unchecked
			}
		}
	}
	return out, nil
}

// SeedStatus is what the seeds are now.
type SeedStatus struct {
	On       bool                      // K21
	BySource map[string]map[string]int // source → status → entries (deleted counted as "deleted")
	ByFacet  map[string]int            // live seed entries per facet
	Merged   int                       // entries of the plugin's own marked as confirmed by a seed
	Usable   int                       // seed entries the exits use now
	Imports  []store.SeedImport
}

// Seeds reads what the seeds are now, from the pages' snapshot (never waiting for a run).
func (c *Curator) Seeds(usable func(*store.State, *entry.Entry) bool) SeedStatus {
	st, _, done := c.Read()
	defer done()
	out := SeedStatus{On: entry.On(st.Switches, entry.K21Seeds), BySource: map[string]map[string]int{}, ByFacet: map[string]int{},
		Imports: slices.Clone(st.SeedImports)}
	for _, e := range st.Entries {
		if e.Origin != entry.Seed {
			if slices.ContainsFunc(e.Flags, func(f string) bool { return strings.HasPrefix(f, "seed:") }) {
				out.Merged++
			}
			continue
		}
		src := "?"
		if e.Seed != nil {
			src = e.Seed.Source
		}
		if out.BySource[src] == nil {
			out.BySource[src] = map[string]int{}
		}
		status := string(e.Status)
		if e.Deleted {
			status = "deleted"
		} else if !e.Live() {
			status = "withdrawn"
		}
		out.BySource[src][status]++
		if e.Live() {
			out.ByFacet[string(e.Facet)]++
		}
		if usable != nil && usable(st, e) {
			out.Usable++
		}
	}
	return out
}

// Text says a status in a few lines.
func (s SeedStatus) Text() string {
	var b strings.Builder
	on := "on"
	if !s.On {
		on = "off (seed entries stay, none reaches the exits)"
	}
	fmt.Fprintf(&b, "Seeds as a source (K21): %s.", on)
	srcs := make([]string, 0, len(s.BySource))
	for k := range s.BySource {
		srcs = append(srcs, k)
	}
	sort.Strings(srcs)
	if len(srcs) == 0 {
		b.WriteString(" No seeds imported.")
	}
	for _, src := range srcs {
		var parts []string
		for _, st := range []string{"stable", "candidate", "shifting", "dormant", "withdrawn", "deleted", "retired"} {
			if n := s.BySource[src][st]; n > 0 {
				parts = append(parts, fmt.Sprintf("%s %d", st, n))
			}
		}
		fmt.Fprintf(&b, "\nSource %s: %s.", src, strings.Join(parts, ", "))
	}
	if len(s.ByFacet) > 0 {
		var parts []string
		for _, f := range entry.Facets {
			if n := s.ByFacet[string(f)]; n > 0 {
				parts = append(parts, fmt.Sprintf("%s %d", f, n))
			}
		}
		fmt.Fprintf(&b, "\nLive seed entries by facet: %s.", strings.Join(parts, ", "))
	}
	fmt.Fprintf(&b, "\nIn the exits now: %d (a seed goes out once the user's own records bear it out). Entries of the curator's own confirmed by a seed: %d.", s.Usable, s.Merged)
	for _, im := range s.Imports {
		fmt.Fprintf(&b, "\nImport %s from %s: new %d, merged %d, updated %d, same %d, skipped %s.", im.At, im.Source, im.New, im.Merged, im.Updated, im.Same, skippedText(im.Skipped))
	}
	return b.String()
}

func skippedText(m map[string]int) string {
	if len(m) == 0 {
		return "0"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}

// Text says a report: the counts, then each item's outcome by id.
func (r SeedReport) Text() string {
	var b strings.Builder
	verb := "Preview (nothing written; call again with apply true to write)"
	if r.Applied {
		verb = "Imported"
	}
	fmt.Fprintf(&b, "%s, source %s: new %d, merged %d, updated %d, same %d, skipped %s.", verb, r.Source, r.New, r.Merged, r.Updated, r.Same, skippedText(r.Skipped))
	b.WriteString(" Confirmed seeds (trust_level=user_confirmed) take effect immediately; hypotheses (trust_level=hypothesis) stay proposed with zero resident injection until confirmed.")
	for _, it := range r.Items {
		line := fmt.Sprintf("\n- %s: %s", it.ID, it.Outcome)
		if it.Reason != "" {
			line += " (" + it.Reason + ")"
		}
		if it.TrustLevel != "" {
			line += " [" + it.TrustLevel + "]"
		}
		if it.Facet != "" {
			line += " " + it.Facet
		}
		if it.Entry != "" {
			line += " " + it.Entry
		}
		if it.RuleID != "" {
			line += " " + it.RuleID
		}
		if len(it.Categories) > 0 {
			line += " [" + strings.Join(it.Categories, ",") + "]"
		}
		b.WriteString(line)
	}
	return b.String()
}
