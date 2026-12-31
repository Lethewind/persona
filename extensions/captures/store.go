package main

import (
	"context"
	"errors"
	"time"
)

// ErrCaptureNotFound means the requested row is absent from this scope.
var ErrCaptureNotFound = errors.New("capture not found")

// Filter selects records within one trusted scope. Statuses is empty for any status; UpdatedSince is inclusive and
// zero means no lower bound; Limit is the newest-first page size.
type Filter struct {
	Statuses     []Status
	UpdatedSince time.Time
	Limit        int
}

// HistoryPageSize is the owner history page size the extension asks for.
const HistoryPageSize = 20

// HistoryCursor is the opaque newest-first position after the last row of a history page. It is the capture's
// creation time and ID, the same keyset the frozen host history uses.
type HistoryCursor string

// HistoryPage is one page of the owner's full history across every status, newest first. Next is empty on the last
// page.
type HistoryPage struct {
	Rows []Capture
	Next HistoryCursor
}

// PagePosition is the decoded cursor position.
type PagePosition struct {
	CreatedAt time.Time
	ID        CaptureID
}

// RecordStore is the private persistence seam for the capture inbox. It is deliberately smaller than the host's
// capture database and contains no SQL, HTTP or server type.
//
// Every method receives the trusted Scope and the production adapter verifies it against the anonymous owner and
// installation pseudonyms established during initialization. The host separately selects the durable storage space;
// those references therefore never become mutable key prefixes or installation-generation timestamps. Insert is the
// critical transaction: the operation-ID index, capture and query indexes commit atomically, with the operation key
// required to be absent; on a conflict the adapter reads and returns the winner with created=false. A lost commit
// reply is therefore safe to reconcile by rereading the same OperationID. Implementations must persist that commit
// before returning success; a process-local map is only a test fixture and never a production store.
type RecordStore interface {
	// Insert atomically creates one capture for a new operation ID or returns the existing capture for that ID.
	Insert(ctx context.Context, scope Scope, capture Capture) (stored Capture, created bool, err error)
	// GetByOperation returns the committed capture behind a stable operation id. It is the read-only receipt path
	// after a lost execute response or a process restart.
	GetByOperation(ctx context.Context, scope Scope, operation OperationID) (Capture, bool, error)
	// List returns matching captures newest first, bounded by Filter.Limit.
	List(ctx context.Context, scope Scope, filter Filter) ([]Capture, error)
	// HistoryPage returns one newest-first page of every capture (all statuses) after cursor. An empty cursor starts
	// at the newest row; Next is empty on the last page. The owner-only page and detail use it.
	HistoryPage(ctx context.Context, scope Scope, cursor HistoryCursor, limit int) (HistoryPage, error)
	// Get returns one capture by its stable ID for the owner-only detail view.
	Get(ctx context.Context, scope Scope, id CaptureID) (Capture, bool, error)
	// Pending returns new captures with fewer than maxSortAttempts attempts, oldest first.
	Pending(ctx context.Context, scope Scope, limit int) ([]Capture, error)
	// SaveClassification records a successful result only while the row is new or sorted. changed=false means the
	// row's owner-visible state moved on and the result must not overwrite it. With notify, a row leaving new also
	// gets a Notice in the same commit.
	SaveClassification(ctx context.Context, scope Scope, id CaptureID, result Classification, notify bool, at time.Time) (changed bool, err error)
	// FailClassification records one failed attempt. The store marks a row failed at maxSortAttempts and otherwise
	// leaves it new so a later worker can retry.
	FailClassification(ctx context.Context, scope Scope, id CaptureID, at time.Time) error
	// PendingFilings returns sorted captures with fewer than maxFileAttempts failed filings, oldest first.
	PendingFilings(ctx context.Context, scope Scope, limit int) ([]Capture, error)
	// SettleFiling makes a sorted capture filed at to. A nil to counts one failed try and leaves it sorted.
	SettleFiling(ctx context.Context, scope Scope, id CaptureID, to *FiledTo, at time.Time) error
	// PendingNotices returns the captures whose Notice is still to be sent, oldest first.
	PendingNotices(ctx context.Context, scope Scope, limit int) ([]Capture, error)
	// SettleNotice clears a Notice that was accepted. One that was not is counted, and cleared at maxNoticeAttempts.
	SettleNotice(ctx context.Context, scope Scope, id CaptureID, accepted bool) error
}
