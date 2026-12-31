package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// statefulRecordHub is a deterministic in-memory implementation of the structured record RPCs. Unlike the minimal
// memoryRecordHub fixture it honours sort-key bounds, paged cursors bound to a collection high-water mark, strict
// revision CAS and fault injection, so record_store behaviour can be exercised without a database.
type statefulRecord struct {
	key      string
	revision int64
	sortKey  []byte
	data     []byte
}

type statefulRecordHub struct {
	mu       sync.Mutex
	rows     map[string]map[string]statefulRecord
	high     map[string]int64
	requests int
	pageSize int

	snapshotHigh         bool
	staleCursorConflicts int
	commitConflicts      int
	lostReplies          int
	invalidateAfterPage  int
	commitState          string
	scanErr              error

	scanCalls          int
	cursorConflicts    int
	commitConflictHits int
	lostReplyCount     int
	lowerB64Calls      []string
}

func newStatefulRecordHub() *statefulRecordHub {
	return &statefulRecordHub{
		rows: map[string]map[string]statefulRecord{},
		high: map[string]int64{},
	}
}

func (h *statefulRecordHub) StorageRequest(context.Context) (wire.StorageRequestResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.requests++
	return wire.StorageRequestResult{RequestID: fmt.Sprintf("1760000000000:hubtest%08d", h.requests)}, nil
}

func (h *statefulRecordHub) RecordsGet(_ context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	result := wire.RecordsGetResult{HighSeq: "0", Consumed: len(p.Keys)}
	for _, key := range p.Keys {
		row, ok := h.rows[p.Collection][key]
		lookup := wire.RecordLookup{Key: key, Found: ok}
		if ok {
			lookup.Record = statefulWireRecord(row)
		}
		result.Results = append(result.Results, lookup)
	}
	return result, nil
}

func statefulWireRecord(row statefulRecord) *wire.StorageRecord {
	revision := strconv.FormatInt(row.revision, 10)
	return &wire.StorageRecord{
		Key: row.key, Revision: revision, Seq: revision,
		SortKeyB64: base64.StdEncoding.EncodeToString(row.sortKey),
		DataB64:    base64.StdEncoding.EncodeToString(row.data),
	}
}

func (h *statefulRecordHub) RecordsScan(_ context.Context, p wire.RecordsScanParams) (wire.RecordsScanResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.scanCalls++
	if h.scanErr != nil {
		return wire.RecordsScanResult{}, h.scanErr
	}
	if p.Order != "sort_asc" && p.Order != "sort_desc" {
		return wire.RecordsScanResult{}, ext.ErrRecordInvalid
	}
	limit := p.Limit
	if limit <= 0 || limit > ext.RecordScanLimit {
		return wire.RecordsScanResult{}, ext.ErrRecordInvalid
	}
	var lower []byte
	if p.LowerB64 != "" {
		decoded, err := base64.StdEncoding.Strict().DecodeString(p.LowerB64)
		if err != nil || len(decoded) > ext.RecordSortKeyBytes {
			return wire.RecordsScanResult{}, ext.ErrRecordInvalid
		}
		lower = decoded
		h.lowerB64Calls = append(h.lowerB64Calls, p.LowerB64)
	}
	rows := make([]statefulRecord, 0, len(h.rows[p.Collection]))
	for _, row := range h.rows[p.Collection] {
		if lower != nil && bytes.Compare(row.sortKey, lower) < 0 {
			continue
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		order := bytes.Compare(rows[i].sortKey, rows[j].sortKey)
		if order == 0 {
			if p.Order == "sort_desc" {
				return rows[i].key > rows[j].key
			}
			return rows[i].key < rows[j].key
		}
		if p.Order == "sort_desc" {
			return order > 0
		}
		return order < 0
	})
	currentHigh := h.high[p.Collection]
	offset := 0
	if p.Cursor != "" {
		parts := strings.Split(p.Cursor, "|")
		if len(parts) != 5 || parts[0] != p.Collection || parts[1] != p.Order || parts[2] != p.LowerB64 {
			return wire.RecordsScanResult{}, ext.ErrRecordInvalid
		}
		boundHigh, err := strconv.ParseInt(parts[4], 10, 64)
		if err != nil {
			return wire.RecordsScanResult{}, ext.ErrRecordInvalid
		}
		if h.staleCursorConflicts > 0 {
			h.staleCursorConflicts--
			h.cursorConflicts++
			return wire.RecordsScanResult{}, &ext.Error{Code: "storage_conflict", Message: "cursor stale"}
		}
		if h.snapshotHigh && boundHigh != currentHigh {
			h.cursorConflicts++
			return wire.RecordsScanResult{}, &ext.Error{Code: "storage_conflict", Message: "snapshot moved"}
		}
		offset, err = strconv.Atoi(parts[3])
		if err != nil || offset < 0 || offset > len(rows) {
			return wire.RecordsScanResult{}, ext.ErrRecordInvalid
		}
	}
	if h.pageSize > 0 && h.pageSize < limit {
		limit = h.pageSize
	}
	end := min(offset+limit, len(rows))
	result := wire.RecordsScanResult{HighSeq: strconv.FormatInt(currentHigh, 10)}
	for _, row := range rows[offset:end] {
		result.Records = append(result.Records, *statefulWireRecord(row))
	}
	if end < len(rows) {
		result.HasMore = true
		result.NextCursor = strings.Join([]string{
			p.Collection, p.Order, p.LowerB64, strconv.Itoa(end), strconv.FormatInt(currentHigh, 10),
		}, "|")
		if p.Cursor == "" && h.invalidateAfterPage > 0 {
			h.invalidateAfterPage--
			h.high[p.Collection]++
		}
	}
	return result, nil
}

