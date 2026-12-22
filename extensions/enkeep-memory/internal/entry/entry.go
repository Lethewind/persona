// Package entry holds every persisted type of the v4 curator: the one entry structure all six facets share, the
// people the user deals with, the correction ledger and friction digs, the sources' status, the switches, the
// first-run questions and the state of the exits. It holds types and small pure helpers only; the logic that fills
// them lives in curate, sources, speaker, signals, people and export, which all import this package (never the
// other way round), so the store can keep everything without import cycles.
//
// See CONTRACT.md next to this file for who writes which field and the file formats of the exits.
package entry

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/opsterms"
)

// Facet is one of the six things the curator is for, plus the people the user deals with (⑤′). They are equal: no
// facet may be dropped, narrowed or filled with generic text to make room for another.
type Facet string

const (
	Interaction Facet = "interaction" // ① how the user and the AI work together
	Tools       Facet = "tools"       // ② how the AI works with tools, machines and runtimes
	Judgement   Facet = "judgement"   // ③ the user's default judgements
	Workflow    Facet = "workflow"    // ④ how the user handles things
	World       Facet = "world"       // ⑤ entities and the physical world: facts, relations, the landscape
	People      Facet = "people"      // ⑤′ people the user deals with: one card per person entry
	Persona     Facet = "persona"     // ⑥ the user as a person
)

// Facets in display order.
var Facets = []Facet{Interaction, Tools, Judgement, Workflow, World, People, Persona}

// Valid says whether f is a known facet.
func (f Facet) Valid() bool {
	for _, x := range Facets {
		if x == f {
			return true
		}
	}
	return false
}

// Grain is how general an entry is: one concrete action, a class of situations, or an abstract tendency.
type Grain string

const (
	Action   Grain = "action"   // one concrete thing done or said, with its own quotes
	Class    Grain = "class"    // a kind of situation and what the user does in it, resting on actions
	Abstract Grain = "abstract" // an overall tendency, resting on ≥3 classes and passing the abstract gate (5.3)
)

// Origin is where an entry comes from: behaviour (the default), what the user wrote about themself ("about me", the
// first-run questions), or the assistant's own memory notes (T2 clue). Only SelfReport and FromOnboarding start stable.
type Origin string

const (
	Behavior       Origin = "behavior"
	SelfReport     Origin = "self_report" // the "about me" notes (T0)
	FromOnboarding Origin = "onboarding"  // an answer to the first-run questions (T0)
	// OriginAssistantNote is an assistant-authored memory file note (S6, T2 clue): never UserOwned and never
	// passed straight into the resident 4 KB block without user corroboration.
	OriginAssistantNote Origin = "assistant_note"
	// Handwritten is the legacy pre-0.4.0 S6 origin value kept for reading/migrating older state.json files.
	// It carries no UserOwned privilege; migrate-v04 rewrites it to OriginAssistantNote.
	Handwritten Origin = "handwritten"
	// Seed is the user's own profile or rules confirmed elsewhere (another memory, a notes file), imported
	// via enkeep_seed_import. Unlike the others it starts a candidate: it reaches the
	// exits only once the user's own records bear it out (an action filed under it), and never while K21 is off.
	Seed Origin = "seed"
)

// IsAssistantNote reports whether o is an S6 assistant-authored note (current or legacy pre-0.4.0 value).
func IsAssistantNote(o Origin) bool {
	return o == OriginAssistantNote || o == Handwritten
}

// MemoryClass classifies an entry's architectural role, lifecycle and exit routing.
type MemoryClass string

const (
	ClassCoreProfile       MemoryClass = "core_profile"       // A1: user identity, stage & anti-misread boundaries
	ClassPrinciple         MemoryClass = "principle"          // A2: cross-scene cognitive & decision principles
	ClassUniversalContract MemoryClass = "universal_contract" // B: cross-tool universal AI collaboration rules
	ClassWorkflowPolicy    MemoryClass = "workflow_policy"    // B2 (v0.6): cross-session collaboration/routing policy with decay & supersede chain
	ClassEnvProcedure      MemoryClass = "env_procedure"      // C (v0.6): host/tool/command/path/repo procedure (recall-only, never global standing)
	ClassOpsRunbook        MemoryClass = "ops_runbook"        // C (legacy): kept intact for 0.5.4 forward/backward compatibility
	ClassEntityDossier     MemoryClass = "entity_dossier"     // persistent named entity facts & structural relations
	ClassEphemeral         MemoryClass = "ephemeral"          // short-lived status/meetings/PR progress (14-30d TTL)
)

