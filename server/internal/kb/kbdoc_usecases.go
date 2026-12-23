package kb

// Coarse-grained knowledge-base use cases over the existing recording store
// (Wave B2-2, issue #34719; contract sdk/go/kbdoc, spec S1.1/S1.2/S1.5).
//
// KBDoc is the domain-neutral entry point the future recording extension's
// kbport.Store adapter will call. It is deliberately a thin orchestration over
// the primitives the phone upload and the recording writers already use:
// commitRecording with its undo journal, the recMu -> meetMu -> recFilesMu ->
// metaMu lock order, putPhotosLocked/putArtifactsLocked, the meeting diff and
// revision bump, and the Notify/Index/MeetingChanged/PurgeSearch side effects.
// It adds no second lock, transaction or path namespace. Every id crosses as a
// strong kbdoc type and every failure is mapped to a kbdoc error code.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// kbdocMaxBookBytes bounds one whole-book replacement in process. The real
// books are far smaller (at most MaxPhotos/MaxArtifacts entries with bounded
// text); the ceiling only keeps a malformed or hostile patch bounded.
const kbdocMaxBookBytes = 8 << 20

// KBDoc is the coarse kbdoc use-case surface bound to one Engine.
type KBDoc struct{ e *Engine }

// KBDoc returns the coarse document use cases over this engine's store.
func (e *Engine) KBDoc() *KBDoc { return &KBDoc{e: e} }

func kbdocInvalid(field, msg string) error {
	return &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: field, Message: msg}
}
func kbdocNotFound(field, msg string) error {
	return &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: field, Message: msg}
}
func kbdocConflict(field, msg string) error {
	return &kbdoc.Error{Code: kbdoc.CodeConflict, Field: field, Message: msg}
}
func kbdocUnavailable(msg string) error {
	return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: msg}
}
func kbdocStoreError(err error) error {
	return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: err.Error()}
}

// domainID validates the logical id and maps it to the store's segment key.
// kbdoc ids are already single unreserved segments; SafeID only guards the
// rare token (such as "...") that the filesystem segment rules would empty.
func (k *KBDoc) domainID(id kbdoc.DomainID) (string, error) {
	if err := kbdoc.ValidateDomainID(id); err != nil {
		return "", err
	}
	rid := string(id)
	if SafeID(rid) == "" {
		return "", kbdocInvalid("domain_id", "is not a usable store segment")
	}
	return rid, nil
}

// requireDomain resolves an existing, non-deleted domain record.
func (k *KBDoc) requireDomain(id kbdoc.DomainID) (string, *Recording, error) {
	rid, err := k.domainID(id)
	if err != nil {
		return "", nil, err
	}
	st := k.e.Store
	if _, gone := st.tombstones()[rid]; gone {
		return rid, nil, kbdocLegacyFailure(ErrRecordingDeleted)
	}
	r, ok := st.Recording(rid)
	if !ok {
		return rid, nil, kbdocNotFound("domain_id", "no such domain")
	}
	return rid, r, nil
}

// readSelectiveMetaLocked confirms rid is an existing domain by reading its
// meta.json (journal-aware) under an already-held recFilesMu read lock, never
// loading meeting.json or any other book/asset manifest. ReadPart and ReadBook
// call this inside the same recFilesMu.RLock as their file read so domain
// metadata, revision, and file content come from one point-in-time snapshot.
func (k *KBDoc) readSelectiveMetaLocked(rid string) (*Recording, []byte, error) {
	metaRaw, err := k.e.Store.recordingReadLocked(rid, "meta.json")
	if err != nil {
		return nil, nil, kbdocStoreError(err)
	}
	if metaRaw == nil {
		return nil, nil, kbdocNotFound("domain_id", "no such domain")
	}
	var r Recording
	if err := json.Unmarshal(metaRaw, &r); err != nil {
		return nil, nil, kbdocNotFound("domain_id", "no such domain")
	}
	return &r, metaRaw, nil
}

// --- CommitDomain -----------------------------------------------------------

// CommitDomain is the single atomic multi-part write entry point. The whole
// commit group (the core meta/segments/transcript triple, auxiliary documents,
// minutes pair, books, asset manifest and idempotency log) is journaled before
// any mutation: a failure rolls every file back to its before-image and a crash
// is recovered at Store open. An IdempotencyKey replays the original receipt
// for the identical request; a reused key with a different digest conflicts.
// The caller holds no lock.
//
// commitInput is the in-process commit envelope. Embedding the public
// kbdoc.Commit keeps its JSON and SDK contract unchanged; Aux contains only
// host-private document kinds that the public commit cannot name.
type commitInput struct {
	kbdoc.Commit
	Aux []AuxChange
}

// CommitDomain is the public commit entry point with no auxiliary changes.
func (k *KBDoc) CommitDomain(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	return k.commitDomain(ctx, commitInput{Commit: c})
}

// CommitWithAux commits c and controlled auxiliary documents in one journaled
// group. The caller holds no lock. This is the host meetingbook integration
// point for writing meeting.json and speaker_turns.json atomically.
func (k *KBDoc) CommitWithAux(ctx context.Context, c kbdoc.Commit, aux []AuxChange) (receipt kbdoc.CommitReceipt, err error) {
	return k.commitDomain(ctx, commitInput{Commit: c, Aux: aux})
}