func (h *statefulRecordHub) RecordsCommit(_ context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if batch.RequestID == "" || len(batch.Ops) == 0 {
		return wire.RecordsCommitResult{}, ext.ErrRecordInvalid
	}
	if h.commitConflicts > 0 {
		h.commitConflicts--
		h.commitConflictHits++
		return wire.RecordsCommitResult{}, &ext.Error{Code: "storage_conflict", Message: "injected conflict"}
	}
	type pendingWrite struct {
		collection string
		key        string
		remove     bool
		sortKey    []byte
		data       []byte
	}
	writes := make([]pendingWrite, 0, len(batch.Ops))
	seen := make(map[string]struct{}, len(batch.Ops))
	for _, op := range batch.Ops {
		if op.Collection == "" || op.Key == "" || len(op.Key) > ext.RecordKeyBytes {
			return wire.RecordsCommitResult{}, ext.ErrRecordInvalid
		}
		identity := op.Collection + "\x00" + op.Key
		if _, duplicate := seen[identity]; duplicate {
			return wire.RecordsCommitResult{}, ext.ErrRecordInvalid
		}
		seen[identity] = struct{}{}
		expected, err := strconv.ParseInt(op.ExpectedRevision, 10, 64)
		if err != nil || expected < 0 {
			return wire.RecordsCommitResult{}, ext.ErrRecordInvalid
		}
		current, exists := h.rows[op.Collection][op.Key]
		matches := expected == 0 && !exists || expected > 0 && exists && current.revision == expected
		switch op.Op {
		case "put":
			if op.SortKeyB64 == nil || op.DataB64 == nil {
				return wire.RecordsCommitResult{}, ext.ErrRecordInvalid
			}
			sortKey, err := base64.StdEncoding.Strict().DecodeString(*op.SortKeyB64)
			if err != nil || len(sortKey) > ext.RecordSortKeyBytes {
				return wire.RecordsCommitResult{}, ext.ErrRecordInvalid
			}
			data, err := base64.StdEncoding.Strict().DecodeString(*op.DataB64)
			if err != nil || len(data) > ext.RecordValueBytes {
				return wire.RecordsCommitResult{}, ext.ErrRecordInvalid
			}
			if !matches {
				return wire.RecordsCommitResult{}, &ext.Error{Code: "storage_conflict", Message: "revision mismatch"}
			}
			writes = append(writes, pendingWrite{collection: op.Collection, key: op.Key, sortKey: sortKey, data: data})
		case "remove":
			if op.SortKeyB64 != nil || op.DataB64 != nil {
				return wire.RecordsCommitResult{}, ext.ErrRecordInvalid
			}
			if !exists || expected == 0 || !matches {
				return wire.RecordsCommitResult{}, &ext.Error{Code: "storage_conflict", Message: "revision mismatch"}
			}
			writes = append(writes, pendingWrite{collection: op.Collection, key: op.Key, remove: true})
		case "check":
			if !matches {
				return wire.RecordsCommitResult{}, &ext.Error{Code: "storage_conflict", Message: "revision mismatch"}
			}
		default:
			return wire.RecordsCommitResult{}, ext.ErrRecordInvalid
		}
	}
	state := "committed"
	if h.commitState != "" {
		state = h.commitState
	}
	result := wire.RecordsCommitResult{RequestID: batch.RequestID, State: state, NextPart: 1}
	if state != "committed" {
		return result, nil
	}
	for _, write := range writes {
		h.high[write.collection]++
		if write.remove {
			delete(h.rows[write.collection], write.key)
			continue
		}
		if h.rows[write.collection] == nil {
			h.rows[write.collection] = map[string]statefulRecord{}
		}
		h.rows[write.collection][write.key] = statefulRecord{
			key: write.key, revision: h.high[write.collection], sortKey: write.sortKey, data: write.data,
		}
	}
	if h.lostReplies > 0 {
		h.lostReplies--
		h.lostReplyCount++
		return wire.RecordsCommitResult{}, errors.New("reply lost after commit")
	}
	return result, nil
}

func (h *statefulRecordHub) count(collection string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.rows[collection])
}

func (h *statefulRecordHub) snapshot(collection string) map[string]statefulRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]statefulRecord, len(h.rows[collection]))
	for key, row := range h.rows[collection] {
		copied := row
		copied.sortKey = append([]byte(nil), row.sortKey...)
		copied.data = append([]byte(nil), row.data...)
		out[key] = copied
	}
	return out
}

func (h *statefulRecordHub) mutate(collection, key string, change func(*statefulRecord)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	row, ok := h.rows[collection][key]
	if !ok {
		return
	}
	change(&row)
	h.rows[collection][key] = row
}