// SeedInfo is where a seed entry came from, in the import's general format (internal/seed).
type SeedInfo struct {
	Source    string `json:"source"`              // enkeep, a file, another memory
	ID        string `json:"id"`                  // the item's id at the source: a later import updates it
	Kind      string `json:"kind"`                // rule | fact | guardrail | preference
	Hard      bool   `json:"hard,omitempty"`      // a hard rule the user confirmed: never turned by counter-examples alone
	Category  string `json:"category,omitempty"`  // the source's category
	Confirmed string `json:"confirmed,omitempty"` // when the user confirmed it at the source (YYYY-MM-DD)
	Effective string `json:"effective,omitempty"` // from when it holds (YYYY-MM-DD)
	// Expiring: "recent" (what the user is doing now) or "role" (responsibilities) date; "" never by itself.
	Expiring string `json:"expiring,omitempty"`
	Imported string `json:"imported"` // when it was imported (RFC 3339)
	Text     string `json:"text"`     // the text as the source has it, to tell a change at the next import
}

// Status of an entry. Thresholds adapt to the user's amount of data (4.4): see curate's thresholds.
type Status string

const (
	Candidate Status = "candidate"
	Stable    Status = "stable"
	Shifting  Status = "shifting" // recent counter-examples ≥ 25%: shown, not exported
	Dormant   Status = "dormant"  // quiet for 90 active days (180 for established entries); a confirmed entry is asked about once, not dropped
	Retired   Status = "retired"  // superseded, invalidated (valid_to set) or merged into another
)

// Domain: what an observation is about, judged from its topic (not its source).
const (
	Work = "work"
	Life = "life"
)

// The K13 names, before 0.2.0-beta.40 (category.go maps them: family is part of relationships). Content in them is
// collected and tagged now; K13.<category> on lets that category into the resident exits (the user's widening).
const (
	SensEmotion = "emotion"
	SensFinance = "finance"
	SensHealth  = "health"
	SensFamily  = "family"
)

// Sensitives lists the categories in display order.
var Sensitives = []string{SensEmotion, SensFinance, SensHealth, SensFamily}

// Parts of a person's card (⑤′), kept and shown apart.
const (
	PartFact       = "fact"       // role, what they are responsible for, relation to the user, projects
	PartUserEval   = "user_eval"  // what the user said about them, in the user's words
	PartInferred   = "inferred"   // a profile or judgement the model drew: always labelled, with evidence
	PartCommitment = "commitment" // a promise either way, with a due date when known
)

// Scope kinds: where an entry holds.
const (
	ScopeGlobal  = "global"
	ScopeRuntime = "runtime" // an assistant or agent runtime
	ScopeProject = "project"
	ScopeObject  = "object" // a machine, a tool, a service
)

// Scope is one place an entry holds. Entries alike in content but differing in scope merge, taking the union.
type Scope struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

// Source codes. Evidence carries one; the sources card lists them.
const (
	SrcAssistant = "S1"  // the user's chats with the assistant (assistant.read)
	SrcAsk       = "S2"  // ask_user questions and answers (agents.read interactions)
	SrcAgent     = "S3"  // other agents' sessions: text and folded work (agents.read items, fold_work=1)
	SrcTools     = "S4"  // a dug segment of tool calls and results, from S3 or the assistant's own session
	SrcTodo      = "S5"  // to-dos and their decisions (todos.read)
	SrcMemory    = "S6"  // the assistant's hand-written memory (requires hub memory read capability)
	SrcAbout     = "S7"  // "about me" (assistant.ask, NotesEffective)
	SrcChat      = "S8"  // connected message sources: chats, mail, code, docs, meetings, events (kb.read)
	SrcKB        = "S9"  // the knowledge base's people, projects, relations and kb.owner
	SrcRecording = "S11" // recordings, minutes and day reviews (kb.read recordings)
	SrcLedger    = "S12" // assistant structured ledger entries (assistant.entries.read)
	SrcSent      = "S13" // sent-as-user provenance on archived chats (sent.read)
)

// Who a line is by, after speaker resolution (3.2).
const (
	WhoSelf = "self" // the user
	// "person:<kb id>" for someone the knowledge base has; "" when the line could not be resolved.
)

