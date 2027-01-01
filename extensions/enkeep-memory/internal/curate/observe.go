package curate

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/provenance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// The daily pass's observations (daily/8): one prompt gives every facet's action-grain entries; each is checked here
// and what passes goes through c.Observe (entries.go). The checks (design 5.0, 3.2, 3.3, 4.1, 5.5):
//   - the citations check out (verify.Window) and each line is attributed: Unit.Who (internal/speaker), or, until
//     it is filled, the line's role ("我" is the user, a member's display name the member it uniquely names);
//   - judgement, workflow, persona and the user's asks of the AI (interaction) rest on the user's own words: a bare
//     agreement does not count, and words found only in the AI's text are not the user's;
//   - a person's card (people) rests only on lines attributed to them, the user's lines about them, and others'
//     lines naming them (reported); unattributed lines are nobody's;
//   - the user's "about me" (about/me) gives interaction, tools and persona only; the assistant's memory files
//     (memory/*) are kept as hand-written;
//   - the impact names a moment, an action and its object (rules.go impactCheck);
//   - the wording is in the target language and never speaks of the user as "I" or "owner": rewritten once, then
//     dropped;
//   - every category is collected and tagged (health, finance, relationships, emotion, legal_id: the model's label,
//     money words, identity and legal words, the source space's default); the exits decide by category and scene
//     (design decision: sensitive spaces may be collected; use is graded by scene);
//   - no credential is ever kept: an observation that carries one in its own words is dropped, a quote that carries
//     one is kept with the credential cut out.

// Rejection codes of the observation checks (with verify's and rules.go's).
const (
	obsFacetNotAllowed = "FACET_NOT_ALLOWED"     // the unit may not give this facet (about/me: no ③④; a background group)
	obsNotSelf         = "NOT_SELF"              // ③④⑥ or a user's ask with no line of the user's own
	obsAgreementOnly   = "AGREEMENT_ONLY"        // the user's only lines are bare agreement
	obsNotToAI         = "INTERACTION_NOT_TO_AI" // ① in a unit where no AI takes part
	obsPersonUnknown   = "PERSON_UNRESOLVED"     // ⑤′ about someone who resolves to no person entry, or to the user
	obsUnattributed    = "SPEAKER_UNRESOLVED"    // no cited line is attributable (3.2)
	obsEvalNotSelf     = "EVAL_NOT_SELF"         // ⑤′ user_eval without the user's own line
	obsLanguage        = "LANGUAGE"              // the wording is not mainly in the target language, even rewritten
	obsSelfWord        = "SELF_WORD"             // the wording calls the user "I", "我", "owner"… even rewritten
	obsCronPrompt      = "CRON_PROMPT"           // automated cron/scheduled/batch-patrol prompt (T3 noise)
	obsNonRealContext  = "NON_REAL_CONTEXT"      // ctx is hypothetical|quote|test|joke|fiction; raw answer kept, no Entry

	// RejRecordingSelfFactNoSelfSpeaker rejects a fact extracted from a recording unit
	// whose subject (About) refers to the owner when none of the cited evidence lines
	// is attributed to the owner (u.Who[e.N] == entry.WhoSelf).
	RejRecordingSelfFactNoSelfSpeaker = "RECORDING_SELF_FACT_NO_SELF_SPEAKER"
)

// ObsRejectCodes lists the codes of this file in report order.
var ObsRejectCodes = []string{obsFacetNotAllowed, obsNotSelf, obsAgreementOnly, obsNotToAI, obsPersonUnknown, obsUnattributed,
	obsEvalNotSelf, obsLanguage, obsSelfWord, obsCronPrompt, obsNonRealContext, RejRecordingSelfFactNoSelfSpeaker, verify.SecretFound, impactMoment, impactAction, impactObject}

// Flags an entry may carry from the daily pass.
const (
	flagDurable   = "durable"   // the user said it holds from now on
	flagRewritten = "rewritten" // the wording was rewritten once for the language checks
)

// Limits of the daily calls (design 5.0: inputs cut to a conservative context window, no long context assumed).
// dailyBatchTokens is the most a daily call's lines may weigh (norm.Tokens); a unit over it is read in parts.
// dailyMaxTokens matches the history lane default (16384) so reasoning models have headroom for both thinking and JSON output.
const (
	dailyBatchTokens = 12000
	// dailyOverlapTokens: a unit read in parts gives each part this much of the lines before and after its core.
	dailyOverlapTokens = 1000
	dailyMaxTokens     = 16384
	rewriteMaxTokens   = 4000
)

// dailyParts cuts an admitted unit's shown lines into parts that each fit dailyBatchTokens, in line order. A unit
// that fits is one part with no name ("").
func dailyParts(u *Unit, d triage.Decision) []struct {
	d    triage.Decision
	part string
} {
	type part = struct {
		d    triage.Decision
		part string
	}
	lines := shownLines(d)
	byN := map[int]norm.Line{}
	for _, l := range u.Lines {
		byN[l.N] = l
	}
	total := 0
	for _, n := range lines {
		l := byN[n]
		total += norm.Tokens(l.Speaker+": "+l.Body) + 4
	}
	if total <= dailyBatchTokens || len(lines) < 2 {
		return []part{{d, ""}}
	}
	// Cores of at most dailyBatchTokens − 2×dailyOverlapTokens, each read with up to dailyOverlapTokens of the lines
	// before and after it: a correction, a step or an answer that falls on a cut keeps the
	// words around it. A part is named by its core's range.
	core := dailyBatchTokens - 2*dailyOverlapTokens
	weight := func(n int) int { l := byN[n]; return norm.Tokens(l.Speaker+": "+l.Body) + 4 }
	var out []part
	start, size := 0, 0
	flush := func(end int) { // lines[start:end] is a core
		if end <= start {
			return
		}
		lo, hi := start, end
		for t := 0; lo > 0 && t+weight(lines[lo-1]) <= dailyOverlapTokens; lo-- {
			t += weight(lines[lo-1])
		}
		for t := 0; hi < len(lines) && t+weight(lines[hi]) <= dailyOverlapTokens; hi++ {
			t += weight(lines[hi])
		}
		pd := d
		pd.Shown = map[int]bool{}
		for _, n := range lines[lo:hi] {
			pd.Shown[n] = true
		}
		out = append(out, part{pd, fmt.Sprintf("%d-%d", lines[start], lines[end-1])})
		start, size = end, 0
	}
	for i, n := range lines {
		t := weight(n)
		if size+t > core && i > start {
			flush(i)
		}
		size += t
	}
	flush(len(lines))
	return out
}

// factGate is the daily/8 checks of a fact past its citations: no credential in its words, a category label that is
// one (or none), its wording in the target language (rewritten once already: fixWording). It returns the rejection
// and the categories, which tag the entry (Payload-First: only the fact's own words, never raw quotes).
func (c *Curator) factGate(it schema.Item, ev []store.Evidence, owner []string) (string, []string) {
	return c.factGateWithLang(it, ev, owner, c.language())
}

func (c *Curator) factGateWithLang(it schema.Item, ev []store.Evidence, owner []string, lang string) (string, []string) {
	if slices.ContainsFunc([]string{it.Claim, it.Impact, it.About, it.ImpactObject}, verify.Secret) {
		return verify.SecretFound, nil
	}
	texts := []string{it.Claim, it.Impact}
	cats, ok := categoriesForFacet(entry.World, it.Sensitive, texts...)
	if !ok {
		return verify.Schema, nil
	}
	if strings.TrimSpace(it.Sensitive) == "" {
		// A money notice the model did not label: itemGate drops it as ever (PRIVATE_FINANCE).
		cats = slices.DeleteFunc(cats, func(n string) bool { return n == entry.CatFinance })
	}
	return wordingCheck(factFields(&it), lang, owner), cats
}

// parseTypedEntityRef parses a case-insensitive KB entity reference using either "/" or ":"
// as separator: "people/<id>", "people:<id>", "person/<id>", "person:<id>",
// "projects/<id>", "projects:<id>", "project/<id>", "project:<id>".
// Returned kind is canonicalized to "people" or "projects".
func parseTypedEntityRef(raw string) (kind, id string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	sep := strings.IndexAny(s, "/:")
	if sep <= 0 {
		return "", "", false
	}
	prefix := strings.TrimSpace(s[:sep])
	rest := strings.TrimSpace(s[sep+1:])
	switch {
	case strings.EqualFold(prefix, "person"), strings.EqualFold(prefix, "people"):
		return "people", rest, true
	case strings.EqualFold(prefix, "project"), strings.EqualFold(prefix, "projects"):
		return "projects", rest, true
	}
	return "", "", false
}

// aboutRefersToOwner reports whether a fact's About field points to the owner,
// matching explicit self labels ("self", "me", "owner", "user", "我", "本人", "用户", …)
// as well as any name or alias in owner.
func aboutRefersToOwner(about string, owner []string) bool {
	s := strings.TrimSpace(about)
	if s == "" {
		return false
	}
	if kind, id, ok := parseTypedEntityRef(s); ok && kind == "people" {
		s = id
	}
	if s == "" {
		return false
	}
	switch strings.ToLower(s) {
	case entry.WhoSelf, "me", "myself", "owner", "user", "the owner", "the user",
		norm.Me, "我自己", "自己", "本人", "用户", "主人":
		return true
	}
	q := norm.Q(s)
	if q == "" {
		return false
	}
	for _, o := range owner {
		if oq := norm.Q(o); oq != "" && oq == q {
			return true
		}
	}
	return false
}

// aboutRefersToOwnerWithKnown extends aboutRefersToOwner to also resolve KB person IDs
// ("people/<id>", "people:<id>", "person/<id>", "person:<id>") via k.people[id] when known entities are available.
func aboutRefersToOwnerWithKnown(about string, k *known, owner []string) bool {
	if aboutRefersToOwner(about, owner) {
		return true
	}
	if k == nil || len(k.people) == 0 {
		return false
	}
	kind, id, ok := parseTypedEntityRef(about)
	if !ok || kind != "people" || id == "" {
		return false
	}
	if name := strings.TrimSpace(k.people[id]); name != "" && aboutRefersToOwner(name, owner) {
		return true
	}
	return false
}

// recordingFactAboutOwnerGate checks facts extracted from a recording unit
// (u.Entity == "recordings", isRecordingUnit(u), or speaker.IsAllDayRecording(speakerUnit(u))).
// Because store.Evidence has no Who field, speaker identity is looked up by line number in
// u.Who[e.N]. When it.About refers to the owner, at least one cited line e in ev must satisfy
// u.Who[e.N] == entry.WhoSelf; otherwise the fact is deterministically rejected with
// RejRecordingSelfFactNoSelfSpeaker (never cleared and accepted).
func recordingFactAboutOwnerGate(u *Unit, it schema.Item, ev []store.Evidence, owner []string) string {
	return recordingFactAboutOwnerGateWithKnown(u, nil, it, ev, owner)
}

