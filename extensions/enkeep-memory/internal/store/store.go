// Package store is the curator's own state, all of it in its data directory: the ledger of what was processed,
// the curated items, the graph, the memory, the proposals, the log of every write to the knowledge base, and spending.
//
// It is one JSON document written atomically (temp file, fsync, rename) after every step, plus write-ahead records
// for in-flight proposal writes and one file per raw model answer under raw/. At the scale the curator works at (tens of thousands of items a year) that is a few
// megabytes; nothing in it is needed by anyone but the curator, and uninstalling removes it.
package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
)

// Evidence anchors a claim to one message line.
type Evidence struct {
	Chat    string `json:"chat"`
	Day     string `json:"day"`
	N       int    `json:"n"`
	Speaker string `json:"speaker,omitempty"`
	// Role is who the line is by (voice.Role*): user, assistant, agent_draft, bot or other. Only the user's and other
	// people's lines are kept as what something rests on; empty in state written before roles were recorded.
	Role  string `json:"role,omitempty"`
	Quote string `json:"quote"`
}

// Classes of items: the three kinds the curator organizes.
const (
	Fact      = "fact"      // 事实: dated, checkable statements about the world
	Practice  = "practice"  // 操作方式: how things are done
	Knowledge = "knowledge" // 知识: things that stay true and explain something
)

// Item is one curated fact, practice or piece of knowledge.
type Item struct {
	ID         string     `json:"id"` // content address: sha1 of class, scope, normalized quotes and claim
	Class      string     `json:"class"`
	Claim      string     `json:"claim"`
	About      string     `json:"about,omitempty"` // node id in the graph, or the name as written
	Scope      string     `json:"scope,omitempty"`
	Why        string     `json:"why,omitempty"`    // the owner's reason, when they gave one
	Kind       string     `json:"kind,omitempty"`   // facts: decision | commitment | status | evaluation | dependency
	Impact     string     `json:"impact,omitempty"` // facts: what the assistant does differently for knowing it
	When       string     `json:"when,omitempty"`
	Evidence   []Evidence `json:"evidence"`
	Confidence string     `json:"confidence"`
	Flags      []string   `json:"flags,omitempty"`
	// Status: facts candidate → active → stale | superseded; practices observed → recurring → established →
	// dormant; knowledge candidate → active → superseded; any → rejected (checks or the user), merged (into another).
	Status      string   `json:"status"`
	MergedInto  string   `json:"merged_into,omitempty"`
	DuplicateOf string   `json:"duplicate_of,omitempty"`
	FirstSeen   string   `json:"first_seen"`
	LastSeen    string   `json:"last_seen"`
	Days        []string `json:"days"`
	Weeks       []string `json:"weeks"`
	Sources     int      `json:"sources"` // independent sources: distinct chats, one quote in several chats counting once
	Pinned      bool     `json:"pinned,omitempty"`
	Verdict     string   `json:"verdict,omitempty"` // spot check: right | wrong
	Prompt      string   `json:"prompt"`
	Ruleset     string   `json:"ruleset"`
	Updated     string   `json:"updated"`
}

// Judgement is one situation and the owner's choice in it (daily/7), resting only on the owner's own lines.
type Judgement struct {
	ID         string     `json:"id"` // content address: sha1 of chat, day, the choice and the quotes
	Claim      string     `json:"claim"`
	Trigger    string     `json:"trigger"`
	Choice     string     `json:"choice"`
	Rejected   string     `json:"rejected,omitempty"`
	Why        string     `json:"why,omitempty"`
	Dimension  string     `json:"dimension"`
	Inferred   bool       `json:"inferred,omitempty"`
	Evidence   []Evidence `json:"evidence"`
	Confidence string     `json:"confidence"`
	Flags      []string   `json:"flags,omitempty"`
	Chat       string     `json:"chat"`
	Day        string     `json:"day"`
	Pattern    string     `json:"pattern,omitempty"` // the pattern the weekly synthesis filed it under
	Counter    string     `json:"counter,omitempty"` // the pattern it goes against: the owner chose the opposite
	Filed      string     `json:"filed,omitempty"`   // "none": looked at, no pattern to name
	Prompt     string     `json:"prompt"`
	Ruleset    string     `json:"ruleset"`
}

// Pattern is a named way the owner works, built from judgements. Status: seed (a starting name, no evidence here
// yet) → candidate → habitual (enough independent occurrences) → dormant.
type Pattern struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Dimension  string   `json:"dimension"`
	Definition string   `json:"definition"`
	Trigger    string   `json:"trigger,omitempty"`
	Choice     string   `json:"choice,omitempty"`
	NotWhen    string   `json:"not_when,omitempty"` // a kind of situation where the owner chose differently
	Members    []string `json:"members,omitempty"`  // judgement ids
	Days       []string `json:"days,omitempty"`
	Weeks      []string `json:"weeks,omitempty"`
	Chats      []string `json:"chats,omitempty"`
	Count      int      `json:"count"` // independent occurrences: distinct (chat, day) among the members
	Status     string   `json:"status"`
	Seed       bool     `json:"seed,omitempty"`
	Trait      string   `json:"trait,omitempty"`
	Counters   []string `json:"counters,omitempty"` // judgement ids that went against it
	// Inherited is how often an earlier profile saw it (seeds only), with its words in Prior: a pattern the earlier
	// profile found habitual (11 times or more) starts as a habit, and the judgements filed under it add to that.
	Inherited int        `json:"inherited,omitempty"`
	Prior     []Evidence `json:"prior,omitempty"`
	Pinned    bool       `json:"pinned,omitempty"`  // the user pinned it: it stays whatever the evidence does
	Deleted   bool       `json:"deleted,omitempty"` // the user deleted it: it is not made again
	FirstSeen string     `json:"first_seen,omitempty"`
	LastSeen  string     `json:"last_seen,omitempty"`
}

// Trait is an underlying trait several patterns share. Status: seed → candidate → stable, or shifting when the owner
// has lately chosen against it.
type Trait struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Definition string   `json:"definition"`
	Predicts   string   `json:"predicts,omitempty"`
	Applies    string   `json:"applies,omitempty"`     // the kind of situation it holds in
	NotApplies string   `json:"not_applies,omitempty"` // a kind of situation it does not
	Patterns   []string `json:"patterns,omitempty"`
	Inherited  bool     `json:"inherited,omitempty"` // a seed trait the earlier profile had validated: stable from the start
	Open       []string `json:"open,omitempty"`      // what the evidence leaves unsettled
	Pinned     bool     `json:"pinned,omitempty"`    // the user pinned it
	Deleted    bool     `json:"deleted,omitempty"`   // the user deleted it: it is not made again
	Status     string   `json:"status"`
	Seed       bool     `json:"seed,omitempty"`
	FirstSeen  string   `json:"first_seen,omitempty"`
	LastSeen   string   `json:"last_seen,omitempty"`
}

// Rule is one instruction the owner gave the AI they work with. Status: candidate (said once, not as a standing
// rule) → active (said to hold from now on, or said on two days) → dormant (not seen for a quarter).
type Rule struct {
	ID        string     `json:"id"`
	Text      string     `json:"text"`
	Scope     string     `json:"scope"`
	Hard      bool       `json:"hard,omitempty"`
	Durable   bool       `json:"durable,omitempty"`
	Why       string     `json:"why,omitempty"`
	Evidence  []Evidence `json:"evidence"`
	Days      []string   `json:"days"`
	Count     int        `json:"count"` // days it was said on
	Status    string     `json:"status"`
	Pinned    bool       `json:"pinned,omitempty"`  // the user pinned it: always in force, never dormant
	Edited    bool       `json:"edited,omitempty"`  // the user wrote the text: no later reading replaces it
	Deleted   bool       `json:"deleted,omitempty"` // the user deleted it: it is not made again
	FirstSeen string     `json:"first_seen"`
	LastSeen  string     `json:"last_seen"`
	Flags     []string   `json:"flags,omitempty"`
}

// Rejection is an answer item the checks threw away, kept with the reason so a rule change can be judged.
type Rejection struct {
	Key   string `json:"key"` // ledger key of the call
	Class string `json:"class"`
	Code  string `json:"code"`
	Claim string `json:"claim"`
	Day   string `json:"day"`
}

// Digest is the summary of one chat-day, every point with citations.
type Digest struct {
	Chat   string   `json:"chat"`
	Day    string   `json:"day"`
	Points []Point  `json:"points"`
	Items  []string `json:"items"`
	Key    string   `json:"key"`
}

// Point is a line of a digest.
type Point struct {
	Text     string     `json:"text"`
	Evidence []Evidence `json:"evidence"`
}

// Done is a ledger entry: one model call for one unit of work, keyed by content.
type Done struct {
	Key     string `json:"key"` // sha1(step, chat, day, window hash, prompt version)
	Step    string `json:"step"`
	Chat    string `json:"chat,omitempty"`
	Day     string `json:"day"`
	At      string `json:"at"`
	Raw     string `json:"raw"`             // file under raw/
	Shown   []int  `json:"shown,omitempty"` // the line numbers the model saw, for replaying the checks
	Passed  int    `json:"passed"`
	Flagged int    `json:"flagged"`
	Reject  int    `json:"rejected"`
	Prompt  string `json:"prompt"`
	Ruleset string `json:"ruleset"`
	// Part: "" for the unit's lines; "12-40" for a smaller batch of them, after the model declined the whole.
	Part string `json:"part,omitempty"`
	// Tier: the unit's tier when it was read (empty: tiers off), so a replay keeps to it.
	Tier string `json:"tier,omitempty"`
}

// TriageTag is the cached AI tag of a chat: reused while its signals do not change, for a week.
type TriageTag struct {
	Chat        string `json:"chat"`
	Fingerprint string `json:"fingerprint"`
	Admit       string `json:"admit"`
	Category    string `json:"category"`
	Relevance   int    `json:"relevance"`
	Reason      string `json:"reason"`
	At          string `json:"at"`
}

