package settle

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// Standing applicability library. It turns one learned entry's persisted
// evidence into the three applicability readings - where (place), who is
// doing (actor), when (time) - and Match checks those readings against one
// current session's facts.
//
// Governing principle: exclusion needs evidence, and removing a provenance
// tail also needs evidence; when something is unknown the library neither
// excludes nor suppresses the citation, and marks the uncertainty in the
// result.
//
// Hard constraints:
//
//   - zero I/O: ComputeApplicability and Match never touch the filesystem, the
//     network or any clock; the current moment is the SessionFacts.Now
//     parameter (the same convention as TimePoint/AsOf);
//   - zero model calls and zero self-reported trust: every reading is derived
//     from persisted structured fields and evidence provenance;
//   - deterministic output: every set is deduplicated and sorted by a
//     canonical key with order-independent display values, and struct field
//     order is fixed, so recomputing the same input yields byte-identical
//     JSON regardless of evidence row order;
//   - the package only reads internal/entry types. It does not mutate entries,
//     does not read or write state files and wires no exit. The orchestration
//     layer adapts entry.Entry into ApplicabilityInput (see
//     ApplicabilityFromEntry) and later packages own persistence/delivery.

// TriState is the three-valued reading of one applicability dimension. The
// third value is a first-class outcome: "nothing in the evidence says" must
// never be defaulted to "everywhere".
type TriState string

const (
	// TriLimited means positive evidence names the places/actors/times the
	// entry is bound to, and at least one concrete binding node/role/bound
	// exists.
	TriLimited TriState = "limited"
	// TriUnlimited means direct evidence says the bound does not hold: the
	// user's own direct everywhere statement, a fact about the user
	// (person fact), or an explicit non-legacy-default global scope. Model
	// frequency/horizon readings never raise a dimension to unlimited.
	TriUnlimited TriState = "unlimited"
	// TriUnstated means the entry's evidence never stated the bound.
	// Matching does not exclude on an unstated dimension; the line tail
	// carries provenance unless a used place wraps the current session.
	TriUnstated TriState = "unstated"
)

// System keys for the top level of the place line. The current Persona
// extension's evidence source codes are entry.Src* (S1..S13); rows imported
// from another archive keep that archive's normalized source key, because two
// systems have no common ancestor on the place line (design 3.2).
const (
	SystemPersona    = "persona"
	SystemSeed       = "seed"
	SystemRefPref    = "ref:"
	SystemUnknown    = "unknown-system"
	SourceCorrection = "correction"
	defaultMainSpace = "main"
)

// sourceCodeRe matches the current entry source codes S1..S13.
var sourceCodeRe = regexp.MustCompile(`^S(?:[1-9]|1[0-3])$`)

// currentRefPrefixes are unit-ref first segments that belong to the current
// Persona sources when a row carries no explicit Source code. Lookup is
// case-insensitive (keys are lower-cased).
var currentRefPrefixes = map[string]bool{
	"chats": true, "agents": true, "segments": true, "asks": true, "todos": true,
	"about": true, "recordings": true, "memory": true, "docs": true, "kb": true,
	"c": true, "proposal": true, "events": true, "people": true, "projects": true,
	"topics": true,
}

// Place is one coordinate path on the wide-to-narrow place line
//
//	system > space > project-or-workspace > one task/session
//
// An empty coordinate means that level is not specified. Coordinates are
// compared case-insensitively after normalization; display values are kept as
// supplied but deduplication picks an order-independent representative.
type Place struct {
	System  string `json:"system,omitempty"`
	Space   string `json:"space,omitempty"`
	Project string `json:"project,omitempty"`
	Task    string `json:"task,omitempty"`
}

// TodoEndRef is the reserved "until a to-do closes" time end (the event
// integration supplies the close event). This package only holds the reference
// slot: it never subscribes to events or reads to-dos. ResolvedAt is the close
// date (YYYY-MM-DD) supplied later by the event/daily-read path; empty means
// the reference is unresolved and the end is unknown, so it must not expire
// the entry.
type TodoEndRef struct {
	TodoID     string `json:"todo_id"`
	ResolvedAt string `json:"resolved_at,omitempty"`
}

// Citation is one provenance coordinate returned for the line-end source note
// and for audit. It is built from an evidence row, a seed origin, or an active
// "applies here too" correction.
type Citation struct {
	System string `json:"system,omitempty"`
	Place  Place  `json:"place"`
	Day    string `json:"day,omitempty"`
	Source string `json:"source,omitempty"`
	Ref    string `json:"ref,omitempty"`
	N      int    `json:"n,omitempty"`
}

