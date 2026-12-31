package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	recordCollectionCaptures   = "captures"
	recordCollectionOperations = "operations"
	recordCollectionActive     = "active"
	recordCollectionPending    = "pending"
	recordCollectionFiled      = "filed"

	recordScanPage  = 256
	maxScanAttempts = 3

	historyCursorMost = 256

	// Leave headroom inside the 96 KiB record value limit so classification, filing,
	// and notice metadata can always be committed onto an inserted capture.
	maxInitialRecordBytes = ext.RecordValueBytes - 16<<10
)

func recordContainsStatus(statuses []Status, status Status) bool {
	for _, candidate := range statuses {
		if candidate == status {
			return true
		}
	}
	return false
}

// recordHub is the subset of the public Hub used by the durable adapter. The
// narrow interface also keeps deterministic in-memory protocol tests small;
// production always passes the real *ext.Hub.
type recordHub interface {
	StorageRequest(context.Context) (wire.StorageRequestResult, error)
	RecordsGet(context.Context, wire.RecordsGetParams) (wire.RecordsGetResult, error)
	RecordsScan(context.Context, wire.RecordsScanParams) (wire.RecordsScanResult, error)
	RecordsCommit(context.Context, ext.RecordBatch) (wire.RecordsCommitResult, error)
}

type hubRecordStore struct {
	hub   recordHub
	scope Scope
}

var _ RecordStore = (*hubRecordStore)(nil)

func newHubRecordStore(hub recordHub, scope Scope) (*hubRecordStore, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	if hub == nil {
		return nil, ErrStoreUnavailable
	}
	return &hubRecordStore{hub: hub, scope: scope}, nil
}

type operationLink struct {
	CaptureID CaptureID `json:"capture_id"`
}

func (s *hubRecordStore) checkScope(scope Scope) error {
	if err := scope.validate(); err != nil {
		return err
	}
	if scope != s.scope {
		return errors.New("capture scope does not match the initialized trusted installation")
	}
	return nil
}

func (s *hubRecordStore) Insert(ctx context.Context, scope Scope, capture Capture) (Capture, bool, error) {
	if err := s.checkScope(scope); err != nil {
		return Capture{}, false, err
	}
	existing, found, err := s.GetByOperation(ctx, scope, capture.ClientOperationID)
	if err != nil {
		return Capture{}, false, err
	}
	if found {
		return existing, false, nil
	}

	encoded, err := marshalRecordJSON(capture)
	if err != nil {
		return Capture{}, false, err
	}
	if len(encoded) > maxInitialRecordBytes {
		return Capture{}, false, invalidCapture("text")
	}
	link, err := marshalRecordJSON(operationLink{CaptureID: capture.ID})
	if err != nil {
		return Capture{}, false, err
	}
	ops := make([]wire.RecordOperation, 0, 5)
	for _, entry := range captureIndexEntries(capture) {
		data := encoded
		if entry.Link {
			data = link
		}
		op, putErr := ext.RecordPut(entry.Collection, entry.Key, 0, entry.SortKey, data)
		if putErr != nil {
			return Capture{}, false, putErr
		}
		ops = append(ops, op)
	}
	if err := s.commit(ctx, nil, ops); err != nil {
		if isRecordConflict(err) {
			winner, found, readErr := s.GetByOperation(ctx, scope, capture.ClientOperationID)
			if readErr == nil && found {
				return winner, false, nil
			}
			if readErr != nil {
				return Capture{}, false, readErr
			}
		}
		return Capture{}, false, err
	}
	return capture, true, nil
}

func (s *hubRecordStore) GetByOperation(ctx context.Context, scope Scope, operation OperationID) (Capture, bool, error) {
	if err := s.checkScope(scope); err != nil {
		return Capture{}, false, err
	}
	linkRecord, found, err := s.get(ctx, recordCollectionOperations, string(operation))
	if err != nil || !found {
		return Capture{}, found, err
	}
	var link operationLink
	data, err := decodeRecordData(linkRecord)
	if err != nil {
		return Capture{}, false, err
	}
	if err := json.Unmarshal(data, &link); err != nil {
		return Capture{}, false, fmt.Errorf("capture operation index is corrupt: %w", err)
	}
	if link.CaptureID == "" {
		return Capture{}, false, errors.New("capture operation index is corrupt: missing capture_id")
	}
	captureRecord, found, err := s.get(ctx, recordCollectionCaptures, string(link.CaptureID))
	if err != nil {
		return Capture{}, false, err
	}
	if !found {
		return Capture{}, false, errors.New("capture operation points at a missing record")
	}
	capture, err := decodeCapture(captureRecord)
	if err != nil {
		return Capture{}, false, err
	}
	if capture.ClientOperationID != operation {
		return Capture{}, false, errors.New("capture operation index is corrupt: operation mismatch")
	}
	return capture, true, nil
}

