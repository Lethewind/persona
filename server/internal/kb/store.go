// Package kb is Persona' knowledge base under ~/.persona/data (docs/assistant/knowledge.md): every chat's full text by day,
// AI-compressed context per chat, person and project, and the tags (importance, relevance, free tags) that rank them.
// Files are the source of truth so that Claude Code (the assistant, the inbox agent, any herdr agent) can read and
// grep them directly; the hub keeps only an index in Postgres.
package kb

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Kinds of entities, also the directory names under the data dir.
const (
	KindChat    = "chats"
	KindPerson  = "people"
	KindProject = recordingwire.KindProject
	KindDoc     = "docs"
	KindMeeting = recordingwire.KindMeeting
	KindEvent   = recordingwire.KindEvent
)

// Tagging ranks anything in the knowledge base. The AI fills it in; Locked ones were set by hand (the app or a
// kb_update call) and the AI no longer overrides importance / relevance. It is the contract's type (kbwire.Tagging),
// so a type that embeds it can live in a contract package (docs/plans/plan-kb-recording-port.md).
type Tagging = kbwire.Tagging

// Chat is one conversation: a Feishu chat (lark-<feedId>) or the mail exchanged with one address (mail-<account>-<addr>).
type Chat struct {
	ID        string   `json:"id"`
	Source    string   `json:"source"` // lark | mail
	SourceID  string   `json:"source_id"`
	Connector string   `json:"connector,omitempty"` // the connector that wrote this archive source
	Kind      string   `json:"kind"`                // dm | group | bot | mail
	Name      string   `json:"name"`
	People    []string `json:"people,omitempty"`
	Projects  []string `json:"projects,omitempty"`
	Tagging
	// Archive state: the newest position read, when the newest archived message was written, how many lines so far.
	Cursor   string    `json:"cursor,omitempty"`
	LastAt   time.Time `json:"last_at,omitempty"`
	Messages int       `json:"messages"`
	Mine     bool      `json:"mine,omitempty"` // the owner wrote in it (a mail exchange, not just mail received)
	// HistoryMode: how its older history was imported (WriteHistory): HistoryFull, every message; HistoryAnchor, only
	// windows around the owner's messages, the gaps marked by an omission line. "": none imported.
	HistoryMode string `json:"history_mode,omitempty"`
	// Rule is the selection rule that decides a plain message of the chat (Selection.UsualRule), as last written; the
	// retention ledger records only lines another rule decided (retention.go). "": none yet, or outside the selection.
	Rule string `json:"rule,omitempty"`
	// Oldest and BackfillDone were an earlier backfill's progress; kept so files that have them still read the same.
	// History imports keep theirs under history/state/ (HistoryState).
	Oldest       string `json:"oldest,omitempty"`
	BackfillDone bool   `json:"backfill_done,omitempty"`
	// Compression state: messages archived since the last summary, and the time of the last one it covered.
	Pending      int       `json:"pending"`
	CompressedAt time.Time `json:"compressed_at,omitempty"`
	CoveredUntil time.Time `json:"covered_until,omitempty"`
	OneLine      string    `json:"one_line,omitempty"` // the summary's first line, for lists
	TagRev       int       `json:"tag_rev,omitempty"`  // the tagging rules it was last tagged under (compress.go tagRev)
	Created      time.Time `json:"created"`

	// Compressions that failed in a row, and when the next try is due (compress.go compressFailed).
	CompressFailures   int       `json:"compress_failures,omitempty"`
	CompressRetryAt    time.Time `json:"compress_retry_at,omitzero"`
	CompressFailReason string    `json:"compress_fail_reason,omitempty"`
	CompressBackoffRev int       `json:"compress_backoff_rev,omitempty"`

	// CompressMore: the last compression stopped short of the pending messages (compress_window.go), so the next goes
	// on at once, with the messages written before CompressUntil: the backlog there was when the first of those
	// compressions began. What came after waits for the pacing (pacing.go), as any news does. CompressRaced: Pending
	// when the last one lost a race with messages archived while it ran (0: it did not), so the next waits for the
	// chat to go quiet or for chat_min_lines more, not for the next round.
	CompressMore  bool      `json:"compress_more,omitempty"`
	CompressUntil time.Time `json:"compress_until,omitzero"`
	CompressRaced int       `json:"compress_raced,omitempty"`

	// State is where the conversation stands at its source (kbwire.ChatOpen, ChatMerged, ChatClosed; "" none
	// reported) and StateAt since when, as Ingest last recorded them (#9427): the source's fact, never the model's.
	State     string    `json:"state,omitempty"`
	StateAt   time.Time `json:"state_at,omitzero"`
	SourceURL string    `json:"source_url,omitempty"`

	// HeldOffProjects: the user took the chat off every project and held its list (a removal from the chat's side
	// with lock_lists that left none). While its projects stay locked, compression links it to none of the projects
	// it names (heldOffProjects). The user linking a project to it by hand, or allowing one again, lifts it; an
	// extension's link does not.
	HeldOffProjects bool `json:"held_off_projects,omitempty"`
	// CommunicationStyle is an optional, bounded note describing how the owner writes in this conversation
	// (cold-start fallback when fewer than 3 pure human historical samples exist).
	CommunicationStyle string `json:"communication_style,omitempty"`
	// SummaryOrigin records whether summary.md was last written by an automated agent ("agent") or manually by a human ("human").
	SummaryOrigin string `json:"summary_origin,omitempty"`
	// ReactionRefs lists archived messages in this chat that the owner marked with an emoji reaction
	// (newest first, bounded). Surfaced as a special Reference without adding a new KB entity kind.
	ReactionRefs []ReactionRef `json:"reaction_refs,omitempty"`
}