// ApplicabilityInput is the one-entry projection fed to ComputeApplicability.
// Every field is data already persisted on entry.Entry or on its correction
// log; the orchestration layer adapts persisted entries into this shape (see
// ApplicabilityFromEntry). The computation never reaches outside the struct.
type ApplicabilityInput struct {
	// ID is the entry id, carried to the output for audit only; it does not
	// affect any reading.
	ID string `json:"id,omitempty"`

	// Scopes mirrors entry.Entry.Scopes (Kind is one of entry.Scope*).
	Scopes []entry.Scope `json:"scopes,omitempty"`
	// LegacyDefaultGlobal reports that a Scope{Kind:entry.ScopeGlobal} was
	// written by the old "no scope written -> global" default fill
	// (curate.scopesOf before the applicability redesign). Such a global is
	// not an explicit "everywhere" claim: it reads as unstated, while the
	// evidence/seed origins still record where the entry was said. The
	// persisted entry does not record this distinction; the adapter supplies it.
	LegacyDefaultGlobal bool `json:"legacy_default_global,omitempty"`

	// PersonFact marks a fact about the user themselves (entry.SelfFact or a
	// core-profile entry). Facts follow the person: their place is inherently
	// unlimited and an imported workspace marker stays citation only.
	PersonFact bool `json:"person_fact,omitempty"`

	// KnownProjects lists the caller's known project/workspace names (supplied
	// by the caller rather than hard-coded, like MainSpaceNames). Persisted
	// entry.ScopeProject historically acted as a fallback bucket for any
	// non-global/runtime/object scope text (unresolved references such as
	// "this workspace", person names, machine names, or conversation labels).
	// A ScopeProject therefore binds a place limit when its normalized name
	// satisfies any of three resolution paths:
	//   1. it matches KnownProjects (normalized via normCoord);
	//   2. it matches any Evidence[i].Workspace on this entry (code-stamped,
	//      normalized via the same normCoord); or
	//   3. Seed != nil (the entry comes from an imported seed archive whose
	//      project:<name> scope is structured provenance). Known trade-off of
	//      (3): if a seed entry later merges a model-authored fallback
	//      ScopeProject, that name is also treated as resolved; offline
	//      reconciliation audits this rather than ComputeApplicability.
	//
	// Any ScopeProject name that satisfies none of (1)-(3) does not bind a
	// limit, stays unstated, and records "scope_name_unresolved_to_condition"
	// in Basis. When KnownProjects is nil or empty, paths (2) and (3) still
	// resolve code-stamped evidence workspaces and imported seed scopes, while
	// unverified model-authored strings cannot hide entries. ReachProject uses
	// code-stamped Evidence.Workspace directly and is unaffected.
	KnownProjects []string `json:"known_projects,omitempty"`
	// KnownProjectSet is an optional normalized, read-only lookup set bound to
	// KnownProjects' slice header via BindKnownProjectSet. Replacing
	// KnownProjects automatically invalidates this cache so readers rebuild
	// locally without mutating shared structs. Callers must NOT mutate elements
	// of KnownProjects in place after binding; assign a new slice instead.
	KnownProjectSet BoundStringSet `json:"-"`

	// MainSpaceNames lists the space slugs that denote the main conversation
	// space in the caller's deployment (supplied rather than hard-coded). The
	// unstamped empty space always counts as the main/default origin; when
	// the list is empty the library uses ["main"].
	MainSpaceNames []string `json:"main_space_names,omitempty"`
	// MainSpaceNameSet is an optional normalized, read-only lookup set bound to
	// MainSpaceNames' slice header via BindMainSpaceNameSet. Replacing
	// MainSpaceNames automatically invalidates this cache so readers rebuild
	// locally without mutating shared structs. Callers must NOT mutate elements
	// of MainSpaceNames in place after binding; assign a new slice instead.
	MainSpaceNameSet BoundStringSet `json:"-"`

	// Reach and Horizon mirror entry.Leverage.Reach/Horizon, the daily pass's
	// reading of how far/how long the sentence claimed to reach. They are
	// evidence only: ReachOneOff/ReachProject bind a place only when they
	// resolve to concrete coordinates; ReachCrossProject/ReachEveryTurn are
	// frequency/breadth readings recorded in Basis and never raise the place
	// value to unlimited. Horizon is rough duration wording and never produces
	// a computed deadline.
	Reach   string `json:"reach,omitempty"`
	Horizon string `json:"horizon,omitempty"`

	// TimeUnlimitedStated is true only when the user directly stated the rule
	// holds long-term ("from now on", "always") for the time dimension.
	// The model-read Horizon=="lasting" does not set it. It defaults to false;
	// upstream extraction/wiring supplies the direct-statement signal.
	TimeUnlimitedStated bool `json:"time_unlimited_stated,omitempty"`

	// Vt is the entry envelope valid-time block. The time dimension reuses the
	// locked settle.Valid half-open primitive unchanged.
	Vt *entry.ValidTime `json:"vt,omitempty"`

	// Seed mirrors entry.Entry.Seed: the import archive's origin and expiry
	// markers. Seed.Source is itself a system origin and citation when the
	// entry has no evidence covering that system (hypothesis seed imports).
	// Seed.Effective seeds the valid-from bound;
	// Seed.Expiring ("recent"/"role") is a rough marker kept as basis only.
	Seed *entry.SeedInfo `json:"seed,omitempty"`

	// TodoEnd is the reserved to-do-close end reference.
	TodoEnd *TodoEndRef `json:"todo_end,omitempty"`

	// AddressedActors is the sentence's explicit "who this is for" reading
	// after the reference is resolved. Only the four known roles (main,
	// leader, worker, background) bind a limit; blank entries are skipped, and
	// unrecognized non-empty values are recorded in Basis
	// ("addressed_actor_unknown") without binding a limit. Supplied by
	// upstream extraction/wiring; ApplicabilityFromEntry leaves this field
	// unset.
	AddressedActors []ActorRole `json:"addressed_actors,omitempty"`

	// Evidence mirrors entry.Entry.Evidence. Source/Ref classify the system
	// prefix; SessionClass feeds the actor seen-set and main-origin
	// projection; Workspace/Space stamp the place coordinates.
	Evidence []entry.Evidence `json:"evidence"`

	// Corrections are the applicability correction events for this entry,
	// replayed in append order by applicability_corrections.go.
	Corrections []ApplicabilityCorrection `json:"corrections,omitempty"`
}

// PlaceApplicability is the computed where reading (design 3.1).
type PlaceApplicability struct {
	// Value is the three-way place reading.
	Value TriState `json:"value"`
	// LimitedTo are the positive binding nodes: resolved project/one-off
	// scope and reach nodes, plus active concrete correction widens when the
	// base reading is limited (or solely active widens after ExcludeAll).
	// Empty when Value is unlimited or unstated.
	LimitedTo []Place `json:"limited_to"`
	// UsedAt is the set of places where the entry was said or used: evidence
	// location anchors, a seed origin not already covered by evidence, and
	// active "applies here too" targets. It is the growth record and never
	// narrows by itself.
	UsedAt []Place `json:"used_at"`
	// MainRootSystems lists the normalized system keys for which UsedAt holds
	// true system-root provenance (from main-conversation evidence or an
	// explicit system-level "applies here too" widening). System-only entries
	// in UsedAt whose system is NOT in MainRootSystems are unlocated origins
	// (e.g. non-main evidence without ref, or bare seed origins) and never
	// suppress citations as system roots.
	MainRootSystems []string `json:"main_root_systems,omitempty"`
	// NotApplicableAt is the active set of places corrected as not
	// applicable (revoked/overridden events removed). These are hard
	// exclusions at the node and its descendants regardless of Value.
	NotApplicableAt []Place `json:"not_applicable_at"`
	// WidenedTo is the active set of concrete "applies here too" correction
	// targets, kept separate for global/ancestor exclusion lift checks and
	// audit.
	WidenedTo []Place `json:"widened_to,omitempty"`
	// ExcludeAll is set by an active global "not applicable everywhere"
	// correction (unless a later direct global widening overrode it). When
	// ExcludeAll is true, Value is never TriUnlimited.
	ExcludeAll bool `json:"exclude_all,omitempty"`
	// SystemUnknown marks that a constraint, evidence row, citation, or active
	// correction place carries no usable system key: such nodes neither
	// exclude nor suppress citations and the uncertainty is surfaced.
	SystemUnknown bool `json:"system_unknown,omitempty"`
	// Basis lists deterministic evidence codes behind the reading (audit).
	Basis []string `json:"basis"`
}

// ActorApplicability is the computed who-is-doing reading (design 3.2).
type ActorApplicability struct {
	Value      TriState    `json:"value"`
	LimitedTo  []ActorRole `json:"limited_to"`
	SeenAt     []ActorRole `json:"seen_at"`
	Excluded   []ActorRole `json:"excluded"`
	WidenedTo  []ActorRole `json:"widened_to,omitempty"`
	ExcludeAll bool        `json:"exclude_all,omitempty"`
	Basis      []string    `json:"basis"`
}

