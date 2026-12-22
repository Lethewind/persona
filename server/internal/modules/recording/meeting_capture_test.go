package recording

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type captureCollector struct {
	mu        sync.Mutex
	ready     []recordingwire.CaptureReady
	acks      []float64
	lines     []recordingwire.CaptureLine
	interims  []string
	problems  []string
	stops     int
	reminders []string
	errors    []struct {
		code  string
		fatal bool
	}
}

func (c *captureCollector) callbacks() recordingwire.CaptureCallbacks {
	return recordingwire.CaptureCallbacks{
		OnReady: func(r recordingwire.CaptureReady) {
			c.mu.Lock()
			c.ready = append(c.ready, r)
			c.mu.Unlock()
		},
		OnAck: func(at float64) {
			c.mu.Lock()
			c.acks = append(c.acks, at)
			c.mu.Unlock()
		},
		OnLine: func(l recordingwire.CaptureLine) {
			c.mu.Lock()
			c.lines = append(c.lines, l)
			c.mu.Unlock()
		},
		OnInterim: func(_ float64, text string) {
			c.mu.Lock()
			c.interims = append(c.interims, text)
			c.mu.Unlock()
		},
		OnProblem: func(code string) {
			c.mu.Lock()
			c.problems = append(c.problems, code)
			c.mu.Unlock()
		},
		OnStop: func() {
			c.mu.Lock()
			c.stops++
			c.mu.Unlock()
		},
		OnReminder: func(reason string, _ int) {
			c.mu.Lock()
			c.reminders = append(c.reminders, reason)
			c.mu.Unlock()
		},
		OnError: func(code string, fatal bool) {
			c.mu.Lock()
			c.errors = append(c.errors, struct {
				code  string
				fatal bool
			}{code: code, fatal: fatal})
			c.mu.Unlock()
		},
	}
}

func (c *captureCollector) lineTexts() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, len(c.lines))
	for i, l := range c.lines {
		out[i] = l.Text
	}
	return out
}

func larkUpload(rev int64, started time.Time, complete bool, segs ...kbwire.RecordingSegment) recordingwire.RecordingUpload {
	u := recordingwire.RecordingUpload{
		Revision:      rev,
		StartedAt:     started,
		Duration:      6,
		Language:      "en-US",
		Device:        recordingwire.DeviceLark,
		Title:         "Architecture review",
		Kind:          recordingwire.RecordingMeeting,
		Calendar:      &recordingwire.RecordingCalendar{Title: "Architecture review", Attendees: []string{"Alice", "Bo"}},
		Segments:      segs,
		Complete:      complete,
		Transcription: recordingwire.TranscriptionHub,
		Capture: &recordingwire.MeetingCapture{
			Kind:      recordingwire.CaptureKindLark,
			MeetingID: "7001",
			MeetingNo: "900100200",
			BotOpenID: "ou_bot",
			PageToken: "pt_0",
			JoinedAt:  started,
		},
	}
	u.SetRoom(recordingwire.AttendanceListener)
	if complete {
		end := started.Add(6 * time.Second)
		u.EndedAt = &end
	}
	return u
}

func pcmForSeconds(sec float64) []byte {
	n := int(sec*recordingwire.AudioRate) * 2
	return make([]byte, n)
}

func sendPCMChunks(t *testing.T, feed recordingwire.CaptureFeed, pcm []byte) {
	t.Helper()
	const chunk = 3200 // 100 ms at 16 kHz PCM16 mono
	for off := 0; off < len(pcm); off += chunk {
		end := min(off+chunk, len(pcm))
		if err := feed.Audio(pcm[off:end]); err != nil {
			t.Fatalf("feed.Audio(%d..%d): %v", off, end, err)
		}
	}
}

