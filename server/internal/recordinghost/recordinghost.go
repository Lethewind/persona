// Package recordinghost is the seam between the core and the meeting recording module (internal/modules/recording,
// docs/architecture/core-and-modules.md "Recording"): what the core asks of the module (Layer) and what the module
// asks of the core (Host), each in terms both sides name (the standard library and the contracts).
// The composition root (internal/modules/all) provides the module in the init of its file, under the module's build
// constraint; without it nothing is provided and the core runs with no recording layer: no recording routes, no
// meeting tools, feature flags or jobs.
//
// The module is provided while the program initializes, before main runs, and only read afterwards. A kernel slot
// for routes, tools, feature flags and jobs (#13844) replaces this seam once the kernel serves those slots.
package recordinghost

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// ModuleID is the recording module's id (its module.json): the kernel's switch turns it off by this name.
const ModuleID = "recording"

// Layer is what the core asks of the recording module.
type Layer interface {
	// Routes registers the module's HTTP routes through Host.Handle. A nil store means the host answered.
	Routes(access func(http.ResponseWriter, *http.Request) recordingwire.SyncStore)
	// AudioSocket serves GET /api/v1/recordings/{id}/audio, the phone's audio socket.
	AudioSocket(w http.ResponseWriter, r *http.Request)
	// Capture returns the server-internal meeting capture port implemented by the recording module.
	Capture() Capture
	// Hook builds the provider and callbacks for one writable knowledge base.
	Hook(core recordingwire.Core, summaries recordingwire.WritersInCore, otherRecaps recordingwire.OtherDayRecaps) recordingwire.Hooks
	// AttendResume picks the attended meetings up again from their live logs when a writable knowledge base opens.
	AttendResume(recordingwire.Provider)
	// FinalPasses runs hub transcription's final passes until ctx ends.
	FinalPasses(ctx context.Context)
	// RoomsSweep and HubSweep end the rooms, audio sockets and jobs of transcripts cut and recordings gone.
	RoomsSweep(ctx context.Context, p recordingwire.Provider)
	HubSweep(recordingwire.RecordingLookup)
	// Wait waits until the module's background work (hub transcription's sockets, runs and passes, the questions being
	// answered) has ended, or ctx ends: the service stops (kbEnd) and tests drain.
	Wait(ctx context.Context) error
	// TranscriptionChanged: the meeting transcription the owner chose, or its readiness, changed (the live jobs of a
	// choice no longer standing are ended in the background); TranscriptionJobsCheck ends them now.
	TranscriptionChanged()
	TranscriptionJobsCheck(ctx context.Context)

	// The meeting turns' and Just-me marks are owned by the resident meetingsession service the core wires and reaches
	// the module through Host's SessionPort; the module keeps only the tool-policy refusal that reads them.
	MeetingRefuses(ctx context.Context, machine, session, name string, assistant bool) (proto.ToolResult, bool)

	// The meeting rooms: their tools and their refusal of what is not theirs.
	RoomRefusesSend(ctx context.Context, machine, session, lang string) error
	RoomToolCall(ctx context.Context, recording, name string, args json.RawMessage) proto.ToolResult
	RoomTools() []proto.Tool
	RoomToolNames() []string
}

// Origin is a conversation's origin as the core keeps it; the shared DTO lives in recordingwire so the module and
// the core name one type.
type Origin = recordingwire.ConversationOrigin

// Capture is the server-internal meeting capture port implemented by the recording module (aliased from
// recordingwire so both core packages and modules can reference the same port without importing each other).
type Capture = recordingwire.Capture

// CaptureFeed is the in-process audio feed opened through Capture.OpenFeed.
type CaptureFeed = recordingwire.CaptureFeed

// CaptureCallbacks receives server-to-recorder events from an in-process CaptureFeed.
type CaptureCallbacks = recordingwire.CaptureCallbacks

// CaptureReady is the payload of a CaptureFeed's ready callback.
type CaptureReady = recordingwire.CaptureReady

// CaptureLine is the payload of a CaptureFeed's line callback.
type CaptureLine = recordingwire.CaptureLine

// CaptureStopState is what Capture.Stop did.
type CaptureStopState = recordingwire.CaptureStopState

// CaptureFeedError reports an audio feed refusal or termination with the audio socket's wire code.
type CaptureFeedError = recordingwire.CaptureFeedError

// RoomWorkTool describes one extra non-meeting work tool permitted for a live meeting room.
type RoomWorkTool = recordingwire.RoomWorkTool

// Knobs are the module's constructor-injected time overrides and feeder clock (the contract's type, aliased so the
// composition root names it here). Nil means the defaults and the real clock and timer.
type Knobs = recordingwire.Knobs

var port = moduleswitch.NewPort[func(Host, *Knobs) Layer]("recordinghost")

// Provide provides the module under its id: new makes its layer for one manager's host and knobs (init only; twice
// panics).
func Provide(module string, new func(Host, *Knobs) Layer) { port.Provide(module, new) }

// InBuild says whether the recording module is in this build and s has it on.
func InBuild(s moduleswitch.Set) bool { return port.On(s) }

// New is the module's layer for h with knobs; false when the module is not in this build or s switched it off (the
// `modules` setting the manager started with), so it is absent exactly as one built out.
func New(s moduleswitch.Set, h Host, knobs *Knobs) (Layer, bool) {
	newLayer, ok := port.Get(s)
	if !ok {
		return nil, false
	}
	return newLayer(h, knobs), true
}

// CaptureOf returns l's server-internal capture port, or nil when l is nil.
func CaptureOf(l Layer) Capture {
	if l == nil {
		return nil
	}
	return l.Capture()
}