// Evidence anchors an entry to one line. Quote is the original words, never translated.
type Evidence struct {
	Source   string `json:"source"`            // S1…S11
	Ref      string `json:"ref"`               // "<kind>/<id>" of the unit (a chat, an agent session, a to-do…)
	Day      string `json:"day"`               // YYYY-MM-DD, local
	N        int    `json:"n,omitempty"`       // line number in the unit's day
	Seq      int    `json:"seq,omitempty"`     // agent session item sequence, when it came from items
	Speaker  string `json:"speaker,omitempty"` // the display name as written
	Who      string `json:"who,omitempty"`     // WhoSelf, "person:<id>" or "" (unresolved)
	Role     string `json:"role,omitempty"`    // voice.Role*: user, assistant, agent_draft, bot, other
	Quote    string `json:"quote,omitempty"`   // original words when inline; omitted when externalized to quotes-v3.jsonl
	QuoteRef string `json:"qr,omitempty"`      // content-addressed key in quotes-v3.jsonl when Quote is externalized
	// Reported: the line talks about the entry's subject (someone else speaking of a person), not by them.
	Reported bool `json:"reported,omitempty"`
	// v0.5 source-authority, attribution, space, and revision provenance fields (all optional for 0.4.3 compatibility).
	SessionClass   SessionClass     `json:"session_class,omitempty"`
	Authority      SpeakerAuthority `json:"authority,omitempty"`
	ReportedBy     string           `json:"reported_by,omitempty"`
	Workspace      string           `json:"workspace,omitempty"`
	Space          string           `json:"space,omitempty"`
	SourceRev      string           `json:"source_rev,omitempty"`
	MinutesVersion int              `json:"minutes_version,omitempty"`
	// Optional channel and envelope provenance fields, all using
	// omitempty so legacy evidence rows round-trip unchanged.
	// Ch is the five-level channel (ChannelConfirm…ChannelDerived). It is normally left
	// empty and derived purely from Source plus authority/unit metadata by ChannelOf;
	// it is persisted only when a source adapter has more exact channel information.
	// ChannelOf keeps S11 recordings on ChannelASR even when a stale or wrong
	// explicit value is present.
	Ch Channel `json:"ch,omitempty"`
	// Chg marks that the line expresses a change from one value to another.
	Chg bool `json:"chg,omitempty"`
	// Unc marks that the value contains proper names or numbers uncertain in a
	// speech transcription; such a row must not fill a core slot alone.
	Unc bool `json:"unc,omitempty"`
	// Era is the provenance epoch stamp of this evidence line. Empty means the live daily
	// lane; EraHistory ("history") is stamped on every evidence row produced by
	// the history executor from the one-pass multi-year backfill. History-era
	// evidence is isolated: it never counts toward active days and never joins
	// rule/trait frequency promotion; volatile core slots are never turned by
	// it, while stable empty slots may be filled with a historical date mark.
	// omitempty keeps legacy state.json files (which have no era field)
	// loading and re-serializing byte-for-byte identical.
	Era string `json:"era,omitempty"`
	// Note carries optional structured provenance annotations (e.g. stale body
	// fetch timestamp from KB completeness envelope). Empty for normal evidence
	// so legacy state.json files round-trip byte-for-byte identical.
	Note string `json:"note,omitempty"`
}

// Era labels the evidence epoch. The empty string is
// the default live-lane era; EraHistory marks historical backfill evidence.
const EraHistory = "history"

// HasQuote reports whether ev carries a quote either inline or externalized in quotes-v3.jsonl.
func (ev Evidence) HasQuote() bool {
	return ev.Quote != "" || ev.QuoteRef != ""
}

// QuoteRefFor returns the deterministic, collision-resistant content key for a non-empty quote string
// stored in the quotes-v3.jsonl sidecar (72-bit truncated SHA-256 encoded as 12 base64url ASCII chars).
func QuoteRefFor(quote string) string {
	if quote == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(quote))
	return base64.RawURLEncoding.EncodeToString(sum[:9])
}

// Impact is the real check that replaced "≥8 characters" (5.0): which assistant action changes, at which moment,
// for which object. An entry that cannot name one is not kept.
type Impact struct {
	Moment string `json:"moment"`           // see Moments
	Action string `json:"action"`           // what the assistant does differently
	Object string `json:"object,omitempty"` // the person, project, machine, tool or kind of task
}

// Moments an impact may name: each maps to an exit.
var Moments = []string{
	"every_turn",   // exit A
	"ask_user",     // exit A, F: when asking the user
	"report",       // exit A: when reporting back
	"dispatch",     // exit D: when sending an agent
	"task_start",   // exit B: when a kind of task starts
	"use_object",   // exit B: when touching that machine or tool
	"reply_person", // exit E: when triaging or drafting a reply to someone
	"kb_lookup",    // exit C: when the knowledge base is asked about it
}

// Commitment is a promise either way (⑤ and ⑤′).
type Commitment struct {
	From string `json:"from"`          // WhoSelf or "person:<id>"
	To   string `json:"to"`            // WhoSelf or "person:<id>"
	What string `json:"what"`          // what was promised
	Due  string `json:"due,omitempty"` // YYYY-MM-DD
	Done string `json:"done,omitempty"`
}

// UserEdit is the user's own version of an entry's text or its exit text: never overwritten by the curator; when
// the basis changes the page only says so.
type UserEdit struct {
	Text string `json:"text"`
	At   string `json:"at"`
}

