package local

// File operations registry: a bounded, pollable record of long copy/zip/move
// operations. The node owns the RPC lifecycle and its cancellation test hook;
// this package holds the concurrency-safe bookkeeping and state transitions so
// the engine is standalone and testable without a Node.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// FileOperationKeep is how long a settled operation stays briefly so a client
// polling around the long POST's return can read the final state.
const FileOperationKeep = 10 * time.Minute

type fileOperationEntry struct {
	op      proto.FileOperation
	updated time.Time
}

// OperationRegistry tracks in-flight and recently settled file operations.
type OperationRegistry struct {
	mu      sync.Mutex
	entries map[string]*fileOperationEntry
}

// OperationReporter updates one operation's progress and final state.
type OperationReporter struct {
	ops *OperationRegistry
	id  string
}

// Start registers id/kind as a running operation. Ids are unique within the
// registry and bounded to 128 bytes.
func (o *OperationRegistry) Start(id, kind string) (*OperationReporter, error) {
	if len(id) == 0 || len(id) > 128 {
		return nil, fmt.Errorf("operation_id must have 1 to 128 bytes")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	for key, entry := range o.entries {
		if entry.op.State != proto.FileOperationRunning && now.Sub(entry.updated) > FileOperationKeep {
			delete(o.entries, key)
		}
	}
	if o.entries == nil {
		o.entries = map[string]*fileOperationEntry{}
	}
	if _, exists := o.entries[id]; exists {
		return nil, &rpc.Error{Code: proto.CodeExists, Message: "operation id is already in use"}
	}
	o.entries[id] = &fileOperationEntry{op: proto.FileOperation{ID: id, Kind: kind, State: proto.FileOperationRunning}, updated: now}
	return &OperationReporter{ops: o, id: id}, nil
}

// Get returns the operation record for id.
func (o *OperationRegistry) Get(id string) (proto.FileOperation, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	entry, ok := o.entries[id]
	if !ok {
		return proto.FileOperation{}, false
	}
	return entry.op, true
}

// Update applies fn to the operation under the registry lock.
func (r *OperationReporter) Update(fn func(*proto.FileOperation)) {
	if r == nil {
		return
	}
	r.ops.mu.Lock()
	defer r.ops.mu.Unlock()
	if entry := r.ops.entries[r.id]; entry != nil {
		fn(&entry.op)
		entry.updated = time.Now()
	}
}

// Totals sets the total file and byte counts.
func (r *OperationReporter) Totals(files int, bytes int64) {
	r.Update(func(op *proto.FileOperation) { op.FilesTotal, op.BytesTotal = files, bytes })
}

// Bytes adds completed bytes.
func (r *OperationReporter) Bytes(n int64) {
	r.Update(func(op *proto.FileOperation) { op.BytesDone += n })
}

// FileDone increments the completed-file count.
func (r *OperationReporter) FileDone() {
	r.Update(func(op *proto.FileOperation) { op.FilesDone++ })
}

// Finish transitions the operation to done/cancelled/failed from err.
func (r *OperationReporter) Finish(err error) {
	r.Update(func(op *proto.FileOperation) {
		switch {
		case err == nil:
			op.State = proto.FileOperationDone
		case errors.Is(err, context.Canceled):
			op.State = proto.FileOperationCancelled
		default:
			op.State = proto.FileOperationFailed
		}
	})
}
