// Package okrwire holds the pure records, enumerations and validation rules for direction OKR cycles.
//
// It depends only on the Go standard library. The attribution engine lives in the parent okr package.
//
//persona:layer contract
package okrwire

import (
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// Stable identifiers. Distinct ID kinds keep a direction, series, observation, change and ledger entry from being
// substituted for one another at a call boundary.
type (
	CycleID          string
	DirectionID      string
	TenureID         string
	MetricID         string
	SeriesID         string
	ObservationID    string
	ChangeID         string
	EntryID          string
	NumeratorID      string
	DenominatorID    string
	PopulationID     string
	CycleKeyResultID string
)

// CyclePhase is the working phase of a cycle. It describes the workflow, while CycleStatus describes whether the
// cycle is currently usable.
type CyclePhase string

const (
	CyclePhasePlanning CyclePhase = "planning"
	CyclePhaseTracking CyclePhase = "tracking"
	CyclePhaseReview   CyclePhase = "review"
	CyclePhaseClosed   CyclePhase = "closed"
)

// CycleStatus is the lifecycle state of a cycle.
type CycleStatus string

const (
	CycleStatusDraft     CycleStatus = "draft"
	CycleStatusActive    CycleStatus = "active"
	CycleStatusPaused    CycleStatus = "paused"
	CycleStatusCompleted CycleStatus = "completed"
	CycleStatusArchived  CycleStatus = "archived"
)

// Cycle is one independent objective period for a direction and a single tenure.
type Cycle struct {
	ID              CycleID     `json:"id"`
	DirectionID     DirectionID `json:"direction_id"`
	TenureID        TenureID    `json:"tenure_id"`
	Title           string      `json:"title"`
	Objective       string      `json:"objective,omitempty"`
	Phase           CyclePhase  `json:"phase"`
	PeriodStart     time.Time   `json:"period_start"`
	PeriodEnd       time.Time   `json:"period_end"`
	Status          CycleStatus `json:"status"`
	PreviousCycleID CycleID     `json:"previous_cycle_id,omitempty"`
	Revision        uint64      `json:"revision,omitempty"`
}

// Validate checks the identity and period of a cycle at an external input boundary.
func (c Cycle) Validate() error {
	switch {
	case c.ID == "":
		return fmt.Errorf("okr: cycle id is required")
	case c.DirectionID == "":
		return fmt.Errorf("okr: cycle %q has no direction id", c.ID)
	case c.TenureID == "":
		return fmt.Errorf("okr: cycle %q has no tenure id", c.ID)
	case c.Title == "":
		return fmt.Errorf("okr: cycle %q has no title", c.ID)
	}
	switch c.Phase {
	case CyclePhasePlanning, CyclePhaseTracking, CyclePhaseReview, CyclePhaseClosed:
	default:
		return fmt.Errorf("okr: cycle %q has invalid phase %q", c.ID, c.Phase)
	}
	switch c.Status {
	case CycleStatusDraft, CycleStatusActive, CycleStatusPaused, CycleStatusCompleted, CycleStatusArchived:
	default:
		return fmt.Errorf("okr: cycle %q has invalid status %q", c.ID, c.Status)
	}
	if c.PeriodStart.IsZero() || c.PeriodEnd.IsZero() {
		return fmt.Errorf("okr: cycle %q needs both period start and end", c.ID)
	}
	if !c.PeriodEnd.After(c.PeriodStart) {
		return fmt.Errorf("okr: cycle %q period end must be after its start", c.ID)
	}
	return nil
}

// MetricDirection says which movement is an improvement. It is not the direction's ID.
type MetricDirection string

const (
	LowerIsBetter  MetricDirection = "lower_is_better"
	HigherIsBetter MetricDirection = "higher_is_better"
)

// RatioScope identifies the definitions behind a ratio. The IDs describe what is counted, not the numeric size of the
// denominator. A changing denominator count is normal for a rate; a changing denominator or population ID is a
// definition migration and invalidates direct comparison.
type RatioScope struct {
	NumeratorID   NumeratorID   `json:"numerator_id"`
	DenominatorID DenominatorID `json:"denominator_id"`
	PopulationID  PopulationID  `json:"population_id,omitempty"`
}

// FactColumnID is the stable identifier of one fact-table column.
type FactColumnID string

// FactColumnType is the closed scalar type of a fact column.
type FactColumnType string

const (
	FactColumnBool   FactColumnType = "bool"
	FactColumnNumber FactColumnType = "number"
	FactColumnEnum   FactColumnType = "enum"
	FactColumnTypeID FactColumnType = "id"
)

// FactColumn describes one column of a FactSpec table. Enum lists the allowed tokens for an enum column and must be
// empty for every other type. Required columns must carry a non-missing value in every row. Unit is short metadata
// for numeric readings; it never holds free text.
type FactColumn struct {
	ID       FactColumnID   `json:"id"`
	Type     FactColumnType `json:"type"`
	Unit     string         `json:"unit,omitempty"`
	Enum     []string       `json:"enum,omitempty"`
	Required bool           `json:"required,omitempty"`
}

// MetricReductionOp is the closed set of deterministic aggregation operations supported on fact tables.
type MetricReductionOp string

const (
	// MetricReductionCount counts every row in the population.
	MetricReductionCount MetricReductionOp = "count"
	// MetricReductionCountMatch counts rows whose Match column equals Match.Value. Missing cells never match.
	MetricReductionCountMatch MetricReductionOp = "count_match"
	// MetricReductionRatioMatch divides the match count by the number of rows with a present value in the Match
	// column. Missing cells are excluded from both numerator and denominator; the raw parts and identities are
	// preserved in RatioSnapshot.
	MetricReductionRatioMatch MetricReductionOp = "ratio_match"
	// MetricReductionSum sums the present finite values of a number column. Missing cells contribute nothing and
	// an all-missing column yields no value instead of zero.
	MetricReductionSum MetricReductionOp = "sum"
)

// FactValueKind names the strict scalar form of one fact cell. A value has exactly one kind, and Missing is explicit.
type FactValueKind string

const (
	FactValueBool    FactValueKind = "bool"
	FactValueNumber  FactValueKind = "number"
	FactValueEnum    FactValueKind = "enum"
	FactValueID      FactValueKind = "id"
	FactValueMissing FactValueKind = "missing"
)

// FactCellID is a short identifier value held in an id-typed fact column.
type FactCellID string

// FactValue is one bounded scalar cell decoded from a stored fact contract. The payload field matching Kind carries
// the value; the other payload fields stay at their zero value.
type FactValue struct {
	Kind   FactValueKind `json:"kind"`
	Bool   bool          `json:"bool,omitempty"`
	Number *float64      `json:"number,omitempty"`
	Enum   string        `json:"enum,omitempty"`
	ID     FactCellID    `json:"id,omitempty"`
}

// ArtifactKind identifies a deterministic structured measurement report. The value is retained so historical
// observations decode their source kind even though artifact ingest is retired.
type ArtifactKind string

const (
	ArtifactCodeScaleReport  ArtifactKind = "code_scale_report"
	ArtifactBenchmarkReport  ArtifactKind = "benchmark_report"
	ArtifactStructuredReport ArtifactKind = "structured_report"
)

// FactMatch selects rows whose column value equals the given scalar. Value must be compatible with the column type
// and cannot be Missing.
type FactMatch struct {
	Column FactColumnID `json:"column"`
	Value  FactValue    `json:"value"`
}

// MetricReduction is one versioned deterministic metric rule. The ID is the metric it derives; Column is used by sum,
// while Match is used by count_match and ratio_match. DenominatorID names the ratio denominator definition and is
// required for ratio_match.
type MetricReduction struct {
	ID            MetricID          `json:"id"`
	Op            MetricReductionOp `json:"op"`
	Column        FactColumnID      `json:"column,omitempty"`
	Match         *FactMatch        `json:"match,omitempty"`
	DenominatorID DenominatorID     `json:"denominator_id,omitempty"`
}

// FactSpec is the versioned measurement contract for one flat two-dimensional fact table. Version must match
// StructuredReport.SchemaVersion. RowKey names the id column that identifies rows; PopulationID names the population
// every reduction counts. The canonical contract fingerprint covers columns, reductions, population, scope and
// comparable environment.
type FactSpec struct {
	Version      string            `json:"version"`
	RowKey       FactColumnID      `json:"row_key"`
	Columns      []FactColumn      `json:"columns"`
	PopulationID PopulationID      `json:"population_id"`
	Reductions   []MetricReduction `json:"reductions,omitempty"`
}

// Measurement bounds for a cycle's optional collector definition.
const (
	MeasurementMinCadence        = 5 * time.Minute
	MeasurementMaxCadence        = 7 * 24 * time.Hour
	MeasurementScriptMaxBytes    = 64 << 10
	MeasurementManifestMaxBytes  = 32 << 10
	MeasurementReadScopeMaxCount = 32
	MeasurementReadScopeMaxBytes = 512
	MeasurementMaxArgs           = 32
	MeasurementArgMaxBytes       = 4096
	MeasurementArgsTotalMaxBytes = 16 << 10
	MeasurementDirMaxBytes       = 4096
	MeasurementMachineMaxBytes   = 256
	MeasurementTimeoutMaxSeconds = 120
)

// MeasurementMachineID identifies the optional pinned node for scheduled script execution. It is the module
// contract's own name for the machine identity because the task-workspace module reaches Persona only through modapi.
type MeasurementMachineID string

// MeasurementScript describes the collector program attached to a cycle definition.
type MeasurementScript struct {
	MachineID      MeasurementMachineID `json:"machine_id,omitempty"`
	Interpreter    string               `json:"interpreter"`
	Source         string               `json:"source"`
	Args           []string             `json:"args,omitempty"`
	Directory      string               `json:"directory"`
	TimeoutSeconds int                  `json:"timeout_seconds"`
}

// MeasurementDefinition is the versioned measurement definition carried by a cycle snapshot. The script field is
// retained to decode historical cycles even though scheduled collection and script ingestion are retired.
type MeasurementDefinition struct {
	Version           string            `json:"version"`
	ExpectedCadence   time.Duration     `json:"expected_cadence"`
	DeclaredReadScope []string          `json:"declared_read_scope"`
	Script            MeasurementScript `json:"script"`
	FactSpec          FactSpec          `json:"fact_spec"`
}

// MetricSpec is one versioned metric definition. Baseline and Target are pointers so that zero is a valid value while
// an absent value remains distinct. BudgetLimit is retained only to decode cycles written before budget judgements
// were removed; new saves strip it.
type MetricSpec struct {
	ID                MetricID        `json:"id"`
	DirectionID       DirectionID     `json:"direction_id"`
	Title             string          `json:"title"`
	Unit              string          `json:"unit,omitempty"`
	Statistic         string          `json:"statistic,omitempty"`
	Direction         MetricDirection `json:"direction"`
	Baseline          *float64        `json:"baseline,omitempty"`
	Target            *float64        `json:"target,omitempty"`
	BudgetLimit       *float64        `json:"budget_limit,omitempty"`
	DefinitionVersion string          `json:"definition_version"`
	// MeasurementScope optionally pins the deterministic file/package/population scope that artifacts must use.
	MeasurementScope string      `json:"measurement_scope,omitempty"`
	RatioScope       *RatioScope `json:"ratio_scope,omitempty"`
}

// Validate checks a metric definition at an external input boundary.
func (m MetricSpec) Validate() error {
	if m.ID == "" {
		return fmt.Errorf("okr: metric id is required")
	}
	if m.DirectionID == "" {
		return fmt.Errorf("okr: metric %q has no direction id", m.ID)
	}
	if m.Title == "" {
		return fmt.Errorf("okr: metric %q has no title", m.ID)
	}
	if m.DefinitionVersion == "" {
		return fmt.Errorf("okr: metric %q has no definition version", m.ID)
	}
	if err := m.validateCalculation(); err != nil {
		return err
	}
	if m.RatioScope != nil && (m.RatioScope.NumeratorID == "" || m.RatioScope.DenominatorID == "") {
		return fmt.Errorf("okr: metric %q ratio scope needs numerator and denominator ids", m.ID)
	}
	return nil
}

func (m MetricSpec) validateCalculation() error {
	switch m.Direction {
	case LowerIsBetter, HigherIsBetter:
	default:
		return fmt.Errorf("okr: metric %q has invalid improvement direction %q", m.ID, m.Direction)
	}
	for _, check := range []struct {
		name  string
		value *float64
	}{
		{name: "baseline", value: m.Baseline},
		{name: "target", value: m.Target},
	} {
		if check.value != nil && !isFinite(*check.value) {
			return fmt.Errorf("okr: metric %q %s must be finite", m.ID, check.name)
		}
	}
	return nil
}

// SeriesRole marks how a series is used. Control and history series never replace the primary series in a target
// progress calculation.
type SeriesRole string

const (
	SeriesPrimary SeriesRole = "primary"
	SeriesControl SeriesRole = "control"
	SeriesHistory SeriesRole = "history"
)

// DefaultExpectedCadence and DefaultStaleAfter are the documented fallback
// freshness policy for legacy series stored before update cadence became
// required. New and edited series must declare a positive ExpectedCadence.
const (
	DefaultExpectedCadence = 24 * time.Hour
	DefaultStaleAfter      = 2 * DefaultExpectedCadence
)

// MetricSeries is one independently comparable environment and measurement setup. Observations from different
// environments or series are never added together.
type MetricSeries struct {
	ID                    SeriesID      `json:"id"`
	MetricID              MetricID      `json:"metric_id"`
	EnvFingerprint        string        `json:"env_fingerprint"`
	Role                  SeriesRole    `json:"role"`
	BaselineObservationID ObservationID `json:"baseline_observation_id,omitempty"`
	ExpectedCadence       time.Duration `json:"expected_cadence,omitempty"`
	// StaleAfter is the explicit maximum age of the latest real measurement. Zero falls back to twice
	// ExpectedCadence; legacy series with both zero fall back to DefaultStaleAfter (48h).
	StaleAfter time.Duration `json:"stale_after,omitempty"`
}

// Validate checks a new or edited series definition at an external input boundary.
// ExpectedCadence must be positive so every series can expire when updates stop.
func (s MetricSeries) Validate() error {
	if err := s.ValidateStored(); err != nil {
		return err
	}
	if s.ExpectedCadence <= 0 {
		return fmt.Errorf("okr: series %q expected cadence must be positive", s.ID)
	}
	return nil
}

// ValidateStored checks an already-stored series definition during lifecycle-only
// transitions (such as archiving a legacy cycle created before cadence became required).
func (s MetricSeries) ValidateStored() error {
	switch {
	case s.ID == "":
		return fmt.Errorf("okr: series id is required")
	case s.MetricID == "":
		return fmt.Errorf("okr: series %q has no metric id", s.ID)
	case s.EnvFingerprint == "":
		return fmt.Errorf("okr: series %q has no environment fingerprint", s.ID)
	}
	switch s.Role {
	case SeriesPrimary, SeriesControl, SeriesHistory:
	default:
		return fmt.Errorf("okr: series %q has invalid role %q", s.ID, s.Role)
	}
	if s.ExpectedCadence < 0 {
		return fmt.Errorf("okr: series %q expected cadence must not be negative", s.ID)
	}
	if s.StaleAfter < 0 {
		return fmt.Errorf("okr: series %q stale after must not be negative", s.ID)
	}
	return nil
}

// ObservationQuality records known measurement problems. The empty quality means that no quality annotation was
// supplied; it is usable by the calculator, but only the ingestion boundary may decide that it is trustworthy enough
// for a target or an attribution.
type ObservationQuality string

const (
	QualityUnspecified ObservationQuality = ""
	QualityVerified    ObservationQuality = "verified"
	QualityProvisional ObservationQuality = "provisional"
	QualitySuspect     ObservationQuality = "suspect"
	QualityInvalid     ObservationQuality = "invalid"
)

// RatioSnapshot preserves the raw parts of a ratio. Numerator and Denominator are values from the same measurement
// window. DenominatorID and PopulationID identify their definitions; changing either means the ratio is no longer
// comparable, even when the numeric rate looks like an improvement or regression.
type RatioSnapshot struct {
	Numerator     float64       `json:"numerator"`
	Denominator   float64       `json:"denominator"`
	DenominatorID DenominatorID `json:"denominator_id,omitempty"`
	PopulationID  PopulationID  `json:"population_id,omitempty"`
}

// Observation is one measured value. Value must already be the configured statistic for the series. In particular,
// never put an arithmetic mean of several P95 results here and call it a P95: combine raw samples or a mergeable
// distribution summary under the agreed statistic instead.
type Observation struct {
	ID                ObservationID      `json:"id"`
	SeriesID          SeriesID           `json:"series_id,omitempty"`
	Value             float64            `json:"value"`
	MeasuredAt        time.Time          `json:"measured_at"`
	EnvFingerprint    string             `json:"env_fingerprint"`
	SampleCount       int                `json:"sample_count,omitempty"`
	Dispersion        *float64           `json:"dispersion,omitempty"`
	MainCommit        string             `json:"main_commit,omitempty"`
	BaseCommit        string             `json:"base_commit,omitempty"`
	MainlineOrder     *uint64            `json:"mainline_order,omitempty"`
	BranchRefDelta    *float64           `json:"branch_ref_delta,omitempty"`
	IdempotencyKey    string             `json:"idempotency_key,omitempty"`
	Quality           ObservationQuality `json:"quality,omitempty"`
	Ratio             *RatioSnapshot     `json:"ratio,omitempty"`
	DefinitionVersion string             `json:"definition_version,omitempty"`
	MissingBefore     bool               `json:"missing_before,omitempty"`
	ArtifactRef       string             `json:"artifact_ref,omitempty"`
	ArtifactKind      ArtifactKind       `json:"artifact_kind,omitempty"`
	// MeasurementScope is the file, package or population definition used by a deterministic artifact. It is
	// compared across observations so a scope migration cannot silently become a performance or LOC improvement.
	MeasurementScope string `json:"measurement_scope,omitempty"`
	// FactContractFingerprint is the canonical versioned FactSpec identity a structured_report reduction was
	// produced under. It is compared across consecutive structured observations so a changed population, source
	// column or reduction rule is a definition migration even when DefinitionVersion and scope stay identical.
	// Empty for observations not produced by a structured report.
	FactContractFingerprint string `json:"fact_contract_fingerprint,omitempty"`
}

// Validate checks one reported observation at the ingestion boundary.
func (o Observation) Validate() error {
	if o.ID == "" {
		return fmt.Errorf("okr: observation id is required")
	}
	if !isFinite(o.Value) {
		return fmt.Errorf("okr: observation %q value must be finite", o.ID)
	}
	if o.SampleCount < 0 {
		return fmt.Errorf("okr: observation %q sample count must not be negative", o.ID)
	}
	if o.Dispersion != nil && (!isFinite(*o.Dispersion) || *o.Dispersion < 0) {
		return fmt.Errorf("okr: observation %q dispersion must be finite and non-negative", o.ID)
	}
	if o.BranchRefDelta != nil && !isFinite(*o.BranchRefDelta) {
		return fmt.Errorf("okr: observation %q branch reference delta must be finite", o.ID)
	}
	switch o.Quality {
	case QualityUnspecified, QualityVerified, QualityProvisional, QualitySuspect, QualityInvalid:
	default:
		return fmt.Errorf("okr: observation %q has invalid quality %q", o.ID, o.Quality)
	}
	if o.Ratio != nil {
		if !isFinite(o.Ratio.Numerator) || !isFinite(o.Ratio.Denominator) {
			return fmt.Errorf("okr: observation %q ratio parts must be finite", o.ID)
		}
		if o.Ratio.Denominator <= 0 {
			return fmt.Errorf("okr: observation %q ratio denominator must be positive", o.ID)
		}
	}
	if o.MeasuredAt.IsZero() && o.MainlineOrder == nil {
		return fmt.Errorf("okr: observation %q needs a measurement time or mainline order", o.ID)
	}
	return nil
}

// TrendEntry is the measured change over one interval between two settled observations. Entries are adjacent and
// non-overlapping. Delta is always To value minus From value; it is never a branch estimate.
type TrendEntry struct {
	ID             EntryID       `json:"id"`
	FromObsID      ObservationID `json:"from_obs_id"`
	ToObsID        ObservationID `json:"to_obs_id"`
	Delta          float64       `json:"delta"`
	FromMeasuredAt time.Time     `json:"from_measured_at,omitzero"`
	ToMeasuredAt   time.Time     `json:"to_measured_at,omitzero"`
}

// MeasurementTrust is the independent quality state of the current comparable measurement.
type MeasurementTrust string

const (
	MeasurementMissing           MeasurementTrust = "missing"
	MeasurementTrusted           MeasurementTrust = "trusted"
	MeasurementProvisional       MeasurementTrust = "provisional"
	MeasurementUntrusted         MeasurementTrust = "untrusted"
	MeasurementDefinitionChanged MeasurementTrust = "definition_changed"
)

// TargetStatus is the independent state of target completion.
type TargetStatus string

const (
	TargetNotConfigured TargetStatus = "not_configured"
	TargetNoBaseline    TargetStatus = "no_baseline"
	TargetNoMeasurement TargetStatus = "no_measurement"
	TargetAchieved      TargetStatus = "achieved"
	TargetNotAchieved   TargetStatus = "not_achieved"
	TargetIncomparable  TargetStatus = "incomparable"
)

// Reconciliation is the cycle-to-date result for one metric definition and one environment series.
//
// Current and NetChange are nil (omitted in JSON) when no usable current observation exists. The legacy attribution,
// budget, target-progress and significance fields remain on the wire for already released clients; new OKR logic does
// not derive or write them.
type Reconciliation struct {
	Baseline         float64  `json:"baseline"`
	Current          *float64 `json:"current,omitempty"`
	NetChange        *float64 `json:"net_change,omitempty"`
	VerifiedSelf     float64  `json:"verified_self"`
	VerifiedExternal float64  `json:"verified_external"`
	Unverified       float64  `json:"unverified"`
	ProgressRatio    *float64 `json:"progress_ratio,omitempty"`
	ChangeRate       *float64 `json:"change_rate,omitempty"`

	MeasurementTrust   MeasurementTrust `json:"measurement_trust"`
	TargetStatus       TargetStatus     `json:"target_status"`
	BudgetStatus       string           `json:"budget_status"`
	BudgetAnomaly      string           `json:"budget_anomaly"`
	ChangeSignificance string           `json:"change_significance"`
	AttributionStatus  string           `json:"attribution_status"`

	BaselineObservationID ObservationID `json:"baseline_observation_id,omitempty"`
	CurrentObservationID  ObservationID `json:"current_observation_id,omitempty"`
}

// BreakpointReason explains why an interval is not a continuous, fully observed comparison.
type BreakpointReason string

const (
	BreakpointMissingSamples       BreakpointReason = "missing_samples"
	BreakpointUntrustedObservation BreakpointReason = "untrusted_observation"
	BreakpointDefinitionMigration  BreakpointReason = "definition_migration"
)

// Breakpoint marks a gap or incomparable boundary. The reconciler never inserts a zero-valued observation to fill it.
type Breakpoint struct {
	FromObsID ObservationID    `json:"from_obs_id"`
	ToObsID   ObservationID    `json:"to_obs_id"`
	Reason    BreakpointReason `json:"reason"`
}

// DefinitionMigration records a statistical definition or ratio-scope change. The new value is not compared with the
// old baseline, because doing so could turn a denominator or population change into a fake regression.
type DefinitionMigration struct {
	FromObsID             ObservationID `json:"from_obs_id"`
	ToObsID               ObservationID `json:"to_obs_id"`
	FromDefinitionVersion string        `json:"from_definition_version"`
	ToDefinitionVersion   string        `json:"to_definition_version"`
	FromDenominatorID     DenominatorID `json:"from_denominator_id,omitempty"`
	ToDenominatorID       DenominatorID `json:"to_denominator_id,omitempty"`
	FromPopulationID      PopulationID  `json:"from_population_id,omitempty"`
	ToPopulationID        PopulationID  `json:"to_population_id,omitempty"`
	// FromContractFingerprint/ToContractFingerprint record a structured FactSpec identity change between
	// consecutive observations when definition version and scope were unchanged.
	FromContractFingerprint string `json:"from_contract_fingerprint,omitempty"`
	ToContractFingerprint   string `json:"to_contract_fingerprint,omitempty"`
}

// IsolatedGroup lists observations that were not mixed into this series because their series or environment differed.
type IsolatedGroup struct {
	SeriesID       SeriesID        `json:"series_id,omitempty"`
	EnvFingerprint string          `json:"env_fingerprint"`
	ObservationIDs []ObservationID `json:"observation_ids"`
}

// Result is a complete deterministic recomputation from a set of observations.
type Result struct {
	Reconciliation
	Entries     []TrendEntry         `json:"entries"`
	Breakpoints []Breakpoint         `json:"breakpoints,omitempty"`
	Migration   *DefinitionMigration `json:"migration,omitempty"`
	Isolated    []IsolatedGroup      `json:"isolated,omitempty"`
}

// KeyResultStatus is the lead's judgment of one key result. The server never derives it from
// measured numbers; only the live direction lead writes it.
type KeyResultStatus string

const (
	KeyResultMet     KeyResultStatus = "met"
	KeyResultPartial KeyResultStatus = "partial"
	KeyResultNotMet  KeyResultStatus = "not_met"
	KeyResultPaused  KeyResultStatus = "paused"
)

// CycleKeyResult length bounds. Text is measured in runes so CJK copy is limited by characters, not bytes.
const (
	KeyResultsMaxCount        = 8
	KeyResultIDMaxLength      = 128
	KeyResultTitleMaxLength   = 200
	KeyResultTextMaxLength    = 2000
	KeyResultEvidenceMaxCount = 10
	KeyResultEvidenceTitleMax = 200
	KeyResultEvidenceURLMax   = 2048
	KeyResultCommitMaxLength  = 128
)

// KeyResultEvidenceLink is one title-plus-link proof attached to a key result judgment.
type KeyResultEvidenceLink struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// CycleKeyResult is one judged outcome of a cycle. It lives inside the cycle snapshot record, never in a
// second collection. MetricIDs only reference metrics defined on the same cycle and are supporting
// evidence, not the judgment itself.
type CycleKeyResult struct {
	ID             CycleKeyResultID        `json:"id"`
	Title          string                  `json:"title"`
	Status         KeyResultStatus         `json:"status"`
	Acceptance     string                  `json:"acceptance"`
	Reason         string                  `json:"reason"`
	Gap            string                  `json:"gap,omitempty"`
	Next           string                  `json:"next,omitempty"`
	Evidence       []KeyResultEvidenceLink `json:"evidence,omitempty"`
	VerifiedCommit string                  `json:"verified_commit,omitempty"`
	VerifiedAt     *time.Time              `json:"verified_at,omitempty"`
	MetricIDs      []MetricID              `json:"metric_ids,omitempty"`
}

// ValidateKeyResult validates one key result at an external input boundary. metricIDs is the set of
// metric definitions on the same cycle; an empty set means the cycle defines no metrics yet.
func (k CycleKeyResult) Validate(metricIDs map[MetricID]struct{}) error {
	label := string(k.ID)
	if label == "" {
		return fmt.Errorf("okr: key result id is required")
	}
	if utf8.RuneCountInString(label) > KeyResultIDMaxLength {
		return fmt.Errorf("okr: key result %q id must be at most %d characters", label, KeyResultIDMaxLength)
	}
	if strings.TrimSpace(k.Title) == "" {
		return fmt.Errorf("okr: key result %q title is required", label)
	}
	if utf8.RuneCountInString(k.Title) > KeyResultTitleMaxLength {
		return fmt.Errorf("okr: key result %q title must be at most %d characters", label, KeyResultTitleMaxLength)
	}
	switch k.Status {
	case KeyResultMet, KeyResultPartial, KeyResultNotMet, KeyResultPaused:
	default:
		return fmt.Errorf("okr: key result %q has invalid status %q", label, k.Status)
	}
	for field, value := range map[string]string{
		"acceptance": k.Acceptance,
		"reason":     k.Reason,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("okr: key result %q %s is required", label, field)
		}
		if utf8.RuneCountInString(value) > KeyResultTextMaxLength {
			return fmt.Errorf("okr: key result %q %s must be at most %d characters", label, field, KeyResultTextMaxLength)
		}
	}
	for field, value := range map[string]string{
		"gap":  k.Gap,
		"next": k.Next,
	} {
		if utf8.RuneCountInString(value) > KeyResultTextMaxLength {
			return fmt.Errorf("okr: key result %q %s must be at most %d characters", label, field, KeyResultTextMaxLength)
		}
	}
	if len(k.Evidence) > KeyResultEvidenceMaxCount {
		return fmt.Errorf("okr: key result %q evidence list must have at most %d entries", label, KeyResultEvidenceMaxCount)
	}
	for i, link := range k.Evidence {
		if strings.TrimSpace(link.Title) == "" {
			return fmt.Errorf("okr: key result %q evidence[%d] title is required", label, i)
		}
		if utf8.RuneCountInString(link.Title) > KeyResultEvidenceTitleMax {
			return fmt.Errorf("okr: key result %q evidence[%d] title must be at most %d characters", label, i, KeyResultEvidenceTitleMax)
		}
		if err := validateKeyResultURL(link.URL); err != nil {
			return fmt.Errorf("okr: key result %q evidence[%d] url: %w", label, i, err)
		}
	}
	if k.VerifiedCommit != "" {
		if utf8.RuneCountInString(k.VerifiedCommit) > KeyResultCommitMaxLength {
			return fmt.Errorf("okr: key result %q verified_commit must be at most %d characters", label, KeyResultCommitMaxLength)
		}
	}
	if k.VerifiedAt != nil {
		if k.VerifiedAt.IsZero() {
			return fmt.Errorf("okr: key result %q verified_at must be a real timestamp", label)
		}
	}
	seenMetrics := map[MetricID]struct{}{}
	for _, id := range k.MetricIDs {
		if id == "" {
			return fmt.Errorf("okr: key result %q metric_ids contains an empty id", label)
		}
		if _, duplicate := seenMetrics[id]; duplicate {
			return fmt.Errorf("okr: key result %q lists metric %q more than once", label, id)
		}
		seenMetrics[id] = struct{}{}
		if _, ok := metricIDs[id]; !ok {
			return fmt.Errorf("okr: key result %q metric_ids references metric %q that is not defined on this cycle", label, id)
		}
	}
	return nil
}