// Verdict is one mark on the check page: right, wrong or unsure. Wrong withdraws the entry from every exit at once
// and keeps it as a counter-example.
type Verdict struct {
	Mark string `json:"mark"` // right | wrong | unsure
	At   string `json:"at"`
	By   string `json:"by"` // user | model
	Note string `json:"note,omitempty"`
}

// ExportText is an entry rewritten for an exit, with the hash of the body it was written from (6.4).
type ExportText struct {
	Text  string `json:"text"`
	Basis string `json:"basis"` // sha1 of the entry's Text and structured fields when it was written
	At    string `json:"at"`
	User  string `json:"user,omitempty"` // the user's own exit wording: kept even when Basis changes
	// Withheld: at the rewrite the model could name no moment the assistant would act differently for this line
	// (the empty-talk question, 5.0): it stays on the page and out of the exits until its basis changes.
	Withheld bool `json:"withheld,omitempty"`
}

// EntryKind is the envelope kind of an Entry. The empty value is a legacy entry:
// it carries none of the new envelope fields and every existing behavior stays
// byte-for-byte unchanged. The six kinds share one ValidTime structure and differ
// only in lifecycle policy.
type EntryKind string

const (
	KindState    EntryKind = "state"    // a current slot value held over an interval
	KindEvent    EntryKind = "event"    // a dated happening; never superseded or decayed
	KindPlan     EntryKind = "plan"     // a plan whose deadline/expiry is vt.t
	KindRule     EntryKind = "rule"     // a rule with a review/expiry date in vt.t
	KindTrait    EntryKind = "trait"    // a held trait or view; a new wording with chg supersedes
	KindRelation EntryKind = "relation" // a relationship held over an interval
)

// EntryKinds lists all six envelope kinds in canonical order.
var EntryKinds = []EntryKind{KindState, KindEvent, KindPlan, KindRule, KindTrait, KindRelation}

// Valid reports whether k is one of the six locked envelope kinds.
func (k EntryKind) Valid() bool {
	return slices.Contains(EntryKinds, k)
}

// ValidTime is the shared valid-time block of the entry envelope: one structure
// and one set of primitives for every EntryKind, with no rank-specific or
// age-specific fields. F and T are the inclusive start and the exclusive end,
// each written at one of three precisions: "YYYY", "YYYY-MM" or "YYYY-MM-DD";
// an empty bound means open. The observation time stays the evidence row's Day;
// "when said" and "valid from" are deliberately separate.
type ValidTime struct {
	F string `json:"f,omitempty"` // valid from (inclusive): YYYY | YYYY-MM | YYYY-MM-DD
	T string `json:"t,omitempty"` // valid to (exclusive): same precision; empty = open
	P string `json:"p,omitempty"` // precision: day | month | year | unknown
	B string `json:"b,omitempty"` // basis: stated | event | calendar | observed
}

// ValidTime precision values (ValidTime.P).
const (
	VTPrecDay     = "day"
	VTPrecMonth   = "month"
	VTPrecYear    = "year"
	VTPrecUnknown = "unknown"
)

// ValidTime basis values (ValidTime.B): where the interval bounds came from.
const (
	VTBasisStated   = "stated"   // the words state the effective date
	VTBasisEvent    = "event"    // the event's own date
	VTBasisCalendar = "calendar" // derived from a calendar entry
	VTBasisObserved = "observed" // not stated; degenerates to the observation day
)

