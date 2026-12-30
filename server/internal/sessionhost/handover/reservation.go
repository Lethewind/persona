package handover

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/sessionhost"
)

// A failed rename of gen-N must not discard an already detached reader.
// Keep a sealed v2 copy next to the generations, under a name nothing can
// occupy beforehand. The file exists before its content does, so one that
// cannot be read is itself evidence: a list was lost, not empty.
const unsavedPrefix = "unsaved-"
const installingFile = "installing"

// retain bounds the copies to one complete and one incomplete.
func (st Store) retain(s sessionhost.Snapshot) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	complete, lost := st.unsaved()
	f, err := os.CreateTemp(st.dir, unsavedPrefix+"*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		st.remove(lost)
		return err
	}
	st.remove(slices.Collect(maps.Keys(complete)))
	return nil
}

// markLost leaves the evidence when a list is there but cannot be read.
func (st Store) markLost() {
	if _, lost := st.unsaved(); len(lost) > 0 {
		return
	}
	if f, err := os.CreateTemp(st.dir, unsavedPrefix+"*"); err == nil {
		_ = f.Close()
		syncDir(st.dir)
	}
}

// unsaved is the retained copies by file name, and the files without one.
func (st Store) unsaved() (complete map[string]sessionhost.Snapshot, lost []string) {
	complete = map[string]sessionhost.Snapshot{}
	files, _ := os.ReadDir(st.dir)
	for _, f := range files {
		if !strings.HasPrefix(f.Name(), unsavedPrefix) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(st.dir, f.Name()))
		s, derr := Decode(data)
		if err != nil || derr != nil {
			lost = append(lost, f.Name())
			continue
		}
		complete[f.Name()] = s
	}
	return complete, lost
}

func (st Store) remove(names []string) {
	for _, name := range names {
		_ = os.Remove(filepath.Join(st.dir, name))
	}
	syncDir(st.dir)
}

// superseded drops the copies a published generation replaces. The evidence
// of a lost list stays for KeepUnlisted: a later list does not name its
// sessions either.
func (st Store) superseded() {
	if complete, _ := st.unsaved(); len(complete) > 0 {
		st.remove(slices.Collect(maps.Keys(complete)))
	}
}

// Unclear reports that some earlier list was lost. A session no list names
// may then still belong to a conversation and must not be reclaimed.
func (st Store) Unclear() bool {
	_, lost := st.unsaved()
	return len(lost) > 0
}

// KeepUnlisted names every running session a start without a reliable list
// leaves alone. Once none is left the evidence goes, and the next start
// reclaims leftovers again.
func (st Store) KeepUnlisted(listed []sessionhost.Hosted, listErr error, keep map[string]bool, logf func(string, ...any)) {
	unlisted := false
	for _, h := range listed {
		if h.Phase == sessionhost.PhaseFinished || keep[string(h.Conv)] {
			continue
		}
		unlisted = true
		logf("runner %s (%s, pid %d): left running without a reader, the handover list that would name it cannot be read", h.Conv, h.Runtime, h.HostPID)
	}
	if listErr != nil {
		logf("runner handover: list runners: %v", listErr)
		return
	}
	if _, err := st.Committed(); err == nil && !unlisted {
		_, lost := st.unsaved()
		st.remove(lost)
	}
}

// Interrupted is evidence of an unfinished installation even if the
// committed pointer cannot be read. A current pointer alone is insufficient.
func (st Store) Interrupted() (sessionhost.Snapshot, error) {
	gen, err := st.readGen(installingFile)
	if err != nil {
		return sessionhost.Snapshot{}, err
	}
	if gen == 0 {
		return sessionhost.Snapshot{}, ErrNoSnapshot
	}
	// The marker can outlive the installation while records cannot be written.
	// A list handed over since then is the later one.
	if next, err := st.Read(gen + 1); err == nil {
		return next, nil
	}
	return st.Read(gen)
}

