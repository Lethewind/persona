package entry

import (
	"regexp"
	"strings"
)

// OwnerQuoteProfile selects the strictness tier of ClassifyOwnerQuote.
type OwnerQuoteProfile uint8

const (
	// ProfileDefault is the standard profile used by resident compilation, ledger,
	// recall, portrait, and overview provenance paths.
	ProfileDefault OwnerQuoteProfile = iota
	// ProfileStrict is the stricter profile used by hard-rule promotion bases;
	// it excludes legacy-unknown enkeep.ses_* sessions, weak path/marker signals,
	// and empty-authority/empty-session-class legacy ledger entries.
	ProfileStrict
)

// String returns the canonical snake_case name of p.
func (p OwnerQuoteProfile) String() string {
	switch p {
	case ProfileStrict:
		return "strict"
	default:
		return "default"
	}
}

// OwnerQuoteClass is the deterministic provenance classification returned by
// ClassifyOwnerQuote.
type OwnerQuoteClass uint8

const (
	OwnerQuoteNotOwner OwnerQuoteClass = iota
	OwnerQuoteDirect
	OwnerQuoteLegacyUnknown
	OwnerQuoteAutomated
)

// String returns the canonical snake_case bucket name of c.
func (c OwnerQuoteClass) String() string {
	switch c {
	case OwnerQuoteDirect:
		return "direct"
	case OwnerQuoteLegacyUnknown:
		return "legacy_unknown"
	case OwnerQuoteAutomated:
		return "automated"
	default:
		return "not_owner"
	}
}

// SessionQuoteHint carries read-only persisted/structural session provenance
// metadata resolved from store.State.SeenSessions (or live source metadata on
// the write path). Volatile write-time relay booleans are intentionally omitted;
// the write path records detected relays via Authority=AuthAutomatedDispatch.
type SessionQuoteHint struct {
	SessionClass   SessionClass
	ByPersona      bool
	StickyBy       string
	Cwd            string
	FirstMsgOrigin string
	FirstMsgRelay  string
}

// SessionHintLookup resolves a SessionQuoteHint for an evidence ref (for example
// "agents/<machine>/<session>"). A nil lookup behaves like ZeroSessionHintLookup.
type SessionHintLookup func(ref string) SessionQuoteHint

// ZeroSessionHintLookup returns a zero SessionQuoteHint for every ref.
// Used by evidence-local pure helpers without store access.
func ZeroSessionHintLookup(string) SessionQuoteHint { return SessionQuoteHint{} }

// LookupSessionHint safely invokes lookup(ref), returning a zero hint when lookup is nil.
func LookupSessionHint(lookup SessionHintLookup, ref string) SessionQuoteHint {
	if lookup == nil {
		return SessionQuoteHint{}
	}
	return lookup(ref)
}

var weakTaskTodoPathRe = regexp.MustCompile(`(?i)(?:^|[/\\._-])task-todo[_-]`)

// IsNonOwnerRole reports whether role explicitly denotes a non-owner speaker
// (assistant, agent draft, or bot).
func IsNonOwnerRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "assistant", "agent_draft", "bot":
		return true
	}
	return false
}

// HasWeakTaskTodoPath reports whether cwd matches the secondary worktree
// convention ("task-todo_" or "task-todo-"). Weak path signals never stick and
// only exclude under ProfileStrict.
func HasWeakTaskTodoPath(cwd string) bool {
	cwd = strings.TrimSpace(cwd)
	return cwd != "" && weakTaskTodoPathRe.MatchString(cwd)
}

func isHardNotOwnerBase(ev Evidence) bool {
	if ev.Reported || ev.Authority == AuthReportedByOther || ev.Authority == AuthAIInferred {
		return true
	}
	if IsNonOwnerRole(ev.Role) {
		return true
	}
	if who := strings.TrimSpace(ev.Who); who != "" && who != WhoSelf {
		return true
	}
	return false
}

func isMemoryOrSeedEvidence(ev Evidence) bool {
	src := strings.TrimSpace(ev.Source)
	ref := strings.TrimSpace(ev.Ref)
	return src == SrcMemory || strings.EqualFold(src, "seed") || strings.HasPrefix(strings.ToLower(ref), "seed")
}

func isHardNotOwner(ev Evidence) bool {
	return isHardNotOwnerBase(ev) || isMemoryOrSeedEvidence(ev)
}

