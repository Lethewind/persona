package taskworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// commitCountRecords wraps the in-memory records store and counts Commit batches so tests can prove the retained
// read path never writes back into the frozen collections.
type commitCountRecords struct {
	*memoryRecords
	commits int
}

func (c *commitCountRecords) Commit(ctx context.Context, req modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	c.commits++
	return c.memoryRecords.Commit(ctx, req)
}

type fakeLeadAuthority struct {
	tenure string
	err    error
	calls  int
	dir    modapi.WorkspaceDirectionID
}

func (l *fakeLeadAuthority) AuthorizeDirectionLead(_ context.Context, _ modapi.ToolCall, direction modapi.WorkspaceDirectionID) (modapi.WorkspaceTenureID, error) {
	l.calls++
	l.dir = direction
	if l.err != nil {
		return "", l.err
	}
	return modapi.WorkspaceTenureID(l.tenure), nil
}

// seedLegacyBoard writes frozen records directly (as the retired writers once did) and returns the store and the
// seeded direction/tenure/cycle. It is test setup only: production code under test stays read-only.
func seedLegacyBoard(t *testing.T) (*commitCountRecords, *okrStore, string, string, string) {
	t.Helper()
	records := &commitCountRecords{memoryRecords: newMemoryRecords()}
	store := newOKRStore(records)
	fixedNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return fixedNow }

	const direction, tenure, cycleID = "dir-legacy", "tenure-legacy", "cycle-legacy"
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	cycle := okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{
			ID:          okrwire.CycleID(cycleID),
			Title:       "Legacy wave",
			Objective:   "Reduce latency",
			Phase:       "tracking",
			Status:      "active",
			PeriodStart: start,
			PeriodEnd:   start.Add(7 * 24 * time.Hour),
		},
		Metrics: []okrwire.MetricSpec{{
			ID:                "latency",
			DirectionID:       okrwire.DirectionID(direction),
			Title:             "P95 latency",
			Unit:              "ms",
			Direction:         "lower_is_better",
			Baseline:          okrFloatPtr(100),
			Target:            okrFloatPtr(80),
			DefinitionVersion: "v1",
		}},
		Series: []okrwire.MetricSeries{{
			ID:              "primary",
			MetricID:        "latency",
			EnvFingerprint:  "linux-amd64",
			Role:            okrwire.SeriesPrimary,
			ExpectedCadence: 24 * time.Hour,
		}},
		Revision:  3,
		UpdatedAt: fixedNow,
	}
	pointer := okrActivePointer{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
		CycleID:     okrwire.CycleID(cycleID),
		UpdatedAt:   fixedNow,
	}
	controls := okrwire.ControlsState{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
		Controls:    okrwire.Controls{CollectionAuthorized: true},
		Revision:    1,
	}
	order := uint64(1)
	observation := okrwire.Observation{
		ID:             "obs-1",
		SeriesID:       "primary",
		Value:          90,
		MeasuredAt:     fixedNow,
		EnvFingerprint: "linux-amd64",
		MainlineOrder:  &order,
		IdempotencyKey: "obs-1",
		Quality:        okrwire.QualityVerified,
	}
	rollup := okrwire.SeriesState{
		Series:    okrwire.MetricSeries{ID: "primary", MetricID: "latency"},
		UpdatedAt: fixedNow,
	}

	// Inject fields removed by later contracts into the stored cycle and rollup JSON. Go's decoder ignores unknown
	// fields, so the board must still render the legacy records.
	cycleData := mustMarshal(t, withLegacyCycleFields(t, cycle))
	rollupData := mustMarshal(t, withLegacyRollupFields(t, rollup))

	ops := []modapi.RecordOperation{
		seedOpWithData(okrStateCollection, okrActiveKey(direction, tenure), okrActivePrefix(direction), mustMarshal(t, pointer)),
		seedOpWithData(okrStateCollection, okrCycleKey(direction, tenure, cycleID), okrDirectionCyclePrefix(direction), cycleData),
		seedOpWithData(okrStateCollection, okrControlsKey(direction, tenure), okrControlsPrefix(direction), mustMarshal(t, controls)),
		seedOpWithData(okrObservationCollection, "obs-1", okrObservationPrefix(direction, tenure, cycleID), mustMarshal(t, observation)),
		seedOpWithData(okrRollupCollection, "rollup-primary", okrRollupPrefix(direction, tenure, cycleID), rollupData),
	}

	// Historical evidence is seeded into the frozen evidence collection but no retained route reads it.
	evidence := map[string]any{
		"id":          "old-change",
		"kind":        "change",
		"occurred_at": fixedNow.Format("2006-01-02T15:04:05.000000000Z"),
		"change":      map[string]any{"id": "old-change", "state": "verified_self", "order": 1},
	}
	evidenceData, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	ops = append(ops, modapi.RecordOperation{
		Op:         modapi.RecordOpPut,
		Collection: modapi.RecordCollection(okrEvidenceCollection),
		Key:        okrKey("evidence-old-change"),
		Expected:   0,
		Data:       evidenceData,
	})

	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: ops}); err != nil {
		t.Fatalf("seed records: %v", err)
	}
	// Reset the counter so the assertions measure only the retained read path.
	records.commits = 0
	return records, store, direction, tenure, cycleID
}

func withLegacyCycleFields(t *testing.T, cycle okrwire.CycleSnapshot) map[string]any {
	t.Helper()
	m := mustDecodeMap(t, mustMarshal(t, cycle))
	metrics := m["metrics"].([]any)
	metricMap := metrics[0].(map[string]any)
	metricMap["budget_limit"] = 120
	metricMap["noise_policy"] = map[string]any{"absolute_threshold": 1}
	m["legacy_unknown"] = "ignored"
	return m
}