// Proposal is a change the curator wants to make, waiting for the user (or applied by itself, in which case
// it is listed as done without being asked: the "unacknowledged" list).
type Proposal struct {
	ID       string          `json:"id"`   // K-0001…
	Kind     string          `json:"kind"` // see curate.ProposalKinds
	Risk     string          `json:"risk"` // low | medium | high
	Title    string          `json:"title"`
	Detail   string          `json:"detail,omitempty"`
	Target   string          `json:"target,omitempty"` // "<kind>/<id>" in the knowledge base, or "graph/<node>"
	Change   json.RawMessage `json:"change"`           // the kb.update params, or a graph operation
	Items    []string        `json:"items,omitempty"`
	Evidence []Evidence      `json:"evidence,omitempty"`
	Key      string          `json:"key"` // content address: the same proposal is never made twice
	// Status: pending → accepted (applied) | rejected | expired | later (back to pending when shown again) |
	// auto (applied without asking) | blocked (needs a hub method that does not exist yet) | held (the user or
	// another extension holds a field it writes: kb.update said conflict) | undone
	Status   string `json:"status"`
	Verdict  string `json:"verdict,omitempty"` // shadow mode: right | wrong
	Created  string `json:"created"`
	Shown    string `json:"shown,omitempty"` // first shown: the expiry clock starts here, not at creation
	Decided  string `json:"decided,omitempty"`
	Acked    bool   `json:"acked,omitempty"`
	Shadow   bool   `json:"shadow,omitempty"`
	Needs    string `json:"needs,omitempty"` // the hub method it waits for (status blocked)
	ApplyLog string `json:"apply_log,omitempty"`

	// LastEvidenceAt includes newer citations received after deduplication.
	LastEvidenceAt string `json:"last_evidence_at,omitempty"`
}

// EvidenceDay returns the latest dated citation, independent of replay order.
func EvidenceDay(evidence []Evidence) string {
	var latest string
	for _, e := range evidence {
		if e.Day > latest {
			if _, err := time.Parse(time.DateOnly, e.Day); err == nil {
				latest = e.Day
			}
		}
	}
	return latest
}

// Applied is one write to the knowledge base, with what was there before.
type Applied struct {
	ID       string          `json:"id"` // A-0001…
	Proposal string          `json:"proposal"`
	Run      string          `json:"run"`
	At       string          `json:"at"`
	Kind     string          `json:"kind"`
	Entity   string          `json:"entity"`
	Before   json.RawMessage `json:"before"`         // the fields the write touched, as they were
	After    json.RawMessage `json:"after"`          // as the curator wrote them
	Update   json.RawMessage `json:"update"`         // the kb.update params sent
	Free     json.RawMessage `json:"free,omitempty"` // field → nobody held it before: undo unlocks it
	Undone   string          `json:"undone,omitempty"`
	StateSum string          `json:"state_sum"` // hash of the touched fields after the write, checked before undo
}

// ProposalWAL is the durable write-ahead record for one knowledge-base proposal. Before is captured before
// kb.update; NextApplied reserves the applied-log ID without advancing state.json until the write finishes.
// A record is removed only after state.json contains the completed Applied entry.
type ProposalWAL struct {
	Proposal      string    `json:"proposal"`
	ProposalState *Proposal `json:"proposal_state"` // present even if the weekly pass had not saved the proposal yet
	Status        string    `json:"status"`         // accepted | auto
	NextProp      int       `json:"next_proposal"`
	NextApplied   int       `json:"next_applied"`
	Applied       *Applied  `json:"applied"`
}

// RecordingKindStats breaks down recording funnel and verification gate metrics
// for one meta.kind bucket ("day", "meeting", or fallback "other").
type RecordingKindStats struct {
	Scanned      int            `json:"scanned,omitempty"`
	Admitted     int            `json:"admitted,omitempty"`
	Digested     int            `json:"digested,omitempty"`
	Passed       int            `json:"passed,omitempty"`
	Flagged      int            `json:"flagged,omitempty"`
	Rejected     int            `json:"rejected,omitempty"`
	RejectByCode map[string]int `json:"reject_by_code,omitempty"`
}

