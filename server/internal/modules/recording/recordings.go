package recording

import (
	"context"
	"net/http"
	"sync"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Recordings is the recording module's state in one manager: what the assistant's Service held of it before.
type Recordings struct {
	h Host
	// knobs are the core's time overrides and feeder clock, injected at construction (nil: defaults and the real
	// clock); the core's tests may change them through the same pointer while the module runs.
	knobs *recordingwire.Knobs

	// minutesMu is held while confirmed action items of meeting minutes become to-dos (kb_minutes.go): one
	// confirmation at a time reads and records what the others made.
	minutesMu sync.Mutex
	attend    attendState       // meeting_feed.go: feeding the meetings Persona attends, and their turns
	room      roomState         // meeting_room_tools.go: the meetings' rooms, their asks and sources
	meetLive  meetingLiveEvents // meeting_events.go: the meeting_live events, at most one a second per recording
	meetLocks meetingLocks      // meeting_followup.go: one creation at a time per recording
	// asks are the questions of attended meetings being answered (meeting_ask.go).
	asks meetingAsks
	// hubTr is the meetings transcribed on the hub (meeting_transcribe.go); sockets makes socketMux, ServeSocket's
	// (meeting_audio.go).
	hubTr             hubRuns
	sockets           sync.Once
	socketMux         *http.ServeMux
	minutesHandlersMu sync.RWMutex
	minutesHandlers   map[recordingwire.CaptureKind]func(context.Context, recordingwire.Recording, recordingwire.Minutes) bool
	docReadersMu      sync.RWMutex
	docReaders        map[recordingwire.CaptureKind]recordingwire.CaptureDocReader
	waitStoppersMu    sync.RWMutex
	waitStoppers      map[recordingwire.CaptureKind]recordingwire.CaptureWaitStopper
}

// New is the module's state, reaching the core through h, with the core's timing and clock knobs (nil: defaults and
// the real clock).
func New(h Host, knobs *recordingwire.Knobs) *Recordings {
	s := &Recordings{h: h, knobs: knobs}
	if h != nil {
		one, lists := knobs.Timings()
		timingsWith(one, lists, h.Logf) // says once what it does not know
	}
	return s
}
