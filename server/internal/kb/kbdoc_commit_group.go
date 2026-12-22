package kb

// The real durability boundary for one CommitDomain call (Wave C2a, Tracking
// #36339). The core meta/segments/transcript triple has always had its own
// undo journal (recording_commit_keep.go), but the auxiliary parts, books and
// assets were written afterwards with no rollback: a failure halfway left a
// nominally atomic commit half on disk with the core revision already bumped.
//
// A KBDoc commit group therefore snapshots every mutable file the commit can
// touch into its own durable undo journal BEFORE any mutation. On any write
// failure the group is restored from that snapshot (and a crashed process is
// recovered at Store open by recoverKBDocGroupLocked), so a CommitDomain is
// either fully applied or exactly the pre-commit state. Content-addressed
// asset blobs are immutable and are intentionally not journaled: the asset
// manifest that references them is, and an unreferenced blob left by a failed
// commit is inert.
//
// Idempotency keys are recorded in a small bounded per-domain log that is part
// of the same group: a retried commit with the same key and request digest
// returns the original receipt; the same key with a different request is a
// conflict.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

const (
	// kbdocCommitJournalFile is the KBDoc commit-group undo journal. It is a
	// distinct file from the core triple's .recording-undo.json so the existing
	// upload/commit path and its recovery semantics are untouched.
	kbdocCommitJournalFile = ".kbdoc-commit-undo.json"
	// kbdocIdempotencyFile is the bounded per-domain idempotency log.
	kbdocIdempotencyFile = "kbdoc-idempotency.json"
	// kbdocIdempotencyLimit bounds the records kept per domain. A lost
	// response is retried immediately, so the recent window is what matters;
	// older records are evicted oldest-first.
	kbdocIdempotencyLimit = 64
)

// kbdocCommitTouchedFiles returns exactly the top-level files one CommitDomain
// can mutate. The undo group snapshots only this set: rollback must restore
// neither files the commit never touched nor an independent writer's successful
// update that landed after the snapshot. Companion files a writer always
// replaces together (minutes.json/minutes.md, photos.json/photos.md,
// artifacts.json/artifacts.md, recap.json/recap.md on delete) are listed as a
// pair. The caller holds recMu and has resolved coreChanged.
func kbdocCommitTouchedFiles(c kbdoc.Commit, coreChanged bool) []string {
	seen := map[string]struct{}{}
	add := func(name string) { seen[name] = struct{}{} }

	// The core meta/segments/transcript triple is written as one unit by
	// commitRecording whenever the core changed or the domain is created.
	if coreChanged {
		add("meta.json")
		add("segments.json")
		add("transcript.md")
	}
	for _, p := range c.Docs {
		switch p.Kind {
		case kbdoc.DocMinutes:
			add("minutes.json")
			add("minutes.md")
		case kbdoc.DocMeeting:
			add(meetingFile)
		case kbdoc.DocTranscript:
			add("transcript.md")
		case kbdoc.DocSummary:
			add("summary.md")
		case kbdoc.DocRecap:
			// A DocRecap part writes recap.json only; recap.md is the module
			// day-recap writer's companion and is removed with the DocRecap
			// delete set below.
			add("recap.json")
		}
	}
	for _, kind := range c.DeleteDocs {
		if files, ok := kbdocDeleteFiles(kind); ok {
			for _, name := range files {
				add(name)
			}
		}
	}
	for _, b := range c.ReplaceBooks {
		switch b.Book {
		case kbdoc.BookPhotos:
			add(photosFile)
			add(photosText)
		case kbdoc.BookArtifacts:
			add(artifactsFile)
			add(artifactsText)
		case kbdoc.BookMeeting:
			add(meetingFile)
		}
	}
	// Content-addressed blobs are immutable and not journaled; only the
	// manifest that references them is.
	if len(c.Assets) > 0 {
		add(kbdocAssetManifestName)
	}
	if c.IdempotencyKey != "" {
		add(kbdocIdempotencyFile)
	}

	files := make([]string, 0, len(seen))
	for name := range seen {
		files = append(files, name)
	}
	sort.Strings(files)
	return files
}

// kbdocCommitUndo is the durable before-image set for one KBDoc commit group.
// A nil Files value means the file did not exist before the commit.
type kbdocCommitUndo struct {
	Version int               `json:"version"`
	ID      string            `json:"id"`
	Files   map[string][]byte `json:"files"`
}

// kbdocCommitGroup is the in-process handle to a journaled commit group.
type kbdocCommitGroup struct {
	st   *Store
	rid  string
	undo kbdocCommitUndo
}