// TimeApplicability is the computed time-dimension reading.
type TimeApplicability struct {
	// Value is the three-way time reading: limited when an interval bound or
	// a non-empty to-do reference exists; unlimited only when
	// TimeUnlimitedStated is set by a direct long-term statement; unstated
	// otherwise. Unlimited and unstated behave identically in matching (never
	// expire).
	Value TriState `json:"value"`
	// Vt is the effective interval used by matching: the entry envelope block
	// with the seed effective marker filling an empty valid-from. Precision
	// is left as supplied for settle.Valid to interpret.
	Vt *entry.ValidTime `json:"vt,omitempty"`
	// TodoEnd carries the reserved to-do-close reference (with any later
	// resolved close date).
	TodoEnd *TodoEndRef `json:"todo_end,omitempty"`
	// RoughHorizon is the coarse duration reading (days/weeks/months/lasting)
	// kept as basis wording only; "a few weeks/months" never gets a
	// system-computed deadline (design 3.3).
	RoughHorizon string `json:"rough_horizon,omitempty"`
	// SeedExpiring is the seed expiry marker ("recent"/"role") kept as basis.
	SeedExpiring string   `json:"seed_expiring,omitempty"`
	Basis        []string `json:"basis"`
}

// Applicability is the deterministic result of ComputeApplicability: the
// three readings plus the deduplicated citation coordinates. All slices are
// non-nil and sorted so repeated computation and JSON encoding are stable.
type Applicability struct {
	ID        string             `json:"id,omitempty"`
	Place     PlaceApplicability `json:"place"`
	Actor     ActorApplicability `json:"actor"`
	Time      TimeApplicability  `json:"time"`
	Citations []Citation         `json:"citations"`
}

// SystemOfSource classifies the top-level system an evidence/seed origin
// belongs to from its persisted source code and unit-ref prefix (design 3.1:
// the system dimension is only recoverable from the source prefix today;
// seed/<origin> refs and a seed Source of the same origin map to one key, and
// all keys are lower-cased. It is a pure function: the same (source, ref)
// always yields the same key.
func SystemOfSource(source, ref string) string {
	src := strings.TrimSpace(source)
	rf := strings.TrimSpace(ref)
	if sourceCodeRe.MatchString(strings.ToUpper(src)) {
		return SystemPersona
	}
	lowerRef := strings.ToLower(rf)
	if strings.EqualFold(src, SystemSeed) || strings.HasPrefix(lowerRef, SystemSeed+"/") {
		if origin := seedOriginFromRef(rf); origin != "" {
			return normCoord(origin)
		}
		if src != "" && !strings.EqualFold(src, SystemSeed) {
			return normCoord(src)
		}
		return SystemSeed
	}
	if src != "" {
		return normCoord(src)
	}
	if p := refFirstSegment(rf); p != "" {
		np := normCoord(p)
		if currentRefPrefixes[np] {
			return SystemPersona
		}
		return SystemRefPref + np
	}
	return ""
}

// seedOriginFromRef extracts the origin segment of a "seed/<origin>/<id>"
// ref. The prefix match is case-insensitive; the returned segment is
// normalized by the caller.
func seedOriginFromRef(ref string) string {
	trimmed := strings.TrimSpace(ref)
	if len(trimmed) < len(SystemSeed)+1 {
		return ""
	}
	if !strings.EqualFold(trimmed[:len(SystemSeed)+1], SystemSeed+"/") {
		return ""
	}
	rest := trimmed[len(SystemSeed)+1:]
	return strings.TrimSpace(strings.SplitN(rest, "/", 2)[0])
}

// seedOriginSystem returns the normalized system key of a seed import source.
func seedOriginSystem(seed *entry.SeedInfo) string {
	if seed == nil {
		return ""
	}
	return normCoord(strings.TrimSpace(seed.Source))
}

// evidenceCoversSystem reports whether any evidence row already resolves to
// the given normalized system key.
func evidenceCoversSystem(evs []entry.Evidence, sys string) bool {
	sys = normCoord(sys)
	if sys == "" {
		return false
	}
	for _, ev := range evs {
		if SystemOfSource(ev.Source, ev.Ref) == sys {
			return true
		}
	}
	return false
}

// seedCitation builds the provenance coordinate for a seed origin. The day
// uses the user-confirmed date when present, otherwise the import timestamp
// truncated to a day.
func seedCitation(seed *entry.SeedInfo) Citation {
	sys := seedOriginSystem(seed)
	day := strings.TrimSpace(seed.Confirmed)
	if day == "" {
		day = strings.TrimSpace(seed.Imported)
	}
	if len(day) >= 10 && day[4] == '-' && day[7] == '-' {
		day = day[:10]
	}
	ref := ""
	id := strings.TrimSpace(seed.ID)
	if sys != "" && id != "" {
		ref = SystemSeed + "/" + sys + "/" + id
	}
	return Citation{System: sys, Place: Place{System: sys}, Day: day, Source: SystemSeed, Ref: ref}
}

// ActorFromSessionClass maps a persisted evidence row's (source, sessionClass)
// to the coarse actor role used by the actor dimension.
//
//   - SessionDirectHuman maps to ActorMain ONLY when source is S1
//     (entry.SrcAssistant, case-insensitive). Interactive S3 coding-agent
//     sessions also carry SessionDirectHuman (entry/v05_types.go) and are not
//     the main conversation, so non-S1 direct_human returns ("", false).
//   - SessionCodingAgent / SessionDispatchedTask / SessionMetaDev map to
//     ActorWorker.
//   - SessionScheduled maps to ActorBackground.
//   - Unknown/empty classes return ("", false) so legacy rows without the
//     stamp never infer an actor.
func ActorFromSessionClass(source string, c entry.SessionClass) (ActorRole, bool) {
	switch entry.SessionClass(normCoord(string(c))) {
	case entry.SessionDirectHuman:
		if strings.EqualFold(strings.TrimSpace(source), entry.SrcAssistant) {
			return ActorMain, true
		}
		return "", false
	case entry.SessionCodingAgent, entry.SessionDispatchedTask, entry.SessionMetaDev:
		return ActorWorker, true
	case entry.SessionScheduled:
		return ActorBackground, true
	default:
		return "", false
	}
}

