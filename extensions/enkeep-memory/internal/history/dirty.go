package history

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
)

// DirtyRecord is one durable kb.changed hint appended to history/dirty.jsonl.
// The event payload only carries {kind, id, what}; Source is populated when the event itself
// carries a source hint (future/extended payloads) and is empty for the current Hub events,
// in which case the discovery layer resolves the authoritative source from kb metadata.
type DirtyRecord struct {
	Chat   string `json:"chat"`
	Source string `json:"source,omitempty"`
	What   string `json:"what,omitempty"`
	SeenAt string `json:"seen_at"`
}

// DirtySet is the typed, concurrency-safe view over the DirtyLog primitive
// (history/dirty.jsonl). Every hint is appended as one DirtyRecord; Merged collapses repeated
// ids (the Hub already coalesces identical event triples, but restarts and repeated bursts
// still append duplicates); Compact removes the ids a reconciliation round has consumed and
// rewrites the remaining merged hints atomically.
type DirtySet struct {
	log *AppendOnlyLog
	mu  sync.Mutex
}

// NewDirtySet wraps an AppendOnlyLog rooted at dirty.jsonl.
func NewDirtySet(log *AppendOnlyLog) *DirtySet {
	return &DirtySet{log: log}
}

// Log exposes the underlying append log (path/repair/count).
func (d *DirtySet) Log() *AppendOnlyLog { return d.log }

// Append persists one dirty hint. SeenAt defaults to now (UTC RFC3339Nano) when empty.
// The call is serialized with compaction so a rewrite never races an append.
func (d *DirtySet) Append(rec DirtyRecord) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	rec.Chat = strings.TrimSpace(rec.Chat)
	if rec.SeenAt == "" {
		rec.SeenAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	return d.log.AppendJSON(rec)
}

// RepairTornTail removes a partial final line left by a crashed append.
func (d *DirtySet) RepairTornTail() (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.log.RepairTornTail()
}

// Merged returns the latest record per chat id in file order. A later record missing the
// optional source/what inherits the earlier value so a source-less event never erases a
// source hint carried by an earlier event for the same chat.
func (d *DirtySet) Merged() (map[string]DirtyRecord, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.mergedLocked()
}

func (d *DirtySet) mergedLocked() (map[string]DirtyRecord, error) {
	out := map[string]DirtyRecord{}
	err := d.log.Stream(func(line []byte) error {
		var rec DirtyRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return err
		}
		rec.Chat = strings.TrimSpace(rec.Chat)
		if rec.Chat == "" {
			return nil
		}
		if prev, ok := out[rec.Chat]; ok {
			if rec.Source == "" {
				rec.Source = prev.Source
			}
			if rec.What == "" {
				rec.What = prev.What
			}
			if rec.SeenAt == "" {
				rec.SeenAt = prev.SeenAt
			}
		}
		out[rec.Chat] = rec
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Compact rewrites dirty.jsonl keeping the merged latest record for every chat id not
// consumed at the scan-start snapshot. consumedSnapshot maps a consumed chat id to the
// SeenAt of the record the round merged before its (potentially long) KB reconciliation.
// If the current file's latest record for that id carries a newer SeenAt — a kb.changed
// hint arrived while the round was scanning — the id is kept (the new event must survive
// for the next round). Ids absent from consumedSnapshot are always kept. It returns the
// number of kept and removed merged ids. The rewrite is atomic and serialized against
// Append on the same DirtySet mutex.
func (d *DirtySet) Compact(consumedSnapshot map[string]string) (kept int, removed int, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	merged, err := d.mergedLocked()
	if err != nil {
		return 0, 0, err
	}
	ids := make([]string, 0, len(merged))
	for id := range merged {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	lines := make([][]byte, 0, len(ids))
	for _, id := range ids {
		rec := merged[id]
		if snapshotSeen, consumed := consumedSnapshot[id]; consumed {
			// Remove only the exact record this round reconciled. A newer SeenAt means a
			// concurrent/later event landed during the scan and must not be deleted.
			if rec.SeenAt == snapshotSeen {
				removed++
				continue
			}
		}
		b, merr := json.Marshal(rec)
		if merr != nil {
			return kept, removed, merr
		}
		lines = append(lines, b)
		kept++
	}
	if err := rewriteJSONLAtomic(d.log.Path(), lines); err != nil {
		return kept, removed, err
	}
	return kept, removed, nil
}