// ReactionRef and ReactionMessageID live in the contract package kbwire; the old names stay.
type (
	ReactionMessageID = kbwire.ReactionMessageID
	ReactionRef       = kbwire.ReactionRef
)

// Ended reports whether the conversation has ended at its source (a pull request merged or closed, an issue closed).
func (c *Chat) Ended() bool { return kbwire.ChatEnded(c.State) }

// Person is someone the owner talks to: lark-<userId> or mail-<address>.
type Person struct {
	ID                 string    `json:"id"`
	Source             string    `json:"source"`
	SourceID           string    `json:"source_id"`
	Connector          string    `json:"connector,omitempty"`
	Name               string    `json:"name"`
	Note               string    `json:"note,omitempty"`                // who they are to the owner, one line (AI)
	CommunicationStyle string    `json:"communication_style,omitempty"` // optional, bounded note on how the owner writes to them
	Status             string    `json:"status,omitempty"`              // empty or active | ignored | self
	Chats              []string  `json:"chats,omitempty"`
	Projects           []string  `json:"projects,omitempty"`
	LastSeen           time.Time `json:"last_seen,omitempty"`
	Tagging
}

// Project is what a set of people and chats work towards: a short one (a feature, a launch) or a long one (a team's mission).
type Project struct {
	Slug   string `json:"slug"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`   // short | long
	Status string `json:"status"` // active | paused | done | ignored (not a project: never revived, hidden) | merged
	// MergedInto: merged (DedupeProjects, or by hand) into this project; kept for its history, hidden from lists.
	MergedInto string   `json:"merged_into,omitempty"`
	Aliases    []string `json:"aliases,omitempty"`
	Goal       string   `json:"goal,omitempty"`
	MyRole     string   `json:"my_role,omitempty"`
	Note       string   `json:"note,omitempty"`
	People     []string `json:"people,omitempty"`
	Chats      []string `json:"chats,omitempty"`
	Items      []string `json:"items,omitempty"` // "<kind>/<id>" of docs, meetings, events
	Dirs       []string `json:"dirs,omitempty"`  // code directories ("<machine>:<path>"): Agents working there belong to it
	// Keywords: words the project goes by in public talk (product, feature names), from the project rewrite; what
	// finds its Moments posts. Moments are the posts the model judged to be about it (LinkMoments).
	Keywords           []string                      `json:"keywords,omitempty"`
	Moments            []ProjectMoment               `json:"moments,omitempty"`
	Merge              *ProjectMerge                 `json:"merge,omitempty"` // merged projects: what the merge gave MergedInto, for unmerge
	Dirty              bool                          `json:"dirty,omitempty"` // has news its summary does not reflect yet
	OneLine            string                        `json:"one_line,omitempty"`
	Mode               string                        `json:"project_mode,omitempty"`
	SourceURLs         []string                      `json:"source_urls,omitempty"`
	FieldCoverage      map[string]projectFieldRecord `json:"field_coverage,omitempty"`
	OneLineNeedsReview bool                          `json:"one_line_needs_summary_review,omitempty"`
	// Parent: the project it sits under (a slug; project_tree.go), set only by the user and locked; "" at the top.
	Parent string `json:"parent,omitempty"`
	// Milestones: the user's milestone flags on it (project_tree.go).
	Milestones []Milestone `json:"milestones,omitempty"`
	// SummaryOrigin records whether summary.md was last written by an automated agent ("agent") or manually by a human ("human").
	SummaryOrigin string    `json:"summary_origin,omitempty"`
	Created       time.Time `json:"created"`
	Updated       time.Time `json:"updated"`
	// RewrittenAt: when the model last rewrote its summary (commitProject). The rewrite cooldown counts from it
	// (pacing.go); it is in the file, so a restart does not start the cooldown over.
	RewrittenAt time.Time `json:"rewritten_at,omitempty"`
	// RefreshAsked: the owner or the assistant asked for a rewrite (kb_update refresh): the next round rewrites it
	// whatever the cooldown, and the rewrite clears it.
	RefreshAsked bool `json:"refresh_asked,omitempty"`
	// raised: the marks this copy raised itself (markDirty, askRewrite), not the ones it was read with. Only these outlast
	// a rewrite that cleared the marks after the copy was read (putEntity).
	raised struct{ dirty, refresh bool }
	Tagging
}

// ProjectMoment is a Moments post about a project, with the model's one line on how.
type ProjectMoment struct {
	ID   string    `json:"id"`
	Note string    `json:"note,omitempty"`
	At   time.Time `json:"at"`
}

// ProjectMerge is a merge as the project merged away records it (MergeProjects), so unmergeProject can undo it: its
// own status before, and what the merge added to the project kept. Merges made before it was recorded have none.
type ProjectMerge struct {
	At       time.Time `json:"at"`
	Status   string    `json:"status,omitempty"`
	Aliases  []string  `json:"aliases,omitempty"`
	People   []string  `json:"people,omitempty"`
	Chats    []string  `json:"chats,omitempty"`
	Items    []string  `json:"items,omitempty"`
	Dirs     []string  `json:"dirs,omitempty"`
	Keywords []string  `json:"keywords,omitempty"`
	Moments  []string  `json:"moments,omitempty"` // post ids
	// Evicted: posts of the kept project's (its own, or another merged project's) past maxProjectMoments that come
	// back as far as room allows when this merge is undone: those the merge pushed out, and those an unmerge of
	// another project merged into it had no room for.
	Evicted []ProjectMoment `json:"evicted,omitempty"`
	// Moved: the chats, people and items ("<kind>/<id>") that named this project and not the kept one; the merge made
	// them name the kept one instead.
	Moved []string `json:"moved,omitempty"`
	// Pinned: the kept project's pinned facts before a manual merge added this one's; unset when it did not change them.
	Pinned *string `json:"pinned,omitempty"`
	// Locks: the kept project's locks before a manual merge added this one's; unset when it did not change them.
	Locks *MergeLocks `json:"locks,omitempty"`
	// Excluded: the links the user had removed from this project that the merge kept off the kept project too, by
	// list (exclude.go); an unmerge lets them back there.
	Excluded map[string][]string `json:"excluded,omitempty"`
	// Children: the projects under this one that the merge moved under the kept project (or beside it); an unmerge
	// moves those still there back (project_tree.go).
	Children []TreeMove `json:"children,omitempty"`
}

