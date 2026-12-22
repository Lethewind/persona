package assistant

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const agentArchivesKey = "sessions.archived"
const agentArchiveTimeout = 3 * time.Second

func withArchiveSource(ctx context.Context, src *proto.ArchiveSource) context.Context {
	return idleclose.WithArchiveSource(ctx, src)
}
func archiveSourceFrom(ctx context.Context) *proto.ArchiveSource {
	return idleclose.ArchiveSourceFrom(ctx)
}
func clientPlatformFromRequest(r *http.Request) string {
	return idleclose.ClientPlatformFromRequest(r, clip)
}
func requestArchiveSource(r *http.Request, kind proto.ArchiveSourceKind, action proto.ArchiveSourceAction) *proto.ArchiveSource {
	return idleclose.RequestArchiveSource(r, kind, action, clip)
}

// agentArchive is the root's name for the durable archive record now owned by the archiveread library; the alias keeps
// the book, its maps and the root tests' composite literals on the exact same wire type.
type agentArchive = archiveread.Record

type agentArchiveBook struct {
	once     sync.Once
	gate     chan struct{}
	snapshot archiveread.Publication
	loaded   bool
	records  map[string]agentArchive
	// Pending automatic restores survive subsequent idle snapshots if a database
	// write fails. They are retried; they are never reported as persisted success.
	pending map[string]bool
	// writes counts the record writes (saveAgentArchivesLocked), which stamp each record they change.
	writes atomic.Uint64
	// tails are the machines' archive-only rows as keys (archiveread.Tail), under the gate.
	tails map[string]archiveread.Tail
}

// archiveMark is taken before reading a list the archive is applied to (archivedSessions): the records written
// after it are newer than anything the list shows.
func (svc *Service) archiveMark() uint64 { return svc.agentArchives.writes.Load() }

