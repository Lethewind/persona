package main

// Marks enkeep_mark_wrong could not apply at once: a daily pass holds the store's lock for its whole run, tens of
// minutes, and the hub gives up on a tool call long before. The marks wait in marks-queue.json beside the state and
// are applied as soon as the lock frees (and at the next start, when the process stopped first).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const marksFile = "marks-queue.json"

// queuedMark is one enkeep_mark_wrong call waiting for the lock.
type queuedMark struct {
	IDs    []string `json:"ids"`
	Reason string   `json:"reason"`
	At     string   `json:"at"`
}

func (a *app) marksPath() string { return filepath.Join(a.c.St.Dir, marksFile) }

// readMarks is the queue; the caller holds a.marksMu.
func (a *app) readMarks() []queuedMark {
	raw, err := os.ReadFile(a.marksPath())
	if err != nil {
		return nil
	}
	var q []queuedMark
	if err := json.Unmarshal(raw, &q); err != nil {
		a.logf("enkeep-memory: %s: %v", marksFile, err)
		return nil
	}
	return q
}

// queueMarks keeps a mark_wrong call for when the running pass lets go of the state, and says so. Ids the last
// snapshot does not have are named at once; they are still queued, an entry may be new in the running pass.
func (a *app) queueMarks(ids []string, reason string) (string, error) {
	a.marksMu.Lock()
	q := append(a.readMarks(), queuedMark{IDs: ids, Reason: reason, At: time.Now().UTC().Format(time.RFC3339)})
	b, err := json.Marshal(q)
	if err == nil {
		err = os.WriteFile(a.marksPath(), b, 0o600)
	}
	a.marksMu.Unlock()
	if err != nil {
		return "", err
	}
	go a.applyMarks(context.Background())
	var unknown []string
	if snap := a.c.Live.Snapshot(); snap != nil && snap.State != nil {
		for _, id := range ids {
			if snap.State.Entries[id] == nil {
				unknown = append(unknown, id)
			}
		}
	}
	what := "a curation pass"
	if r := a.runningNow(); r != "" {
		what = r
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Queued: %s is running and holds the state, so %d entr(ies) will be marked wrong (by assistant, with the reason) as soon as it ends; they then leave every exit.", what, len(ids))
	if len(unknown) > 0 {
		fmt.Fprintf(&out, " Not in the last snapshot (skipped then if still unknown): %s.", strings.Join(unknown, ", "))
	}
	return out.String(), nil
}

// applyMarks applies the queued marks, waiting for the store's lock as long as a pass holds it, then compiles the
// exits without the entries, saves and trims only the applied prefix from the queue.
// Lock order: never hold a.marksMu while waiting for a.c.St.Lock(), so concurrent enkeep_mark_wrong calls never block.
func (a *app) applyMarks(ctx context.Context) {
	a.marksMu.Lock()
	hasPending := len(a.readMarks()) > 0
	a.marksMu.Unlock()
	if !hasPending {
		return
	}
	unlock := a.c.LockPrimary()
	defer unlock()
	for {
		a.marksMu.Lock()
		q := a.readMarks()
		a.marksMu.Unlock()
		if len(q) == 0 {
			return
		}
		var marked, missing []string
		l0Changed := false
		for _, m := range q {
			mLabels, mMiss, ch := a.markWrongAndSyncLineageLocked(m.IDs, "assistant", m.Reason)
			marked = append(marked, mLabels...)
			missing = append(missing, mMiss...)
			if ch {
				l0Changed = true
			}
		}
		drainSeq, _, _ := a.c.DrainLiveDeltaLocked()
		if l0Changed || drainSeq > 0 {
			if l0Changed {
				a.withdraw(ctx)
			}
			if err := a.c.St.SaveReleasingLock(); err != nil {
				a.logf("enkeep-memory: queued marks: %v", err) // the queue stays: tried again at the next start
				return
			}
			a.c.Publish()
			if drainSeq > 0 {
				_ = a.c.TruncateLiveDeltaAfterPublish(drainSeq)
			}
		}
		if len(marked) > 0 {
			// state.json was saved and published above; tell the hub only after the local exit
			// projection has been dropped.
			a.invalidateMemoryCaches("mark_wrong")
			a.warmMemoryPoolAsync()
		}
		// Trim only the applied prefix so marks appended concurrently during withdraw/Save are preserved and applied next.
		a.marksMu.Lock()
		cur := a.readMarks()
		n := min(len(q), len(cur))
		rest := cur[n:]
		var werr error
		if len(rest) == 0 {
			if err := os.Remove(a.marksPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
				werr = err
			}
		} else {
			b, err := json.Marshal(rest)
			if err == nil {
				err = os.WriteFile(a.marksPath(), b, 0o600)
			}
			werr = err
		}
		a.marksMu.Unlock()
		if werr != nil {
			a.logf("enkeep-memory: %s: %v", marksFile, werr)
		}
		slices.Sort(missing)
		a.logf("enkeep-memory: queued marks applied: %d marked wrong, not found: %v", len(marked), slices.Compact(missing))
		if a.hub != nil {
			_ = a.hub.Invalidate("enkeep-memory")
			_ = a.hub.Invalidate("enkeep-memory-today")
		}
		if werr != nil || len(rest) == 0 {
			return
		}
	}
}

// --- corrections.jsonl double-key verdict events ----------------------------

// appendCorrectionEvents durably appends correction events to the state
// directory's corrections.jsonl. Failures are logged only: the mark/verdict
// itself has already been applied and must not be rolled back by a log I/O
// problem; the next pass and the marks queue still converge.
func (a *app) appendCorrectionEvents(evs []settle.CorrectionEvent) {
	if a == nil || a.c == nil || a.c.St == nil || a.c.St.Dir == "" || len(evs) == 0 {
		return
	}
	n, err := store.AppendCorrectionEvents(a.c.St.Dir, evs)
	if err != nil {
		a.logf("enkeep-memory: corrections.jsonl append failed: %v", err)
		return
	}
	a.logf("enkeep-memory: corrections.jsonl +%d verdict event(s)", n)
}

// syncCorrectionTombstonesForEntries writes one CorrectionTombstone per entry
// that just received a new wrong verdict and resolves to a slot. It is called
// from markWrongAndSyncLineageLocked with the primary lock held (tool, queued
// marks and Hub mark-wrong paths all funnel through it). By is tool because the
// assistant/tool records the mark; the event carries ValueFP and the primary
// evidence coordinate so replayed old values never resurrect.
func (a *app) syncCorrectionTombstonesForEntries(entries []*entry.Entry) {
	if len(entries) == 0 {
		return
	}
	at := time.Now().UTC().Format(time.RFC3339)
	var st *store.State
	if a != nil && a.c != nil && a.c.St != nil {
		st = a.c.St.S
	}
	evs := make([]settle.CorrectionEvent, 0, len(entries))
	for _, e := range entries {
		ev, ok := curate.CorrectionEventForVerdictInState(st, e, curate.ActWrong, at, settle.CorrectionByTool)
		if !ok {
			continue
		}
		evs = append(evs, ev)
	}
	a.appendCorrectionEvents(evs)
}

// syncCorrectionVerdictIDs handles the page verdict buttons (v4 "mark" action
// and the memory detail confirm/reject): ActWrong appends a double-key
// tombstone; ActRight (cancelling a wrong mark / marking right) appends the
// matching CorrectionUntombstone so the settler revokes the keys in append
// order. Entry resolution is lock-free via the last published COW snapshot
// (with a non-blocking TryLock fallback) so the busy LiveDelta branch — taken
// while a Daily pass holds the primary lock for tens of minutes — never blocks
// the UI request. A verdict does not change slot/value/evidence coordinates,
// so the published entry projection is sufficient for the event keys.
func (a *app) syncCorrectionVerdictIDs(ids []string, mark string) {
	if a == nil || a.c == nil || a.c.St == nil || a.c.St.Dir == "" || len(ids) == 0 {
		return
	}
	mark = strings.TrimSpace(mark)
	if mark != curate.ActWrong && mark != curate.ActRight {
		return
	}
	seen := map[string]bool{}
	want := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := stripMemoryIDPrefix(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		want = append(want, id)
	}
	resolved := map[string]bool{}
	at := time.Now().UTC().Format(time.RFC3339)
	var evs []settle.CorrectionEvent
	// Lock-free read of the published effective snapshot (same path the fast
	// snapshot and LiveDelta lineage resolution use).
	if a.c.Live != nil {
		if snap := a.c.Live.Snapshot(); snap != nil && snap.State != nil {
			if eff, _, _ := a.c.EffectiveState(snap.State); eff != nil {
				for _, id := range want {
					if e := eff.Entries[id]; e != nil {
						if ev, ok := curate.CorrectionEventForVerdictInState(eff, e, mark, at, settle.CorrectionByTool); ok {
							evs = append(evs, ev)
						}
						resolved[id] = true
					}
				}
			}
		}
	}
	// Fallback for ids absent from the snapshot (no published generation yet,
	// or an entry newer than the last publish): take the store lock only when it
	// is immediately free; never wait behind a long-running pass.
	// A daily pass's transaction holds uncommitted entries in memory: only the published snapshot is read then.
	if len(resolved) < len(want) && !a.c.DailyInFlight() && a.c.St.TryLock() {
		for _, id := range want {
			if a.c.DailyInFlight() {
				break
			}
			if resolved[id] {
				continue
			}
			if e := a.c.St.S.Entries[id]; e != nil {
				if ev, ok := curate.CorrectionEventForVerdictInState(a.c.St.S, e, mark, at, settle.CorrectionByTool); ok {
					evs = append(evs, ev)
				}
				resolved[id] = true
			}
		}
		a.c.St.Unlock()
	}
	if len(evs) == 0 {
		return
	}
	a.appendCorrectionEvents(evs)
}