func (k *KBDoc) commitDomain(ctx context.Context, in commitInput) (receipt kbdoc.CommitReceipt, err error) {
	c := in.Commit
	aux, err := normalizeAuxChanges(in.Aux)
	if err != nil {
		return kbdoc.CommitReceipt{}, err
	}
	if err := ctx.Err(); err != nil {
		return kbdoc.CommitReceipt{}, err
	}
	if err := kbdoc.ValidateCommit(c); err != nil {
		return kbdoc.CommitReceipt{}, err
	}
	rid, err := k.domainID(c.DomainID)
	if err != nil {
		return kbdoc.CommitReceipt{}, err
	}
	st := k.e.Store
	if st.ReadOnly() {
		return kbdoc.CommitReceipt{}, kbdocUnavailable("knowledge base is read-only")
	}

	now := k.e.now()
	var (
		keyHash string
		digest  string
	)
	if c.IdempotencyKey != "" {
		digest, err = kbdocCommitDigest(c)
		if err != nil || len(aux) > 0 {
			// Aux bytes are part of the request fingerprint even though the
			// public kbdoc.Commit type intentionally does not carry them.
			digest, err = kbdocCommitInputDigest(c, aux)
		}
		if err != nil {
			return kbdoc.CommitReceipt{}, kbdocInvalid("idempotency_key", "request could not be fingerprinted")
		}
		keyHash = kbdocIdempotencyKeyHash(c.IdempotencyKey)
	}

	// recMu is the top read-compare-write lock for a recording commit; the
	// commit and the book/meeting helpers take the lower locks in order.
	st.recMu.Lock()
	defer st.recMu.Unlock()

	// Recover a commit group a crashed process left behind before resolving
	// the record. A healthy store has no journal and this is a cheap stat.
	if err := st.recoverKBDocGroup(rid); err != nil {
		return kbdoc.CommitReceipt{}, kbdocStoreError(err)
	}

	if _, gone := st.tombstones()[rid]; gone {
		return kbdoc.CommitReceipt{}, kbdocLegacyFailure(ErrRecordingDeleted)
	}
	existing, exists := st.Recording(rid)

	// Idempotent replay is checked before the BaseRevision CAS: a retried
	// commit carries the original base, which the first successful commit has
	// already advanced past. The identical request returns the same receipt; a
	// different request under the same key conflicts.
	if keyHash != "" {
		stored, storedDigest, found, idErr := k.findKBDocIdempotent(rid, keyHash)
		if idErr != nil {
			return kbdoc.CommitReceipt{}, kbdocStoreError(idErr)
		}
		if found {
			if storedDigest != digest {
				return kbdoc.CommitReceipt{}, kbdocConflict("idempotency_key", "idempotency key was already used with a different commit")
			}
			return stored, nil
		}
	}

	// BaseRevision is the record revision the caller based the commit on;
	// zero means create-only, as the DTO states.
	switch {
	case c.BaseRevision == 0 && exists:
		return kbdoc.CommitReceipt{}, kbdocConflict("base_revision", "base revision 0 requires a new domain")
	case c.BaseRevision > 0 && (!exists || existing.Revision != c.BaseRevision):
		return kbdoc.CommitReceipt{}, kbdocConflict("base_revision", "domain revision does not match the base")
	}
	create := !exists

	var (
		segs         []RecordingSegment
		haveSegments bool
		core         *Recording
		coreChanged  bool
	)
	for _, p := range c.Docs {
		switch p.Kind {
		case kbdoc.DocMeta:
			var m Recording
			if err := json.Unmarshal(p.Content, &m); err != nil {
				return kbdoc.CommitReceipt{}, kbdocInvalid("docs", "meta is not valid recording JSON")
			}
			m.ID = recordingwire.ID(rid)
			core, coreChanged = &m, true
		case kbdoc.DocSegments:
			haveSegments = true
			if err := json.Unmarshal(p.Content, &segs); err != nil {
				return kbdoc.CommitReceipt{}, kbdocInvalid("docs", "segments are not valid JSON")
			}
			segs = normalizeKBDocSegments(segs)
		}
	}
	if core == nil {
		if create {
			core = &Recording{ID: recordingwire.ID(rid)}
		} else {
			core = existing
		}
	}
	if haveSegments {
		// A segments part replaces the transcript of record; keep the meta
		// counts consistent with the commit the phone path performs.
		core.Segments = len(segs)
		core.Chars = recordingwire.RecordChars(segs)
		coreChanged = true
	} else if exists {
		// A meta-only commit must not blank the stored segments.json when the
		// journaled triple is rewritten.
		if raw, err := st.recordingRead(rid, "segments.json"); err == nil && raw != nil {
			_ = json.Unmarshal(raw, &segs)
		}
	}
	if core.StartedAt.IsZero() {
		core.StartedAt = now
	}
	core.Updated = now
	// A create must always persist meta.json: the store recognizes a domain by
	// that file, and an asset/book-only first commit still has to leave a
	// resolvable, listable domain. Without this the auxiliary writes land in a
	// directory that Recording/List cannot see (an unreachable ghost).
	if create {
		coreChanged = true
	}

	// A commit that touches meeting holds meetMu from the CAS precheck through
	// the meeting apply. Otherwise a plain meetingUpdateLocked writer (which
	// takes meetMu but not recMu) could land between the preflight read and the
	// apply: the core record would already be durable while the meeting CAS then
	// conflicts, leaving a half commit. Holding meetMu here closes that window;
	// the lock order stays recMu -> meetMu -> recFilesMu -> metaMu, and none of
	// commitRecording/putExtensionMinutes/writeDomainPart/apply*Book/putAsset
	// take meetMu, so there is no re-entry deadlock.
	meetHeld := false
	if commitTouchesMeeting(c) {
		st.meetMu.Lock()
		meetHeld = true
		defer func() {
			if meetHeld {
				st.meetMu.Unlock()
			}
		}()
	}

	// Validate and CAS-check every auxiliary part, book and asset before the
	// core record is persisted. Any failure here leaves zero disk state, so a
	// create-only (base_revision == 0) retry runs unchanged instead of hitting
	// the create conflict after a half-written domain.
	if err := k.preflightCommit(c, rid, create); err != nil {
		return kbdoc.CommitReceipt{}, err
	}

	// From here on every mutation is covered by the group journal: any error
	// rolls the whole commit back to the pre-commit snapshot. The journal is
	// removed only after the idempotency record and every file are durable.
	group, err := beginKBDocCommitGroupWithAux(st, rid, kbdocCommitTouchedFilesWithAux(c, coreChanged, aux), aux)
	if err != nil {
		var docErr *kbdoc.Error
		if errors.As(err, &docErr) {
			return kbdoc.CommitReceipt{}, err
		}
		return kbdoc.CommitReceipt{}, kbdocStoreError(err)
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		// The meeting file is restored under meetMu when the commit released it
		// early (before assets), so a meetMu-only meeting writer cannot race the
		// restore. When the commit still holds meetMu the deferred unlock below
		// runs after this rollback defer (LIFO).
		if !meetHeld {
			// A commit that does not touch meeting never took meetMu; take it
			// here so the meeting.json restore cannot race a meetMu-only writer.
			// When meetHeld is true we already hold meetMu and the unlock defer
			// registered above runs after this rollback defer (LIFO).
			st.meetMu.Lock()
			defer st.meetMu.Unlock()
		}
		if rbErr := group.rollback(); rbErr != nil {
			err = errors.Join(err, fmt.Errorf("kbdoc commit group rollback: %w", rbErr))
		}
	}()

	if coreChanged {
		if create {
			core.Revision = 1
		} else {
			core.Revision = existing.Revision + 1
		}
		if err := st.commitRecording(core, segs); err != nil {
			return kbdoc.CommitReceipt{}, mapKBDocCommitError(err)
		}
	}

	changed := coreChanged
	var meetingParts []string

	// Controlled host-only documents join the same journaled group. Apply the
	// speaker timeline before meeting.json, matching the legacy import's order.
	auxSpeakers := false
	if len(aux) > 0 {
		auxSpeakers, err = k.applyAuxChanges(rid, aux)
		if err != nil {
			return kbdoc.CommitReceipt{}, err
		}
		changed = true
	}

	// Auxiliary whole-document parts. These are the same files the existing
	// writers produce; minutes keeps its json+md pair through the Core helper.
	for _, p := range c.Docs {
		switch p.Kind {
		case kbdoc.DocMeta, kbdoc.DocSegments:
			continue
		case kbdoc.DocMinutes:
			m, err := parseMinutesPatch(p.Content)
			if err != nil {
				return kbdoc.CommitReceipt{}, err
			}
			if err := st.putExtensionMinutes(rid, &m); err != nil {
				return kbdoc.CommitReceipt{}, kbdocStoreError(err)
			}
			changed = true
		case kbdoc.DocMeeting:
			// The meeting book has its own scalar CAS (the monotonic sum of
			// its part revisions); a meeting-only commit does not advance the
			// record revision, so the part revision must be enforced here.
			// meetMu is already held for the whole commit when a meeting part
			// is present; use the locked apply to avoid re-entering it.
			_, parts, err := k.replaceMeetingLocked(rid, p.Content, p.Revision)
			if err != nil {
				return kbdoc.CommitReceipt{}, err
			}
			meetingParts = append(meetingParts, parts...)
			changed = true
		case kbdoc.DocTranscript:
			if err := k.writeDomainPart(rid, "transcript.md", p.Content); err != nil {
				return kbdoc.CommitReceipt{}, err
			}
			changed = true
		case kbdoc.DocSummary:
			if err := k.writeDomainPart(rid, "summary.md", p.Content); err != nil {
				return kbdoc.CommitReceipt{}, err
			}
			changed = true
		case kbdoc.DocRecap:
			if err := k.writeDomainPart(rid, recordingwire.RecapFile, p.Content); err != nil {
				return kbdoc.CommitReceipt{}, err
			}
			changed = true
		}
	}

	// Whole-part deletions are part of the same journaled group. Removing an
	// absent file is a no-op, matching the legacy writer's os.Remove semantics.
	deletedAny := false
	for _, kind := range c.DeleteDocs {
		files, ok := kbdocDeleteFiles(kind)
		if !ok {
			return kbdoc.CommitReceipt{}, kbdocInvalid("delete_docs", "kind "+string(kind)+" cannot be deleted through a commit")
		}
		for _, name := range files {
			removed, err := k.deleteDomainPart(rid, name)
			if err != nil {
				return kbdoc.CommitReceipt{}, err
			}
			if removed {
				deletedAny = true
			}
			changed = true
		}
	}

	// CAS books are applied with the same scalar revisions the books store.
	bookParts := []string{}
	for _, b := range c.ReplaceBooks {
		var (
			newRev int64
			parts  []string
			err    error
		)
		if b.Book == kbdoc.BookMeeting {
			// meetMu is held for the whole commit; apply without re-locking.
			newRev, parts, err = k.replaceMeetingLocked(rid, b.Data, b.Revision)
		} else {
			newRev, parts, err = k.applyBookPatch(rid, core.StartedAt, b)
		}
		if err != nil {
			return kbdoc.CommitReceipt{}, err
		}
		_ = newRev
		if b.Book == kbdoc.BookPhotos {
			bookParts = append(bookParts, PartPhotos)
		} else if b.Book == kbdoc.BookArtifacts {
			bookParts = append(bookParts, PartArtifacts)
		} else {
			meetingParts = append(meetingParts, parts...)
		}
		changed = true
	}

	// meetMu stays held through the asset writes, the idempotency record and the
	// journal removal: every failure before the commit point then rolls
	// meeting.json back while holding meetMu, so a meetMu-only meeting writer
	// cannot land between the apply and the restore and be clobbered. The lock
	// order recMu -> meetMu -> recFilesMu is what putAsset and the idempotency
	// append take below.

	// Bounded assets.
	refs := make([]kbdoc.AssetRef, 0, len(c.Assets))
	for _, a := range c.Assets {
		ref, err := k.putAsset(ctx, rid, a)
		if err != nil {
			return kbdoc.CommitReceipt{}, err
		}
		refs = append(refs, ref)
		changed = true
	}

	rev := int64(0)
	if existing != nil {
		rev = existing.Revision
	}
	if coreChanged {
		rev = core.Revision
	}
	receipt = kbdoc.CommitReceipt{
		DomainID:    c.DomainID,
		Revision:    rev,
		Created:     create,
		Unchanged:   !changed,
		Assets:      refs,
		CommittedAt: now,
	}

	// Persist the idempotency record inside the group before the journal is
	// removed, so a lost response retried after a durable commit replays this
	// exact receipt instead of re-running the CAS.
	if keyHash != "" {
		if err := k.appendKBDocIdempotent(rid, keyHash, digest, receipt); err != nil {
			return kbdoc.CommitReceipt{}, kbdocStoreError(err)
		}
	}

	// Removing the journal is the commit point: every file and the idempotency
	// record are durable by now.
	if err := group.finish(); err != nil {
		return kbdoc.CommitReceipt{}, kbdocStoreError(err)
	}
	committed = true

	// The commit is durable; release meetMu before the side-effect callbacks so
	// a MeetingChanged/Notify listener can take the store locks without
	// re-entering meetMu. The deferred unlock is now a no-op.
	if meetHeld {
		st.meetMu.Unlock()
		meetHeld = false
	}

	// Commit side effects, the same ones the phone/extension commits fire.
	if coreChanged {
		st.notify(KindRecording, rid, string(recordingwire.ChangeMetadata))
		st.notify(KindRecording, rid, string(recordingwire.ChangeMessages))
		k.e.index(KindRecording, rid, core.Name, core.Tagging, core.OneLine, core.StartedAt)
		st.SearchIndexPurge()
	} else if deletedAny {
		// A delete-only commit does not bump the core revision, so the block
		// above does not run; stale search entries for the removed document
		// still have to be purged rather than lingering until periodic cleanup.
		st.SearchIndexPurge()
	}
	if len(bookParts) > 0 {
		k.e.meetingChanged(rid, bookParts)
	}
	if len(meetingParts) > 0 {
		k.e.meetingChanged(rid, meetingParts)
	}
	if auxSpeakers {
		k.e.meetingChanged(rid, []string{PartSpeakers})
		st.notify(KindRecording, rid, "summary")
	}
	return receipt, nil
}