// recordingFactAboutOwnerGateWithKnown runs recordingFactAboutOwnerGate with optional known-entity
// resolution so facts targeting a KB person ID ("people/<owner-id>" / "person:<owner-id>") that
// maps to the owner's display name are subject to the same self-speaker citation requirement.
func recordingFactAboutOwnerGateWithKnown(u *Unit, k *known, it schema.Item, ev []store.Evidence, owner []string) string {
	if u == nil {
		return ""
	}
	if u.Entity != "recordings" && !isRecordingUnit(u) && !speaker.IsAllDayRecording(speakerUnit(u)) {
		return ""
	}
	if !aboutRefersToOwnerWithKnown(it.About, k, owner) {
		return ""
	}
	for _, e := range ev {
		if u.Who[e.N] == entry.WhoSelf {
			return ""
		}
	}
	return RejRecordingSelfFactNoSelfSpeaker
}

// maxObsField is the longest field of an observation, in characters.
const maxObsField = 240

// Unit refs of the user's own notes and the assistant's memory files (P1's catalogs S7, S6).
const (
	refAboutMe   = "about/me"
	refMemoryPre = "memory/"
)

// unitOrigin is where a unit's entries come from. S6 memory files are T2 assistant notes, never UserOwned.
func unitOrigin(ref string) entry.Origin {
	switch {
	case ref == refAboutMe || strings.HasPrefix(ref, "about/"):
		return entry.SelfReport
	case strings.HasPrefix(ref, refMemoryPre):
		return entry.OriginAssistantNote
	}
	return entry.Behavior
}

// unitSource is a unit's source code. The prefix->code table is the
// single shared provenance.SystemCodeStrict; this legacy reader keeps its
// original loose fallback (empty/unknown reference -> S8) so every existing
// caller and test sees an unchanged return value.
func unitCode(u *Unit) string {
	if code := provenance.SystemCodeStrict(u.Ref, u.Meta.Kind); code != "" {
		return code
	}
	return entry.SrcChat
}

// aiUnit says whether an AI takes part in the unit: the assistant's and agents' sessions, ask_user, the user's notes
// and memory for the AI, a bot chat, or an assistant line in it.
func aiUnit(u *Unit) bool {
	switch unitCode(u) {
	case entry.SrcAssistant, entry.SrcAgent, entry.SrcAsk, entry.SrcAbout, entry.SrcMemory, entry.SrcTools, entry.SrcLedger:
		return true
	}
	if u.Meta.Kind == "bot" || u.Meta.Kind == "assistant" || u.Meta.Kind == "agent" {
		return true
	}
	return slices.ContainsFunc(u.Lines, func(l norm.Line) bool { return l.Speaker == voice.AI })
}

// agentReport: in an agent's session, the agent's own text and its folded work (sources.SpeakerAgent,
// sources.SpeakerWork). They read as "another person" to voice.Role, which knows chat speakers only, but they are
// an agent's report of what a machine did: what a ② entry may rest on.
func agentReport(u *Unit, l norm.Line) bool {
	return unitCode(u) == entry.SrcAgent && (l.Speaker == srcs.SpeakerAgent || l.Speaker == srcs.SpeakerWork)
}

// whoOf is who a line is by (3.2): Unit.Who when the speaker resolution (P4) filled it; until then the user's own
// lines ("我"), the whole of the user's notes, and another speaker whose display name names exactly one member of the
// unit. Anything else is unresolved ("").
func whoOf(u *Unit, k *known, l norm.Line, kind string) string {
	return whoOfAt(u, k, l, kind, l.N)
}

func whoOfAt(u *Unit, k *known, l norm.Line, kind string, windowN int) string {
	if u.Who != nil {
		return u.Who[windowN]
	}
	if unitOrigin(u.Ref) == entry.SelfReport {
		return entry.WhoSelf
	}
	switch voice.Role(l, kind) {
	case voice.RoleUser:
		return entry.WhoSelf
	case voice.RoleOther:
		if k == nil {
			return ""
		}
		// Canonicalize the line's speaker once; the member loop compares each member name against it.
		qSpeaker := norm.Q(l.Speaker)
		var hit []string
		for _, pid := range u.Meta.People {
			if name := k.people[pid]; name != "" && norm.Q(name) == qSpeaker {
				hit = append(hit, pid)
			}
		}
		if len(hit) == 1 {
			return "person:" + hit[0]
		}
	}
	return ""
}

// personOf resolves the person an observation names: a known id ("person:<id>", "people/<id>"), a member of the unit
// by name, or a name exactly one person entry goes by. "" when it cannot be told who it is.
func personOf(u *Unit, k *known, name string) string {
	name = strings.TrimSpace(name)
	if name == "" || k == nil {
		return ""
	}
	if kind, id, ok := parseTypedEntityRef(name); ok && kind == "people" {
		if id != "" && k.people[id] != "" {
			return "person:" + id
		}
		return ""
	}
	var hit []string
	for _, pid := range u.Meta.People {
		if n := k.people[pid]; n != "" && norm.Q(n) == norm.Q(name) {
			hit = append(hit, pid)
		}
	}
	if len(hit) == 1 {
		return "person:" + hit[0]
	}
	if len(hit) == 0 {
		// Called by the given name only ("小明" for "王小明", "Quasar" for "Quasar Mockel"): one member of
		// the unit, else one person on the intersection list; never looked for among everyone the knowledge base
		// has, where given names repeat.
		switch id, n := byGivenName(u.Meta.People, k, name); {
		case n == 1:
			return "person:" + id
		case n > 1:
			return "" // two members go by that given name: it cannot be told which
		}
		if id, n := byGivenName(k.contacts, k, name); n == 1 {
			return "person:" + id
		}
	}
	if len(hit) == 0 {
		var refs []string
		for _, r := range k.byName[norm.Q(name)] {
			if strings.HasPrefix(r, "people/") {
				refs = append(refs, r)
			}
		}
		if len(refs) == 1 {
			return "person:" + strings.TrimPrefix(refs[0], "people/")
		}
	}
	return ""
}

// byGivenName is the one person among ids whose full name name is the given name of: a Han name without its one- or
// two-character surname (at least two characters left), or the first word of a Latin name; and how many there are
// (the id only when exactly one).
func byGivenName(ids []string, k *known, name string) (string, int) {
	if len([]rune(norm.Q(name))) < 2 {
		return "", 0
	}
	found, n := "", 0
	for _, pid := range ids {
		full := k.people[pid]
		if full == "" || pid == found || !givenNameOf(full, name) {
			continue
		}
		found, n = pid, n+1
	}
	if n != 1 {
		return "", n
	}
	return found, 1
}

func givenNameOf(full, name string) bool {
	f, n := []rune(strings.TrimSpace(full)), []rune(strings.TrimSpace(name))
	if len(n) >= 2 && allHan(f) && allHan(n) && len(f) > len(n) && len(f)-len(n) <= 2 {
		return string(f[len(f)-len(n):]) == string(n)
	}
	words := strings.Fields(full)
	return len(words) >= 2 && !allHan(n) && strings.EqualFold(words[0], strings.TrimSpace(name))
}

func allHan(rs []rune) bool {
	for _, r := range rs {
		if !unicode.Is(unicode.Han, r) {
			return false
		}
	}
	return len(rs) > 0
}

// personName is a person's canonical name, for matching it in lines.
func personName(k *known, person string) string {
	if k == nil {
		return ""
	}
	return k.people[strings.TrimPrefix(person, "person:")]
}

// Legacy daily answers store rules and judgements outside Observe. Resolve their owner
// lines with the same per-message authority checks before those answers can be replayed.
func (c *Curator) secondaryOwnerEvidence(w *verify.Window, u *Unit, ev []store.Evidence) bool {
	rows := c.entryEvidenceWith(u, nil, w, false, c.attributeEvidence(u, nil, w, ev), nil)
	return c.state().SecondaryObservation(&entry.Entry{Facet: entry.Interaction, Evidence: rows})
}

// obsEvidence is one checked citation with its attribution.
// windowN holds the window-local line number in verify.Window.All (equal to
// Evidence.N for single-day windows; the composite line index for multi-day packs).
type obsEvidence struct {
	store.Evidence
	who     string
	windowN int
}

func (e obsEvidence) winN() int {
	if e.windowN > 0 {
		return e.windowN
	}
	return e.N
}

func (c *Curator) attributeEvidence(u *Unit, k *known, w *verify.Window, ev []store.Evidence) []obsEvidence {
	out := make([]obsEvidence, 0, len(ev))
	for _, e := range ev {
		e.Quote = verify.Redact(e.Quote)
		wn, l, ok := w.LineFor(e)
		if !ok {
			wn = e.N
			l = w.All[e.N]
		}
		who := whoOfAt(u, k, l, w.Kind, wn)
		if speaker.QuotedIn(w.Kind, l.Body, e.Quote) {
			who = "" // in a quoted mail or a group's quote block: not the sender's words
		}
		out = append(out, obsEvidence{Evidence: e, who: who, windowN: wn})
	}
	return out
}

func (c *Curator) state() *store.State {
	if c == nil || c.St == nil {
		return nil
	}
	return c.St.S
}

// entryOriginVersion labels a rebuilt entry with the prompt version that produced
// its answer (prompt@ruleset). Replaying a stored answer must keep its own
// version instead of stamping the current prompt.
func entryOriginVersion(prompt string) string {
	if strings.TrimSpace(prompt) != "" {
		return strings.TrimSpace(prompt) + "@" + schema.Ruleset
	}
	return schema.DailyPrompt + "@" + schema.Ruleset
}

// unitProvenance builds the optional provenance block for the live daily model
// input through the shared internal/provenance derivation (one table and one
// rule with the history lane). The session class is the same rich classifier
// used to stamp Evidence.SessionClass. It returns nil when no birth-context
// dimension is identifiable, so the input omits the block instead of
// serializing an empty object.
func unitProvenance(u *Unit, st *store.State) *schema.Provenance {
	if u == nil {
		return nil
	}
	return provenance.Derive(provenance.Input{
		Ref:                  u.Ref,
		Kind:                 u.Meta.Kind,
		Name:                 u.Meta.Name,
		Space:                u.Meta.Space,
		Workspace:            unitWorkspace(u, st),
		SessionClass:         UnitSessionClass(u, st),
		SessionClassProvided: true,
	})
}

func (c *Curator) entryEvidence(u *Unit, ev []obsEvidence, reported func(obsEvidence) bool) []entry.Evidence {
	return c.entryEvidenceWith(u, nil, nil, false, ev, reported)
}

