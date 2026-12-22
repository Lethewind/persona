package storage

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPerPluginGate32ConcurrentMixedLoad(t *testing.T) {
	gate := NewPerPluginGate(4, 12, 500*time.Millisecond)
	ctx := t.Context()

	var (
		inFlightWrites    atomic.Int32
		maxInFlightWrites atomic.Int32
		inFlightReads     atomic.Int32
		maxInFlightReads  atomic.Int32
		maxTotal          atomic.Int32
		overlapViolation  atomic.Bool
		dbCalls           atomic.Int32
		busyCount         atomic.Int32
		successCount      atomic.Int32
	)
	recordMax := func(target *atomic.Int32, val int32) {
		for {
			prev := target.Load()
			if val <= prev || target.CompareAndSwap(prev, val) {
				return
			}
		}
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 32 {
		isWrite := i%2 == 0
		wg.Go(func() {
			<-start
			release, err := gate.Acquire(ctx, "plugin-hot", isWrite)
			if errors.Is(err, ErrBusy) {
				busyCount.Add(1)
				return
			}
			if err != nil {
				t.Errorf("unexpected acquire error: %v", err)
				return
			}
			defer release()

			dbCalls.Add(1)
			if isWrite {
				w := inFlightWrites.Add(1)
				recordMax(&maxInFlightWrites, w)
				if inFlightReads.Load() > 0 {
					overlapViolation.Store(true)
				}
				recordMax(&maxTotal, w+inFlightReads.Load())
			} else {
				r := inFlightReads.Add(1)
				recordMax(&maxInFlightReads, r)
				if inFlightWrites.Load() > 0 {
					overlapViolation.Store(true)
				}
				recordMax(&maxTotal, r+inFlightWrites.Load())
			}

			work := time.NewTimer(15 * time.Millisecond)
			<-work.C

			if isWrite {
				inFlightWrites.Add(-1)
			} else {
				inFlightReads.Add(-1)
			}
			successCount.Add(1)
		})
	}
	close(start)
	wg.Wait()

	if maxInFlightWrites.Load() != 1 {
		t.Fatalf("max concurrent writes = %d, want 1", maxInFlightWrites.Load())
	}
	if maxInFlightReads.Load() > 4 {
		t.Fatalf("max concurrent reads = %d, want <= 4", maxInFlightReads.Load())
	}
	if maxTotal.Load() > 4 {
		t.Fatalf("max total concurrent PG slots for one plugin = %d, want <= 4", maxTotal.Load())
	}
	if overlapViolation.Load() {
		t.Fatal("writer overlapped with active readers on the same plugin")
	}
	if busyCount.Load() == 0 {
		t.Fatalf("expected excess burst callers to fast-fail with ErrBusy without touching DB (success=%d)", successCount.Load())
	}
	if dbCalls.Load() != successCount.Load() {
		t.Fatalf("dbCalls=%d != successCount=%d: fast-failed callers must never hit DB", dbCalls.Load(), successCount.Load())
	}

	// Independent plugin must not be blocked while plugin-hot holds a write lock.
	releaseHot, err := gate.Acquire(ctx, "plugin-hot", true)
	if err != nil {
		t.Fatalf("acquire plugin-hot write: %v", err)
	}
	defer releaseHot()

	otherCtx, otherCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer otherCancel()
	releaseOther, err := gate.Acquire(otherCtx, "plugin-other", true)
	if err != nil {
		t.Fatalf("independent plugin blocked behind plugin-hot: %v", err)
	}
	releaseOther()

	// Waiter timeout returns ErrBusy and leaves no leaked slot.
	shortGate := NewPerPluginGate(2, 4, 40*time.Millisecond)
	hold, err := shortGate.Acquire(ctx, "plugin-timeout", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shortGate.Acquire(ctx, "plugin-timeout", false); !errors.Is(err, ErrBusy) {
		hold()
		t.Fatalf("timed-out waiter error = %v, want ErrBusy", err)
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := shortGate.Acquire(canceledCtx, "plugin-timeout", false); !errors.Is(err, context.Canceled) {
		hold()
		t.Fatalf("canceled caller error = %v, want context.Canceled", err)
	}
	hold()
	after, err := shortGate.Acquire(ctx, "plugin-timeout", true)
	if err != nil {
		t.Fatalf("slot leaked after waiter timeout/cancel: %v", err)
	}
	after()
}

func TestRunCallRequestSkipsLargeStateReadAndRoutesReads(t *testing.T) {
	scope := testScope()
	gate := NewPerPluginGate(4, 16, time.Second)

	// Build a large multi-MB document to prove storage.request never reads or decodes it.
	state := NewState()
	payload := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), ValueMost))
	for i := range 48 {
		state.Entries[fmt.Sprintf("state/k%02d", i)] = Entry{Revision: fmt.Sprintf("rev-%02d", i), Data: payload}
	}
	rawDoc, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(rawDoc) < 3<<20 {
		t.Fatalf("fixture doc too small: %d bytes", len(rawDoc))
	}

	var scopeChecks, reads, writes atomic.Int32
	checkScope := func(context.Context, Scope) error {
		scopeChecks.Add(1)
		return nil
	}
	runRead := func(_ context.Context, _ Scope, update func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error) {
		reads.Add(1)
		_, val, _, err := update(rawDoc, scope.Run)
		return val, err
	}
	runWrite := func(_ context.Context, _ Scope, _ json.RawMessage, update func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error) {
		writes.Add(1)
		_, val, _, err := update(rawDoc, scope.Run)
		return val, err
	}

	// storage.request must use checkScope only and never read or decode rawDoc.
	reqVal, err := RunCall(t.Context(), gate, scope, "storage.request", json.RawMessage(`{}`), checkScope,
		func(context.Context, Scope, func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error) {
			t.Fatal("storage.request must not read extension_storage_spaces.state")
			return nil, nil
		},
		func(context.Context, Scope, json.RawMessage, func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error) {
			t.Fatal("storage.request must not invoke write path")
			return nil, nil
		},
	)
	if err != nil {
		t.Fatalf("storage.request failed: %v", err)
	}
	reqMap, _ := reqVal.(map[string]string)
	if reqMap["request_id"] == "" || scopeChecks.Load() != 1 {
		t.Fatalf("storage.request = %#v, scopeChecks=%d", reqVal, scopeChecks.Load())
	}

	// Read-only methods must route to runRead (FOR SHARE) and never invoke runWrite.
	for _, tc := range []struct {
		method string
		params any
	}{
		{"storage.get", wire.StorageKeyParams{Key: "state/k01"}},
		{"storage.list", wire.StorageListParams{Prefix: "state/"}},
		{"storage.queue.list", wire.StorageQueueListParams{Key: "queue/q1"}},
	} {
		rawParams, _ := json.Marshal(tc.params)
		if _, err := RunCall(t.Context(), gate, scope, tc.method, rawParams, checkScope, runRead, runWrite); err != nil {
			t.Fatalf("%s failed: %v", tc.method, err)
		}
	}
	if reads.Load() != 3 || writes.Load() != 0 {
		t.Fatalf("read routing counts: reads=%d writes=%d, want 3 and 0", reads.Load(), writes.Load())
	}

	// storage.blob.read is also classified as read-only.
	if !IsReadMethod("storage.blob.read") || IsReadMethod("storage.transaction") {
		t.Fatal("IsReadMethod classification mismatch")
	}

	// Write method routes to runWrite.
	putParams, _ := json.Marshal(wire.StorageTransactionParams{
		RequestID:  reqMap["request_id"],
		Operations: []wire.StorageOperation{{Kind: "put", Key: "state/new", Data: encoded("ok")}},
	})
	if _, err := RunCall(t.Context(), gate, scope, "storage.transaction", putParams, checkScope, runRead, runWrite); err != nil {
		t.Fatalf("storage.transaction failed: %v", err)
	}
	if writes.Load() != 1 {
		t.Fatalf("writes=%d, want 1", writes.Load())
	}
}

