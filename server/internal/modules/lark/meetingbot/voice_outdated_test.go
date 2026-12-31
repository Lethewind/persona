package meetingbot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A voice extension from before continuous meeting calls (#28665: an official package ported before #27582) answers
// the meeting call's start without meeting_duplex. The bot does not fall back to its push-to-talk call: it ends the
// call before sending it any meeting audio, logs why, and says on the live view and the live card that it can only
// listen (voice_outdated, can_speak false); it asks again later, and once the extension answers with continuous
// meeting mode (upgraded during the meeting) it talks and the reason clears.
func TestMeetingBotOutdatedVoiceExtensionListensAndSaysWhy(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	feishu.realtimeEndpoint = "wss://realtime.example.com/ws"

	askEndpoint, endpointGot := make(chan struct{}, 1), make(chan string, 1)
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		readyRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFReady, Protocol: extwire.MeetingAudioProtocolV2,
			UplinkSampleRate: 24000, UplinkFrameMs: 20})
		_ = c.Write(ctx, websocket.MessageText, readyRaw)
		go func() { // the audio extension asks for a fresh realtime endpoint when the test says
			select {
			case <-askEndpoint:
				raw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFGetEndpoint, RequestID: "ep-outdated"})
				_ = c.Write(ctx, websocket.MessageText, raw)
			case <-ctx.Done():
			}
		}()
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			var f extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &f) == nil && f.Type == extwire.MAFEndpoint {
				select {
				case endpointGot <- f.URL:
				default:
				}
			}
		}
	}))
	t.Cleanup(extSrv.Close)

	var (
		upgraded   atomic.Bool  // the voice extension announces meeting_duplex from now on
		oldDials   atomic.Int32 // calls answered without it
		oldAudio   atomic.Int64 // meeting audio bytes such a call received
		newReady   = make(chan struct{}, 4)
		startsMu   sync.Mutex
		startModes []voiceStartFrame
	)
	voiceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		_, raw, err := c.Read(ctx)
		if err != nil {
			return
		}
		var st voiceStartFrame
		_ = json.Unmarshal(raw, &st)
		startsMu.Lock()
		startModes = append(startModes, st)
		startsMu.Unlock()
		if upgraded.Load() {
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"ready","protocol":2,"features":["meeting","meeting_duplex"],"input_rate":16000,"output_rate":24000}`))
			select {
			case newReady <- struct{}{}:
			default:
			}
		} else {
			// What voice 1.0.1 answers: protocol 2, the push-to-talk meeting call's features.
			oldDials.Add(1)
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"ready","protocol":2,"features":["target","runs","asks","resume","suspend","speak","speech_gate","meeting","hold","dictation","reply"],"input_rate":16000,"output_rate":24000}`))
		}
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary && !upgraded.Load() {
				oldAudio.Add(int64(len(data)))
			}
		}
	}))
	t.Cleanup(voiceSrv.Close)

	capPort := newFakeCapturePort(true)
	recID := RecordingID(feishu.joinMeetingID)
	capPort.liveRooms[recID] = &recordingwire.RoomView{State: recordingwire.RoomReady, MachineID: "m1", SessionID: "room-sess-3"}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := &fakeHost{
		t: t, runCtx: ctx, client: feishu.client(), ownerOpenID: "ou_owner", botOpenID: "ou_bot_self", enabled: true, cap: capPort,
		prefTr: recordingwire.TranscriptionHub, prefAtt: recordingwire.AttendanceParticipant,
		dialAudio: func(dctx context.Context, _ string) (meetingAudioConn, error) {
			c, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(extSrv.URL, "http"), nil)
			if err != nil {
				return nil, err
			}
			return &testWSMeetingAudioConn{conn: c}, nil
		},
		dialVoice: func(dctx context.Context) (meetingVoiceConn, error) {
			c, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(voiceSrv.URL, "http"), nil)
			if err != nil {
				return nil, err
			}
			return &testVoiceWSConn{conn: c}, nil
		},
	}
	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	svc.SetVoiceTimings(20*time.Millisecond, 20*time.Millisecond)
	svc.SetVoiceOutdatedDelays(150*time.Millisecond, 300*time.Millisecond)
	svc.Start(ctx)
	svc.OnInvite(ctx, larkmeetingwire.Invite{EventID: "evt_outdated_1", MeetingNo: "777888999", CallID: "call_outdated_1",
		Topic: "Outdated Voice", InviterOpenID: "ou_owner", InviterName: "Alex"})

	feed := <-capPort.lastFeedOpened
	sess := svc.activeSessionForMeeting(feishu.joinMeetingID)
	waitUntil(t, "the outdated voice extension noticed", func() bool {
		return sess.speakUnavailable() == recordingwire.SpeakVoiceOutdated
	})
	waitUntil(t, "the live view told it cannot speak", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return !feed.canSpeak && len(feed.speakWhy) > 0 && feed.speakWhy[len(feed.speakWhy)-1] == recordingwire.SpeakVoiceOutdated
	})
	if !sess.SupportsSpeak() || sess.canSpeak() {
		t.Fatalf("uplink %v, can speak %v: the uplink stays, the bot cannot speak", sess.SupportsSpeak(), sess.canSpeak())
	}
	data, _ := sess.buildLiveCardData(t.Context(), larkmeetingwire.MeetingCardRecording)
	if data.CanSpeak || data.SpeakUnavailable != recordingwire.SpeakVoiceOutdated {
		t.Fatalf("live card data = can_speak %v, reason %q", data.CanSpeak, data.SpeakUnavailable)
	}
	// Asked again on the outdated schedule, still nothing to it.
	waitUntil(t, "asked again", func() bool { return oldDials.Load() >= 2 })
	if n := oldAudio.Load(); n != 0 {
		t.Fatalf("an outdated voice extension was sent %d bytes of meeting audio", n)
	}
	host.logMu.Lock()
	logs := slices.Clone(host.logs)
	host.logMu.Unlock()
	explained := 0
	for _, l := range logs {
		if strings.Contains(l, "the voice extension cannot talk in meetings") && strings.Contains(l, "meeting_duplex") {
			explained++
		}
	}
	if explained != 1 {
		t.Fatalf("the reason was logged %d times, want once:\n%s", explained, strings.Join(logs, "\n"))
	}
	startsMu.Lock()
	first := startModes[0]
	startsMu.Unlock()
	if first.Mode != voiceModeMeeting || !first.Continuous {
		t.Fatalf("start = %+v, want a continuous meeting call", first)
	}

	// Feishu granting the realtime endpoint again (the audio extension's next get_endpoint) clears only its own reason
	// (audio_ext.go): the voice extension is still outdated.
	askEndpoint <- struct{}{}
	select {
	case url := <-endpointGot:
		if url == "" {
			t.Fatal("no endpoint granted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no endpoint answer")
	}
	if got := sess.speakUnavailable(); got != recordingwire.SpeakVoiceOutdated {
		t.Fatalf("a granted endpoint cleared %q", got)
	}

	// The extension is upgraded during the meeting: the next call talks, and the reason clears.
	upgraded.Store(true)
	select {
	case <-newReady:
	case <-time.After(5 * time.Second):
		t.Fatal("no call once the extension has continuous meeting mode")
	}
	waitUntil(t, "the reason cleared", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return sess.speakUnavailable() == "" && feed.canSpeak && feed.speakWhy[len(feed.speakWhy)-1] == ""
	})
	if data, _ := sess.buildLiveCardData(t.Context(), larkmeetingwire.MeetingCardRecording); !data.CanSpeak || data.SpeakUnavailable != "" {
		t.Fatalf("live card data after the upgrade = can_speak %v, reason %q", data.CanSpeak, data.SpeakUnavailable)
	}
	if !host.logged("the voice extension can talk in meetings again") {
		t.Fatal("the ready frame's clearing was not logged")
	}
	cancel()
	svc.Wait(t.Context())
}

