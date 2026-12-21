package docwriter

import (
	"github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
)

// The persisted meta.json / segments.json shapes and the writer request/result
// types are declared in the extension's registered contract package
// materialalgo/wire, which the architecture ratchets exempt from the
// application record counts. The standalone extension module cannot import
// server/internal/recordingwire, so wire holds the exact JSON mirror; these
// aliases keep the public docwriter names and let the business logic stay here.
//
// The materialalgo package already aliases the neutral upload/photo/artifact
// contracts; the persisted meta shapes below are the tagged, frozen-document
// variants and are distinct types in wire.

// Segment is one persisted segments.json entry.
type Segment = wire.RecordingSegment

// SpeakerID is the canonical speaker handle ("s1", "s2", ...).
type SpeakerID = wire.SpeakerID

// Bookmark is a user mark while recording.
type Bookmark = wire.RecordingBookmark

// Calendar is the phone's calendar hint for a recording.
type Calendar = wire.RecordingCalendar

// Coverage is the phone's whole coverage view of an all-day recording.
type Coverage = wire.RecordingCoverage

// Gap is a stretch of an all-day recording with no text.
type Gap = wire.RecordingGap

// Kind is the closed recording kind vocabulary.
type Kind = wire.Kind

const (
	KindNote    Kind = "note"
	KindMeeting Kind = "meeting"
	KindDay     Kind = "day"
)

// MinutesState is the closed minutes lifecycle vocabulary.
type MinutesState = wire.MinutesState

// MeetingRefKind is the knowledge-base item kind a meeting reference points at.
type MeetingRefKind = wire.MeetingRefKind

const (
	MeetingRefEvents     MeetingRefKind = "events"
	MeetingRefMeetings   MeetingRefKind = "meetings"
	MeetingRefRecordings MeetingRefKind = "recordings"
)

// MeetingRef is a calendar/meeting/recording reference in meta.json.
type MeetingRef = wire.MeetingRef

// SessionRef identifies the chat session an attendance binding belongs to.
type SessionRef = wire.SessionRef

// RecapTarget is a due recap marker carried forward untouched.
type RecapTarget = wire.RecapTarget

// RecapTodo is a to-do made from a recap action.
type RecapTodo = wire.RecapTodo

// RecordingWriter records which extension wrote a recording.
type RecordingWriter = wire.RecordingWriter

// Tagging is the knowledge-base tagging block embedded in meta.json.
type Tagging = wire.Tagging

// Provenance records who last wrote a locked field.
type Provenance = wire.Provenance

// Evidence points at the source a written value rests on.
type Evidence = wire.Evidence

// Meta is the exact meta.json contract the recording store persists.
type Meta = wire.Recording

// RecordID is a recording's logical domain id.
type RecordID = wire.RecordID