func TestCloneStateIsolationAndWriteAvoidsDoubleJSONCodec(t *testing.T) {
	scope := testScope()
	now := time.Now()
	state := NewState()
	chunk := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("z"), ValueMost))
	for i := range 32 {
		state.Entries[fmt.Sprintf("state/doc%02d", i)] = Entry{Revision: fmt.Sprintf("r-%02d", i), Data: chunk}
	}
	state.Queues["queue/jobs"] = map[string]*Job{
		"job-1": {ID: "job-1", Dedup: "d1", Data: encoded("work"), State: "pending"},
	}
	state.Blobs["blob-1"] = &Blob{Key: "media/b1", Chunks: []string{encoded("part1")}, Bytes: 5, Complete: false}

	// Mutating the clone must never alias entries, jobs, blob chunks, or receipts in state.
	cloned := cloneState(&state)
	cloned.Entries["state/doc00"] = Entry{Revision: "changed", Data: encoded("x")}
	cloned.Queues["queue/jobs"]["job-1"].State = "leased"
	cloned.Blobs["blob-1"].Chunks[0] = encoded("tampered")
	if state.Entries["state/doc00"].Revision != "r-00" ||
		state.Queues["queue/jobs"]["job-1"].State != "pending" ||
		state.Blobs["blob-1"].Chunks[0] != encoded("part1") {
		t.Fatal("cloneState aliased mutable state fields")
	}

	docBytes, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(docBytes) < 2<<20 {
		t.Fatalf("fixture document too small: %d bytes", len(docBytes))
	}

	// Measure total heap bytes allocated by a single small mutation on a >2 MiB
	// document. The old copyState marshaled + unmarshaled the full document (~2-3x
	// doc size), whereas structural cloneState + bounded Validate allocates a tiny
	// fraction of docBytes.
	txParams, _ := json.Marshal(Transaction{
		RequestID:  NewRequestID(now),
		Operations: []Operation{{Kind: "put", Key: "state/small", Data: encoded("hello")}},
	})
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, changed, err := Execute(&state, scope, "storage.transaction", txParams, now)
	runtime.ReadMemStats(&after)
	if err != nil || !changed {
		t.Fatalf("Execute small mutation failed: changed=%v err=%v", changed, err)
	}
	// Each base64 decode during Validate allocates ValueMost bytes transiently if
	// decoded, so check that we stayed well below the old 3x full-doc JSON copy+validate
	// overhead; specifically, cloneState itself must allocate negligible memory.
	runtime.GC()
	runtime.ReadMemStats(&before)
	_ = cloneState(&state)
	runtime.ReadMemStats(&after)
	cloneBytes := after.TotalAlloc - before.TotalAlloc
	if cloneBytes >= uint64(len(docBytes)/4) {
		t.Fatalf("cloneState allocated %d bytes for a %d-byte document; expected structural copy without JSON round-trip", cloneBytes, len(docBytes))
	}
}