// Archive mutations serialize through a cancellable gate. Readers of published
// visibility metadata do not wait for a database operation holding the gate.
func (b *agentArchiveBook) lock(ctx context.Context) error {
	b.once.Do(func() { b.gate = make(chan struct{}, 1) })
	select {
	case b.gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-b.gate
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (b *agentArchiveBook) unlock() { <-b.gate }

func (svc *Service) loadAgentArchivesLocked(ctx context.Context) error {
	b := &svc.agentArchives
	if b.loaded {
		return nil
	}
	store := svc.archiveStore()
	if store == nil {
		return errors.New("no database")
	}
	records := map[string]agentArchive{}
	if _, err := store.Setting(ctx, agentArchivesKey, &records); err != nil {
		return err
	}
	if records == nil {
		records = map[string]agentArchive{}
	}
	idleclose.NormalizeLoadedArchiveTitles(records)
	b.records, b.pending, b.loaded = records, map[string]bool{}, true
	b.snapshot.Store(&records)
	return nil
}

func (svc *Service) saveAgentArchivesLocked(ctx context.Context, records map[string]agentArchive) error {
	store := svc.archiveStore()
	if store == nil {
		return errors.New("no database")
	}
	idleclose.StampArchiveWrites(svc.agentArchives.records, records, svc.agentArchives.writes.Add(1))
	if err := store.PutSetting(ctx, agentArchivesKey, records); err != nil {
		return err
	}
	svc.agentArchives.records = records
	svc.agentArchives.snapshot.Store(&records)
	return nil
}

// archiveSnapshot contains identity and display metadata, not stale runtime
// controls. The source transcript remains on its computer and is read by ID.
func archiveSnapshot(s proto.Session) proto.Session { return archiveread.Snapshot(s) }

// archivedSessions overlays the manager's durable visibility on the current
// inventory and retains old archived/restored rows beyond its seven-day window.
// Observed new activity permanently restores a row, including a busy-to-idle
// transition with no timestamp change. Only that transition writes the database.
// mark is archiveMark taken before list was read: a record changed after it is not
// weighed against the list (agentArchive.active).
func (svc *Service) archivedSessions(ctx context.Context, machine string, list []proto.Session, mark uint64) ([]proto.Session, bool, error) {
	a, changed, err := svc.applyArchives(ctx, machine, list, mark, true)
	return a.Whole(), changed, err
}

// archivedListed is archivedSessions without the rows only the archive keeps: list's own rows with the archive's
// marks, and its restores, for a reader of rows the node lists (listedSession, listedSessions). The records the
// machine has gathered over months are not copied for it.
func (svc *Service) archivedListed(ctx context.Context, machine string, list []proto.Session, mark uint64) ([]proto.Session, error) {
	a, _, err := svc.applyArchives(ctx, machine, list, mark, false)
	return a.List, err
}

// applyArchives applies the archive to list (archivedSessions); rest: the keys of the archive's rows list does not
// have are wanted too.
func (svc *Service) applyArchives(ctx context.Context, machine string, list []proto.Session, mark uint64, rest bool) (archiveread.Applied, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, agentArchiveTimeout)
	defer cancel()
	b := &svc.agentArchives
	// listed stays a variable of its own until the result is made: escape analysis follows a struct as one, and
	// listed leaks (tailKeys keeps parts of it), which would take the caller's list to the heap with it.
	if err := b.lock(ctx); err != nil {
		defer b.snapshot.Read()()
		records := b.snapshot.Load()
		if records == nil {
			return archiveread.Applied{List: list}, false, err
		}
		listed := archiveread.MarkSessions(machine, list, *records, nil, mark)
		var t archiveread.Tail
		if rest {
			t = archiveread.NewTail(machine, records, *records, listed)
		}
		return archiveread.Applied{Publication: &b.snapshot, List: list, Records: *records, Of: records, Listed: listed, Tail: t.Keys, Restored: t.Restored,
			Archived: t.Archived}, false, err
	}
	defer b.unlock()
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		return archiveread.Applied{List: list}, false, err
	}
	if len(b.records) == 0 {
		return archiveread.Applied{List: list, Of: b.snapshot.Load()}, false, nil
	}
	var next map[string]agentArchive
	var listedBuf strings.Builder
	for i := range list {
		var listedOut *strings.Builder
		if next == nil {
			listedOut = &listedBuf
		}
		rec, ok := archiveread.RowRecord(machine, &list[i], b.records, listedOut)
		if !ok {
			archiveread.Settle(&list[i])
			continue
		}
		if rec.Archived {
			// The restore goes under the row's archive key, newer than the record that archived it (under that key, or
			// under an id the row went by, which stays as it was).
			active := rec.Active(list[i], mark)
			if active || len(b.pending) > 0 {
				sid := archiveread.SessionIDOf(list[i])
				key := runtimeListID(machine, sid)
				if active {
					b.pending[key] = true
				}
				if b.pending[key] {
					restored := rec
					restored.Archived = false
					restored.ChangedAt = archiveread.NextChangedAt(restored.ChangedAt, time.Now().UTC())
					restored.Source = &proto.ArchiveSource{
						Kind:   proto.ArchiveSourceAutoActive,
						Action: proto.ArchiveActionActivityRestore,
					}
					restored.Session = archiveSnapshot(list[i])
					restored.Session.MachineID, restored.Session.SessionID = machine, sid
					if next == nil {
						next = maps.Clone(b.records)
					}
					next[key] = restored
					continue
				}
			}
		}
		if next == nil && !list[i].Assistant {
			list[i].Archived = rec.Archived
			list[i].ArchiveChangedAt = archiveread.ChangedAt(rec.ChangedAt)
			if rec.Archived {
				list[i].SetArchiveSource(rec.Source)
			} else {
				list[i].SetArchiveSource(nil)
			}
			archiveread.OverlayClosed(&list[i], rec.ClosedAt, rec.Session.ReadOnlyReason, archiveread.ArchiveBusy(list[i])) // as MarkSessions does
			archiveread.Settle(&list[i])
		}
	}
	var saveErr error
	var listed string
	if next != nil {
		saveErr = svc.saveAgentArchivesLocked(ctx, next)
		if saveErr == nil {
			for key := range b.pending {
				if rec, ok := next[key]; ok && !rec.Archived {
					delete(b.pending, key)
				}
			}
		}
		listed = archiveread.MarkSessions(machine, list, b.records, b.pending, mark)
	} else {
		listed = listedBuf.String()
	}
	of := b.snapshot.Load()
	var t archiveread.Tail
	if rest {
		t = b.tailFor(machine, of, b.records, listed)
	}
	return archiveread.Applied{Publication: &b.snapshot, List: list, Records: b.records, Of: of, Listed: listed, Tail: t.Keys, Restored: t.Restored,
		Archived: t.Archived}, next != nil && saveErr == nil, saveErr
}

// archivedInventory is machine's whole list with the archive applied (archivedSessions), its children folded under
// their parents among the rows left listed (foldInventory).
func (svc *Service) archivedInventory(ctx context.Context, machine string) ([]proto.Session, bool, error) {
	mark := svc.archiveMark()
	list, known := svc.decoratedUnarchived(machine, false)
	if !known {
		return nil, false, errUnknownSessionList
	}
	return svc.archiveInventory(ctx, machine, list, mark)
}