// CloneRecordingByKind deep-copies a per-kind recording stats map.
func CloneRecordingByKind(src map[string]*RecordingKindStats) map[string]*RecordingKindStats {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]*RecordingKindStats, len(src))
	for k, v := range src {
		if v == nil {
			continue
		}
		cp := *v
		cp.RejectByCode = maps.Clone(v.RejectByCode)
		out[k] = &cp
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Run is one daily or weekly run.
type Run struct {
	ID              string                         `json:"id"`
	Kind            string                         `json:"kind"` // daily | weekly | health
	Period          string                         `json:"period"`
	Started         string                         `json:"started"`
	Finished        string                         `json:"finished,omitempty"`
	DryRun          bool                           `json:"dry_run,omitempty"`
	Counts          map[string]int                 `json:"counts"`
	RecordingByKind map[string]*RecordingKindStats `json:"recording_by_kind,omitempty"`
	Tokens          int                            `json:"tokens"`
	Notes           []string                       `json:"notes,omitempty"`
	Refusals        []Refusal                      `json:"refusals,omitempty"` // batches the model declined, and what became of them
	Report          string                         `json:"report"`             // markdown
}

// Outcomes of a refused batch.
const (
	RefusalSplit   = "split"   // tried again as two smaller batches
	RefusalSkipped = "skipped" // too small to split (or split as far as it goes): its lines were not read
	RefusalWeekly  = "weekly"  // a triage call: the unit goes to the weekly pass only, as when the model is down
)

// RefusalCauseUnreadable marks a Refusal entry whose batch failed due to a truncated or unparseable reply
// (empty Cause means model refusal so existing refusal records serialize unchanged).
const RefusalCauseUnreadable = "unreadable"

// Refusal is one batch of lines the model declined to answer or answered unreadably.
type Refusal struct {
	Step    string `json:"step"` // triage | daily | memory | signals_correct
	Unit    string `json:"unit"` // "<kind>/<id>"
	Name    string `json:"name,omitempty"`
	Day     string `json:"day"`
	From    int    `json:"from"` // the first and last line number of the batch
	To      int    `json:"to"`
	Lines   int    `json:"lines"`
	Reason  string `json:"reason"` // as the hub said
	Outcome string `json:"outcome"`
	Cause   string `json:"cause,omitempty"` // "" / "refused" = model refusal; "unreadable" = truncated/unparseable reply
}

// IsUnreadable reports whether r records an unreadable/truncated reply rather than a model refusal.
func (r Refusal) IsUnreadable() bool {
	return r.Cause == RefusalCauseUnreadable
}

// SeedImport is one seed import that was written: when, from where, and what became of the items (counts only).
type SeedImport struct {
	At      string         `json:"at"`
	Source  string         `json:"source"`
	New     int            `json:"new"`
	Merged  int            `json:"merged"`
	Updated int            `json:"updated"`
	Same    int            `json:"same"`
	Skipped map[string]int `json:"skipped,omitempty"` // by reason: sensitive, secret, unconfirmed, empty, bad
}

// RerunBase is the usable entries when a batch of reruns was first queued.
type RerunBase struct {
	At     string   `json:"at"`
	Usable []string `json:"usable"`
}

// Usage is tokens by day and step. In includes cache reads and writes for backwards-compatible totals; the
// cache fields separate those portions for hit-rate observation.
type Usage struct {
	Day        string `json:"day"`
	Step       string `json:"step"`
	In         int    `json:"in"`
	Out        int    `json:"out"`
	Calls      int    `json:"calls"`
	CacheRead  int    `json:"cache_read,omitempty"`
	CacheWrite int    `json:"cache_write,omitempty"`
	// JournalSeq is the last record of the daily usage journal (curate/usage_journal.go) this row holds
	// (RecordJournaled); zero when it holds none.
	JournalSeq int64 `json:"journal_seq,omitempty"`
}

// State is everything.
type State struct {
	Version int `json:"version"`
	// MinReaderVersion is the minimum store reader version required to interpret this state.json
	// safely. Written by v0.8+ cold tiering (CurrentReaderVersion) and cleared on rehydrate;
	// readers whose CurrentReaderVersion < MinReaderVersion fail explicitly instead of silently degrading.
	MinReaderVersion int `json:"min_reader_version,omitempty"`
	// SourceClean is what the one-off clean of a state written before source roles did (Version 1 → 2).
	SourceClean *SourceClean          `json:"source_clean,omitempty"`
	Installed   string                `json:"installed"`
	Done        map[string]*Done      `json:"done,omitempty"`
	Items       map[string]*Item      `json:"items,omitempty"`
	Rejections  []Rejection           `json:"rejections"`
	Digests     map[string]*Digest    `json:"digests"` // "<chat>@<day>", "<chat>@<day>#<part>" for a batch of it
	Triage      map[string]*TriageTag `json:"triage"`
	Proposals   []*Proposal           `json:"proposals"`
	Applied     []*Applied            `json:"applied"`
	Runs        []*Run                `json:"runs"`
	Usage       []*Usage              `json:"usage"`
	Graph       *Graph                `json:"graph"`
	Funnel      map[string]Funnel     `json:"funnel"`               // day → triage funnel
	Samples     map[string][]string   `json:"samples"`              // ISO week → items picked for the spot check
	Judgements  map[string]*Judgement `json:"judgements,omitempty"` // how the owner decides: the day's judgements (daily/7)
	Rules       map[string]*Rule      `json:"rules,omitempty"`      // what the owner asks of the AI (daily/7)
	Patterns    map[string]*Pattern   `json:"patterns,omitempty"`   // named from the judgements by the weekly synthesis
	Traits      map[string]*Trait     `json:"traits,omitempty"`     // the underlying traits the patterns share
	SeedsHash   string                `json:"seeds_hash,omitempty"` // the seed file last read
	NextPattern int                   `json:"next_pattern,omitempty"`
	NextTrait   int                   `json:"next_trait,omitempty"`
	// LegacyMemory is the memory layer of a state written before v4, kept as it was (the layer is gone): the one-off
	// clean reads it, curate.Migrate moves its entries into Entries, forgetting a source scrubs it.
	LegacyMemory json.RawMessage `json:"memory,omitempty"`
	NextProp     int             `json:"next_proposal"`
	NextApplied  int             `json:"next_applied"`
	Reruns       []string        `json:"reruns,omitempty"` // "<day>@<daily prompt>": days a daily run finished with that prompt (rerun_range)
	// RerunQueue: days the assistant or an Agent asked to digest again with the current daily prompt (the
	// enkeep_rerun tool), besides rerun_range; each runs once per prompt, as rerun_range's days do.
	RerunQueue []string `json:"rerun_queue,omitempty"`
	// ForceReruns: days enkeep_rerun queued with force (0.2.0-beta.33): read again although they already carry the
	// current prompt's marker (a unit lost to a model error, say). A day leaves the list once its daily run completes.
	ForceReruns []string `json:"force_reruns,omitempty"`
	// RerunBase is what the reruns' gain is counted from (0.2.0-beta.38, enkeep_rerun_status): the entries usable in
	// the exits when the queue last went from empty to not empty.
	RerunBase *RerunBase `json:"rerun_base,omitempty"`
	// SeedImports are the seed imports written (enkeep_seed_import with apply, 0.2.0-beta.38), oldest first.
	SeedImports []SeedImport        `json:"seed_imports,omitempty"`
	Admitted    map[string][]string `json:"admitted,omitempty"` // day → units a daily run (not dry) admitted: what coverage may expect a digest for
	// SeenSessions: the agent sessions (S3) a completed pass found in the hub's list, by "<machine>/<session>"
	// (0.2.0-beta.34). A runtime lists only its recent sessions, so a rerun or replay of an older day would not find
	// them there; the hub still forwards a session's items to its runtime, so a day up to the session's Last is read
	// from these as well. Any runtime's sessions, not one's in particular.
	SeenSessions map[string]*SeenSession `json:"seen_sessions,omitempty"`
	// FastSeen: the correction fast path's place in today's assistant conversations (0.2.0-beta.52), by
	// "<unit ref>@<day>": the last line it looked at. Older days are dropped; the daily pass reads every day whole.
	FastSeen map[string]int `json:"fast_seen,omitempty"`
	// FastCueTelemetry tracks per-day fast_cue_hits -> obs_kept counts for the 7-day rolling precision gate.
	FastCueTelemetry map[string]*FastCueDayStats `json:"fast_cue_telemetry,omitempty"`
	// AppliedLiveDelta records event_ids already drained from live-delta.jsonl into primary state for crash-replay idempotency.
	AppliedLiveDelta map[string]string `json:"applied_live_delta,omitempty"`
	// SessionHistory: the days whose agent sessions the hub's session history (nwverse/persona#11529) could not
	// list in full, by day, as the day's last completed pass found it: an older hub without history, or a machine or
	// source that did not answer or vouch for the whole window. A day listed in full has no entry.
	SessionHistory map[string]*HistoryRead `json:"session_history,omitempty"`
	// Recall is where 0.2.0-beta.37 kept enkeep_recall's counts. Since beta.38 they are in recall.json beside the
	// state (RecallLog), so that a call does not wait for a run's lock; OpenRecall moves these there once.
	Recall map[string]*RecallDay `json:"recall,omitempty"`

	// v4: every facet's entries in one structure (internal/entry), and what feeds and uses them. The event log is
	// not here: it is append-only in events.jsonl (AppendEvents).
	Entries       map[string]*entry.Entry         `json:"entries,omitempty"`
	Tombstones    []entry.Tombstone               `json:"tombstones,omitempty"`
	WrongLineages []entry.LineageTombstone        `json:"wrong_lineages,omitempty"`
	Types         map[entry.Facet][]entry.TypeDef `json:"types,omitempty"`
	// RulesMerged names the set of rules the rule merge last looked at (curate/rules_merge.go, 0.2.6).
	RulesMerged   string                         `json:"rules_merged,omitempty"`
	Contacts      map[string]*entry.Contact      `json:"contacts,omitempty"` // by "person:<id>"
	PersonMerges  []entry.PersonMerge            `json:"person_merges,omitempty"`
	Rhythm        map[string]*people.Rhythm      `json:"rhythm,omitempty"` // by "person:<id>": direct-chat rhythm (P9)
	Corrections   []entry.Correction             `json:"corrections,omitempty"`
	Digs          []entry.Dig                    `json:"digs,omitempty"`
	Sources       map[string]*entry.SourceStatus `json:"sources,omitempty"` // by source code + "/" + name
	SpeakerChecks []entry.SpeakerCheck           `json:"speaker_checks,omitempty"`
	Switches      map[string]entry.SwitchSetting `json:"switches,omitempty"`
	Onboarding    *entry.Onboarding              `json:"onboarding,omitempty"`
	Exits         *entry.Exits                   `json:"exits,omitempty"`
	Readings      []entry.Reading                `json:"readings,omitempty"`
	ActiveDays    []string                       `json:"active_days,omitempty"` // sorted days with any source data
	Cursors       map[string]string              `json:"cursors,omitempty"`     // per source: where incremental reading resumes
	// DirtyRecordings records recording IDs flagged by kb.changed (recording ID -> changed timestamp/reason)
	// so Daily passes re-read overwritten minutes or recaps even after process restarts (v0.5).
	DirtyRecordings map[string]string `json:"dirty_recordings,omitempty"`
	// MergeGroupSigs caches per-(facet,group) deterministic content signatures for weekly mergeClasses
	// so unchanged groups skip redundant model calls (v0.5.2).
	MergeGroupSigs map[string]string `json:"merge_group_sigs,omitempty"`
	Backfill       *Backfill         `json:"backfill,omitempty"`
	// ModelPause: the model could not be called for a day's pass; the day is kept to run again and passes wait
	// until NextTry. Cleared by the next pass that reaches the model.
	ModelPause *ModelPause `json:"model_pause,omitempty"`
	// ClaimsReread records (unit, day) tokens whose per-group claims were already forgotten during an
	// in-progress authoritative re-read round (round key -> sorted "<unit>@<day>" tokens). Cleared when
	// the round finishes so quiescent state.json omits it.
	ClaimsReread map[string][]string `json:"claims_reread,omitempty"`
	// ClaimsRereadBackups temporarily retains pre-forget (unit, day) claim slices for entries touched
	// while a unit's parts are still in flight (round key -> "<unit>@<day>" -> entryID -> *entry.Claims)
	// so a partial model refusal (including after checkpoint resume) can merge back the pre-round groups
	// without net loss. Cleared as soon as the unit finishes without refusal or when the round finishes.
	ClaimsRereadBackups map[string]map[string]map[string]*entry.Claims `json:"claims_reread_backups,omitempty"`
	// ForgetEpoch is a monotonic counter incremented on source-forget and authoritative re-read passes;
	// ForgottenSources (source prefix -> epoch) and AuthoritativeReadEpochs ("<unit>@<day>" -> epoch)
	// block stale LiveDelta events snapshotted before those passes. Both maps are cleared once their
	// epoch is published, live-delta has no pending events, and no fast-path pass is in flight, while
	// ForgetEpoch stays monotonic.
	ForgetEpoch             uint64            `json:"forget_epoch,omitempty"`
	ForgottenSources        map[string]uint64 `json:"forgotten_sources,omitempty"`
	AuthoritativeReadEpochs map[string]uint64 `json:"authoritative_read_epochs,omitempty"`
	// Independent migration/cache version (never bump State.Version):
	// ProvenanceCacheVersion tracks one-shot recomputation of
	// Entry.ObservedUserWeeks, Entry.ObservedSceneTypes, and MemberSummary.
	ProvenanceCacheVersion int `json:"provenance_cache_version,omitempty"`
	DomainRelabelVersion   int `json:"domain_relabel_version,omitempty"`

	// quotes resolves externalized entry.Evidence.QuoteRef on demand from quotes-v3.jsonl (never serialized).
	quotes *QuoteSidecar
	// coldTpl is the cold tier's share of the template-line count (TemplateQuotes); coldPageable the number of cold
	// entries memory.entries would have listed; coldStore is the committed cold tier for on-demand reads (never serialized).
	coldTpl      map[string][]string
	coldPageable int
	coldStore    ColdStore

	// ColdLookupHook and ColdScanHook are optional read-side observers used by
	// tests to count on-demand cold lookups and full cold-segment stream scans.
	// They are never serialized and never affect returned entries.
	ColdLookupHook func(id string) `json:"-"`
	ColdScanHook   func()          `json:"-"`
	// ColdStreamHook is called once when a full sequential cold-entries stream starts. It lets tests and
	// diagnostics distinguish repeated corpus scans from indexed point lookups; it is never serialized.
	ColdStreamHook func() `json:"-"`

	// readOnlyProjection is set on immutable CoW snapshots returned by Store.ReadProjection.
	readOnlyProjection bool
	// fastSeenSaveSeq records Store.saveSeq when this snapshot was taken, so FastSeenSnapshot can tell
	// whether a synced downward FastSeen reset is already reflected in this snapshot.
	fastSeenSaveSeq uint64
	// proposalsSlimmed is set on serving projections where proposals were cleared
	// or stripped to lightweight display summaries without Change/Detail/Evidence/ApplyLog.
	proposalsSlimmed bool
	// typeRenames lazily caches per-facet TypeDef rename maps on this State
	// instance (pointer keeps State value-copyable; GC'd with State).
	typeRenames *typeRenameCache

	// Split layout (state_split.go, never serialized): splitMark is the split_core mark a split state.json was
	// decoded with (cleared once its sidecars are loaded); evSidecar is the evidence sidecar the entries' complete
	// evidence comes from; evLazy tracks externalized entries left on disk (count + ClaimsSeenDigest) so
	// State.EntryEvidence reads them on demand and ClaimsReadable validates without disk I/O.
	splitMark  *splitCoreMark
	evSidecar  *evidenceSidecar
	evLazy     map[string]lazyEvidenceMeta
	hotSidecar *hotEntriesSidecar
	msSidecar  *memberSummarySidecar
	msLazy     map[string]msLazyMeta
	coldLazy   map[string]coldLazyMeta
	transient  *serveTransientCache
	// readCache is the shared byte-bounded read-through cache for sidecar
	// values. All snapshots derived from one open store share the pointer so
	// the 12 MiB budget counts once per store, not once per projection.
	readCache          *serveReadCache
	graphHot           *GraphHotIndex
	latestFunnelDay    string
	latestFunnelToks   map[string]int
	latestFunnelWarmed bool
	quoteHints         map[string]entry.SessionQuoteHint
	quoteHintsWarmed   bool
	s3ReadIssues       []S3SessionReadIssue
	privacyIdx         *PrivacyIndex
}

func (s *State) PrivacyIndex() *PrivacyIndex {
	if s != nil {
		return s.privacyIdx
	}
	return nil
}
func (s *State) PrivacyLookup() entry.PrivacyLookup {
	if s != nil && !s.privacyIdx.Empty() {
		return s.privacyIdx.Lookup
	}
	return nil
}

// IsProjection reports whether s is an immutable CoW snapshot returned by Store.ReadProjection.
func (s *State) IsProjection() bool {
	return s != nil && s.readOnlyProjection
}

// FastSeenSaveSeq reports Store.saveSeq at the time this snapshot was taken (0 for untracked states).
func (s *State) FastSeenSaveSeq() uint64 {
	if s == nil {
		return 0
	}
	return s.fastSeenSaveSeq
}

// ProposalsSlimmed reports whether s is a serving projection whose Proposals
// were cleared or reduced to lightweight display summaries without full payloads.
func (s *State) ProposalsSlimmed() bool {
	return s != nil && s.proposalsSlimmed
}

// AttachQuoteSidecar attaches a read-only QuoteSidecar at path to s (used by offline loaders so QuoteOf resolves
// externalized quotes identically to online Store.Open without modifying files on disk).
func (s *State) AttachQuoteSidecar(path string) {
	if s == nil || path == "" {
		return
	}
	s.quotes = NewQuoteSidecar(path)
	if s.readCache != nil {
		s.quotes.attachReadCache(s.readCache)
	}
}

// ShareQuoteSidecar shares src's attached QuoteSidecar with s (used by time-sliced state projections so QuoteOf
// stays 1:1 isomorphic to the live serve state).
func (s *State) ShareQuoteSidecar(src *State) {
	if s == nil || src == nil {
		return
	}
	s.quotes = src.quotes
}

// IsQuoteRedacted reports whether quote reference ref is suppressed by a redaction tombstone.
func (s *State) IsQuoteRedacted(ref string) bool {
	if s == nil || s.quotes == nil || ref == "" {
		return false
	}
	return s.quotes.IsRedacted(ref)
}

// QuoteOf transparently returns ev.Quote when inline, or loads it on demand from quotes-v3.jsonl via ev.QuoteRef.
// Always returns "" when no quote exists, when no sidecar is attached, or when the quote is suppressed by a
// redaction tombstone (quote-redactions.jsonl); safe for concurrent readers on published snapshots.
func (s *State) QuoteOf(ev entry.Evidence) string {
	if ev.Quote != "" {
		if s != nil && s.quotes != nil && s.quotes.IsRedacted(entry.QuoteRefFor(ev.Quote)) {
			return ""
		}
		return ev.Quote
	}
	if ev.QuoteRef == "" || s == nil || s.quotes == nil {
		return ""
	}
	if s.quotes.IsRedacted(ev.QuoteRef) {
		return ""
	}
	q, ok, err := s.quotes.Lookup(ev.QuoteRef)
	if err != nil || !ok {
		return ""
	}
	return q
}

// ModelPause is why and since when the passes wait for the model, and when they try again.
type ModelPause struct {
	Since   string `json:"since"`    // RFC 3339 of the first failure in a row
	Reason  string `json:"reason"`   // the hub's message
	Day     string `json:"day"`      // the day whose pass could not run
	Fails   int    `json:"fails"`    // passes in a row that found the model unavailable
	NextTry string `json:"next_try"` // RFC 3339: no pass needing the model starts before it
	// What was away: "" the model, "assistant" the assistant's computer (its conversations could not be read),
	// "held" the hub held the model's connection (model_paused: busy or quota; not a failure).
	What string `json:"what,omitempty"`
}

// SeenSession is what a pass knew of an agent session when the hub listed it: enough to name it and read its days
// again once the list no longer has it, plus v0.5 session classification and read diagnostics.
type SeenSession struct {
	Title     string    `json:"title,omitempty"`
	Agent     string    `json:"agent,omitempty"`
	Project   string    `json:"project,omitempty"`
	Started   time.Time `json:"started,omitempty"`
	Updated   time.Time `json:"updated"`
	Ended     string    `json:"ended,omitempty"`
	ByPersona bool      `json:"by_persona,omitempty"`
	// Last is the last local day the session was known to be active (its Updated's day when listed): a day after
	// it has nothing of the session to read, unless the list has it again.
	Last string `json:"last"`
	// First is the local day of the session's first item, when a pass read it from the start: a day before it has
	// nothing of the session to read.
	First string `json:"first,omitempty"`
	// v0.5 S3 diagnostics and generic session classification (all optional for 0.4.3 JSON compatibility).
	SessionClass entry.SessionClass `json:"session_class,omitempty"`
	ReadErr      string             `json:"read_err,omitempty"`
	ReadErrAt    string             `json:"read_err_at,omitempty"`
	ItemsRead    int                `json:"items_read,omitempty"`
	Truncated    bool               `json:"truncated,omitempty"`
	EmptyReason  string             `json:"empty_reason,omitempty"`
	// Session provenance metadata (all optional/omitempty for backward JSON compatibility).
	Cwd                string `json:"cwd,omitempty"`
	FirstMsgOrigin     string `json:"first_msg_origin,omitempty"`     // "user" | "notice" | ""
	FirstMsgRelay      string `json:"first_msg_relay,omitempty"`      // "persona_strong" | "persona_weak" | ""
	SessionClassReason string `json:"session_class_reason,omitempty"` // sticky_by / classification reason code
}

// HasReadIssue reports whether this session recorded a read error, page truncation, or an empty-content read
// without any dated items (observability metadata).
func (s *SeenSession) HasReadIssue() bool {
	if s == nil {
		return false
	}
	return s.ReadErr != "" || s.Truncated || (s.First == "" && s.EmptyReason != "")
}

// HistoryRead is how a day's pass could list the day's agent sessions from the hub's session history.
type HistoryRead struct {
	At      string `json:"at"`      // RFC 3339 of the pass
	Offered bool   `json:"offered"` // false: the hub has no session history; the live list only was read
	Why     string `json:"why,omitempty"`
	// Gaps: the sources that did not list the window in full (machine, source, runtime, reason); their sessions are
	// read as far as the live list and the sessions seen before have them.
	Gaps []HistoryGap `json:"gaps,omitempty"`
}

// HistoryGap is a source of the hub's session history that did not list a window in full.
type HistoryGap struct {
	Machine string `json:"machine,omitempty"`
	Source  string `json:"source,omitempty"`
	Runtime string `json:"runtime,omitempty"`
	Honored bool   `json:"honored"`
	Reason  string `json:"reason,omitempty"`
}

// Backfill is the first-run replay of the user's history (4.1): the same daily and weekly passes over past days,
// oldest first, before anything is written to the assistant.
type Backfill struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Next     string `json:"next"` // the next day to run; "" when done
	Started  string `json:"started"`
	Finished string `json:"finished,omitempty"`
}

