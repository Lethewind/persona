package meetingroom

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/sessionport"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

// Sessions is the authoritative meeting-session book seam. It is exactly the
// extension-side sessionport.Port so the real *sessionport.Client and the
// Core structural adapter satisfy it without a wrapper.
type Sessions = sessionport.Port

// justMeLeasePort is the PR #37338 lease contract. A Sessions implementation
// that also exposes SessionJustMeMarkLease gets the release path; ordinary
// Port implementations fall back to SessionJustMeMark rollback-only marks.
type justMeLeasePort interface {
	SessionJustMeMarkLease(machine, session string) (rollback, release func())
}

// lease is one settled Just-me mark. The two closures share an at-most-once
// gate in the real client; fakes model the same contract.
type lease struct {
	rollback func()
	release  func()
}

// Docs is the document persistence seam the room orchestration needs.
// *docwriter.Service satisfies it directly; tests inject fakes.
type Docs interface {
	Stop(ctx context.Context, req docwriter.StopRequest) (*docwriter.WriteOutcome, error)
	Speakers(ctx context.Context, req docwriter.SpeakersRequest) (*docwriter.SpeakersOutcome, error)
}

// terminalDocs is the optional authoritative completion read used before a
// grace-period stop answer. *docwriter.Service satisfies it.
type terminalDocs interface {
	RecordingTerminal(ctx context.Context, id string) (*docwriter.TerminalState, error)
}

// followupDocs persists and recovers the meeting follow-up conversation.
// *docwriter.Service satisfies it; test doubles may implement it to exercise
// restart recovery.
type followupDocs interface {
	ReadMeetingFollowup(ctx context.Context, id string) (*docwriter.MeetingFollowup, error)
	WriteMeetingFollowup(ctx context.Context, id string, f *docwriter.MeetingFollowup) (*docwriter.WriteOutcome, error)
}

var (
	_ terminalDocs = (*docwriter.Service)(nil)
	_ followupDocs = (*docwriter.Service)(nil)
)

// Summaries triggers the post-meeting minutes path. *summarywriter.Service
// satisfies it directly.
type Summaries interface {
	AskMinutesSilent(ctx context.Context, id string, silent bool) (*summarywriter.MinutesResult, error)
}

// Titles triggers the bounded post-meeting title sweep. It is optional.
type Titles interface {
	TitleRecordings(ctx context.Context, max int) (int, error)
}

// Image is one message image. Data is base64 as on the wire; the host adapter
// maps it to its proto.Image without crossing this package's boundary.
type imageInput struct {
	Mime string
	Data string
}

// Image is the exported alias of the image record.
type Image = imageInput

// startRequest is the strong-typed main-chat/room start command. There is no
// untyped params map.
type startRequest struct {
	Main          bool
	Text          string
	Images        []imageInput
	NewSessionID  string
	ClientMsgID   string
	Machine       string
	Room          bool
	GuestTools    []string
	MessageSource string
	SourceTitle   string
	CWD           string
}

// StartRequest is the exported alias of the start command.
type StartRequest = startRequest

// startResult is the session the node actually started.
type startResult struct {
	Machine string
	Session string
}

// StartResult is the exported alias of the start result.
type StartResult = startResult

// sendRequest is a turn sent into an existing session.
type sendRequest struct {
	Machine       string
	Session       string
	Text          string
	Images        []imageInput
	ClientMsgID   string
	ResumeOnly    bool
	MessageSource string
	SourceTitle   string
}

// SendRequest is the exported alias of the send command.
type SendRequest = sendRequest

// AgentPort is the minimal strong-typed node/agent command surface. The host
// adapter maps these onto StartSignedIn/SendParams and the room stop frame.
type AgentPort interface {
	StartAgent(ctx context.Context, req startRequest) (startResult, error)
	SendTurn(ctx context.Context, req sendRequest) error
	// UserSpoke marks the owner's own message in the session book so an open
	// meeting turn is dropped; implementations never return an error.
	UserSpoke(machine, session string)
	// SendStopFrame asks a live recorder socket to end itself. It reports
	// whether a stop frame was delivered to a ready socket.
	SendStopFrame(machine, session string) bool
}

// FollowupLocation identifies an existing follow-up conversation found after
// an unsettled creation. Machine/Session may be empty when the lookup only
// knows that the pending conversation is absent; found carries existence.
type followupLocation struct {
	Machine string
	Session string
}

// FollowupLocation is the exported alias of the found conversation.
type FollowupLocation = followupLocation

// FollowupFinder is the narrow restart-recovery lookup Core performs with
// Session + origin search: the conversation under the pending id, else the
// conversation whose origin is this recording's follow-up. An error means the
// host could not tell, and SendFollowup leaves the pending record untouched.
type FollowupFinder interface {
	FindFollowup(ctx context.Context, recordingID, machine, session string) (FollowupLocation, bool, error)
}

// FollowupFinderFunc adapts a function to FollowupFinder.
type FollowupFinderFunc func(ctx context.Context, recordingID, machine, session string) (FollowupLocation, bool, error)

// FindFollowup calls f.
func (f FollowupFinderFunc) FindFollowup(ctx context.Context, recordingID, machine, session string) (FollowupLocation, bool, error) {
	return f(ctx, recordingID, machine, session)
}

// MainChat is the owner's configured main chat.
type mainChat struct {
	Machine string
	Session string
}

// MainChat is the exported alias required to implement Settings outside this
// package.
type MainChat = mainChat

// Settings supplies host configuration the room rules read.
type Settings interface {
	MainChat(ctx context.Context) (mainChat, error)
	// GuardPolicy returns the quiet/long reminder thresholds. Zero values
	// disable the corresponding reminder.
	GuardPolicy(ctx context.Context) guardPolicy
}

// guardPolicy is the reminder policy the owner configured.
type guardPolicy struct {
	Quiet       time.Duration
	Limit       time.Duration
	AutoEnd     bool
	Keep        time.Duration
	AutoEndWait time.Duration
}

// GuardPolicy is the exported alias required to implement Settings outside
// this package.
type GuardPolicy = guardPolicy

// Notifier delivers reminder pushes and structured meeting events. Every
// callback is optional on the service; the host adapter maps them to its
// notification and event buses.
type Notifier interface {
	Reminder(ctx context.Context, id string, r reminder)
	MeetingEvent(ctx context.Context, ev meetingEvent)
}

// Clock is the injected time source. Production uses time.Now; tests use a
// deterministic clock.
type Clock interface {
	Now() time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// EventSink is an optional synchronous observer of meeting events.
type EventSink func(meetingEvent)
