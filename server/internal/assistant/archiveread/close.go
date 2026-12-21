package archiveread

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// Publication protects the one field updated in place in a published record.
// Structural writes still replace the map. The archive gate serializes writers.
type Publication struct {
	mu      sync.RWMutex
	current atomic.Pointer[map[string]Record]
}

// Load identifies the current record set. Hold Read or the archive gate
// while inspecting its members.
func (p *Publication) Load() *map[string]Record { return p.current.Load() }

// Store publishes a new record set while the archive gate is held.
func (p *Publication) Store(records *map[string]Record) { p.current.Store(records) }

type settingWriter interface {
	PutSetting(context.Context, string, any) error
}

// closeUpdate carries a single fenced member to the settings store. Stores
// without member writes can still serialize the existing JSON document.
type closeUpdate struct {
	pub  *Publication
	rows map[string]Record
	key  string
	next Record
}

func (u closeUpdate) ArchiveClose() (string, time.Time, time.Time) {
	return u.key, u.next.ChangedAt, u.next.ClosedAt
}

func (u closeUpdate) MarshalJSON() ([]byte, error) {
	u.pub.mu.Lock()
	defer u.pub.mu.Unlock()
	old := u.rows[u.key]
	u.rows[u.key] = u.next
	defer func() { u.rows[u.key] = old }()
	return json.Marshal(u.rows)
}

// Close persists a completed close without copying all session records.
// Keep the old record visible during storage I/O, including on failure.
func (p *Publication) Close(ctx context.Context, store settingWriter, setting string, records map[string]Record, key string, at time.Time, writes *atomic.Uint64) error {
	if store == nil {
		return errors.New("no database")
	}
	next := records[key]
	next.ClosedAt = at
	if err := store.PutSetting(ctx, setting, closeUpdate{p, records, key, next}); err != nil {
		return err
	}
	p.mu.Lock()
	next.StampWrite(writes.Add(1))
	records[key] = next
	p.Store(&records)
	p.mu.Unlock()
	return nil
}

// Read protects readers of tails that outlive the gate. A zero projection
// carries no publication, as is also the case for a standalone immutable map.
func (p *Publication) Read() func() {
	if p == nil {
		return func() {}
	}
	p.mu.RLock()
	return p.mu.RUnlock
}