// Funnel is how a day's chats were sorted, for the report and the health page.
type Funnel struct {
	Chats          map[string]int `json:"chats"`  // decision → chat-days
	Tokens         map[string]int `json:"tokens"` // decision → estimated tokens
	Admitted       int            `json:"admitted"`
	Sources        map[string]int `json:"sources"`                   // source → chat-days seen, for the report
	RecordingKinds map[string]int `json:"recording_kinds,omitempty"` // recording meta.kind bucket -> scanned count
	// With tiers: admitted units and their tokens by tier, and the units skipped as noise.
	Tiers      map[string]int `json:"tiers,omitempty"`
	TierTokens map[string]int `json:"tier_tokens,omitempty"`
}

// Store is the state in a directory.
var nextStoreInstanceSeq atomic.Uint64

type Store struct {
	Dir        string
	instanceID string
	mu         sync.Mutex
	S          *State
	Now        func() time.Time
	// NoEvents: a dry run's copy of the store; AppendEvents writes nothing.
	NoEvents bool

	// Copy-on-Write snapshot generation: entries and shared read-only domains with gen <= publishedGen are immutable once published.
	publishedGen        uint64
	graphGen            uint64
	contactsGen         uint64
	proposalsGen        uint64
	itemsGen            uint64
	claimsMarkerWritten bool

	// Event batching and rotation state (managed in events.go).
	evBatchDepth   int
	evBatchWritten int
	evBatch        []entry.Event
	evRotateMax    int64

	// On-demand tiered Done index, v3 Items sidecar, and Quotes sidecar state (managed in tiering.go & sidecar_index.go).
	doneRefs int
	// doneMu is the leaf RWMutex for the Done subsystem (done_index.go): it guards the
	// derived offset index pointer/maps and the in-process overlay (S.Done) / doneDirty
	// maps used by the Done query and append helpers. Production callers also hold
	// Store.mu for the coarse State lock; the leaf lock keeps index queries safe under
	// concurrent readers and append flushes (exercised by the -race tests).
	doneMu       sync.RWMutex
	doneIdx      *doneOffsetIndex
	doneDirty    map[string]struct{}
	itemsRefs    int
	itemsIdxMu   sync.RWMutex
	itemsIdx     *fileOffsetIndex
	quoteSidecar *QuoteSidecar

	// Lock-free LiveDelta append log; guarded solely by liveDeltaMu for lazy init.
	liveDeltaMu sync.Mutex
	liveDelta   *LiveDeltaLog

	// Lightweight atomic fast-seen.json sidecar; guarded solely by its own leaf mutex.
	fastSeenInitMu sync.Mutex
	fastSeen       *fastSeenStore

	// Cold tier (coldtier.go, streaming_cold.go): the committed generation, whether it is loaded into S, the passes
	// holding it, the sidecar keep hook, the last re-tiering error and report, and dirty hot ids mutated while cold
	// stayed unloaded.
	cold                    *segColdStore
	coldLoaded              bool
	coldFlattened           bool
	coldRefs                int
	coldKeep                ColdKeepFunc
	coldErr                 error
	coldStart               bool
	coldSaving              bool
	coldDirty               map[string]bool
	skipColdClaimsReconcile bool
	lastRetier              *ColdRetierReport

	// ColdRetierHook runs inside retierLocked and retierStreamingLocked right before writing
	// cold segments so tests can observe or pause cold-tier re-tiering deterministically.
	// For tests only; callers must only set or clear this field when no commit or re-tier is in flight.
	ColdRetierHook func()
	// BeforeStateWriteHook, when set (tests only), runs inside saveStateFileLocked strictly after
	// items-v3.json has been atomically written (when active) and right before state.json is written/renamed.
	BeforeStateWriteHook func() error
	// BeforeDoneFlushHook, when set (tests only), runs inside saveStateFileLocked strictly after
	// state.json has been durably renamed and right before flushing done-index.jsonl.
	BeforeDoneFlushHook func() error
	retierCount         atomic.Int64
	hydrateAllCount     atomic.Int64
	stateSaveCount      atomic.Int64
	itemsSaveCount      atomic.Int64

	// Short-lock saves (state_save.go). Lock order: mu, then saveMu, then recMu or histStageMu (leaves). saveSeq
	// numbers save snapshots (under mu); saveMu serializes writing them and guards lastSavedSeq (the newest snapshot
	// on disk: an older one is dropped) and split (the split layout's sidecar writer; set under both mu and saveMu).
	openOpts                OpenOptions
	evLazyGen               uint64
	msLazyGen               uint64
	coldLazyGen             uint64
	pendingDehydrateEntries map[string]*entry.Entry
	// hydrateErr records a failed serve-mode entry hydration (guarded by mu); while non-nil,
	// prepareSaveLocked fails closed so slimmed in-memory entries cannot overwrite persisted
	// cold fields or emit false MemberSummary tombstones. Cleared by ReloadFromDiskLocked.
	hydrateErr error
	// BeforeManifestWriteHook and AfterManifestWriteHook (tests only) run right before and right
	// after split-manifest.json is written so tests can inject partial-save failures.
	BeforeManifestWriteHook func() error
	AfterManifestWriteHook  func() error
	ledgerMu                sync.Mutex
	ledgerSlots             map[LedgerDomain]*ledgerSlot
	ledgerDirtySeq          uint64
	saveMu                  sync.Mutex
	saveSeq                 uint64
	lastSavedSeq            uint64
	split                   *splitRuntime
	splitOn                 atomic.Bool
	// inFlightSaves and splitSwapping expose lock-free write-critical-section probes for
	// graceful extension drain status polling without ever acquiring mu or saveMu.
	// stateFileBytes caches the last observed on-disk byte size of state.json so
	// drain status probes perform zero disk syscalls.
	inFlightSaves  atomic.Int32
	splitSwapping  atomic.Bool
	stateFileBytes atomic.Int64
	// stagedKBCache is the daily pass's project-cache update, consumed once by the Stage 5 ledger write.
	// Guarded by saveMu, like split.
	stagedKBCache *KBProjectsCache
	// kbProjectsLoaded and kbProjects hold the last loaded or committed authoritative Exits.Projects list
	// (sealed immutable), guarded by saveMu so out-of-band cache updates can restore a missing ledger file
	// without taking mu or racing with State mutations.
	kbProjectsLoaded bool
	kbProjects       []entry.KBProject
	kbWrites         atomic.Int64
	// evidenceScrubSeq counts scrubs (forgotten sources, redacted secrets): the next split save compacts the evidence
	// sidecar so no superseded record keeps what was removed.
	evidenceScrubSeq atomic.Uint64
	// SaveWriteHook, when set (tests only), runs while a save snapshot is written: under saveMu, without mu for a
	// detached save.
	SaveWriteHook func()

	// Dirty recordings sidecar (ledger/dirty-recordings.json), guarded by recMu: recBase is the set of the newest
	// saved snapshot (recBaseSeq), recExtra the recordings kb.changed recorded while the store was busy, recMarkSeq
	// the per-ID monotonic sequence of each out-of-band or saved dirty mark, recClearedSeq the per-ID mark sequence
	// cleared in memory by ClearDirtyRecordingsLocked (evicted from recExtra on commit, discarded on AbortTxn),
	// recSHA the hash of the file's content, recSeq counts out-of-band MarkRecordingsDirtyDurable /
	// SaveDirtyRecordingsLocked updates, and recInUse whether the file is kept (once written, every save rewrites it).
	recMu         sync.Mutex
	recBase       map[string]string
	recExtra      map[string]string
	recMarkSeq    map[string]uint64
	recClearedSeq map[string]uint64
	recBaseSeq    uint64
	recSeq        uint64
	recSHA        string
	recInUse      bool

	// History staging log (history/staged-entries.jsonl), guarded by histStageMu.
	// histStageSize is the log's length, histStageBase the bytes earlier saves already dropped from its front.
	histStageMu   sync.Mutex
	histStageSize int64
	histStageBase int64

	// The daily pass's transaction (txn.go): txnActive fences the writes (also set while poisoned), txnPoisoned
	// says an abort left memory the disk does not hold, txnEvents stages events, txnItemsStaged says the Items were
	// released to the staged sidecar, txnDone keeps the Done records other holders released meanwhile.
	txnActive              atomic.Bool
	txnPoisoned            atomic.Bool
	txnFenced              atomic.Int64
	txnReloads             atomic.Int64
	lastReloadHist         int
	lastReloadSwappedSplit bool
	txnEvents              bool
	txnItemsStaged         atomic.Bool
	txnDone                []*Done
	coldPrivacyIdx         *ColdPrivacyIndex
	privacyExplicit        map[string]string
	// doneJournal notes the keys PutDone writes while doneJournalOn (guarded by doneMu).
	doneJournal   []string
	doneJournalOn bool
}