// Capture port drives Put, OpenFeed (start, audio, seek, role, speaking echo suppression, end),
// callbacks (ready, ack, line, interim, problem, reminder), UpdateCapturePageToken, ActiveCaptures,
// final pass and minutes through the exact same hubRun and writer paths as the WebSocket recorder.
func TestCapturePortLifecycleAndCallbacks(t *testing.T) {
	h := newHubFixture(t)
	h.tr.set(func(f *fakeTranscriber) {
		f.live = jobScript{lines: mixedLines, interim: true}
		f.replay = jobScript{windows: []fakeWindow{
			{0, 5, false, []fakeLine{{0.5, 1.5, "Final one."}, {3.5, 4.5, "Final two."}}},
		}}
	})
	cap := h.s.Capture()
	ctx := context.Background()
	started := time.Now().UTC().Add(-time.Minute)

	put, err := cap.Put(ctx, meetingRec, larkUpload(1, started, false))
	if err != nil || put.Status != recordingwire.RecordingStored || put.Transcription != recordingwire.TranscriptionHub {
		t.Fatalf("Capture.Put: %+v %v", put, err)
	}
	if err := cap.UpdateCapturePageToken(ctx, meetingRec, "pt_1"); err != nil {
		t.Fatalf("UpdateCapturePageToken: %v", err)
	}
	active, err := cap.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
	if err != nil || len(active) != 1 || active[0].Capture.PageToken != "pt_1" || active[0].Device != recordingwire.DeviceLark {
		t.Fatalf("ActiveCaptures: %+v %v", active, err)
	}

	col := &captureCollector{}
	feed, err := cap.OpenFeed(ctx, meetingRec, col.callbacks())
	if err != nil {
		t.Fatalf("OpenFeed: %v", err)
	}
	defer feed.Close()

	// Standing problem before Start is delivered right after Ready, then clears when sentences arrive.
	run := h.s.hubRunOf(meetingRec)
	run.mu.Lock()
	run.setUpstreamLocked(problemUpstreamFailed)
	run.mu.Unlock()

	if err := feed.Start(&recordingwire.Timeline{Roles: []recordingwire.TimelineRole{{At: 0, Attendance: recordingwire.AttendanceListener}}}); err != nil {
		t.Fatalf("feed.Start: %v", err)
	}
	waitFor(t, "ready and standing problem", func() bool {
		col.mu.Lock()
		defer col.mu.Unlock()
		return len(col.ready) == 1 && len(col.problems) == 1 && col.problems[0] == problemUpstreamFailed
	})

	// Stream audio through mixedLines[0], suppress mixedLines[1] with Speaking, then accept mixedLines[2].
	sendPCMChunks(t, feed, pcmForSeconds(1.6))
	waitFor(t, "first live line, interim, ack, and cleared problem", func() bool {
		col.mu.Lock()
		defer col.mu.Unlock()
		return len(col.lines) == 1 && len(col.interims) >= 1 && len(col.acks) >= 1 &&
			len(col.problems) >= 2 && col.problems[len(col.problems)-1] == ""
	})
	if err := feed.Speaking(true, 1.8, "Sure. "+mixedLines[1].text); err != nil {
		t.Fatalf("Speaking(true): %v", err)
	}
	sendPCMChunks(t, feed, pcmForSeconds(3.0))
	waitFor(t, "held lines during speaking", func() bool {
		return h.runHas(meetingRec, func(r *hubRun) bool { return len(r.held) == 2 })
	})
	if err := feed.Speaking(false, 3.2, ""); err != nil {
		t.Fatalf("Speaking(false): %v", err)
	}
	waitFor(t, "non-echo line delivered", func() bool {
		return slices.Equal(col.lineTexts(), []string{mixedLines[0].text, mixedLines[2].text})
	})

	// Role update and Seek forward (creating an audio gap) work as on the WebSocket.
	if err := feed.Role(4.6, recordingwire.AttendanceNotes); err != nil {
		t.Fatalf("feed.Role: %v", err)
	}
	if err := feed.Seek(5.0); err != nil {
		t.Fatalf("feed.Seek: %v", err)
	}
	sendPCMChunks(t, feed, pcmForSeconds(0.5))

	// Reminder callback via guardCheck.
	h.guarded(time.Second, 0, false, nil)
	run.mu.Lock()
	run.speechTo = 0
	run.mu.Unlock()
	run.guardCheck(time.Now())
	waitFor(t, "reminder callback", func() bool {
		col.mu.Lock()
		defer col.mu.Unlock()
		return slices.Contains(col.reminders, reminderQuiet)
	})

	if err := feed.End(recordingwire.CaptureEndAtCursor); err != nil {
		t.Fatalf("feed.End: %v", err)
	}
	select {
	case <-feed.Done():
	default:
		t.Fatal("feed.Done() not closed after End returned")
	}

	// Verify echo marks in hub_segments.json and audio gap created by Seek.
	if got := h.hubEcho(meetingRec); !slices.Equal(got, []bool{false, true, false}) {
		t.Fatalf("hub echo marks = %v, want [false true false]", got)
	}
	held, err := writersOf(h.engine()).AudioHeld(meetingRec)
	if err != nil || len(held) < 2 {
		t.Fatalf("expected seek gap in held audio: %v %v", held, err)
	}

	// Complete upload removes recording from ActiveCaptures and triggers final pass + minutes.
	uDone := larkUpload(2, started, true, kbwire.RecordingSegment{Start: 0.5, End: 1.5, Text: "Caption fallback."})
	uDone.Duration = 5.5
	if put, err := cap.Put(ctx, meetingRec, uDone); err != nil || put.Status != recordingwire.RecordingStored {
		t.Fatalf("complete Capture.Put: %+v %v", put, err)
	}
	active, err = cap.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
	if err != nil || len(active) != 0 {
		t.Fatalf("expected no active captures after complete upload: %+v %v", active, err)
	}
	recTimings(h.s, map[string]time.Duration{"finalGapWait": 0}, nil)
	h.finalState(meetingRec, "final")
	if got := h.hubTexts(meetingRec); !slices.Equal(got, []string{"Final one.", "Final two."}) {
		t.Fatalf("final transcript = %q", got)
	}
	h.minutesFor(meetingRec, `{"title":"Architecture review","decisions":[{"text":"Ship the capture port","line":1}]}`)
	audioDir := filepath.Join(h.s.kbDir, recordingwire.KindRecording, meetingRec, "attachments", "audio")
	if _, err := os.Stat(audioDir); !os.IsNotExist(err) {
		t.Fatalf("expected audio cleaned up after minutes, stat err = %v", err)
	}
}

