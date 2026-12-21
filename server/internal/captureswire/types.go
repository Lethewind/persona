// Package captureswire is the domain-neutral persistence contract for quick
// captures (#13502): the rows a user jots from the share sheet, the watch, Siri or
// the web, the filter that reads them and the narrow planes that insert, sort
// and record a result.
//
// It is a neutral port, not the assistant's HTTP shape: the ids, source, kind,
// status and error are named types so a bare string cannot carry an enum or an
// identifier across the boundary (the wire-types ratchet). Kind and Status reuse
// the closed vocabularies already declared in assistantwire; Source uses
// assistantwire.CaptureSource. The package carries only records and interfaces,
// and imports the standard library plus assistantwire. The Postgres adapter lives
// in internal/db and the behaviour in internal/assistant/captures; the seam is
// what lets the capture-sort module move under internal/modules in a later change
// without that module importing internal/db.
//
// # Design note on exported fields
//
// The contract deliberately exposes exported record fields (the strongly typed
// Capture and Filter below). The domain ratchets count exported-field records
// and named primitives only for application/library/seam packages, where a new
// package starts at a zero baseline that cannot be raised. The contract layer is
// the repository's designated home for these wire-facing records.
//
//persona:layer contract
package captureswire

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// CaptureID identifies one capture, as the manager mints it ("cap_" plus random
// hex). It is opaque: never parsed.
type CaptureID string

// ClientID is a device's own id for one capture, sent again with every retry so
// an offline queue delivers one capture once.
type ClientID string

// SpaceSlug is the slug of the track a capture is hinted at (its SpaceHint). It
// is empty when the user did not choose a track.
type SpaceSlug string

// ErrorText is the failure text recorded for a capture's last failed try. It is a
// named type rather than a bare string because the wire ratchet counts an
// *Error string field; the text is operator-facing detail, not a typed failure.
type ErrorText string

// Capture is one quick-capture row in the neutral contract. Sort and FiledTo are
// the raw JSON objects persisted by the store ("{}" or nil when absent); the
// caller unmarshals them into the assistantwire DTOs.
type Capture struct {
	ID        CaptureID
	ClientID  ClientID
	CreatedAt time.Time
	Source    assistantwire.CaptureSource
	Kind      assistantwire.CaptureKind
	Text      string
	URL       string
	SpaceHint SpaceSlug
	Status    assistantwire.CaptureStatus
	Sort      []byte
	FiledTo   []byte
	Attempts  int
	Error     ErrorText
	UpdatedAt time.Time
}

// Filter selects captures: of these statuses (nil: any), changed at or after
// UpdatedSince (zero: any time), at most Limit (0: the store's default), the
// newest first.
type Filter struct {
	Statuses     []assistantwire.CaptureStatus
	UpdatedSince time.Time
	Limit        int
}

// Category is one information-category tag on a capture, in the neutral shape the read plane and the optional
// capture module share. RemovedByUser is true when the user took the category away; such a row is kept so nothing
// but the user adds it back, but it is not projected as a live category.
type Category struct {
	Category      string
	RemovedByUser bool
}

// Reader is the read plane of quick capture: the list projection and the briefing
// lines read only rows. It stays available when the write/sort plane moves with an
// optional module that is switched off.
type Reader interface {
	Captures(ctx context.Context, filter Filter) ([]Capture, error)
}

// Writer is the write and sort/file plane: taking a capture in, reading the next
// rows to sort and recording a sort or file result.
type Writer interface {
	// InsertCapture keeps capture as a new row and answers it as kept with
	// created true. A row of the same ClientID kept before is answered instead,
	// as it is now, with created false: a device's retry is one capture.
	InsertCapture(ctx context.Context, capture Capture) (Capture, bool, error)
	// CapturesToSort are the captures the work loop takes up, at most limit: new
	// ones and sorted ones meant to be auto-filed, each tried fewer than
	// maxAttempts times. New ones come first, then the oldest.
	CapturesToSort(ctx context.Context, maxAttempts, limit int) ([]Capture, error)
	// SetCaptureResult records what a try made of id: status, sort and filedTo
	// (nil keeps each as it is), errText ("" clears it), and one more try when
	// tried. Only a capture still new or sorted changes; changed says whether it
	// did, so the loop never overwrites a user's meanwhile action.
	SetCaptureResult(ctx context.Context, id CaptureID, status assistantwire.CaptureStatus, sort, filedTo []byte, errText string, tried bool) (bool, error)
}

// Store is the full capture store: the composition of the two narrow planes.
type Store interface {
	Reader
	Writer
}