// RetierCount returns how many cold-tier re-tier passes have started on this Store.
func (s *Store) RetierCount() int64 {
	if s == nil {
		return 0
	}
	return s.retierCount.Load()
}

// HydrateAllCount returns how many times HydrateAllEntriesLocked has been called on this Store.
func (s *Store) HydrateAllCount() int64 {
	if s == nil {
		return 0
	}
	return s.hydrateAllCount.Load()
}

// StateSaveCount returns how many atomic state.json writes have succeeded on this Store.
func (s *Store) StateSaveCount() int64 {
	if s == nil {
		return 0
	}
	return s.stateSaveCount.Load()
}

// ItemsSaveCount returns how many atomic items-v3.json writes have succeeded on this Store.
func (s *Store) ItemsSaveCount() int64 {
	if s == nil {
		return 0
	}
	return s.itemsSaveCount.Load()
}

// LiveDelta returns the store's LiveDeltaLog, lazily initializing (and repairing any torn tail of)
// live-delta.jsonl on first use without requiring Store.Lock().
func (s *Store) LiveDelta() *LiveDeltaLog {
	if s == nil {
		return nil
	}
	s.liveDeltaMu.Lock()
	defer s.liveDeltaMu.Unlock()
	if s.liveDelta == nil {
		ld, _, err := OpenLiveDelta(s.Dir)
		if err != nil {
			// Fall back to an in-memory log if the directory is not writable so reads never panic.
			ld, _, _ = OpenLiveDelta("")
		}
		s.liveDelta = ld
	}
	return s.liveDelta
}

const stateStreamBufSize = 256 * 1024

// cleanupOrphanTemps removes leftover atomic temp files from interrupted runs.
func cleanupOrphanTemps(dir string) {
	dirs := []string{
		dir,
		filepath.Join(dir, "events-archive"),
		filepath.Join(dir, "archive"),
		filepath.Join(dir, "archive", "run-reports"),
		filepath.Join(dir, LedgerDirName),
		filepath.Join(dir, EvidenceDirName),
		filepath.Join(dir, EntriesDirName),
	}
	patterns := []string{".tmp-*", ".state-tmp-*", ".events-tmp-*", ".checkpoint-tmp-*", ".live-delta-tmp-*", ".fast-seen-tmp-*", "*.split-upgrade-pending"}
	for _, d := range dirs {
		for _, pat := range patterns {
			matches, err := filepath.Glob(filepath.Join(d, pat))
			if err != nil {
				continue
			}
			for _, m := range matches {
				if fi, err := os.Stat(m); err == nil && !fi.IsDir() {
					_ = os.Remove(m)
				}
			}
		}
	}
}