// archiveInventory applies only activity visible at mark, so a publisher cannot undo an archive written after
// the operation whose publication it is finishing.
func (svc *Service) archiveInventory(ctx context.Context, machine string, list []proto.Session, mark uint64, opts ...inventoryOption) ([]proto.Session, bool, error) {
	list, changed, err := svc.archivedSessions(ctx, machine, list, mark)
	svc.foldInventory(machine, list, opts...)
	svc.decorateConversationWork(machine, list)
	return list, changed, err
}

// archivedRow is the row machine's whole list (archivedInventory) has for session sid when its node does not list it:
// its archive record's, found by its key instead of by building the list with every record of the machine. Its fold
// is the caller's (foldSubset).
func (svc *Service) archivedRow(ctx context.Context, machine, sid string) (proto.Session, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, agentArchiveTimeout)
	defer cancel()
	b := &svc.agentArchives
	if err := b.lock(ctx); err != nil { // as archivedSessions: the records last published
		defer b.snapshot.Read()()
		if records := b.snapshot.Load(); records != nil {
			row, ok := archiveread.RowOf(machine, sid, *records)
			return row, ok, err
		}
		return proto.Session{}, false, err
	}
	defer b.unlock()
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		return proto.Session{}, false, err
	}
	row, ok := archiveread.RowOf(machine, sid, b.records)
	return row, ok, nil
}

// tailFor is machine's Tail, kept in b.tails while records (of) and listed are the same. The gate is held.
func (b *agentArchiveBook) tailFor(machine string, of *map[string]agentArchive, records map[string]agentArchive, listed string) archiveread.Tail {
	if t, ok := b.tails[machine]; ok && t.Records == of && t.Listed == listed {
		return t
	}
	t := archiveread.NewTail(machine, of, records, listed)
	if b.tails == nil {
		b.tails = map[string]archiveread.Tail{}
	}
	b.tails[machine] = t
	return t
}

func (svc *Service) archiveStore() Store {
	return svc.store()
}

func lookupRuntimeListID[V any](m map[string]V, machine, session string) (V, bool) {
	return archiveread.LookupRuntimeListID(m, machine, session)
}

func runtimeListID(machine, session string) string {
	return archiveread.RuntimeListID(machine, session)
}

// decorated applies manager-owned archive visibility and hub deletion notes to its final agent states.
func (svc *Service) decorated(machine string) []proto.Session {
	list, _, err := svc.archivedInventory(context.Background(), machine)
	if err != nil && err != errUnknownSessionList {
		svc.logf("load agent archives: %v", err)
	}
	return svc.withoutHubDeleted(machine, list)
}

// decoratedInto is decorated with the machine's rows copied into buf's array instead of a new one (the live loop's
// own list of the machine from its last round, fleetlive's fleetInputsInto). The node's rows overwrite the array's
// whole before they are decorated. If the read fails, omit the machine from this round without replacing its marks
// or fold with an empty inventory. A later round reads it again, using the same buffer.
func (svc *Service) decoratedInto(machine string, buf []proto.Session, opts ...inventoryOption) []proto.Session {
	mark := svc.archiveMark() // before the list is read, as archivedInventory
	if buf == nil {
		buf = []proto.Session{}
	}
	list, known := svc.nodeSessions(machine, buf, true)
	if !known {
		return buf[:0]
	}
	list, _, err := svc.archiveInventory(context.Background(), machine, svc.decorateInventory(machine, list, true, opts...), mark, opts...)
	if err != nil {
		svc.logf("load agent archives: %v", err)
	}
	return svc.filterHubDeletedInPlace(machine, list)
}

func (svc *Service) listArchivedSessions(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), agentArchiveTimeout)
	defer cancel()
	mid := r.URL.Query().Get("machine_id")
	if mid != "" {
		if m, ok := svc.fleetMachine(mid); !ok {
			apierr.Write(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
			return
		} else {
			mid = m.ID
		}
	}
	out := []proto.Session{}
	ext := r.Header.Get(RoleHeader) == roleExtension // never a conversation of a space hidden from extensions (docs/extensions/extensions.md)
	for _, m := range svc.strictFleetMachines() {
		if mid != "" && mid != m.ID {
			continue
		}
		list, changed, err := svc.archivedInventory(ctx, m.ID)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, i18n.Err("hub-agent_archives.storage"))
			return
		}
		if changed {
			svc.publishList(m.ID)
		}
		for _, row := range list {
			if row.Archived && !row.Assistant && (!row.HiddenByDirectory() || r.URL.Query().Get("include_hidden") == "1") && !(ext && svc.extensionHides(ctx, runSpace(row))) {
				row.Manager = svc.id
				row.NativeArchive = svc.nativeArchiveView(m.ID, archiveread.SessionIDOf(row))
				out = append(out, row)
			}
		}
	}
	idleclose.SortArchivedSessions(out, runtimeListID)
	apierr.WriteJSON(w, map[string]any{"sessions": out})
}