// exclude records that the merge kept id out of the kept project's list.
func (m *ProjectMerge) exclude(list, id string) {
	if m.Excluded == nil {
		m.Excluded = map[string][]string{}
	}
	m.Excluded[list] = addUnique(m.Excluded[list], id)
}

// MergeLocks are a project's locked_fields and legacy locked.
type MergeLocks struct {
	Fields []string `json:"fields,omitempty"`
	Locked bool     `json:"locked,omitempty"`
}

// Live: a project lists and is named (not merged into another).
func (p *Project) Live() bool { return p.Status != "merged" }

// Item is a document, meeting or calendar event the owner came across.
type Item struct {
	Kind     string    `json:"kind"`             // docs | meetings | events
	Source   string    `json:"source,omitempty"` // the connector that supplied the item
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	URL      string    `json:"url,omitempty"`
	At       time.Time `json:"at,omitempty"`
	Where    string    `json:"where,omitempty"` // where it came from (a chat id, "calendar"…)
	Projects []string  `json:"projects,omitempty"`
	Note     string    `json:"note,omitempty"`
	Seen     time.Time `json:"seen"`              // first discovery in the KB, preserved on updates
	Signals  []string  `json:"signals,omitempty"` // kbwire.Signal*: why it concerns the owner, as the source told
	// The fields below come only from sources that know them (the Lark user sync); kbwire.Item says what each means.
	// An item without a CanonicalKey is collected exactly as before them (CollectItems).
	CanonicalKey        string             `json:"canonical_key,omitempty"`
	Aliases             []string           `json:"aliases,omitempty"`
	Revision            int64              `json:"revision,omitempty"`
	BodyHash            string             `json:"body_hash,omitempty"`
	BodyState           string             `json:"body_state,omitempty"`
	BodyBytes           int                `json:"body_bytes,omitempty"`
	BodyFetchedAt       time.Time          `json:"body_fetched_at,omitzero"`
	BodySourceUpdatedAt time.Time          `json:"body_source_updated_at,omitzero"`
	Content             string             `json:"content,omitempty"`
	Summary             string             `json:"summary,omitempty"`
	Category            string             `json:"category,omitempty"`
	Sensitive           bool               `json:"sensitive,omitempty"`
	ModifiedAt          time.Time          `json:"modified_at,omitzero"`
	Writer              *kbwire.DocWriter  `json:"writer,omitempty"`
	Sources             []kbwire.SourceRef `json:"sources,omitempty"`
	Tagging
	// contentOmitted marks a value produced by the list metadata cache: Content is empty there because the body was
	// skipped, not because the stored body is empty. Writes preserve the on-disk content while this is set.
	contentOmitted  bool
	contentNonBlank bool   // decoded Content has a non-whitespace character; valid with contentOmitted
	contentSum      uint64 // FNV-1a of the decoded Content bytes, for change detection without retaining it
}