// beginKBDocCommitGroup snapshots exactly files and durably writes the undo
// journal before the first mutation. The caller holds recMu; the snapshot and
// journal write take recFilesMu to serialize against every other file writer.
// An empty file set means the commit mutates nothing: no journal is written and
// rollback/finish are no-ops (an empty journal would fail recovery's shape
// check).
func beginKBDocCommitGroup(st *Store, rid string, files []string) (*kbdocCommitGroup, error) {
	g := &kbdocCommitGroup{
		st:   st,
		rid:  rid,
		undo: kbdocCommitUndo{Version: 1, ID: rid, Files: map[string][]byte{}},
	}
	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()
	for _, name := range files {
		raw, err := os.ReadFile(st.path(KindRecording, rid, name))
		if err != nil {
			if os.IsNotExist(err) {
				g.undo.Files[name] = nil
				continue
			}
			return nil, err
		}
		g.undo.Files[name] = raw
	}
	if len(g.undo.Files) == 0 {
		return g, nil
	}
	raw, err := json.Marshal(&g.undo)
	if err != nil {
		return nil, err
	}
	if err := archiveWrite(st.path(KindRecording, rid, kbdocCommitJournalFile), append(raw, '\n')); err != nil {
		return nil, err
	}
	return g, nil
}

// rollback restores every journaled file to its before-image. Recovery uses
// archiveWrite (or the test-only kbdocRollbackWrite seam) and bypasses candidate
// fault injection, matching recoverRecordingLocked. The caller holds recMu;
// meeting writers serialize on meetMu, which the caller ensures is held or
// re-taken around the call. The journal is removed only when every restore
// succeeded: on a restore failure it stays on disk as the sole recovery
// voucher for a later reopen or commit.
func (g *kbdocCommitGroup) rollback() error {
	st := g.st
	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()
	write := st.kbdocRollbackWrite
	if write == nil {
		write = archiveWrite
	}
	var rollbackErr error
	for name, raw := range g.undo.Files {
		path := st.path(KindRecording, g.rid, name)
		if raw == nil {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				rollbackErr = errors.Join(rollbackErr, err)
			}
			continue
		}
		if err := write(path, raw); err != nil {
			rollbackErr = errors.Join(rollbackErr, err)
		}
	}
	if rollbackErr == nil {
		if err := os.Remove(st.path(KindRecording, g.rid, kbdocCommitJournalFile)); err != nil && !os.IsNotExist(err) {
			rollbackErr = errors.Join(rollbackErr, err)
		}
	}
	syncRecordingDir(st.path(KindRecording, g.rid))
	return rollbackErr
}

// finish removes the journal once every group write is durable. Removing the
// journal under recFilesMu is the group's atomic commit point for concurrent
// readers, exactly as for the core triple journal.
func (g *kbdocCommitGroup) finish() error {
	g.st.recFilesMu.Lock()
	defer g.st.recFilesMu.Unlock()
	if err := os.Remove(g.st.path(KindRecording, g.rid, kbdocCommitJournalFile)); err != nil && !os.IsNotExist(err) {
		return err
	}
	syncRecordingDir(g.st.path(KindRecording, g.rid))
	return nil
}

// readKBDocCommitUndo returns an active or retained KBDoc commit-group journal
// so readers overlay its before-images while a group commit is in flight or
// awaiting recovery after a failed rollback. The caller holds recFilesMu.
func (s *Store) readKBDocCommitUndo(id string) (*kbdocCommitUndo, error) {
	var undo kbdocCommitUndo
	ok, err := readJSON(s.path(KindRecording, id, kbdocCommitJournalFile), &undo)
	if err != nil || !ok {
		return nil, err
	}
	if undo.Version != 1 || undo.ID != id || len(undo.Files) == 0 {
		return nil, fmt.Errorf("invalid kbdoc commit recovery for %s", id)
	}
	return &undo, nil
}

