package recordingext

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/recording/audioport"
	"github.com/nwverse/persona/server/extensions/recording/capturelive"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/extensions/recording/meetingroom"
	"github.com/nwverse/persona/server/extensions/recording/sessionport"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
	"github.com/nwverse/persona/server/extensions/recording/transcribeport"
)

const (
	purposeMeetingMinutes = "meeting.minutes"
	purposeKBCompress     = "kb.compress"
	purposeMeetingTitle   = "meeting.title"
	purposeMeetingAnswer  = "meeting.answer"
	purposeMeetingRoom    = "meeting.room"
	liveProjectionFile    = "live.json"
	hostEventWait         = 5 * time.Second
)

var errHostCapability = errors.New("recording host capability is unavailable")

// runtimeApp is the fully initialized dependency graph. The HTTP gateway does
// not publish its handler until this value is complete.
type runtimeApp struct {
	kb         *kbport.Client
	sessions   *sessionport.Client
	audio      *audioport.Client
	transcribe *transcribeport.Client
	docs       *docwriter.Service
	summaries  *summarywriter.Service
	rooms      *meetingroom.Service
	capture    *capturelive.Service
	background *backgroundRunner
	api        http.Handler
}

func newRuntimeApp(hub *ext.Hub, token string) (*runtimeApp, error) {
	kb, err := kbport.FromEnv()
	if err != nil {
		return nil, err
	}
	sessions, err := sessionport.FromEnv()
	if err != nil {
		return nil, err
	}
	audio, err := audioport.FromEnv()
	if err != nil {
		return nil, err
	}
	transcribe, err := transcribeport.FromEnv()
	if err != nil {
		return nil, err
	}

	store := &recordingKBStore{Client: kb}
	docs := docwriter.New(store)
	summaries := summarywriter.New(store, &hostModel{hub: hub})
	agent := unavailableAgent{}
	settings := unavailableSettings{}
	finder := unavailableFollowupFinder{}
	rooms := meetingroom.New(
		meetingroom.WithSessions(sessions),
		meetingroom.WithDocs(docs),
		meetingroom.WithSummaries(summaries),
		meetingroom.WithTitles(summaries),
		meetingroom.WithAgents(agent),
		meetingroom.WithSettings(settings),
		meetingroom.WithFollowupFinder(finder),
		meetingroom.WithEventSink(publishMeetingEvent(hub)),
	)

	app := &runtimeApp{
		kb: kb, sessions: sessions, audio: audio, transcribe: transcribe,
		docs: docs, summaries: summaries, rooms: rooms,
	}
	capture, err := capturelive.New(
		capturelive.WithToken(token),
		capturelive.WithAudioClient(audio),
		capturelive.WithTranscriptionClient(transcribe),
		capturelive.WithDocWriter(docs),
		capturelive.WithOwnerAskedHandler(docs.MarkCaptureOwnerAsked),
		capturelive.WithLiveEventSink(publishFeedEvent(hub)),
	)
	if err != nil {
		return nil, err
	}
	app.capture = capture
	ticker := time.NewTicker(backgroundPoll)
	app.background = newBackgroundRunner(summaries, ticker.C)
	app.api = newRecordingAPI(app)
	return app, nil
}

func (a *runtimeApp) drainStatus() wire.DrainResult {
	captureStatus := a.capture.Status()
	paused, active := a.background.status()
	quiescent := captureStatus.Quiescing && paused
	drained := quiescent && captureStatus.Active == 0 && active == 0
	return wire.DrainResult{
		Drained:       drained,
		SafeToCutover: drained,
		Committing:    active > 0,
	}
}

// recordingKBStore adds the controlled live-log projection to the eight Store
// methods promoted from the bridge client. All other live fields (asks,
// topics, highlights and delivery markers) are preserved as raw JSON.
type recordingKBStore struct {
	*kbport.Client
}

