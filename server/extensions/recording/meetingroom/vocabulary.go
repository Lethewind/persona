package meetingroom

// Room state and role vocabulary. Values are the exact wire literals the Core
// recordingwire package uses. Types are aliases so the domain ratchet's
// named-primitive count stays zero for this new library package.

// RoomState is one meeting room lifecycle state.
type RoomState = string

const (
	RoomNone        RoomState = "none"
	RoomStarting    RoomState = "starting"
	RoomReady       RoomState = "ready"
	RoomUnavailable RoomState = "unavailable"
	RoomEnded       RoomState = "ended"
	RoomDeleted     RoomState = "deleted"
)

// Room problem literals (open set; unknown values are shown as-is).
const (
	RoomProblemRuntimeUnsupported = "runtime_unsupported"
	RoomProblemNodeTooOld         = "node_too_old"
	RoomProblemMachineOffline     = "machine_offline"
	RoomProblemStartFailed        = "start_failed"
)

// AttendanceRole is the meeting attendance role.
type AttendanceRole = string

const (
	RoleOff         AttendanceRole = "off"
	RoleNotes       AttendanceRole = "notes"
	RoleListener    AttendanceRole = "listener"
	RoleParticipant AttendanceRole = "participant"
	// RoleOwner is the speaker-roster owner role; it is not an attendance
	// route value but participates in role projections.
	RoleOwner AttendanceRole = "owner"
)

// SpeakUnavailableReason is why a participant room cannot speak aloud.
type SpeakUnavailableReason = string

const (
	SpeakReasonRealtimeRefused SpeakUnavailableReason = "realtime_refused"
	SpeakReasonVoiceOutdated   SpeakUnavailableReason = "voice_outdated"
)

// AskState is the live-ask lifecycle state.
type AskState = string

const (
	AskPending  AskState = "pending"
	AskAnswered AskState = "answered"
	AskFailed   AskState = "failed"
)

// AskVia is how an ask is answered.
type AskVia = string

const (
	AskViaRoom     AskVia = "room"
	AskViaMaterial AskVia = "material"
)

// AskSourceKind is the answer source kind.
type AskSourceKind = string

const (
	AskSourceRecording AskSourceKind = "recordings"
	AskSourceProject   AskSourceKind = "projects"
)

// Ask error reasons. The misspelled askRoomUnavailble value is preserved
// byte-for-byte from the legacy module.
const (
	AskErrorModelUnavailable = "model_unavailable"
	AskErrorModelError       = "model_error"
	AskErrorModelTimeout     = "model_timeout"
	AskErrorInterrupted      = "interrupted"
	AskErrorNothingHeard     = "nothing_heard"
	AskErrorNoAnswer         = "no_answer"
	AskErrorRoomUnavailable  = "room_unavailble"
	AskSpoken                = "spoken"
	AskTyped                 = "typed"
	AskHeard                 = "heard"
)

// TurnStatus is the accepted stopped-session status vocabulary.
type TurnStatus = string

const (
	TurnStatusDone        TurnStatus = "done"
	TurnStatusIdle        TurnStatus = "idle"
	TurnStatusInterrupted TurnStatus = "interrupted"
	TurnStatusOffline     TurnStatus = "offline"
)

// StopState is POST .../stop's answer state.
type StopState = string

const (
	StopStopping StopState = "stopping"
	StopEnded    StopState = "ended"
)

// StopCode is the hub-stop error code sent to the recorder socket.
const CodeRecordingStopped = "recording_stopped"

// HandoffState is a handoff attempt's persisted state.
type HandoffState = string

const (
	HandoffSent   HandoffState = "sent"
	HandoffFailed HandoffState = "failed"
)

// Handoff problem codes.
const (
	HandoffNotAgent    = "not_agent"
	HandoffNotAllowed  = "not_allowed"
	HandoffUnavailable = "unavailable"
	HandoffSendFailed  = "send_failed"
)

// Reminder reasons.
const (
	ReminderQuiet = "quiet"
	ReminderLong  = "long"
)

// Attendee verdict literals.
const (
	VerdictUnavailable = "attendee_unavailable"
	VerdictNotAllowed  = "attendee_not_allowed"
	VerdictBusy        = "busy"
)

// Event parts and coalescing.
const (
	EventMeetingLive = "meeting_live"
	PartRoom         = "room"
	PartAsks         = "asks"
	PartPrivate      = "private"
	PartFollowup     = "followup"
	PartPhotos       = "photos"
	PartArtifacts    = "artifacts"
	PartLines        = "lines"
	PartTopics       = "topics"
	PartHighlights   = "highlights"
	PartSpeakers     = "speakers"
)