// OpenReadOnly loads the state in dir strictly read-only: it never creates
// directories, cleans temp files, deletes migration/stale files, truncates
// logs, or mutates disk in any way. Staged history entries are overlaid in
// memory (matching Open's logical state view) without truncating the stage file.
func OpenReadOnly(dir string) (*Store, error) {
	st := &Store{Dir: dir, Now: time.Now}
	if err := st.loadStateInternalLocked(true); err != nil {
		return nil, err
	}
	st.quoteSidecar = NewQuoteSidecar(st.quotesSidecarPath())
	st.S.quotes = st.quoteSidecar
	st.S.ensureReadCacheLocked()
	st.S.wireReadCacheToSidecars()
	if err := st.openColdTier(); err != nil {
		return nil, err
	}
	if st.cold == nil {
		st.coldLoaded = true
	}
	st.replayHistoryStageReadOnlyLocked()
	return st, nil
}

// Open loads (or starts) the state in dir using streaming JSON decoding and string interning.
func Open(dir string) (*Store, error) {
	return OpenWithOptions(dir, OpenOptions{})
}

// OpenWithOptions loads (or starts) the state in dir with optional lazy evidence and lazy ledger loading
// for split-layout directories.
func OpenWithOptions(dir string, opts OpenOptions) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(dir, "raw"), 0o700); err != nil {
		return nil, err
	}
	cleanupOrphanTemps(dir)
	st := &Store{
		Dir:             dir,
		instanceID:      fmt.Sprintf("%d-%d-%d", os.Getpid(), time.Now().UnixNano(), nextStoreInstanceSeq.Add(1)),
		Now:             time.Now,
		openOpts:        opts,
		privacyExplicit: maps.Clone(opts.PrivacyExplicit),
	}
	if err := st.loadStateLocked(); err != nil {
		return nil, err
	}
	st.quoteSidecar = NewQuoteSidecar(st.quotesSidecarPath())
	st.S.quotes = st.quoteSidecar
	st.S.ensureReadCacheLocked()
	st.S.wireReadCacheToSidecars()
	if ld, _, lerr := OpenLiveDelta(dir); lerr == nil {
		st.liveDelta = ld
	}
	_ = st.RecoverRotatingEvents()
	if err := st.openColdTier(); err != nil {
		return nil, err
	}
	if st.cold == nil {
		st.coldLoaded = true // nothing cold: every entry is in state.json
	}
	st.replayHistoryStageLocked()
	if err := st.refreshPrivacyIndexLocked(); err != nil {
		return nil, err
	}
	return st, nil
}

// loadStateLocked reads state.json (and the split layout's sidecars) into s.S: Open's reading of the state, shared
// with ReloadFromDiskLocked.
func (s *Store) loadStateLocked() error {
	return s.loadStateInternalLocked(false)
}