// Store reads and writes the data dir. Writes of one entity are serialized; files are replaced atomically.
type Store struct {
	prompt                  atomic.Pointer[promptSnapshot]
	readOnly                bool
	Dir                     string
	projectList, peopleList entryIndex    // immutable rows, published under metaMu
	meta                    metaCache     // decoded chats' and projects' meta.json (meta_cache.go)
	itemMeta                itemMetaCache // item JSON metadata without Content (items_meta_cache.go)
	// itemAliases is the lazily loaded canonical-name lookup used by link-stub ingestion.
	itemAliases itemAliasIndex
	mu          sync.Mutex
	metaMu      sync.Mutex // acquire before mu when both are needed (projectInput reads Log under metaMu)
	applyMu     sync.Mutex

	recMu      sync.Mutex   // a recording's read-compare-write (the upload, a hand edit, delete, retention)
	recFilesMu sync.RWMutex // acquire before metaMu for recording snapshots and recovery
	meetMu     sync.Mutex   // meeting.json's read-modify-write (meeting_keep.go); after recMu, before recFilesMu
	// Two more locks sit between meetMu and recFilesMu and are the recording module's own
	// (internal/modules/recording/writers, storeState): the live log's (liveMu, a live log's read-modify-write) and,
	// after it, each hub-mode recording's audio mutex (audioRec.mu); an audio append holds recFilesMu for reading.
	// The order of the six: recMu, meetMu, liveMu, audio mutex, recFilesMu, metaMu.
	// recordings is the recording module's write side once it hooked a knowledge base on this store (recording_port.go:
	// the audio touch points of delete, retention and the trim); nil without the module.
	recordings atomic.Pointer[recordingwire.Provider]
	// audioRanges is the Core-owned in-place PCM range store (Wave C2b, Tracking #36339): one state per logical
	// recording id for the extension bridge's sample-offset reads and writes. It shares the same attachments/audio
	// layout and recFilesMu as the module writers; its dropped/final state is independent of the module's audioRec.
	audioRangeMapMu sync.Mutex
	audioRanges     map[string]*audioRangeRec
	// audioRangeSyncPCM / audioRangeSyncDir are test-only durability fault seams; nil uses the real fsync. They let
	// tests prove a failed PCM or directory sync is returned instead of a false persistent confirmation.
	audioRangeSyncPCM func(*os.File) error
	audioRangeSyncDir func(string) error
	recordingWrite    func(string, []byte) error // per-store candidate fault injection
	recordingReadWait func()                     // per-store read-entry observation for concurrency tests
	itemMetaReadDone  func()                     // per-store metadata-miss observation for cancellation tests
	itemFullReads     atomic.Int64               // full-body Item reads, for N+1 regression assertions
	recordingRemove   func(string) error         // per-store commit fault injection
	// kbdocRollbackWrite overrides the durable restore primitive used by a
	// failed KBDoc group rollback. It is a test-only fault seam (nil means the
	// normal archiveWrite); forward writes keep bypassing it so recovery and
	// rollback stay independent of candidate-write injection.
	kbdocRollbackWrite func(string, []byte) error

	dedupeMu sync.Mutex // projects/.dedupe.json's read-modify-write (dedupe.go)
	// agentPlaced: which projects each placed Agent session works for (agent_projects.go), with its own mutex.
	agentPlaced agentPlacements
	// relations: the file-first knowledge graph ledger (relations.go), with its own leaf lock.
	relations relationCache
	// topicMu: a topic's points.json read-modify-write (the distill and merge steps, forgetting a source) and the
	// sources' distill marks (topic_distill.go). Acquire before metaMu.
	topicMu sync.Mutex
	// userTopicEdit: when the user last changed a topic by hand, unix nanoseconds, 0 for never since this process
	// started (topic_user_edit.go).
	userTopicEdit atomic.Int64
	// topicMarks, distillHashes and distillLogCounts cache source marks, chat summary hashes and project timeline
	// line counts (topic_distill_cache.go, #26351). Each cache has its own leaf lock.
	topicMarks       distillFileCache[topicMark]
	distillHashes    distillFileCache[string]
	distillLogCounts distillFileCache[distillLogCount]
	// docMu serializes controlled document read-compare-write (doc_write.go). Acquire before metaMu.
	docMu    sync.Mutex
	ingestMu sync.Mutex // live identity filtering through attachment preparation and commit
	// superseded: gateway lines the aligner found shorter than a sync message it let through (align_loose.go), by
	// sync chat id and message id, dropped once that message is written (Engine.settleSuperseded). Under ingestMu.
	superseded map[string]map[string]gatewayDrop
	// chatMu: a chat's read-modify-write of meta.json by the pipeline (Ingest, saveArchived, WriteHistory in history.go,
	// and compression's write-back, putCompressed), so none writes back a stale copy over what another wrote. Each
	// reads the chat again under it and changes only the fields it owns. Hand edits (Apply, unlink) take it through
	// editChat (edit.go).
	chatMu sync.Mutex
	// personMu: a person's read-modify-write of meta.json and handles.json (updatePerson), by archiving and history
	// imports (notePerson), compression, edits and forgetting alike. Lock order: chatMu, then personMu, then metaMu;
	// nothing holding metaMu takes personMu.
	personMu  sync.Mutex
	observeMu sync.RWMutex
	changed   func(Change)
	zone      *time.Location // the user's zone, the archive's days and times are written in (zone.go); nil: time.Local
	// settled: the zone every file was last moved into without an error (Rezone skips the walk while it holds).
	settled string
	// ingestWrite is a per-store failure-injection seam; nil uses fsync and atomic replacement.
	ingestWrite   func(string, []byte) error
	ingestAppend  func(string, []byte) error // nil uses the durable log append
	archiveClosed bool                       // under mu, after the manager starts releasing the data directory
	// search is the search index over the files (search_index.go): its own locks, leaves.
	search searchIndex
	// commStyle caches chat and person IDs that hold a non-empty communication_style (communication_style.go): leaf locks.
	commStyle commStyleIndex
	// indexMu serializes atomic updates to INDEX.md (catalog_index.go): leaf lock.
	indexMu        sync.Mutex
	indexRequested atomic.Uint64
	indexWritten   uint64 // requests covered by the last successful render, under indexMu
}

func NewStore(dir string) (*Store, error) {
	for _, k := range []string{KindChat, KindPerson, KindProject, KindDoc, KindMeeting, KindEvent, KindRecording, KindTopic} {
		if err := os.MkdirAll(filepath.Join(dir, k), 0o700); err != nil {
			return nil, err
		}
	}
	s := &Store{Dir: dir}
	s.itemMeta.configureFromEnv()
	if err := s.recoverRecordings(); err != nil {
		return nil, err
	}
	if err := s.recoverIngests(); err != nil {
		return nil, err
	}
	_ = writeIfMissing(filepath.Join(dir, "README.md"), prompts.RenderKBReadme)
	return s, nil
}

// SafeID turns a source id into a directory name.
func SafeID(s string) string { return textfmt.SafeID(s) }

func (s *Store) path(kind, id string, parts ...string) string {
	return filepath.Join(append([]string{s.Dir, kind, SafeID(id)}, parts...)...)
}

func (s *Store) Path(kind, id string, parts ...string) string { return s.path(kind, id, parts...) }

// --- JSON entities ---

func readJSON(p string, out any) (bool, error) {
	raw, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, out)
}

