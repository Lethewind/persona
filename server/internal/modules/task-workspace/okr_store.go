package taskworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

const (
	okrStateCollection       = "okr_state"
	okrObservationCollection = "okr_observations"
	okrEvidenceCollection    = "okr_evidence"
	okrRollupCollection      = "okr_rollups"
	okrInitialTenure         = "current"
	okrRecentEntries         = 8
	okrRollupBreakpointLimit = 64
	okrFixedNanoTimeLayout   = "2006-01-02T15:04:05.000000000Z"
)

var (
	errOKRInvalid     = errors.New("invalid OKR request")
	errOKRNotFound    = errors.New("OKR record not found")
	errOKRConflict    = errors.New("OKR record conflict")
	errOKRForbidden   = errors.New("OKR operation is not permitted by the direction controls")
	errOKRUnavailable = modapi.ErrRecordUnavailable
)

// okrStore reads the four declared record collections. The write paths are retired: the collections stay frozen and
// every retained method only performs Get/Scan reads. It has no database or Core dependency beyond the narrow
// RecordsPort; every identity in a key is hashed to stay inside the record key bound while the stored value keeps the
// stable identifiers for validation and display.
type okrStore struct {
	records    modapi.RecordsPort
	directions okrDirectionReader
	lead       modapi.WorkspaceLeadAuthority
	now        func() time.Time
}

// okrDirectionReader is the narrow existence/tenure boundary supplied by the selected manager. A missing port means
// record-only discovery; a lookup failure fails closed.
type okrDirectionReader interface {
	Direction(context.Context, modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error)
}

func newOKRStore(records modapi.RecordsPort) *okrStore {
	return &okrStore{records: records, now: time.Now}
}

func (s *okrStore) ready() error {
	if s == nil || s.records == nil {
		return errOKRUnavailable
	}
	return nil
}

func okrInvalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errOKRInvalid, fmt.Sprintf(format, args...))
}

func classifyOKRRecordError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, modapi.ErrRecordUnavailable), errors.Is(err, modapi.ErrRecordBusy):
		return fmt.Errorf("%w: %v", errOKRUnavailable, err)
	case errors.Is(err, modapi.ErrRecordConflict):
		return fmt.Errorf("%w: %v", errOKRConflict, err)
	case errors.Is(err, modapi.ErrRecordInvalid), errors.Is(err, modapi.ErrRecordQuota), errors.Is(err, modapi.ErrRecordCursor):
		return fmt.Errorf("%w: %v", errOKRInvalid, err)
	default:
		return err
	}
}

func okrIDHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

func okrKey(value string) modapi.RecordLogicalKey { return modapi.RecordLogicalKey(value) }

func okrPrefixEnd(prefix []byte) []byte {
	end := append([]byte(nil), prefix...)
	for i := len(end) - 1; i >= 0; i-- {
		if end[i] < 0xff {
			end[i]++
			return end[:i+1]
		}
	}
	return nil
}

func okrTimeKey(t time.Time) string {
	if t.IsZero() {
		return "0001-01-01T00:00:00.000000000Z"
	}
	return t.UTC().Format(okrFixedNanoTimeLayout)
}

func okrActiveKey(direction, tenure string) string {
	return "a/" + okrIDHash(direction) + "/" + okrIDHash(tenure)
}

func okrActivePrefix(direction string) []byte {
	return []byte("a/" + okrIDHash(direction) + "/")
}

func okrCycleKey(direction, tenure, cycle string) string {
	return "c/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle)
}

func okrCyclePrefix(direction, tenure string) []byte {
	return []byte("c/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/")
}

func okrDirectionCyclePrefix(direction string) []byte {
	return []byte("c/" + okrIDHash(direction) + "/")
}

func okrControlsKey(direction, tenure string) string {
	return "p/" + okrIDHash(direction) + "/" + okrIDHash(tenure)
}

func okrControlsPrefix(direction string) []byte {
	return []byte("p/" + okrIDHash(direction) + "/")
}