// Entry is one thing learned, in any facet and grain. Facet-specific fields are empty where they do not apply.
type Entry struct {
	ID    string `json:"id"`
	Facet Facet  `json:"facet"`
	Grain Grain  `json:"grain"`
	// Type is the open type of the facet: an interaction kind (①), object kind (②: machine, tool, runtime, model,
	// gateway), fork type (③), task type (④), relation or fact kind (⑤), profile key (⑥). For ⑤′ it is the
	// dimension of the card line (role, responsibility, collaboration, responsiveness, style…). Types come from the
	// user's own data (State.Types), never from a fixed list.
	Type string `json:"type,omitempty"`
	// Text is the body in the target language. Quotes in Evidence stay as said.
	Text string `json:"text"`

	// Optional entry envelope: kind, valid-time block, and verbatim caliber
	// qualifier for slot rendering. Every field is omitempty so legacy state files
	// load and re-serialize byte-for-byte identical and old entries keep their
	// exact behavior. The Evidence.Era field is stamped by the history backfill
	// executor; see EraHistory.
	Kind EntryKind  `json:"kind,omitempty"`
	Vt   *ValidTime `json:"vt,omitempty"`
	Qual string     `json:"qual,omitempty"`

	// ③④① situation, choice and reason; ② object, approach and pitfall.
	Situation string `json:"situation,omitempty"` // the fork, the kind of situation or occasion
	Choice    string `json:"choice,omitempty"`    // what the user chose or does
	Rejected  string `json:"rejected,omitempty"`  // what was not chosen
	Why       string `json:"why,omitempty"`       // the user's reason (original or labelled inferred)
	Exception string `json:"exception,omitempty"` // when the user does otherwise
	Object    string `json:"object,omitempty"`    // ②: the machine, tool or runtime; ④⑤: the project
	Pitfall   string `json:"pitfall,omitempty"`   // ②: what fails
	Fix       string `json:"fix,omitempty"`       // ②: how it was got around
	// Default is what a capable person who does not know the user would do: required to lift to Abstract (5.3).
	Default    string   `json:"default,omitempty"`
	Situations []string `json:"situations,omitempty"` // Abstract: the ≥2 situation types it governs

	// ⑤′ people.
	Person     string      `json:"person,omitempty"` // "person:<kb id>" the card belongs to
	Part       string      `json:"part,omitempty"`   // PartFact, PartUserEval, PartInferred, PartCommitment
	Commitment *Commitment `json:"commitment,omitempty"`
	// ⑤ world: the relation, when the entry is one (subject and object are "person:<id>" or "project:<id>").
	Subject   string `json:"subject,omitempty"`
	Predicate string `json:"predicate,omitempty"`
	Target    string `json:"target,omitempty"`

	Inferred     bool   `json:"inferred,omitempty"`      // the model's reading, not stated
	ReportedOnly bool   `json:"reported_only,omitempty"` // rests only on what others said about the subject
	SingleSource bool   `json:"single_source,omitempty"` // ⑤: one source so far (4.4); exits D and E carry the mark
	Domain       string `json:"domain,omitempty"`        // Work | Life
	Sensitive    string `json:"sensitive,omitempty"`     // before 0.2.0-beta.40: one of Sensitives; read by Cats
	// Categories (category.go): what the entry is about among health, finance, relationships, emotion and legal_id,
	// and who tagged each; none: general. CatsRemoved are the ones the user took off (never added back but by them).
	Categories  []Category `json:"categories,omitempty"`
	CatsRemoved []string   `json:"cats_removed,omitempty"`
	// Tagged: its categories and source space were decided by the plugin's tagging (0.2.0-beta.40 rules: the model's
	// label, the money and legal words, the space's defaults) when it was read or imported. An entry from before
	// carries only the old model label, if any; the memory source answers tagged false while one is in the pool.
	Tagged bool `json:"tagged,omitempty"`
	// OriginSpace is the slug of the space the entry's first evidence was said in ("": the main space).
	OriginSpace string  `json:"origin_space,omitempty"`
	Scopes      []Scope `json:"scopes,omitempty"`
	// ScopeDefaulted is a TRANSITIONAL truth marker (applicability redesign E2):
	// true when the global scope on this entry was filled by the deterministic
	// default because the model did not state how far the rule reaches (empty
	// scope, or only time words such as "always") on a daily/21+ answer. An
	// explicitly stated global or a concrete place leaves it false; every
	// pre-E2 entry is treated as an explicit global (field absent = false).
	// Existing readers do not read it; E9 switches the roster selection to the
	// new applicability algorithm and then this marker together with the old
	// global default is removed. omitempty keeps old state bytes unchanged.
	ScopeDefaulted bool       `json:"scope_defaulted,omitempty"`
	Impact         Impact     `json:"impact"`
	Evidence       []Evidence `json:"evidence"`

	// Members are lower-grain entries: a class's actions, an abstract entry's classes. Parent is the class an
	// action was filed under. Counters are actions that went against it.
	Members  []string `json:"members,omitempty"`
	Parent   string   `json:"parent,omitempty"`
	Counters []string `json:"counters,omitempty"`

	// Counting (5.0): one per entry, session and day. Chances are the times the kind of situation came up
	// (for ③④: the class's fork seen, whatever was chosen). ActiveDays are distinct days with any source data on
	// which it was seen. Kinds are the distinct source codes.
	First      string   `json:"first"`
	Last       string   `json:"last"`
	Count      int      `json:"count"`
	Chances    int      `json:"chances,omitempty"`
	Sessions   int      `json:"sessions,omitempty"`
	ActiveDays []string `json:"active_days,omitempty"`
	Kinds      []string `json:"kinds,omitempty"`

	Status   Status `json:"status"`
	StatusAt string `json:"status_at,omitempty"`
	// Effective is when the entry first went into an exit: recurrences of a correction count from here (5.1).
	Effective string `json:"effective,omitempty"`
	ValidFrom string `json:"valid_from,omitempty"`
	ValidTo   string `json:"valid_to,omitempty"` // set when invalidated; the entry is kept, not deleted

	Origin        Origin      `json:"origin"`
	OriginVersion string      `json:"origin_version,omitempty"` // prompt@ruleset, or the memory file's hash
	MemoryClass   MemoryClass `json:"memory_class,omitempty"`   // architectural memory class
	Seed          *SeedInfo   `json:"seed,omitempty"`           // Origin Seed: where it came from

	User       *UserEdit   `json:"user,omitempty"`
	Pinned     bool        `json:"pinned,omitempty"`
	Deleted    bool        `json:"deleted,omitempty"` // a tombstone: the same content extracted again is dropped
	Verdicts   []Verdict   `json:"verdicts,omitempty"`
	Export     *ExportText `json:"export,omitempty"`
	MergedInto string      `json:"merged_into,omitempty"`

	Flags   []string `json:"flags,omitempty"`
	Updated string   `json:"updated"`

	// Leverage is how far and how long the entry reaches, and the principle behind it, as the daily pass read them
	// (daily/17, leverage.go). Absent on entries read before; the score falls back to the other fields then.
	Leverage *Leverage `json:"leverage,omitempty"`

	// v0.5 lifecycle-clock, guardrail-exemption, ledger-link, and seed-trust fields (all optional for 0.4.3 compatibility).
	Clock           ClockKind `json:"clock,omitempty"`
	GuardrailExempt bool      `json:"guardrail_exempt,omitempty"`
	LedgerRef       string    `json:"ledger_ref,omitempty"`
	TrustLevel      string    `json:"trust_level,omitempty"`

	// v0.6 forward-compatible classification and persisted provenance sets (all omitempty; never mutates 0.5.4 MemoryClass).
	MemoryClassV06     MemoryClass `json:"memory_class_v06,omitempty"`
	ObservedSceneTypes []string    `json:"observed_scene_types,omitempty"`
	ObservedUserWeeks  []string    `json:"observed_user_weeks,omitempty"`

	// v0.7 forward-compatible ingestion date/timestamp (YYYY-MM-DD or RFC3339, omitempty; reserved for as-of
	// ingestion-latency slicing in offline evaluation without altering production behavior).
	IngestedAt string `json:"ingested_at,omitempty"`

	// MemberSummary is a read-only projection of Members/Counters materialized on hot entries when cold tiering
	// moves lower-grain members off the hot heap. Omitted when all members are in memory.
	MemberSummary *MemberSummary `json:"member_summary,omitempty"`

	// Claims holds per-group sighting sets for applicability readings. Omitted when nil so legacy state stays unchanged.
	Claims *Claims `json:"claims,omitempty"`

	// gen tracks the Copy-on-Write generation of this in-memory Entry pointer (never serialized).
	// Any mutation when Store.publishedGen > 0 and e.gen <= publishedGen clones the Entry first.
	gen uint64
}