// readRegularFileStrict reads p only if neither its parent directory nor p itself is a symlink
// and p is a regular file. Missing paths return (nil, false, nil); all other errors fail closed.
func readRegularFileStrict(p string) ([]byte, bool, error) {
	parentInfo, err := os.Lstat(filepath.Dir(p))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if parentInfo.Mode()&os.ModeSymlink != 0 || !parentInfo.IsDir() {
		return nil, false, &fs.PathError{Op: "read", Path: filepath.Dir(p), Err: errors.New("not a regular directory")}
	}
	info, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, &fs.PathError{Op: "read", Path: p, Err: errors.New("not a regular file")}
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return raw, true, nil
}

func readRegularJSONStrict(p string, out any) (bool, error) {
	raw, ok, err := readRegularFileStrict(p)
	if err != nil || !ok {
		return false, err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) readMetaStrict(p string, out any) (bool, error) {
	parentInfo, err := os.Lstat(filepath.Dir(p))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.meta.drop(p)
			return false, nil
		}
		return false, err
	}
	if parentInfo.Mode()&os.ModeSymlink != 0 || !parentInfo.IsDir() {
		s.meta.drop(p)
		return false, &fs.PathError{Op: "read metadata", Path: filepath.Dir(p), Err: errors.New("not a regular directory")}
	}
	info, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.meta.drop(p)
			return false, nil
		}
		return false, err
	}
	if !info.Mode().IsRegular() {
		s.meta.drop(p)
		return false, &fs.PathError{Op: "read metadata", Path: p, Err: errors.New("not a regular file")}
	}
	st := stampOf(info)
	if s.meta.get(p, st, out) {
		return true, nil
	}
	s.meta.misses.Add(1)
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.meta.drop(p)
			return false, nil
		}
		return false, err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, &fs.PathError{Op: "decode metadata", Path: p, Err: err}
	}
	s.meta.put(p, st, out)
	return true, nil
}

func writeJSON(p string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(p, append(raw, '\n'))
}