// ComputeApplicability derives the three applicability readings from one
// entry projection. It is a pure calculation: no I/O, no model, no
// clock. The result is deterministic for a given input; output order never
// depends on evidence row order.
func ComputeApplicability(in ApplicabilityInput) Applicability {
	mainNames, ok := in.MainSpaceNameSet.Lookup(in.MainSpaceNames)
	if !ok || len(mainNames) == 0 {
		mainNames = mainSpaceNameSet(in.MainSpaceNames)
	}
	var knownProjects map[string]bool
	if len(in.KnownProjects) > 0 {
		if kp, ok := in.KnownProjectSet.Lookup(in.KnownProjects); ok {
			knownProjects = kp
		} else {
			knownProjects = knownProjectNameSet(in.KnownProjects)
		}
	}
	corr := replayApplicabilityCorrections(in.Corrections)

	var extraCitations []Citation
	if seedSys := seedOriginSystem(in.Seed); seedSys != "" && !evidenceCoversSystem(in.Evidence, seedSys) {
		extraCitations = append(extraCitations, seedCitation(in.Seed))
	}
	if len(corr.placeWidened) > 0 {
		extraCitations = append(extraCitations, widenedPlaceCitations(corr.placeWidened)...)
	}

	citations := buildCitations(in.Evidence, extraCitations...)
	app := Applicability{
		ID:        strings.TrimSpace(in.ID),
		Place:     computePlace(in, corr, mainNames, knownProjects, citations),
		Actor:     computeActor(in, corr),
		Time:      computeTime(in),
		Citations: citations,
	}
	return app
}

// BoundStringSet binds a read-only normalized lookup map to the exact []string
// slice header (backing array pointer, length, and nil-ness) from which it was
// computed. If a caller replaces the accompanying []string field after
// construction, Lookup/ValidFor return false and readers rebuild a fresh local
// map without writing back to any shared struct (safe for concurrent reads).
//
// Contract: callers must NOT mutate elements of the bound []string slice in
// place after binding; assign a new slice instead.
type BoundStringSet struct {
	built bool
	src   []string
	set   map[string]bool
}

func sameStringSliceHeader(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return (a == nil) == (b == nil)
	}
	return &a[0] == &b[0]
}

// Lookup returns the cached read-only normalized map iff it was built from the
// exact same slice header as cur.
func (b BoundStringSet) Lookup(cur []string) (map[string]bool, bool) {
	if !b.built || !sameStringSliceHeader(b.src, cur) {
		return nil, false
	}
	return b.set, true
}

// ValidFor reports whether b is built and still bound to the slice header of cur.
func (b BoundStringSet) ValidFor(cur []string) bool {
	return b.built && sameStringSliceHeader(b.src, cur)
}

// BindKnownProjectSet builds a read-only normalized lookup set of caller-verified
// project/workspace names bound to names' slice header.
// Callers must NOT mutate elements of names in place after binding.
func BindKnownProjectSet(names []string) BoundStringSet {
	return BoundStringSet{
		built: true,
		src:   names,
		set:   knownProjectNameSet(names),
	}
}

// knownProjectNameSet builds the normalized set of caller-verified project or
// workspace names.
func knownProjectNameSet(names []string) map[string]bool {
	if len(names) == 0 {
		return nil
	}
	out := make(map[string]bool, len(names))
	for _, n := range names {
		if k := normCoord(n); k != "" {
			out[k] = true
		}
	}
	return out
}

// evidenceWorkspaceSet builds the normalized set of code-stamped Workspace
// coordinates present on an entry's evidence rows, using the same normCoord
// normalization as knownProjectNameSet.
func evidenceWorkspaceSet(evs []entry.Evidence) map[string]bool {
	out := map[string]bool{}
	for _, ev := range evs {
		if k := normCoord(ev.Workspace); k != "" {
			out[k] = true
		}
	}
	return out
}

// BindMainSpaceNameSet builds a read-only normalized lookup set of main-space
// slugs bound to names' slice header.
// Callers must NOT mutate elements of names in place after binding.
func BindMainSpaceNameSet(names []string) BoundStringSet {
	return BoundStringSet{
		built: true,
		src:   names,
		set:   mainSpaceNameSet(names),
	}
}

// mainSpaceNameSet builds the normalized set of space slugs that denote the
// main conversation space. An empty caller list falls back to ["main"]; the
// unstamped empty coordinate is handled separately as the default origin.
func mainSpaceNameSet(names []string) map[string]bool {
	out := make(map[string]bool, len(names)+1)
	for _, n := range names {
		if k := normCoord(n); k != "" {
			out[k] = true
		}
	}
	if len(out) == 0 {
		out[defaultMainSpace] = true
	}
	return out
}

// isMainConversationEvidence reports whether an evidence row is a main
// dialogue origin: an S1 assistant chat (case-insensitive) in a direct-human
// session with no workspace stamp and a space that is either unstamped or one
// of the caller-configured main space names.
func isMainConversationEvidence(ev entry.Evidence, mainNames map[string]bool) bool {
	if !strings.EqualFold(strings.TrimSpace(ev.Source), entry.SrcAssistant) {
		return false
	}
	if entry.SessionClass(normCoord(string(ev.SessionClass))) != entry.SessionDirectHuman {
		return false
	}
	if strings.TrimSpace(ev.Workspace) != "" {
		return false
	}
	space := normCoord(ev.Space)
	return space == "" || mainNames[space]
}

