package recording

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/modules/recording/writers"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// What the core asks of the module (internal/recordinghost.Layer).

// Routes registers the module's HTTP routes; the host checks access for each request.
func (s *Recordings) Routes(access func(http.ResponseWriter, *http.Request) recordingwire.SyncStore) {
	s.recordingRoutes(func(w http.ResponseWriter, r *http.Request) *recordingRequest {
		e := access(w, r)
		if e == nil {
			return nil
		}
		return &recordingRequest{sync: e, read: e.RecordingCore(), writers: writersOf(e)}
	})
}

// AudioSocket serves GET /api/v1/recordings/{id}/audio.
func (s *Recordings) AudioSocket(w http.ResponseWriter, r *http.Request) { s.audioSocket(w, r) }

// Capture returns the server-internal meeting capture port (internal/recordinghost.Capture).
func (s *Recordings) Capture() recordingwire.Capture { return capturePort{s: s} }

// Hook builds the writers and callbacks for the host to install together.
func (s *Recordings) Hook(core recordingwire.Core, summaries recordingwire.WritersInCore, otherRecaps recordingwire.OtherDayRecaps) recordingwire.Hooks {
	w := writers.New(core, summaries)
	w.OnWritten(s.minutesWritten, func(ctx context.Context, r recordingwire.Recording, d recordingwire.DayRecap) ([]string, error) {
		return s.dayRecapWritten(ctx, otherRecaps, r, d)
	})
	w.OnMinutesFailed(s.minutesFailed)
	w.OnLive(s.meetingKick)
	w.OnSpeakersChanged(func(string) { s.kbWake() })
	return recordingwire.Hooks{Provider: w, MeetingChanged: s.meetingLiveChanged, DayRecordingName: s.dayRecordingName}
}

// writersOf uses the installed writers. A read-only knowledge base gets request-local writers
// over its storage port so reads work and writes return the store's read-only error.
func writersOf(e recordingwire.UploadStore) *writers.Writers {
	if w := writers.Of(e.RecordingProvider()); w != nil {
		return w
	}
	return writers.New(e.RecordingCore(), nil)
}

// Bind the transcript read and writes to the same knowledge base for a live or final pass.
func transcriptionOf(e recordingwire.UploadStore) transcriptionStore {
	return transcriptionStore{read: e.RecordingCore(), writers: writersOf(e), hubTranscript: e.HubTranscript}
}

func followupOf(e recordingwire.MeetingStore) followupStore {
	return followupStore{
		writers:     writersOf(e),
		readMinutes: e.RecordingCore().ReadMinutes,
		photoTexts:  e.PhotoTexts,
		segments:    e.RecordingSegments,
	}
}

func (s *Recordings) FinalPasses(ctx context.Context) { s.finalPasses(ctx) }

// TranscriptionChanged: the meeting transcription the owner chose, or whether it is ready, changed: the live jobs of
// a choice no longer standing are ended (transcriptionJobsCheck), never under the caller's locks.
func (s *Recordings) TranscriptionChanged() {
	s.hubTr.wg.Add(1)
	go func() {
		defer s.hubTr.wg.Done()
		s.transcriptionJobsCheck(s.runCtx())
	}()
}

func (s *Recordings) TranscriptionJobsCheck(ctx context.Context) { s.transcriptionJobsCheck(ctx) }

// MeetingRefuses is the one turn-state decision the core still asks the module for: the tool policy reads the
// authoritative session book through Host's SessionPort inside meetingRefuses. The Just-me and meeting-turn marks
// themselves are owned by the resident meetingsession service the core wires (PR-B3-2).
func (s *Recordings) MeetingRefuses(ctx context.Context, machine, session, name string, assistant bool) (proto.ToolResult, bool) {
	return s.meetingRefuses(ctx, machine, session, name, assistant)
}
func (s *Recordings) RoomRefusesSend(ctx context.Context, machine, session, lang string) error {
	return s.roomRefusesSend(ctx, machine, session, lang)
}
func (s *Recordings) RoomToolCall(ctx context.Context, recording, name string, args json.RawMessage) proto.ToolResult {
	return s.roomToolCall(ctx, recording, name, args)
}
func (s *Recordings) RoomTools() []proto.Tool { return meetingRoomTools() }
func (s *Recordings) RoomToolNames() []string { return meetingRoomToolNames() }

// Wait ends the live hub transcription runs and waits until the module's background work has ended (hub
// transcription's goroutines, the questions being answered), or ctx ends: the service stops.
func (s *Recordings) Wait(ctx context.Context) error {
	s.hubTr.mu.Lock()
	runs := make([]*hubRun, 0, len(s.hubTr.by))
	for _, r := range s.hubTr.by {
		runs = append(runs, r)
	}
	s.hubTr.mu.Unlock()
	for _, r := range runs { // the service stops: the live runs end with it (their sockets, clocks and jobs)
		r.stop("")
	}
	done := make(chan struct{})
	go func() {
		s.hubTr.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	for {
		s.asks.mu.Lock()
		n := len(s.asks.running)
		s.asks.mu.Unlock()
		if n == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