func isStrongAutomatedSignal(ev Evidence, hint SessionQuoteHint) bool {
	if ev.Authority == AuthAutomatedDispatch ||
		ev.SessionClass == SessionDispatchedTask ||
		ev.SessionClass == SessionScheduled {
		return true
	}
	if hint.ByPersona ||
		hint.SessionClass == SessionDispatchedTask ||
		hint.SessionClass == SessionScheduled {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(hint.FirstMsgOrigin), "notice") {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(hint.FirstMsgRelay)) {
	case "persona", "persona_strong":
		return true
	}
	return false
}

func isWeakAutomatedSignal(hint SessionQuoteHint) bool {
	if HasWeakTaskTodoPath(hint.Cwd) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(hint.FirstMsgRelay)) {
	case "persona_weak", "weak":
		return true
	}
	return false
}

func isLegacyUnknownSessionRef(ev Evidence) bool {
	if strings.TrimSpace(ev.Source) != SrcAgent {
		return false
	}
	return strings.Contains(strings.ToLower(strings.TrimSpace(ev.Ref)), "enkeep.ses_")
}

func hasOwnerRoleOrDirectAuthority(ev Evidence) bool {
	if ev.Authority == AuthDirectSelfStatement || ev.Authority == AuthDirectSelfCorrection {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(ev.Role), "user")
}

// ClassifyOwnerQuote classifies whether ev represents a genuine owner-authored
// direct quote under the supplied session hint and strictness profile.
//
// Strict precedence:
//  1. Hard exclusions: Reported, AuthReportedByOther, AuthAIInferred,
//     SrcMemory/seed, assistant/agent_draft/bot role, explicit non-self Who
//     -> NotOwner.
//  2. Strong automated/dispatched/scheduled signals (ev or hint, BEFORE Step 4
//     Authority/Role so mislabeled DirectSelfStatement cannot bypass it):
//     AuthAutomatedDispatch, SessionDispatchedTask, SessionScheduled,
//     hint.ByPersona, hint.FirstMsgOrigin=="notice", hint.FirstMsgRelay strong
//     -> Automated.
//  3. Legacy enkeep.ses_* agent sessions without strong automated signals
//     (when carrying user role or direct authority) -> LegacyUnknown (admitted
//     by ProfileDefault, excluded by ProfileStrict).
//  4. Weak secondary dispatch heuristics (task-todo[_-] cwd or weak relay
//     markers): Automated ONLY under ProfileStrict; ProfileDefault ignores them.
//  5. Owner quote admission: ProfileStrict rejects empty Authority + empty
//     SessionClass (e.g. unannotated legacy ledger:* rows); otherwise direct
//     self authority or Role=="user" -> Direct, else NotOwner.
func ClassifyOwnerQuote(ev Evidence, hint SessionQuoteHint, prof OwnerQuoteProfile) OwnerQuoteClass {
	// Step 1: hard non-owner exclusions.
	if isHardNotOwner(ev) {
		return OwnerQuoteNotOwner
	}

	// Step 2/3a: strong automated/dispatched/scheduled exclusions run BEFORE
	// legacy-unknown and Authority/Role checks.
	if isStrongAutomatedSignal(ev, hint) {
		return OwnerQuoteAutomated
	}

	// Step 2b: legacy unknown enkeep.ses_* agent sessions without strong automated signals.
	if isLegacyUnknownSessionRef(ev) {
		if hasOwnerRoleOrDirectAuthority(ev) {
			return OwnerQuoteLegacyUnknown
		}
		return OwnerQuoteNotOwner
	}

	// Step 3b: weak secondary heuristics apply ONLY under ProfileStrict.
	if prof == ProfileStrict && isWeakAutomatedSignal(hint) {
		return OwnerQuoteAutomated
	}

	// Step 4: owner quote admission.
	if prof == ProfileStrict && ev.Authority == "" && ev.SessionClass == "" {
		return OwnerQuoteNotOwner
	}
	if hasOwnerRoleOrDirectAuthority(ev) {
		return OwnerQuoteDirect
	}
	return OwnerQuoteNotOwner
}

// IsOwnerQuote reports whether ClassifyOwnerQuote(ev, hint, prof) qualifies as
// an owner quote under prof. ProfileDefault admits both OwnerQuoteDirect and
// OwnerQuoteLegacyUnknown; ProfileStrict admits only OwnerQuoteDirect.
func IsOwnerQuote(ev Evidence, hint SessionQuoteHint, prof OwnerQuoteProfile) bool {
	cls := ClassifyOwnerQuote(ev, hint, prof)
	if prof == ProfileStrict {
		return cls == OwnerQuoteDirect
	}
	return cls == OwnerQuoteDirect || cls == OwnerQuoteLegacyUnknown
}

