// persistence and online/offline/reboot bookkeeping for assistant node_recovery.go.
package noderecovery

import (
	"context"
	"sync"
	"time"
)

const (
	// SettingKey persists node liveness records across cold-start hub restarts.
	SettingKey = "assistant.node_recovery"
	saveEvery  = time.Minute
)

type record struct {
	machine      string
	lastOnline   time.Time
	offlineAt    time.Time
	bootTime     int64
	sweptConnAt  time.Time
	sweptBootAt  int64
	sweepPending bool
}

type persistedRecord struct {
	Machine     string    `json:"machine"`
	LastOnline  time.Time `json:"last_online,omitempty"`
	OfflineAt   time.Time `json:"offline_at,omitempty"`
	BootTime    int64     `json:"boot_time,omitempty"`
	SweptConnAt time.Time `json:"swept_conn_at,omitempty"`
	SweptBootAt int64     `json:"swept_boot_at,omitempty"`
}

// Ledger tracks per-node online/offline/boot timestamps and persists checkpoints so
// hub crashes during a node outage do not lose outage or reboot detection.
type Ledger struct {
	mu          sync.Mutex
	saveMu      sync.Mutex // serializes durable SettingKey writes across async and sync callers
	loaded      bool
	lastSavedAt time.Time
	gen         uint64
	savedGen    uint64
	records     []record
}

// LoadSettingFunc reads a JSON-decoded setting from durable storage.
type LoadSettingFunc func(ctx context.Context, key string, dst any) (bool, error)

// SaveSettingFunc writes a JSON-serializable setting to durable storage.
type SaveSettingFunc func(ctx context.Context, key string, value any) error

func (l *Ledger) indexLocked(id string) int {
	for i := range l.records {
		if l.records[i].machine == id {
			return i
		}
	}
	return -1
}

func (l *Ledger) snapshotLocked() []persistedRecord {
	out := make([]persistedRecord, len(l.records))
	for i, r := range l.records {
		out[i] = persistedRecord{
			Machine:     r.machine,
			LastOnline:  r.lastOnline,
			OfflineAt:   r.offlineAt,
			BootTime:    r.bootTime,
			SweptConnAt: r.sweptConnAt,
			SweptBootAt: r.sweptBootAt,
		}
	}
	return out
}

// Hydrate loads persisted liveness records once on cold start without overwriting fresher in-memory entries.
func (l *Ledger) Hydrate(ctx context.Context, canonical func(string) string, load LoadSettingFunc, logf func(string, ...any)) {
	l.mu.Lock()
	loaded := l.loaded
	l.mu.Unlock()
	if loaded {
		return
	}
	var saved []persistedRecord
	var err error
	if load != nil {
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err = load(lctx, SettingKey, &saved)
		cancel()
		if err != nil && logf != nil {
			logf("node recovery load: %v", err)
		}
	}
	l.mu.Lock()
	if err == nil {
		l.loaded = true
	}
	for _, r := range saved {
		id := canonical(r.Machine)
		if id == "" || l.indexLocked(id) >= 0 {
			continue
		}
		l.records = append(l.records, record{
			machine:     id,
			lastOnline:  r.LastOnline,
			offlineAt:   r.OfflineAt,
			bootTime:    r.BootTime,
			sweptConnAt: r.SweptConnAt,
			sweptBootAt: r.SweptBootAt,
		})
	}
	l.mu.Unlock()
}

func (l *Ledger) persist(ctx context.Context, save SaveSettingFunc, logf func(string, ...any)) {
	if save == nil {
		return
	}
	l.saveMu.Lock()
	defer l.saveMu.Unlock()

	l.mu.Lock()
	gen := l.gen
	if gen <= l.savedGen {
		l.mu.Unlock()
		return
	}
	snap := l.snapshotLocked()
	l.mu.Unlock()

	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := save(wctx, SettingKey, snap)
	cancel()
	if err != nil {
		if logf != nil {
			logf("node recovery save: %v", err)
		}
		return
	}
	l.mu.Lock()
	if gen > l.savedGen {
		l.savedGen = gen
	}
	l.mu.Unlock()
}