// Feed refusals, invalid calls, replacement, and safe Close from callbacks match the audio socket contract.
func TestCapturePortRefusalsAndReplacement(t *testing.T) {
	h := newHubFixture(t)
	cap := h.s.Capture()
	ctx := context.Background()
	started := time.Now().UTC().Add(-time.Minute)

	// Not found.
	if _, err := cap.OpenFeed(ctx, "99999999-9999-4999-8999-999999999999", recordingwire.CaptureCallbacks{}); !errors.Is(err, kbwire.ErrNotFound) {
		t.Fatalf("missing recording: %v, want ErrNotFound", err)
	}

	if _, err := cap.Put(ctx, meetingRec, larkUpload(1, started, false)); err != nil {
		t.Fatalf("Put: %v", err)
	}

	// Calling Audio before Start fails with bad_frame / ErrFeedNotStarted.
	colBad := &captureCollector{}
	fBad, err := cap.OpenFeed(ctx, meetingRec, colBad.callbacks())
	if err != nil {
		t.Fatalf("OpenFeed: %v", err)
	}
	if err := fBad.Audio(pcmForSeconds(0.1)); !errors.Is(err, recordingwire.ErrFeedNotStarted) {
		t.Fatalf("Audio before Start: %v, want ErrFeedNotStarted", err)
	}
	<-fBad.Done()
	colBad.mu.Lock()
	if len(colBad.errors) != 1 || colBad.errors[0].code != codeBadFrame || !colBad.errors[0].fatal {
		t.Fatalf("expected fatal bad_frame callback, got %+v", colBad.errors)
	}
	colBad.mu.Unlock()

	// Replacement: opening a second feed sends fatal "replaced" to the first, and Close inside OnError does not deadlock.
	col1 := &captureCollector{}
	var f1 recordingwire.CaptureFeed
	cb1 := col1.callbacks()
	origErr := cb1.OnError
	cb1.OnError = func(code string, fatal bool) {
		origErr(code, fatal)
		_ = f1.Close() // must not deadlock when invoked on the delivery goroutine
	}
	f1, err = cap.OpenFeed(ctx, meetingRec, cb1)
	if err != nil {
		t.Fatalf("OpenFeed 1: %v", err)
	}
	if err := f1.Start(nil); err != nil {
		t.Fatalf("Start 1: %v", err)
	}
	if err := f1.Start(nil); !errors.Is(err, recordingwire.ErrFeedStarted) {
		t.Fatalf("second Start: %v, want ErrFeedStarted", err)
	}

	col2 := &captureCollector{}
	f2, err := cap.OpenFeed(ctx, meetingRec, col2.callbacks())
	if err != nil {
		t.Fatalf("OpenFeed 2: %v", err)
	}
	<-f1.Done()
	col1.mu.Lock()
	if len(col1.errors) != 1 || col1.errors[0].code != codeReplaced || !col1.errors[0].fatal {
		t.Fatalf("replaced error callbacks: %+v", col1.errors)
	}
	col1.mu.Unlock()

	if err := f2.Start(nil); err != nil {
		t.Fatalf("Start 2: %v", err)
	}
	if err := f2.Close(); err != nil {
		t.Fatalf("Close 2: %v", err)
	}
	<-f2.Done()
	if h.s.hubRunOf(meetingRec).socketOpen() {
		t.Fatal("expected run socketOpen() false after Close")
	}
}