// ValidateKeyResults checks the ordered list as a whole: at most KeyResultsMaxCount entries and
// cycle-unique stable ids.
func ValidateKeyResults(results []CycleKeyResult, metricIDs map[MetricID]struct{}) error {
	if len(results) > KeyResultsMaxCount {
		return fmt.Errorf("okr: cycle has %d key results; at most %d are allowed", len(results), KeyResultsMaxCount)
	}
	seen := map[CycleKeyResultID]struct{}{}
	for i := range results {
		id := results[i].ID
		if _, duplicate := seen[id]; duplicate {
			return fmt.Errorf("okr: duplicate key result id %q", id)
		}
		seen[id] = struct{}{}
		if err := results[i].Validate(metricIDs); err != nil {
			return err
		}
	}
	return nil
}

// validateKeyResultURL accepts only http/https URLs and site-local paths. Protocol-relative
// ("//host") and other schemes are rejected.
func validateKeyResultURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("url is required")
	}
	if len(raw) > KeyResultEvidenceURLMax {
		return fmt.Errorf("url must be at most %d characters", KeyResultEvidenceURLMax)
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return fmt.Errorf("url must not contain whitespace")
	}
	if strings.HasPrefix(raw, "/") {
		if strings.HasPrefix(raw, "//") {
			return fmt.Errorf("site path must start with a single slash")
		}
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid url %q: %w", raw, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("only http, https and site paths are allowed")
	}
	if parsed.Host == "" {
		return fmt.Errorf("http(s) url needs a host")
	}
	return nil
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}