func (s *hubRecordStore) List(ctx context.Context, scope Scope, filter Filter) ([]Capture, error) {
	if err := s.checkScope(scope); err != nil {
		return nil, err
	}
	if filter.Limit < 0 {
		return nil, nil
	}
	activeOnly := len(filter.Statuses) > 0
	for _, status := range filter.Statuses {
		if !activeStatus(status) {
			activeOnly = false
			break
		}
	}
	filedOnly := len(filter.Statuses) > 0
	for _, status := range filter.Statuses {
		if status != StatusFiled {
			filedOnly = false
			break
		}
	}

	var collection, order string
	var lower []byte
	stop := filter.Limit
	switch {
	case activeOnly:
		collection, order = recordCollectionActive, "sort_desc"
	case filedOnly && !filter.UpdatedSince.IsZero():
		// This index is ordered by update time to bound the changed window. The
		// public List contract still orders every returned row by creation time.
		collection, order = recordCollectionFiled, "sort_desc"
		lower = captureSortKey(filter.UpdatedSince)
		stop = 0
	default:
		collection, order = recordCollectionCaptures, "sort_desc"
	}
	rows, err := s.scan(ctx, collection, order, lower, func(capture Capture) bool {
		return (len(filter.Statuses) == 0 || recordContainsStatus(filter.Statuses, capture.Status)) &&
			(filter.UpdatedSince.IsZero() || !capture.UpdatedAt.Before(filter.UpdatedSince))
	}, stop)
	if err != nil {
		return nil, err
	}
	if collection == recordCollectionFiled {
		sortCapturesCreated(rows)
		if filter.Limit > 0 && len(rows) > filter.Limit {
			rows = rows[:filter.Limit]
		}
	}
	return rows, nil
}

const historyPageMost = 100

// HistoryPage reads the main captures collection in its creation-time order and keysets after the cursor. The main
// collection holds every status, including filed and dismissed rows, so the owner history is complete without a
// second index.
func (s *hubRecordStore) HistoryPage(ctx context.Context, scope Scope, cursor HistoryCursor, limit int) (HistoryPage, error) {
	if err := s.checkScope(scope); err != nil {
		return HistoryPage{}, err
	}
	if limit <= 0 {
		limit = HistoryPageSize
	}
	if limit > historyPageMost {
		limit = historyPageMost
	}
	var position *PagePosition
	if cursor != "" {
		parsed, err := parseHistoryCursor(cursor)
		if err != nil {
			return HistoryPage{}, err
		}
		position = &parsed
	}
	rows, err := s.scan(ctx, recordCollectionCaptures, "sort_desc", nil, func(capture Capture) bool {
		return position == nil || isOlderCapture(capture, *position)
	}, limit+1)
	if err != nil {
		return HistoryPage{}, err
	}
	page := HistoryPage{Rows: rows}
	if len(rows) > limit {
		page.Rows = rows[:limit]
		page.Next = encodeHistoryCursor(page.Rows[len(page.Rows)-1])
	}
	return page, nil
}

func (s *hubRecordStore) Get(ctx context.Context, scope Scope, id CaptureID) (Capture, bool, error) {
	if err := s.checkScope(scope); err != nil {
		return Capture{}, false, err
	}
	key := string(id)
	if key == "" || len(key) > ext.RecordKeyBytes || strings.ContainsRune(key, 0) {
		return Capture{}, false, invalidCapture("id")
	}
	record, found, err := s.get(ctx, recordCollectionCaptures, key)
	if err != nil || !found {
		return Capture{}, false, err
	}
	capture, err := decodeCapture(record)
	if err != nil {
		return Capture{}, false, err
	}
	return capture, true, nil
}

func encodeHistoryCursor(capture Capture) HistoryCursor {
	return HistoryCursor(strconv.FormatInt(capture.CreatedAt.UnixNano(), 10) + "." + string(capture.ID))
}