func (s *recordingKBStore) SaveLiveProjection(ctx context.Context, id kbdoc.DomainID, segments []docwriter.Segment) error {
	found, raw, sha, err := s.AuxRead(ctx, string(id), liveProjectionFile)
	if err != nil {
		return err
	}
	top := make(map[string]json.RawMessage)
	if found && len(raw) > 0 {
		if err := json.Unmarshal(raw, &top); err != nil {
			return err
		}
	}
	encodedSegments, err := json.Marshal(segments)
	if err != nil {
		return err
	}
	encodedBytes, err := json.Marshal(liveTextBytes(segments))
	if err != nil {
		return err
	}
	top["segments"] = encodedSegments
	top["bytes"] = encodedBytes
	next, err := json.Marshal(top)
	if err != nil {
		return err
	}
	_, _, err = s.AuxWrite(ctx, string(id), liveProjectionFile, next, sha, !found)
	return err
}

func liveTextBytes(segments []docwriter.Segment) int {
	total := 0
	for _, segment := range segments {
		total += len(segment.Text)
	}
	return total
}

// hostModel uses the host's model RPC. The purpose is carried as the call
// label; the current public RPC selects the extension's own model purpose, so
// the five legacy literals remain explicit at this boundary but do not assert
// separate host-side model configuration.
type hostModel struct {
	hub *ext.Hub
}

var _ summarywriter.ModelCompleter = (*hostModel)(nil)

func (m *hostModel) CompleteJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
	switch purpose {
	case purposeMeetingMinutes, purposeKBCompress, purposeMeetingTitle, purposeMeetingAnswer, purposeMeetingRoom:
	default:
		return nil, errors.New("unknown recording model purpose")
	}
	result, err := m.hub.ModelComplete(ctx, wire.ModelCompleteParams{
		System:    system,
		Messages:  []wire.ModelMessage{{Role: wire.ModelRoleUser, Content: user}},
		MaxTokens: maxTokens,
		Label:     purpose,
	})
	if err != nil {
		return nil, err
	}
	if len(result.JSON) > 0 {
		return result.JSON, nil
	}
	return []byte(result.Text), nil
}

// unavailableAgent fails before a conversation or turn is created. SendTurn's
// error is classified as known-undelivered so a provisional Just-me mark is
// rolled back.
type unavailableAgent struct{}

func (unavailableAgent) StartAgent(context.Context, meetingroom.StartRequest) (meetingroom.StartResult, error) {
	return meetingroom.StartResult{}, meetingroom.NewDeliveryError("unavailable", true, errHostCapability)
}

func (unavailableAgent) SendTurn(context.Context, meetingroom.SendRequest) error {
	return meetingroom.NewDeliveryError("unavailable", true, errHostCapability)
}

func (unavailableAgent) UserSpoke(string, string) {}

func (unavailableAgent) SendStopFrame(string, string) bool { return false }

type unavailableSettings struct{}

func (unavailableSettings) MainChat(context.Context) (meetingroom.MainChat, error) {
	return meetingroom.MainChat{}, errHostCapability
}

func (unavailableSettings) GuardPolicy(context.Context) meetingroom.GuardPolicy {
	return meetingroom.GuardPolicy{}
}

type unavailableFollowupFinder struct{}

func (unavailableFollowupFinder) FindFollowup(context.Context, string, string, string) (meetingroom.FollowupLocation, bool, error) {
	return meetingroom.FollowupLocation{}, false, errHostCapability
}

type liveAPIEvent struct {
	RecordingID string           `json:"recording_id"`
	Changed     []string         `json:"changed,omitempty"`
	Revs        map[string]int64 `json:"revs,omitempty"`
}

func publishMeetingEvent(hub *ext.Hub) meetingroom.EventSink {
	return func(ev meetingroom.MeetingEvent) {
		ctx, cancel := context.WithTimeout(context.Background(), hostEventWait)
		defer cancel()
		_ = hub.APIBroadcast(ctx, "meeting_live", liveAPIEvent{
			RecordingID: ev.RecordingID, Changed: ev.Changed, Revs: ev.Revs,
		})
	}
}

type feedAPIEvent struct {
	RecordingID string `json:"recording_id"`
	capturelive.FeedEvent
}

func publishFeedEvent(hub *ext.Hub) func(string, capturelive.FeedEvent) {
	return func(id string, ev capturelive.FeedEvent) {
		ctx, cancel := context.WithTimeout(context.Background(), hostEventWait)
		defer cancel()
		_ = hub.APIBroadcast(ctx, "meeting_live", feedAPIEvent{RecordingID: id, FeedEvent: ev})
	}
}