// writeFile replaces p with data through a temporary file of its own in the same directory, so two writers of one
// path cannot truncate each other's copy (a shared p+".tmp" made one rename fail or put an emptied file in place),
// and a failed write leaves no temporary file behind. The name (p + ".tmp-" + a random part) never ends in .md or
// .json, so listings and search skip it. It does not fsync: it backs frequent small writes (metadata, judged files,
// handles). Rewrites of archive text that holds live lines go through archiveWrite, which does.
func writeFile(p string, data []byte) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(p)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := writeTemp(f, data); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// writeTemp makes f private (CreateTemp already does on Unix; the explicit mode keeps the other platforms the same),
// writes data and closes f.
func writeTemp(f *os.File, data []byte) error {
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// writeIfMissing writes what content returns to p unless p exists. content runs only then: the README renders a prompt
// template, which a store opened on an existing directory (every manager start) need not parse (#2475).
func writeIfMissing(p string, content func() string) error {
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	return writeFile(p, []byte(content()))
}

func (s *Store) Chat(id string) (*Chat, bool) {
	var c Chat
	ok, err := s.readMeta(s.path(KindChat, id, "meta.json"), &c)
	if !ok || err != nil {
		return nil, false
	}
	c.Persisted = true
	if c.CommunicationStyle != "" {
		c.CommunicationStyle = SanitizeCommunicationStyle(c.CommunicationStyle)
	}
	return &c, true
}

// ChatStrict reads chat id distinguishing missing files (nil, false, nil) from symlink,
// non-regular file, I/O, or JSON decode errors so security/privacy callers can fail closed.
func (s *Store) ChatStrict(id string) (*Chat, bool, error) {
	if s == nil || SafeID(id) == "" {
		return nil, false, fmt.Errorf("invalid chat id %q", id)
	}
	var c Chat
	ok, err := s.readMetaStrict(s.path(KindChat, id, "meta.json"), &c)
	if err != nil || !ok {
		return nil, false, err
	}
	c.Persisted = true
	if c.CommunicationStyle != "" {
		c.CommunicationStyle = SanitizeCommunicationStyle(c.CommunicationStyle)
	}
	return &c, true, nil
}

func (s *Store) PutChat(c *Chat) error { return s.putEntity(KindChat, c.ID, c, &c.Tagging, false) }

func (s *Store) Person(id string) (*Person, bool) {
	var p Person
	ok, err := readJSON(s.path(KindPerson, id, "meta.json"), &p)
	if !ok || err != nil {
		return nil, false
	}
	p.Persisted = true
	if p.CommunicationStyle != "" {
		p.CommunicationStyle = SanitizeCommunicationStyle(p.CommunicationStyle)
	}
	return &p, true
}

// PersonStrict reads person id distinguishing missing files (nil, false, nil) from symlink,
// non-regular file, I/O, or JSON decode errors so security/privacy callers can fail closed.
func (s *Store) PersonStrict(id string) (*Person, bool, error) {
	if s == nil || SafeID(id) == "" {
		return nil, false, fmt.Errorf("invalid person id %q", id)
	}
	var p Person
	ok, err := readRegularJSONStrict(s.path(KindPerson, id, "meta.json"), &p)
	if err != nil || !ok {
		return nil, false, err
	}
	p.Persisted = true
	if p.CommunicationStyle != "" {
		p.CommunicationStyle = SanitizeCommunicationStyle(p.CommunicationStyle)
	}
	return &p, true, nil
}

func (s *Store) PutPerson(p *Person) error {
	return s.putEntity(KindPerson, p.ID, p, &p.Tagging, false)
}

func (s *Store) Project(slug string) (*Project, bool) {
	var p Project
	ok, err := s.readMeta(s.path(KindProject, slug, "meta.json"), &p)
	if !ok || err != nil {
		return nil, false
	}
	p.Persisted = true
	return &p, true
}

// ProjectStrict reads project slug distinguishing missing files (nil, false, nil) from symlink,
// non-regular file, I/O, or JSON decode errors so security/privacy callers can fail closed.
func (s *Store) ProjectStrict(slug string) (*Project, bool, error) {
	if s == nil || SafeID(slug) == "" {
		return nil, false, fmt.Errorf("invalid project slug %q", slug)
	}
	var p Project
	ok, err := s.readMetaStrict(s.path(KindProject, slug, "meta.json"), &p)
	if err != nil || !ok {
		return nil, false, err
	}
	p.Persisted = true
	return &p, true, nil
}

func (s *Store) PutProject(p *Project) error {
	p.Updated = time.Now().UTC()
	return s.putEntity(KindProject, p.Slug, p, &p.Tagging, false)
}

func (s *Store) Item(kind, id string) (*Item, bool) {
	s.itemFullReads.Add(1)
	var it Item
	ok, err := readJSON(filepath.Join(s.Dir, kind, SafeID(id)+".json"), &it)
	if !ok || err != nil {
		return nil, false
	}
	it.normalizeBody()
	it.Persisted = true
	it.contentNonBlank = strings.TrimSpace(it.Content) != ""
	it.contentSum = contentFingerprint(it.Content)
	return &it, true
}

// ItemStrict reads item kind/id distinguishing missing files (nil, false, nil) from invalid kind,
// symlink, non-regular file, I/O, or JSON decode errors so security/privacy callers can fail closed.
func (s *Store) ItemStrict(kind, id string) (*Item, bool, error) {
	if s == nil || kind == "" || kind == "." || kind == ".." || strings.ContainsAny(kind, "/\\") || SafeID(id) == "" {
		return nil, false, fmt.Errorf("invalid item %q/%q", kind, id)
	}
	var it Item
	ok, err := readRegularJSONStrict(filepath.Join(s.Dir, kind, SafeID(id)+".json"), &it)
	if err != nil || !ok {
		return nil, false, err
	}
	it.normalizeBody()
	it.Persisted = true
	it.contentNonBlank = strings.TrimSpace(it.Content) != ""
	it.contentSum = contentFingerprint(it.Content)
	return &it, true, nil
}

func (s *Store) PutItem(it *Item) error {
	if it.Content != "" {
		it.contentOmitted = false
	}
	if !it.contentOmitted {
		it.normalizeBody()
	}
	return s.putEntity(it.Kind, it.ID, it, &it.Tagging, false)
}

// IDs lists the entities of a kind (directory names, or file names without .json for items).
func (s *Store) IDs(kind string) []string {
	ids, _ := s.entityIDs(kind)
	return ids
}

func (s *Store) entityIDs(kind string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.Dir, kind))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			out = append(out, name)
		} else if id, ok := strings.CutSuffix(name, ".json"); ok {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Chats, People, Projects and Items live in items_meta_cache.go, which also carries their context-aware variants.

// --- text files ---

// Summary is the compressed context of a chat, person or project ("" when there is none yet).
func (s *Store) Summary(kind, id string) string {
	raw, _ := os.ReadFile(s.path(kind, id, "summary.md"))
	return string(raw)
}

func (s *Store) PutSummary(kind, id, text string) error {
	return s.putSummary(kind, id, text, false)
}

// AppendLog adds a line to a project's timeline (its time in the archive's zone).
func (s *Store) AppendLog(slug string, at time.Time, source, line string) error {
	return s.appendProjectLog(slug, at, source, line, "")
}

func (s *Store) appendProjectLog(slug string, at time.Time, source, line, opID string) (err error) {
	if s.readOnly {
		return ErrReadOnly
	}
	s.metaMu.Lock()
	if err := s.checkProjectDetailWrite(slug, "log"); err != nil {
		s.metaMu.Unlock()
		return err
	}
	s.mu.Lock()
	changed := false
	defer func() {
		s.mu.Unlock()
		s.metaMu.Unlock()
		if err == nil && changed {
			s.notify(KindProject, slug, "log")
		}
	}()
	if _, err := s.settleLogLocked(slug); err != nil {
		return err
	}
	zone := s.zoneLocked()
	path := s.path(KindProject, slug, "log.md")
	timestamp := at.In(zone).Format("2006-01-02 15:04")
	if opID == "" {
		changed = true
		return appendFile(path, logHeader(zone), fmt.Sprintf("- %s · %s · %s\n", timestamp, source, oneLine(line)))
	}
	record := fmt.Sprintf(" · %s · %s%s%s -->", oneLine(source), oneLine(line), replayLogMarker, opIDReceiptSum(opID))
	changed, err = appendKeyedProjectLog(path, logHeader(zone), timestamp, record)
	return err
}

// Log returns the last n lines of a project's timeline, oldest first: nil when it has none; empty when n <= 0 and it
// has one.
func (s *Store) Log(slug string, n int) []string {
	lines := s.projectLog(slug, n)
	for index, line := range lines {
		lines[index] = withoutReplayLogMarker(line)
	}
	return lines
}

func (s *Store) projectLog(slug string, n int) []string {
	var lines []string
	s.scanLog(slug, func(l []byte) bool {
		if n <= 0 {
			lines = []string{}
			return false
		}
		lines = append(lines, string(l))
		return len(lines) < n
	})
	slices.Reverse(lines)
	return lines
}

// logChunk is how much of a timeline its readers take from the end at a time.
const logChunk = 64 << 10

// scanLog moves a project's timeline into the archive's zone if it must (settleLogLocked), then hands f its "- " lines,
// newest first, until f returns false. Only as much of the file is read as those lines take; a line f is handed is
// valid only until f returns. A missing or unreadable timeline has no lines.
func (s *Store) scanLog(slug string, f func(line []byte) bool) {
	s.lockArchive()
	_, _ = s.settleLogLocked(slug)
	s.unlockArchive()
	file, err := os.Open(s.path(KindProject, slug, "log.md"))
	if err != nil {
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return
	}
	_ = scanLogFile(file, info.Size(), f)
}

// scanLogFile visits the timeline entries in the first size bytes of the open file, newest first.
func scanLogFile(file *os.File, size int64, f func(line []byte) bool) error {
	return linesBack(file, size, logChunk, func(l []byte) bool {
		return !bytes.HasPrefix(l, []byte("- ")) || f(l)
	})
}

// linesBack hands f the lines of the first size bytes of r from the last one back, chunk bytes read at a time, until f
// returns false: the same lines as splitting it all on '\n' (a trailing newline ends with an empty line), in reverse.
// Splitting on the byte is safe in UTF-8, which never has it inside a character. It holds a chunk, or the longest line.
func linesBack(r io.ReaderAt, size int64, chunk int, f func(line []byte) bool) error {
	// buf is the file from pos up to the lines already handed to f and the newline before them: it ends with the next
	// line to hand, whose start may lie before pos.
	var buf []byte
	for pos := size; ; {
		for i := bytes.LastIndexByte(buf, '\n'); i >= 0; i = bytes.LastIndexByte(buf, '\n') {
			if !f(buf[i+1:]) {
				return nil
			}
			buf = buf[:i]
		}
		if pos == 0 {
			f(buf)
			return nil
		}
		k := int(min(pos, int64(chunk)))
		pos -= int64(k)
		if need := k + len(buf); need > cap(buf) {
			// With room for the part of a line a chunk leaves over (most lines are short), the next chunks fit in it too.
			grown := make([]byte, need, max(need+chunk/16, 2*cap(buf)))
			copy(grown[k:], buf)
			buf = grown
		} else {
			buf = buf[:need]
			copy(buf[k:], buf[:need-k])
		}
		if _, err := r.ReadAt(buf[:k], pos); err != nil {
			return err
		}
	}
}

func appendFile(p, header, text string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() == 0 && header != "" {
		if _, err := f.WriteString(header); err != nil {
			return err
		}
	}
	_, err = f.WriteString(text)
	return err
}

// Line is one archived message.
type Line struct {
	At     time.Time
	Sender string
	Text   string
}

// Format renders a message line: "- 14:03 Alice: text" (the time in zone), continuation lines indented.
func (l Line) Format(zone *time.Location) string {
	text := strings.TrimSpace(l.Text)
	text = strings.ReplaceAll(text, "\n", "\n  ")
	// A sender is one line: a line break in a name would split the message into lines no reader takes for one.
	sender := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(l.Sender)
	return fmt.Sprintf("- %s %s: %s\n", l.At.In(zone).Format("15:04"), sender, text)
}

// AppendMessages writes lines to their day files (messages/YYYY-MM-DD.md, in the archive's zone).
func (s *Store) AppendMessages(c *Chat, lines []Line) error {
	if s.readOnly {
		return ErrReadOnly
	}
	s.mu.Lock()
	written := false
	defer func() {
		s.mu.Unlock()
		if written {
			s.notify(KindChat, c.ID, "messages")
		}
	}()
	if _, err := s.settleChatLocked(c.ID); err != nil {
		return err
	}
	zone := s.zoneLocked()
	for _, l := range lines {
		day := l.At.In(zone).Format("2006-01-02")
		header := fmt.Sprintf("# %s · %s\n\n", c.Name, day)
		if err := appendFile(s.path(KindChat, c.ID, "messages", day+".md"), header, l.Format(zone)); err != nil {
			return err
		}
		written = true
	}
	return nil
}

// Days lists a chat's day files, oldest first ("2006-01-02").
func (s *Store) Days(chatID string) []string {
	days, _ := s.messageDays(chatID)
	return days
}

func (s *Store) messageDays(chatID string) ([]string, error) {
	entries, err := os.ReadDir(s.path(KindChat, chatID, "messages"))
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	var out []string
	for _, e := range entries {
		if d, ok := strings.CutSuffix(e.Name(), ".md"); ok {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out, err
}

// Since returns the message lines written at or after t (minute precision, as stored), at most max bytes after a
// leading "…\n" when it has to cut, the newest kept. It reads the days newest first and stops once it has more than
// max, so a long backlog costs the days it keeps, not all of them; the cut lands on a message or line start, inside a
// long line on a whole character (cutTail).
func (s *Store) Since(chatID string, t time.Time, max int) string {
	text, _ := s.readSince(chatID, t, max)
	return text
}

// readSince returns the readable portion even on error for history previews.
// Compression requires the entire window and must check the error before use.
func (s *Store) readSince(chatID string, t time.Time, max int) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, readErr := s.settleChatLocked(chatID)
	zone := s.chatReadZoneLocked(chatID)
	from := t.In(zone).Format("2006-01-02")
	days, err := s.messageDays(chatID)
	if readErr == nil {
		readErr = err
	}
	var blocks []string // newest first
	n := 0
	for i := len(days) - 1; i >= 0 && days[i] >= from && n <= max; i-- {
		raw, err := os.ReadFile(s.path(KindChat, chatID, "messages", days[i]+".md"))
		if err != nil {
			if readErr == nil {
				readErr = err
			}
			continue
		}
		if b := sinceDay(string(raw), days[i], zone, t); b != "" {
			blocks = append(blocks, b)
			n += len(b)
		}
	}
	slices.Reverse(blocks)
	return cutTail(strings.Join(blocks, ""), max), readErr
}

// sinceDay is the "## day" block of the messages in one day file written at or after t, "" when there are none.
func sinceDay(raw, day string, zone *time.Location, t time.Time) string {
	// The kept messages' lines, joined once below: appending each continuation line to its message would copy the
	// whole message again per line, quadratic in a long paste.
	var keep []string
	open := false // the last "- " line was kept, so the indented lines that continue it are too
	for _, l := range strings.Split(raw, "\n") {
		switch {
		case strings.HasPrefix(l, "- "):
			open = false
			if len(l) >= 7 {
				if at, err := time.ParseInLocation("2006-01-02 15:04", day+" "+l[2:7], zone); err == nil && at.Before(t.Truncate(time.Minute)) {
					continue
				}
			}
			keep = append(keep, l)
			open = true
		case strings.HasPrefix(l, "  ") && open:
			keep = append(keep, l)
		default:
			open = false
		}
	}
	if len(keep) == 0 {
		return ""
	}
	return "## " + day + "\n" + strings.Join(keep, "\n") + "\n"
}

// cutTail keeps at most the last limit bytes of s, after "…\n" when it cuts. The kept part starts where a message
// ("- ") or a day ("## ") starts, so a reader gets whole messages; when that would drop more than half of what fits
// (a long message), at the next line start; when that would too (a long line), at the next character, never inside one.
func cutTail(s string, limit int) string {
	limit = max(limit, 0)
	if len(s) <= limit {
		return s
	}
	at := len(s) - limit // >= 1: s[at-1] is the byte before the kept part
	line, msg := -1, -1
	for i := at; i < len(s); {
		if s[i-1] == '\n' {
			if line < 0 {
				line = i
			}
			if strings.HasPrefix(s[i:], "- ") || strings.HasPrefix(s[i:], "## ") {
				msg = i
				break
			}
		}
		j := strings.IndexByte(s[i:], '\n')
		if j < 0 {
			break
		}
		i += j + 1
	}
	switch {
	case msg >= 0 && msg-at <= limit/2:
		at = msg
	case line >= 0 && line-at <= limit/2:
		at = line
	default:
		for at < len(s) && !utf8.RuneStart(s[at]) {
			at++
		}
	}
	return "…\n" + s[at:]
}

// Prune deletes message days older than textDays and attachment days older than attachmentDays.
func (s *Store) Prune(now time.Time, textDays, attachmentDays int) (removed int) {
	return s.PruneBySource(now, textDays, func(string) int { return attachmentDays })
}

// PruneBySource is Prune with each chat's attachments kept as many days as attachmentDays says for the chat's source
// (Engine.AttachmentDaysFor).
func (s *Store) PruneBySource(now time.Time, textDays int, attachmentDays func(source string) int) (removed int) {
	if s.readOnly {
		return 0
	}
	refsPruned := false
	defer func() {
		if refsPruned {
			s.syncIndexIfExists()
		}
	}()
	s.chatMu.Lock()
	defer s.chatMu.Unlock()
	s.lockArchive()
	defer s.unlockArchive()
	if err := s.recoverIngestsLocked(); err != nil {
		return 0
	}
	zone := s.zoneLocked()
	textCut := now.AddDate(0, 0, -textDays).In(zone).Format("2006-01-02")
	livePool := map[string]bool{}
	for _, id := range s.IDs(KindChat) {
		source := ""
		if c, ok := s.Chat(id); ok {
			source = c.Source
		}
		attCut := now.AddDate(0, 0, -attachmentDays(source)).In(zone).Format("2006-01-02")
		for _, d := range s.Days(id) {
			p := s.path(KindChat, id, "messages", d+".md")
			if d < textCut {
				if os.Remove(p) == nil {
					removed++
				}
				continue
			}
			if d >= attCut {
				if raw, err := os.ReadFile(p); err == nil {
					collectPoolRefs(string(raw), livePool)
				}
			}
		}
		_ = s.pruneReceipts(id, textCut, zone)
		if s.pruneChatReactionRefsLocked(id, zone) {
			refsPruned = true
		}
		_ = s.compactLedgerDelta(id, true)
		entries, _ := os.ReadDir(s.path(KindChat, id, "attachments"))
		for _, e := range entries {
			if e.IsDir() && e.Name() < attCut && os.RemoveAll(s.path(KindChat, id, "attachments", e.Name())) == nil {
				removed++
			}
		}
	}
	removed += s.sweepAttachmentPoolLocked(livePool)
	return removed
}

func oneLine(s string) string { return clip(strings.Join(strings.Fields(s), " "), 200) }

// addUnique appends v to list unless it is there already.
func addUnique(list []string, v ...string) []string {
	for _, x := range v {
		if x == "" {
			continue
		}
		found := false
		for _, y := range list {
			if y == x {
				found = true
				break
			}
		}
		if !found {
			list = append(list, x)
		}
	}
	return list
}

// FirstAt is the time of a chat's oldest archived line (zero when there is none).
func (s *Store) FirstAt(chatID string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.settleChatLocked(chatID)
	days := s.Days(chatID)
	if len(days) == 0 {
		return time.Time{}
	}
	raw, _ := os.ReadFile(s.path(KindChat, chatID, "messages", days[0]+".md"))
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(l, "- ") && len(l) >= 7 {
			if t, err := time.ParseInLocation("2006-01-02 15:04", days[0]+" "+l[2:7], s.chatReadZoneLocked(chatID)); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}