// logged says whether any log line holds part.
func (h *fakeHost) logged(part string) bool {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	return slices.ContainsFunc(h.logs, func(l string) bool { return strings.Contains(l, part) })
}

// featuresHost is fakeHost with the extension manager's read of the voice extension's /info (voiceFeaturer).
type featuresHost struct {
	*fakeHost
	features func() ([]string, error)
}

func (h featuresHost) VoiceFeatures(context.Context) ([]string, error) { return h.features() }

// Before it dials, the bot reads the voice extension's /info (#28665): an extension without meeting_duplex is never
// called (each call starts an upstream session), the bot says why all the same, and once /info lists it the call is
// dialed and its ready frame has the last word.
func TestMeetingBotReadsVoiceFeaturesBeforeDialing(t *testing.T) {
	feishu := newFakeFeishuServer(t)
	feishu.realtimeEndpoint = "wss://realtime.example.com/ws"
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		readyRaw, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFReady, Protocol: extwire.MeetingAudioProtocolV2,
			UplinkSampleRate: 24000, UplinkFrameMs: 20})
		_ = c.Write(ctx, websocket.MessageText, readyRaw)
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			var f extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &f) == nil && f.Type == extwire.MAFStop { // the audio extension ends the call when told to
				return
			}
		}
	}))
	t.Cleanup(extSrv.Close)
	voiceReady := make(chan struct{}, 4)
	voiceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"ready","protocol":2,"features":["meeting","meeting_duplex"],"input_rate":16000,"output_rate":24000}`))
		select {
		case voiceReady <- struct{}{}:
		default:
		}
		for {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
		}
	}))
	t.Cleanup(voiceSrv.Close)

	capPort := newFakeCapturePort(true)
	capPort.liveRooms[RecordingID(feishu.joinMeetingID)] = &recordingwire.RoomView{State: recordingwire.RoomReady, MachineID: "m1", SessionID: "room-sess-4"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var (
		dials, reads atomic.Int32
		hasDuplex    atomic.Bool
	)
	base := &fakeHost{
		t: t, runCtx: ctx, client: feishu.client(), ownerOpenID: "ou_owner", botOpenID: "ou_bot_self", enabled: true, cap: capPort,
		prefTr: recordingwire.TranscriptionHub, prefAtt: recordingwire.AttendanceParticipant,
		dialAudio: func(dctx context.Context, _ string) (meetingAudioConn, error) {
			c, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(extSrv.URL, "http"), nil)
			if err != nil {
				return nil, err
			}
			return &testWSMeetingAudioConn{conn: c}, nil
		},
		dialVoice: func(dctx context.Context) (meetingVoiceConn, error) {
			dials.Add(1)
			c, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(voiceSrv.URL, "http"), nil)
			if err != nil {
				return nil, err
			}
			return &testVoiceWSConn{conn: c}, nil
		},
	}
	host := featuresHost{fakeHost: base, features: func() ([]string, error) {
		reads.Add(1)
		if hasDuplex.Load() {
			return []string{"meeting", "meeting_duplex"}, nil
		}
		return []string{"target", "runs", "meeting", "hold"}, nil
	}}
	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	svc.SetVoiceTimings(20*time.Millisecond, 20*time.Millisecond)
	svc.SetVoiceOutdatedDelays(100 * time.Millisecond)
	svc.Start(ctx)
	svc.OnInvite(ctx, larkmeetingwire.Invite{EventID: "evt_features_1", MeetingNo: "777888111", CallID: "call_features_1",
		Topic: "Features First", InviterOpenID: "ou_owner", InviterName: "Alex"})
	<-capPort.lastFeedOpened
	sess := svc.activeSessionForMeeting(feishu.joinMeetingID)
	waitUntil(t, "voice_outdated from /info", func() bool { return sess.speakUnavailable() == recordingwire.SpeakVoiceOutdated })
	waitUntil(t, "/info read again", func() bool { return reads.Load() >= 3 })
	if n := dials.Load(); n != 0 {
		t.Fatalf("an extension whose /info lacks meeting_duplex was called %d times", n)
	}
	if !base.logged("its /info lists features") {
		t.Fatal("the reason does not say where it was read")
	}
	hasDuplex.Store(true)
	select {
	case <-voiceReady:
	case <-time.After(5 * time.Second):
		t.Fatal("not dialed once /info lists meeting_duplex")
	}
	waitUntil(t, "the reason cleared by the ready frame", func() bool { return sess.speakUnavailable() == "" })
	cancel()
	svc.Wait(t.Context())
}

// Only the reason it set is cleared: Feishu granting the realtime endpoint again leaves an outdated voice extension's
// reason, the voice extension answering with continuous meeting mode leaves a refused endpoint's, and switching to
// Listener (no voice call to ask) forgets the outdated extension until Persona takes part again.
func TestSpeakUnavailableClearsOnlyItsOwnReason(t *testing.T) {
	svc := NewService(&fakeHost{t: t, enabled: true})
	sess := newSession(svc, nil, nil, "123123124", "m_reasons", "Weekly Sync")
	sess.attendance = recordingwire.AttendanceParticipant
	sess.setSpeakUnavailable(recordingwire.SpeakVoiceOutdated)
	sess.clearSpeakUnavailable(recordingwire.SpeakRealtimeRefused)
	if got := sess.speakUnavailable(); got != recordingwire.SpeakVoiceOutdated {
		t.Fatalf("a granted endpoint cleared %q", got)
	}
	sess.setSpeakUnavailable(recordingwire.SpeakRealtimeRefused)
	sess.clearSpeakUnavailable(recordingwire.SpeakVoiceOutdated)
	if got := sess.speakUnavailable(); got != recordingwire.SpeakRealtimeRefused {
		t.Fatalf("an updated voice extension cleared %q", got)
	}
	sess.clearSpeakUnavailable(recordingwire.SpeakRealtimeRefused)
	sess.setSpeakUnavailable(recordingwire.SpeakVoiceOutdated)
	sess.setAttendance(recordingwire.AttendanceListener)
	if got := sess.speakUnavailable(); got != "" {
		t.Fatalf("listener kept %q", got)
	}
	if svc.host.(*fakeHost).logged("can talk in meetings again") {
		t.Fatal("switching to Listener claimed the voice extension can talk again")
	}
	if !recordingwire.SpeakVoiceOutdated.Valid() || !recordingwire.SpeakRealtimeRefused.Valid() || recordingwire.SpeakUnavailable("other").Valid() {
		t.Fatal("Valid")
	}
}

func TestVoiceOutdatedDelays(t *testing.T) {
	svc := NewService(nil)
	for n, want := range []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		if got := svc.voiceOutdatedDelay(n); got != want {
			t.Fatalf("delay %d = %s, want %s", n, got, want)
		}
	}
}