// Reserved includes the short interval after Commit and before the resident
// has installed its readers. Plain committed snapshots are never replayed.
//
// A readable generation file is authoritative. A retained copy stands in for
// a missing or damaged one, and otherwise counts only when it was sealed later
// than the file it failed to replace. Any error but ErrNoSnapshot without a
// snapshot means the list is unknown, never that it is empty.
func (st Store) Reserved(committed uint64) (sessionhost.Snapshot, error) {
	var saved sessionhost.Snapshot
	complete, _ := st.unsaved()
	for _, c := range complete {
		if c.Generation == committed+1 && (saved.Generation == 0 || c.CreatedAt.After(saved.CreatedAt)) {
			saved = c
		}
	}
	s, err := st.RecoverPending(committed)
	if s.Generation != 0 {
		if saved.Generation == 0 || !saved.CreatedAt.After(s.CreatedAt) {
			return s, err
		}
		mergeMissingInto(&saved, s.Entries, s.Companions)
		return st.publishReserved(saved)
	}
	missing := errors.Is(err, ErrNoSnapshot)
	if !missing {
		st.markLost()
	}
	if saved.Generation != 0 {
		return st.publishReserved(saved)
	}
	if committed == 0 || !missing {
		return s, err
	}
	installing, e := st.readGen(installingFile)
	if e == nil && installing != committed {
		return s, err
	}
	if e == nil {
		var last sessionhost.Snapshot
		if last, e = st.Read(committed); e == nil {
			last.Generation++
			return st.publishReserved(last)
		}
	}
	st.markLost()
	return s, fmt.Errorf("handover: unfinished installation of generation %d: %v", committed, e)
}

// MergeRecords adds only independently verified live records missing from
// the reserved generation. Prefer a matching record only when its
// applied cursor has advanced, or it proves the sealed identity obsolete.
func (st Store) MergeRecords(s sessionhost.Snapshot, records, companions []sessionhost.Hosted) (sessionhost.Snapshot, error) {
	if !mergeInto(&s, records, companions) {
		return s, nil
	}
	return st.publishReserved(s)
}

func mergeMissingInto(s *sessionhost.Snapshot, records, companions []sessionhost.Hosted) bool {
	return mergeWith(s, records, companions, false)
}

func mergeInto(s *sessionhost.Snapshot, records, companions []sessionhost.Hosted) bool {
	return mergeWith(s, records, companions, true)
}

func mergeWith(s *sessionhost.Snapshot, records, companions []sessionhost.Hosted, overwrite bool) bool {
	changed := false
	merge := func(entries, extra []sessionhost.Hosted) []sessionhost.Hosted {
		for _, e := range extra {
			i := slices.IndexFunc(entries, func(h sessionhost.Hosted) bool {
				return h.Conv == e.Conv && h.Companion == e.Companion
			})
			if i < 0 {
				entries = append(entries, e)
				changed = true
				continue
			}
			if !overwrite {
				continue
			}
			h := entries[i]
			if e.OutSeq > h.OutSeq || h.HostPID != e.HostPID || h.HostStart != e.HostStart || h.ChildPID != e.ChildPID || h.ChildStart != e.ChildStart {
				entries[i] = e
				changed = true
			}
		}
		return entries
	}
	s.Entries = merge(s.Entries, records)
	s.Companions = merge(s.Companions, companions)
	return changed
}

func (st Store) publishReserved(s sessionhost.Snapshot) (sessionhost.Snapshot, error) {
	s = Seal(s)
	if err := Validate(s); err != nil {
		return sessionhost.Snapshot{}, err
	}
	if _, err := st.Write(s); err != nil {
		return s, fmt.Errorf("%w: %w", ErrPublish, err)
	}
	return s, nil
}

func (st Store) beginInstall(s sessionhost.Snapshot) error {
	if len(s.Entries)+len(s.Companions) == 0 {
		return nil
	}
	if err := writeAtomic(filepath.Join(st.dir, installingFile), genText(s.Generation)); err != nil {
		return fmt.Errorf("%w: mark installation: %w", ErrCommit, err)
	}
	return nil
}

// Installed closes the crash window only after the adapters have run and an
// independent record of each can restore it.
func (st Store) Installed() {
	if os.Remove(filepath.Join(st.dir, installingFile)) == nil {
		syncDir(st.dir)
	}
}

// Repair finishes only the disk transaction. The resident recording loop
// owns it and joins before the next exit. No stream is attached twice.
type Repair struct {
	store Store
	snap  sessionhost.Snapshot
}

func NewRepair(store Store, snap sessionhost.Snapshot) *Repair { return &Repair{store, snap} }

// Finish reports whether nothing is left to do. recorded says that every
// reader has an independent record, without which the marker stays.
func (r *Repair) Finish(recorded bool) bool {
	committed, err := r.store.Committed()
	if err != nil {
		return false
	}
	if committed > r.snap.Generation {
		return true
	}
	if committed < r.snap.Generation {
		if committed+1 != r.snap.Generation {
			return false
		}
		if _, err := r.store.Write(r.snap); err != nil {
			return false
		}
		if err := r.store.Commit(r.snap.Generation); err != nil {
			return false
		}
	}
	if recorded {
		r.store.Installed()
	}
	return recorded
}
