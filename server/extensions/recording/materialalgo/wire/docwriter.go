package wire

import (
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// This file holds the typed document, material and speaker-writer contracts of
// the recording extension's docwriter (Wave C3a, Tracking #36339).
//
// The standalone recording extension is its own Go module and cannot import
// server/internal/recordingwire, so the frozen meta.json / segments.json shapes
// are mirrored here, in the extension's registered contract package, with the
// exact JSON tags of the core contract. The docwriter package aliases these
// types under its public names; the business logic stays there.
//
// Identifier and closed-set fields use named string types so the wire-types
// ratchet sees strong shapes rather than bare ids and enums.

// RecordID is a recording's logical domain id (a UUID-shaped legacy id).
type RecordID string

// MeetingRefID is the id of the calendar/meeting/recording a MeetingRef points
// at.
type MeetingRefID string

// MachineID identifies a machine in an attendance session reference.
type MachineID string

// SessionID identifies a chat session in an attendance reference.
type SessionID string

// SpeakerID is the canonical speaker handle ("s1", "s2", ...).
type SpeakerID string

// Kind is the closed recording kind vocabulary.
type Kind string

// MinutesState is the closed minutes lifecycle vocabulary (mirrors
// recordingwire.MinutesState). The writer only preserves it; C3b owns moves.
type MinutesState string

// MeetingRefKind is the knowledge-base item kind a meeting reference points at.
type MeetingRefKind string

// RecordingStatus is the coarse result of an upload, mirroring the legacy
// stored/stale/expired outcomes the callers reconciled on.
type RecordingStatus string

// RecordingSegment is one persisted segments.json entry: a transcribed stretch
// in seconds from the recording start. The tags and field set match
// kbwire.RecordingSegment exactly.
type RecordingSegment struct {
	Start         float64   `json:"start"`
	End           float64   `json:"end"`
	Text          string    `json:"text"`
	N             int       `json:"n,omitempty"`
	Source        string    `json:"source,omitempty"`
	Echo          bool      `json:"echo,omitempty"`
	Speaker       SpeakerID `json:"speaker,omitempty"`
	SpeakerUnsure bool      `json:"speaker_unsure,omitempty"`
}

// RecordingBookmark is a user mark while recording.
type RecordingBookmark struct {
	At    float64 `json:"at"`
	Label string  `json:"label,omitempty"`
}

// RecordingCalendar is the phone's calendar hint for a recording. It carries
// the persisted snake_case tags, distinct from the tag-less algorithm Calendar.
type RecordingCalendar struct {
	Title     string   `json:"title"`
	Attendees []string `json:"attendees,omitempty"`
	Location  string   `json:"location,omitempty"`
}

// RecordingCoverage is the phone's whole coverage view of an all-day recording.
type RecordingCoverage struct {
	To   float64        `json:"to"`
	Gaps []RecordingGap `json:"gaps,omitempty"`
}

// RecordingGap is a stretch of an all-day recording with no text.
type RecordingGap struct {
	From   float64 `json:"from"`
	To     float64 `json:"to"`
	Reason string  `json:"reason"`
}

// MeetingRef is a calendar/meeting/recording reference in meta.json.
type MeetingRef struct {
	Kind MeetingRefKind `json:"kind"`
	ID   MeetingRefID   `json:"id"`
	Name string         `json:"name"`
}

// SessionRef identifies the chat session an attendance binding belongs to.
type SessionRef struct {
	MachineID MachineID `json:"machine_id"`
	SessionID SessionID `json:"session_id"`
}

// RecapTarget is a due recap marker carried forward untouched.
type RecapTarget struct {
	N        int       `json:"n"`
	Reason   string    `json:"reason"`
	Base     int64     `json:"base"`
	Revision int64     `json:"revision"`
	To       float64   `json:"to"`
	At       time.Time `json:"at"`
	Fails    int       `json:"fails,omitempty"`
	Timeouts int       `json:"timeouts,omitempty"`
	RetryAt  time.Time `json:"retry_at,omitzero"`
	Silent   bool      `json:"silent,omitempty"`
}

// RecapTodo is a to-do made from a recap action.
type RecapTodo struct {
	Task string  `json:"task"`
	At   float64 `json:"at"`
	Todo string  `json:"todo"`
}

// RecordingWriter records which extension wrote a recording.
type RecordingWriter struct {
	KeySum string    `json:"key_sum,omitempty"`
	By     string    `json:"by"`
	Sum    string    `json:"sum"`
	At     time.Time `json:"at"`
}

// Provenance records who last wrote a locked field.
type Provenance struct {
	By       string     `json:"by"`
	At       time.Time  `json:"at"`
	Evidence []Evidence `json:"evidence,omitempty"`
}

// Evidence points at the source a written value rests on.
type Evidence struct {
	Chat string `json:"chat"`
	Day  string `json:"day"`
	N    int    `json:"n,omitempty"`
	Note string `json:"note,omitempty"`
}

// Tagging is the knowledge-base tagging block embedded in meta.json. The
// writer never overwrites user tags; it carries the block forward.
type Tagging struct {
	Importance          string                `json:"importance,omitempty"`
	Relevance           int                   `json:"relevance"`
	Tags                []string              `json:"tags,omitempty"`
	SensitiveCategories []string              `json:"sensitive_categories,omitempty"`
	Locked              bool                  `json:"locked,omitempty"`
	TaggedAt            time.Time             `json:"tagged_at,omitempty"`
	Pinned              string                `json:"pinned,omitempty"`
	LockedFields        []string              `json:"locked_fields,omitempty"`
	Provenance          map[string]Provenance `json:"provenance,omitempty"`
	Excluded            map[string][]string   `json:"excluded,omitempty"`
}

// Recording is the exact meta.json contract the recording store persists. It is
// a read/write mirror of recordingwire.Recording: a writer decodes the current
// meta into Recording, changes only the fields it owns and encodes it back, so
// fields owned by minutes/recap/attendance/matching keep their values. The zero
// value is not a valid persisted record; construct one through the Service or
// decode an existing document.
type Recording struct {
	ID        RecordID            `json:"id"`
	Name      string              `json:"name"`
	Title     string              `json:"title,omitempty"`
	Revision  int64               `json:"revision"`
	StartedAt time.Time           `json:"started_at"`
	EndedAt   time.Time           `json:"ended_at,omitzero"`
	Duration  float64             `json:"duration"`
	Language  string              `json:"language,omitempty"`
	Device    string              `json:"device"`
	Bookmarks []RecordingBookmark `json:"bookmarks,omitempty"`
	Complete  bool                `json:"complete"`
	Segments  int                 `json:"segments"`
	Chars     int                 `json:"chars"`
	Projects  []string            `json:"projects,omitempty"`
	OneLine   string              `json:"one_line,omitempty"`

	Renamed        string    `json:"renamed,omitempty"`
	RenamedAt      time.Time `json:"renamed_at,omitzero"`
	AITitle        string    `json:"ai_title,omitempty"`
	AITitleFrom    string    `json:"ai_title_from,omitempty"`
	LiveTitles     int       `json:"live_titles,omitempty"`
	LiveTitleAt    time.Time `json:"live_title_at,omitzero"`
	LiveTitleChars int       `json:"live_title_chars,omitempty"`

	SummarizedRev   int64     `json:"summarized_rev,omitempty"`
	SummarizedFinal bool      `json:"summarized_final,omitempty"`
	Updated         time.Time `json:"updated"`

	Kind     Kind               `json:"kind,omitempty"`
	Calendar *RecordingCalendar `json:"calendar,omitempty"`

	Attendance        string       `json:"attendance,omitempty"`
	AttendingSession  *SessionRef  `json:"attending_session,omitempty"`
	Meeting           *MeetingRef  `json:"meeting,omitempty"`
	ImportedMeeting   *MeetingRef  `json:"imported_meeting,omitempty"`
	Items             []string     `json:"items,omitempty"`
	MatchedRev        int64        `json:"matched_rev,omitempty"`
	MinutesState      MinutesState `json:"minutes_state,omitempty"`
	MinutesAsked      bool         `json:"minutes_asked,omitempty"`
	MinutesRev        int64        `json:"minutes_rev,omitempty"`
	MinutesVersion    int          `json:"minutes_version,omitempty"`
	MinutesFails      int          `json:"minutes_fails,omitempty"`
	MinutesFailRev    int64        `json:"minutes_fail_rev,omitempty"`
	MinutesFailReason string       `json:"minutes_fail_reason,omitempty"`
	MinutesTimeouts   int          `json:"minutes_timeouts,omitempty"`
	MinutesRetryAt    time.Time    `json:"minutes_retry_at,omitzero"`
	MinutesAsks       int          `json:"minutes_asks,omitempty"`
	MinutesQuiet      int          `json:"minutes_quiet,omitempty"`

	TrimmedAt time.Time `json:"trimmed_at,omitzero"`
	StoppedAt time.Time `json:"stopped_at,omitzero"`

	Day      string             `json:"day,omitempty"`
	TZ       string             `json:"tz,omitempty"`
	Part     int                `json:"part,omitempty"`
	Coverage *RecordingCoverage `json:"coverage,omitempty"`
	Next     int                `json:"next,omitempty"`
	Base     int64              `json:"base,omitempty"`
	TextRev  int64              `json:"text_rev,omitempty"`

	RecapState      MinutesState `json:"recap_state,omitempty"`
	RecapFinal      bool         `json:"recap_final,omitempty"`
	RecapFinalAt    time.Time    `json:"recap_final_at,omitzero"`
	RecapRev        int64        `json:"recap_rev,omitempty"`
	RecapText       int64        `json:"recap_text,omitempty"`
	RecapVersion    int          `json:"recap_version,omitempty"`
	RecapDue        *RecapTarget `json:"recap_due,omitempty"`
	RecapTargets    int          `json:"recap_targets,omitempty"`
	RecapAsks       int          `json:"recap_asks,omitempty"`
	RecapEvening    string       `json:"recap_evening,omitempty"`
	RecapComplete   bool         `json:"recap_complete,omitempty"`
	RecapCutoff     bool         `json:"recap_cutoff,omitempty"`
	RecapNotedText  int64        `json:"recap_noted_text,omitempty"`
	RecapWait       bool         `json:"recap_wait,omitempty"`
	RecapPush       bool         `json:"recap_push,omitempty"`
	RecapPushed     bool         `json:"recap_pushed,omitempty"`
	RecapPushSince  time.Time    `json:"recap_push_since,omitzero"`
	RecapPushTries  int          `json:"recap_push_tries,omitempty"`
	RecapPushAt     time.Time    `json:"recap_push_at,omitzero"`
	RecapPushTook   []string     `json:"recap_push_took,omitempty"`
	RecapPushFailed bool         `json:"recap_push_failed,omitempty"`
	RecapTodos      []RecapTodo  `json:"recap_todos,omitempty"`

	Writer *RecordingWriter `json:"writer,omitempty"`
	Tagging
}

// Stopped reports whether the hub closed the recording itself.
func (m *Recording) Stopped() bool { return !m.StoppedAt.IsZero() }

// Trimmed reports whether the transcript was removed by retention.
func (m *Recording) Trimmed() bool { return !m.TrimmedAt.IsZero() }

// PutRecordingRequest is one create/update/sync upload of a recording's whole
// document. It carries the neutral materialalgo upload plus the few document
// fields the legacy writer owned outside the algorithm.
type PutRecordingRequest struct {
	ID RecordID `json:"id"`
	// Upload is the cleanable upload: Revision, StartedAt, Device, Kind,
	// Segments, Bookmarks, Spoken, Title, Language, Calendar, Capture and the
	// all-day Day/TZ/Part/Coverage fields.
	Upload Upload
	// EndedAt is the recorder's end time; the zero value means the recording is open.
	EndedAt time.Time
	// Duration is the client-measured duration in seconds.
	Duration float64
	// Complete reports whether the recorder finished.
	Complete bool
	// IdempotencyKey replays the same commit after a lost response.
	IdempotencyKey string
}

// WriteOutcome is the strong result of every document write. Changed reports
// whether a durable revision moved; Revision is the kbdoc record revision
// after the write. The *Due signals are advisory for the C3b orchestration
// (title, minutes, day recap) and never trigger work inside this package.
type WriteOutcome struct {
	DomainID kbdoc.DomainID
	Revision int64
	Created  bool
	Changed  bool
	Replayed bool
	Status   RecordingStatus

	// Day protocol read-outs (mirror RecordingPut.Base/Next).
	Base int64
	Next int

	// Stopped reports the record is hub-closed after the write.
	Stopped bool

	// Complete reports the record's completion flag after the write.
	Complete bool

	// Advisory orchestration signals for C3b/C4a.
	TitleDue    bool
	MinutesDue  bool
	DayRecapDue bool
}

// AppendDayRequest is one all-day recording chunk append (POST .../segments).
type AppendDayRequest struct {
	ID RecordID
	// Append is the neutral validated append: Base/Revision/From/Segments/
	// Duration/Bookmarks/Coverage.
	Append Append
	// StartedAt anchors clock rendering and the day meta.
	StartedAt time.Time
	// EndedAt is the chunk's end time; the zero value leaves the meta end unset.
	EndedAt time.Time
	Title   *string
	// Complete asks to mark the day complete. Completion is monotonic, so an
	// absent or false value is a no-op; only true has an effect.
	Complete       bool
	IdempotencyKey string
}

// RenameRequest renames a recording from the owner's web/client edit.
type RenameRequest struct {
	ID             RecordID
	Title          string
	IdempotencyKey string
}

// StopRequest closes a meeting recording from the hub stop path. At is the
// hub stop instant (zero means the service clock is used).
type StopRequest struct {
	ID             RecordID
	At             time.Time
	IdempotencyKey string
}

// PhotoUpdate is the editable subset of a stored photo (caption, recognized
// text and the room note).
type PhotoUpdate struct {
	Caption string
	Text    string
	Note    string
}

// PhotoOutcome is the result of an add/update/delete.
type PhotoOutcome struct {
	N        int
	ID       PhotoID
	Created  bool
	Changed  bool
	Revision int64
	Photo    Photo
}

// DeleteOutcome reports a deletion. Deleted is true only when this call removed
// a listed entry; a repeat delete returns false without error.
type DeleteOutcome struct {
	N        int
	Deleted  bool
	Changed  bool
	Revision int64
}

// ArtifactUpdate is the editable metadata subset of a stored artifact.
type ArtifactUpdate struct {
	Title            string
	Caption          string
	Note             string
	Content          string
	UnreadableReason string
}

// ArtifactOutcome is the result of an upsert/update.
type ArtifactOutcome struct {
	N        int
	Created  bool
	Changed  bool
	Material bool
	Revision int64
	Artifact Artifact
}

// SpeakerRename maps one speaker id to a new display name.
type SpeakerRename struct {
	ID   SpeakerID
	Name string
}

// SegmentSpeakerEdit relabels one segment by its position or start time.
type SegmentSpeakerEdit struct {
	// Index is the zero-based position in the stored segments array.
	Index   int
	Speaker SpeakerID
	Unsure  bool
}

// SpeakersRequest applies speaker name and segment relabel edits and re-renders
// the transcript. Exactly one of Names/Segments may be present per call or
// both are applied atomically.
type SpeakersRequest struct {
	ID             RecordID
	Names          []SpeakerRename
	Segments       []SegmentSpeakerEdit
	IdempotencyKey string
}

// SpeakersOutcome reports the speaker edit result.
type SpeakersOutcome struct {
	Revision int64
	Changed  bool
	// RenamedNames is the number of speaker names changed.
	RenamedNames int
	// Relabeled is the number of segments whose speaker changed.
	Relabeled int
}

// Day append contract sentinels, mirroring recordingwire's strong error family
// so callers can errors.Is with the same identity as the legacy writers.
var (
	ErrBaseChanged = errors.New("another upload replaced this recording since that base")
	ErrSegmentsGap = errors.New("segments are missing before from")
	ErrDayFull     = errors.New("this part of the day is full; continue in the next part")
)

// BaseChangedError carries the current base and held position count.
type BaseChangedError struct {
	Base int64
	Next int
}

func (e BaseChangedError) Error() string {
	return fmt.Sprintf("%v: base %d, next %d", ErrBaseChanged, e.Base, e.Next)
}

func (e BaseChangedError) Unwrap() error { return ErrBaseChanged }

// SegmentsGapError carries the held position count.
type SegmentsGapError struct{ Next int }

func (e SegmentsGapError) Error() string {
	return fmt.Sprintf("%v: send from %d", ErrSegmentsGap, e.Next)
}

func (e SegmentsGapError) Unwrap() error { return ErrSegmentsGap }

// DayFullError carries the held position count.
type DayFullError struct{ Next int }

func (e DayFullError) Error() string {
	return fmt.Sprintf("%v (next %d)", ErrDayFull, e.Next)
}

func (e DayFullError) Unwrap() error { return ErrDayFull }
