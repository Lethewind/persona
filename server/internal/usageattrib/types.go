// Package usageattrib is the storage-free task attribution, reconciliation
// and outcome-rate core for the read-only task-usage API (#33440).
//
// It deliberately depends on neither db nor proto: callers (the devices
// manager adapter) load the existing usage source and todo bindings and hand
// this package plain records. The data shapes live in usageattribwire (a
// contract package) so this library declares no exported record or primitive
// of its own; the rules here are the single implementation of the
// attribution contract in the dispatch usage-contract.md.
//
//persona:layer library
package usageattrib

import "github.com/nwverse/persona/server/internal/usageattribwire"

// Data shapes are aliases of the contract package. Methods (Add/Total/
// Contains) live on the contract types.
type (
	Tokens          = usageattribwire.Tokens
	Association     = usageattribwire.Association
	Evidence        = usageattribwire.Evidence
	Record          = usageattribwire.Record
	RequestID       = usageattribwire.RequestID
	MatchLevel      = usageattribwire.MatchLevel
	Binding         = usageattribwire.Binding
	Reason          = usageattribwire.Reason
	Result          = usageattribwire.Result
	DedupStats      = usageattribwire.DedupStats
	TypePartition   = usageattribwire.TypePartition
	ReasonPartition = usageattribwire.ReasonPartition
	Reconciliation  = usageattribwire.Reconciliation
	Window          = usageattribwire.Window
	MissingFields   = usageattribwire.MissingFields
	Rate            = usageattribwire.Rate
	OutcomeRates    = usageattribwire.OutcomeRates
	MissingRate     = usageattribwire.MissingRate
	TaskFacts       = usageattribwire.TaskFacts
)

// Stable constants re-exported for callers.
const (
	AssocNone        = usageattribwire.AssocNone
	AssocMachineTime = usageattribwire.AssocMachineTime
	AssocSession     = usageattribwire.AssocSession
	AssocRequest     = usageattribwire.AssocRequest

	EvidenceHeader     = usageattribwire.EvidenceHeader
	EvidenceUsageEvent = usageattribwire.EvidenceUsageEvent
	EvidenceNone       = usageattribwire.EvidenceNone

	MatchRequest     = usageattribwire.MatchRequest
	MatchSession     = usageattribwire.MatchSession
	MatchMachineTime = usageattribwire.MatchMachineTime

	ReasonAttributed      = usageattribwire.ReasonAttributed
	ReasonNoBinding       = usageattribwire.ReasonNoBinding
	ReasonMultiBinding    = usageattribwire.ReasonMultiBinding
	ReasonSummaryOnly     = usageattribwire.ReasonSummaryOnly
	ReasonMissingEvidence = usageattribwire.ReasonMissingEvidence
)