func (s *Store) loadStateInternalLocked(readOnly bool) error {
	dir := s.Dir
	prevGraphHot := (*GraphHotIndex)(nil)
	if s.S != nil {
		prevGraphHot = s.S.graphHot
	}
	f, err := os.Open(filepath.Join(dir, "state.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		s.S = &State{Version: Version}
		s.stateFileBytes.Store(0)
	case err != nil:
		return err
	default:
		if fi, serr := f.Stat(); serr == nil {
			s.stateFileBytes.Store(fi.Size())
		}
		s.S = &State{}
		br := bufio.NewReaderSize(f, stateStreamBufSize)
		decErr := decodeStateStream(br, s.S)
		closeErr := f.Close()
		if decErr != nil {
			return decErr
		}
		if closeErr != nil {
			return closeErr
		}
		if !readOnly {
			if err := recoverPrevSplitManifest(dir, s.S); err != nil {
				return err
			}
		}
		if err := checkStateReaderVersion(dir, s.S); err != nil {
			return err
		}
	}
	if !readOnly {
		// A migration that stopped before its swap leaves its pending core behind; state.json is still in charge.
		_ = os.Remove(filepath.Join(dir, splitPendingStateName))
		_ = os.Remove(filepath.Join(dir, splitPendingManifestName))
		_ = os.Remove(filepath.Join(dir, rehydratePendingStateName))
		_ = os.Remove(filepath.Join(dir, rehydratePendingManifestName))
	}
	if isSplitState(s.S) {
		rt, err := loadSplitIntoWith(dir, s.S, splitLoadOptions{
			lazyEvidence:      s.openOpts.LazyEvidence,
			lazyLedgers:       s.openOpts.LazyLedgers,
			lazyMemberSummary: s.openOpts.LazyMemberSummary,
			slimServeEntries:  s.openOpts.SlimServeEntries,
		})
		if err != nil {
			return err
		}
		s.split = rt
		if rt.man != nil && rt.man.Seq > s.saveSeq {
			s.saveSeq = rt.man.Seq
		}
		s.splitOn.Store(true)
		s.initLedgerSlotsLocked(rt, s.openOpts.LazyLedgers)
		if !readOnly {
			// A crash after state.json named a new sidecar generation and before the old one was deleted leaves the old
			// one behind (it may hold what a forget removed): delete it now.
			removeStaleEvidenceGens(dir, rt.ev.gen)
			if rt.hot != nil && rt.hot.gen > 0 {
				removeStaleEntriesGens(dir, hotEntriesFilePrefix, rt.hot.gen)
			}
			if rt.ms != nil && rt.ms.gen > 0 {
				removeStaleEntriesGens(dir, memberSummaryFilePrefix, rt.ms.gen)
			}
		}
	} else {
		s.split = nil
		s.splitOn.Store(false)
		s.initLedgerSlotsLocked(nil, false)
		if !readOnly {
			// An interrupted split migration leaves split-manifest.json beside a single-file state.json;
			// remove the uncommitted manifest so tools and the next migration see a clean single-file directory.
			_ = os.Remove(filepath.Join(dir, SplitManifestName))
		}
		if _, err := mergeDirtyRecordingsFile(dir, s.S); err != nil {
			return err
		}
	}
	if b, err := os.ReadFile(splitPath(dir, LedgerDirtyRecordingsFile)); err == nil {
		s.recSHA = splitSHA256Hex(b)
		s.recInUse = true
	}
	s.S.init(s.Now())
	if s.openOpts.LazyLedgers && s.split != nil {
		// Keep unloaded lazy domains truly nil/empty so serve mode holds no idle roots.
		for _, dom := range allLazyLedgerDomains {
			if !s.LedgerLoaded(dom) {
				clearLedgerDomainState(s.S, dom)
			}
		}
		// If any caller already holds an AcquireLedger lease across ReloadFromDiskLocked, reload those domains.
		for _, dom := range allLazyLedgerDomains {
			if s.LedgerRefs(dom) > 0 && !s.LedgerLoaded(dom) {
				if err := s.ensureLedgerLoadedLocked(dom); err != nil {
					return err
				}
			}
		}
	}
	s.S.graphHot = prevGraphHot
	if s.openOpts.LazyLedgers && s.split != nil {
		s.warmLazyHotSummariesLocked()
	}
	s.recBase = maps.Clone(s.S.DirtyRecordings)
	s.loadFastSeenOnOpen()
	s.S.InternStrings()
	if s.S != nil && s.S.Exits != nil {
		s.kbProjects = entry.SealKBProjects(s.S.Exits.Projects)
	} else {
		s.kbProjects = nil
	}
	s.kbProjectsLoaded = true
	return nil
}

func (s *State) init(now time.Time) {
	if s.Installed == "" {
		s.Installed = now.UTC().Format(time.RFC3339)
	}
	if s.Done == nil {
		s.Done = map[string]*Done{}
	}
	if s.Items == nil {
		s.Items = map[string]*Item{}
	}
	if s.Digests == nil {
		s.Digests = map[string]*Digest{}
	}
	if s.Triage == nil {
		s.Triage = map[string]*TriageTag{}
	}
	if s.Judgements == nil {
		s.Judgements = map[string]*Judgement{}
	}
	if s.Rules == nil {
		s.Rules = map[string]*Rule{}
	}
	if s.Patterns == nil {
		s.Patterns = map[string]*Pattern{}
	}
	if s.Traits == nil {
		s.Traits = map[string]*Trait{}
	}
	if s.Samples == nil {
		s.Samples = map[string][]string{}
	}
	if s.Admitted == nil {
		s.Admitted = map[string][]string{}
	}
	if s.Funnel == nil {
		s.Funnel = map[string]Funnel{}
	}
	if s.Graph == nil {
		s.Graph = &Graph{}
	}
	if s.Entries == nil {
		s.Entries = map[string]*entry.Entry{}
	}
	if s.Types == nil {
		s.Types = map[entry.Facet][]entry.TypeDef{}
	}
	if s.typeRenames == nil {
		s.typeRenames = newTypeRenameCache()
	}
	if s.Contacts == nil {
		s.Contacts = map[string]*entry.Contact{}
	}
	if s.Rhythm == nil {
		s.Rhythm = map[string]*people.Rhythm{}
	}
	if s.Sources == nil {
		s.Sources = map[string]*entry.SourceStatus{}
	}
	if s.Switches == nil {
		s.Switches = map[string]entry.SwitchSetting{}
	}
	if s.Cursors == nil {
		s.Cursors = map[string]string{}
	}
	if s.DirtyRecordings == nil {
		s.DirtyRecordings = map[string]string{}
	}
	if s.MergeGroupSigs == nil {
		s.MergeGroupSigs = map[string]string{}
	}
	if s.Exits == nil {
		s.Exits = &entry.Exits{}
	} else if len(s.Exits.Projects) > 0 && !s.readOnlyProjection {
		s.Exits.Projects = entry.SealKBProjects(s.Exits.Projects)
	}
	if s.transient == nil {
		s.transient = &serveTransientCache{}
	}
	if s.readCache == nil {
		s.readCache = newServeReadCache()
	}
	s.wireReadCacheToSidecars()
	if s.Exits.Files == nil {
		s.Exits.Files = map[string]*entry.ExitFile{}
	}
	s.Graph.init()
}

// Clone is a deep copy of the state, through the same JSON as state.json: what pages read while a run changes the
// state itself. Call it with the lock held.
func (s *State) Clone(now time.Time) (*State, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	out := &State{}
	if err := json.Unmarshal(b, out); err != nil {
		return nil, err
	}
	out.init(now)
	out.quotes = s.quotes
	out.coldTpl = s.coldTpl
	out.coldPageable = s.coldPageable
	out.coldStore = s.coldStore
	out.evSidecar = s.evSidecar
	if len(s.evLazy) > 0 {
		out.evLazy = make(map[string]lazyEvidenceMeta, len(s.evLazy))
		for id, meta := range s.evLazy {
			orig := s.Entries[id]
			if orig == nil || meta.ptr != orig {
				continue
			}
			if e := out.Entries[id]; e != nil && len(e.Evidence) < meta.count {
				meta.ptr = e
				out.evLazy[id] = meta
			}
		}
		if len(out.evLazy) == 0 {
			out.evLazy = nil
		}
	}
	out.hotSidecar = s.hotSidecar
	out.msSidecar = s.msSidecar
	if len(s.msLazy) > 0 {
		out.msLazy = make(map[string]msLazyMeta, len(s.msLazy))
		for id, meta := range s.msLazy {
			orig := s.Entries[id]
			if orig == nil || meta.ptr != orig {
				continue
			}
			if e := out.Entries[id]; e != nil && e.MemberSummary == nil {
				meta.ptr = e
				out.msLazy[id] = meta
			}
		}
		if len(out.msLazy) == 0 {
			out.msLazy = nil
		}
	}
	if len(s.coldLazy) > 0 {
		out.coldLazy = make(map[string]coldLazyMeta, len(s.coldLazy))
		for id, meta := range s.coldLazy {
			orig := s.Entries[id]
			if orig == nil || meta.ptr != orig {
				continue
			}
			if e := out.Entries[id]; e != nil {
				meta.ptr = e
				out.coldLazy[id] = meta
			}
		}
		if len(out.coldLazy) == 0 {
			out.coldLazy = nil
		}
	}
	out.transient = &serveTransientCache{}
	out.readCache = s.readCache
	out.graphHot = s.graphHot
	if s.Graph == nil && s.graphHot != nil {
		out.Graph = nil
	}
	out.latestFunnelDay = s.latestFunnelDay
	out.latestFunnelToks = maps.Clone(s.latestFunnelToks)
	out.latestFunnelWarmed = s.latestFunnelWarmed
	out.quoteHints = s.quoteHints
	out.quoteHintsWarmed = s.quoteHintsWarmed
	out.s3ReadIssues = s.s3ReadIssues
	return out, nil
}

// Lock and Unlock guard the state: the scheduler, the UI and event handlers share it.
func (s *Store) Lock()   { s.mu.Lock() }
func (s *Store) Unlock() { s.mu.Unlock() }

// Close releases any long-lived sidecar file handles held by the store (such as QuoteSidecar and entries/evidence sidecars).
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	var firstErr error
	s.saveMu.Lock()
	if s.split != nil {
		if s.split.ev != nil {
			_ = s.split.ev.Close()
		}
		if s.split.hot != nil {
			_ = s.split.hot.Close()
		}
		if s.split.ms != nil {
			_ = s.split.ms.Close()
		}
	}
	s.saveMu.Unlock()
	if s.quoteSidecar != nil {
		if err := s.quoteSidecar.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// TryLock takes the lock only if nobody holds it.
func (s *Store) TryLock() bool { return s.mu.TryLock() }

// LockWithin takes the lock if it frees within d (polling); false when a run still holds it. A tool the hub calls
// waits only seconds for an answer, while a daily pass holds the lock for its whole run.
func (s *Store) LockWithin(d time.Duration) bool {
	end := time.Now().Add(d)
	for {
		if s.mu.TryLock() {
			return true
		}
		if !time.Now().Before(end) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Save writes the state atomically using true field-by-field streaming JSON encoding (avoiding whole-state buffers).
// Call it with the lock held.
func (s *Store) Save() error {
	if s.fenced() {
		return nil
	}
	if s.Dir == "" {
		return s.refreshPrivacyIndexLocked()
	}
	if s.NeedsColdRetier() {
		// Re-tier at a coldRefs==0 commit boundary whenever:
		//  1) a write outside a pass faulted the cold tier into memory,
		//  2) restart opened a flattened state.json beside an existing cold/manifest.json, or
		//  3) an un-tiered hot pool crossed ColdTierMinEntries.
		retiered, err := s.RetierIfNeededLocked()
		if err != nil {
			return err
		}
		if retiered {
			return nil // re-tiered: the smaller state.json is saved
		}
	}
	return s.saveStateFileLocked()
}

// SaveHotStateOnly writes state.json through the same persistence path as Save() without ever
// triggering a cold-tier re-tier. If a cold tier exists and is currently loaded in memory
// (s.cold != nil && s.coldLoaded), s.S.Entries holds cold entries alongside hot ones, so
// SaveHotStateOnly refuses to write and returns (false, nil) to keep the hot/cold partition intact.
// Call with the store's lock held.
func (s *Store) SaveHotStateOnly() (bool, error) {
	if s == nil || s.S == nil {
		return false, nil
	}
	if s.cold != nil && s.coldLoaded {
		return false, nil
	}
	if s.Dir == "" {
		return true, s.refreshPrivacyIndexLocked()
	}
	if s.fenced() {
		return false, nil
	}
	if err := s.saveStateFileLocked(); err != nil {
		return false, err
	}
	return true, nil
}

// saveStateFileLocked persists state and sidecars in crash-recovery order:
//  1. FlushEvents (append-only events.jsonl)
//  2. externalizeInlineQuotesLocked (append-only quotes-v3.jsonl; must precede state.json QuoteRefs)
//  3. saveItemsSidecarIfLoaded (atomic items-v3.json when sidecar is active)
//  4. writeJSONAtomic(state.json) (atomic temp file, fsync, rename, SyncDir)
//  5. saveDoneIndexIfLoaded (append-only done-index.jsonl) — strictly last, only after state.json commits.
//
// Ordering guarantee and scope: inside Save(), done-index.jsonl is only appended after state.json
// commits on disk. Combined with daily Stage 2 calling DiscardDirtyDone() before releasing
// AcquireDone() on uncommitted exits, done-index.jsonl does not advance ahead of state.json along
// the daily curation path. (This is not yet a global store-wide invariant: other AcquireDone()
// holders still flush dirty Done overlay records on outermost release if they return before an
// outer Save().)
//
// If the process crashes before step 4 commits, uncommitted daily units stay absent from
// done-index.jsonl and are safely re-processed on restart (reusing stored raw/<key>.json answers
// for zero daily model calls; units whose prior rewrite call failed may retry one rewrite call).
// If the process crashes between step 4 and step 5, re-processing those daily units on restart is
// idempotent because items, entries, digests, ledger sightings, and per-key rejections deduplicate.
func (s *Store) saveStateFileLocked() error {
	if s.fenced() {
		return nil
	}
	s.inFlightSaves.Add(1)
	defer s.inFlightSaves.Add(-1)
	p, err := s.prepareSaveLocked(false)
	if err != nil {
		return err
	}
	s.saveMu.Lock()
	err = s.writeSnapshotSaveMuLocked(p)
	s.saveMu.Unlock()
	if err != nil {
		return err
	}
	return s.finishSaveLocked(p)
}

// InFlightSaves reports the number of active disk persistence critical sections in progress.
// Lock-free and safe to poll concurrently while mu or saveMu is held.
func (s *Store) InFlightSaves() int32 {
	if s == nil {
		return 0
	}
	return s.inFlightSaves.Load()
}

// SplitSwapping reports whether MigrateToSplit is inside its uninterruptible atomic swap section.
// Lock-free and safe to poll concurrently while mu or saveMu is held.
func (s *Store) SplitSwapping() bool {
	if s == nil {
		return false
	}
	return s.splitSwapping.Load()
}

// BeginInFlightSave increments the lock-free in-flight save counter and returns an idempotent
// release function so multi-step persistence paths (such as detached saves and history flushes)
// keep committing=true across lock handoffs with zero risk of counter leaks.
func (s *Store) BeginInFlightSave() func() {
	if s == nil {
		return func() {}
	}
	s.inFlightSaves.Add(1)
	return sync.OnceFunc(func() {
		s.inFlightSaves.Add(-1)
	})
}

// EditBackups applies edit to the raw JSON of every automatic state backup and atomically writes changed results.
// Call it with the lock held. A byte-identical result is not written, preserving the backup's bytes and mtime.
func (s *Store) EditBackups(edit func([]byte) ([]byte, error)) error {
	return s.EditBackupsIfContains(nil, edit)
}

// EditBackupsIfContains streams each automatic state backup checking for needle first; backups that do not contain
// needle are skipped in O(1) memory without reading them into RAM or rewriting their bytes/mtime.
// Call it with the lock held.
func (s *Store) EditBackupsIfContains(needle []byte, edit func([]byte) ([]byte, error)) error {
	if len(needle) == 0 {
		return s.EditBackupsIfContainsAny(nil, edit)
	}
	return s.EditBackupsIfContainsAny([][]byte{needle}, edit)
}

// EditBackupsIfContainsAny streams each automatic state backup checking whether any needle appears first; backups
// matching none of needles are skipped in O(1) memory without reading them into RAM or rewriting their bytes/mtime.
// Call it with the lock held.
func (s *Store) EditBackupsIfContainsAny(needles [][]byte, edit func([]byte) ([]byte, error)) error {
	if s.Dir == "" {
		return nil
	}
	paths, err := filepath.Glob(filepath.Join(s.Dir, "state.json.bak-*"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		if len(needles) > 0 {
			hit := false
			for _, needle := range needles {
				if len(needle) == 0 {
					hit = true
					break
				}
				ok, err := FileContainsBytes(path, needle)
				if err != nil {
					return fmt.Errorf("scan state backup %s: %w", filepath.Base(path), err)
				}
				if ok {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read state backup %s: %w", filepath.Base(path), err)
		}
		out, err := edit(raw)
		if err != nil {
			return fmt.Errorf("edit state backup %s: %w", filepath.Base(path), err)
		}
		if bytes.Equal(raw, out) {
			continue
		}
		if err := writeAtomic(path, out); err != nil {
			return fmt.Errorf("write state backup %s: %w", filepath.Base(path), err)
		}
	}
	return nil
}

// StateFileBytes returns the on-disk byte size of state.json without acquiring the store lock (0 if absent).
func (s *Store) StateFileBytes() int64 {
	if s == nil || s.Dir == "" {
		return 0
	}
	fi, err := os.Stat(filepath.Join(s.Dir, "state.json"))
	if err != nil {
		s.stateFileBytes.Store(0)
		return 0
	}
	sz := fi.Size()
	s.stateFileBytes.Store(sz)
	return sz
}

// CachedStateFileBytes returns the last observed byte size of state.json without acquiring
// any lock or performing disk syscalls (0 if absent/unknown). Updated on open, reload, save,
// split migration, and rehydrate.
func (s *Store) CachedStateFileBytes() int64 {
	if s == nil {
		return 0
	}
	return s.stateFileBytes.Load()
}

// WriteJSONAtomic streams v as JSON into a temporary file, flushes, fsyncs, and atomically renames over path.
func WriteJSONAtomic(path string, v any) error {
	return writeJSONAtomic(path, v)
}

func proposalWALPath(dir, id string) (string, error) {
	if id == "" || filepath.Base(id) != id {
		return "", errors.New("invalid proposal write-ahead record id")
	}
	return filepath.Join(dir, "proposal-wal", id+".json"), nil
}

// WriteProposalWAL durably records a proposal write before the knowledge base is changed. Call it with the lock held.
func (s *Store) WriteProposalWAL(w *ProposalWAL) error {
	if w == nil || w.Applied == nil || w.Proposal == "" || w.ProposalState == nil || w.Status == "" || w.NextProp < 1 || w.NextApplied < 1 {
		return errors.New("incomplete proposal write-ahead record")
	}
	path, err := proposalWALPath(s.Dir, w.Proposal)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(w)
	if err != nil {
		return err
	}
	return writeAtomic(path, b)
}

// ReadProposalWAL returns nil when the proposal has no incomplete write.
func (s *Store) ReadProposalWAL(id string) (*ProposalWAL, error) {
	path, err := proposalWALPath(s.Dir, id)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	w := &ProposalWAL{}
	if err := json.Unmarshal(raw, w); err != nil {
		return nil, err
	}
	if w.Proposal != id || w.ProposalState == nil || w.Applied == nil || w.NextProp < 1 || w.NextApplied < 1 {
		return nil, errors.New("invalid proposal write-ahead record " + id)
	}
	return w, nil
}

// PendingProposalWALs returns all write-ahead records left by interrupted or failed applications.
func (s *Store) PendingProposalWALs() ([]*ProposalWAL, error) {
	entries, err := os.ReadDir(filepath.Join(s.Dir, "proposal-wal"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*ProposalWAL
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		w, err := s.ReadProposalWAL(id)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, nil
}

// CompleteProposalWAL clears the write-ahead record after its Applied entry is saved in state.json.
func (s *Store) CompleteProposalWAL(id string) error {
	path, err := proposalWALPath(s.Dir, id)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// PutRaw keeps a model's raw answer, for replay when the checks change.
func (s *Store) PutRaw(key string, b []byte) (string, error) {
	name := key + ".json"
	if s.Dir == "" {
		return name, nil
	}
	return name, writeAtomic(filepath.Join(s.Dir, "raw", name), b)
}

// Raw reads a kept answer.
func (s *Store) Raw(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(s.Dir, "raw", filepath.Base(name)))
}

func writeAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, 64*1024)
	if _, err := bw.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	_ = SyncDir(dir)
	return nil
}

// writeJSONAtomic streams v as JSON into a temporary file, flushes, fsyncs, and atomically renames over path.
// For *State values it uses true field-by-field streaming via encodeStateStreaming so no whole-state buffer is allocated.
func writeJSONAtomic(path string, v any) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".state-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, stateStreamBufSize)
	switch tv := v.(type) {
	case *State:
		if err := encodeStateStreaming(bw, tv); err != nil {
			tmp.Close()
			return err
		}
	case State:
		if err := encodeStateStreaming(bw, &tv); err != nil {
			tmp.Close()
			return err
		}
	default:
		enc := json.NewEncoder(bw)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := bw.Flush(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	_ = SyncDir(dir)
	return nil
}

// Record keeps token usage by day and step (model.Usage). It takes no lock: runs hold the store's.
func (s *Store) Record(day, step string, in, out int) {
	s.RecordCache(day, step, in, out, 0, 0)
}

// RecordCache keeps token usage and its cache portions by day and step (model.CacheUsage).
func (s *Store) RecordCache(day, step string, in, out, cacheRead, cacheWrite int) {
	s.RecordJournaled(day, step, in, out, cacheRead, cacheWrite, 0)
}

// UsageJournalSeq is the last usage journal record any row holds: the journal numbers its next ones above it. Call it
// with the store's lock held.
func (s *Store) UsageJournalSeq() (int64, error) {
	release, err := s.AcquireLedger(LedgerDomainTelemetry)
	if err != nil {
		return 0, err
	}
	defer release()
	var last int64
	for _, u := range s.S.Usage {
		if u != nil {
			last = max(last, u.JournalSeq)
		}
	}
	return last, nil
}

// RecordJournaled is RecordCache for a call that is also record seq of the usage journal (zero: in no journal). A
// record its row already holds is skipped, so the journal can be noted again whatever part of it reached the state
// before; its records come in order. It reports whether the call was noted.
func (s *Store) RecordJournaled(day, step string, in, out, cacheRead, cacheWrite int, seq int64) bool {
	_ = s.ensureLedgerLoadedLocked(LedgerDomainTelemetry)
	var row *Usage
	for _, u := range s.S.Usage {
		if u.Day == day && u.Step == step {
			row = u
			break
		}
	}
	if seq > 0 && row != nil && seq <= row.JournalSeq {
		return false
	}
	s.MarkLedgerDirty(LedgerDomainTelemetry)
	if row == nil {
		row = &Usage{Day: day, Step: step}
		s.S.Usage = append(s.S.Usage, row)
	}
	row.In += in
	row.Out += out
	row.CacheRead += cacheRead
	row.CacheWrite += cacheWrite
	row.Calls++
	if seq > 0 {
		row.JournalSeq = seq
	}
	return true
}

// ItemsBy returns items in a stable order (by last seen, newest first).
func (s *State) ItemsBy(class string, keep func(*Item) bool) []*Item {
	var out []*Item
	for _, it := range s.Items {
		if (class == "" || it.Class == class) && (keep == nil || keep(it)) {
			out = append(out, it)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastSeen != out[j].LastSeen {
			return out[i].LastSeen > out[j].LastSeen
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Proposal finds one by id.
func (s *State) Proposal(id string) *Proposal {
	for _, p := range s.Proposals {
		if p.ID == id {
			return p
		}
	}
	return nil
}

// Version is the state's version: 2 since every cited line records its role and nothing rests on the assistant's,
// an agent's or a bot's words. A state of an older version is cleaned once when the extension starts (SourceClean).
const Version = 2

// CurrentReaderVersion is the highest state.json min_reader_version this binary understands.
// v2 introduces MemberSummary projections and cold format v2 person_index.
const CurrentReaderVersion = 2

func checkMinReaderVersion(minVer int) error {
	if minVer > CurrentReaderVersion {
		return fmt.Errorf("state.json: min_reader_version %d exceeds reader version %d (upgrade binary or run tier-cold -rehydrate with the newer binary)", minVer, CurrentReaderVersion)
	}
	return nil
}

// SourceClean is the one-off clean of an older state: what it held before and after, what went, by layer and
// category ("memory:agent", "item:assistant"…), and where the state was backed up first.
type SourceClean struct {
	At               string         `json:"at"`
	MemoryBefore     int            `json:"memory_before"`
	MemoryAfter      int            `json:"memory_after"`
	ItemsBefore      int            `json:"items_before"`
	ItemsAfter       int            `json:"items_after"`
	Removed          map[string]int `json:"removed"`
	Candidates       int            `json:"candidates"` // items made candidates (待确认): other people's words, or a single source
	ProposalsExpired int            `json:"proposals_expired"`
	Backup           string         `json:"backup"`
}

// Replace puts a whole state in place of the current one (the one-off clean), the caller holding the lock.
func (s *Store) Replace(ns *State) {
	ns.init(s.Now())
	if s.publishedGen > 0 {
		s.publishedGen++
		nextGen := s.publishedGen + 1
		s.graphGen = nextGen
		s.contactsGen = nextGen
		s.proposalsGen = nextGen
		s.itemsGen = nextGen
	}
	*s.S = *ns
	if qs := s.ensureQuoteSidecar(); qs != nil {
		s.S.quotes = qs
	}
	var kbProjects []entry.KBProject
	if s.S != nil && s.S.Exits != nil {
		kbProjects = entry.SealKBProjects(s.S.Exits.Projects)
	}
	s.saveMu.Lock()
	s.kbProjects = kbProjects
	s.kbProjectsLoaded = true
	s.saveMu.Unlock()
}

// RecallDays is how many days of enkeep_recall counts are kept.
const RecallDays = 30

// RecallDay is one day's enkeep_recall counts.
type RecallDay struct {
	Calls    int            `json:"calls"`
	Empty    int            `json:"empty"`
	Facets   map[string]int `json:"facets,omitempty"`
	Statuses map[string]int `json:"statuses,omitempty"`
}