func computePlace(in ApplicabilityInput, corr correctionState, mainNames, knownProjects map[string]bool, citations []Citation) PlaceApplicability {
	p := PlaceApplicability{
		Value:           TriUnstated,
		LimitedTo:       []Place{},
		UsedAt:          []Place{},
		NotApplicableAt: dedupPlaces(placeMapValues(corr.placeExcluded)),
		WidenedTo:       dedupPlaces(widenedPlaceValues(corr.placeWidened)),
		Basis:           []string{},
	}
	p.ExcludeAll = corr.placeExcludeAll
	for _, b := range corr.basis {
		if strings.HasPrefix(b, "place_") || strings.HasPrefix(b, "correction_") {
			p.Basis = append(p.Basis, b)
		}
	}

	// Origin places from evidence and (only when not already covered by
	// evidence) the seed source. These alone derive scopeSystem; correction
	// targets never pollute scopeSystem.
	var originsBuf [4]Place
	var origins []Place
	if len(in.Evidence)+1 <= len(originsBuf) {
		origins = originsBuf[:0]
	} else {
		origins = make([]Place, 0, len(in.Evidence)+1)
	}
	onlySys := ""
	multiSys := false
	var evSystems map[string]bool
	onlyMainRoot := ""
	var mainRoots map[string]bool
	evidenceHasEmptySystem := false

	addEvSys := func(sys string) {
		if multiSys {
			evSystems[sys] = true
			return
		}
		if onlySys == "" || onlySys == sys {
			onlySys = sys
			return
		}
		multiSys = true
		evSystems = map[string]bool{onlySys: true, sys: true}
	}
	hasEvSys := func(sys string) bool {
		if multiSys {
			return evSystems[sys]
		}
		return onlySys != "" && onlySys == sys
	}
	addMainRoot := func(sys string) {
		if mainRoots != nil {
			mainRoots[sys] = true
			return
		}
		if onlyMainRoot == "" || onlyMainRoot == sys {
			onlyMainRoot = sys
			return
		}
		mainRoots = map[string]bool{onlyMainRoot: true, sys: true}
	}

	for _, ev := range in.Evidence {
		usedPlace, isMain := evidenceOriginPlace(ev, mainNames)
		origins = append(origins, usedPlace)
		sys := normCoord(usedPlace.System)
		if sys == "" {
			evidenceHasEmptySystem = true
		} else {
			addEvSys(sys)
			if isMain {
				addMainRoot(sys)
			}
		}
	}
	if seedSys := seedOriginSystem(in.Seed); seedSys != "" && !hasEvSys(seedSys) {
		// Seed origin is NOT main-conversation evidence, so it never joins
		// mainRoots.
		origins = append(origins, Place{System: seedSys})
		addEvSys(seedSys)
	} else if in.Seed != nil && seedSys == "" && strings.TrimSpace(in.Seed.ID) != "" {
		evidenceHasEmptySystem = true
	}

	scopeSystem := ""
	if !multiSys && onlySys != "" {
		scopeSystem = onlySys
	}

	used := origins
	for _, w := range p.WidenedTo {
		used = append(used, w)
		// An explicit system-only "applies here too" target explicitly widens
		// the whole system root.
		if wn := explicitPlaceNode(w); wn.kind == placeKindSystemRoot {
			addMainRoot(wn.coords[0])
		}
	}

	var baseNodes []Place
	var basis []string
	baseUnlimited := false
	var evWorkspaces map[string]bool
	evWorkspacesBuilt := false

	for _, sc := range in.Scopes {
		switch normCoord(sc.Kind) {
		case entry.ScopeGlobal:
			if in.LegacyDefaultGlobal {
				// Old default fill: indistinguishable from "nothing written"
				// at the persisted layer; do not declare unlimited.
				basis = append(basis, "legacy_default_global_is_unstated")
			} else {
				baseUnlimited = true
				basis = append(basis, "explicit_global_scope")
			}
		case entry.ScopeProject:
			name := strings.TrimSpace(sc.Name)
			if name == "" {
				continue
			}
			normName := normCoord(name)
			resolved := knownProjects[normName] || in.Seed != nil
			if !resolved {
				if !evWorkspacesBuilt {
					evWorkspaces = evidenceWorkspaceSet(in.Evidence)
					evWorkspacesBuilt = true
				}
				resolved = evWorkspaces[normName]
			}
			if !resolved {
				// Legacy scopesOf falls back to ScopeProject for any
				// non-global/runtime/object text (unresolved references,
				// person names, machine names). Only names backed
				// by KnownProjects, a code-stamped Evidence.Workspace on this
				// entry, or an imported Seed archive bind; all others stay in
				// the condition sentence with place unstated.
				basis = append(basis, "scope_name_unresolved_to_condition")
				continue
			}
			node := Place{System: scopeSystem, Project: name}
			if in.PersonFact {
				// A self fact follows the person; the imported workspace is
				// citation only.
				used = append(used, node)
				basis = append(basis, "person_fact_scope_as_citation")
			} else {
				baseNodes = append(baseNodes, node)
				basis = append(basis, "project_scope")
			}
		case entry.ScopeRuntime:
			// A runtime names an assistant product; coarse actor roles are
			// carried by AddressedActors/SessionClass, and machine/tool
			// conditions stay in the full condition sentence.
			basis = append(basis, "runtime_scope_not_place_line")
		case entry.ScopeObject:
			// A machine/tool/service object is not a level of the place line;
			// it is one of the open conditions the current assistant judges
			// from the complete condition sentence.
			basis = append(basis, "object_scope_to_condition_sentence")
		}
	}

	if in.PersonFact {
		baseUnlimited = true
		basis = append(basis, "person_fact_place_unlimited")
	}

	switch normCoord(in.Reach) {
	case entry.ReachOneOff:
		// The extraction read "only this one occasion": bind to the specific
		// evidence task/session nodes that carry a unit coordinate.
		basis = append(basis, "reach_one_off_task")
		if !in.PersonFact {
			for _, ev := range in.Evidence {
				if node := evidencePlace(ev); node.Task != "" {
					baseNodes = append(baseNodes, node)
				}
			}
		}
	case entry.ReachTaskKind:
		// Task kind is an open condition judged by the current assistant from
		// the full condition sentence, not a coordinate on the place line.
		basis = append(basis, "reach_task_kind_to_condition_sentence")
	case entry.ReachProject:
		// "Within one project": bind to the distinct project coordinates on
		// the evidence rows; rows without a workspace resolve no node.
		basis = append(basis, "reach_project")
		if !in.PersonFact {
			seen := map[string]bool{}
			for _, ev := range in.Evidence {
				node := evidencePlace(ev)
				if node.Project == "" {
					continue
				}
				bare := Place{System: node.System, Space: node.Space, Project: node.Project}
				k := placeKey(bare)
				if !seen[k] {
					seen[k] = true
					baseNodes = append(baseNodes, bare)
				}
			}
		}
	case entry.ReachCrossProject:
		// Breadth/frequency reading only: recorded in Basis, never a bound.
		basis = append(basis, "reach_cross_project_claim")
	case entry.ReachEveryTurn:
		// "Every turn" is the extraction's trigger-frequency reading, not a
		// place claim: recorded in Basis only, never unlimited.
		basis = append(basis, "reach_every_turn_frequency_only")
	}

	if corr.placeUnlimited {
		baseUnlimited = true
		basis = append(basis, "direct_user_everywhere_correction")
	}

	p.UsedAt = dedupPlaces(used)
	if mainRoots != nil {
		roots := make([]string, 0, len(mainRoots))
		for s := range mainRoots {
			roots = append(roots, s)
		}
		slices.Sort(roots)
		p.MainRootSystems = roots
	} else if onlyMainRoot != "" {
		p.MainRootSystems = []string{onlyMainRoot}
	}
	if len(p.Basis) > 0 {
		p.Basis = sortedUniqueStrings(append(p.Basis, basis...))
	} else {
		p.Basis = sortedUniqueStrings(basis)
	}

	baseNodes = dedupPlaces(baseNodes)
	switch {
	case p.ExcludeAll:
		// An active global negation overrides prior Unlimited and base
		// bindings so Unlimited+ExcludeAll is impossible. Only concrete
		// widens appended AFTER the global negation survive.
		if len(p.WidenedTo) > 0 {
			p.Value = TriLimited
			p.LimitedTo = dedupPlaces(p.WidenedTo)
		} else {
			p.Value = TriUnstated
			p.LimitedTo = []Place{}
		}
	case baseUnlimited:
		// An unlimited reading carries no binding nodes.
		p.Value = TriUnlimited
		p.LimitedTo = []Place{}
	case len(baseNodes) > 0:
		// Limited only when at least one concrete binding node resolved.
		p.Value = TriLimited
		merged := make([]Place, 0, len(baseNodes)+len(p.WidenedTo))
		merged = append(merged, baseNodes...)
		merged = append(merged, p.WidenedTo...)
		p.LimitedTo = dedupPlaces(merged)
	default:
		p.Value = TriUnstated
		p.LimitedTo = []Place{}
	}

	p.SystemUnknown = evidenceHasEmptySystem ||
		corr.placeHasEmptySystem ||
		citationsHaveEmptySystem(citations) ||
		placeSetHasEmptySystem(p.LimitedTo, p.NotApplicableAt, p.WidenedTo, p.UsedAt)
	return p
}