// writeDomainPart durably writes one whole document file under the domain with
// the files lock. It is used for the non-journaled auxiliary documents. The
// store's recordingWrite fault seam (when set) replaces the durable write so
// commit-group failure injection can target an auxiliary part; production is
// the atomic writeRecordingFile.
func (k *KBDoc) writeDomainPart(rid, name string, content []byte) error {
	st := k.e.Store
	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()
	if _, gone := st.tombstones()[rid]; gone {
		return kbdocLegacyFailure(ErrRecordingDeleted)
	}
	path := st.path(KindRecording, rid, name)
	var err error
	if st.recordingWrite != nil {
		err = st.recordingWrite(path, content)
	} else {
		err = writeRecordingFile(path, content)
	}
	if err != nil {
		return kbdocStoreError(err)
	}
	return nil
}

// deleteDomainPart removes one auxiliary part file under the files lock. A
// missing file is success with removed=false: deletion is idempotent and the
// commit group journal restores it if a later write fails. The bool reports
// whether an existing file was actually removed, so a delete-only commit can
// purge the search index only when something really disappeared.
func (k *KBDoc) deleteDomainPart(rid, name string) (bool, error) {
	st := k.e.Store
	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()
	if _, gone := st.tombstones()[rid]; gone {
		return false, kbdocLegacyFailure(ErrRecordingDeleted)
	}
	if err := os.Remove(st.path(KindRecording, rid, name)); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, kbdocStoreError(err)
	}
	return true, nil
}

func mapKBDocCommitError(err error) error {
	switch {
	case errors.Is(err, ErrReadOnly):
		return kbdocUnavailable("knowledge base is read-only")
	case errors.Is(err, ErrRecordingDeleted):
		return kbdocLegacyFailure(ErrRecordingDeleted)
	default:
		return kbdocStoreError(err)
	}
}

// --- UpdateBook -------------------------------------------------------------