// recoverKBDocGroupLocked restores a leftover KBDoc group journal. The caller
// holds recFilesMu (Store open recovery does for the whole loop).
func (s *Store) recoverKBDocGroupLocked(id string) error {
	journalPath := s.path(KindRecording, id, kbdocCommitJournalFile)
	var undo kbdocCommitUndo
	ok, err := readJSON(journalPath, &undo)
	if err != nil || !ok {
		return err
	}
	if undo.Version != 1 || undo.ID != id || len(undo.Files) == 0 {
		return fmt.Errorf("invalid kbdoc commit recovery for %s", id)
	}
	for name, raw := range undo.Files {
		path := s.path(KindRecording, id, name)
		if raw == nil {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		if err := archiveWrite(path, raw); err != nil {
			return err
		}
	}
	if err := os.Remove(journalPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	syncRecordingDir(s.path(KindRecording, id))
	return nil
}

// recoverKBDocGroup is the lock-taking entry used at the start of a commit.
func (s *Store) recoverKBDocGroup(id string) error {
	s.recFilesMu.Lock()
	defer s.recFilesMu.Unlock()
	return s.recoverKBDocGroupLocked(id)
}

// kbdocDeleteFiles returns the canonical file set deleting a document kind
// removes. The core triple and the CAS-managed meeting book are not deletable
// through a commit: their revisions and the undo journal define the record.
func kbdocDeleteFiles(kind kbdoc.DocKind) ([]string, bool) {
	switch kind {
	case kbdoc.DocSummary:
		return []string{"summary.md"}, true
	case kbdoc.DocMinutes:
		// putExtensionMinutes writes the json+md pair together.
		return []string{"minutes.json", "minutes.md"}, true
	case kbdoc.DocRecap:
		// The day-recap writer produces recap.json and the searchable recap.md
		// pair; deleting only the JSON would leave the Markdown discoverable.
		// summary.md is a separate user-facing document and is never touched.
		return []string{"recap.json", "recap.md"}, true
	default:
		return nil, false
	}
}

// --- idempotency ------------------------------------------------------------

type kbdocIdempotencyRecord struct {
	KeySHA  string              `json:"key_sha"`
	Digest  string              `json:"digest"`
	Receipt kbdoc.CommitReceipt `json:"receipt"`
	At      string              `json:"at"`
}

type kbdocIdempotencyLog struct {
	Version int                      `json:"version"`
	Entries []kbdocIdempotencyRecord `json:"entries"`
}

// kbdocIdempotencyKeyHash never puts the client key (arbitrary bytes up to
// MaxIdempotencyKeyLen) on disk; the sha256 hex is a safe single segment.
func kbdocIdempotencyKeyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// kbdocCommitDigest canonicalizes the request the way the Core decoded it.
// Commit contains no map or clock fields, so a struct marshal is stable.
func kbdocCommitDigest(c kbdoc.Commit) (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// loadKBDocIdempotency reads the log; a missing file is an empty log. The
// caller holds recFilesMu (read or write).
func loadKBDocIdempotency(st *Store, rid string) (kbdocIdempotencyLog, error) {
	log := kbdocIdempotencyLog{Version: 1}
	raw, err := os.ReadFile(st.path(KindRecording, rid, kbdocIdempotencyFile))
	if err != nil {
		if os.IsNotExist(err) {
			return log, nil
		}
		return log, err
	}
	if err := json.Unmarshal(raw, &log); err != nil {
		return kbdocIdempotencyLog{}, err
	}
	if log.Version != 1 {
		return kbdocIdempotencyLog{}, fmt.Errorf("unsupported kbdoc idempotency log version for %s", rid)
	}
	return log, nil
}

// findKBDocIdempotent returns the stored receipt for a key hash. The caller
// holds recMu; the file read takes recFilesMu.RLock.
func (k *KBDoc) findKBDocIdempotent(rid, keyHash string) (kbdoc.CommitReceipt, string, bool, error) {
	st := k.e.Store
	st.recFilesMu.RLock()
	defer st.recFilesMu.RUnlock()
	log, err := loadKBDocIdempotency(st, rid)
	if err != nil {
		return kbdoc.CommitReceipt{}, "", false, err
	}
	for _, rec := range log.Entries {
		if rec.KeySHA == keyHash {
			return rec.Receipt, rec.Digest, true, nil
		}
	}
	return kbdoc.CommitReceipt{}, "", false, nil
}

// appendKBDocIdempotent durably records one receipt in the bounded log. It is
// called inside the journaled group after all data writes succeed.
func (k *KBDoc) appendKBDocIdempotent(rid, keyHash, digest string, receipt kbdoc.CommitReceipt) error {
	st := k.e.Store
	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()
	log, err := loadKBDocIdempotency(st, rid)
	if err != nil {
		return err
	}
	// A replay that raced past the earlier check (recMu serializes commits, so
	// this is defensive) keeps the first record.
	for _, rec := range log.Entries {
		if rec.KeySHA == keyHash {
			return nil
		}
	}
	log.Entries = append(log.Entries, kbdocIdempotencyRecord{
		KeySHA:  keyHash,
		Digest:  digest,
		Receipt: receipt,
		At:      receipt.CommittedAt.UTC().Format(time.RFC3339Nano),
	})
	if len(log.Entries) > kbdocIdempotencyLimit {
		log.Entries = log.Entries[len(log.Entries)-kbdocIdempotencyLimit:]
	}
	raw, err := json.MarshalIndent(log, "", "  ")
	if err != nil {
		return err
	}
	// Honor the Store fault seam like the other group writes so failure
	// injection can land after every data part and still exercise rollback.
	write := st.recordingWrite
	if write == nil {
		write = func(path string, data []byte) error { return writeRecordingFile(path, data) }
	}
	return write(st.path(KindRecording, rid, kbdocIdempotencyFile), append(raw, '\n'))
}