func newStatefulStore(t *testing.T, hub *statefulRecordHub) *hubRecordStore {
	t.Helper()
	store, err := newHubRecordStore(hub, testRecordScope())
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func newStatefulService(t *testing.T, store *hubRecordStore, options ...Option) *Service {
	t.Helper()
	base := []Option{
		WithClock(func() time.Time { return testCurrentTime }),
		WithCaptureIDs(idSequence()),
	}
	base = append(base, options...)
	service, err := NewService(testRecordScope(), store, base...)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func insertStatefulCapture(t *testing.T, store *hubRecordStore, hub *statefulRecordHub, id, op string, created time.Time) Capture {
	t.Helper()
	capture := testRecordCapture(id, op, created)
	if _, createdNow, err := store.Insert(t.Context(), testRecordScope(), capture); err != nil || !createdNow {
		t.Fatalf("Insert(%s): created=%v err=%v", id, createdNow, err)
	}
	return capture
}

func TestHubRecordStorePagingLowerBoundAndOrder(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	hub := newStatefulRecordHub()
	hub.pageSize = 2
	hub.snapshotHigh = true
	store := newStatefulStore(t, hub)
	base := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	since := base.Add(2 * time.Hour)

	// Capture 0 is the newest by creation time but its filing predates the window, so the inclusive lower bound must
	// exclude it even though it would otherwise sort first.
	createdAt := func(i int) time.Time {
		if i == 0 {
			return base.Add(100 * time.Minute)
		}
		return base.Add(time.Duration(i) * time.Minute)
	}
	for i := range 7 {
		id := fmt.Sprintf("cap_order_%d", i)
		op := fmt.Sprintf("op-order-000000%d", i)
		insertStatefulCapture(t, store, hub, id, op, createdAt(i))
		if _, err := store.SaveClassification(ctx, scope, CaptureID(id), Classification{
			Tagged: true, Title: fmt.Sprintf("Item %d", i),
		}, false, base.Add(30*time.Minute)); err != nil {
			t.Fatal(err)
		}
		filedAt := since.Add(time.Duration(i-1) * time.Minute)
		if i == 0 {
			filedAt = since.Add(-time.Nanosecond)
		}
		if err := store.SettleFiling(ctx, scope, CaptureID(id), &FiledTo{Ref: "docs/captures-" + id}, filedAt); err != nil {
			t.Fatal(err)
		}
	}

	limited, err := store.List(ctx, scope, Filter{Statuses: []Status{StatusFiled}, UpdatedSince: since, Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	wantLower := base64.StdEncoding.EncodeToString(captureSortKey(since))
	if len(hub.lowerB64Calls) == 0 || hub.lowerB64Calls[0] != wantLower {
		t.Fatalf("filed window scan lower bound = %v, want %s", hub.lowerB64Calls, wantLower)
	}
	wantLimited := []CaptureID{"cap_order_6", "cap_order_5", "cap_order_4"}
	if len(limited) != len(wantLimited) {
		t.Fatalf("limited rows = %d, want %d", len(limited), len(wantLimited))
	}
	for i, want := range wantLimited {
		if limited[i].ID != want {
			t.Fatalf("limited[%d] = %s, want %s", i, limited[i].ID, want)
		}
	}
	all, err := store.List(ctx, scope, Filter{Statuses: []Status{StatusFiled}, UpdatedSince: since, Limit: 0})
	if err != nil {
		t.Fatal(err)
	}
	wantAll := []CaptureID{"cap_order_6", "cap_order_5", "cap_order_4", "cap_order_3", "cap_order_2", "cap_order_1"}
	if len(all) != len(wantAll) {
		t.Fatalf("unlimited rows = %d, want %d", len(all), len(wantAll))
	}
	for i, want := range wantAll {
		if all[i].ID != want {
			t.Fatalf("all[%d] = %s, want %s", i, all[i].ID, want)
		}
	}
	withLimit, err := store.List(ctx, scope, Filter{Statuses: []Status{StatusFiled}, UpdatedSince: since, Limit: 10})
	if err != nil || len(withLimit) != len(wantAll) {
		t.Fatalf("limit 10 rows = %d err=%v", len(withLimit), err)
	}
	if hub.scanCalls < 3 {
		t.Fatalf("filed listing did not page through the store: scanCalls=%d", hub.scanCalls)
	}

	// Active rows are ordered newest-created first and bounded before matching the limit.
	for i := range 4 {
		id := fmt.Sprintf("cap_active_%d", i)
		insertStatefulCapture(t, store, hub, id, fmt.Sprintf("op-active-00000%d", i), base.Add(time.Duration(10+i)*time.Minute))
	}
	activeRows, err := store.List(ctx, scope, Filter{Statuses: ActiveStatuses(), Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []CaptureID{"cap_active_3", "cap_active_2", "cap_active_1"} {
		if len(activeRows) <= i || activeRows[i].ID != want {
			t.Fatalf("active[%d] = %+v, want %s", i, activeRows, want)
		}
	}
	service := newStatefulService(t, store)
	active, err := service.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if active.Waiting != 4 || active.New != 4 || active.Sensitive != 4 || active.Safe != 0 || active.More || len(active.Entries) != 0 {
		t.Fatalf("active summary = %+v", active)
	}

	// Pending work is oldest-first across pages; non-positive limits are no-ops.
	pending, err := store.Pending(ctx, scope, 2)
	if err != nil || len(pending) != 2 || pending[0].ID != "cap_active_0" || pending[1].ID != "cap_active_1" {
		t.Fatalf("pending = %+v err=%v", pending, err)
	}
	if rows, err := store.Pending(ctx, scope, 0); err != nil || rows != nil {
		t.Fatalf("pending limit 0 = %+v err=%v", rows, err)
	}
	if rows, err := store.Pending(ctx, scope, -1); err != nil || rows != nil {
		t.Fatalf("pending limit -1 = %+v err=%v", rows, err)
	}
	for i := range 4 {
		id := CaptureID(fmt.Sprintf("cap_active_%d", i))
		if _, err := store.SaveClassification(ctx, scope, id, Classification{Tagged: true, Title: "Active"}, false, base.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	filings, err := store.PendingFilings(ctx, scope, 2)
	if err != nil || len(filings) != 2 || filings[0].ID != "cap_active_0" || filings[1].ID != "cap_active_1" {
		t.Fatalf("pending filings = %+v err=%v", filings, err)
	}
	if rows, err := store.PendingFilings(ctx, scope, 0); err != nil || rows != nil {
		t.Fatalf("pending filings limit 0 = %+v err=%v", rows, err)
	}

	for i := range 3 {
		id := fmt.Sprintf("cap_notice_%d", i)
		op := fmt.Sprintf("op-notice-00000%d", i)
		insertStatefulCapture(t, store, hub, id, op, base.Add(time.Duration(20+i)*time.Minute))
		if _, err := store.SaveClassification(ctx, scope, CaptureID(id), Classification{Tagged: true, Title: "Notice"}, true, base.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	notices, err := store.PendingNotices(ctx, scope, 2)
	if err != nil || len(notices) != 2 || notices[0].ID != "cap_notice_0" || notices[1].ID != "cap_notice_1" {
		t.Fatalf("pending notices = %+v err=%v", notices, err)
	}
	if rows, err := store.PendingNotices(ctx, scope, -5); err != nil || rows != nil {
		t.Fatalf("pending notices negative limit = %+v err=%v", rows, err)
	}
}

func TestHubRecordStoreScanCursorRetriesAndSnapshotConflicts(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	hub := newStatefulRecordHub()
	hub.pageSize = 2
	hub.snapshotHigh = true
	store := newStatefulStore(t, hub)
	base := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)
	for i := range 5 {
		insertStatefulCapture(t, store, hub, fmt.Sprintf("cap_scan_%d", i), fmt.Sprintf("op-scan-000000%d", i), base.Add(time.Duration(i)*time.Minute))
	}

	hub.staleCursorConflicts = 2
	rows, err := store.List(ctx, scope, Filter{Statuses: ActiveStatuses(), Limit: 10})
	if err != nil || len(rows) != 5 {
		t.Fatalf("scan after two stale cursors = %d err=%v", len(rows), err)
	}
	if hub.cursorConflicts != 2 {
		t.Fatalf("cursor conflicts = %d, want 2", hub.cursorConflicts)
	}

	hub.staleCursorConflicts = maxScanAttempts
	before := hub.cursorConflicts
	if _, err := store.List(ctx, scope, Filter{Statuses: ActiveStatuses(), Limit: 10}); err == nil || !strings.Contains(err.Error(), "kept conflicting") {
		t.Fatalf("persistent cursor conflicts err = %v", err)
	}
	if hub.cursorConflicts-before != maxScanAttempts {
		t.Fatalf("persistent retries = %d, want %d", hub.cursorConflicts-before, maxScanAttempts)
	}

	// A write between pages moves the high-water mark, invalidating the first page cursor once; the scan retries
	// from a fresh snapshot and returns every row.
	hub.invalidateAfterPage = 1
	before = hub.cursorConflicts
	rows, err = store.List(ctx, scope, Filter{Statuses: ActiveStatuses(), Limit: 10})
	if err != nil || len(rows) != 5 {
		t.Fatalf("scan after snapshot move = %d err=%v", len(rows), err)
	}
	if hub.cursorConflicts-before != 1 {
		t.Fatalf("snapshot conflict count = %d, want 1", hub.cursorConflicts-before)
	}

	// A cursor issued before a concurrent write is rejected with storage_conflict.
	first, err := hub.RecordsScan(ctx, wire.RecordsScanParams{Collection: recordCollectionActive, Order: "sort_desc", Limit: 1})
	if err != nil || first.NextCursor == "" {
		t.Fatalf("first page = %+v err=%v", first, err)
	}
	insertStatefulCapture(t, store, hub, "cap_scan_new", "op-scan-new-0001", base.Add(time.Hour))
	if _, err := hub.RecordsScan(ctx, wire.RecordsScanParams{
		Collection: recordCollectionActive, Order: "sort_desc", Limit: 1, Cursor: first.NextCursor,
	}); err == nil || !isRecordConflict(err) {
		t.Fatalf("stale snapshot cursor err = %v, want storage_conflict", err)
	}

	// Non-conflict scan failures are returned without retrying, and cancellation stops before the RPC.
	callsBefore := hub.scanCalls
	hub.scanErr = errors.New("scan backend failed")
	if _, err := store.List(ctx, scope, Filter{Statuses: ActiveStatuses(), Limit: 10}); err == nil || err.Error() != "scan backend failed" {
		t.Fatalf("non-conflict scan err = %v", err)
	}
	if hub.scanCalls-callsBefore != 1 {
		t.Fatalf("non-conflict scan attempts = %d, want 1", hub.scanCalls-callsBefore)
	}
	hub.scanErr = nil
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	callsBefore = hub.scanCalls
	if _, err := store.List(canceled, scope, Filter{Statuses: ActiveStatuses(), Limit: 10}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled scan err = %v", err)
	}
	if hub.scanCalls != callsBefore {
		t.Fatalf("canceled scan still issued %d RPCs", hub.scanCalls-callsBefore)
	}
}

type repeatingScanHub struct {
	*statefulRecordHub
	nextCursor string
	hasMore    bool
}

func (h *repeatingScanHub) RecordsScan(ctx context.Context, p wire.RecordsScanParams) (wire.RecordsScanResult, error) {
	if p.Cursor == "" {
		result, err := h.statefulRecordHub.RecordsScan(ctx, p)
		if err != nil {
			return result, err
		}
		if h.hasMore {
			result.HasMore = true
			result.NextCursor = h.nextCursor
		}
		return result, nil
	}
	return wire.RecordsScanResult{HasMore: true, NextCursor: p.Cursor}, nil
}

func TestHubRecordStoreScanCursorLoopAndMissingCursor(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	base := time.Date(2026, 12, 28, 11, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		hub  *repeatingScanHub
		want string
	}{
		{"repeated cursor", &repeatingScanHub{statefulRecordHub: newStatefulRecordHub(), nextCursor: "same", hasMore: true}, "repeated a cursor"},
		{"missing cursor", &repeatingScanHub{statefulRecordHub: newStatefulRecordHub(), nextCursor: "", hasMore: true}, "without a cursor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newStatefulStore(t, tc.hub.statefulRecordHub)
			insertStatefulCapture(t, store, tc.hub.statefulRecordHub, "cap_cursor", "op-cursor-00001", base)
			hub := &repeatingScanHub{statefulRecordHub: tc.hub.statefulRecordHub, nextCursor: tc.hub.nextCursor, hasMore: tc.hub.hasMore}
			wrapped, err := newHubRecordStore(hub, scope)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := wrapped.List(ctx, scope, Filter{Statuses: ActiveStatuses(), Limit: 10}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

type recordsGetOverrideHub struct {
	*statefulRecordHub
	get func(context.Context, wire.RecordsGetParams) (wire.RecordsGetResult, error)
}

func (h *recordsGetOverrideHub) RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	return h.get(ctx, p)
}

func TestHubRecordStoreCorruptionAndLookupFailures(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	newCaptureStore := func(t *testing.T) (*statefulRecordHub, *hubRecordStore, Capture) {
		t.Helper()
		hub := newStatefulRecordHub()
		store := newStatefulStore(t, hub)
		capture := insertStatefulCapture(t, store, hub, "cap_corrupt", "op-corrupt-00001", base)
		return hub, store, capture
	}

	for _, tc := range []struct {
		name       string
		collection string
		revision   string
		run        func(*hubRecordStore, Capture) error
	}{
		{"main empty revision", recordCollectionCaptures, "", func(s *hubRecordStore, c Capture) error {
			_, err := s.SaveClassification(ctx, scope, c.ID, Classification{Tagged: true}, false, base)
			return err
		}},
		{"main zero revision", recordCollectionCaptures, "0", func(s *hubRecordStore, c Capture) error {
			_, err := s.SaveClassification(ctx, scope, c.ID, Classification{Tagged: true}, false, base)
			return err
		}},
		{"main negative revision", recordCollectionCaptures, "-1", func(s *hubRecordStore, c Capture) error {
			_, err := s.SaveClassification(ctx, scope, c.ID, Classification{Tagged: true}, false, base)
			return err
		}},
		{"main text revision", recordCollectionCaptures, "abc", func(s *hubRecordStore, c Capture) error {
			_, err := s.SaveClassification(ctx, scope, c.ID, Classification{Tagged: true}, false, base)
			return err
		}},
		{"active revision", recordCollectionActive, "0", func(s *hubRecordStore, c Capture) error {
			_, err := s.SaveClassification(ctx, scope, c.ID, Classification{Tagged: true}, false, base)
			return err
		}},
		{"pending revision", recordCollectionPending, "-3", func(s *hubRecordStore, c Capture) error {
			return s.FailClassification(ctx, scope, c.ID, base)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, _, capture := newCaptureStore(t)
			// Production parses the revision string from the wire record, so the wrapper serves the corrupt text.
			wrapped := &corruptRevisionHub{
				statefulRecordHub: hub,
				collection:        tc.collection,
				key:               string(capture.ID),
				revision:          tc.revision,
			}
			corruptStore, err := newHubRecordStore(wrapped, scope)
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.run(corruptStore, capture); err == nil {
				t.Fatalf("%s accepted a corrupt revision %q", tc.name, tc.revision)
			}
		})
	}

	t.Run("corrupt main payloads", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			data []byte
		}{
			{"invalid json", []byte("{")},
			{"missing id", []byte(`{"status":"new"}`)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				hub, store, capture := newCaptureStore(t)
				hub.mutate(recordCollectionCaptures, string(capture.ID), func(row *statefulRecord) { row.data = tc.data })
				if _, _, err := store.GetByOperation(ctx, scope, capture.ClientOperationID); err == nil {
					t.Fatalf("%s accepted", tc.name)
				}
			})
		}
		hub, _, capture := newCaptureStore(t)
		wrapped := &rawDataHub{statefulRecordHub: hub, collection: recordCollectionCaptures, key: string(capture.ID), dataB64: "YQ"}
		corruptStore, err := newHubRecordStore(wrapped, scope)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := corruptStore.GetByOperation(ctx, scope, capture.ClientOperationID); err == nil {
			t.Fatal("non-canonical base64 accepted")
		}
	})

	t.Run("corrupt operation index", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			data []byte
		}{
			{"invalid json", []byte("{")},
			{"missing capture id", []byte(`{}`)},
			{"missing capture record", []byte(`{"capture_id":"cap_missing"}`)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				hub, store, capture := newCaptureStore(t)
				hub.mutate(recordCollectionOperations, string(capture.ClientOperationID), func(row *statefulRecord) { row.data = tc.data })
				if _, _, err := store.GetByOperation(ctx, scope, capture.ClientOperationID); err == nil {
					t.Fatalf("%s accepted", tc.name)
				}
			})
		}
	})

	t.Run("corrupt lookup shapes", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			get  func(context.Context, wire.RecordsGetParams) (wire.RecordsGetResult, error)
		}{
			{"found without record", func(_ context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
				return wire.RecordsGetResult{Results: []wire.RecordLookup{{Key: p.Keys[0], Found: true}}}, nil
			}},
			{"mismatched key", func(_ context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
				return wire.RecordsGetResult{Results: []wire.RecordLookup{{Key: p.Keys[0], Found: true, Record: &wire.StorageRecord{Key: "other", Revision: "1"}}}}, nil
			}},
			{"empty results", func(context.Context, wire.RecordsGetParams) (wire.RecordsGetResult, error) {
				return wire.RecordsGetResult{}, nil
			}},
			{"two results", func(_ context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
				return wire.RecordsGetResult{Results: []wire.RecordLookup{{Key: p.Keys[0]}, {Key: p.Keys[0]}}}, nil
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				hub, _, capture := newCaptureStore(t)
				override := &recordsGetOverrideHub{statefulRecordHub: hub, get: tc.get}
				store, err := newHubRecordStore(override, scope)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := store.GetByOperation(ctx, scope, capture.ClientOperationID); err == nil {
					t.Fatalf("%s accepted", tc.name)
				}
			})
		}
	})

	t.Run("non-committed batch state", func(t *testing.T) {
		hub, store, capture := newCaptureStore(t)
		hub.commitState = "staging"
		if _, err := store.SaveClassification(ctx, scope, capture.ID, Classification{Tagged: true}, false, base); err == nil {
			t.Fatal("staging result accepted as committed")
		}
		if row, _, err := store.GetByOperation(ctx, scope, capture.ClientOperationID); err != nil || row.Status != StatusNew {
			t.Fatalf("row changed after staging result: %+v err=%v", row, err)
		}
	})
}

type corruptRevisionHub struct {
	*statefulRecordHub
	collection string
	key        string
	revision   string
}

func (h *corruptRevisionHub) RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	result, err := h.statefulRecordHub.RecordsGet(ctx, p)
	if err != nil {
		return result, err
	}
	for i := range result.Results {
		lookup := &result.Results[i]
		if lookup.Found && lookup.Record != nil && p.Collection == h.collection && lookup.Record.Key == h.key {
			copied := *lookup.Record
			copied.Revision = h.revision
			lookup.Record = &copied
		}
	}
	return result, nil
}

type rawDataHub struct {
	*statefulRecordHub
	collection string
	key        string
	dataB64    string
}

func (h *rawDataHub) RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	result, err := h.statefulRecordHub.RecordsGet(ctx, p)
	if err != nil {
		return result, err
	}
	for i := range result.Results {
		lookup := &result.Results[i]
		if lookup.Found && lookup.Record != nil && p.Collection == h.collection && lookup.Record.Key == h.key {
			copied := *lookup.Record
			copied.DataB64 = h.dataB64
			lookup.Record = &copied
		}
	}
	return result, nil
}

func TestHubRecordStoreScopeInsertAndSizeBoundaries(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	base := time.Date(2026, 12, 28, 12, 30, 0, 0, time.UTC)

	if _, err := newHubRecordStore(nil, scope); !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("nil hub err = %v", err)
	}
	if _, err := newHubRecordStore(newStatefulRecordHub(), Scope{Owner: "owner"}); err == nil {
		t.Fatal("incomplete scope accepted")
	}

	hub := newStatefulRecordHub()
	store := newStatefulStore(t, hub)
	capture := insertStatefulCapture(t, store, hub, "cap_scope", "op-scope-000001", base)
	for _, other := range []Scope{otherOwner, otherInstall, {Owner: "bad\nname", Installation: scope.Installation}} {
		if _, _, err := store.Insert(ctx, other, capture); err == nil {
			t.Fatalf("Insert accepted scope %+v", other)
		}
		if _, _, err := store.GetByOperation(ctx, other, capture.ClientOperationID); err == nil {
			t.Fatalf("GetByOperation accepted scope %+v", other)
		}
		if _, err := store.List(ctx, other, Filter{Limit: 1}); err == nil {
			t.Fatalf("List accepted scope %+v", other)
		}
		if _, err := store.Pending(ctx, other, 1); err == nil {
			t.Fatalf("Pending accepted scope %+v", other)
		}
		if _, err := store.SaveClassification(ctx, other, capture.ID, Classification{Tagged: true}, false, base); err == nil {
			t.Fatalf("SaveClassification accepted scope %+v", other)
		}
	}

	// Duplicate operation IDs return the winner without creating a second row.
	duplicate := testRecordCapture("cap_scope_other", string(capture.ClientOperationID), base.Add(time.Minute))
	winner, createdNow, err := store.Insert(ctx, scope, duplicate)
	if err != nil || createdNow || winner.ID != capture.ID {
		t.Fatalf("duplicate Insert = %+v created=%v err=%v", winner, createdNow, err)
	}

	// A record that would exceed the reserved headroom is rejected before commit; 32 KiB of angle brackets stays
	// well within the limit because records are encoded without HTML escaping.
	large := testRecordCapture("cap_large", "op-large-000001", base)
	large.Text = strings.Repeat("<", textMost)
	if _, createdNow, err := store.Insert(ctx, scope, large); err != nil || !createdNow {
		t.Fatalf("large note Insert created=%v err=%v", createdNow, err)
	}
	bomb := testRecordCapture("cap_bomb", "op-bomb-0000001", base)
	bomb.Text = strings.Repeat("\x01", 14000)
	if _, _, err := store.Insert(ctx, scope, bomb); !errors.Is(err, ErrInvalidCapture) {
		t.Fatalf("oversized encoded Insert err = %v, want ErrInvalidCapture", err)
	}

	// A commit conflict on a fresh Insert is retried by the client with the same operation ID; a lost reply is
	// reconciled by reading the committed winner.
	conflictHub := newStatefulRecordHub()
	conflictStore := newStatefulStore(t, conflictHub)
	conflictHub.commitConflicts = 1
	candidate := testRecordCapture("cap_conflict", "op-conflict-0001", base)
	if _, _, err := conflictStore.Insert(ctx, scope, candidate); err == nil {
		t.Fatal("Insert succeeded despite injected commit conflict")
	}
	if _, createdNow, err := conflictStore.Insert(ctx, scope, candidate); err != nil || !createdNow {
		t.Fatalf("Insert retry created=%v err=%v", createdNow, err)
	}

	lostHub := newStatefulRecordHub()
	lostStore := newStatefulStore(t, lostHub)
	lostHub.lostReplies = 1
	lostCandidate := testRecordCapture("cap_lost", "op-lost-0000001", base)
	if _, _, err := lostStore.Insert(ctx, scope, lostCandidate); err == nil {
		t.Fatal("Insert acknowledged a lost commit reply")
	}
	recovered, createdNow, err := lostStore.Insert(ctx, scope, lostCandidate)
	if err != nil || createdNow || recovered.ID != lostCandidate.ID {
		t.Fatalf("Insert after lost reply = %+v created=%v err=%v", recovered, createdNow, err)
	}
	if lostHub.count(recordCollectionCaptures) != 1 || lostHub.count(recordCollectionActive) != 1 ||
		lostHub.count(recordCollectionPending) != 1 || lostHub.count(recordCollectionOperations) != 1 {
		t.Fatalf("lost reply left torn indexes: captures=%d active=%d pending=%d operations=%d",
			lostHub.count(recordCollectionCaptures), lostHub.count(recordCollectionActive),
			lostHub.count(recordCollectionPending), lostHub.count(recordCollectionOperations))
	}

	if _, err := store.SaveClassification(ctx, scope, "cap_absent", Classification{Tagged: true}, false, base); !errors.Is(err, ErrCaptureNotFound) {
		t.Fatalf("missing capture err = %v, want ErrCaptureNotFound", err)
	}
	if err := store.SettleFiling(ctx, scope, capture.ID, nil, base); err != nil {
		t.Fatalf("SettleFiling on non-sorted row err = %v", err)
	}
	if row, _, err := store.GetByOperation(ctx, scope, capture.ClientOperationID); err != nil || row.FileAttempts != 0 || row.Status != StatusNew {
		t.Fatalf("SettleFiling on new row changed it: %+v err=%v", row, err)
	}
	if changed, err := store.SaveClassification(ctx, scope, capture.ID, Classification{Tagged: true}, false, base); err != nil || !changed {
		t.Fatalf("first classification changed=%v err=%v", changed, err)
	}
	if changed, err := store.SaveClassification(ctx, scope, capture.ID, Classification{Tagged: true}, false, base); err != nil || !changed {
		t.Fatalf("reclassification on sorted changed=%v err=%v", changed, err)
	}
	if err := store.SettleFiling(ctx, scope, capture.ID, &FiledTo{Ref: "docs/x"}, base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if changed, err := store.SaveClassification(ctx, scope, capture.ID, Classification{Tagged: true}, false, base); err != nil || changed {
		t.Fatalf("classification after filing changed=%v err=%v", changed, err)
	}
}

func TestHubRecordStoreUpdateRetriesLostRepliesAndConcurrentCAS(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	base := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)

	t.Run("commit conflict retry and exhaustion", func(t *testing.T) {
		hub := newStatefulRecordHub()
		store := newStatefulStore(t, hub)
		capture := insertStatefulCapture(t, store, hub, "cap_retry", "op-retry-000001", base)
		hub.commitConflicts = 1
		changed, err := store.SaveClassification(ctx, scope, capture.ID, Classification{Tagged: true, Title: "Retry"}, true, base.Add(time.Minute))
		if err != nil || !changed {
			t.Fatalf("SaveClassification with one conflict = changed:%v err:%v", changed, err)
		}
		if hub.commitConflictHits != 1 {
			t.Fatalf("commit conflicts injected = %d, want 1", hub.commitConflictHits)
		}
		row, _, err := store.GetByOperation(ctx, scope, capture.ClientOperationID)
		if err != nil || row.Status != StatusSorted || row.Notice == nil || row.Notice.Attempts != 0 {
			t.Fatalf("row after conflict retry = %+v err=%v", row, err)
		}

		second := insertStatefulCapture(t, store, hub, "cap_retry_exhaust", "op-retry-000002", base.Add(time.Minute))
		hub.commitConflicts = maxScanAttempts
		if changed, err := store.SaveClassification(ctx, scope, second.ID, Classification{Tagged: true}, true, base.Add(2*time.Minute)); err == nil || changed {
			t.Fatalf("persistent conflicts changed=%v err=%v", changed, err)
		}
		row, _, err = store.GetByOperation(ctx, scope, second.ClientOperationID)
		if err != nil || row.Status != StatusNew || row.Notice != nil || row.Classification.Tagged {
			t.Fatalf("row changed after exhausted conflicts: %+v err=%v", row, err)
		}
	})

	t.Run("lost replies converge", func(t *testing.T) {
		hub := newStatefulRecordHub()
		store := newStatefulStore(t, hub)
		capture := insertStatefulCapture(t, store, hub, "cap_lost_update", "op-lost-up-00001", base)

		hub.lostReplies = 1
		if _, err := store.SaveClassification(ctx, scope, capture.ID, Classification{Tagged: true, Title: "Lost"}, true, base.Add(time.Minute)); err == nil {
			t.Fatal("SaveClassification acknowledged a lost commit reply")
		}
		row, _, err := store.GetByOperation(ctx, scope, capture.ClientOperationID)
		if err != nil || row.Status != StatusSorted || row.Notice == nil {
			t.Fatalf("committed state after lost reply = %+v err=%v", row, err)
		}
		changed, err := store.SaveClassification(ctx, scope, capture.ID, Classification{Tagged: true, Title: "Lost"}, true, base.Add(time.Minute))
		if err != nil || !changed {
			t.Fatalf("SaveClassification retry changed=%v err=%v", changed, err)
		}
		row, _, err = store.GetByOperation(ctx, scope, capture.ClientOperationID)
		if err != nil || row.Notice == nil || row.Notice.Attempts != 0 || row.Status != StatusSorted {
			t.Fatalf("notice duplicated after retry: %+v err=%v", row, err)
		}

		hub.lostReplies = 1
		filedAt := base.Add(2 * time.Minute)
		if err := store.SettleFiling(ctx, scope, capture.ID, &FiledTo{Ref: "docs/captures-cap_lost_update"}, filedAt); err == nil {
			t.Fatal("SettleFiling acknowledged a lost commit reply")
		}
		if err := store.SettleFiling(ctx, scope, capture.ID, &FiledTo{Ref: "docs/captures-cap_lost_update"}, filedAt); err != nil {
			t.Fatalf("SettleFiling retry err = %v", err)
		}
		row, _, err = store.GetByOperation(ctx, scope, capture.ClientOperationID)
		if err != nil || row.Status != StatusFiled || row.FiledTo == nil || row.Notice == nil {
			t.Fatalf("row after filing retry = %+v err=%v", row, err)
		}
		if hub.count(recordCollectionFiled) != 1 || hub.count(recordCollectionActive) != 0 || hub.count(recordCollectionPending) != 1 {
			t.Fatalf("indexes after filing: filed=%d active=%d pending=%d",
				hub.count(recordCollectionFiled), hub.count(recordCollectionActive), hub.count(recordCollectionPending))
		}

		hub.lostReplies = 1
		if err := store.SettleNotice(ctx, scope, capture.ID, true); err == nil {
			t.Fatal("SettleNotice acknowledged a lost commit reply")
		}
		if err := store.SettleNotice(ctx, scope, capture.ID, true); err != nil {
			t.Fatalf("SettleNotice retry err = %v", err)
		}
		row, _, err = store.GetByOperation(ctx, scope, capture.ClientOperationID)
		if err != nil || row.Notice != nil || row.Status != StatusFiled {
			t.Fatalf("row after notice retry = %+v err=%v", row, err)
		}
		if hub.count(recordCollectionPending) != 0 {
			t.Fatalf("pending index still has %d rows after notice cleared", hub.count(recordCollectionPending))
		}
	})

	t.Run("concurrent insert same operation", func(t *testing.T) {
		hub := newStatefulRecordHub()
		store := newStatefulStore(t, hub)
		const workers = 12
		start := make(chan struct{})
		ids := make([]CaptureID, workers)
		created := make([]bool, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				candidate := testRecordCapture(fmt.Sprintf("cap_race_%02d", i), "op-race-insert-01", base)
				stored, createdNow, err := store.Insert(ctx, scope, candidate)
				ids[i], created[i], errs[i] = stored.ID, createdNow, err
			}(i)
		}
		close(start)
		wg.Wait()
		winners := 0
		winnerID := CaptureID("")
		for i := range workers {
			if errs[i] != nil {
				t.Fatalf("worker %d err = %v", i, errs[i])
			}
			if created[i] {
				winners++
				winnerID = ids[i]
			}
		}
		if winners != 1 {
			t.Fatalf("created count = %d, want 1", winners)
		}
		for i := range workers {
			if ids[i] != winnerID {
				t.Fatalf("worker %d id = %s, want %s", i, ids[i], winnerID)
			}
		}
		if hub.count(recordCollectionCaptures) != 1 || hub.count(recordCollectionOperations) != 1 ||
			hub.count(recordCollectionActive) != 1 || hub.count(recordCollectionPending) != 1 {
			t.Fatalf("duplicate rows after concurrent insert: captures=%d ops=%d active=%d pending=%d",
				hub.count(recordCollectionCaptures), hub.count(recordCollectionOperations),
				hub.count(recordCollectionActive), hub.count(recordCollectionPending))
		}
	})

	t.Run("concurrent counter increments do not lose updates", func(t *testing.T) {
		for round := range 5 {
			hub := newStatefulRecordHub()
			store := newStatefulStore(t, hub)
			id := CaptureID(fmt.Sprintf("cap_counter_%d", round))
			op := OperationID(fmt.Sprintf("op-counter-0000%d", round))
			insertStatefulCapture(t, store, hub, string(id), string(op), base)
			start := make(chan struct{})
			errs := make([]error, 2)
			var wg sync.WaitGroup
			for worker := range 2 {
				wg.Add(1)
				go func(worker int) {
					defer wg.Done()
					<-start
					errs[worker] = store.FailClassification(ctx, scope, id, base.Add(time.Duration(round)*time.Minute))
				}(worker)
			}
			close(start)
			wg.Wait()
			for worker, err := range errs {
				if err != nil {
					t.Fatalf("round %d worker %d err = %v", round, worker, err)
				}
			}
			row, _, err := store.GetByOperation(ctx, scope, op)
			if err != nil || row.Attempts != 2 || row.Status != StatusNew {
				t.Fatalf("round %d row = %+v err=%v, want attempts=2", round, row, err)
			}
		}
	})

	t.Run("concurrent classification and failure stay consistent", func(t *testing.T) {
		for round := range 5 {
			hub := newStatefulRecordHub()
			store := newStatefulStore(t, hub)
			id := CaptureID(fmt.Sprintf("cap_mixed_%d", round))
			op := OperationID(fmt.Sprintf("op-mixed-000000%d", round))
			insertStatefulCapture(t, store, hub, string(id), string(op), base)
			start := make(chan struct{})
			var wg sync.WaitGroup
			errs := make([]error, 2)
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				_, errs[0] = store.SaveClassification(ctx, scope, id, Classification{Tagged: true, Title: "Mixed"}, false, base.Add(time.Minute))
			}()
			go func() {
				defer wg.Done()
				<-start
				errs[1] = store.FailClassification(ctx, scope, id, base.Add(time.Minute))
			}()
			close(start)
			wg.Wait()
			for worker, err := range errs {
				if err != nil {
					t.Fatalf("round %d worker %d err = %v", round, worker, err)
				}
			}
			row, _, err := store.GetByOperation(ctx, scope, op)
			if err != nil || row.Status != StatusSorted || row.Attempts > 1 {
				t.Fatalf("round %d row = %+v err=%v", round, row, err)
			}
			if hub.count(recordCollectionActive) != 1 || hub.count(recordCollectionPending) != 0 || hub.count(recordCollectionFiled) != 0 {
				t.Fatalf("round %d indexes: active=%d pending=%d filed=%d",
					round, hub.count(recordCollectionActive), hub.count(recordCollectionPending), hub.count(recordCollectionFiled))
			}
		}
	})
}