func withLegacyRollupFields(t *testing.T, rollup okrwire.SeriesState) map[string]any {
	t.Helper()
	m := mustDecodeMap(t, mustMarshal(t, rollup))
	m["verified_self"] = -10
	m["budget_status"] = "exceeded"
	m["attribution_status"] = "mixed"
	return m
}

func seedOpWithData(collection, key string, sortPrefix, data []byte) modapi.RecordOperation {
	return modapi.RecordOperation{
		Op:         modapi.RecordOpPut,
		Collection: modapi.RecordCollection(collection),
		Key:        okrKey(key),
		Expected:   0,
		SortKey:    append(append([]byte(nil), sortPrefix...), []byte("seed")...),
		Data:       data,
	}
}

func okrFloatPtr(v float64) *float64 { return &v }

func mustDecodeMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func mustMarshal(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestBoardReadsFrozenLegacyRecords proves the GET board assembly decodes old cycles, observations and rollups, and
// that reading never commits a write back into the four frozen collections.
func TestBoardReadsFrozenLegacyRecords(t *testing.T) {
	records, store, direction, tenure, _ := seedLegacyBoard(t)

	board, err := store.board(t.Context(), okrwire.DirectionQuery{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
	})
	if err != nil {
		t.Fatalf("board with legacy records: %v", err)
	}
	if board.Cycle == nil || board.Cycle.Cycle.ID != "cycle-legacy" {
		t.Fatalf("board cycle missing: %+v", board.Cycle)
	}
	if len(board.Metrics) != 1 || len(board.Metrics[0].Series) != 1 {
		t.Fatalf("board metrics = %+v", board.Metrics)
	}
	series := board.Metrics[0].Series[0]
	if series.Current == nil || *series.Current != 90 {
		t.Fatalf("current = %v, want 90", series.Current)
	}
	if series.LastMeasuredAt.IsZero() {
		t.Fatal("last measured at missing")
	}
	if !board.Controls.CollectionAuthorized {
		t.Fatalf("stored controls not read: %+v", board.Controls)
	}
	if records.commits != 0 {
		t.Fatalf("board read committed %d batches; reads must not write", records.commits)
	}

	// The frozen evidence record stays byte-identical after the board read.
	evidence, err := store.get(t.Context(), okrEvidenceCollection, "evidence-old-change")
	if err != nil || evidence == nil {
		t.Fatalf("evidence record lost: %v %+v", err, evidence)
	}
	if !strings.Contains(string(evidence.Data), `"old-change"`) {
		t.Fatalf("evidence mutated: %s", evidence.Data)
	}
}

// TestOKRGetToolRequiresLeadAuthority proves the read-only MCP tool enforces the same live-lead seat as the retired
// write tools and serves the board only after authorization.
func TestOKRGetToolRequiresLeadAuthority(t *testing.T) {
	_, store, direction, _, _ := seedLegacyBoard(t)
	tool := mustFindOKRTool(t, store)

	call := func() modapi.ToolCall {
		return modapi.ToolCall{Args: modapi.ToolArgs(`{"direction_id":"` + direction + `"}`)}
	}

	// No authority port: fail closed with a forbidden error.
	if _, err := tool.Run(t.Context(), call()); !errors.Is(err, errOKRForbidden) {
		t.Fatalf("missing lead authority error = %v, want forbidden", err)
	}

	// Authority rejects the caller.
	denied := &fakeLeadAuthority{err: errors.New("not the lead seat")}
	store.lead = denied
	if _, err := tool.Run(t.Context(), call()); !errors.Is(err, errOKRForbidden) {
		t.Fatalf("denied lead error = %v, want forbidden", err)
	}
	if denied.calls != 1 || string(denied.dir) != direction {
		t.Fatalf("authority not consulted for %q: calls=%d dir=%q", direction, denied.calls, denied.dir)
	}

	// Authorized lead gets the read board.
	allowed := &fakeLeadAuthority{tenure: "tenure-legacy"}
	store.lead = allowed
	result, err := tool.Run(t.Context(), call())
	if err != nil {
		t.Fatalf("authorized get: %v", err)
	}
	if !strings.Contains(result.Text, `"cycle-legacy"`) {
		t.Fatalf("tool result missing board cycle: %s", result.Text)
	}
	if allowed.calls != 1 {
		t.Fatalf("authority calls = %d, want 1", allowed.calls)
	}
}

func mustFindOKRTool(t *testing.T, store *okrStore) modapi.MCPTool {
	t.Helper()
	for _, tool := range okrTools(store, testPrompts{}) {
		if tool.Name == "workspace_okr_get" {
			return tool
		}
	}
	t.Fatal("workspace_okr_get tool not registered")
	return modapi.MCPTool{}
}

// TestOKRGetRouteServesBoard asserts the sole remaining HTTP route reads the board over HTTP.
func TestOKRGetRouteServesBoard(t *testing.T) {
	_, store, direction, _, _ := seedLegacyBoard(t)
	routes := okrRoutes(store)
	if len(routes) != 1 || routes[0].method != http.MethodGet ||
		routes[0].path != "/okr/directions/{id}" {
		t.Fatalf("routes = %+v, want only GET /okr/directions/{id}", routes)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/modules/task-workspace/okr/directions/{id}", routes[0].handle)
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/modules/task-workspace/okr/directions/"+direction+"?tenure_id=tenure-legacy", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"cycle-legacy"`) {
		t.Fatalf("body missing cycle: %s", rec.Body.String())
	}
}