func okrObservationPrefix(direction, tenure, cycle string) []byte {
	return []byte("o/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

func okrRollupPrefix(direction, tenure, cycle string) []byte {
	return []byte("l/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

func okrDecode[T any](record *modapi.StorageRecord) (T, error) {
	var value T
	if record == nil {
		return value, nil
	}
	if err := json.Unmarshal(record.Data, &value); err != nil {
		return value, fmt.Errorf("okr: decode stored record %q: %w", record.Key, err)
	}
	return value, nil
}

func (s *okrStore) get(ctx context.Context, collection, key string) (*modapi.StorageRecord, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	result, err := s.records.Get(ctx, modapi.RecordGetQuery{
		Collection: modapi.RecordCollection(collection),
		Keys:       []modapi.RecordLogicalKey{okrKey(key)},
	})
	if err != nil {
		return nil, classifyOKRRecordError(err)
	}
	if len(result.Results) == 0 || !result.Results[0].Found {
		return nil, nil
	}
	return result.Results[0].Record, nil
}

func (s *okrStore) scanPage(ctx context.Context, query modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	if err := s.ready(); err != nil {
		return modapi.RecordScanResult{}, err
	}
	if query.Limit <= 0 || query.Limit > modapi.RecordScanLimit {
		query.Limit = modapi.RecordScanLimit
	}
	result, err := s.records.Scan(ctx, query)
	if err != nil {
		return modapi.RecordScanResult{}, classifyOKRRecordError(err)
	}
	return result, nil
}

func (s *okrStore) scanAll(ctx context.Context, collection string, order modapi.RecordScanOrder, lower, upper []byte) ([]modapi.StorageRecord, error) {
	var records []modapi.StorageRecord
	cursor := ""
	for {
		page, err := s.scanPage(ctx, modapi.RecordScanQuery{
			Collection: modapi.RecordCollection(collection),
			Order:      order,
			Lower:      lower,
			Upper:      upper,
			Cursor:     cursor,
		})
		if err != nil {
			return nil, err
		}
		records = append(records, page.Records...)
		if !page.HasMore || page.NextCursor == "" || page.NextCursor == cursor {
			return records, nil
		}
		cursor = page.NextCursor
	}
}

// managerTenure returns the authoritative manager-scoped tenure for a direction. A missing port is a record-only
// deployment (the module stays on record discovery); a lookup failure is returned so a transient direction error can
// never be mistaken for "no manager tenure".
func (s *okrStore) managerTenure(ctx context.Context, direction string) (string, error) {
	if s.directions == nil {
		return "", nil
	}
	view, err := s.directions.Direction(ctx, modapi.WorkspaceDirectionID(direction))
	if err != nil {
		return "", err
	}
	return string(view.TenureID), nil
}

// Scope tiers rank existing OKR ownership records for a direction.
const (
	okrScopeMetadata     = 1 // explicit controls (p/)
	okrScopeCycleHistory = 2 // stored cycle snapshot (c/)
	okrScopeOpenCycle    = 3 // non-active open pointer (a/ -> draft or paused)
	okrScopeActiveCycle  = 4 // active cycle pointer (a/ -> active)
)

type okrScopeCandidate struct {
	tenure    string
	tier      int
	updatedAt time.Time
	revision  uint64
}

// pickDirectionScope chooses the deterministic default OKR storage scope for a direction from its persisted records.
// Precedence is a strict total order: highest tier, latest UpdatedAt, highest Revision, live manager tenure, then the
// lexicographically smallest tenure ID.
func pickDirectionScope(candidates []okrScopeCandidate, manager string) string {
	var best *okrScopeCandidate
	for i := range candidates {
		c := candidates[i]
		if c.tenure == "" {
			continue
		}
		if best == nil || scopeCandidateBeats(c, *best, manager) {
			copy := c
			best = &copy
		}
	}
	if best != nil {
		return best.tenure
	}
	if manager != "" {
		return manager
	}
	return okrInitialTenure
}

func scopeCandidateBeats(a, b okrScopeCandidate, manager string) bool {
	if a.tier != b.tier {
		return a.tier > b.tier
	}
	if !a.updatedAt.Equal(b.updatedAt) {
		return a.updatedAt.After(b.updatedAt)
	}
	if a.revision != b.revision {
		return a.revision > b.revision
	}
	if manager != "" && (a.tenure == manager) != (b.tenure == manager) {
		return a.tenure == manager
	}
	return a.tenure < b.tenure
}

// resolveTenure is the read authority every board request goes through. An omitted request (or one naming the live
// manager tenure) resolves to the direction's deterministic default scope; an explicit non-live tenure stays directly
// addressable for reads. A manager lookup failure fails closed.
func (s *okrStore) resolveTenure(ctx context.Context, direction, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	manager, err := s.managerTenure(ctx, direction)
	if err != nil {
		return "", err
	}
	if requested != "" && requested != manager {
		return requested, nil
	}
	return s.resolveDirectionScope(ctx, direction, manager)
}

// resolveDirectionScope scans the direction's persisted pointers, cycles and controls and applies pickDirectionScope.
func (s *okrStore) resolveDirectionScope(ctx context.Context, direction, manager string) (string, error) {
	var candidates []okrScopeCandidate

	pointers, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc, okrActivePrefix(direction), okrPrefixEnd(okrActivePrefix(direction)))
	if err != nil {
		return "", err
	}
	for i := range pointers {
		pointer, err := okrDecode[okrActivePointer](&pointers[i])
		if err != nil {
			return "", err
		}
		if pointer.TenureID == "" {
			continue
		}
		tier := okrScopeOpenCycle
		if pointer.CycleID != "" {
			snapshot, err := s.cycle(ctx, direction, string(pointer.TenureID), string(pointer.CycleID))
			if err != nil {
				return "", err
			}
			if snapshot.Cycle.Status == okr.CycleStatusActive {
				tier = okrScopeActiveCycle
			}
		}
		candidates = append(candidates, okrScopeCandidate{
			tenure:    string(pointer.TenureID),
			tier:      tier,
			updatedAt: pointer.UpdatedAt,
		})
	}
	if len(candidates) > 0 {
		return pickDirectionScope(candidates, manager), nil
	}

	cycles, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc, okrDirectionCyclePrefix(direction), okrPrefixEnd(okrDirectionCyclePrefix(direction)))
	if err != nil {
		return "", err
	}
	for i := range cycles {
		snapshot, err := okrDecode[okrwire.CycleSnapshot](&cycles[i])
		if err != nil {
			return "", err
		}
		if snapshot.Cycle.TenureID == "" {
			continue
		}
		updatedAt := snapshot.UpdatedAt
		if updatedAt.IsZero() {
			updatedAt = snapshot.Cycle.PeriodEnd
		}
		if updatedAt.IsZero() {
			updatedAt = snapshot.Cycle.PeriodStart
		}
		candidates = append(candidates, okrScopeCandidate{
			tenure:    string(snapshot.Cycle.TenureID),
			tier:      okrScopeCycleHistory,
			updatedAt: updatedAt,
			revision:  snapshot.Revision,
		})
	}
	if len(candidates) > 0 {
		return pickDirectionScope(candidates, manager), nil
	}

	controlRecords, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc, okrControlsPrefix(direction), okrPrefixEnd(okrControlsPrefix(direction)))
	if err != nil {
		return "", err
	}
	for i := range controlRecords {
		controls, err := okrDecode[okrwire.ControlsState](&controlRecords[i])
		if err != nil {
			return "", err
		}
		if controls.TenureID == "" {
			continue
		}
		candidates = append(candidates, okrScopeCandidate{
			tenure:   string(controls.TenureID),
			tier:     okrScopeMetadata,
			revision: controls.Revision,
		})
	}

	return pickDirectionScope(candidates, manager), nil
}

func (s *okrStore) controls(ctx context.Context, direction, tenure string) (okrwire.ControlsState, error) {
	state := okrwire.ControlsState{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
	}
	record, err := s.get(ctx, okrStateCollection, okrControlsKey(direction, tenure))
	if err != nil {
		return state, err
	}
	if record == nil {
		return state, nil
	}
	stored, err := okrDecode[okrwire.ControlsState](record)
	if err != nil {
		return state, err
	}
	stored.DirectionID = state.DirectionID
	stored.TenureID = state.TenureID
	return stored, nil
}

func (s *okrStore) cycle(ctx context.Context, direction, tenure, cycleID string) (okrwire.CycleSnapshot, error) {
	record, err := s.get(ctx, okrStateCollection, okrCycleKey(direction, tenure, cycleID))
	if err != nil {
		return okrwire.CycleSnapshot{}, err
	}
	if record == nil {
		return okrwire.CycleSnapshot{}, nil
	}
	snapshot, err := okrDecode[okrwire.CycleSnapshot](record)
	if err != nil {
		return okrwire.CycleSnapshot{}, err
	}
	return snapshot, nil
}

type okrActivePointer struct {
	DirectionID okrwire.DirectionID `json:"direction_id"`
	TenureID    okrwire.TenureID    `json:"tenure_id"`
	CycleID     okrwire.CycleID     `json:"cycle_id"`
	UpdatedAt   time.Time           `json:"updated_at"`
}