// When hub transcription is not ready, Capture.Put falls back to device mode with TranscriptionUnavailable,
// OpenFeed is refused with ErrNotHub, and completing with subtitles still generates minutes.
func TestCapturePortDeviceFallback(t *testing.T) {
	h := newHubFixture(t)
	h.tr.set(func(f *fakeTranscriber) { f.infoErr = errDial })
	h.s.transcriptionReadinessChanged()

	cap := h.s.Capture()
	ctx := context.Background()
	started := time.Now().UTC().Add(-time.Minute)

	put, err := cap.Put(ctx, meetingRec, larkUpload(1, started, false,
		kbwire.RecordingSegment{Start: 1, End: 4, Text: "Device caption line one."}))
	if err != nil {
		t.Fatalf("Capture.Put fallback: %v", err)
	}
	if put.Status != recordingwire.RecordingStored || put.Transcription != recordingwire.TranscriptionDevice ||
		put.TranscriptionProblem != recordingwire.TranscriptionUnavailable {
		t.Fatalf("expected device fallback, got %+v", put)
	}

	_, err = cap.OpenFeed(ctx, meetingRec, recordingwire.CaptureCallbacks{})
	var feedErr *recordingwire.CaptureFeedError
	if !errors.Is(err, recordingwire.ErrNotHub) || !errors.As(err, &feedErr) || feedErr.Code != codeNotHub {
		t.Fatalf("OpenFeed on device fallback: got %v, want ErrNotHub (%s)", err, codeNotHub)
	}

	uDone := larkUpload(2, started, true,
		kbwire.RecordingSegment{Start: 1, End: 4, Text: "Device caption line one."},
		kbwire.RecordingSegment{Start: 5, End: 8, Text: "Device caption line two."})
	if put, err := cap.Put(ctx, meetingRec, uDone); err != nil || put.Status != recordingwire.RecordingStored {
		t.Fatalf("complete fallback Put: %+v %v", put, err)
	}
	h.minutesFor(meetingRec, `{"title":"Fallback sync","decisions":[{"text":"Use captions","line":1}]}`)
	rec := h.stored(meetingRec)
	if rec.MinutesState != recordingwire.MinutesReady || rec.Device != recordingwire.DeviceLark {
		t.Fatalf("expected ready minutes on device fallback: %+v", rec)
	}
}

// Capture.Stop reuses meeting_stop.go: tells an active feed via OnStop, forces hub end after stopGrace if
// ignored, and ends immediately when no feed is attached.
func TestCapturePortStop(t *testing.T) {
	h := newHubFixture(t)
	h.tr.set(func(f *fakeTranscriber) { f.live = jobScript{lines: mixedLines[:1]} })
	cap := h.s.Capture()
	ctx := context.Background()
	started := time.Now().UTC().Add(-time.Minute)

	// 1) Active feed obeys OnStop.
	if _, err := cap.Put(ctx, meetingRec, larkUpload(1, started, false)); err != nil {
		t.Fatalf("Put 1: %v", err)
	}
	stopCh := make(chan struct{}, 1)
	col := &captureCollector{}
	cb := col.callbacks()
	cb.OnStop = func() {
		col.mu.Lock()
		col.stops++
		col.mu.Unlock()
		select {
		case stopCh <- struct{}{}:
		default:
		}
	}
	feed, err := cap.OpenFeed(ctx, meetingRec, cb)
	if err != nil {
		t.Fatalf("OpenFeed: %v", err)
	}
	if err := feed.Start(nil); err != nil {
		t.Fatalf("Start: %v", err)
	}
	sendPCMChunks(t, feed, pcmForSeconds(1.6))
	waitFor(t, "live line before stop", func() bool { return len(col.lineTexts()) == 1 })

	state, err := cap.Stop(ctx, meetingRec)
	if err != nil || state != recordingwire.CaptureStopStopping {
		t.Fatalf("Capture.Stop with active feed: state=%q err=%v", state, err)
	}
	select {
	case <-stopCh:
	case <-time.After(2 * time.Second):
		t.Fatal("OnStop callback not delivered")
	}
	if err := feed.End(recordingwire.CaptureEndAtCursor); err != nil {
		t.Fatalf("feed.End after stop: %v", err)
	}
	if put, err := cap.Put(ctx, meetingRec, larkUpload(2, started, true)); err != nil || put.Stopped {
		t.Fatalf("complete Put after graceful stop: %+v %v", put, err)
	}
	if state, err := cap.Stop(ctx, meetingRec); err != nil || state != recordingwire.CaptureStopEnded {
		t.Fatalf("Capture.Stop again: state=%q err=%v", state, err)
	}

	// 2) Active feed ignores OnStop -> hub ends it after stopGrace.
	recTimings(h.s, map[string]time.Duration{"stopGrace": 150 * time.Millisecond}, nil)
	if _, err := cap.Put(ctx, meetingOther, larkUpload(1, started, false)); err != nil {
		t.Fatalf("Put 2: %v", err)
	}
	col2 := &captureCollector{}
	feed2, err := cap.OpenFeed(ctx, meetingOther, col2.callbacks())
	if err != nil {
		t.Fatalf("OpenFeed 2: %v", err)
	}
	if err := feed2.Start(nil); err != nil {
		t.Fatalf("Start 2: %v", err)
	}
	sendPCMChunks(t, feed2, pcmForSeconds(2.0))
	waitFor(t, "live job started", func() bool { return len(h.tr.jobsOf(extwire.TranscriptionLive)) >= 2 })

	if state, err := cap.Stop(ctx, meetingOther); err != nil || state != recordingwire.CaptureStopStopping {
		t.Fatalf("Capture.Stop ignored feed: state=%q err=%v", state, err)
	}
	<-feed2.Done()
	col2.mu.Lock()
	gotStops := col2.stops
	gotErrs := slices.Clone(col2.errors)
	col2.mu.Unlock()
	if gotStops != 1 || len(gotErrs) != 1 || gotErrs[0].code != codeRecordingStopped || !gotErrs[0].fatal {
		t.Fatalf("expected stop + fatal recording_stopped, got stops=%d errs=%+v", gotStops, gotErrs)
	}
	if _, err := cap.OpenFeed(ctx, meetingOther, recordingwire.CaptureCallbacks{}); !errors.Is(err, recordingwire.ErrRecordingStopped) {
		t.Fatalf("OpenFeed after hub stop: %v, want ErrRecordingStopped", err)
	}

	// 3) No active feed -> hub ends immediately.
	third := "55555555-5555-4555-8555-555555555555"
	if _, err := cap.Put(ctx, third, larkUpload(1, started, false)); err != nil {
		t.Fatalf("Put 3: %v", err)
	}
	if state, err := cap.Stop(ctx, third); err != nil || state != recordingwire.CaptureStopEnded {
		t.Fatalf("Capture.Stop without feed: state=%q err=%v", state, err)
	}
	if rec := h.stored(third); !rec.Complete || !rec.Stopped() {
		t.Fatalf("third recording not stopped: %+v", rec)
	}
	if active, err := cap.ActiveCaptures(ctx, recordingwire.CaptureKindLark); err != nil || len(active) != 0 {
		t.Fatalf("expected no active captures left: %+v %v", active, err)
	}
}