func computeActor(in ApplicabilityInput, corr correctionState) ActorApplicability {
	a := ActorApplicability{
		Value:     TriUnstated,
		LimitedTo: []ActorRole{},
		SeenAt:    []ActorRole{},
		Excluded:  sortedUniqueRoles(actorMapKeys(corr.actorExcluded)),
		WidenedTo: sortedUniqueRoles(actorMapKeys(corr.actorWidened)),
		Basis:     []string{},
	}
	a.ExcludeAll = corr.actorExcludeAll
	for _, b := range corr.basis {
		if strings.HasPrefix(b, "actor_") || strings.HasPrefix(b, "correction_") {
			a.Basis = append(a.Basis, b)
		}
	}

	var seenBuf [4]ActorRole
	seen := seenBuf[:0]
	for _, ev := range in.Evidence {
		if role, ok := ActorFromSessionClass(ev.Source, ev.SessionClass); ok {
			seen = append(seen, role)
		}
	}
	a.SeenAt = sortedUniqueRoles(seen)

	var validRoles []ActorRole
	hasUnknownAddressed := false
	if len(in.AddressedActors) > 0 {
		var roleBuf [4]ActorRole
		validRoles = roleBuf[:0]
		for _, raw := range in.AddressedActors {
			r := normalizeActorRole(raw)
			if r == "" {
				continue
			}
			if !isKnownActorRole(r) {
				hasUnknownAddressed = true
				continue
			}
			validRoles = append(validRoles, r)
		}
	}
	if hasUnknownAddressed {
		a.Basis = append(a.Basis, "addressed_actor_unknown")
	}
	baseRoles := sortedUniqueRoles(validRoles)
	switch {
	case a.ExcludeAll:
		// Active global actor negation overrides prior Unlimited and base
		// addressees so Unlimited+ExcludeAll is impossible. Only concrete
		// actor widens appended after the global negation survive.
		if len(a.WidenedTo) > 0 {
			a.Value = TriLimited
			a.LimitedTo = sortedUniqueRoles(a.WidenedTo)
		} else {
			a.Value = TriUnstated
			a.LimitedTo = []ActorRole{}
		}
	case corr.actorUnlimited:
		a.Value = TriUnlimited
		a.LimitedTo = []ActorRole{}
		a.Basis = append(a.Basis, "direct_user_all_actors_correction")
	case len(baseRoles) > 0:
		// Active actor correction widens join the allowed role set.
		merged := make([]ActorRole, 0, len(baseRoles)+len(a.WidenedTo))
		merged = append(merged, baseRoles...)
		merged = append(merged, a.WidenedTo...)
		a.LimitedTo = sortedUniqueRoles(merged)
		a.Value = TriLimited
		a.Basis = append(a.Basis, "sentence_addressee")
	case len(a.WidenedTo) > 0:
		// Growth on an unstated actor dimension is recorded but does not by
		// itself declare a role limit (symmetric with place growth).
		a.Basis = append(a.Basis, "actor_correction_widen_growth")
	}
	a.Basis = sortedUniqueStrings(a.Basis)
	return a
}

func computeTime(in ApplicabilityInput) TimeApplicability {
	t := TimeApplicability{Basis: []string{}}
	var basis []string
	hasBound := false

	var eff entry.ValidTime
	if in.Vt != nil {
		eff.F = strings.TrimSpace(in.Vt.F)
		eff.T = strings.TrimSpace(in.Vt.T)
		eff.P = strings.TrimSpace(in.Vt.P)
		eff.B = strings.TrimSpace(in.Vt.B)
		if eff.F != "" || eff.T != "" {
			hasBound = true
			basis = append(basis, "valid_time_block")
		}
	}
	if in.Seed != nil {
		if d := strings.TrimSpace(in.Seed.Effective); d != "" && eff.F == "" {
			eff.F = d
			hasBound = true
			basis = append(basis, "seed_effective_from")
		}
		if m := strings.TrimSpace(in.Seed.Expiring); m != "" {
			t.SeedExpiring = m
			basis = append(basis, "seed_expiring_marker")
		}
	}
	if h := normCoord(in.Horizon); h != "" {
		t.RoughHorizon = h
		basis = append(basis, "horizon_rough:"+h)
	}
	if in.TodoEnd != nil {
		todoID := strings.TrimSpace(in.TodoEnd.TodoID)
		resolvedAt := strings.TrimSpace(in.TodoEnd.ResolvedAt)
		if todoID != "" || resolvedAt != "" {
			t.TodoEnd = &TodoEndRef{
				TodoID:     todoID,
				ResolvedAt: resolvedAt,
			}
			hasBound = true
			basis = append(basis, "todo_end_reference")
		}
	}

	if eff.F == "" && eff.T == "" {
		t.Vt = nil
	} else {
		// Keep the supplied precision (possibly empty); settle.Valid derives
		// precision from the bounds itself (no duplicate precision logic).
		vtCopy := eff
		t.Vt = &vtCopy
	}

	if in.TimeUnlimitedStated {
		basis = append(basis, "direct_user_long_term")
	}
	switch {
	case hasBound:
		t.Value = TriLimited
	case in.TimeUnlimitedStated:
		t.Value = TriUnlimited
	default:
		t.Value = TriUnstated
	}
	t.Basis = sortedUniqueStrings(basis)
	return t
}

// ApplicabilityFromEntry projects a persisted entry into the pure input.
//
// Parameters:
//   - legacyDefaultGlobal: must be true when the entry's global scope is the
//     old default fill rather than an explicit claim (persisted entries do not
//     record that distinction; supplied by the caller/reconciliation layer).
//   - corrections: the entry's applicability correction events in append order.
//   - knownProjects: caller-supplied known project/workspace names used to
//     verify entry.ScopeProject entries alongside code-stamped
//     Evidence.Workspace coordinates and imported Seed entries.
//     A ScopeProject binds when its normalized name is in knownProjects, equals
//     any Evidence[i].Workspace on the entry, or the entry has Seed != nil
//     (known trade-off: a fallback ScopeProject merged onto a seed entry also
//     binds; audited offline during reconciliation). Passing nil/empty still
//     resolves evidence workspaces and seed scopes while leaving unverified
//     fallback strings unstated.
//
// Fields left unset by this adapter (supplied by upstream orchestration
// wiring): AddressedActors, TodoEnd, TimeUnlimitedStated, MainSpaceNames.
//
// A nil entry yields a safe empty input (preserving caller flags/corrections/
// knownProjects) instead of panicking. Legacy entries without the envelope Vt
// block but with older ValidFrom/ValidTo fields are projected into a ValidTime
// so their expiry is still honored.
func ApplicabilityFromEntry(e *entry.Entry, legacyDefaultGlobal bool, corrections []ApplicabilityCorrection, knownProjects []string) ApplicabilityInput {
	var evs []entry.Evidence
	if e != nil {
		evs = e.Evidence
	}
	return ApplicabilityFromEntryWithEvidence(e, evs, legacyDefaultGlobal, corrections, knownProjects)
}

