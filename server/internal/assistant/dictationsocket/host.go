// Package dictationsocket is the dictation socket (GET /api/v1/assistant/dictation, assistantwire.DictationSocket):
// the WebSocket an app streams its microphone over for dictation, on a live job of the transcription contribution the
// owner chose, with its frames, the frame and audio limits, the stop's wait for the job's last text and the two
// sessions at a time. It moved out of the root package as one component (docs/server/architecture.md "The assistant
// root package"): it reaches the rest of the assistant only through its Host, and the root reaches it only through
// its exported names.
//
//persona:layer application
package dictationsocket

import (
	"context"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/transcribejob"
)

// Host is what the dictation socket takes from the rest of the assistant: the contribution dictation uses now, a job
// dialled on it, and the meetings' glossary the job starts with (docs/server/architecture.md "The assistant root
// package"). The root's sockets.go implements it.
type Host interface {
	// DictationTarget is the reference of the transcription contribution dictation uses now, or why there is none it
	// may use.
	DictationTarget(ctx context.Context) (ref string, err error)
	// DialJob opens a job of transcription contribution ref.
	DialJob(ctx context.Context, ref string) (*transcribejob.Conn, error)
	// MeetingGlossary is the owner's glossary for meetings, which a dictation job starts with too.
	MeetingGlossary(ctx context.Context) []string
}

// Component is the dictation socket. Its only state is how many sessions run now, which it keeps to two.
type Component struct {
	host              Host
	dictationSessions atomic.Int32
}

// New is the dictation socket on h.
func New(h Host) *Component { return &Component{host: h} }

// ActiveSessions returns the number of live dictation WebSocket sessions.
func (c *Component) ActiveSessions() int {
	if c == nil {
		return 0
	}
	return int(c.dictationSessions.Load())
}