// UpdateBook replaces one structured book as a whole under CAS. Photos and
// artifacts carry a scalar Rev; the meeting book's version is the monotonic
// sum of its per-part revisions (every Core meeting write increments at least
// one of them), which is a valid optimistic token without changing meeting.json.
// The Core bumps the revision and emits the change notification.
func (k *KBDoc) UpdateBook(ctx context.Context, id kbdoc.DomainID, p kbdoc.BookPatch) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := kbdoc.ValidateBookPatch(p); err != nil {
		return 0, err
	}
	rid, r, err := k.requireDomain(id)
	if err != nil {
		return 0, err
	}
	st := k.e.Store
	// Serialize the read-CAS-write against CommitDomain's snapshot/rollback
	// group and the legacy recording writers on the canonical
	// recMu -> meetMu -> recFilesMu order. The internal apply helpers take the
	// lower locks only; recMu is not re-taken here (CommitDomain calls them
	// directly while already holding it).
	st.recMu.Lock()
	newRev, parts, err := k.applyBookPatch(rid, r.StartedAt, p)
	st.recMu.Unlock()
	if err != nil {
		return 0, err
	}
	// Callbacks run after recMu is released so a listener can re-enter the
	// store locks without self-deadlocking.
	switch p.Book {
	case kbdoc.BookPhotos:
		st.notify(KindRecording, rid, string(recordingwire.ChangeMetadata))
		k.e.meetingChanged(rid, []string{PartPhotos})
	case kbdoc.BookArtifacts:
		st.notify(KindRecording, rid, string(recordingwire.ChangeMetadata))
		k.e.meetingChanged(rid, []string{PartArtifacts})
	case kbdoc.BookMeeting:
		k.e.meetingChanged(rid, parts)
	}
	return newRev, nil
}

// applyBookPatch validates and applies one CAS book replacement. It returns the
// new book revision and, for meeting, the changed meeting parts. It does not
// emit notifications; callers do so once the locks are released.
func (k *KBDoc) applyBookPatch(rid string, start time.Time, p kbdoc.BookPatch) (int64, []string, error) {
	switch p.Book {
	case kbdoc.BookPhotos:
		rev, err := k.applyPhotosBook(rid, start, p)
		return rev, nil, err
	case kbdoc.BookArtifacts:
		rev, err := k.applyArtifactsBook(rid, start, p)
		return rev, nil, err
	case kbdoc.BookMeeting:
		return k.replaceMeeting(rid, p.Data, p.Revision)
	default:
		return 0, nil, kbdocInvalid("book", "must be one of photos, artifacts or meeting")
	}
}

func (k *KBDoc) applyPhotosBook(rid string, start time.Time, p kbdoc.BookPatch) (int64, error) {
	b, err := parsePhotosBookPatch(p.Data)
	if err != nil {
		return 0, err
	}
	st := k.e.Store
	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()
	if !st.photosHereLocked(rid) {
		return 0, kbdocNotFound("domain_id", "domain has no stored record")
	}
	current, _, err := st.readPhotosLocked(rid)
	if err != nil {
		return 0, kbdocStoreError(err)
	}
	if p.Revision != current.Rev {
		return 0, kbdocConflict("revision", fmt.Sprintf("photos book is at revision %d", current.Rev))
	}
	normalizePhotoBookNext(&b)
	b.Rev = p.Revision + 1
	if err := st.putPhotosLocked(rid, &b, start, st.Zone()); err != nil {
		if errors.Is(err, ErrReadOnly) {
			return 0, kbdocUnavailable("knowledge base is read-only")
		}
		return 0, kbdocStoreError(err)
	}
	return b.Rev, nil
}

func (k *KBDoc) applyArtifactsBook(rid string, start time.Time, p kbdoc.BookPatch) (int64, error) {
	b, err := parseArtifactsBookPatch(p.Data)
	if err != nil {
		return 0, err
	}
	st := k.e.Store
	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()
	if !st.photosHereLocked(rid) {
		return 0, kbdocNotFound("domain_id", "domain has no stored record")
	}
	current, _, err := st.readArtifactsLocked(rid)
	if err != nil {
		return 0, kbdocStoreError(err)
	}
	if p.Revision != current.Rev {
		return 0, kbdocConflict("revision", fmt.Sprintf("artifacts book is at revision %d", current.Rev))
	}
	b.Next = max(b.Next, 1)
	for _, a := range b.Artifacts {
		b.Next = max(b.Next, a.N+1)
	}
	b.Rev = p.Revision + 1
	if err := st.putArtifactsLocked(rid, &b, start, st.Zone()); err != nil {
		if errors.Is(err, ErrReadOnly) {
			return 0, kbdocUnavailable("knowledge base is read-only")
		}
		return 0, kbdocStoreError(err)
	}
	return b.Rev, nil
}

// kbdocMeetingOtherRev is the scalar-CAS slot for meeting changes that
// meetingParts does not enumerate: handoffs, capture, transcription timeline
// growth and lean/room bookkeeping. Those fields are authoritative meeting
// state (the apps read them with the detail), so a change still has to move the
// meetingBookRevision token and be persisted. The slot is not an event part: the
// notified parts stay exactly the real meetingParts, which may be empty.
const kbdocMeetingOtherRev = "other"

// replaceMeeting applies a whole meeting.json replacement under meetMu and the
// store's meeting diff/revision rules. expectRev is the caller's CAS base and
// must equal the current meetingBookRevision; a mismatch returns conflict.
// Every caller (UpdateBook and CommitDomain's DocMeeting part) supplies the
// real token, so a meeting-only commit can no longer skip the CAS and lose a
// concurrent update.
func (k *KBDoc) replaceMeeting(rid string, raw []byte, expectRev int64) (int64, []string, error) {
	st := k.e.Store
	st.meetMu.Lock()
	defer st.meetMu.Unlock()
	return k.replaceMeetingLocked(rid, raw, expectRev)
}

// replaceMeetingLocked is replaceMeeting with the caller holding meetMu.
// CommitDomain holds meetMu across its preflight and apply so a meeting-only
// writer that takes meetMu (meetingUpdateLocked) cannot interleave between the
// CAS check and the write and leave a core-only half commit.
func (k *KBDoc) replaceMeetingLocked(rid string, raw []byte, expectRev int64) (int64, []string, error) {
	incoming, err := parseMeetingPatch(raw)
	if err != nil {
		return 0, nil, err
	}
	st := k.e.Store
	if _, gone := st.tombstones()[rid]; gone {
		return 0, nil, kbdocLegacyFailure(ErrRecordingDeleted)
	}
	// Read raw disk meta.json and meeting.json rather than Store.Recording so a
	// multi-step CommitDomain sees its own just-created domain and earlier meeting
	// patches while .kbdoc-commit-undo.json shields external readers.
	st.recFilesMu.RLock()
	metaRaw, metaErr := os.ReadFile(st.path(KindRecording, rid, "meta.json"))
	var rec Recording
	if metaErr != nil || json.Unmarshal(metaRaw, &rec) != nil {
		st.recFilesMu.RUnlock()
		return 0, nil, kbdocNotFound("domain_id", "no such domain")
	}
	conv, merr := st.readMeeting(rid)
	st.recFilesMu.RUnlock()
	if merr != nil {
		conv = &Meeting{Room: &MeetingRoom{State: RoomNone}}
	}
	var before Meeting
	if conv != nil {
		before = conv.Clone()
	}
	current := meetingBookRevision(before)
	m, newRev, parts, changed, err := planMeetingReplacement(before, incoming, expectRev)
	if err != nil {
		return current, nil, err
	}
	// changed is false only for a byte-identical meeting; then there is nothing
	// to persist and the token is unchanged. Every real change, including one
	// whose diff produces no event part (handoffs/capture/...), must be written.
	if !changed {
		return newRev, nil, nil
	}
	if ok, err := st.putMeeting(rid, &m); err != nil {
		return current, nil, kbdocStoreError(err)
	} else if !ok {
		return current, nil, kbdocNotFound("domain_id", "domain has no stored record")
	}
	return newRev, parts, nil
}