// agentArchiveError is a refusal of an archive operation: the HTTP status and code the apps get, and its message.
type agentArchiveError struct {
	status int
	code   string
	err    error
}

func (e *agentArchiveError) Error() string { return e.err.Error() }
func (e *agentArchiveError) Unwrap() error { return e.err }

func archiveRefusal(status int, code string, err error) error {
	return &agentArchiveError{status: status, code: code, err: err}
}

// writeAgentArchiveError answers an archive operation's error: its refusal, else a storage failure.
func (svc *Service) writeAgentArchiveError(w http.ResponseWriter, err error) {
	var refusal *agentArchiveError
	if errors.As(err, &refusal) {
		apierr.WriteCode(w, refusal.status, refusal.code, refusal.err)
		return
	}
	svc.logf("agent archive: %v", err)
	apierr.Write(w, http.StatusInternalServerError, i18n.Err("hub-agent_archives.storage"))
}

// agentArchiveTarget is machine mid's session sid as the archive sees it (the overlay applied), with the canonical
// machine id; a refusal when there is no such machine or session, or it is an assistant conversation (those archive
// in their own API). Every other agent, whatever its runtime, archives the same way.
func (svc *Service) agentArchiveTarget(ctx context.Context, mid, sid string) (proto.Session, error) {
	m, ok := svc.fleetMachine(mid)
	if !ok {
		return proto.Session{}, archiveRefusal(http.StatusNotFound, "", i18n.Err("devices-api.unknown_machine"))
	}
	list, _, err := svc.archivedInventory(ctx, m.ID)
	if err != nil {
		return proto.Session{}, err
	}
	for _, row := range list {
		if row.SessionID != sid {
			continue
		}
		if row.Assistant {
			return proto.Session{}, archiveRefusal(http.StatusBadRequest, "", i18n.Err("hub-agent_archives.unsupported"))
		}
		row.MachineID = m.ID
		if screencard.Ended(row) {
			row.PendingInteractions = max(0, row.PendingInteractions-svc.withdrawScreenCards(row, func(ix proto.Interaction) bool {
				latest, found := svc.logicalHistory().NodeSessionNoDB(row.MachineID, ix.SessionID)
				return !found || screencard.Ended(latest) || svc.agentArchives.snapshot.Archived(row.MachineID, latest)
			}))
			if row.State == proto.StateNeedsYou && row.PendingInteractions == 0 {
				row.State, row.BackgroundWorking = stateWithBackground(agentState(row, row.SeenAt), row)
			}
		}
		return row, nil
	}
	return proto.Session{}, archiveRefusal(http.StatusNotFound, "", i18n.Err("hub-deleted_sessions.unknown"))
}

// setAgentArchive archives (or restores) machine mid's session sid: the one way every caller changes an agent's
// archive state (the apps' routes, "Archive and close", the assistant's tools). A busy session is refused (409).
// The record is the manager's; the session's source stays as it is.
func (svc *Service) setAgentArchive(ctx context.Context, mid, sid string, archived bool) (proto.Session, error) {
	ctx, cancel := context.WithTimeout(ctx, agentArchiveTimeout)
	defer cancel()
	row, err := svc.agentArchiveTarget(ctx, mid, sid)
	if err != nil {
		return row, err
	}
	if archived && archiveread.ArchiveBusy(row) {
		return row, archiveBusyRefusal(row, false)
	}
	changedAt, err := svc.noteAgentArchiveAt(ctx, row, archived)
	if err != nil {
		return row, err
	}
	row.ArchiveChangedAt = archiveread.ChangedAt(changedAt)
	if archived {
		row.SetArchiveSource(archiveSourceFrom(ctx))
	} else {
		row.SetArchiveSource(nil)
	}
	svc.publishList(row.MachineID)
	return row, nil
}