// Shown is the text the user sees: their own version when they wrote one.
func (e *Entry) Shown() string {
	if e.User != nil && e.User.Text != "" {
		return e.User.Text
	}
	return e.Text
}

// Live says whether an entry may be used at all: not deleted, retired or merged, not marked wrong last.
func (e *Entry) Live() bool {
	if e.Deleted || e.Status == Retired || e.MergedInto != "" || e.ValidTo != "" {
		return false
	}
	if n := len(e.Verdicts); n > 0 && e.Verdicts[n-1].Mark == "wrong" {
		return false
	}
	return true
}

// IsTrueUserOwned is the single source of truth for T0 user-sovereign entries:
// SelfReport ("about me"), FromOnboarding, Pinned, or a non-empty user edit.
// S6 assistant notes (OriginAssistantNote and legacy Handwritten) are never user-owned.
func IsTrueUserOwned(e *Entry) bool {
	if e == nil {
		return false
	}
	if e.Pinned || e.Origin == SelfReport || e.Origin == FromOnboarding {
		return true
	}
	return e.User != nil && strings.TrimSpace(e.User.Text) != ""
}

// PayloadTexts returns the entry's own structured text fields (never raw Evidence quotes and never assistant-authored
// Impact hints) for Payload-First sensitivity checks and deterministic ops-runbook classification.
// For work-methodology facets, Rejected and Object are excluded so negative examples or task object names do not
// trigger false-positive sensitivity labels on general work rules.
func (e *Entry) PayloadTexts() []string {
	if e == nil {
		return nil
	}
	if IsWorkMethodFacet(e.Facet) {
		return []string{e.Shown(), e.Text, e.Situation, e.Choice, e.Exception}
	}
	return []string{
		e.Shown(), e.Text, e.Situation, e.Choice, e.Rejected,
		e.Why, e.Exception, e.Object, e.Pitfall, e.Fix,
	}
}