func (c *Curator) entryEvidenceWith(u *Unit, k *known, w *verify.Window, isCorrection bool, ev []obsEvidence, reported func(obsEvidence) bool) []entry.Evidence {
	src := unitCode(u)
	origin := unitOrigin(u.Ref)
	st := c.state()
	sessionCls := UnitSessionClass(u, st)
	hint := st.QuoteHint(u.Ref)
	if !sessionCls.Valid() && hint.SessionClass.Valid() && (src != entry.SrcAssistant || hint.SessionClass != entry.SessionDirectHuman) {
		sessionCls = hint.SessionClass
	}
	hintAutomated := hint.ByPersona ||
		hint.SessionClass == entry.SessionScheduled ||
		hint.SessionClass == entry.SessionDispatchedTask ||
		hint.SessionClass == entry.SessionMetaDev ||
		strings.TrimSpace(hint.StickyBy) == entry.ReasonRevokedUnverifiedLegacy ||
		entry.HasWeakTaskTodoPath(hint.Cwd) ||
		strings.EqualFold(strings.TrimSpace(hint.FirstMsgOrigin), "notice") ||
		strings.EqualFold(strings.TrimSpace(hint.FirstMsgRelay), relay.RelayPersonaStrong) ||
		strings.EqualFold(strings.TrimSpace(hint.FirstMsgRelay), "persona_weak") ||
		strings.EqualFold(strings.TrimSpace(hint.FirstMsgRelay), relay.Persona)
	workspace := unitWorkspace(u, st)
	var uLineByN map[int]norm.Line
	if w == nil && u != nil && len(u.Lines) > 0 {
		uLineByN = make(map[int]norm.Line, len(u.Lines))
		for _, l := range u.Lines {
			uLineByN[l.N] = l
		}
	}
	out := make([]entry.Evidence, 0, len(ev))
	for _, e := range ev {
		evDay := e.Day
		if evDay == "" {
			evDay = u.Day
		}
		wn := e.winN()
		x := entry.Evidence{
			Source:       src,
			Ref:          u.Ref,
			Day:          evDay,
			N:            e.N,
			Speaker:      e.Speaker,
			Who:          e.who,
			Role:         e.Role,
			Quote:        e.Quote,
			Era:          u.Era,
			SessionClass: sessionCls,
			Workspace:    workspace,
			Space:        u.Meta.Space,
		}
		if isRecordingUnit(u) {
			x.Ch = entry.ChannelASR
		}
		if reported != nil {
			x.Reported = reported(e)
		}
		lineBody := ""
		lineSpeaker := ""
		if w != nil {
			if l, ok := w.All[wn]; ok {
				lineBody = l.Body
				lineSpeaker = l.Speaker
			}
		} else if uLineByN != nil {
			if l, ok := uLineByN[wn]; ok {
				lineBody = l.Body
				lineSpeaker = l.Speaker
			}
		}
		relayed := strings.HasPrefix(lineBody, relay.RelayedMark)
		trimmedSpk := strings.TrimSpace(e.Speaker)
		trimmedLineSpk := strings.TrimSpace(lineSpeaker)
		unverifiedSpeaker := trimmedSpk == voice.UnverifiedSpeaker || trimmedLineSpk == voice.UnverifiedSpeaker
		nonOwnerSpeaker := !unverifiedSpeaker && (entry.IsNonOwnerOrUnverifiedSpeaker(trimmedSpk) ||
			voice.Automated(trimmedSpk) ||
			(trimmedLineSpk != "" && (entry.IsNonOwnerOrUnverifiedSpeaker(trimmedLineSpk) || voice.Automated(trimmedLineSpk))))
		if nonOwnerSpeaker {
			x.Who = ""
			if x.Role == "" || x.Role == voice.RoleUser {
				x.Role = voice.RoleOther
			}
			if x.SessionClass == entry.SessionDirectHuman {
				x.SessionClass = ""
			}
		}
		if unverifiedSpeaker {
			// The sender may be the owner or another channel human. Keep the row searchable but
			// leave both positive ownership and definitive non-owner markers unset.
			x.Who = ""
			x.Role = ""
			if x.SessionClass == entry.SessionDirectHuman {
				x.SessionClass = ""
			}
		}
		whoAuthDisallowed := u != nil && u.WhoAuthority != nil &&
			(u.WhoAuthority[wn] == entry.AuthReportedByOther ||
				u.WhoAuthority[wn] == entry.AuthAIInferred ||
				u.WhoAuthority[wn] == entry.AuthAutomatedDispatch)
		switch {
		case nonOwnerSpeaker || u.WhoAuthority[wn] == entry.AuthAutomatedDispatch:
			x.Authority = entry.AuthAutomatedDispatch
		case unverifiedSpeaker:
		case origin == entry.SelfReport:
			x.Authority = entry.AuthDirectSelfStatement
		case entry.IsAssistantNote(origin):
			x.Authority = entry.AuthAIInferred
		case sessionCls == entry.SessionScheduled || sessionCls == entry.SessionDispatchedTask || hintAutomated || relayed:
			x.Authority = entry.AuthAutomatedDispatch
		case x.Reported:
			x.Authority = entry.AuthReportedByOther
			x.ReportedBy = reportedSpeakerName(k, e)
		case e.who == entry.WhoSelf && (e.Role == voice.RoleUser || e.Role == ""):
			// A recording unit (source S11) is speech-to-text. Even a first-person line
			// carrying an explicit correction mark or a correction cue ("not A, but B",
			// "搞错了") must never receive the highest AuthDirectSelfCorrection level:
			// it stays AuthDirectSelfStatement (the recording's own direct statement)
			// and ChannelOf maps the recording source to ChannelASR regardless of the
			// cue. The correction level is reserved for non-speech direct human lines.
			// The speaker resolver already assigns only AuthDirectSelfStatement to
			// recording self lines, so this branch is the single remaining upgrade path.
			//
			// isRecordingUnit detects recording units by every available signal — the
			// S11 source / standard "recordings/" Ref, the KB entity kind, and the
			// adapter meta kind aliases — so a recording unit with a non-standard Ref
			// that unitCode() maps to another source code cannot bypass this check.
			directRoleOK := e.Role == voice.RoleUser || (e.Role == "" && (trimmedSpk == "" || trimmedSpk == norm.Me))
			directSourceOK := src != entry.SrcTools && src != entry.SrcLedger && src != entry.SrcMemory
			directSessionOK := sessionCls != entry.SessionMetaDev &&
				!(src == entry.SrcAgent && sessionCls != entry.SessionDirectHuman)
			if !isRecordingUnit(u) && strings.TrimSpace(u.SelfOff) == "" && !whoAuthDisallowed &&
				directRoleOK && directSourceOK && directSessionOK &&
				!isNonDirectCorrectionText(lineBody, e.Quote) &&
				(isCorrection || hasVerifiableCorrectionCue(e.Quote, lineBody)) {
				x.Authority = entry.AuthDirectSelfCorrection
			} else {
				x.Authority = entry.AuthDirectSelfStatement
			}
		case e.Role == voice.RoleAssistant || e.Role == voice.RoleAgentDraft || e.Role == voice.RoleBot:
			x.Authority = entry.AuthAIInferred
		}
		if u != nil && x.Authority == "" && !unverifiedSpeaker && u.WhoAuthority != nil {
			if ua := u.WhoAuthority[wn]; ua.Valid() {
				x.Authority = ua
				if ua == entry.AuthReportedByOther {
					x.Reported = true
				}
			}
		}
		if u != nil && u.WhoReportedBy != nil && (x.Reported || x.Authority == entry.AuthReportedByOther) {
			if rb := strings.TrimSpace(u.WhoReportedBy[wn]); rb != "" {
				x.ReportedBy = rb
			}
		}
		if u != nil && u.StaleFetchedAt != "" {
			x.Note = "stale_body:" + u.StaleFetchedAt
		}
		out = append(out, x)
	}
	return out
}

func reportedSpeakerName(k *known, e obsEvidence) string {
	if e.who != "" && e.who != entry.WhoSelf {
		if n := personName(k, e.who); n != "" {
			return n
		}
	}
	return strings.TrimSpace(e.Speaker)
}

// own are the user's own lines among the evidence: attributed to the user and written by them (not an agent's
// draft posted under their name, not the AI's). The user's notes are the user's throughout.
func own(u *Unit, ev []obsEvidence) []obsEvidence {
	var out []obsEvidence
	for _, e := range ev {
		if e.who == entry.WhoSelf && (e.Role == voice.RoleUser || unitOrigin(u.Ref) == entry.SelfReport) {
			out = append(out, e)
		}
	}
	return out
}

// selfCheck: the observation rests on the user's own words (③④⑥, the user's asks of the AI). It returns the user's
// lines (the evidence kept) or the rejection.
func selfCheck(u *Unit, ev []obsEvidence) ([]obsEvidence, string) {
	mine := own(u, ev)
	if len(mine) == 0 {
		if slices.ContainsFunc(ev, func(e obsEvidence) bool {
			return e.Role == voice.RoleAssistant || e.Role == voice.RoleAgentDraft || e.Role == voice.RoleBot
		}) {
			return nil, verify.AssistantSource // the words are only in the AI's (or an agent's, a bot's) text
		}
		return nil, obsNotSelf
	}
	if !slices.ContainsFunc(mine, func(e obsEvidence) bool { return !voice.Agreement(e.Quote) }) {
		return nil, obsAgreementOnly
	}
	return mine, ""
}

// obsFields are an observation's own words, by name: what the language checks read and the rewrite gets.
// The process structure's list items are fields of their own ("step_0", "anti_pattern_1"): the wording check,
// the secret scan, the length check and the rewrite all see every step and warning, not only the joined choice.
func obsFields(o *schema.Observation) map[string]*string {
	fields := map[string]*string{"text": &o.Text, "situation": &o.Situation, "choice": &o.Choice, "rejected": &o.Rejected,
		"why": &o.Why, "exception": &o.Exception, "pitfall": &o.Pitfall, "fix": &o.Fix, "action": &o.Impact.Action,
		"principle": &o.Principle, "hint": &o.Hint, "task_hint": &o.TaskHint, "exit_criteria": &o.ExitCriteria}
	for i := range o.Steps {
		fields[fmt.Sprintf("step_%d", i)] = &o.Steps[i]
	}
	for i := range o.AntiPatterns {
		fields[fmt.Sprintf("anti_pattern_%d", i)] = &o.AntiPatterns[i]
	}
	return fields
}

func factFields(it *schema.Item) map[string]*string {
	return map[string]*string{"claim": &it.Claim, "impact": &it.Impact}
}

// wordingCheck is the language check over fields (design 5.0): mainly in the target language, and never speaking
// of the user in the first person, as "owner", or by the user's name.
func wordingCheck(fields map[string]*string, lang string, owner []string) string {
	var all []string
	for _, name := range sortedKeys(fields) {
		if v := strings.TrimSpace(*fields[name]); v != "" {
			all = append(all, v)
		}
	}
	text := strings.Join(all, "\n")
	if !norm.InLanguage(text, lang) || norm.HasScriptContamination(text, lang) {
		return obsLanguage
	}
	if norm.SelfReference(text, lang) {
		return obsSelfWord
	}
	bare := norm.StripQuoted(text)
	for _, o := range voice.Names(owner) {
		if utf8.RuneCountInString(o) >= 2 && voice.Mentions(bare, []string{o}) {
			return obsSelfWord
		}
	}
	return ""
}