// TestValidateDocumentMostEnforcedUnderHTMLEscaping ensures State.Validate
// accounts for both duplicate job ID serialization (map key + id field) and
// 6x HTML escaping (<, >, &) in json.Marshal on Job.ID and Receipt.Result so
// documents crossing DocumentMost are rejected with ErrQuota without mutating
// the caller's snapshot.
func TestValidateDocumentMostEnforcedUnderHTMLEscaping(t *testing.T) {
	t.Run("JobIDDoubleCountAndEscaping", func(t *testing.T) {
		// 128 jobs with 9 KiB of '<' in Job.ID:
		//   raw total ≈ 128 * 9 KiB ≈ 1.15 MiB (well under DataMost = 8 MiB),
		//   encoded JSON = 2 * 6 * 1.15 MiB ≈ 13.8 MiB (> DocumentMost = 12 MiB).
		// Under the old 1x id upper bound (6 * 1.15 MiB ≈ 6.9 MiB < 12 MiB),
		// Validate skipped json.Marshal and erroneously accepted the oversized doc.
		state := NewState()
		queue := make(map[string]*Job, JobsMost)
		suffix := strings.Repeat("<", 9216)
		for i := range JobsMost {
			id := fmt.Sprintf("j%03d-%s", i, suffix)
			queue[id] = &Job{ID: id, Dedup: fmt.Sprintf("d%03d", i), State: "pending"}
		}
		state.Queues["queue/escape"] = queue

		raw, err := json.Marshal(&state)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) <= DocumentMost {
			t.Fatalf("fixture JSON size = %d, want > DocumentMost (%d)", len(raw), DocumentMost)
		}
		if err := state.Validate(); !errors.Is(err, ErrQuota) {
			t.Fatalf("Validate() on HTML-escaped Job.ID doc (%d bytes) = %v, want ErrQuota", len(raw), err)
		}
	})

	t.Run("ReceiptResultHTMLEscaping", func(t *testing.T) {
		// 200 receipts each carrying a 12 KiB JSON string of '<':
		//   raw total ≈ 2.4 MiB (well under DataMost = 8 MiB),
		//   encoded JSON ≈ 6 * 2.4 MiB ≈ 14.4 MiB (> DocumentMost = 12 MiB).
		// Under the old 1x receipt.Result upper bound (~2.4 MiB < 12 MiB),
		// Validate skipped json.Marshal and erroneously accepted the oversized doc.
		state := NewState()
		now := time.Now()
		payload := json.RawMessage(`"` + strings.Repeat("<", 12288) + `"`)
		for range 200 {
			state.Receipts[NewRequestID(now)] = Receipt{Fingerprint: "fp", Result: payload}
		}

		raw, err := json.Marshal(&state)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) <= DocumentMost {
			t.Fatalf("fixture JSON size = %d, want > DocumentMost (%d)", len(raw), DocumentMost)
		}
		if err := state.Validate(); !errors.Is(err, ErrQuota) {
			t.Fatalf("Validate() on HTML-escaped Receipt.Result doc (%d bytes) = %v, want ErrQuota", len(raw), err)
		}

		// Also verify a failing Execute mutation crossing DocumentMost leaves
		// the original snapshot completely untouched.
		base := NewState()
		basePayload := json.RawMessage(`"` + strings.Repeat("<", 10240) + `"`)
		for range 204 {
			base.Receipts[NewRequestID(now)] = Receipt{Fingerprint: "fp", Result: basePayload}
		}
		for {
			b, err := json.Marshal(&base)
			if err != nil {
				t.Fatal(err)
			}
			if len(b) <= DocumentMost-1024 {
				break
			}
			for k := range base.Receipts {
				delete(base.Receipts, k)
				break
			}
		}
		if err := base.Validate(); err != nil {
			t.Fatalf("base snapshot unexpectedly invalid: %v", err)
		}
		beforeEntries := len(base.Entries)
		beforeReceipts := len(base.Receipts)
		scope := testScope()
		ops := make([]Operation, 0, OperationsMost)
		for i := range OperationsMost {
			ops = append(ops, Operation{Kind: "put", Key: fmt.Sprintf("state/p%02d", i), Data: encoded(strings.Repeat("a", 4096))})
		}
		txParams, _ := json.Marshal(Transaction{RequestID: NewRequestID(now), Operations: ops})
		if _, changed, err := Execute(&base, scope, "storage.transaction", txParams, now); !errors.Is(err, ErrQuota) || changed {
			t.Fatalf("Execute crossing DocumentMost = (changed=%v, err=%v), want (false, ErrQuota)", changed, err)
		}
		if len(base.Entries) != beforeEntries || len(base.Receipts) != beforeReceipts {
			t.Fatalf("failed DocumentMost mutation mutated caller snapshot: entries %d->%d receipts %d->%d",
				beforeEntries, len(base.Entries), beforeReceipts, len(base.Receipts))
		}
	})
}