func (svc *Service) setAgentSessionArchive(w http.ResponseWriter, r *http.Request, mid string, archived bool) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("hub-agent_archives.forbidden"))
		return
	}
	if archived && r.URL.Query().Get("force") == "1" {
		ctx := withArchiveSource(r.Context(), requestArchiveSource(r, proto.ArchiveSourceUser, proto.ArchiveActionForceArchive))
		if err := svc.forceArchiveConfirmation(ctx, mid, r.PathValue("sid")); err != nil {
			svc.writeAgentArchiveError(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "archived": true, "close": map[string]any{"closed": true, "outcome": archiveCloseClosed}})
		return
	}
	if archived && r.URL.Query().Get("close") == "1" {
		svc.archiveAndCloseHTTP(w, r, mid)
		return
	}
	action := proto.ArchiveActionArchive
	if !archived {
		action = proto.ArchiveActionUnarchive
	}
	ctx := withArchiveSource(r.Context(), requestArchiveSource(r, proto.ArchiveSourceUser, action))
	row, err := svc.setAgentArchive(ctx, mid, r.PathValue("sid"), archived)
	if err != nil {
		svc.writeAgentArchiveError(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"ok": true, "native": svc.nativeArchiveAwaited(r.Context(), row.MachineID, archiveread.SessionIDOf(row))}) // agent_archive_native.go
}

func (svc *Service) noteAgentArchive(ctx context.Context, s proto.Session, archived bool) error {
	_, err := svc.noteAgentArchiveAt(ctx, s, archived)
	return err
}

func (svc *Service) agentArchiveChangedAt(ctx context.Context, machine, sid string) (time.Time, error) {
	if snap := svc.agentArchives.snapshot.Load(); snap != nil {
		defer svc.agentArchives.snapshot.Read()()
		return (*snap)[runtimeListID(machine, sid)].ChangedAt, nil
	}
	if svc.archiveStore() == nil {
		return time.Time{}, nil
	}
	if err := svc.agentArchives.lock(ctx); err != nil {
		return time.Time{}, err
	}
	defer svc.agentArchives.unlock()
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		return time.Time{}, err
	}
	return svc.agentArchives.records[runtimeListID(machine, sid)].ChangedAt, nil
}

// noteAgentArchiveAt also returns the generation it wrote: a close started for this archive must complete only for
// that same generation, not for a restore or re-archive written while its node call was out.
func (svc *Service) noteAgentArchiveAt(ctx context.Context, s proto.Session, archived bool) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, agentArchiveTimeout)
	defer cancel()
	b := &svc.agentArchives
	if err := b.lock(ctx); err != nil {
		return time.Time{}, err
	}
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		b.unlock()
		return time.Time{}, err
	}
	if err := ctx.Err(); err != nil {
		b.unlock()
		return time.Time{}, err
	}
	snapshot := archiveSnapshot(s)
	snapshot.SessionID = archiveread.SessionIDOf(s) // a pane's row: its conversation's own id
	key := runtimeListID(s.MachineID, snapshot.SessionID)
	prev := b.records[key]
	if exp, hasExp := idleclose.ExpectedArchiveGen(ctx); hasExp && !prev.ChangedAt.Equal(exp) {
		b.unlock()
		return time.Time{}, idleclose.ErrArchiveGenerationChanged
	}
	next := maps.Clone(b.records)
	rec, changedAt := idleclose.BuildArchiveRecord(prev, snapshot, s, archived, time.Now().UTC(), archiveSourceFrom(ctx))
	next[key] = rec
	if err := svc.saveAgentArchivesLocked(ctx, next); err != nil {
		b.unlock()
		return time.Time{}, err
	}
	delete(b.pending, key)
	if idleclose.ShouldQueueNativeArchive(next[key], prev, archived, svc.nativeArchiveAsked(key)) {
		svc.nativeArchives().WantedWithGuard(snapshot, archived, idleclose.RetirementToken(ctx), archived && idleclose.RequiresRetirementToken(s, archiveSourceFrom(ctx)))
	}
	b.unlock()
	if archived {
		svc.withdrawScreenCards(s, func(proto.Interaction) bool { return svc.agentArchives.snapshot.Archived(s.MachineID, s) })
		markArchivedSessionRead(svc, ctx, s)
	}
	return changedAt, nil
}

func (svc *Service) agentArchiveRoutes() {
	svc.handle("GET /api/v1/sessions/archived", svc.listArchivedSessions)
	svc.handle("POST /api/v1/sessions/{mid}/{sid}/archive", func(w http.ResponseWriter, r *http.Request) {
		svc.setAgentSessionArchive(w, r, r.PathValue("mid"), true)
	})
	svc.handle("POST /api/v1/sessions/{mid}/{sid}/unarchive", func(w http.ResponseWriter, r *http.Request) {
		svc.setAgentSessionArchive(w, r, r.PathValue("mid"), false)
	})
}