// rewriter asks once more for the wording of items the language checks rejected (nil: no second asking, they are
// dropped).
type rewriter func(in schema.RewriteInput) (schema.RewriteOutput, bool)

// categoriesForFacet implements Payload-First sensitivity classification.
// For work-methodology facets (interaction, tools, workflow, judgement), a model label is accepted only when the
// entry's own payload texts match entry.PayloadCategories, preventing tone- or topic-based false positives.
// For world/people/persona, a valid model label is vetted against negative guards (fictional character context,
// wearable/health-device API quota errors, legal_id false positives) and personal-cue requirements before combining
// with entry.PayloadCategories.
func categoriesForFacet(facet entry.Facet, label string, texts ...string) (cats []string, ok bool) {
	label = strings.ToLower(strings.TrimSpace(label))
	modelCat := ""
	if label != "" {
		modelCat = entry.CategoryOf(label)
		if modelCat == "" {
			return nil, false
		}
	}
	payload := entry.PayloadCategories(facet, texts...)
	if entry.IsWorkMethodFacet(facet) {
		return payload, true
	}
	if modelCat != "" && acceptNonWorkModelCat(modelCat, payload, texts...) {
		cats = append(cats, modelCat)
	}
	for _, n := range payload {
		if !slices.Contains(cats, n) {
			cats = append(cats, n)
		}
	}
	return cats, true
}

func acceptNonWorkModelCat(modelCat string, payload []string, texts ...string) bool {
	if slices.Contains(payload, modelCat) {
		return true
	}
	switch modelCat {
	case entry.CatRelationships:
		if entry.IsFictionContext(texts...) {
			return false
		}
		return entry.HasPersonalRelationshipCue(texts...)
	case entry.CatHealth:
		if entry.IsAPIQuotaContext(texts...) && !entry.HasClinicalHealthPayload(texts...) {
			return false
		}
		return entry.HasPersonalHealthCue(texts...)
	case entry.CatLegalID:
		return !entry.LegalIDFalsePositive(texts...)
	default:
		return true
	}
}

// CategoriesOf is Payload-First category tagging for callers (such as memsrc.Tags) reading entries tagged before 0.4.0.
func CategoriesOf(label string, texts ...string) ([]string, bool) {
	return categoriesForFacet("", label, texts...)
}

// tagCategories adds categories to an entry, as tagged by the plugin's model reading and rules.
func tagCategories(e *entry.Entry, cats []string) {
	e.Tagged = true
	for _, n := range cats {
		e.AddCategory(n, entry.ByModel)
	}
}

// scopesOf turns an observation's scope into entry scopes: global, or a project, runtime or object.
// E2 keeps this writing exactly as main: an empty model scope is filled with the
// global default here; the transition marker Entry.ScopeDefaulted records that
// the global was default-filled (set in ingestObservations from the answer's
// prompt version and the raw scope). Existing readers see unchanged scopes.
func scopesOf(f entry.Facet, scope, object string, k *known) []entry.Scope {
	scope = strings.TrimSpace(scope)
	switch q := norm.Q(scope); {
	case q == "" || globalScope(scope):
		if f == entry.Tools && strings.TrimSpace(object) != "" {
			return []entry.Scope{{Kind: entry.ScopeObject, Name: strings.TrimSpace(object)}}
		}
		return []entry.Scope{{Kind: entry.ScopeGlobal}}
	case f == entry.Tools:
		return []entry.Scope{{Kind: entry.ScopeObject, Name: scope}}
	case runtimeName(q):
		return []entry.Scope{{Kind: entry.ScopeRuntime, Name: scope}}
	case k != nil && slices.ContainsFunc(k.byName[q], func(r string) bool { return strings.HasPrefix(r, "projects/") }):
		return []entry.Scope{{Kind: entry.ScopeProject, Name: scope}}
	}
	return []entry.Scope{{Kind: entry.ScopeProject, Name: scope}}
}

// runtimeName says whether a canonical scope names an assistant or agent runtime. q is the canonical form
// from norm.Q (lower-cased, whitespace/punctuation removed), so the candidates are canonical tokens too; the
// prefix match covers each runtime's variants and suffixed ids (claude-code, cursor-cli, dsh-files, pi-web,
// traex, grok-chat, antigravity-desktop, managed-agents…). Every runtime Persona can launch or read is listed:
// a missing id made its rules fall into ScopeProject instead of ScopeRuntime.
func runtimeName(q string) bool {
	for _, r := range []string{
		"persona", "助手", "assistant",
		"claudecode", "claude",
		"codex",
		"agy", "antigravity",
		"dsh",
		"pi",
		"trae", "traex",
		"omp",
		"opencode",
		"grok",
		"hermes",
		"paseo",
		"cursor",
		"managedagents",
		"gemini", "amp",
		"agent",
	} {
		rq := norm.Q(r)
		if q == rq || strings.HasPrefix(q, rq) {
			return true
		}
	}
	return false
}

// observation is one observation checked: the entry to keep, or the rejection.
type observation struct {
	e              *entry.Entry
	rej            string
	note           string // what the rejection is about, for the log (the detail no line has)
	domainInferred bool   // true when o.Domain was absent and deterministically inferred
	firstDay       string // earliest cited day across kept evidence (for multi-day windows)
	lastDay        string // latest cited day across kept evidence (for multi-day windows)
}

func normalizeHubSpaceDomain(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case entry.Work, "workspace":
		return entry.Work
	case entry.Life, "personal":
		return entry.Life
	case entry.Health:
		return entry.Health
	case entry.General:
		return entry.General
	default:
		return ""
	}
}

// isLifeSpaceForUnit resolves whether u's space is a life/health space using the
// Hub-resolved u.Meta.SpaceDomain when provided. Legacy slug inference runs only
// at the interface layer when an older Hub omits space_domain.
func isLifeSpaceForUnit(u *Unit) bool {
	if u == nil {
		return false
	}
	space := strings.TrimSpace(u.Meta.Space)
	if strings.EqualFold(space, entry.Health) {
		return true
	}
	if dom := normalizeHubSpaceDomain(u.Meta.SpaceDomain); dom != "" {
		return dom == entry.Life || dom == entry.Health
	}
	return isPersonalLifeSpace(space)
}

func isPersonalLifeSpace(space string) bool {
	s := strings.ToLower(strings.TrimSpace(space))
	if s == "" {
		return false
	}
	if len(entry.SpaceDefaults(s)) > 0 {
		return true
	}
	switch s {
	case "life", "personal", "family", "home", "finance", "emotion", "relationships":
		return true
	}
	return false
}

func isLifePersonaType(f entry.Facet, typ string) bool {
	if f != entry.Persona {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "interest", "interests", "hobby", "hobbies", "lifestyle", "non_work", "non_work_interests",
		"health", "family", "personal", "emotion", "finance":
		return true
	}
	return false
}

// inferObservationDomain deterministically infers work vs life when a model leaves domain blank.
// Invalid non-empty enum values remain strictly rejected by checkObservation.
func inferObservationDomain(u *Unit, f entry.Facet, sessionCls entry.SessionClass, o schema.Observation) string {
	src := ""
	kind := ""
	hasProject := false
	if u != nil {
		src = unitCode(u)
		kind = strings.ToLower(strings.TrimSpace(u.Meta.Kind))
		hasProject = len(u.Meta.Projects) > 0
	}
	// Rule 1: coding-agent / tool segments / todos / ledger / code review / named work project -> work.
	if src == entry.SrcTools || src == entry.SrcTodo || src == entry.SrcLedger ||
		(src == entry.SrcAgent && sessionCls != entry.SessionDirectHuman) ||
		kind == "segments" || kind == "code" ||
		(hasProject && !isLifeSpaceForUnit(u)) {
		return entry.Work
	}
	// Rule 2: personal life space or non-work-method sensitive/interest payload -> life.
	if !entry.IsWorkMethodFacet(f) {
		if isLifeSpaceForUnit(u) || isLifePersonaType(f, o.Type) {
			return entry.Life
		}
		if sens := strings.TrimSpace(o.Sensitive); sens != "" && entry.CategoryOf(sens) != "" {
			return entry.Life
		}
		if len(entry.PayloadCategories(f, o.Text, o.Situation, o.Choice, o.Why)) > 0 {
			return entry.Life
		}
	}
	// Rule 3: default to work.
	return entry.Work
}

