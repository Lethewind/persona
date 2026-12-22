package docwriter

import (
	"errors"

	"github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
)

// Day append contract errors. The strong error types and their sentinels live
// in materialalgo/wire (the registered contract) so they are not counted as
// application records here; these aliases preserve the docwriter API and the
// errors.Is/As identity of the legacy writers.

// ErrNotDay reports an append to a non-all-day recording.
var ErrNotDay = errors.New("this recording is not an all-day recording")

// ErrKindChanged reports a PUT that would switch a record between the all-day
// kind and every other kind. A recording is fixed as day or non-day at its
// first upload and stays that way (legacy putRecording, recordingwire.ErrKindChanged).
var ErrKindChanged = errors.New("a recording becomes a day recording only at its first upload, and stays one")

// ErrBaseChanged reports that another PUT replaced the named base.
var ErrBaseChanged = wire.ErrBaseChanged

// ErrSegmentsGap reports an append whose from is above the held positions.
var ErrSegmentsGap = wire.ErrSegmentsGap

// ErrDayFull reports a part over the position/text caps.
var ErrDayFull = wire.ErrDayFull

// BaseChangedError carries the current base and held position count.
type BaseChangedError = wire.BaseChangedError

// SegmentsGapError carries the held position count.
type SegmentsGapError = wire.SegmentsGapError

// DayFullError carries the held position count.
type DayFullError = wire.DayFullError