var (
	// opsRunbookCommandRe detects concrete CLI tools, shell invocations, file/script paths, CLI flags, env vars and git/CI ops.
	opsRunbookCommandRe = regexp.MustCompile(`(?i)` +
		`\b(git|gh|ssh|scp|rsync|docker(\s+compose)?|kubectl|helm|npm|pnpm|yarn|cargo|go\s+(test|vet|build|run|mod|fmt)|` +
		`python3?|pytest|curl|wget|brew|apt(-get)?|systemctl|launchctl|tmux|xcodebuild|xcrun|simctl|adb|gradle|` +
		`make|cmake|jq|sed|awk|lsof|pkill|crontab|sqlite3|psql|gofmt|xcodegen)\b` +
		`|~/[a-z0-9._-]+|/(tmp|etc|usr|var|opt|home|users)/[a-z0-9._/-]+` +
		`|(?:^|[\s(])--[a-z][a-z0-9-]+` +
		`|\b[a-z0-9_-]+\.(sh|py|go|json|yaml|yml|toml|env|plist|service|sql|xcstrings|xcodeproj)\b` +
		`|\b[A-Z][A-Z0-9_]{2,}_(KEY|TOKEN|URL|HOST|PORT|DIR|PATH|ENV|HOME|CONFIG|SECRET)\b` +
		`|\borigin/(main|master)\b|\b(worktree|squash[- ]?merge|cherry-pick|dockerfile|makefile|workflow\.yml)\b`)

	// opsRunbookInfraRe detects generic infra services, concrete host/node identifiers, and API mechanics.
	// It holds no deployment-specific or personal names: a deployment's own hosts, private services and internal
	// tools come exclusively from its runtime ops term list (internal/opsterms), consulted beside these patterns.
	// Generic collaboration/dispatch verbs (ask_user, todo_create, decisions_query, etc.) are intentionally excluded
	// so cross-project interaction contracts are not misclassified as environment runbooks.
	opsRunbookInfraRe = regexp.MustCompile(`(?i)` +
		`localhost:\d+|127\.0\.0\.1|\b\d{1,3}(?:\.\d{1,3}){3}:\d+\b` +
		`|\b(wsl2?|vps|nas|ec2|s3|rds|k8s|kubernetes|nginx|caddy|systemd|vpn|wireguard|cdn|` +
		`postgres(ql)?|redis|mysql|mongodb|mac\s*mini|ubuntu|debian|centos|alpine|jump[- ]?host|bastion)\b` +
		`|\b(host|node|server|box|vm|machine|runner|db|proxy|gateway)[-_][a-z0-9._-]+\b` +
		`|\b(codex|claude\s*code|opencode|cursor|aider|copilot|` +
		`password\s*manager|keychain|mcp|webhook|oauth|jwt|grpc|websocket|` +
		`http\s*[45]\d\d|rate\s*limit|api\s*(key|token|limit|quota|endpoint)|rest\s*api|graphql|cron(tab)?|launchd|` +
		`testflight|deriveddata|app\s*store\s*connect)\b`)

	// opsRunbookZHRe detects Chinese concrete environment/deployment/CI/script/quota/platform-mechanism runbooks.
	// Generic collaboration rules (progress reporting, authorized execution, PR/milestone governance) are excluded so
	// they pass cleanly into ClassUniversalContract.
	opsRunbookZHRe = regexp.MustCompile(`(?i)` +
		`部署到|部署脚本|放\s*VPS|CI\s*门禁|门禁脚本|门禁机|构建机|测试机|预发机|定时脚本|端口转发|跳板机|容器镜像|镜像升级|` +
		`轮换密钥|API\s*限流|额度.{0,8}分流|改配置前.{0,6}备份|工作树|推分支|拉取仓库|环境变量|` +
		`合并脚本|squash\s*merge`)

	// opsScopeInfraRe identifies concrete machine/host/tool/service object scopes (excluding abstract topics such as
	// general progress reporting or communication norms).
	opsScopeInfraRe = regexp.MustCompile(`(?i)` +
		`\b(host|node|server|box|vm|machine|runner|db|redis|pg|postgres|mysql|proxy|gateway|cli|script|service|api|bot)[-_][a-z0-9._-]+\b` +
		`|主机|节点|服务器|跳板机|测试机|预发机|构建机|门禁机|容器|数据库|脚本|网关|端口|仓库|镜像|命令行|终端|代理`)
)

func isConcreteInfraScopeName(name string) bool {
	n := strings.TrimSpace(name)
	if n == "" {
		return false
	}
	mask := opsPrefilter.scan(n)
	return (mask&opsBitCommand != 0 && opsRunbookCommandRe.MatchString(n)) ||
		(mask&opsBitInfra != 0 && opsRunbookInfraRe.MatchString(n)) ||
		opsterms.Match(n) ||
		(mask&opsBitZH != 0 && opsRunbookZHRe.MatchString(n)) ||
		(mask&opsBitScopeInfra != 0 && opsScopeInfraRe.MatchString(n))
}