// checkObservation runs every check but the wording on one observation and builds its entry.
func (c *Curator) checkObservation(w *verify.Window, u *Unit, k *known, tier string, o schema.Observation, langOverride ...string) observation {
	lang := c.language()
	if len(langOverride) > 0 && strings.TrimSpace(langOverride[0]) != "" {
		lang = strings.TrimSpace(langOverride[0])
	}
	f := entry.Facet(strings.TrimSpace(o.Facet))
	bad := func(code string) observation { return observation{rej: code} }
	if f == entry.Workflow {
		if !normalizeWorkflowObservation(&o) {
			return bad(verify.Schema)
		}
		applyWorkflowFallbacks(&o)
	} else {
		// The structure belongs to process observations only.
		o.WorkflowKind, o.TaskType, o.TaskHint, o.ExitCriteria = "", "", "", ""
		o.Steps, o.AntiPatterns = nil, nil
	}
	if o.Confidence == "" {
		o.Confidence = "medium" // a smaller model leaves it out now and then; the schema count still says so
	}
	if strings.TrimSpace(o.Text) == "" {
		// Some models fill a judgement's or a way's fields and leave the sentence out: the sentence is the fields'
		// own words put together (nothing added); without the fields it stays a schema rejection.
		o.Text = textFromFields(f, o, lang)
	}
	if !f.Valid() || f == entry.World || strings.TrimSpace(o.Text) == "" ||
		!slices.Contains([]string{"high", "medium", "low"}, o.Confidence) {
		return bad(verify.Schema)
	}
	sessionCls := UnitSessionClass(u, c.state())
	rawDomain := strings.ToLower(strings.TrimSpace(o.Domain))
	domainInferred := false
	switch rawDomain {
	case entry.Work, entry.Life:
		o.Domain = rawDomain
	case "":
		o.Domain = inferObservationDomain(u, f, sessionCls, o)
		domainInferred = true
	default:
		return bad(verify.Schema)
	}
	for _, p := range obsFields(&o) {
		if utf8.RuneCountInString(*p) > maxObsField {
			return bad(verify.Schema)
		}
	}
	if o.IsSoftwareSpec && f != entry.Tools {
		// Software, prompt, and agent specs flagged by daily/20 are never kept as user persona, workflow, or interaction.
		return bad(obsFacetNotAllowed)
	}
	origin := unitOrigin(u.Ref)
	src := unitCode(u)
	isAgentOrTools := src == entry.SrcAgent || src == entry.SrcTools || u.Meta.Kind == "agent" || u.Meta.Kind == "segments"
	if (IsScheduledUnit(*u) || sessionCls == entry.SessionScheduled) && (f == entry.Workflow || f == entry.Persona || f == entry.Judgement || f == entry.Interaction) {
		return bad(obsCronPrompt)
	}
	switch {
	case origin == entry.SelfReport && f != entry.Interaction && f != entry.Tools && f != entry.Persona:
		return bad(obsFacetNotAllowed) // what the user says about how they choose is not how they choose (4.1, 4.3)
	case entry.IsAssistantNote(origin) || src == entry.SrcMemory:
		return bad(obsFacetNotAllowed)
	case isAgentOrTools && (sessionCls == entry.SessionDispatchedTask || sessionCls == entry.SessionMetaDev) &&
		(f == entry.Persona || f == entry.Workflow || f == entry.People || f == entry.Judgement):
		// Dispatched tasks and meta-dev sessions block supervisor hallucination and software-spec bleed.
		return bad(obsFacetNotAllowed)
	case isAgentOrTools && sessionCls != entry.SessionDirectHuman &&
		(f == entry.Persona || f == entry.Workflow && sessionCls != entry.SessionCodingAgent || f == entry.People):
		// Coding-agent workflow has a narrow direct-user-demonstration exception,
		// applied after attribution below. Persona and people cards, and workflow
		// from every other non-direct session class, stay blocked.
		return bad(obsFacetNotAllowed)
	case tier == triage.TierBackground && f != entry.People && f != entry.Persona:
		return bad(verify.TierNotAllowed)
	}
	// Secrets: never in the entry's own words.
	all := []string{o.Type, o.Object, o.Scope, o.Person}
	for _, p := range obsFields(&o) {
		all = append(all, *p)
	}
	if o.Commitment != nil {
		all = append(all, o.Commitment.What)
	}
	if slices.ContainsFunc(all, verify.Secret) {
		return bad(verify.SecretFound)
	}
	cited, rej, flags := w.Evidence(o.Evidence)
	if rej != "" {
		return bad(rej)
	}
	if (f == entry.Workflow || f == entry.Persona || f == entry.Judgement || f == entry.Interaction) && len(cited) > 0 {
		allCron := true
		for _, x := range cited {
			_, l, _ := w.LineFor(x)
			lineBody := strings.TrimPrefix(l.Body, relay.RelayedMark)
			if !IsCronOrScheduledPrompt(x.Quote) && !IsCronOrScheduledPrompt(lineBody) {
				allCron = false
				break
			}
		}
		if allCron {
			return bad(obsCronPrompt)
		}
	}
	if p := personOf(u, k, o.Person); f == entry.People && p != "" {
		// A person card's names, numbers and times are in the lines it cites (F1, 9.5). Whom it is about is checked
		// below.
		if cited, rej = w.Supply(o.Text, cited, personName(k, p), o.Person); rej != "" {
			return observation{rej: rej, note: w.Missing}
		}
	}
	ev := c.attributeEvidence(u, k, w, cited)
	if f == entry.Interaction || f == entry.Workflow || f == entry.Persona || f == entry.Judgement {
		ev = slices.DeleteFunc(ev, func(x obsEvidence) bool { return u.WhoAuthority[x.winN()] == entry.AuthAutomatedDispatch })
		if len(ev) == 0 {
			return bad(obsFacetNotAllowed)
		}
	}
	e := &entry.Entry{Facet: f, Grain: entry.Action, Type: strings.TrimSpace(o.Type), Text: strings.TrimSpace(o.Text),
		Situation: strings.TrimSpace(o.Situation), Choice: strings.TrimSpace(o.Choice), Rejected: strings.TrimSpace(o.Rejected),
		Why: strings.TrimSpace(o.Why), Exception: strings.TrimSpace(o.Exception), Object: strings.TrimSpace(o.Object),
		Pitfall: strings.TrimSpace(o.Pitfall), Fix: strings.TrimSpace(o.Fix), Inferred: o.Inferred, Domain: o.Domain,
		WorkflowKind: o.WorkflowKind, TaskType: o.TaskType, TaskHint: o.TaskHint,
		Steps: slices.Clone(o.Steps), AntiPatterns: slices.Clone(o.AntiPatterns), ExitCriteria: o.ExitCriteria,
		Impact: entry.Impact{Moment: strings.TrimSpace(o.Impact.Moment), Action: strings.TrimSpace(o.Impact.Action), Object: strings.TrimSpace(o.Impact.Object)},
		Origin: origin, OriginVersion: schema.DailyPrompt + "@" + schema.Ruleset,
		Scopes: scopesOf(f, o.Scope, o.Object, k), Flags: flags}
	var kept []obsEvidence
	var reportedOf func(obsEvidence) bool
	switch f {
	case entry.Interaction, entry.Judgement, entry.Workflow, entry.Persona:
		if f == entry.Interaction && !aiUnit(u) {
			return bad(obsNotToAI) // an instruction to a person is not how the user works with the AI
		}
		if kept, rej = selfCheck(u, ev); rej != "" {
			return bad(rej)
		}
		groundOn := kept // the lines the observation must stand on
		directCorrection := hasDirectUserCorrectionForUnit(c.state(), u, w, kept, o)
		if isAgentOrTools && (sessionCls == entry.SessionCodingAgent || sessionCls == "") && f == entry.Judgement {
			// Coding-agent or unverified S3/S4 may only write judgement when the user directly typed a non-relayed correction.
			if !directCorrection {
				return bad(obsFacetNotAllowed)
			}
		}
		if isAgentOrTools && (sessionCls == entry.SessionDispatchedTask || sessionCls == entry.SessionMetaDev) && f == entry.Interaction {
			// Dispatched tasks and meta-dev sessions only accept non-relayed direct user corrections into interaction,
			// and meta-dev blocks software-spec statements from leaking as user habits.
			if !directCorrection || (sessionCls == entry.SessionMetaDev && isMetaDevSoftwareSpec(o)) {
				return bad(obsFacetNotAllowed)
			}
		}
		if f == entry.Workflow {
			if sessionCls == entry.SessionCodingAgent || (isAgentOrTools && sessionCls == "") {
				if !codingAgentWorkflowAllowedForUnit(c.state(), u, w, kept, o) {
					return bad(obsFacetNotAllowed)
				}
				e.Flags = appendFlag(e.Flags, entry.FlagWorkflowDirectDemo)
			}
			// A discussion may cite the proposal from another person or the
			// assistant as stimulus, but the user's own modification or ruling
			// must remain substantive primary evidence.
			if len(ev) > len(kept) && !hasSubstantiveWorkflowRulingForUnit(c.state(), u, w, kept, o) {
				return bad(obsNotSelf)
			}
			// Grounding reads the user's own lines only in a coding-agent session: the assistant's
			// wording never grounds (nor exempts) a workflow there. Stimulus rows are attached after.
			groundOn = kept
			kept = withWorkflowStimulus(kept, ev)
			if sessionCls != entry.SessionCodingAgent && !(isAgentOrTools && sessionCls == "") {
				groundOn = kept
			}
		}
		if f != entry.Persona {
			if (f == entry.Judgement || f == entry.Workflow || f == entry.Interaction) && e.Choice == "" {
				return bad(verify.Schema)
			}
			if (f == entry.Judgement || f == entry.Workflow) && generic(e.Choice) {
				return bad(judgementGeneric)
			}
			var quotes []string
			for _, x := range groundOn {
				quotes = append(quotes, x.Quote)
			}
			switch grounded(e.Text+e.Situation+e.Choice+e.Rejected+e.Why, strings.Join(quotes, ""), minGrounded) {
			case groundedNo:
				return bad(judgementUngrounded) // shares nothing with the user's words it cites
			case groundedWeak:
				e.Flags = append(e.Flags, lowGrounding)
			}
		}
	case entry.Tools:
		if e.Object == "" {
			return bad(verify.Schema)
		}
		// The user's word, the AI's or an agent's report of what a machine did, a bot's alert: any attributable line.
		// Another person's line that cannot be told whose it is goes.
		for _, x := range ev {
			if x.who != "" || x.Role == voice.RoleAssistant || x.Role == voice.RoleAgentDraft || x.Role == voice.RoleBot || origin != entry.Behavior ||
				agentReport(u, w.All[x.winN()]) {
				kept = append(kept, x)
			}
		}
		if len(kept) == 0 {
			return bad(obsUnattributed)
		}
		if e.Fix != "" && !slices.ContainsFunc(kept, func(x obsEvidence) bool { return w.All[x.winN()].Speaker != srcs.SpeakerWork }) {
			return bad(obsFacetNotAllowed)
		}
		if !slices.ContainsFunc(kept, func(x obsEvidence) bool { return !voice.Agreement(x.Quote) }) {
			return bad(obsAgreementOnly)
		}
	case entry.People:
		person := personOf(u, k, o.Person)
		if person == "" {
			return bad(obsPersonUnknown)
		}
		part := strings.TrimSpace(o.Part)
		if part == "" {
			part = entry.PartFact
		}
		if !slices.Contains([]string{entry.PartFact, entry.PartUserEval, entry.PartInferred, entry.PartCommitment}, part) {
			return bad(verify.Schema)
		}
		e.Person, e.Part = person, part
		name := personName(k, person)
		for _, x := range ev {
			switch {
			case x.who == person, x.who == entry.WhoSelf && x.Role == voice.RoleUser:
				kept = append(kept, x) // by them, or the user speaking of them
			case x.who != "" && x.Role == voice.RoleOther && name != "" && norm.Contains(w.All[x.winN()].Body, name):
				kept = append(kept, x) // someone else speaking of them by name: reported
			}
		}
		if len(kept) == 0 {
			return bad(obsUnattributed)
		}
		reportedOf = func(x obsEvidence) bool { return x.who != person && x.who != entry.WhoSelf }
		e.ReportedOnly = !slices.ContainsFunc(kept, func(x obsEvidence) bool { return !reportedOf(x) })
		switch part {
		case entry.PartUserEval:
			if !slices.ContainsFunc(kept, func(x obsEvidence) bool { return x.who == entry.WhoSelf && !voice.Agreement(x.Quote) }) {
				return bad(obsEvalNotSelf)
			}
		case entry.PartInferred:
			e.Inferred = true
		case entry.PartCommitment:
			if o.Commitment == nil || strings.TrimSpace(o.Commitment.What) == "" {
				return bad(verify.Schema)
			}
			party := func(s string) string {
				if s = strings.TrimSpace(s); s == "" || strings.EqualFold(s, "me") || s == entry.WhoSelf || w.IsOwner(s) || voice.Generic(s) {
					return entry.WhoSelf
				}
				return personOf(u, k, s)
			}
			from, to := party(o.Commitment.From), party(o.Commitment.To)
			if from == "" || to == "" || (from != person && to != person) {
				return bad(verify.Schema)
			}
			if !slices.ContainsFunc(kept, func(x obsEvidence) bool { return x.who == from }) {
				return bad(verify.SpeakerMismatch) // a promise rests on the line of whoever promised
			}
			e.Commitment = &entry.Commitment{From: from, To: to, What: strings.TrimSpace(o.Commitment.What), Due: strings.TrimSpace(o.Commitment.Due)}
		}
	}
	if rej := impactCheck(f, e.Part, o.Impact, e.Text); rej != "" {
		return bad(rej)
	}
	// Fail-closed correction verification: never trust the model's Type=="correction"
	// tag without verifiable direct user correction evidence from per-message owner
	// provenance. Untrusted sessions (dispatched/meta_dev/scheduled), S6 notes, and
	// plain statements degrade to ordinary statements/rules so they cannot earn
	// AuthDirectSelfCorrection, enter Band 0, record RelViolation, or auto-supersede.
	if strings.EqualFold(e.Type, "correction") {
		keepCorrection := !entry.IsAssistantNote(origin) &&
			!sessionCls.IsUntrusted() &&
			!unitHintAutomated(c.state(), u) &&
			hasDirectUserCorrectionForUnit(c.state(), u, w, kept, o)
		if !keepCorrection {
			if f == entry.Interaction {
				e.Type = entry.LedgerKindRule
			} else {
				e.Type = ""
			}
		}
	}
	e.Evidence = c.entryEvidenceWith(u, k, w, false, kept, reportedOf)
	if c.state().SecondaryObservation(e) {
		return bad(obsFacetNotAllowed)
	}
	if rb := strings.TrimSpace(o.ReportedBy); rb != "" {
		for i := range e.Evidence {
			if e.Evidence[i].Reported && e.Evidence[i].ReportedBy == "" {
				e.Evidence[i].ReportedBy = rb
			}
		}
	}
	if ref := strings.TrimSpace(o.LedgerRef); ref != "" {
		e.LedgerRef = ref
	}
	if (f == entry.Persona || f == entry.Workflow || f == entry.People) && entry.IsUntrustedAgentOnly(e) {
		return bad(obsFacetNotAllowed)
	}
	// Pure interaction anti-misread guardrails without concrete private disclosures are exempt from sensitive eviction.
	if (o.GuardrailExempt || strings.EqualFold(e.Type, entry.LedgerKindGuardrail)) && entry.CanExemptGuardrail(&entry.Entry{
		Facet:           e.Facet,
		Type:            e.Type,
		Text:            e.Text,
		Situation:       e.Situation,
		Choice:          e.Choice,
		Rejected:        e.Rejected,
		Why:             e.Why,
		Exception:       e.Exception,
		Object:          e.Object,
		Pitfall:         e.Pitfall,
		Fix:             e.Fix,
		GuardrailExempt: true,
	}) {
		e.GuardrailExempt = true
		e.Flags = appendFlag(e.Flags, entry.FlagGuardrailExempt)
	}
	// Payload-First classification: inspect only the entry's own payload fields, never raw Evidence quotes.
	cats, ok := categoriesForFacet(f, o.Sensitive, e.PayloadTexts()...)
	if !ok {
		return bad(verify.Schema)
	}
	if e.GuardrailExempt {
		e.Tagged = true
		e.SanitizeGuardrailCategories()
	} else {
		tagCategories(e, cats) // kept and tagged; the exits decide by category and scene
		e.TagSpace(u.Meta.Space)
	}
	if entry.IsAdhocIncidentShell(e) || entry.IsAssistantReportingScript(e) {
		entry.ApplyMemoryClassV06(e, entry.ClassEphemeral)
	} else if entry.IsWorkMethodFacet(f) {
		mc := entry.ClassifyMemoryClassV06(e)
		switch mc {
		case entry.ClassEnvProcedure, entry.ClassWorkflowPolicy, entry.ClassEphemeral:
			entry.ApplyMemoryClassV06(e, mc)
		case entry.ClassUniversalContract:
			if f == entry.Interaction && (e.GuardrailExempt || o.Durable || strings.EqualFold(e.Type, entry.LedgerKindGuardrail)) {
				entry.ApplyMemoryClassV06(e, entry.ClassUniversalContract)
			} else if f != entry.Interaction {
				entry.ApplyMemoryClassV06(e, entry.ClassUniversalContract)
			}
		}
	} else if entry.ClassifyOpsRunbook(e) {
		entry.ApplyMemoryClassV06(e, entry.ClassEnvProcedure)
	}
	if o.Durable {
		e.Flags = append(e.Flags, flagDurable)
	}
	e.Leverage = (&entry.Leverage{Reach: o.Reach, Horizon: o.Horizon, Principle: o.Principle,
		PrincipleInferred: o.PrincipleInferred, Dimension: o.Dimension, Hint: o.Hint}).Normalize()
	if o.Confidence == "low" && !slices.Contains(e.Flags, verify.LowConfidence) {
		e.Flags = append(e.Flags, verify.LowConfidence)
	}
	e.Clock = entry.ClockOf(e)
	firstDay, lastDay := obsEvidenceDaySpan(kept, u.Day)
	return observation{e: e, domainInferred: domainInferred, firstDay: firstDay, lastDay: lastDay}
}