// planMeetingReplacement is the side-effect-free meeting CAS and diff step: it
// checks the caller's base revision, carries the stored part-revision vector
// forward (the Core owns monotonic revisions) and computes the bumped meeting
// plus the changed parts. replaceMeeting and CommitDomain's preflight share it,
// so the pre-write check and the locked apply cannot drift. changed is false
// only when before and the carried-revision incoming meeting are identical.
func planMeetingReplacement(before, incoming Meeting, expectRev int64) (Meeting, int64, []string, bool, error) {
	current := meetingBookRevision(before)
	if expectRev != current {
		return before, current, nil, false, kbdocConflict("revision", fmt.Sprintf("meeting book is at revision %d", current))
	}
	m := incoming
	m.Revs = before.Revs
	if meetingSame(before, m) {
		return before, current, nil, false, nil
	}
	parts := meetingParts(before, m)
	if len(parts) == 0 {
		// The change is in a field meetingParts does not track (handoffs,
		// capture, timeline-only or room bookkeeping). Bump the dedicated slot
		// so the scalar token advances exactly one while the returned event
		// parts remain the real (empty) diff.
		bumpRevs(&m, []string{kbdocMeetingOtherRev})
	} else {
		bumpRevs(&m, parts)
	}
	return m, meetingBookRevision(m), parts, true, nil
}

// parseMinutesPatch decodes one minutes document. CommitDomain's preflight and
// its apply loop share it.
func parseMinutesPatch(raw []byte) (Minutes, error) {
	var m Minutes
	if err := json.Unmarshal(raw, &m); err != nil {
		return Minutes{}, kbdocInvalid("docs", "minutes is not valid JSON")
	}
	return m, nil
}

// parseMeetingPatch bounds and decodes one whole meeting book replacement.
func parseMeetingPatch(raw []byte) (Meeting, error) {
	if len(raw) > kbdocMaxBookBytes {
		return Meeting{}, kbdocInvalid("data", "exceeds the book size limit")
	}
	var m Meeting
	if err := json.Unmarshal(raw, &m); err != nil {
		return Meeting{}, kbdocInvalid("data", "meeting book is not valid JSON")
	}
	return m, nil
}

// parsePhotosBookPatch bounds, decodes and caps one whole photos book replacement.
func parsePhotosBookPatch(raw []byte) (photoBook, error) {
	if len(raw) > kbdocMaxBookBytes {
		return photoBook{}, kbdocInvalid("data", "exceeds the book size limit")
	}
	var b photoBook
	if err := json.Unmarshal(raw, &b); err != nil {
		return photoBook{}, kbdocInvalid("data", "photos book is not valid JSON")
	}
	if len(b.Photos) > MaxPhotos {
		return photoBook{}, kbdocInvalid("data", fmt.Sprintf("at most %d photos", MaxPhotos))
	}
	return b, nil
}

// parseArtifactsBookPatch bounds, decodes and caps one whole artifacts book replacement.
func parseArtifactsBookPatch(raw []byte) (artifactBook, error) {
	if len(raw) > kbdocMaxBookBytes {
		return artifactBook{}, kbdocInvalid("data", "exceeds the book size limit")
	}
	var b artifactBook
	if err := json.Unmarshal(raw, &b); err != nil {
		return artifactBook{}, kbdocInvalid("data", "artifacts book is not valid JSON")
	}
	if len(b.Artifacts) > MaxArtifacts {
		return artifactBook{}, kbdocInvalid("data", fmt.Sprintf("at most %d artifacts", MaxArtifacts))
	}
	return b, nil
}

// preflightCommit validates and CAS-checks every auxiliary part, book and
// asset of c before CommitDomain writes the core record. It performs no writes
// (parses and locked reads only), so a failure leaves the domain untouched and
// a base_revision 0 create can be retried unchanged. The caller holds recMu;
// the locked reads follow the recMu -> meetMu -> recFilesMu lock order.
func (k *KBDoc) preflightCommit(c kbdoc.Commit, rid string, create bool) error {
	meetingParts := 0
	for _, p := range c.Docs {
		if p.Kind == kbdoc.DocMeeting {
			meetingParts++
		}
	}
	if meetingParts > 0 {
		for _, b := range c.ReplaceBooks {
			if b.Book == kbdoc.BookMeeting {
				// Two whole replacements of the same CAS resource in one commit
				// have no unambiguous ordering; reject instead of letting one
				// silently overwrite the other.
				return kbdocConflict("docs", "meeting doc part and meeting book replacement cannot be committed together")
			}
		}
	}

	// Whole-part deletions are preflighted with the same strictness as writes:
	// the kind must be one the commit group owns (the core triple and the
	// CAS meeting book are not deletable), and a part cannot be written and
	// deleted in one commit because the two operations have no unambiguous
	// order. Every rejection happens before the group journal is opened.
	writtenKinds := map[kbdoc.DocKind]bool{}
	for _, p := range c.Docs {
		writtenKinds[p.Kind] = true
	}
	for _, kind := range c.DeleteDocs {
		if _, ok := kbdocDeleteFiles(kind); !ok {
			return kbdocInvalid("delete_docs", "kind "+string(kind)+" cannot be deleted through a commit")
		}
		if writtenKinds[kind] {
			return kbdocConflict("delete_docs", "document kind "+string(kind)+" cannot be written and deleted in one commit")
		}
	}

	// Parse every JSON auxiliary part before any write.
	for _, p := range c.Docs {
		switch p.Kind {
		case kbdoc.DocMinutes:
			if _, err := parseMinutesPatch(p.Content); err != nil {
				return err
			}
		case kbdoc.DocMeeting:
			if _, err := parseMeetingPatch(p.Content); err != nil {
				return err
			}
		}
	}

	// Dry-run the meeting CAS in apply order. The token is the monotonic sum
	// of the meeting part revisions; on a create there is no meeting yet, so
	// the base is zero. DocMeeting and a BookMeeting patch are mutually
	// exclusive (rejected above); multiple parts/patches chain through the
	// same pure planner the locked apply uses, so a stale base is caught here
	// rather than after the core write.
	if meetingParts > 0 || hasMeetingBookPatch(c) {
		before, err := k.meetingBeforeCASLocked(rid, create)
		if err != nil {
			return err
		}
		planned := before
		for _, p := range c.Docs {
			if p.Kind != kbdoc.DocMeeting {
				continue
			}
			incoming, err := parseMeetingPatch(p.Content)
			if err != nil {
				return err
			}
			next, _, _, _, err := planMeetingReplacement(planned, incoming, p.Revision)
			if err != nil {
				return err
			}
			planned = next
		}
		for _, b := range c.ReplaceBooks {
			if b.Book != kbdoc.BookMeeting {
				continue
			}
			incoming, err := parseMeetingPatch(b.Data)
			if err != nil {
				return err
			}
			next, _, _, _, err := planMeetingReplacement(planned, incoming, b.Revision)
			if err != nil {
				return err
			}
			planned = next
		}
	}

	// Photos/artifacts: parse, bound and CAS-check each replacement. The apply
	// path always advances the scalar revision by exactly one, so several
	// patches of the same book in one commit chain against the simulated next
	// revision. The first read is the stored revision (zero on create).
	var photoRev, artifactRev int64
	photoInit, artifactInit := false, false
	var err error
	for _, b := range c.ReplaceBooks {
		switch b.Book {
		case kbdoc.BookPhotos:
			if _, perr := parsePhotosBookPatch(b.Data); perr != nil {
				return perr
			}
			if !photoInit {
				photoRev, err = k.photosRevisionCurrent(rid, create)
				if err != nil {
					return err
				}
				photoInit = true
			}
			if b.Revision != photoRev {
				return kbdocConflict("revision", fmt.Sprintf("photos book is at revision %d", photoRev))
			}
			photoRev++
		case kbdoc.BookArtifacts:
			if _, perr := parseArtifactsBookPatch(b.Data); perr != nil {
				return perr
			}
			if !artifactInit {
				artifactRev, err = k.artifactsRevisionCurrent(rid, create)
				if err != nil {
					return err
				}
				artifactInit = true
			}
			if b.Revision != artifactRev {
				return kbdocConflict("revision", fmt.Sprintf("artifacts book is at revision %d", artifactRev))
			}
			artifactRev++
		}
	}

	// Assets share putAsset's pure validation (id namespace, kind, MIME, size
	// and digest) so a rejected asset never reaches disk.
	for _, a := range c.Assets {
		if _, err := validateAssetPutShape(a); err != nil {
			return err
		}
	}
	return nil
}