// ApplicabilityFromEntryWithEvidence is ApplicabilityFromEntry evaluated over an explicit
// evidence slice (e.g. resolved via State.EntryEvidence under lazy serve mode).
func ApplicabilityFromEntryWithEvidence(e *entry.Entry, evs []entry.Evidence, legacyDefaultGlobal bool, corrections []ApplicabilityCorrection, knownProjects []string) ApplicabilityInput {
	in := ApplicabilityInput{
		LegacyDefaultGlobal: legacyDefaultGlobal,
		KnownProjects:       knownProjects,
		Corrections:         corrections,
	}
	if e == nil {
		return in
	}
	in.ID = e.ID
	in.Scopes = e.Scopes
	in.PersonFact = entryPersonFactWithEvidence(e, evs)
	in.Evidence = evs
	in.Seed = e.Seed
	if e.Vt != nil {
		in.Vt = e.Vt
	} else if strings.TrimSpace(e.ValidFrom) != "" || strings.TrimSpace(e.ValidTo) != "" {
		in.Vt = &entry.ValidTime{
			F: strings.TrimSpace(e.ValidFrom),
			T: strings.TrimSpace(e.ValidTo),
		}
	}
	if e.Leverage != nil {
		in.Reach = e.Leverage.Reach
		in.Horizon = e.Leverage.Horizon
	}
	return in
}

// entryPersonFact reports whether an entry is a fact about the user: a self
// fact or a core-profile entry. It is the one source for ApplicabilityInput
// PersonFact wherever an entry is at hand.
func entryPersonFact(e *entry.Entry) bool {
	return e != nil && (entry.SelfFact(e) || e.MemoryClass == entry.ClassCoreProfile)
}

func entryPersonFactWithEvidence(e *entry.Entry, evs []entry.Evidence) bool {
	return e != nil && (entry.SelfFactWithEvidence(e, evs) || e.MemoryClass == entry.ClassCoreProfile)
}

// evidencePlace projects one evidence row onto the full place line including
// the unit coordinate as the task/session level. The task/session coordinate
// is the unit ref itself (e.g. "chats/<id>", "agents/<id>"). It is used for
// citation coordinates and task-level binding nodes (ReachOneOff).
func evidencePlace(ev entry.Evidence) Place {
	return Place{
		System:  SystemOfSource(ev.Source, ev.Ref),
		Space:   strings.TrimSpace(ev.Space),
		Project: strings.TrimSpace(ev.Workspace),
		Task:    strings.TrimSpace(ev.Ref),
	}
}

// evidenceOriginPlace projects one evidence row onto the growth/citation place
// set and reports whether the row is a true main-conversation origin:
//
//   - an explicit main-conversation origin (S1 + direct_human + unstamped or
//     configured main space + no workspace) returns (Place{System: sys}, true);
//   - a row carrying a space/project stamp returns that location anchor with
//     isMain=false;
//   - any other unlocated row (S3/S5/S8/S11 or non-main S1 without
//     space/workspace) keeps its unit ref as Task when present, or returns a
//     bare system place with isMain=false so it never masquerades as the main
//     root and never suppresses citations.
func evidenceOriginPlace(ev entry.Evidence, mainNames map[string]bool) (Place, bool) {
	sys := SystemOfSource(ev.Source, ev.Ref)
	if isMainConversationEvidence(ev, mainNames) {
		return Place{System: sys}, true
	}
	space := strings.TrimSpace(ev.Space)
	project := strings.TrimSpace(ev.Workspace)
	if space == "" && project == "" {
		return Place{System: sys, Task: strings.TrimSpace(ev.Ref)}, false
	}
	return Place{System: sys, Space: space, Project: project}, false
}

// citationCanonKey builds the case-folded deduplication key for a Citation.
func citationCanonKey(c Citation) string {
	return strings.Join([]string{
		normCoord(c.System),
		placeKey(c.Place),
		strings.TrimSpace(c.Day),
		normCoord(c.Source),
		normCoord(c.Ref),
		strconv.Itoa(c.N),
	}, "\x1f")
}

// citationDisplayLess gives an order-independent choice among casing variants
// that share the same canonical citation key.
func citationDisplayLess(a, b Citation) bool {
	if a.Day != b.Day {
		return a.Day < b.Day
	}
	if a.System != b.System {
		return a.System < b.System
	}
	if a.Source != b.Source {
		return a.Source < b.Source
	}
	if a.Ref != b.Ref {
		return a.Ref < b.Ref
	}
	if a.N != b.N {
		return a.N < b.N
	}
	return placeDisplayLess(a.Place, b.Place)
}

// buildCitations returns the deduplicated, deterministically ordered
// citation coordinates of the evidence rows plus extra origins (uncovered
// seed origins and active "applies here too" correction places).
func buildCitations(evs []entry.Evidence, extra ...Citation) []Citation {
	total := len(evs) + len(extra)
	if total == 0 {
		return []Citation{}
	}
	cleanCit := func(c Citation) Citation {
		c.System = normCoord(c.System)
		c.Place = cleanPlace(c.Place)
		c.Day = strings.TrimSpace(c.Day)
		c.Source = strings.TrimSpace(c.Source)
		c.Ref = strings.TrimSpace(c.Ref)
		return c
	}
	if total == 1 {
		if len(evs) == 1 {
			ev := evs[0]
			return []Citation{cleanCit(Citation{
				System: SystemOfSource(ev.Source, ev.Ref),
				Place:  evidencePlace(ev),
				Day:    ev.Day,
				Source: ev.Source,
				Ref:    ev.Ref,
				N:      ev.N,
			})}
		}
		return []Citation{cleanCit(extra[0])}
	}
	out := make([]Citation, 0, total)
	seen := make(map[string]int, total)
	add := func(c Citation) {
		c = cleanCit(c)
		key := citationCanonKey(c)
		if idx, ok := seen[key]; ok {
			if citationDisplayLess(c, out[idx]) {
				out[idx] = c
			}
			return
		}
		seen[key] = len(out)
		out = append(out, c)
	}
	for _, ev := range evs {
		add(Citation{
			System: SystemOfSource(ev.Source, ev.Ref),
			Place:  evidencePlace(ev),
			Day:    ev.Day,
			Source: ev.Source,
			Ref:    ev.Ref,
			N:      ev.N,
		})
	}
	for _, c := range extra {
		add(c)
	}
	if len(out) > 1 {
		slices.SortFunc(out, func(a, b Citation) int {
			if c := cmp.Compare(a.Day, b.Day); c != 0 {
				return c
			}
			if c := cmp.Compare(a.System, b.System); c != 0 {
				return c
			}
			if c := comparePlaceCanon(a.Place, b.Place); c != 0 {
				return c
			}
			if c := cmp.Compare(normCoord(a.Source), normCoord(b.Source)); c != 0 {
				return c
			}
			if c := cmp.Compare(normCoord(a.Ref), normCoord(b.Ref)); c != 0 {
				return c
			}
			if c := cmp.Compare(a.N, b.N); c != 0 {
				return c
			}
			if citationDisplayLess(a, b) {
				return -1
			}
			if citationDisplayLess(b, a) {
				return 1
			}
			return 0
		})
	}
	return out
}