func obsEvidenceDaySpan(kept []obsEvidence, fallback string) (string, string) {
	first, last := "", ""
	for _, x := range kept {
		d := x.Day
		if d == "" {
			d = fallback
		}
		if d == "" {
			continue
		}
		if first == "" || d < first {
			first = d
		}
		if last == "" || d > last {
			last = d
		}
	}
	if first == "" {
		return fallback, fallback
	}
	return first, last
}

func isNonDirectCorrectionText(lineBody, quote string) bool {
	for _, raw := range []string{lineBody, quote} {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if strings.HasPrefix(s, relay.RelayedMark) {
			return true
		}
		clean := strings.TrimPrefix(s, relay.RelayedMark)
		if own, pasted := relay.SplitPaste(clean); pasted > 0 && strings.TrimSpace(own) == "" {
			return true
		}
		if relay.Classify(clean) != relay.None ||
			IsSupervisorForwardPrompt(clean) ||
			IsCronOrScheduledPrompt(clean) ||
			voice.GhostWritten(clean) ||
			voice.Pasted(clean) ||
			voice.Relayed(clean) ||
			entry.IsRelayedOrNonDirectQuote(clean) {
			return true
		}
	}
	if strings.TrimSpace(quote) != "" && voice.Agreement(quote) {
		return true
	}
	return false
}

func isDirectSelfUserLine(w *verify.Window, x obsEvidence) (string, bool) {
	if x.who != entry.WhoSelf || x.Role != voice.RoleUser {
		return "", false
	}
	if entry.IsNonOwnerOrUnverifiedSpeaker(x.Speaker) || voice.Automated(x.Speaker) {
		return "", false
	}
	lineBody := ""
	if w != nil {
		if line, ok := w.All[x.winN()]; ok {
			if entry.IsNonOwnerOrUnverifiedSpeaker(line.Speaker) || voice.Automated(line.Speaker) {
				return "", false
			}
			if line.Speaker != "" && line.Speaker != norm.Me && voice.Role(line, w.Kind) != voice.RoleUser {
				return "", false
			}
			lineBody = line.Body
		}
	}
	if isNonDirectCorrectionText(lineBody, x.Quote) {
		return "", false
	}
	if voice.Agreement(x.Quote) {
		return "", false
	}
	return lineBody, true
}

func matchesDirectCorrectionCueText(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || voice.Agreement(s) || isNonDirectCorrectionText(s, "") {
		return false
	}
	return fastCue.MatchString(s) ||
		fastExpandedCue.MatchString(s) ||
		fastDecisionCue.MatchString(s) ||
		entry.HasDirectCorrectionCue(s)
}

func splitCueSentences(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	var out []string
	var cur strings.Builder
	rs := []rune(s)
	flush := func() {
		if seg := strings.TrimSpace(cur.String()); seg != "" {
			out = append(out, seg)
		}
		cur.Reset()
	}
	for i, r := range rs {
		cur.WriteRune(r)
		switch r {
		case '\n', '。', '！', '？', '!', '?':
			flush()
		case '.':
			if i+1 == len(rs) || unicode.IsSpace(rs[i+1]) {
				flush()
			}
		}
	}
	flush()
	return out
}

func isShortExasperatedPrompt(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > 80 {
		return false
	}
	return fastCue.MatchString(s) && (strings.HasSuffix(s, "?") || strings.HasSuffix(s, "？") || strings.HasSuffix(s, "!") || strings.HasSuffix(s, "！"))
}

func hasVerifiableCorrectionCue(quote, lineBody string) bool {
	if matchesDirectCorrectionCueText(quote) {
		return true
	}
	lb := strings.TrimSpace(lineBody)
	if lb == "" {
		return false
	}
	ownLine, _ := relay.SplitPaste(lb)
	ownLine = strings.TrimSpace(ownLine)
	if ownLine == "" || isNonDirectCorrectionText(ownLine, "") {
		return false
	}
	q := strings.TrimSpace(quote)
	if q == "" {
		return matchesDirectCorrectionCueText(ownLine)
	}
	sents := splitCueSentences(ownLine)
	if len(sents) <= 1 {
		return matchesDirectCorrectionCueText(ownLine)
	}
	qNorm := norm.Q(q)
	for i, seg := range sents {
		if norm.Contains(seg, q) || (qNorm != "" && strings.Contains(norm.Q(seg), qNorm)) {
			if matchesDirectCorrectionCueText(seg) {
				return true
			}
			// Short exasperated prompt immediately preceding the quoted directive
			// (e.g., "Wet labels again? Always dry the jam jars fully before labelling them.").
			if i > 0 && isShortExasperatedPrompt(sents[i-1]) {
				return true
			}
		}
	}
	return false
}

func unitHintAutomated(st *store.State, u *Unit) bool {
	if st == nil || u == nil {
		return false
	}
	hint := st.QuoteHint(u.Ref)
	return hint.ByPersona ||
		hint.SessionClass == entry.SessionScheduled ||
		hint.SessionClass == entry.SessionDispatchedTask ||
		hint.SessionClass == entry.SessionMetaDev ||
		strings.TrimSpace(hint.StickyBy) == entry.ReasonRevokedUnverifiedLegacy ||
		entry.HasWeakTaskTodoPath(hint.Cwd) ||
		strings.EqualFold(strings.TrimSpace(hint.FirstMsgOrigin), "notice") ||
		strings.EqualFold(strings.TrimSpace(hint.FirstMsgRelay), relay.RelayPersonaStrong) ||
		strings.EqualFold(strings.TrimSpace(hint.FirstMsgRelay), "persona_weak") ||
		strings.EqualFold(strings.TrimSpace(hint.FirstMsgRelay), relay.Persona)
}

func hasDirectUserCorrection(w *verify.Window, kept []obsEvidence, _ schema.Observation) bool {
	for _, x := range kept {
		lineBody, ok := isDirectSelfUserLine(w, x)
		if !ok {
			continue
		}
		if hasVerifiableCorrectionCue(x.Quote, lineBody) {
			return true
		}
	}
	return false
}