func TestCaptureCardPersistenceLiveSnapshotAndMinutesPushSuppression(t *testing.T) {
	h := newHubFixture(t)
	ctx := context.Background()
	cap := h.s.Capture()

	started := time.Now().UTC().Add(-3 * time.Minute).Truncate(time.Second)
	u := larkUpload(1, started, false)
	u.Transcription = recordingwire.TranscriptionDevice
	u.SetRoom(recordingwire.AttendanceListener)
	if _, err := cap.Put(ctx, meetingRec, u); err != nil {
		t.Fatalf("Put 1: %v", err)
	}

	// Persist card message and chat IDs, then verify subsequent uploads without them preserve them.
	if err := cap.UpdateCaptureCard(ctx, meetingRec, "om_card_1", "oc_owner_1"); err != nil {
		t.Fatalf("UpdateCaptureCard: %v", err)
	}
	u2 := larkUpload(2, started, false)
	u2.Transcription = recordingwire.TranscriptionDevice
	u2.SetRoom(recordingwire.AttendanceListener)
	if _, err := cap.Put(ctx, meetingRec, u2); err != nil {
		t.Fatalf("Put 2: %v", err)
	}

	actives, err := cap.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
	if err != nil || len(actives) != 1 || actives[0].Capture.CardMessageID != "om_card_1" || actives[0].Capture.CardChatID != "oc_owner_1" {
		t.Fatalf("ActiveCaptures did not preserve card IDs: %+v %v", actives, err)
	}

	// AppendLive adds device-mode captions into live.json, and LiveSnapshot returns topics/highlights/artifacts/card ID.
	nextPos, err := cap.AppendLive(ctx, meetingRec, 0, []recordingwire.LiveSegment{
		{Start: 1, End: 4, Text: "Alice: We ship the beta on Friday."},
	})
	if err != nil || nextPos != 1 {
		t.Fatalf("AppendLive = (%d, %v), want (1, nil)", nextPos, err)
	}
	if _, err := writersOf(h.engine()).TopicsSet(meetingRec, []recordingwire.LiveTopic{
		{Title: "Beta launch", State: recordingwire.TopicCurrent, Note: "Friday target"},
	}, started.Add(time.Minute)); err != nil {
		t.Fatalf("TopicsSet: %v", err)
	}
	if _, _, err := cap.UpsertArtifact(ctx, meetingRec, recordingwire.ArtifactUpsert{
		ID:     "share:sh1",
		Kind:   recordingwire.ArtifactDoc,
		Source: recordingwire.ArtifactSourceMagicShare,
		Title:  "Launch Checklist",
		URL:    "https://docs.example.test/docx/launch",
		Sharer: "Alice",
	}); err != nil {
		t.Fatalf("UpsertArtifact: %v", err)
	}

	snap, err := cap.LiveSnapshot(ctx, meetingRec)
	if err != nil {
		t.Fatalf("LiveSnapshot: %v", err)
	}
	if snap.CardMessageID != "om_card_1" || snap.LiveLinesCount != 1 || len(snap.Topics) != 1 || len(snap.Artifacts) != 1 {
		t.Fatalf("unexpected LiveSnapshot: %+v", snap)
	}

	// Verify minutesWritten routes Lark meeting-bot recordings through the registered Capture minutes handler,
	// suppresses generic ChannelsPushed (Feishu push), and keeps Notify + non-Feishu ChannelPushTo.
	var deliveredRec recordingwire.Recording
	var deliveredMin recordingwire.Minutes
	cap.RegisterMinutesHandler(recordingwire.CaptureKindLark, func(_ context.Context, r recordingwire.Recording, m recordingwire.Minutes) bool {
		deliveredRec = r
		deliveredMin = m
		return true
	})

	larkRec := recordingwire.Recording{
		ID:     recordingwire.ID(meetingRec),
		Device: recordingwire.DeviceLark,
		Title:  "Weekly Sync",
		Conv: &recordingwire.Meeting{
			Capture: &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, CardMessageID: "om_card_1"},
		},
	}
	mins := recordingwire.Minutes{Version: 1, Title: "Weekly Sync"}
	h.s.minutesWritten(ctx, larkRec, mins)

	if deliveredRec.ID != larkRec.ID || deliveredMin.Version != 1 {
		t.Fatalf("Capture minutes handler not invoked for Lark recording: rec=%+v min=%+v", deliveredRec, deliveredMin)
	}
	waitFor(t, "non-Feishu plugin channel push called", func() bool {
		h.s.mu.Lock()
		defer h.s.mu.Unlock()
		return h.s.channelPushToCnt == 1
	})
	h.s.mu.Lock()
	gotChannelsPushed := h.s.channelsPushedCnt
	h.s.mu.Unlock()
	if gotChannelsPushed != 0 {
		t.Fatalf("ChannelsPushed called %d times for Lark recording, want 0 (must not send legacy Feishu card)", gotChannelsPushed)
	}

	// Phone recordings must still use ChannelsPushed and never call the Lark capture minutes handler.
	deliveredRec = recordingwire.Recording{}
	h.s.minutesWritten(ctx, recordingwire.Recording{ID: recordingwire.ID(meetingOther), Device: "phone", Title: "In-person"}, mins)
	if deliveredRec.ID != "" {
		t.Fatalf("Capture minutes handler should not be called for phone recordings: %+v", deliveredRec)
	}
	h.s.mu.Lock()
	gotChannelsPushed = h.s.channelsPushedCnt
	h.s.mu.Unlock()
	if gotChannelsPushed != 1 {
		t.Fatalf("ChannelsPushed called %d times for phone recording, want 1", gotChannelsPushed)
	}
}