func parseHistoryCursor(raw HistoryCursor) (PagePosition, error) {
	text := string(raw)
	if text == "" || len(text) > historyCursorMost {
		return PagePosition{}, errors.New("invalid capture history cursor")
	}
	nanosText, id, found := strings.Cut(text, ".")
	if !found || id == "" || len(id) > ext.RecordKeyBytes || strings.ContainsRune(id, 0) {
		return PagePosition{}, errors.New("invalid capture history cursor")
	}
	nanos, err := strconv.ParseInt(nanosText, 10, 64)
	if err != nil {
		return PagePosition{}, errors.New("invalid capture history cursor")
	}
	return PagePosition{CreatedAt: time.Unix(0, nanos).UTC(), ID: CaptureID(id)}, nil
}

func isOlderCapture(capture Capture, position PagePosition) bool {
	if capture.CreatedAt.Before(position.CreatedAt) {
		return true
	}
	if capture.CreatedAt.After(position.CreatedAt) {
		return false
	}
	return capture.ID < position.ID
}

func (s *hubRecordStore) Pending(ctx context.Context, scope Scope, limit int) ([]Capture, error) {
	return s.work(ctx, scope, recordCollectionPending, limit, needsSorting)
}

// PendingFilings reads the active index: it also has the captures that were sorted before filing was allowed.
func (s *hubRecordStore) PendingFilings(ctx context.Context, scope Scope, limit int) ([]Capture, error) {
	return s.work(ctx, scope, recordCollectionActive, limit, needsFiling)
}

func (s *hubRecordStore) PendingNotices(ctx context.Context, scope Scope, limit int) ([]Capture, error) {
	return s.work(ctx, scope, recordCollectionPending, limit, needsNotice)
}

// The pending collection is the index of captures with work left: sorting, or a notice to send. Both kinds share it, so
// notices need no further record permission.
func needsSorting(c Capture) bool { return c.Status == StatusNew && c.Attempts < maxSortAttempts }
func needsNotice(c Capture) bool  { return c.Notice != nil }

// needsFiling honors the optional auto_file intent. Rows written by the released market plugin carry no value and
// keep that release's rule (every sorted row files); imported built-in manual rows carry an explicit false.
func needsFiling(c Capture) bool {
	return c.Status == StatusSorted && c.FileAttempts < maxFileAttempts && autoFileEnabled(c.Classification)
}

func (s *hubRecordStore) work(ctx context.Context, scope Scope, collection string, limit int, match func(Capture) bool) ([]Capture, error) {
	if err := s.checkScope(scope); err != nil {
		return nil, err
	}
	if limit <= 0 {
		return nil, nil
	}
	return s.scan(ctx, collection, "sort_asc", nil, match, limit)
}

func (s *hubRecordStore) SaveClassification(ctx context.Context, scope Scope, id CaptureID, result Classification, notify bool, at time.Time) (bool, error) {
	return s.update(ctx, scope, id, func(capture *Capture) bool {
		if capture.Status != StatusNew && capture.Status != StatusSorted {
			return false
		}
		if notify && capture.Status == StatusNew {
			capture.Notice = &Notice{}
		}
		capture.mergeClassification(result)
		capture.Status, capture.UpdatedAt = StatusSorted, at
		return true
	})
}

func (s *hubRecordStore) FailClassification(ctx context.Context, scope Scope, id CaptureID, at time.Time) error {
	_, err := s.update(ctx, scope, id, func(capture *Capture) bool {
		if capture.Status != StatusNew {
			return false
		}
		capture.Attempts++
		capture.UpdatedAt = at
		if capture.Attempts >= maxSortAttempts {
			capture.Status = StatusFailed
		}
		return true
	})
	return err
}

func (s *hubRecordStore) SettleFiling(ctx context.Context, scope Scope, id CaptureID, to *FiledTo, at time.Time) error {
	_, err := s.update(ctx, scope, id, func(capture *Capture) bool {
		if capture.Status != StatusSorted {
			return false
		}
		if to == nil {
			capture.FileAttempts++
			return true
		}
		capture.Status, capture.FiledTo, capture.UpdatedAt = StatusFiled, to, at
		return true
	})
	return err
}

// SettleNotice leaves UpdatedAt alone: sending a notice does not change the capture for the owner.
func (s *hubRecordStore) SettleNotice(ctx context.Context, scope Scope, id CaptureID, accepted bool) error {
	_, err := s.update(ctx, scope, id, func(capture *Capture) bool {
		if capture.Notice == nil {
			return false
		}
		attempts := capture.Notice.Attempts + 1
		capture.Notice = &Notice{Attempts: attempts}
		if accepted || attempts >= maxNoticeAttempts {
			capture.Notice = nil
		}
		return true
	})
	return err
}