func hasMeetingBookPatch(c kbdoc.Commit) bool {
	for _, b := range c.ReplaceBooks {
		if b.Book == kbdoc.BookMeeting {
			return true
		}
	}
	return false
}

// commitTouchesMeeting reports whether c writes the meeting book either as a
// DocMeeting part or as a BookMeeting replacement. Such a commit holds meetMu
// across its CAS preflight and apply to close the preflight/apply window.
func commitTouchesMeeting(c kbdoc.Commit) bool {
	for _, p := range c.Docs {
		if p.Kind == kbdoc.DocMeeting {
			return true
		}
	}
	return hasMeetingBookPatch(c)
}

// meetingBeforeCASLocked returns the stored meeting state for a CAS precheck.
// On a create there is no record yet and the empty meeting carries revision
// zero. The caller holds recMu and, for a commit that touches meeting,
// meetMu (so the precheck and the later locked apply cannot be split by a
// meetingUpdateLocked writer).
func (k *KBDoc) meetingBeforeCASLocked(rid string, create bool) (Meeting, error) {
	if create {
		return Meeting{}, nil
	}
	st := k.e.Store
	r, ok := st.Recording(rid)
	if !ok {
		return Meeting{}, kbdocNotFound("domain_id", "no such domain")
	}
	if r.Conv != nil {
		return r.Conv.Clone(), nil
	}
	return Meeting{}, nil
}

// photosRevisionCurrent reads the stored photos book revision for a CAS
// precheck. On a create the book does not exist and its revision is zero.
func (k *KBDoc) photosRevisionCurrent(rid string, create bool) (int64, error) {
	if create {
		return 0, nil
	}
	st := k.e.Store
	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()
	current, _, err := st.readPhotosLocked(rid)
	if err != nil {
		return 0, kbdocStoreError(err)
	}
	return current.Rev, nil
}

// artifactsRevisionCurrent reads the stored artifacts book revision for a CAS
// precheck. On a create the book does not exist and its revision is zero.
func (k *KBDoc) artifactsRevisionCurrent(rid string, create bool) (int64, error) {
	if create {
		return 0, nil
	}
	st := k.e.Store
	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()
	current, _, err := st.readArtifactsLocked(rid)
	if err != nil {
		return 0, kbdocStoreError(err)
	}
	return current.Rev, nil
}

// meetingBookRevision is the scalar CAS token for the meeting book: the sum of
// its per-part revisions. Every Core meeting replacement that changes something
// increments at least one part by one, so the sum is strictly monotonic.
func meetingBookRevision(m Meeting) int64 {
	var total int64
	for _, rev := range m.Revs {
		total += rev
	}
	return total
}

func normalizePhotoBookNext(b *photoBook) {
	b.Next = max(b.Next, 1)
	for _, p := range b.Photos {
		b.Next = max(b.Next, p.N+1)
	}
	for _, d := range b.Deleted {
		b.Next = max(b.Next, d.N+1)
	}
}

func normalizeKBDocSegments(segs []RecordingSegment) []RecordingSegment {
	out := make([]RecordingSegment, 0, len(segs))
	for _, s := range segs {
		s.Text = strings.TrimSpace(s.Text)
		if s.Text == "" {
			continue
		}
		s.N, s.Source = 0, ""
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

// --- PutAsset / GetAsset ----------------------------------------------------

// PutAsset stores one bounded asset (see kbdoc_assets.go).
func (k *KBDoc) PutAsset(ctx context.Context, id kbdoc.DomainID, a kbdoc.AssetPut) (kbdoc.AssetRef, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.AssetRef{}, err
	}
	if err := kbdoc.ValidateAssetPut(a); err != nil {
		return kbdoc.AssetRef{}, err
	}
	rid, err := k.domainID(id)
	if err != nil {
		return kbdoc.AssetRef{}, err
	}
	st := k.e.Store
	// Hold recMu across the manifest read-modify-write so PutAsset is serialized
	// with CommitDomain's group snapshot/rollback (order recMu -> recFilesMu).
	// CommitDomain calls the internal putAsset directly while holding recMu,
	// so it never re-enters this public entry.
	st.recMu.Lock()
	defer st.recMu.Unlock()
	if _, _, err := k.requireDomain(id); err != nil {
		return kbdoc.AssetRef{}, err
	}
	return k.putAsset(ctx, rid, a)
}

// GetAsset reads one bounded chunk of an asset. Reserved legacy media ids
// (photo-<n>/artifact-<n>) resolve the existing meeting attachments; every
// other id reads the kbdoc asset manifest.
func (k *KBDoc) GetAsset(ctx context.Context, id kbdoc.DomainID, assetID kbdoc.AssetID, offset, max int64) (kbdoc.AssetChunk, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.AssetChunk{}, err
	}
	if kind, n, ok := parseLegacyAssetID(assetID); ok {
		return k.getLegacyMediaAsset(ctx, id, kind, n, offset, max)
	}
	rid, err := k.domainID(id)
	if err != nil {
		return kbdoc.AssetChunk{}, err
	}
	if _, _, err := k.requireDomain(id); err != nil {
		return kbdoc.AssetChunk{}, err
	}
	return k.getAsset(ctx, rid, assetID, offset, max)
}

