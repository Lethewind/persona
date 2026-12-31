package taskworkspace

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func (s *okrStore) loadObservations(ctx context.Context, direction, tenure, cycle string) ([]okrwire.Observation, error) {
	prefix := okrObservationPrefix(direction, tenure, cycle)
	records, err := s.scanAll(ctx, okrObservationCollection, modapi.RecordScanSortAsc, prefix, okrPrefixEnd(prefix))
	if err != nil {
		return nil, err
	}
	observations := make([]okrwire.Observation, 0, len(records))
	for i := range records {
		observation, err := okrDecode[okrwire.Observation](&records[i])
		if err != nil {
			return nil, err
		}
		observations = append(observations, observation)
	}
	return observations, nil
}

func okrMetric(snapshot okrwire.CycleSnapshot, series okrwire.MetricSeries) (okrwire.MetricSpec, error) {
	for _, metric := range snapshot.Metrics {
		if metric.ID == series.MetricID {
			return metric, nil
		}
	}
	return okrwire.MetricSpec{}, okrInvalidf("series %s refers to unknown metric %s", series.ID, series.MetricID)
}

func mapOKRReconcileError(err error) error {
	switch {
	case errors.Is(err, okr.ErrIdempotencyConflict), errors.Is(err, okr.ErrObservationConflict),
		errors.Is(err, okr.ErrBaselineConflict), errors.Is(err, okr.ErrBaselineNotFound):
		return fmt.Errorf("%w: %v", errOKRConflict, err)
	default:
		return okrInvalidf("%v", err)
	}
}

func (s *okrStore) reconcileSeries(snapshot okrwire.CycleSnapshot, series okrwire.MetricSeries, observations []okrwire.Observation, now time.Time) (okrwire.SeriesState, error) {
	metric, err := okrMetric(snapshot, series)
	if err != nil {
		return okrwire.SeriesState{}, err
	}
	result, err := okr.Reconcile(metric, series, observations)
	if err != nil {
		return okrwire.SeriesState{}, mapOKRReconcileError(err)
	}
	recent := result.Entries
	if len(recent) > okrRecentEntries {
		recent = recent[len(recent)-okrRecentEntries:]
	}
	breakpoints := result.Breakpoints
	if len(breakpoints) > okrRollupBreakpointLimit {
		breakpoints = breakpoints[len(breakpoints)-okrRollupBreakpointLimit:]
	}
	var lastMeasuredAt time.Time
	if result.Current != nil {
		lastMeasuredAt = okrLatestMeasuredAt(series, observations)
	}
	hasTimestamps, windows := okrWindowSummaries(result.Entries, lastMeasuredAt, now)
	if result.Current == nil {
		for i := range windows {
			windows[i].Available = false
		}
	}
	state := okrwire.SeriesState{
		Series:         series,
		Reconciliation: result.Reconciliation,
		Migration:      result.Migration,
		Breakpoints:    append([]okrwire.Breakpoint(nil), breakpoints...),
		RecentEntries:  append([]okrwire.TrendEntry(nil), recent...),
		LastMeasuredAt: lastMeasuredAt,
		HasTimestamps:  hasTimestamps,
		Windows:        windows,
		UpdatedAt:      now,
	}
	// Read paths recompute freshness against the current stored control value, so revoking authorization takes
	// effect without waiting for a new observation.
	okrApplyFreshness(&state, true, now)
	return state, nil
}

func (s *okrStore) reconcileAll(snapshot okrwire.CycleSnapshot, observations []okrwire.Observation, now time.Time) ([]okrwire.SeriesState, error) {
	states := make([]okrwire.SeriesState, 0, len(snapshot.Series))
	for _, series := range snapshot.Series {
		state, err := s.reconcileSeries(snapshot, series, observations, now)
		if err != nil {
			return nil, err
		}
		states = append(states, state)
	}
	return states, nil
}