func hasDirectUserCorrectionForUnit(st *store.State, u *Unit, w *verify.Window, kept []obsEvidence, o schema.Observation) bool {
	if u != nil {
		if isRecordingUnit(u) || entry.IsAssistantNote(unitOrigin(u.Ref)) || strings.TrimSpace(u.SelfOff) != "" {
			return false
		}
		if UnitSessionClass(u, st) == entry.SessionScheduled {
			return false
		}
		if len(u.WhoAuthority) > 0 {
			filtered := make([]obsEvidence, 0, len(kept))
			for _, x := range kept {
				switch u.WhoAuthority[x.winN()] {
				case entry.AuthReportedByOther, entry.AuthAIInferred, entry.AuthAutomatedDispatch:
					continue
				}
				filtered = append(filtered, x)
			}
			kept = filtered
		}
	}
	return hasDirectUserCorrection(w, kept, o)
}

// isMetaDevSoftwareSpec reports whether an observation from a meta_dev session describes an agent/plugin/prompt
// software specification (e.g. tool RPC names, schema files, skill docs) rather than the user's personal habit.
func isMetaDevSoftwareSpec(o schema.Observation) bool {
	joined := strings.Join([]string{o.Text, o.Situation, o.Choice, o.Object}, " ")
	return unitMetaDevRe.MatchString(joined) ||
		strings.Contains(joined, "send_message") ||
		strings.Contains(joined, "report_to_supervisor") ||
		strings.Contains(joined, "conversation_send")
}

// fixWording is the language check of a daily/8 answer (design 5.0) before anything else: facts and observations
// whose wording is not mainly in the target language, or speaks of the user as "I", "owner" or by name, are asked
// for once more (fix, one call for the answer); the rewritten wording replaces the old in out. It returns which were
// rewritten ("f<i>" for facts, "o<i>" for observations). Whatever is still wrong is rejected by the checks after.
// v2 carries extraction context tags: observations explicitly tagged non-real
// are filtered before entry conversion, so they are never sent to the
// wording-rewrite model (no wasted call, no rewrite_calls pollution).
func (c *Curator) fixWording(out *schema.DailyOutput, owner []string, fix rewriter, run *store.Run, v2 []extractObsNorm) map[string]bool {
	lang := c.language()
	in := schema.RewriteInput{Language: lang, UserWord: norm.UserWord(lang)}
	add := func(i int, fields map[string]*string) {
		rej := wordingCheck(fields, lang, owner)
		if rej == "" {
			return
		}
		it := schema.RewriteItem{I: i, Problem: problemText(rej), Fields: map[string]string{}}
		for name, p := range fields {
			if *p != "" {
				it.Fields[name] = *p
			}
		}
		in.Items = append(in.Items, it)
	}
	for i := range out.Facts {
		add(-1-i, factFields(&out.Facts[i])) // facts are numbered below zero
	}
	for i := range out.Observations {
		if i < len(v2) && v2[i].NonReal {
			continue // NonReal observations are dropped before any Entry; do not rewrite their wording
		}
		add(i, obsFields(&out.Observations[i]))
	}
	done := map[string]bool{}
	if len(in.Items) == 0 || fix == nil {
		return done
	}
	run.Counts["wording_asked_again"] += len(in.Items)
	got, ok := fix(in)
	if !ok {
		return done
	}
	for _, it := range got.Items {
		var fields map[string]*string
		key := ""
		switch {
		case it.I < 0 && -1-it.I < len(out.Facts):
			fields, key = factFields(&out.Facts[-1-it.I]), fmt.Sprintf("f%d", -1-it.I)
		case it.I >= 0 && it.I < len(out.Observations):
			fields, key = obsFields(&out.Observations[it.I]), fmt.Sprintf("o%d", it.I)
		default:
			continue
		}
		for name, p := range fields {
			if v, ok := it.Fields[name]; ok && *p != "" && strings.TrimSpace(v) != "" {
				*p = v
			}
		}
		done[key] = true
	}
	return done
}

// quoteEventKey returns the canonical (day, ref, norm.Q(quote)) identity for single-primary-domain enforcement.
func quoteEventKey(day, ref, quote string) string {
	d, r := eventUnit(day, ref)
	q := norm.Q(quote)
	if d == "" || r == "" || q == "" {
		return ""
	}
	return d + "\x00" + r + "\x00" + q
}

// eventUnit returns the day and ref parts of quoteEventKey.
func eventUnit(day, ref string) (string, string) {
	d := strings.TrimSpace(day)
	if len(d) >= 10 {
		d = d[:10]
	}
	return d, strings.TrimSpace(ref)
}

