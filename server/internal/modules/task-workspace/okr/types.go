// Package okr computes deterministic three-state attribution for direction OKR metric series.
//
// It depends only on the Go standard library and the pure okrwire contract package. It has no database, HTTP, clock,
// identity or Persona Core dependency: callers supply authoritative facts, and every result can be recomputed from
// those facts. The aliases keep the engine's public contract under okr while the record shapes live in okrwire.
//
//persona:layer library
package okr

import (
	"math"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

type (
	CycleID       = okrwire.CycleID
	DirectionID   = okrwire.DirectionID
	TenureID      = okrwire.TenureID
	MetricID      = okrwire.MetricID
	SeriesID      = okrwire.SeriesID
	ObservationID = okrwire.ObservationID
	ChangeID      = okrwire.ChangeID
	EntryID       = okrwire.EntryID
	NumeratorID   = okrwire.NumeratorID
	DenominatorID = okrwire.DenominatorID
	PopulationID  = okrwire.PopulationID

	Cycle               = okrwire.Cycle
	CyclePhase          = okrwire.CyclePhase
	CycleStatus         = okrwire.CycleStatus
	MetricDirection     = okrwire.MetricDirection
	RatioScope          = okrwire.RatioScope
	MetricSpec          = okrwire.MetricSpec
	SeriesRole          = okrwire.SeriesRole
	MetricSeries        = okrwire.MetricSeries
	ObservationQuality  = okrwire.ObservationQuality
	RatioSnapshot       = okrwire.RatioSnapshot
	Observation         = okrwire.Observation
	TrendEntry          = okrwire.TrendEntry
	MeasurementTrust    = okrwire.MeasurementTrust
	TargetStatus        = okrwire.TargetStatus
	Reconciliation      = okrwire.Reconciliation
	BreakpointReason    = okrwire.BreakpointReason
	Breakpoint          = okrwire.Breakpoint
	DefinitionMigration = okrwire.DefinitionMigration
	IsolatedGroup       = okrwire.IsolatedGroup
	Result              = okrwire.Result
)

const (
	CyclePhasePlanning = okrwire.CyclePhasePlanning
	CyclePhaseTracking = okrwire.CyclePhaseTracking
	CyclePhaseReview   = okrwire.CyclePhaseReview
	CyclePhaseClosed   = okrwire.CyclePhaseClosed

	CycleStatusDraft     = okrwire.CycleStatusDraft
	CycleStatusActive    = okrwire.CycleStatusActive
	CycleStatusPaused    = okrwire.CycleStatusPaused
	CycleStatusCompleted = okrwire.CycleStatusCompleted
	CycleStatusArchived  = okrwire.CycleStatusArchived

	LowerIsBetter  = okrwire.LowerIsBetter
	HigherIsBetter = okrwire.HigherIsBetter

	SeriesPrimary = okrwire.SeriesPrimary
	SeriesControl = okrwire.SeriesControl
	SeriesHistory = okrwire.SeriesHistory

	QualityUnspecified = okrwire.QualityUnspecified
	QualityVerified    = okrwire.QualityVerified
	QualityProvisional = okrwire.QualityProvisional
	QualitySuspect     = okrwire.QualitySuspect
	QualityInvalid     = okrwire.QualityInvalid

	MeasurementMissing           = okrwire.MeasurementMissing
	MeasurementTrusted           = okrwire.MeasurementTrusted
	MeasurementProvisional       = okrwire.MeasurementProvisional
	MeasurementUntrusted         = okrwire.MeasurementUntrusted
	MeasurementDefinitionChanged = okrwire.MeasurementDefinitionChanged

	TargetNotConfigured = okrwire.TargetNotConfigured
	TargetNoBaseline    = okrwire.TargetNoBaseline
	TargetNoMeasurement = okrwire.TargetNoMeasurement
	TargetAchieved      = okrwire.TargetAchieved
	TargetNotAchieved   = okrwire.TargetNotAchieved
	TargetIncomparable  = okrwire.TargetIncomparable

	BreakpointMissingSamples       = okrwire.BreakpointMissingSamples
	BreakpointUntrustedObservation = okrwire.BreakpointUntrustedObservation
	BreakpointDefinitionMigration  = okrwire.BreakpointDefinitionMigration
)

func sameNumber(a, b float64) bool {
	if a == b {
		return true
	}
	diff := math.Abs(a - b)
	scale := math.Max(1, math.Max(math.Abs(a), math.Abs(b)))
	return diff <= 1e-12*scale
}