// update applies change to one capture and its indexes in one commit, rereading after a conflict. changed=false means
// change declined the row as it is now.
func (s *hubRecordStore) update(ctx context.Context, scope Scope, id CaptureID, change func(*Capture) bool) (bool, error) {
	if err := s.checkScope(scope); err != nil {
		return false, err
	}
	var conflict error
	for range 3 {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		changed, err := s.updateOnce(ctx, id, change)
		if !isRecordConflict(err) {
			return changed, err
		}
		conflict = err
	}
	return false, fmt.Errorf("capture kept conflicting with concurrent updates: %w", conflict)
}

func (s *hubRecordStore) updateOnce(ctx context.Context, id CaptureID, change func(*Capture) bool) (bool, error) {
	main, found, err := s.get(ctx, recordCollectionCaptures, string(id))
	if err != nil {
		return false, err
	}
	if !found {
		return false, ErrCaptureNotFound
	}
	capture, err := decodeCapture(main)
	if err != nil {
		return false, err
	}
	if !change(&capture) {
		return false, nil
	}
	encoded, err := marshalRecordJSON(capture)
	if err != nil {
		return false, err
	}
	createdSort := captureSortKey(capture.CreatedAt)
	mainOp, err := recordPut(recordCollectionCaptures, id, main, true, createdSort, encoded)
	if err != nil {
		return false, err
	}
	ops := make([]wire.RecordOperation, 0, 4)
	ops = append(ops, mainOp)
	// Derive the index set from the same plan the offline converter uses, so a state transition cannot diverge
	// from a freshly imported row's indexes.
	planned := make(map[string]captureIndexEntry, 3)
	for _, entry := range captureIndexEntries(capture) {
		if entry.Collection == recordCollectionCaptures || entry.Collection == recordCollectionOperations {
			continue
		}
		planned[entry.Collection] = entry
	}
	for _, collection := range []string{
		recordCollectionActive, recordCollectionPending, recordCollectionFiled,
	} {
		current, found, err := s.get(ctx, collection, string(id))
		if err != nil {
			return false, err
		}
		entry, keep := planned[collection]
		switch {
		case keep: // a missing index row is repaired: its expected revision is then zero
			op, err := recordPut(collection, id, current, found, entry.SortKey, encoded)
			if err != nil {
				return false, err
			}
			ops = append(ops, op)
		case found:
			rev, err := parseRecordRevision(current)
			if err != nil {
				return false, err
			}
			ops = append(ops, ext.RecordRemove(collection, string(id), rev))
		}
	}
	if err := s.commit(ctx, nil, ops); err != nil {
		return false, err
	}
	return true, nil
}

func (s *hubRecordStore) get(ctx context.Context, collection, key string) (wire.StorageRecord, bool, error) {
	result, err := s.hub.RecordsGet(ctx, wire.RecordsGetParams{Collection: collection, Keys: []string{key}})
	if err != nil {
		return wire.StorageRecord{}, false, err
	}
	if len(result.Results) != 1 {
		return wire.StorageRecord{}, false, errors.New("capture record read returned an incomplete result")
	}
	lookup := result.Results[0]
	if !lookup.Found {
		return wire.StorageRecord{}, false, nil
	}
	if lookup.Record == nil || lookup.Record.Key != key {
		return wire.StorageRecord{}, false, errors.New("capture record read returned a corrupt lookup")
	}
	return *lookup.Record, true, nil
}

func (s *hubRecordStore) scan(
	ctx context.Context,
	collection, order string,
	lower []byte,
	match func(Capture) bool,
	stop int,
) ([]Capture, error) {
	var conflict error
	for range maxScanAttempts {
		rows, retry, err := s.scanOnce(ctx, collection, order, lower, match, stop)
		if !retry {
			return rows, err
		}
		conflict = err
	}
	return nil, fmt.Errorf("capture record scan kept conflicting with concurrent updates: %w", conflict)
}