func citationsHaveEmptySystem(cs []Citation) bool {
	for _, c := range cs {
		if normCoord(c.System) == "" {
			return true
		}
	}
	return false
}

// normCoord is the fingerprint-grade normalization for place/role coordinates:
// trimmed, case-folded and whitespace-collapsed. Display values are preserved
// on the structs; keys and comparisons use the normalized form.
func normCoord(s string) string {
	if s == "" {
		return ""
	}
	// Fast path: already-normalized ASCII strings (trimmed, lowercase, single
	// ASCII spaces, no tabs/newlines/non-ASCII) return without allocation.
	prevSpace := true
	allClean := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 || (c >= 'A' && c <= 'Z') {
			allClean = false
			break
		}
		switch c {
		case ' ':
			if prevSpace {
				allClean = false
			}
			prevSpace = true
		case '\t', '\n', '\v', '\f', '\r':
			allClean = false
		default:
			prevSpace = false
		}
		if !allClean {
			break
		}
	}
	if allClean && !prevSpace {
		return s
	}
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")
}

// normalizeActorRole normalizes a caller-supplied actor role for comparison.
func normalizeActorRole(r ActorRole) ActorRole {
	return ActorRole(normCoord(string(r)))
}

// isKnownActorRole reports whether r (after normalization) is one of the four
// locked actor roles (main, leader, worker, background).
func isKnownActorRole(r ActorRole) bool {
	switch normalizeActorRole(r) {
	case ActorMain, ActorLeader, ActorWorker, ActorBackground:
		return true
	default:
		return false
	}
}

func placeKey(p Place) string {
	return normCoord(p.System) + "\x1f" + normCoord(p.Space) + "\x1f" + normCoord(p.Project) + "\x1f" + normCoord(p.Task)
}

func comparePlaceCanon(a, b Place) int {
	if c := cmp.Compare(normCoord(a.System), normCoord(b.System)); c != 0 {
		return c
	}
	if c := cmp.Compare(normCoord(a.Space), normCoord(b.Space)); c != 0 {
		return c
	}
	if c := cmp.Compare(normCoord(a.Project), normCoord(b.Project)); c != 0 {
		return c
	}
	return cmp.Compare(normCoord(a.Task), normCoord(b.Task))
}

func placeEmpty(p Place) bool {
	return normCoord(p.System) == "" && normCoord(p.Space) == "" &&
		normCoord(p.Project) == "" && normCoord(p.Task) == ""
}

// placeDisplayLess gives a deterministic order among case/whitespace variants
// of the same canonical place so the chosen display value never depends on
// input slice order.
func placeDisplayLess(a, b Place) bool {
	if a.System != b.System {
		return a.System < b.System
	}
	if a.Space != b.Space {
		return a.Space < b.Space
	}
	if a.Project != b.Project {
		return a.Project < b.Project
	}
	return a.Task < b.Task
}

// dedupPlaces deduplicates places by canonical key and returns them sorted by
// key. Among casing variants it keeps the lexicographically smallest raw
// representation, making output bytes independent of input order.
func dedupPlaces(ps []Place) []Place {
	if len(ps) == 0 {
		return []Place{}
	}
	if len(ps) == 1 {
		if placeEmpty(ps[0]) {
			return []Place{}
		}
		return []Place{cleanPlace(ps[0])}
	}
	out := make([]Place, 0, len(ps))
	if len(ps) <= 8 {
		for _, p := range ps {
			if placeEmpty(p) {
				continue
			}
			p = cleanPlace(p)
			found := -1
			for i := range out {
				if comparePlaceCanon(p, out[i]) == 0 {
					found = i
					break
				}
			}
			if found >= 0 {
				if placeDisplayLess(p, out[found]) {
					out[found] = p
				}
				continue
			}
			out = append(out, p)
		}
	} else {
		seen := make(map[string]int, len(ps))
		for _, p := range ps {
			if placeEmpty(p) {
				continue
			}
			p = cleanPlace(p)
			k := placeKey(p)
			if idx, ok := seen[k]; ok {
				if placeDisplayLess(p, out[idx]) {
					out[idx] = p
				}
				continue
			}
			seen[k] = len(out)
			out = append(out, p)
		}
	}
	if len(out) > 1 {
		slices.SortFunc(out, comparePlaceCanon)
	}
	return out
}

func placeSetHasEmptySystem(sets ...[]Place) bool {
	for _, set := range sets {
		for _, p := range set {
			if normCoord(p.System) == "" {
				return true
			}
		}
	}
	return false
}

func sortedUniqueRoles(rs []ActorRole) []ActorRole {
	if len(rs) == 0 {
		return []ActorRole{}
	}
	if len(rs) == 1 {
		r := normalizeActorRole(rs[0])
		if r == "" {
			return []ActorRole{}
		}
		return []ActorRole{r}
	}
	out := make([]ActorRole, 0, len(rs))
	for _, r := range rs {
		r = normalizeActorRole(r)
		if r == "" || slices.Contains(out, r) {
			continue
		}
		out = append(out, r)
	}
	if len(out) > 1 {
		slices.Sort(out)
	}
	return out
}

func sortedUniqueStrings(ss []string) []string {
	if len(ss) == 0 {
		return []string{}
	}
	if len(ss) == 1 {
		s := strings.TrimSpace(ss[0])
		if s == "" {
			return []string{}
		}
		return []string{s}
	}
	out := make([]string, 0, len(ss))
	if len(ss) <= 8 {
		for _, s := range ss {
			s = strings.TrimSpace(s)
			if s == "" || slices.Contains(out, s) {
				continue
			}
			out = append(out, s)
		}
	} else {
		seen := make(map[string]bool, len(ss))
		for _, s := range ss {
			s = strings.TrimSpace(s)
			if s == "" || seen[s] {
				continue
			}
			seen[s] = true
			out = append(out, s)
		}
	}
	if len(out) > 1 {
		slices.Sort(out)
	}
	return out
}

func refFirstSegment(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if i := strings.IndexByte(ref, '/'); i >= 0 {
		return ref[:i]
	}
	return ref
}