func entryQuoteEventKeys(st *store.State, e *entry.Entry) []string {
	if e == nil || st.EntryEvidenceCount(e) == 0 {
		return nil
	}
	var out []string
	for _, ev := range st.EntryEvidence(e) {
		q := ev.Quote
		if q == "" && st != nil {
			q = st.QuoteOf(ev)
		}
		if k := quoteEventKey(ev.Day, ev.Ref, q); k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

func existingPrimaryDomainsForUnit(st *store.State, day, ref string) map[string]string {
	out := map[string]string{}
	if st == nil || day == "" || ref == "" {
		return out
	}
	d := day
	if len(d) >= 10 {
		d = d[:10]
	}
	var ids []string
	for id, e := range st.Entries {
		if e == nil || !e.Live() || (e.Domain != entry.Work && e.Domain != entry.Life) {
			continue
		}
		if e.First != "" && d < e.First {
			continue
		}
		if e.Last != "" && d > e.Last {
			continue
		}
		ids = append(ids, id)
	}
	// The result does not depend on the order, but the bounded read cache behind EntryEvidence does.
	slices.Sort(ids)
	for _, id := range ids {
		e := st.Entries[id]
		for _, ev := range st.EntryEvidence(e) {
			evDay := strings.TrimSpace(ev.Day)
			if len(evDay) >= 10 {
				evDay = evDay[:10]
			}
			if evDay != d || strings.TrimSpace(ev.Ref) != ref {
				continue
			}
			if k := quoteEventKey(evDay, ev.Ref, st.QuoteOf(ev)); k != "" {
				if prev, exists := out[k]; !exists || (prev != entry.Work && e.Domain == entry.Work) {
					out[k] = e.Domain
				}
			}
		}
	}
	return out
}

func resolvePrimaryDomainForEvent(u *Unit, cands []*entry.Entry) string {
	hasWork := false
	hasLife := false
	hasWorkMethod := false
	hasLifePersonal := false
	for _, e := range cands {
		if e == nil {
			continue
		}
		if e.Domain == entry.Work {
			hasWork = true
		} else if e.Domain == entry.Life {
			hasLife = true
		}
		if entry.IsWorkMethodFacet(e.Facet) {
			hasWorkMethod = true
		} else if len(e.Cats()) > 0 || isLifeSpaceForUnit(u) || isLifePersonaType(e.Facet, e.Type) {
			hasLifePersonal = true
		}
	}
	if hasWork && !hasLife {
		return entry.Work
	}
	if hasLife && !hasWork {
		return entry.Life
	}
	if hasWorkMethod {
		return entry.Work
	}
	if hasLifePersonal {
		return entry.Life
	}
	return entry.Work
}

func sameQuoteEventTwin(a, b *entry.Entry, domainConflicted bool) bool {
	if a == nil || b == nil || a.Facet != b.Facet || a.Person != b.Person {
		return false
	}
	if norm.Q(a.Text) == norm.Q(b.Text) {
		return true
	}
	if norm.Q(a.Choice) != "" && norm.Q(a.Choice) == norm.Q(b.Choice) {
		return true
	}
	if norm.Jaccard(a.Text, b.Text) >= 0.45 || norm.Overlap(a.Text, b.Text) >= 0.65 {
		return true
	}
	if domainConflicted && strings.EqualFold(strings.TrimSpace(a.Type), strings.TrimSpace(b.Type)) {
		return true
	}
	return false
}

// ingestObservations checks a daily/8 answer's observations and keeps what passes as entries. The wording was
// asked for again already (fixWording): what is still not in the language is dropped.
func (c *Curator) ingestObservations(w *verify.Window, u *Unit, k *known, tier string, obs []schema.Observation, owner []string,
	rewritten map[string]bool, done *store.Done, run *store.Run, v2 []extractObsNorm) {
	lang := c.language()
	checked := make([]observation, len(obs))
	origDomain := make([]string, len(obs))
	eventCands := map[string][]*entry.Entry{}
	for i, o := range obs {
		var nv extractObsNorm
		if i < len(v2) {
			nv = v2[i]
		}
		// Non-real context hard filter: an observation explicitly tagged
		// hypothetical|quote|test|joke|fiction is kept in the raw stored answer for
		// audit (PutRaw happens before ingest) but never reaches checkObservation,
		// so no Entry is built or updated. Absent/invalid ctx defaults to ordinary context.
		if nv.NonReal {
			checked[i] = observation{rej: obsNonRealContext, note: nv.Ctx}
			run.Counts["obs_filtered_ctx"]++
			run.Counts["obs_filtered_ctx:"+nv.Ctx]++
			continue
		}
		r := c.checkObservation(w, u, k, tier, o)
		if r.rej == "" {
			co := o
			co.Text = r.e.Text // checkObservation may have synthesized Text from Object/Pitfall/Fix; check that text
			// The same for the choice (synthesized from the steps when absent) and the process structure as kept
			// (trimmed and clipped; cleared for facets without one).
			co.Choice = r.e.Choice
			co.TaskHint, co.ExitCriteria = r.e.TaskHint, r.e.ExitCriteria
			co.Steps, co.AntiPatterns = slices.Clone(r.e.Steps), slices.Clone(r.e.AntiPatterns)
			if rej := wordingCheck(obsFields(&co), lang, owner); rej != "" {
				r = observation{rej: rej}
			} else if r.e.Facet == entry.Tools && entry.UnchangedRetryAdvice(r.e) {
				// Daily conversation lines do not expose a verified pair of complete tool calls.
				r = observation{rej: obsFacetNotAllowed}
			} else {
				if rewritten[fmt.Sprintf("o%d", i)] {
					r.e.Flags = append(r.e.Flags, flagRewritten)
					run.Counts["obs_rewritten"]++
				}
				// Project the optional contract-v2 envelope onto the entry and its
				// evidence rows (kind/vt/qual -> Entry; chg/unc -> Evidence).
				applyExtractV2(r.e, nv)
			}
		}
		if r.rej == "" && r.e != nil {
			// Keep the answer's own prompt version so replaying an older stored
			// answer is not relabeled with the current prompt.
			r.e.OriginVersion = entryOriginVersion(done.Prompt)
			// Scope-default transition marker: computed after scopesOf so the marker is
			// true iff the entry actually carries ScopeGlobal and a daily/21+
			// answer stated no place (empty or "always"); older replays stay false.
			r.e.ScopeDefaulted = scopeDefaultedAtBirth(done.Prompt, o.Scope, r.e.Scopes)
		}
		if r.rej == "" && r.domainInferred {
			run.Counts["obs_domain_inferred"]++
		}
		checked[i] = r
		if r.rej == "" && r.e != nil {
			origDomain[i] = r.e.Domain
			for _, ek := range entryQuoteEventKeys(c.state(), r.e) {
				eventCands[ek] = append(eventCands[ek], r.e)
			}
		}
	}

	// Enforce single primary domain per (day, ref, norm.Q(quote)) across existing state and this batch.
	primaryByEvent := existingPrimaryDomainsForUnit(c.state(), u.Day, u.Ref)
	eventConflicted := map[string]bool{}
	for ek, cands := range eventCands {
		seenDom := map[string]bool{}
		for _, cand := range cands {
			seenDom[cand.Domain] = true
		}
		if prev, exists := primaryByEvent[ek]; exists {
			seenDom[prev] = true
		} else {
			primaryByEvent[ek] = resolvePrimaryDomainForEvent(u, cands)
		}
		if len(seenDom) >= 2 {
			eventConflicted[ek] = true
		}
	}

	type keptRef struct {
		e *entry.Entry
	}
	keptByEvent := map[string][]keptRef{}
	for i, o := range obs {
		r := checked[i]
		if r.rej != "" || r.e == nil {
			var nv extractObsNorm
			if i < len(v2) {
				nv = v2[i]
			}
			c.keepObservation(u, o, r, done, run, nv)
			continue
		}
		eks := entryQuoteEventKeys(c.state(), r.e)
		conflicted := false
		for _, ek := range eks {
			if pd := primaryByEvent[ek]; pd != "" && r.e.Domain != pd {
				r.e.Domain = pd
				run.Counts["obs_domain_unified"]++
			}
			if eventConflicted[ek] {
				conflicted = true
			}
		}
		// Collapse duplicate work+life split twins citing the exact same (day, ref, norm.Q(quote)).
		dup := false
		for _, ek := range eks {
			for _, prev := range keptByEvent[ek] {
				if sameQuoteEventTwin(prev.e, r.e, conflicted || origDomain[i] != prev.e.Domain) {
					dup = true
					break
				}
			}
			if dup {
				break
			}
		}
		if dup {
			run.Counts["obs_domain_deduped"]++
			continue
		}
		for _, ek := range eks {
			keptByEvent[ek] = append(keptByEvent[ek], keptRef{e: r.e})
		}
		var nv extractObsNorm
		if i < len(v2) {
			nv = v2[i]
		}
		c.keepObservation(u, o, r, done, run, nv)
	}
}

// problemText is what the rewrite is told was wrong.
func problemText(code string) string {
	switch code {
	case obsLanguage:
		return "not written in the target language"
	case obsSelfWord:
		return "refers to the user as I/me/我/owner/主人 or by name instead of user_word"
	}
	return code
}

// keepObservation records one checked observation: the entry, or its rejection.
func (c *Curator) keepObservation(u *Unit, o schema.Observation, r observation, done *store.Done, run *store.Run, nv extractObsNorm) {
	facet := strings.TrimSpace(o.Facet)
	if r.rej != "" {
		c.reject(done, "obs:"+facet, r.rej, withMissing(o.Text, r.note), u.Day)
		run.Counts["obs_rejected"]++
		run.Counts["obs_rejected:"+r.rej]++
		return
	}
	id := c.Observe(r.e, run.ID)
	if id == "" {
		run.Counts["obs_tombstoned"]++
		return
	}
	// Envelope passthrough on the update path: when the observation merged into an
	// existing entry (same facet/grain/text/person), the sighting merge appends
	// evidence but does not own envelope conflict resolution (settlement owns
	// Succeed/fuse logic). Fill kind/vt/qual only where the stored entry still
	// lacks them so extraction envelope fields reach updated entries too; an
	// existing envelope is never overwritten here. The observation-level chg/unc
	// flags travel with the appended evidence rows.
	c.fillExtractV2Envelope(id, nv)
	run.Counts["obs_kept"]++
	run.Counts["obs:"+facet]++
}

// fillExtractV2Envelope back-fills missing v2 extraction envelope fields on a stored
// entry after a sighting merge. It is conservative first-writer-wins and never
// changes an existing kind/vt/qual (conflict resolution belongs to settlement).
//
// Every write goes through c.mutateEntry (store.MutateEntry): when a COW
// snapshot has been published and the entry belongs to a published generation
// it is deep-cloned and installed before mutation, and the cold-tier dirty mark
// is set. Reading c.St.S.Entries[id] directly and mutating that pointer would
// either modify a published read-only snapshot in place (data race) or skip
// the dirty tracking that persists the update.
func (c *Curator) fillExtractV2Envelope(id string, nv extractObsNorm) {
	if c == nil || c.St == nil || c.St.S == nil || id == "" {
		return
	}
	existing := c.St.S.Entries[id]
	if existing == nil {
		return
	}
	// Read-only need check against the current map pointer; the actual write
	// target is the COW-writable copy returned by mutateEntry.
	needKind := nv.Kind != "" && existing.Kind == ""
	needVT := nv.Vt != nil && existing.Vt == nil
	needQual := nv.Qual != "" && existing.Qual == ""
	if !needKind && !needVT && !needQual {
		return
	}
	e := c.mutateEntry(id)
	if e == nil {
		return
	}
	if needKind {
		e.Kind = nv.Kind
	}
	if needVT {
		// Copy the ValidTime block so the stored entry never shares the
		// per-ingest normalized norm's pointer.
		vt := *nv.Vt
		e.Vt = &vt
	}
	if needQual {
		e.Qual = nv.Qual
	}
}

// worldEntry makes the ⑤ entry of a fact kept by the daily pass (daily/8): the claim, its kind, what it is about, its
// impact, and the lines it rests on with who said them.
func (c *Curator) worldEntry(u *Unit, k *known, w *verify.Window, it schema.Item, ev []store.Evidence, flags []string, cats []string) *entry.Entry {
	subject := strings.TrimSpace(it.About)
	if kind, id, ok := parseTypedEntityRef(subject); ok && id != "" {
		if kind == "people" {
			subject = "person:" + id
		} else {
			subject = "project:" + id
		}
	} else if p := personOf(u, k, subject); p != "" {
		subject = p
	}
	att := c.attributeEvidence(u, k, w, ev)
	domain := it.Domain
	if domain != entry.Life {
		domain = entry.Work
	}
	e := &entry.Entry{Facet: entry.World, Grain: entry.Action, Type: it.Kind, Text: strings.TrimSpace(it.Claim), Subject: subject,
		Impact:       entry.Impact{Moment: strings.TrimSpace(it.Moment), Action: strings.TrimSpace(it.Impact), Object: strings.TrimSpace(it.ImpactObject)},
		SingleSource: true, Domain: domain, Evidence: c.entryEvidenceWith(u, k, w, false, att, nil),
		Origin: unitOrigin(u.Ref), OriginVersion: schema.DailyPrompt + "@" + schema.Ruleset, Flags: flags,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}}
	if rb := strings.TrimSpace(it.ReportedBy); rb != "" {
		for i := range e.Evidence {
			if e.Evidence[i].Reported && e.Evidence[i].ReportedBy == "" {
				e.Evidence[i].ReportedBy = rb
			}
		}
	}
	tagCategories(e, cats)
	e.TagSpace(u.Meta.Space)
	return e
}

// relationEntry makes the ⑤ entry of a relation the graph took: subject, predicate and target, as a class (a
// relation is the class grain of the world facet).
func (c *Curator) relationEntry(u *Unit, k *known, w *verify.Window, s, p, o, sName, oName, meaning string, ev []store.Evidence) *entry.Entry {
	ref := func(x string) string {
		switch kind, id, ok := strings.Cut(x, "/"); {
		case ok && kind == "people":
			return "person:" + id
		case ok && kind == "projects":
			return "project:" + id
		}
		return x
	}
	att := c.attributeEvidence(u, k, w, ev)
	return &entry.Entry{Facet: entry.World, Grain: entry.Class, Type: p, Text: relationText(c.language(), sName, p, oName),
		Subject: ref(s), Predicate: p, Target: ref(o), SingleSource: true, Domain: entry.Work,
		Impact:   entry.Impact{Moment: "kb_lookup", Action: meaning, Object: sName},
		Evidence: c.entryEvidenceWith(u, k, w, false, att, nil), Origin: unitOrigin(u.Ref), OriginVersion: schema.DailyPrompt + "@" + schema.Ruleset,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}}
}

// rewriteKey is where the rewrite of a daily answer is kept, next to the answer itself, so Revalidate replays it.
func rewriteKey(key string) string { return key + "-rw" }

// storedRewrite answers a rewrite from what was stored when the answer was first taken (Revalidate: no model).
func (c *Curator) storedRewrite(done *store.Done) rewriter {
	return func(in schema.RewriteInput) (schema.RewriteOutput, bool) {
		raw, err := c.St.Raw(rewriteKey(done.Key) + ".json")
		if err != nil {
			return schema.RewriteOutput{}, false
		}
		var out schema.RewriteOutput
		return out, json.Unmarshal(raw, &out) == nil
	}
}

// withMissing adds to a rejected claim the detail no line has, so the log says what was not found.
func withMissing(claim, missing string) string {
	if missing == "" {
		return claim
	}
	return claim + " [not in the lines: " + missing + "]"
}

// textFromFields is an observation's sentence made of its own fields when the model left the sentence out: a fork's
// situation, choice, what was turned down and why; a way's situation and steps; a machine's pitfall and fix. ""
// when the fields do not say enough.
func textFromFields(f entry.Facet, o schema.Observation, lang string) string {
	t := func(x string) string { return strings.TrimRight(strings.TrimSpace(x), "。.；;，, ") }
	sit, choice, rej, why := t(o.Situation), t(o.Choice), t(o.Rejected), t(o.Why)
	zh := !strings.HasPrefix(strings.ToLower(lang), "en")
	switch f {
	case entry.Judgement, entry.Workflow, entry.Interaction:
		if choice == "" {
			return ""
		}
		var b strings.Builder
		if zh {
			if sit != "" {
				b.WriteString(sit + "时，")
			}
			b.WriteString(choice)
			if rej != "" {
				b.WriteString("，而不是" + rej)
			}
			if why != "" {
				b.WriteString("，因为" + why)
			}
			b.WriteString("。")
		} else {
			if sit != "" {
				b.WriteString("When " + sit + ": ")
			}
			b.WriteString(choice)
			if rej != "" {
				b.WriteString(", not " + rej)
			}
			if why != "" {
				b.WriteString(", because " + why)
			}
			b.WriteString(".")
		}
		return b.String()
	case entry.Tools:
		obj, pit, fix := t(o.Object), t(o.Pitfall), t(o.Fix)
		if obj == "" || (pit == "" && fix == "") {
			return ""
		}
		parts := []string{}
		for _, x := range []string{pit, fix} {
			if x != "" {
				parts = append(parts, x)
			}
		}
		if zh {
			return obj + "：" + strings.Join(parts, "；") + "。"
		}
		return obj + ": " + strings.Join(parts, "; ") + "."
	}
	return ""
}