func TestHubRecordStoreAttemptCapsAndNoticeTransitions(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	base := time.Date(2026, 12, 28, 14, 0, 0, 0, time.UTC)
	hub := newStatefulRecordHub()
	store := newStatefulStore(t, hub)

	failed := insertStatefulCapture(t, store, hub, "cap_fail_cap", "op-fail-cap-00001", base)
	for attempt := 1; attempt <= maxSortAttempts; attempt++ {
		if err := store.FailClassification(ctx, scope, failed.ID, base.Add(time.Duration(attempt)*time.Minute)); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		row, _, _ := store.GetByOperation(ctx, scope, failed.ClientOperationID)
		if row.Attempts != attempt {
			t.Fatalf("attempts = %d, want %d", row.Attempts, attempt)
		}
		pending, _ := store.Pending(ctx, scope, 10)
		if attempt < maxSortAttempts && len(pending) != 1 {
			t.Fatalf("attempt %d removed row from pending early", attempt)
		}
		if attempt == maxSortAttempts && len(pending) != 0 {
			t.Fatal("failed row remained pending at cap")
		}
	}
	if err := store.FailClassification(ctx, scope, failed.ID, base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	row, _, _ := store.GetByOperation(ctx, scope, failed.ClientOperationID)
	if row.Status != StatusFailed || row.Attempts != maxSortAttempts {
		t.Fatalf("row after extra failure = %+v", row)
	}
	if changed, err := store.SaveClassification(ctx, scope, failed.ID, Classification{Tagged: true, Title: "Late"}, false, base.Add(time.Hour)); err != nil || changed {
		t.Fatalf("classification after failure changed=%v err=%v", changed, err)
	}

	sorted := insertStatefulCapture(t, store, hub, "cap_file_cap", "op-file-cap-00001", base.Add(2*time.Minute))
	if _, err := store.SaveClassification(ctx, scope, sorted.ID, Classification{Tagged: true, Title: "Sorted"}, false, base.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= maxFileAttempts; attempt++ {
		if err := store.SettleFiling(ctx, scope, sorted.ID, nil, base.Add(time.Hour)); err != nil {
			t.Fatalf("filing attempt %d: %v", attempt, err)
		}
		row, _, _ := store.GetByOperation(ctx, scope, sorted.ClientOperationID)
		if row.FileAttempts != attempt || row.Status != StatusSorted || !row.UpdatedAt.Equal(base.Add(3*time.Minute)) {
			t.Fatalf("filing attempt %d row = %+v", attempt, row)
		}
		pending, _ := store.PendingFilings(ctx, scope, 10)
		if attempt < maxFileAttempts && len(pending) != 1 {
			t.Fatalf("filing attempt %d dropped row from pending filings early", attempt)
		}
		if attempt == maxFileAttempts && len(pending) != 0 {
			t.Fatal("row with capped filing attempts remained in pending filings")
		}
	}
	active, err := store.List(ctx, scope, Filter{Statuses: ActiveStatuses(), Limit: 10})
	if err != nil || len(active) != 2 {
		t.Fatalf("active rows after caps = %+v err=%v", active, err)
	}

	notice := insertStatefulCapture(t, store, hub, "cap_notice_cap", "op-notice-cap-001", base.Add(4*time.Minute))
	if _, err := store.SaveClassification(ctx, scope, notice.ID, Classification{Tagged: true, Title: "Notice"}, true, base.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= maxNoticeAttempts; attempt++ {
		if err := store.SettleNotice(ctx, scope, notice.ID, false); err != nil {
			t.Fatalf("notice attempt %d: %v", attempt, err)
		}
		row, _, _ := store.GetByOperation(ctx, scope, notice.ClientOperationID)
		if attempt < maxNoticeAttempts {
			if row.Notice == nil || row.Notice.Attempts != attempt || !row.UpdatedAt.Equal(base.Add(5*time.Minute)) {
				t.Fatalf("notice attempt %d row = %+v", attempt, row)
			}
		} else if row.Notice != nil {
			t.Fatalf("notice still present at cap: %+v", row)
		}
	}
	if err := store.SettleNotice(ctx, scope, notice.ID, false); err != nil {
		t.Fatalf("settle after cap err = %v", err)
	}
	row, _, _ = store.GetByOperation(ctx, scope, notice.ClientOperationID)
	if row.Notice != nil || row.Status != StatusSorted {
		t.Fatalf("row after extra notice settle = %+v", row)
	}
	if pending, _ := store.PendingNotices(ctx, scope, 10); len(pending) != 0 {
		t.Fatalf("pending notices after cap = %+v", pending)
	}

	// Notify on an already sorted row does not schedule a new notice; accepted settlement clears one immediately.
	accepted := insertStatefulCapture(t, store, hub, "cap_notice_ok", "op-notice-ok-0001", base.Add(6*time.Minute))
	if _, err := store.SaveClassification(ctx, scope, accepted.ID, Classification{Tagged: true, Title: "First"}, false, base.Add(7*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveClassification(ctx, scope, accepted.ID, Classification{Tagged: true, Title: "Second"}, true, base.Add(8*time.Minute)); err != nil {
		t.Fatal(err)
	}
	row, _, _ = store.GetByOperation(ctx, scope, accepted.ClientOperationID)
	if row.Notice != nil {
		t.Fatalf("notify on sorted row created notice: %+v", row)
	}
	if _, err := store.SaveClassification(ctx, scope, accepted.ID, Classification{Tagged: true, Title: "Third"}, true, base.Add(9*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Force a fresh notice on a new row to verify accepted settlement clears it in one step.
	fresh := insertStatefulCapture(t, store, hub, "cap_notice_fresh", "op-notice-fresh-1", base.Add(10*time.Minute))
	if _, err := store.SaveClassification(ctx, scope, fresh.ID, Classification{Tagged: true, Title: "Fresh"}, true, base.Add(11*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := store.SettleNotice(ctx, scope, fresh.ID, true); err != nil {
		t.Fatal(err)
	}
	row, _, _ = store.GetByOperation(ctx, scope, fresh.ClientOperationID)
	if row.Notice != nil || row.Status != StatusSorted {
		t.Fatalf("accepted notice not cleared: %+v", row)
	}

	// Index membership matches the state machine for every stored capture.
	captures := hub.snapshot(recordCollectionCaptures)
	activeIndex := hub.snapshot(recordCollectionActive)
	pendingIndex := hub.snapshot(recordCollectionPending)
	filedIndex := hub.snapshot(recordCollectionFiled)
	for key, stored := range captures {
		capture, err := decodeCapture(*statefulWireRecord(stored))
		if err != nil {
			t.Fatalf("decode %s: %v", key, err)
		}
		_, inActive := activeIndex[key]
		_, inPending := pendingIndex[key]
		_, inFiled := filedIndex[key]
		if inActive != activeStatus(capture.Status) || inPending != (needsSorting(capture) || needsNotice(capture)) || inFiled != (capture.Status == StatusFiled) {
			t.Fatalf("index mismatch for %s status=%s: active=%v pending=%v filed=%v",
				key, capture.Status, inActive, inPending, inFiled)
		}
	}
}

func TestHubRecordStoreHistoryPageKeysetGetAndScope(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	hub := newStatefulRecordHub()
	store := newStatefulStore(t, hub)
	base := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	ids := []string{"cap_h0", "cap_h1", "cap_h2", "cap_h3", "cap_h4"}
	for i, id := range ids {
		created := base.Add(time.Duration(i) * time.Minute)
		row := testRecordCapture(id, fmt.Sprintf("op-history-%05d", i), created)
		if i%2 == 0 {
			row.Status = StatusFiled
			row.FiledTo = &FiledTo{Track: "home", Ref: "inbox/" + id + ".md"}
			row.UpdatedAt = created.Add(time.Hour)
		}
		if _, _, err := store.Insert(ctx, scope, row); err != nil {
			t.Fatal(err)
		}
	}

	first, err := store.HistoryPage(ctx, scope, "", 2)
	if err != nil || len(first.Rows) != 2 {
		t.Fatalf("first page=%d err=%v", len(first.Rows), err)
	}
	if first.Rows[0].ID != "cap_h4" || first.Rows[1].ID != "cap_h3" || first.Next == "" {
		t.Fatalf("first page order/cursor wrong: %+v", first.Rows)
	}
	second, err := store.HistoryPage(ctx, scope, first.Next, 2)
	if err != nil || len(second.Rows) != 2 || second.Rows[0].ID != "cap_h2" || second.Rows[1].ID != "cap_h1" {
		t.Fatalf("second page=%+v err=%v", second.Rows, err)
	}
	third, err := store.HistoryPage(ctx, scope, second.Next, 2)
	if err != nil || len(third.Rows) != 1 || third.Rows[0].ID != "cap_h0" || third.Next != "" {
		t.Fatalf("last page=%+v err=%v", third, err)
	}

	// An invalid cursor is rejected instead of scanning unbounded.
	if _, err := store.HistoryPage(ctx, scope, HistoryCursor("not-a-cursor"), 2); err == nil {
		t.Fatal("invalid cursor accepted")
	}
	// Negative limits fall back to the default page size rather than unbounded scans.
	defaultPage, err := store.HistoryPage(ctx, scope, "", -1)
	if err != nil || len(defaultPage.Rows) != 5 {
		t.Fatalf("default history page=%d err=%v", len(defaultPage.Rows), err)
	}

	got, found, err := store.Get(ctx, scope, "cap_h4")
	if err != nil || !found || got.ID != "cap_h4" {
		t.Fatalf("Get = %+v found=%v err=%v", got, found, err)
	}
	if _, found, err := store.Get(ctx, scope, "cap_missing"); err != nil || found {
		t.Fatalf("missing Get found=%v err=%v", found, err)
	}
	if _, _, err := store.Get(ctx, Scope{Owner: "other", Installation: scope.Installation}, "cap_h4"); err == nil {
		t.Fatal("scope mismatch accepted for Get")
	}
}

func TestHubRecordStoreHistoryPagingDuringConcurrentUpdates(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	hub := newStatefulRecordHub()
	store := newStatefulStore(t, hub)
	const total = 2*HistoryPageSize + 5
	want := make([]Capture, total)
	for i := range total {
		// Ties span page boundaries, so the cursor needs both creation time and ID.
		created := legacyBaseTime.Add(time.Duration(i/3) * time.Second)
		want[total-1-i] = insertStatefulCapture(t, store, hub, fmt.Sprintf("cap_conc_%02d", i), fmt.Sprintf("op-conc-%05d", i), created)
	}
	first, err := store.HistoryPage(ctx, scope, "", HistoryPageSize)
	if err != nil || len(first.Rows) != HistoryPageSize || first.Next == "" {
		t.Fatalf("first page: rows=%d next=%q err=%v", len(first.Rows), first.Next, err)
	}

	// Write only after the reader has its cursor. Classify the very next unread row while
	// the reader checks the first page, then join the writer before continuing that cursor.
	newer := testRecordCapture("cap_newer", "op-conc-newer", legacyBaseTime.Add(time.Hour))
	updated := &want[HistoryPageSize]
	updated.Status, updated.UpdatedAt = StatusSorted, newer.CreatedAt.Add(time.Minute)
	updated.Classification = Classification{Tagged: true, Title: "classified"}
	var writer sync.WaitGroup
	writer.Go(func() {
		if _, created, err := store.Insert(ctx, scope, newer); err != nil || !created {
			t.Errorf("insert newer row: created=%v err=%v", created, err)
		}
		changed, err := store.SaveClassification(ctx, scope, updated.ID, updated.Classification, false, updated.UpdatedAt)
		if err != nil || !changed {
			t.Errorf("update unread row: changed=%v err=%v", changed, err)
		}
	})

	checkDetail := func(expected Capture) {
		t.Helper()
		got, found, err := store.Get(ctx, scope, expected.ID)
		if err != nil || !found || !reflect.DeepEqual(got, expected) {
			t.Errorf("detail %s = %+v, found=%v err=%v, want %+v", expected.ID, got, found, err, expected)
		}
	}
	checkRows := func(rows, expected []Capture) {
		t.Helper()
		for i, row := range rows {
			if !reflect.DeepEqual(row, expected[i]) {
				t.Errorf("history row = %+v, want %+v", row, expected[i])
			}
			checkDetail(expected[i])
		}
	}
	checkRows(first.Rows, want[:HistoryPageSize])
	writer.Wait()
	checkDetail(newer)
	checkDetail(*updated)

	checkPages := func(cursor HistoryCursor, remaining []Capture) {
		t.Helper()
		for len(remaining) > 0 {
			count := min(HistoryPageSize, len(remaining))
			page, err := store.HistoryPage(ctx, scope, cursor, HistoryPageSize)
			if err != nil || len(page.Rows) != count || (page.Next == "") != (count == len(remaining)) {
				t.Fatalf("after %q: rows=%d next=%q err=%v, want %d of %d", cursor, len(page.Rows), page.Next, err, count, len(remaining))
			}
			checkRows(page.Rows, remaining[:count])
			remaining = remaining[count:]
			cursor = page.Next
		}
	}
	// Only a fresh traversal should include the insert. Both must see the update in its original position.
	checkPages(first.Next, want[HistoryPageSize:])
	checkPages("", append([]Capture{newer}, want...))
}
