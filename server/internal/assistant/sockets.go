package assistant

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/dictationsocket"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/transcribejob"
)

// socketRoutes are the assistant's WebSocket routes (assistantwire.SocketRoutes), served by ServeSocket: the A2A
// sockets, and the recording module's audio socket while the module is loaded (recording.go).
func guardAudioSocket(next func(*Service, http.ResponseWriter, *http.Request)) func(*Service, http.ResponseWriter, *http.Request) {
	return func(s *Service, w http.ResponseWriter, r *http.Request) {
		release, ok := s.writerLease.EnterAudioStream()
		if !ok {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "manager handover in progress", http.StatusServiceUnavailable)
			return
		}
		defer release()
		next(s, w, r)
	}
}

var socketRoutes = []struct {
	pattern string
	serve   func(s *Service, w http.ResponseWriter, r *http.Request)
}{
	{"GET /api/v1/recordings/{id}/audio", guardAudioSocket((*Service).recordingAudioSocket)},
	{assistantwire.DictationSocket, guardAudioSocket(func(s *Service, w http.ResponseWriter, r *http.Request) { s.dictationSocket().Serve(w, r) })},
	{assistantwire.A2ARPC, (*Service).a2aRPC},
	{assistantwire.A2ACard, (*Service).a2aCard},
}

// ServeSocket serves the assistant's WebSocket routes (assistantwire.SocketRoutes), which the hub relays to the
// manager's extensions layer and that hands here (extmgr.Options.AssistantSocket).
func (s *Service) ServeSocket(w http.ResponseWriter, r *http.Request) {
	s.sockets.Do(func() {
		s.socketMux = http.NewServeMux()
		for _, sr := range socketRoutes {
			s.socketMux.HandleFunc(sr.pattern, func(w http.ResponseWriter, r *http.Request) { sr.serve(s, w, r) })
		}
	})
	s.socketMux.ServeHTTP(w, r)
}

// The dictation socket (internal/assistant/dictationsocket) is one of these routes. dictationSocketRef is the Service
// field that holds it (Service.dictationComp).
type dictationSocketRef = atomic.Pointer[dictationsocket.Component]

// dictationSocket is the Service's dictation socket: made at its first use and kept, so its two sessions at a time
// hold across requests, on a Service a test builds as a literal too.
func (s *Service) dictationSocket() *dictationsocket.Component {
	if c := s.dictationComp.Load(); c != nil {
		return c
	}
	s.dictationComp.CompareAndSwap(nil, dictationsocket.New(dictationsocketHost{s}))
	return s.dictationComp.Load()
}

// dictationsocketHost is the dictation socket's Host: the Service it forwards to, held in a field (platform_host.go
// says why). Each method reads the Service when it is called, never when the component is made.
type dictationsocketHost struct{ s *Service }

// DictationTarget is dictationTarget's ref (dictation_settings.go), or why dictation may not use it.
func (h dictationsocketHost) DictationTarget(ctx context.Context) (string, error) {
	ref, _, err := h.s.dictationTarget(ctx)
	return ref, err
}

func (h dictationsocketHost) DialJob(ctx context.Context, ref string) (*transcribejob.Conn, error) {
	return h.s.dialJob(ctx, ref)
}

func (h dictationsocketHost) MeetingGlossary(ctx context.Context) []string {
	return meetingGlossaryOf(h.s.settings(ctx))
}