// NoteOnline updates lastOnline for an already-tracked machine and periodically returns a checkpoint saver.
func (l *Ledger) NoteOnline(id string, now time.Time) func(context.Context, SaveSettingFunc, func(string, ...any)) {
	if id == "" {
		return nil
	}
	shouldSave := false
	l.mu.Lock()
	if i := l.indexLocked(id); i >= 0 {
		if !l.records[i].sweepPending && now.After(l.records[i].lastOnline) {
			l.records[i].lastOnline = now
		}
		l.records[i].offlineAt = time.Time{}
		if l.lastSavedAt.IsZero() || now.Sub(l.lastSavedAt) >= saveEvery {
			l.lastSavedAt = now
			l.gen++
			shouldSave = true
		}
	}
	l.mu.Unlock()
	if !shouldSave {
		return nil
	}
	return l.persist
}

// NoteOffline marks a machine offline and persists the record.
func (l *Ledger) NoteOffline(ctx context.Context, id string, now time.Time, save SaveSettingFunc, logf func(string, ...any)) {
	if id == "" {
		return
	}
	l.mu.Lock()
	if i := l.indexLocked(id); i >= 0 {
		if l.records[i].offlineAt.IsZero() {
			l.records[i].offlineAt = now
		}
		if l.records[i].lastOnline.IsZero() {
			l.records[i].lastOnline = now
		}
	} else {
		l.records = append(l.records, record{
			machine:    id,
			lastOnline: now,
			offlineAt:  now,
		})
	}
	l.lastSavedAt = now
	l.gen++
	l.mu.Unlock()
	l.persist(ctx, save, logf)
}

// OfflineSince reports when machine was first marked offline in the current outage.
func (l *Ledger) OfflineSince(id string) (time.Time, bool) {
	if id == "" {
		return time.Time{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if i := l.indexLocked(id); i >= 0 && !l.records[i].offlineAt.IsZero() {
		return l.records[i].offlineAt, true
	}
	return time.Time{}, false
}

// RecordConnect computes outage/reboot state on reconnect and persists the updated record before sweeping.
func (l *Ledger) RecordConnect(ctx context.Context, id string, now, connectedAt time.Time, bootTime int64, offlineAfter time.Duration, save SaveSettingFunc, logf func(string, ...any)) (outage time.Duration, rebooted, shouldSweep bool, prevOnline time.Time) {
	l.mu.Lock()
	idx := l.indexLocked(id)
	had := idx >= 0
	var rec record
	if had {
		rec = l.records[idx]
	} else {
		rec.machine = id
	}
	prevOnline = rec.lastOnline
	if !rec.sweepPending && !rec.offlineAt.IsZero() && (prevOnline.IsZero() || rec.offlineAt.After(prevOnline)) {
		prevOnline = rec.offlineAt
	}
	prevBoot := rec.bootTime
	if !prevOnline.IsZero() && now.After(prevOnline) {
		outage = now.Sub(prevOnline)
	}
	if bootTime > 0 {
		if (!prevOnline.IsZero() && time.Unix(bootTime, 0).After(prevOnline)) || (prevBoot > 0 && bootTime > prevBoot) {
			rebooted = true
		}
	}
	alreadySwept := !rec.sweptConnAt.IsZero() && rec.sweptConnAt.Equal(connectedAt) && rec.sweptBootAt == bootTime
	shouldSweep = had && !alreadySwept && (rebooted || outage >= offlineAfter)

	rec.offlineAt = time.Time{}
	if shouldSweep {
		rec.lastOnline = prevOnline
		rec.sweepPending = true
	} else {
		rec.lastOnline = now
		rec.sweepPending = false
		if bootTime > 0 {
			rec.bootTime = bootTime
		}
	}
	if had {
		l.records[idx] = rec
	} else {
		l.records = append(l.records, rec)
	}
	l.lastSavedAt = now
	l.gen++
	l.mu.Unlock()
	l.persist(ctx, save, logf)
	return outage, rebooted, shouldSweep, prevOnline
}

// MarkSwept advances the persisted swept watermark only after a sweep finishes cleanly.
func (l *Ledger) MarkSwept(ctx context.Context, id string, connectedAt time.Time, bootTime int64, now time.Time, save SaveSettingFunc, logf func(string, ...any)) {
	l.mu.Lock()
	if i := l.indexLocked(id); i >= 0 {
		if bootTime > 0 {
			l.records[i].bootTime = bootTime
		}
		advanceTo := now
		if advanceTo.IsZero() {
			advanceTo = connectedAt
		}
		if advanceTo.After(l.records[i].lastOnline) {
			l.records[i].lastOnline = advanceTo
		}
		l.records[i].sweepPending = false
		l.records[i].sweptConnAt = connectedAt
		l.records[i].sweptBootAt = bootTime
	}
	l.lastSavedAt = now
	l.gen++
	l.mu.Unlock()
	l.persist(ctx, save, logf)
}
