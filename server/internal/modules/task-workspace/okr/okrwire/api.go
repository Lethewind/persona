package okrwire

import "time"

// Controls are the four independent permissions of one direction tenure. Enabling or disabling one field never
// changes another. The values are historical read-only state: the write paths that changed them are retired, so the
// board only reports the stored values.
type Controls struct {
	UIVisible            bool `json:"ui_visible"`
	TargetAccepted       bool `json:"target_accepted"`
	CollectionAuthorized bool `json:"collection_authorized"`
	AlertsSubscribed     bool `json:"alerts_subscribed"`
}

// ControlsState is the persisted permission state and its monotonic revision.
type ControlsState struct {
	DirectionID DirectionID `json:"direction_id"`
	TenureID    TenureID    `json:"tenure_id"`
	Controls
	Revision uint64 `json:"revision"`
}

// CycleSnapshot is one complete version of a cycle and its metric and series definitions. Revision is the
// application-level optimistic version recorded when the cycle was written.
type CycleSnapshot struct {
	Cycle       Cycle                  `json:"cycle"`
	KeyResults  []CycleKeyResult       `json:"key_results,omitempty"`
	Metrics     []MetricSpec           `json:"metrics"`
	Series      []MetricSeries         `json:"series,omitempty"`
	Measurement *MeasurementDefinition `json:"measurement,omitempty"`
	Revision    uint64                 `json:"revision"`
	UpdatedAt   time.Time              `json:"updated_at"`
}

// FreshnessState is the server-computed age of the latest real observation.
type FreshnessState string

const (
	FreshnessMissing FreshnessState = "missing"
	FreshnessFresh   FreshnessState = "fresh"
	FreshnessStale   FreshnessState = "stale"
)

// CollectionState describes whether the stored collection control authorized measurements. It is retained for
// historical boards; scheduled collection and manual runs are retired.
type CollectionState string

const (
	CollectionActive       CollectionState = "active"
	CollectionUnauthorized CollectionState = "unauthorized"
	CollectionOffline      CollectionState = "offline"
	CollectionUnconfigured CollectionState = "unconfigured"
)

// WindowSummary is the trend aggregation over one time window. Timed windows are unavailable when any interval lacks a
// real measurement time. The all window remains available for mainline-order-only observations.
type WindowSummary struct {
	Window        string  `json:"window"`
	Available     bool    `json:"available"`
	HasTimestamps bool    `json:"has_timestamps"`
	NetChange     float64 `json:"delta"`
	EventCount    int     `json:"event_count"`
}

// SeriesState is the latest derived result for one independently comparable series.
type SeriesState struct {
	Series MetricSeries `json:"series"`
	Reconciliation
	Migration     *DefinitionMigration `json:"migration,omitempty"`
	Breakpoints   []Breakpoint         `json:"breakpoints,omitempty"`
	RecentEntries []TrendEntry         `json:"recent_entries,omitempty"`
	// LastMeasuredAt is the greatest real measured_at among usable observations, never the rollup UpdatedAt.
	LastMeasuredAt  time.Time       `json:"last_measured_at,omitzero"`
	FreshnessState  FreshnessState  `json:"freshness_state"`
	CollectionState CollectionState `json:"collection_state"`
	HasTimestamps   bool            `json:"has_timestamps"`
	Windows         []WindowSummary `json:"windows,omitempty"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

// MetricBoard joins a metric definition with all of its current series results.
type MetricBoard struct {
	Metric          MetricSpec    `json:"metric"`
	PrimarySeriesID SeriesID      `json:"primary_series_id,omitempty"`
	Series          []SeriesState `json:"series"`
}

// Board is the current direction-tenure snapshot. The server supplies every derived value from the frozen records.
type Board struct {
	DirectionID      DirectionID    `json:"direction_id"`
	TenureID         TenureID       `json:"tenure_id"`
	Controls         Controls       `json:"controls"`
	ControlsRevision uint64         `json:"controls_revision"`
	Cycle            *CycleSnapshot `json:"cycle,omitempty"`
	Metrics          []MetricBoard  `json:"metrics"`
}

// DirectionQuery identifies one direction and, optionally, one of its tenures. Empty TenureID resolves the current
// tenure bound by the active-cycle pointer and falls back to the initial tenure.
type DirectionQuery struct {
	DirectionID DirectionID `json:"direction_id"`
	TenureID    TenureID    `json:"tenure_id,omitempty"`
}
