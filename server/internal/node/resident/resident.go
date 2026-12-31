// Package resident is the process-long (L1) kernel of a `personad node --attach`
// process. A Node (internal/node root package) is one logical hub connection
// (L2): it is replaced on every reconnect, while this kernel and the state it
// owns outlive the connection.
//
// The kernel owns the authorities that genuinely cross Node generations: the
// shared execution directory, the Claude plugin permission ledger and the
// blocking-ask table. W6-1 introduced generic Handle/Table injection skeletons
// for the hot-upgrade globals; W6-5 removed that transitional container and the
// unused skeletons. The remaining process-lifecycle hot-upgrade tables stay
// package singletons in the node root because the node process entry and startup
// handover run before any Node/Resident is attached.
//
// Lock-order contract (every compound section must still take locks in this
// order):
//
//	Node.mu -> assistant.Resident.mu -> assistant.Recoveries.mu
//	Output.Order.mu -> Node.mu
//	Node.mu -> state.mu
//	the lock of one book (Books) is a leaf: none is held while another lock is taken
//
// The kernel never calls back into the node root package while holding a lock,
// so it introduces no new edge in the order above.
//
//persona:layer application
package resident

import (
	"path/filepath"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// Resident is the process-long kernel aggregate. Its fields are unexported: the
// kernel is assembled by the node root package through New and bound through
// typed accessors, so the shape stays a closed application boundary.
type Resident struct {
	// directory is the process-long execution directory shared by every Node
	// generation (sessionexec.Directory).
	directory *sessionexec.Directory

	// books are what sessions wait with across Node generations.
	books *Books

	// approvals is the process-long Claude plugin permission ledger: pending
	// requests and completion receipts survive every Connection reconnect in
	// the same process (#33387 W6-3b).
	approvals *PermLedger

	// activeAsks is the process-long table of blocking interaction.create RPCs
	// by session. It outlives a Node generation so reconnect/status queries
	// observe the same pending questions. Its zero value is ready; New builds
	// one explicitly for the shared kernel.
	activeAsks hooks.ActiveAsks

	// keptAnswers has the approvals of owners that Codex has not confirmed yet, across Node generations.
	keptAnswers  codexask.KeptAnswers
	archiveWatch codexask.ArchiveWatch

	// metricsEpoch issues a process-monotonic connection epoch for node metrics samples.
	metricsEpoch atomic.Uint64

	// stateDirty retains unconfirmed session state puts and found Claude dirs across reconnects.
	stateDirty *StateDirty

	// managerEpochs fences incoming non-read-only RPCs from stale manager epochs across reconnects.
	managerEpochs *ManagerEpochFence

	// handoverHold buffers outbound node events and marks planned manager handover disconnects.
	handoverHold *HandoverHold
}

// New builds the kernel with its process-long execution directory. The
// directory is constructed here rather than by the caller so every assembly
// path shares the same L1 instance. permOccurrencesPath is the optional
// cross-exec hint file for Claude plugin permission CreatedAt values; pass ""
// for an in-memory-only ledger (tests and standalone Nodes that do not exec).
func New(permOccurrencesPath string) *Resident {
	var managerEpochsPath string
	if permOccurrencesPath != "" {
		managerEpochsPath = filepath.Join(filepath.Dir(permOccurrencesPath), "manager-epochs.json")
	}
	directory := sessionexec.NewDirectory()
	return &Resident{
		directory:     directory,
		books:         newBooks(directory),
		approvals:     NewPermLedgerWithOccurrences(permOccurrencesPath),
		stateDirty:    NewStateDirty(),
		managerEpochs: NewManagerEpochFence(managerEpochsPath),
		handoverHold:  NewHandoverHold(),
	}
}

// Directory returns the process-long execution directory.
func (r *Resident) Directory() *sessionexec.Directory {
	if r == nil {
		return sessionexec.NewDirectory()
	}
	return r.directory
}

// Books returns what sessions wait with across Node generations.
func (r *Resident) Books() *Books { return r.books }

// Approvals returns the process-long Claude plugin permission ledger. A nil
// kernel or a zero-value kernel yields a fresh usable private ledger (the
// accessor never mutates the receiver, so concurrent callers stay race-free);
// assembly always uses New, which installs the shared instance.
func (r *Resident) Approvals() *PermLedger {
	if r == nil || r.approvals == nil {
		return NewPermLedger()
	}
	return r.approvals
}

// ActiveAsks returns the process-long blocking-ask table. A nil kernel yields a
// zero-value ready table (the caller does not retain it across generations).
func (r *Resident) ActiveAsks() *hooks.ActiveAsks {
	if r == nil {
		return &hooks.ActiveAsks{}
	}
	return &r.activeAsks
}

// KeptAnswers returns the process-long answers that Codex has not confirmed yet; an empty table for a nil kernel.
func (r *Resident) KeptAnswers() *codexask.KeptAnswers {
	if r == nil {
		return &codexask.KeptAnswers{}
	}
	return &r.keptAnswers
}

// QuestionArchives keeps the published question deadlines when the resident reconnects.
func (r *Resident) QuestionArchives() *codexask.ArchiveWatch {
	return &r.archiveWatch
}

// NextMetricsEpoch advances and returns the process-monotonic connection epoch for metrics samples.
func (r *Resident) NextMetricsEpoch() uint64 {
	if r == nil {
		return 1
	}
	return r.metricsEpoch.Add(1)
}

// StateDirty returns the process-long dirty-state tracker, or nil on a standalone/nil kernel.
func (r *Resident) StateDirty() *StateDirty {
	if r == nil {
		return nil
	}
	return r.stateDirty
}

// ManagerEpochs returns the process-long manager epoch fence, or nil on a standalone/nil kernel.
func (r *Resident) ManagerEpochs() *ManagerEpochFence {
	if r == nil {
		return nil
	}
	return r.managerEpochs
}

// HandoverHold returns the process-long manager handover hold controller, or nil on a standalone/nil kernel.
func (r *Resident) HandoverHold() *HandoverHold {
	if r == nil {
		return nil
	}
	return r.handoverHold
}