// --- ReadSnapshot -----------------------------------------------------------

var kbdocDocFile = map[kbdoc.DocKind]string{
	kbdoc.DocMeta:       "meta.json",
	kbdoc.DocSegments:   "segments.json",
	kbdoc.DocTranscript: "transcript.md",
	kbdoc.DocSummary:    "summary.md",
	kbdoc.DocMinutes:    "minutes.json",
	kbdoc.DocMeeting:    meetingFile,
	kbdoc.DocRecap:      recordingwire.RecapFile,
}

// ReadSnapshot aggregates the requested document parts plus the books and asset
// references of one domain. A missing part is omitted rather than an error; the
// domain itself must exist.
//
// Consistency: the whole aggregation runs under recMu and one recFilesMu.RLock
// held across every file read. CommitDomain and the legacy recording write and
// delete paths take recMu for their read-compare-write section, and every file
// replacement takes recFilesMu (write lock), so the meta revision, parts, books
// and asset manifest are all read from one point in the commit stream. The lock
// order is recMu -> meetMu -> recFilesMu -> metaMu; this reader takes only the
// recMu -> recFilesMu edge and never re-enters either lock (all reads use the
// *Locked variants), so it cannot deadlock.
func (k *KBDoc) ReadSnapshot(ctx context.Context, id kbdoc.DomainID, kinds ...kbdoc.DocKind) (kbdoc.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.Snapshot{}, err
	}
	rid, err := k.domainID(id)
	if err != nil {
		return kbdoc.Snapshot{}, err
	}
	st := k.e.Store

	seen := map[kbdoc.DocKind]bool{}
	ordered := make([]kbdoc.DocKind, 0, len(kinds))
	for _, kind := range kinds {
		if !validKBDocKind(kind) {
			return kbdoc.Snapshot{}, kbdocInvalid("kind", "unknown document kind")
		}
		if seen[kind] {
			continue
		}
		seen[kind] = true
		ordered = append(ordered, kind)
	}

	// Preserve the read-entry seam used by the paused-replacement tests.
	if st.recordingReadWait != nil {
		st.recordingReadWait()
	}

	st.recMu.Lock()
	defer st.recMu.Unlock()
	if _, gone := st.tombstones()[rid]; gone {
		return kbdoc.Snapshot{}, kbdocLegacyFailure(ErrRecordingDeleted)
	}

	st.recFilesMu.RLock()
	defer st.recFilesMu.RUnlock()

	// Meta is the revision anchor. The locked read honors the core triple
	// undo overlay, exactly like Recording's meta read.
	metaRaw, err := st.recordingReadLocked(rid, "meta.json")
	if err != nil {
		return kbdoc.Snapshot{}, kbdocStoreError(err)
	}
	if metaRaw == nil {
		return kbdoc.Snapshot{}, kbdocNotFound("domain_id", "no such domain")
	}
	var r Recording
	if err := json.Unmarshal(metaRaw, &r); err != nil {
		// A domain whose meta.json cannot be decoded is not resolvable, matching
		// Store.Recording's ok=false behavior used by the previous resolution.
		return kbdoc.Snapshot{}, kbdocNotFound("domain_id", "no such domain")
	}
	snap := kbdoc.Snapshot{DomainID: id, Revision: r.Revision, UpdatedAt: r.Updated}

	for _, kind := range ordered {
		raw, err := st.recordingReadLocked(rid, kbdocDocFile[kind])
		if err != nil {
			return kbdoc.Snapshot{}, kbdocStoreError(err)
		}
		if raw != nil {
			snap.Parts = append(snap.Parts, kbdoc.DocPart{Kind: kind, Content: raw, Revision: kbdocPartRevision(kind, raw, r.Revision)})
		}
	}
	// Every book and the asset manifest are read fail-closed: an unreadable
	// existing file must never collapse to an empty book/set that a later
	// read-modify-write could overwrite (#34719 PR-B2-5a.5, P1).
	books, err := k.readBooksLocked(rid)
	if err != nil {
		return kbdoc.Snapshot{}, kbdocStoreError(err)
	}
	snap.Books = books
	assets, err := k.listAssetRefsLocked(rid)
	if err != nil {
		return kbdoc.Snapshot{}, err
	}
	snap.Assets = assets
	return snap, nil
}

// ReadPart reads exactly one document part (for example minutes.json or
// recap.json) for one domain. It is the selective counterpart of ReadSnapshot's
// part loop: it never reads the books or the asset manifest, so a single-part
// reader does not pay for the whole-domain aggregation. A missing part or
// domain is CodeNotFound; a real read failure (permission, sharing violation,
// EISDIR, transient I/O) is CodeUnavailable and never an empty part.
func (k *KBDoc) ReadPart(ctx context.Context, id kbdoc.DomainID, kind kbdoc.DocKind) (kbdoc.DocPart, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.DocPart{}, err
	}
	if !validKBDocKind(kind) {
		return kbdoc.DocPart{}, kbdocInvalid("kind", "unknown document kind")
	}
	rid, err := k.domainID(id)
	if err != nil {
		return kbdoc.DocPart{}, err
	}
	st := k.e.Store
	if _, gone := st.tombstones()[rid]; gone {
		return kbdoc.DocPart{}, kbdocLegacyFailure(ErrRecordingDeleted)
	}
	if st.recordingReadWait != nil {
		st.recordingReadWait()
	}
	st.recFilesMu.RLock()
	defer st.recFilesMu.RUnlock()
	r, metaRaw, err := k.readSelectiveMetaLocked(rid)
	if err != nil {
		return kbdoc.DocPart{}, err
	}
	var raw []byte
	if kind == kbdoc.DocMeta {
		raw = metaRaw
	} else {
		raw, err = st.recordingReadLocked(rid, kbdocDocFile[kind])
		if err != nil {
			return kbdoc.DocPart{}, kbdocStoreError(err)
		}
	}
	if raw == nil {
		return kbdoc.DocPart{}, kbdocNotFound("part", fmt.Sprintf("%s part does not exist", kind))
	}
	return kbdoc.DocPart{Kind: kind, Content: raw, Revision: kbdocPartRevision(kind, raw, r.Revision)}, nil
}

// ReadBook reads exactly one structured book (photos, artifacts or meeting) for
// one domain. It is the selective counterpart of ReadSnapshot's book aggregation:
// under the files read lock it opens only the requested book file, never the
// other two books or the asset manifest. A missing domain or book file is
// CodeNotFound; any other read error is CodeUnavailable (fail closed). Corrupt
// JSON is not a read error: the raw bytes are returned for the caller's decoder,
// which owns the parse-error wrapping.
func (k *KBDoc) ReadBook(ctx context.Context, id kbdoc.DomainID, book kbdoc.BookName) (kbdoc.BookPatch, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.BookPatch{}, err
	}
	if !validKBDocBook(book) {
		return kbdoc.BookPatch{}, kbdocInvalid("book", "must be one of photos, artifacts or meeting")
	}
	rid, err := k.domainID(id)
	if err != nil {
		return kbdoc.BookPatch{}, err
	}
	st := k.e.Store
	if _, gone := st.tombstones()[rid]; gone {
		return kbdoc.BookPatch{}, kbdocLegacyFailure(ErrRecordingDeleted)
	}
	if st.recordingReadWait != nil {
		st.recordingReadWait()
	}
	st.recFilesMu.RLock()
	defer st.recFilesMu.RUnlock()
	if _, _, err := k.readSelectiveMetaLocked(rid); err != nil {
		return kbdoc.BookPatch{}, err
	}
	patch, err := k.readBookLocked(rid, book)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return kbdoc.BookPatch{}, kbdocNotFound("book", fmt.Sprintf("%s book does not exist", book))
		}
		return kbdoc.BookPatch{}, kbdocStoreError(err)
	}
	return patch, nil
}