// A capture keeps whom its meeting was recorded for once it is said, and never another: a later upload without it
// keeps it, and one that says another owner changes nothing. The recordings going on and the live snapshot read it.
func TestCaptureKeepsWhomItsMeetingIsForOnce(t *testing.T) {
	h := newHubFixture(t)
	ctx := context.Background()
	cap := h.s.Capture()
	started := time.Now().UTC().Add(-3 * time.Minute).Truncate(time.Second)

	owner := func() (recordingwire.CaptureOwnerID, recordingwire.CaptureOwnerID) {
		t.Helper()
		actives, err := cap.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
		if err != nil || len(actives) != 1 {
			t.Fatalf("ActiveCaptures = %+v, %v", actives, err)
		}
		snap, err := cap.LiveSnapshot(ctx, meetingRec)
		if err != nil {
			t.Fatal(err)
		}
		return actives[0].Capture.Owner, snap.Owner
	}
	put := func(rev int64, who recordingwire.CaptureOwnerID) {
		t.Helper()
		u := larkUpload(rev, started, false)
		u.Capture.Owner = who
		if _, err := cap.Put(ctx, meetingRec, u); err != nil {
			t.Fatalf("Put %d: %v", rev, err)
		}
	}

	put(1, "") // a pick not let in for good yet: not known
	if a, s := owner(); a != "" || s != "" {
		t.Fatalf("before it is said: %q, %q", a, s)
	}
	put(2, " ou_alice ")
	for i, who := range []recordingwire.CaptureOwnerID{"", "ou_bob"} {
		put(int64(3+i), who)
		if a, s := owner(); a != "ou_alice" || s != "ou_alice" {
			t.Fatalf("after an upload saying %q: %q, %q; want ou_alice kept", who, a, s)
		}
	}
	// An upload's answer says whom the recording is for, as kept (the meeting bot's session takes it from there), and a
	// document its room reads is read for that owner.
	u := larkUpload(5, started, false)
	u.Capture.Owner = "ou_bob"
	got, err := cap.Put(ctx, meetingRec, u)
	if err != nil || got.Meeting == nil || got.Meeting.Capture == nil || got.Meeting.Capture.Owner != "ou_alice" {
		t.Fatalf("an upload's answer = %+v, %v; want its meeting's capture keeping ou_alice", got.Meeting, err)
	}
	var reads []recordingwire.CaptureDocRead
	cap.RegisterDocReader(recordingwire.CaptureKindLark, func(_ context.Context, in recordingwire.CaptureDocRead) (recordingwire.CaptureDoc, bool, error) {
		reads = append(reads, in)
		return recordingwire.CaptureDoc{URL: in.URL, Content: "body"}, true, nil
	})
	h.s.RoomToolCall(ctx, meetingRec, toolMeetingReadDoc, json.RawMessage(`{"url":"https://docs.example.com/docx/doc1"}`))
	if len(reads) != 1 || reads[0].Owner != "ou_alice" || string(reads[0].RecordingID) != meetingRec {
		t.Fatalf("the room's document was read as %+v, want for recording %s and ou_alice", reads, meetingRec)
	}
}

