package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// MemoryDreamProgressRecord and the intent and receipt records are the persisted settings
// contract. The public history projects only the fields in MemoryDreamStatus.
type MemoryDreamProgressRecord struct {
	Machine   string
	Session   string
	Seq       int
	History   string
	CheckedAt time.Time
	// Scope records which pass owns the checkpoint ("main" or "leader"). It is persisted with the run intent so crash
	// recovery can tell a direction-leader run from the main chat independently of the binding's current main
	// session; inferring scope from "progress.Session != current main" misclassifies an interrupted main run after the
	// owner rotates main. Empty is a legacy record and recovery treats it as main-scope so the drift guard stays on.
	Scope string
}

type MemoryDreamStyleEntityID string

type MemoryDreamStyleEntityKind string

const (
	MemoryDreamStyleChat   MemoryDreamStyleEntityKind = "chats"
	MemoryDreamStylePerson MemoryDreamStyleEntityKind = "people"
)

type MemoryDreamChangeIntent struct {
	Before, After, Summary string
	BeforeRaw              string `json:"before_raw,omitempty"`
	AfterRaw               string `json:"after_raw,omitempty"`
	Sources                []MemoryDreamSource

	Progress      *MemoryDreamProgressRecord
	Cwd, Revision string

	StyleKind                     MemoryDreamStyleEntityKind
	StyleRevision                 string
	StyleID                       MemoryDreamStyleEntityID
	StyleWatermarkKey             string
	StyleWatermark, StyleOldestID int64
	StyleCutoff                   time.Time
	BoundaryPattern               MemoryDreamBoundaryPattern
	ProposalID                    MemoryDreamProposalID
	PreferenceEvidence            *MemoryDreamPreferenceEvidenceSummary `json:"preference_evidence,omitempty"`
}

type MemoryDreamRunIntent struct {
	ID        MemoryDreamOperationID
	Kind      MemoryDreamKind
	StartedAt time.Time
	Change    *MemoryDreamChangeIntent
}

type MemoryDreamRunReceipt struct {
	MemoryDreamRunIntent
	State      MemoryDreamState
	Reason     MemoryDreamReason
	FinishedAt time.Time
	Undo       MemoryDreamUndo
}

type MemoryDreamWriteState string

const (
	MemoryDreamWriteApplied   MemoryDreamWriteState = "applied"
	MemoryDreamWriteUnchanged MemoryDreamWriteState = "unchanged"
	MemoryDreamWriteUndone    MemoryDreamWriteState = "undone"
	MemoryDreamWriteConflict  MemoryDreamWriteState = "conflict"
	MemoryDreamWriteMissing   MemoryDreamWriteState = "missing"
)

type MemoryDreamWriteResult struct {
	State MemoryDreamWriteState `json:"state"`
}

// These snapshots and receipts cross the node memory RPC and assistant session read.
type MemoryDreamSnapshot struct {
	Note          *string `json:"note"`
	Body          string  `json:"body"`
	Index         string  `json:"index"`
	Transactional bool    `json:"transactional"`
	Revision      string  `json:"revision"`
}

type MemoryDreamTranscriptPage struct {
	Items   []proto.Item `json:"items"`
	History string       `json:"history"`
}

// The style worker keeps a separate watermark for each eligible contact or conversation.
type MemoryDreamStyleEntityCheckpoint struct {
	LastProcessedID int64     `json:"last_processed_id"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type MemoryDreamStyleCheckpoint struct {
	CheckedAt time.Time                                   `json:"checked_at,omitzero"`
	Entities  map[string]MemoryDreamStyleEntityCheckpoint `json:"entities,omitempty"`
}

// MemoryDreamProposalRecord persists a proposal together with the internal entity provenance
// required to re-verify visibility, sensitivity, locks, and CAS revisions when approved.
type MemoryDreamProposalRecord struct {
	MemoryDreamProposal
	ApplyingRunID   MemoryDreamOperationID   `json:"applying_run_id,omitempty"`
	SeedSource      string                   `json:"seed_source,omitempty"`
	SeedConv        string                   `json:"seed_conv,omitempty"`
	SeedContact     string                   `json:"seed_contact,omitempty"`
	AllowPerson     bool                     `json:"allow_person,omitempty"`
	ExtraAliases    []string                 `json:"extra_aliases,omitempty"`
	StyleID         MemoryDreamStyleEntityID `json:"style_id,omitempty"`
	StyleRevision   string                   `json:"style_revision,omitempty"`
	MaxRowID        int64                    `json:"max_row_id,omitempty"`
	OldestScannedID int64                    `json:"oldest_scanned_id,omitempty"`
	Cutoff          time.Time                `json:"cutoff,omitzero"`
}

type MemoryDreamProposalBook struct {
	Proposals []MemoryDreamProposalRecord `json:"proposals,omitempty"`
}

type MemoryDreamRegressionBook struct {
	Cases []MemoryDreamRegressionCase `json:"cases,omitempty"`
}

// MemoryDreamGlobalBoundaryPriorUndo records a superseded completed undo for idempotent replay.
type MemoryDreamGlobalBoundaryPriorUndo struct {
	OperationID MemoryDreamOperationID `json:"operation_id"`
	Before      string                 `json:"before,omitempty"`
	After       string                 `json:"after"`
}

// MemoryDreamGlobalBoundaryEntry persists one owner-approved global outbound action boundary
// together with its operation receipt for atomic undo and recovery.
type MemoryDreamGlobalBoundaryEntry struct {
	Pattern       MemoryDreamBoundaryPattern           `json:"pattern"`
	Guidance      string                               `json:"guidance"`
	UpdatedAt     time.Time                            `json:"updated_at"`
	OperationID   MemoryDreamOperationID               `json:"operation_id,omitempty"`
	PriorGuidance string                               `json:"prior_guidance,omitempty"`
	Undone        bool                                 `json:"undone,omitempty"`
	PriorUndos    []MemoryDreamGlobalBoundaryPriorUndo `json:"prior_undos,omitempty"`
}

type MemoryDreamGlobalBoundaryBook struct {
	Entries []MemoryDreamGlobalBoundaryEntry `json:"entries,omitempty"`
}