// ClassifyOpsRunbook deterministically reports whether e is a Class C environment/tool procedure:
// an entry explicitly tagged ClassEnvProcedure or ClassOpsRunbook (when not refined to another v0.6 class such as
// workflow_policy or universal_contract), or any non-world/non-people entry whose own text or concrete infra object
// scope binds to specific hosts, CLI commands, flags, scripts, APIs, or deployment-configured opsterms.
// The blanket Tools-facet ban is lifted in v0.6: universal cross-project rules in Tools are evaluated by content/scope
// rather than facet alone, while unclassified Tools/Workflow entries still default safely to env_procedure in
// ClassifyMemoryClassV06.
func ClassifyOpsRunbook(e *Entry) bool {
	if e == nil {
		return false
	}
	if e.MemoryClassV06 != "" {
		return e.MemoryClassV06 == ClassEnvProcedure || e.MemoryClassV06 == ClassOpsRunbook
	}
	if e.MemoryClass == ClassEnvProcedure || (e.MemoryClass == ClassOpsRunbook && e.Facet != Tools && e.Facet != Workflow) {
		return true
	}
	if e.Facet == World || e.Facet == People {
		return false
	}
	if e.MemoryClass == ClassUniversalContract || IsGuardrailExempt(e) {
		return false
	}
	// Intentional raw-field heuristic for ops-runbook classification, not applicability admission.
	hasGlobal := false
	hasConcreteInfraScope := false
	for _, s := range e.Scopes {
		if s.Kind == ScopeGlobal {
			hasGlobal = true
		}
		if s.Kind == ScopeObject && isConcreteInfraScopeName(s.Name) {
			hasConcreteInfraScope = true
		}
	}
	if hasConcreteInfraScope && !hasGlobal {
		return true
	}
	for _, txt := range e.PayloadTexts() {
		if strings.TrimSpace(txt) == "" {
			continue
		}
		mask := opsPrefilter.scan(txt)
		if (mask&opsBitCommand != 0 && opsRunbookCommandRe.MatchString(txt)) ||
			(mask&opsBitInfra != 0 && opsRunbookInfraRe.MatchString(txt)) ||
			(mask&opsBitZH != 0 && opsRunbookZHRe.MatchString(txt)) ||
			opsterms.Match(txt) {
			return true
		}
	}
	// Lift blanket Tools ban ONLY for explicitly global or cross-project rules with zero concrete infra bindings;
	// unclassified Tools entries default safely to env_procedure/ops_runbook.
	if e.Facet == Tools {
		crossProject := e.Leverage != nil && (e.Leverage.Reach == ReachCrossProject || e.Leverage.Reach == ReachEveryTurn)
		return !(hasGlobal || crossProject)
	}
	return false
}

// Tombstone keeps what the user deleted so the same content is not made again.
type Tombstone struct {
	Facet Facet  `json:"facet"`
	Key   string `json:"key"` // norm.Q of the text (and person, for ⑤′)
	Text  string `json:"text"`
	At    string `json:"at"`
}

// Event kinds of the event log: replaying the log over an empty state gives the same entries (P3's acceptance).
const (
	EvObserve = "observe" // a new action entry from a unit (Entry is the whole entry, JSON in Data)
	EvFile    = "file"    // an action filed under a class (Other)
	EvCounter = "counter" // an action went against a class (Other)
	EvCreate  = "create"  // a class or abstract entry made (Data)
	EvMerge   = "merge"   // Entry merged into Other
	EvStatus  = "status"  // From → To
	EvUser    = "user"    // edit, pin, unpin, delete, restore, verdict (Detail says which; Data the payload)
	EvExport  = "export"  // went into an exit (Detail: the exit)
	EvInvalid = "invalid" // ValidTo set by newer contrary evidence (Other: the newer entry)
)

// Event is one change to an entry.
// V == 0 (or < 2) denotes legacy v1 events carrying base64-encoded JSON in Data.
// V == 2 denotes v2 events carrying minimal raw UTF-8 JSON delta/payload in Patch (Data is never written in v2).
type Event struct {
	V      int             `json:"v,omitempty"`
	At     string          `json:"at"`
	Run    string          `json:"run,omitempty"`
	Kind   string          `json:"kind"`
	Entry  string          `json:"entry"`
	Other  string          `json:"other,omitempty"`
	From   string          `json:"from,omitempty"`
	To     string          `json:"to,omitempty"`
	Detail string          `json:"detail,omitempty"`
	Patch  json.RawMessage `json:"patch,omitempty"`
	Data   []byte          `json:"data,omitempty"`
}

// TypeDef is one type in a facet's open type table (5.2, 5.4).
type TypeDef struct {
	Name    string `json:"name"`
	Origin  string `json:"origin"` // seed (the first-run starter pack), model (seen ≥2 times), user
	Seen    int    `json:"seen"`
	Renamed string `json:"renamed,omitempty"` // the user renamed or merged it into this one
}