func (s *hubRecordStore) scanOnce(
	ctx context.Context,
	collection, order string,
	lower []byte,
	match func(Capture) bool,
	stop int,
) ([]Capture, bool, error) {
	params := wire.RecordsScanParams{Collection: collection, Order: order, Limit: recordScanPage}
	if lower != nil {
		params.LowerB64 = base64.StdEncoding.EncodeToString(lower)
	}
	seenCursors := make(map[string]struct{})
	var rows []Capture
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		page, err := s.hub.RecordsScan(ctx, params)
		if err != nil {
			if params.Cursor != "" && isRecordConflict(err) {
				return nil, true, err
			}
			return nil, false, err
		}
		for _, record := range page.Records {
			capture, err := decodeCapture(record)
			if err != nil {
				return nil, false, err
			}
			if !match(capture) {
				continue
			}
			rows = append(rows, capture)
			if stop > 0 && len(rows) >= stop {
				return rows, false, nil
			}
		}
		if !page.HasMore {
			return rows, false, nil
		}
		if page.NextCursor == "" {
			return nil, false, errors.New("capture record scan has more rows without a cursor")
		}
		if _, seen := seenCursors[page.NextCursor]; seen {
			return nil, false, errors.New("capture record scan repeated a cursor")
		}
		seenCursors[page.NextCursor] = struct{}{}
		params.Cursor = page.NextCursor
	}
}

func (s *hubRecordStore) commit(ctx context.Context, guards []wire.RecordGuard, ops []wire.RecordOperation) error {
	request, err := s.hub.StorageRequest(ctx)
	if err != nil {
		return err
	}
	result, err := s.hub.RecordsCommit(ctx, ext.RecordBatch{RequestID: request.RequestID, Guards: guards, Ops: ops})
	if err != nil {
		return err
	}
	if result.State != "committed" {
		return errors.New("capture record batch did not commit completely")
	}
	return nil
}

func marshalRecordJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func recordPut(collection string, id CaptureID, current wire.StorageRecord, found bool, sortKey, data []byte) (wire.RecordOperation, error) {
	expected := int64(0)
	if found {
		rev, err := parseRecordRevision(current)
		if err != nil {
			return wire.RecordOperation{}, err
		}
		expected = rev
	}
	return ext.RecordPut(collection, string(id), expected, sortKey, data)
}

func parseRecordRevision(record wire.StorageRecord) (int64, error) {
	value, err := strconv.ParseInt(record.Revision, 10, 64)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("capture record %q has an invalid revision %q", record.Key, record.Revision)
	}
	return value, nil
}

func decodeRecordData(record wire.StorageRecord) ([]byte, error) {
	data, err := base64.StdEncoding.Strict().DecodeString(record.DataB64)
	if err != nil || base64.StdEncoding.EncodeToString(data) != record.DataB64 {
		if err != nil {
			return nil, fmt.Errorf("capture record is not canonical base64: %w", err)
		}
		return nil, errors.New("capture record is not canonical base64")
	}
	return data, nil
}

func decodeCapture(record wire.StorageRecord) (Capture, error) {
	data, err := decodeRecordData(record)
	if err != nil {
		return Capture{}, err
	}
	if !utf8.Valid(data) {
		return Capture{}, errors.New("capture record is corrupt: invalid UTF-8")
	}
	var capture Capture
	if err := json.Unmarshal(data, &capture); err != nil {
		return Capture{}, fmt.Errorf("capture record is corrupt: %w", err)
	}
	if capture.ID == "" {
		return Capture{}, errors.New("capture record is corrupt: missing id")
	}
	if record.Key != "" && string(capture.ID) != record.Key {
		return Capture{}, errors.New("capture record is corrupt: id does not match storage key")
	}
	return capture, nil
}

func captureSortKey(at time.Time) []byte {
	utc := at.UTC()
	key := make([]byte, 12)
	// Flip the sign bit so signed Unix seconds preserve chronological byte
	// order, including dates before 1970. Nanoseconds avoid second-scale ties.
	binary.BigEndian.PutUint64(key[:8], uint64(utc.Unix())^(1<<63))
	binary.BigEndian.PutUint32(key[8:], uint32(utc.Nanosecond()))
	return key
}

func sortCapturesCreated(rows []Capture) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].CreatedAt.Equal(rows[j].CreatedAt) {
			return rows[i].ID > rows[j].ID
		}
		return rows[i].CreatedAt.After(rows[j].CreatedAt)
	})
}

func activeStatus(status Status) bool {
	return status == StatusNew || status == StatusSorted || status == StatusFailed
}

func isRecordConflict(err error) bool {
	var rpcErr *ext.Error
	return errors.As(err, &rpcErr) && rpcErr.Code == "storage_conflict"
}