func TestCaptureFeedSpeakingOffSuppliesFinalTextForEchoAndTimeline(t *testing.T) {
	h := newHubFixture(t)
	h.tr.set(func(f *fakeTranscriber) {
		f.live = jobScript{lines: mixedLines, interim: true}
	})
	cap := h.s.Capture()
	ctx := t.Context()

	started := time.Now().Add(-30 * time.Second).UTC().Truncate(time.Second)
	u := larkUpload(1, started, false)
	if put, err := cap.Put(ctx, meetingRec, u); err != nil || put.Status != recordingwire.RecordingStored {
		t.Fatalf("Put: %+v %v", put, err)
	}

	col := &captureCollector{}
	feed, err := cap.OpenFeed(ctx, meetingRec, col.callbacks())
	if err != nil {
		t.Fatalf("OpenFeed: %v", err)
	}
	defer feed.Close()

	if err := feed.Start(&recordingwire.Timeline{Roles: []recordingwire.TimelineRole{{At: 0, Attendance: recordingwire.AttendanceParticipant}}}); err != nil {
		t.Fatalf("feed.Start: %v", err)
	}
	waitFor(t, "ready", func() bool {
		col.mu.Lock()
		defer col.mu.Unlock()
		return len(col.ready) == 1
	})

	// Stream first line, then open Speaking with empty text (streaming voice start) and supply full text on Speaking(false).
	sendPCMChunks(t, feed, pcmForSeconds(1.6))
	waitFor(t, "first line", func() bool {
		col.mu.Lock()
		defer col.mu.Unlock()
		return len(col.lines) == 1
	})
	if err := feed.Speaking(true, 1.8, ""); err != nil {
		t.Fatalf("Speaking(true): %v", err)
	}
	sendPCMChunks(t, feed, pcmForSeconds(3.0))
	waitFor(t, "held lines during speaking", func() bool {
		return h.runHas(meetingRec, func(r *hubRun) bool { return len(r.held) == 2 })
	})
	finalSpoken := "Sure. " + mixedLines[1].text
	if err := feed.Speaking(false, 3.2, finalSpoken); err != nil {
		t.Fatalf("Speaking(false): %v", err)
	}
	waitFor(t, "echo suppressed using final text supplied on Speaking(false)", func() bool {
		return slices.Equal(col.lineTexts(), []string{mixedLines[0].text, mixedLines[2].text})
	})

	m, _, err := writersOf(h.engine()).MeetingRead(meetingRec)
	if err != nil {
		t.Fatalf("MeetingRead: %v", err)
	}
	if m.Transcription == nil || m.Transcription.Timeline == nil || len(m.Transcription.Timeline.Speaking) != 1 {
		t.Fatalf("expected 1 spoken span in timeline, got %+v", m.Transcription)
	}
	gotSpan := m.Transcription.Timeline.Speaking[0]
	if gotSpan.Text != finalSpoken || gotSpan.Start != 1.8 || gotSpan.End != 3.2 {
		t.Fatalf("spoken span = %+v, want Start=1.8 End=3.2 Text=%q", gotSpan, finalSpoken)
	}
}