// kbdocPartRevision is the CAS token a part carries in a snapshot. Most parts
// share the core record revision; the meeting part's token is the meeting
// book's monotonic revision sum, computed from the same raw bytes so content and
// token come from one read.
func kbdocPartRevision(kind kbdoc.DocKind, raw []byte, coreRev int64) int64 {
	if kind != kbdoc.DocMeeting {
		return coreRev
	}
	var m Meeting
	_ = json.Unmarshal(raw, &m)
	return meetingBookRevision(m)
}

func validKBDocKind(k kbdoc.DocKind) bool {
	switch k {
	case kbdoc.DocMeta, kbdoc.DocSegments, kbdoc.DocTranscript, kbdoc.DocSummary,
		kbdoc.DocMinutes, kbdoc.DocRecap, kbdoc.DocMeeting:
		return true
	}
	return false
}

func validKBDocBook(b kbdoc.BookName) bool {
	switch b {
	case kbdoc.BookPhotos, kbdoc.BookArtifacts, kbdoc.BookMeeting:
		return true
	}
	return false
}

// readBooksLocked returns the three structured books as whole JSON patches
// with their current CAS revisions. The caller holds recFilesMu (read or
// write). A missing book is skipped; any other read failure is returned so
// ReadSnapshot fails closed instead of silently dropping a book.
func (k *KBDoc) readBooksLocked(rid string) ([]kbdoc.BookPatch, error) {
	var books []kbdoc.BookPatch
	for _, book := range []kbdoc.BookName{kbdoc.BookPhotos, kbdoc.BookArtifacts, kbdoc.BookMeeting} {
		patch, err := k.readBookLocked(rid, book)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		books = append(books, patch)
	}
	return books, nil
}

// readBookLocked reads exactly one book file and builds its patch with its CAS
// revision. The caller holds recFilesMu (read or write). A missing file is
// returned as the underlying os.ErrNotExist so callers can skip it (readBooksLocked)
// or map it to CodeNotFound (ReadBook); every other read error is returned
// verbatim for fail-closed mapping. Corrupt JSON is not a read failure: the raw
// bytes come back and the revision degrades to the zero value, matching the
// historical snapshot behaviour where the caller's decoder reports parse errors.
func (k *KBDoc) readBookLocked(rid string, book kbdoc.BookName) (kbdoc.BookPatch, error) {
	st := k.e.Store
	var name string
	switch book {
	case kbdoc.BookPhotos:
		name = photosFile
	case kbdoc.BookArtifacts:
		name = artifactsFile
	case kbdoc.BookMeeting:
		name = meetingFile
	default:
		return kbdoc.BookPatch{}, kbdocInvalid("book", "must be one of photos, artifacts or meeting")
	}
	raw, err := st.recordingReadLocked(rid, name)
	if err != nil {
		return kbdoc.BookPatch{}, err
	}
	if raw == nil {
		return kbdoc.BookPatch{}, os.ErrNotExist
	}
	patch := kbdoc.BookPatch{Book: book, Data: raw}
	switch book {
	case kbdoc.BookPhotos:
		var b photoBook
		_ = json.Unmarshal(raw, &b)
		patch.Revision = b.Rev
	case kbdoc.BookArtifacts:
		var b artifactBook
		_ = json.Unmarshal(raw, &b)
		patch.Revision = b.Rev
	case kbdoc.BookMeeting:
		var m Meeting
		_ = json.Unmarshal(raw, &m)
		patch.Revision = meetingBookRevision(m)
	}
	return patch, nil
}

// --- List -------------------------------------------------------------------

// List pages domains newest-first with an opaque keyset cursor. Each item is a
// metadata-only snapshot (no byte-bearing parts), matching the List contract.
func (k *KBDoc) List(ctx context.Context, q kbdoc.ListQuery) (kbdoc.ListPage, error) {
	if err := ctx.Err(); err != nil {
		return kbdoc.ListPage{}, err
	}
	if err := kbdoc.ValidateListQuery(q); err != nil {
		return kbdoc.ListPage{}, err
	}
	q = q.Clamped()
	limit := q.Limit
	if limit <= 0 {
		limit = kbdoc.DefaultListLimit
	}

	var cursorTime time.Time
	var cursorID string
	if q.Cursor != "" {
		t, id, err := decodeKBDocCursor(q.Cursor)
		if err != nil {
			return kbdoc.ListPage{}, err
		}
		cursorTime, cursorID = t, id
	}

	st := k.e.Store
	gone := st.tombstones()
	recs := st.Recordings()
	items := make([]*Recording, 0, len(recs))
	for _, r := range recs {
		if _, deleted := gone[string(r.ID)]; deleted {
			continue
		}
		if q.Cursor != "" && !kbdocOlderThan(r, cursorTime, cursorID) {
			continue
		}
		items = append(items, r)
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if !a.Updated.Equal(b.Updated) {
			return a.Updated.After(b.Updated)
		}
		return string(a.ID) > string(b.ID)
	})

	page := kbdoc.ListPage{}
	count := len(items)
	if count > limit {
		count = limit
		page.More = true
	}
	for i := 0; i < count; i++ {
		r := items[i]
		page.Items = append(page.Items, kbdoc.Snapshot{
			DomainID:  kbdoc.DomainID(r.ID),
			Revision:  r.Revision,
			UpdatedAt: r.Updated,
		})
	}
	if page.More {
		last := items[limit-1]
		page.Next = encodeKBDocCursor(last.Updated, string(last.ID))
	}
	return page, nil
}

func kbdocOlderThan(r *Recording, cursorTime time.Time, cursorID string) bool {
	if r.Updated.Before(cursorTime) {
		return true
	}
	if r.Updated.Equal(cursorTime) && string(r.ID) < cursorID {
		return true
	}
	return false
}

func encodeKBDocCursor(updated time.Time, id string) string {
	raw := strconv.FormatInt(updated.UnixNano(), 10) + "|" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeKBDocCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", kbdocInvalid("cursor", "is not a valid page cursor")
	}
	s := string(raw)
	sep := strings.IndexByte(s, '|')
	if sep <= 0 || sep == len(s)-1 {
		return time.Time{}, "", kbdocInvalid("cursor", "is not a valid page cursor")
	}
	nano, err := strconv.ParseInt(s[:sep], 10, 64)
	if err != nil {
		return time.Time{}, "", kbdocInvalid("cursor", "is not a valid page cursor")
	}
	return time.Unix(0, nano).UTC(), s[sep+1:], nil
}