// reconcileAllRead recomputes current freshness and windows for a board response, but keeps the persisted rollup
// timestamp for older clients.
func (s *okrStore) reconcileAllRead(ctx context.Context, direction, tenure, cycle string, snapshot okrwire.CycleSnapshot, observations []okrwire.Observation, now time.Time) ([]okrwire.SeriesState, error) {
	states, err := s.reconcileAll(snapshot, observations, now)
	if err != nil {
		return nil, err
	}
	records, err := s.scanAll(ctx, okrRollupCollection, modapi.RecordScanSortAsc, okrRollupPrefix(direction, tenure, cycle), okrPrefixEnd(okrRollupPrefix(direction, tenure, cycle)))
	if err != nil {
		return nil, err
	}
	updatedAt := make(map[okrwire.SeriesID]time.Time, len(records))
	for i := range records {
		rollup, err := okrDecode[okrwire.SeriesState](&records[i])
		if err != nil {
			return nil, err
		}
		updatedAt[rollup.Series.ID] = rollup.UpdatedAt
	}
	for i := range states {
		states[i].UpdatedAt = snapshot.UpdatedAt
		if persisted := updatedAt[states[i].Series.ID]; !persisted.IsZero() {
			states[i].UpdatedAt = persisted
		}
	}
	return states, nil
}

func (s *okrStore) board(ctx context.Context, query okrwire.DirectionQuery) (okrwire.Board, error) {
	if err := s.ready(); err != nil {
		return okrwire.Board{}, err
	}
	direction := string(query.DirectionID)
	if direction == "" {
		return okrwire.Board{}, okrInvalidf("direction id is required")
	}
	tenure, err := s.resolveTenure(ctx, direction, string(query.TenureID))
	if err != nil {
		return okrwire.Board{}, err
	}
	permissions, err := s.controls(ctx, direction, tenure)
	if err != nil {
		return okrwire.Board{}, err
	}
	board := okrwire.Board{
		DirectionID:      query.DirectionID,
		TenureID:         okrwire.TenureID(tenure),
		Controls:         permissions.Controls,
		ControlsRevision: permissions.Revision,
		Metrics:          []okrwire.MetricBoard{},
	}

	pointerRecord, err := s.get(ctx, okrStateCollection, okrActiveKey(direction, tenure))
	if err != nil {
		return okrwire.Board{}, err
	}
	if pointerRecord == nil {
		return board, nil
	}
	pointer, err := okrDecode[okrActivePointer](pointerRecord)
	if err != nil {
		return okrwire.Board{}, err
	}
	snapshot, err := s.cycle(ctx, direction, tenure, string(pointer.CycleID))
	if err != nil {
		return okrwire.Board{}, err
	}
	if snapshot.Cycle.ID == "" {
		return board, nil
	}
	board.Cycle = &snapshot
	now := s.now().UTC()
	observations, err := s.loadObservations(ctx, direction, tenure, string(snapshot.Cycle.ID))
	if err != nil {
		return okrwire.Board{}, err
	}
	// Recompute freshness and windows at read time from the complete ledger while retaining the last persisted
	// rollup timestamp for older clients.
	states, err := s.reconcileAllRead(ctx, direction, tenure, string(snapshot.Cycle.ID), snapshot, observations, now)
	if err != nil {
		return okrwire.Board{}, err
	}
	for i := range states {
		okrApplyFreshness(&states[i], permissions.CollectionAuthorized, now)
	}
	bySeries := make(map[okrwire.SeriesID]okrwire.SeriesState, len(states))
	for _, state := range states {
		bySeries[state.Series.ID] = state
	}

	for _, metric := range snapshot.Metrics {
		metricBoard := okrwire.MetricBoard{Metric: metric, Series: []okrwire.SeriesState{}}
		for _, series := range snapshot.Series {
			if series.MetricID != metric.ID {
				continue
			}
			if metricBoard.PrimarySeriesID == "" || series.Role == okr.SeriesPrimary {
				metricBoard.PrimarySeriesID = series.ID
			}
			state, ok := bySeries[series.ID]
			if !ok {
				state = okrwire.SeriesState{Series: series, UpdatedAt: snapshot.UpdatedAt}
			}
			state.Series = series
			metricBoard.Series = append(metricBoard.Series, state)
		}
		board.Metrics = append(board.Metrics, metricBoard)
	}
	return board, nil
}