// A feed replaced while it is still attached takes its speak state and its caption with it (#37739): its own detach
// comes after the replacement and finds another feed, so it cannot clear them. The live view's room part is told
// once when the replaced feed had said whether it can speak, and not at all when it had not; a same feed attached
// again keeps its state, and the replaced feed's late detach leaves the new feed's alone.
func TestCaptureReplacedFeedLeavesNoSpeakState(t *testing.T) {
	ctx := context.Background()
	// roomEvents counts the room events a feed's speak state sends, which carry no revisions (the batched events of
	// meetingLiveFlush, which a stored change of meeting.json may send at any time, all do).
	roomEvents := func(h *hubFixture) int {
		n := 0
		for _, ev := range h.f.liveEventsOf(meetingRec) {
			if _, batched := ev["revs"]; batched {
				continue
			}
			if changed, _ := ev["changed"].([]any); slices.Contains(changed, any(recordingwire.PartRoom)) {
				n++
			}
		}
		return n
	}
	// open puts the recording in hub mode (once) and opens a started feed: the feed and its peer on the run.
	open := func(h *hubFixture) (recordingwire.CaptureFeed, audioPeer) {
		t.Helper()
		cap := h.s.Capture()
		if h.s.hubRunOf(meetingRec) == nil {
			if _, err := cap.Put(ctx, meetingRec, larkUpload(1, time.Now().UTC().Add(-time.Minute), false)); err != nil {
				t.Fatalf("Put: %v", err)
			}
		}
		f, err := cap.OpenFeed(ctx, meetingRec, (&captureCollector{}).callbacks())
		if err != nil {
			t.Fatalf("OpenFeed: %v", err)
		}
		t.Cleanup(func() { _ = f.Close() })
		if err := f.Start(nil); err != nil {
			t.Fatalf("Start: %v", err)
		}
		r := h.s.hubRunOf(meetingRec)
		r.mu.Lock()
		defer r.mu.Unlock()
		return f, r.phone
	}
	state := func(h *hubFixture) (canSpeak bool, why recordingwire.SpeakUnavailable, interim bool) {
		r := h.s.hubRunOf(meetingRec)
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.canSpeak, r.speakWhy, r.interim != nil
	}

	t.Run("speaking feed", func(t *testing.T) {
		h := newHubFixture(t)
		f1, p1 := open(h)
		f1.SetCanSpeak(true)
		r := h.s.hubRunOf(meetingRec)
		r.mu.Lock()
		r.interimLocked(0.5, "a caption of the first feed")
		r.mu.Unlock()

		before := roomEvents(h)
		if code := r.attach(p1); code != "" { // the same feed again: nothing of it goes
			t.Fatalf("attach the same feed: %q", code)
		}
		if can, _, interim := state(h); !can || !interim || roomEvents(h) != before {
			t.Fatalf("the same feed attached again: can speak %v, caption %v, room events %d → %d", can, interim, before, roomEvents(h))
		}

		f2, p2 := open(h)
		if can, why := r.speakState(); can || why != "" {
			t.Fatalf("after the replacement the run says can speak %v (%q)", can, why)
		}
		if can, why, interim := state(h); can || why != "" || interim {
			t.Fatalf("after the replacement: can speak %v, why %q, caption %v", can, why, interim)
		}
		if got := roomEvents(h); got != before+1 {
			t.Fatalf("room events %d → %d, want one for the replaced feed's speak state", before, got)
		}

		f2.SetSpeakUnavailable(recordingwire.SpeakVoiceOutdated)
		r.detach(p1, false) // the replaced feed's late detach
		if can, why := r.speakState(); can || why != recordingwire.SpeakVoiceOutdated {
			t.Fatalf("the new feed's state after the old one's detach: %v %q", can, why)
		}
		if r.phone != p2 {
			t.Fatal("the old feed's detach took the new feed off the run")
		}
	})

	t.Run("refused feed", func(t *testing.T) {
		h := newHubFixture(t)
		f1, _ := open(h)
		f1.SetSpeakUnavailable(recordingwire.SpeakRealtimeRefused)
		if !h.runHas(meetingRec, func(r *hubRun) bool { return r.fallback }) {
			t.Fatal("a refused feed starts the fallback")
		}
		before := roomEvents(h)
		open(h)
		if got := roomEvents(h); got != before+1 {
			t.Fatalf("room events %d → %d, want one for the replaced feed's refusal", before, got)
		}
		if can, why := h.s.hubRunOf(meetingRec).speakState(); can || why != "" {
			t.Fatalf("the new feed inherits the refusal: %v %q", can, why)
		}
		// The hub's sentences end the fallback; the next check must not start it again for a refusal that went.
		r := h.s.hubRunOf(meetingRec)
		r.mu.Lock()
		r.setFallbackLocked(false)
		r.fallbackCheckLocked(time.Now())
		fallback := r.fallback
		r.mu.Unlock()
		if fallback {
			t.Fatal("the replaced feed's refusal started the fallback on the new feed")
		}
	})

	t.Run("feed that said nothing", func(t *testing.T) {
		h := newHubFixture(t)
		open(h)
		before := roomEvents(h)
		open(h)
		if got := roomEvents(h); got != before {
			t.Fatalf("room events %d → %d, want none: the replaced feed had no speak state", before, got)
		}
	})
}