// IsOwnerQuoteWithLookup resolves the session hint for ev.Ref via lookup and
// evaluates IsOwnerQuote under prof.
func IsOwnerQuoteWithLookup(ev Evidence, lookup SessionHintLookup, prof OwnerQuoteProfile) bool {
	return IsOwnerQuote(ev, LookupSessionHint(lookup, ev.Ref), prof)
}

// IsAutomatedOwnerQuote reports whether ev/hint is classified as automated or
// dispatched under prof. Unlike ClassifyOwnerQuote, this checks strong (and
// under ProfileStrict, weak) automated signals regardless of Role/Authority so
// callers can apply the automated guardrail even on legacy rows with empty Role.
func IsAutomatedOwnerQuote(ev Evidence, hint SessionQuoteHint, prof OwnerQuoteProfile) bool {
	if isStrongAutomatedSignal(ev, hint) {
		return true
	}
	if prof == ProfileStrict && isWeakAutomatedSignal(hint) {
		return true
	}
	return false
}

// IsExcludedOwnerQuote reports whether ev is excluded by Step 1 hard exclusions
// (reported, S6/seed, assistant/bot role, non-self Who, AuthAIInferred) or
// automated/dispatched/scheduled signals under prof. Used by display, recall,
// and direct-comparison helpers that accept legacy empty-Role WhoSelf rows
// while enforcing the unified exclusion boundary.
func IsExcludedOwnerQuote(ev Evidence, hint SessionQuoteHint, prof OwnerQuoteProfile) bool {
	if isHardNotOwner(ev) || ev.Authority == AuthAIInferred {
		return true
	}
	if IsAutomatedOwnerQuote(ev, hint, prof) {
		return true
	}
	if prof == ProfileStrict {
		if isLegacyUnknownSessionRef(ev) || (ev.Authority == "" && ev.SessionClass == "") {
			return true
		}
	}
	return false
}

// IsExcludedOwnerQuoteAllowSeed is like IsExcludedOwnerQuote but permits
// confirmed seed rows (Source=="seed" / Ref=="seed/...") while still rejecting
// S6 assistant notes, reported speech, non-self speakers, assistant/bot roles,
// AI-inferred rows, and all automated/dispatched/scheduled signals. Used by
// overview quote/violation helpers where confirmed seeds remain valid sources.
func IsExcludedOwnerQuoteAllowSeed(ev Evidence, hint SessionQuoteHint, prof OwnerQuoteProfile) bool {
	if isHardNotOwnerBase(ev) || ev.Authority == AuthAIInferred || strings.TrimSpace(ev.Source) == SrcMemory {
		return true
	}
	if IsAutomatedOwnerQuote(ev, hint, prof) {
		return true
	}
	if prof == ProfileStrict {
		if isLegacyUnknownSessionRef(ev) || (ev.Authority == "" && ev.SessionClass == "") {
			return true
		}
	}
	return false
}

// OwnerQuoteCounts holds bucketed counts of evidence rows classified by
// ClassifyOwnerQuote (direct, legacy_unknown, automated, not_owner).
type OwnerQuoteCounts struct {
	Direct        int `json:"direct"`
	LegacyUnknown int `json:"legacy_unknown"`
	Automated     int `json:"automated"`
	NotOwner      int `json:"not_owner"`
}

// Add increments the bucket matching cls.
func (c *OwnerQuoteCounts) Add(cls OwnerQuoteClass) {
	if c == nil {
		return
	}
	switch cls {
	case OwnerQuoteDirect:
		c.Direct++
	case OwnerQuoteLegacyUnknown:
		c.LegacyUnknown++
	case OwnerQuoteAutomated:
		c.Automated++
	default:
		c.NotOwner++
	}
}

// Total returns the sum of all four buckets.
func (c OwnerQuoteCounts) Total() int {
	return c.Direct + c.LegacyUnknown + c.Automated + c.NotOwner
}

// Map returns a canonical snake_case bucket map suitable for content-free diagnostics.
func (c OwnerQuoteCounts) Map() map[string]int {
	return map[string]int{
		OwnerQuoteDirect.String():        c.Direct,
		OwnerQuoteLegacyUnknown.String(): c.LegacyUnknown,
		OwnerQuoteAutomated.String():     c.Automated,
		OwnerQuoteNotOwner.String():      c.NotOwner,
	}
}

// CountOwnerQuotes classifies every row in evs under lookup and prof and returns
// the bucketed owner-quote counts.
func CountOwnerQuotes(evs []Evidence, lookup SessionHintLookup, prof OwnerQuoteProfile) OwnerQuoteCounts {
	var counts OwnerQuoteCounts
	for _, ev := range evs {
		counts.Add(ClassifyOwnerQuote(ev, LookupSessionHint(lookup, ev.Ref), prof))
	}
	return counts
}
