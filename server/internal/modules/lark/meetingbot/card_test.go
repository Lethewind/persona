package meetingbot

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func (f *fakeFeishuServer) sentCardsSnapshot() []sentCardCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]sentCardCall, len(f.sentCards))
	copy(out, f.sentCards)
	return out
}

func (f *fakeFeishuServer) updatedCardsSnapshot() []updatedCardCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]updatedCardCall, len(f.updatedCards))
	copy(out, f.updatedCards)
	return out
}

func TestLiveCardSendOnJoinThrottledUpdatesAndFinalTransform(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	fs := newFakeFeishuServer(t)
	fs.joinMeetingID = "7000111222333"
	fs.meetingTopic = "Roadmap Alignment"
	fs.eventPages = []map[string]any{
		{
			"code": 0,
			"data": map[string]any{
				"has_more":   false,
				"page_token": "tok_1",
				"events": []any{
					map[string]any{
						"event_type": "transcript_received",
						"transcript_received_items": []any{
							map[string]any{
								"sentence_id":   "s1",
								"speaker":       map[string]any{"id": map[string]any{"open_id": "ou_bob"}, "user_name": "Bob"},
								"text":          "Let's ship phase two next Tuesday.",
								"start_time_ms": 1000,
								"end_time_ms":   4000,
							},
						},
					},
					map[string]any{
						"event_type": "magic_share_started",
						"magic_share_started_items": []any{
							map[string]any{
								"share_id":   "sh_1",
								"start_time": 2000,
								"sharer":     map[string]any{"id": map[string]any{"open_id": "ou_owner"}, "user_name": "Alex"},
								"share_doc": map[string]any{
									"title":      "Q4 Roadmap",
									"url":        "https://docs.example.test/docx/roadmap",
									"obj_type":   "docx",
									"file_token": "doxcnRoadmap",
								},
							},
						},
					},
				},
			},
		},
	}

	capPort := newFakeCapturePort(false)
	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}

	var decorateCalls atomic.Int32
	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      fs.client(),
		ownerOpenID: "ou_owner",
		ownerChatID: "oc_owner_dm",
		botOpenID:   "ou_bot_self",
		enabled:     true,
		cap:         capPort,
		lang:        i18n.En,
		loc:         time.UTC,
		webBase:     "https://hub.example.test",
		decorateCard: func(_ context.Context, cardJSON string) string {
			decorateCalls.Add(1)
			return strings.ReplaceAll(cardJSON, "/kb/recordings/", "/kb/recordings/view-")
		},
	}
	svc := NewService(host)
	svc.SetClock(getNow)
	svc.SetIntervals(15*time.Millisecond, 200*time.Millisecond)
	svc.SetCardInterval(40 * time.Millisecond)

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		MeetingNo:     "123456789",
		Topic:         "Roadmap Alignment",
		InviterOpenID: "ou_owner",
		InviterName:   "Alex",
	})

	recID := RecordingID("7000111222333")

	// 1. Live card sent immediately on join, strictly to owner open_id, and persisted in capture state.
	waitUntil(t, "live card sent on join", func() bool {
		return len(fs.sentCardsSnapshot()) == 1
	})

	sent := fs.sentCardsSnapshot()[0]
	if sent.ReceiveIDType != "open_id" || sent.ReceiveID != "ou_owner" || sent.MsgType != "interactive" {
		t.Fatalf("unexpected send target: %+v", sent)
	}
	if sent.UUID != cardUUID(recID) {
		t.Fatalf("send uuid = %q, want %q", sent.UUID, cardUUID(recID))
	}
	if !strings.Contains(sent.Content, "Roadmap Alignment") || !strings.Contains(sent.Content, "Recording") {
		t.Fatalf("initial card content missing title/state:\n%s", sent.Content)
	}

	capPort.mu.Lock()
	persistedID := capPort.cardIDs[recID]
	capPort.mu.Unlock()
	if string(persistedID) != sent.MessageID {
		t.Fatalf("persisted card_message_id = %q, want %q", persistedID, sent.MessageID)
	}

	// Verify device-mode captions were appended to live.json so the existing live-notes pipeline runs.
	waitUntil(t, "device-mode caption appended to live log", func() bool {
		capPort.mu.Lock()
		defer capPort.mu.Unlock()
		return len(capPort.liveSegs[recID]) == 1
	})

	// 2. Simulate the existing live-notes pipeline populating topics + highlights, and advance clock.
	capPort.mu.Lock()
	capPort.liveTopics[recID] = []recordingwire.LiveTopic{
		{Title: "Phase 2 launch", State: recordingwire.TopicCurrent, Note: "Targeting Tuesday"},
	}
	capPort.liveHighlights[recID] = []recordingwire.LiveHighlight{
		{Text: "Ship phase two next Tuesday.", At: 1, End: 4},
	}
	capPort.mu.Unlock()

	nowMu.Lock()
	curNow = curNow.Add(5 * time.Minute)
	nowMu.Unlock()

	// Wait for in-place update carrying live notes, attendees, elapsed time, and shared doc link.
	waitUntil(t, "throttled live card update with notes and shared doc", func() bool {
		upds := fs.updatedCardsSnapshot()
		if len(upds) == 0 {
			return false
		}
		last := upds[len(upds)-1]
		return last.MessageID == sent.MessageID &&
			strings.Contains(last.Content, "Phase 2 launch") &&
			strings.Contains(last.Content, "Ship phase two next Tuesday.") &&
			strings.Contains(last.Content, "Q4 Roadmap") &&
			strings.Contains(last.Content, "5m")
	})

	// Ensure no duplicate cards were ever sent (only 1 SendUser call total).
	if n := len(fs.sentCardsSnapshot()); n != 1 {
		t.Fatalf("sent %d cards, want exactly 1 (in-place updates only)", n)
	}

	// Ensure unchanged content does not emit redundant PATCH calls or re-mint view-link tokens.
	countAfterUpdate := len(fs.updatedCardsSnapshot())
	decorationsBefore := decorateCalls.Load()
	sess := svc.findSession("7000111222333", "")
	if sess == nil {
		t.Fatal("active session missing before no-op sync check")
	}
	for range 2 {
		if _, err := sess.syncLiveCard(ctx, larkmeetingwire.MeetingCardRecording); err != nil {
			t.Fatalf("no-op syncLiveCard: %v", err)
		}
	}
	if afterIdle := len(fs.updatedCardsSnapshot()); afterIdle != countAfterUpdate {
		t.Fatalf("expected no updates while content unchanged; count rose from %d to %d", countAfterUpdate, afterIdle)
	}
	if got := decorateCalls.Load(); got != decorationsBefore {
		t.Fatalf("unchanged card re-ran DecorateOwnerCard (%d -> %d)", decorationsBefore, got)
	}

	// 3. End the meeting -> same card transitions to transcribing state.
	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: "7000111222333"})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}
	upds := fs.updatedCardsSnapshot()
	lastBeforeMinutes := upds[len(upds)-1]
	if lastBeforeMinutes.MessageID != sent.MessageID || !strings.Contains(lastBeforeMinutes.Content, "Transcribing") {
		t.Fatalf("expected transcribing update on same card %q, got %+v", sent.MessageID, lastBeforeMinutes)
	}

	// 4. Final minutes arrive -> same card transforms into final minutes card with conclusions, actions, references, and decorated deep link.
	endAt := getNow()
	rec := recordingwire.Recording{
		ID:        recordingwire.ID(recID),
		Device:    recordingwire.DeviceLark,
		Title:     "Roadmap Alignment",
		StartedAt: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC),
		EndedAt:   &endAt,
		Duration:  300,
		Conv: &recordingwire.Meeting{
			Capture: &recordingwire.MeetingCapture{
				Kind:          recordingwire.CaptureKindLark,
				CardMessageID: persistedID,
				CardChatID:    "oc_owner_dm",
				Owner:         "ou_owner",
			},
		},
	}
	mins := recordingwire.Minutes{
		Version:   1,
		Title:     "Roadmap Alignment",
		Start:     rec.StartedAt,
		End:       endAt,
		Attendees: []string{"Alex", "Bob"},
		Overview: &recordingwire.MinutesOverview{
			Headline: "Team aligned on Tuesday launch for phase two.",
			Conclusions: []recordingwire.MinutesConclusion{
				{Text: "Ship phase two on Tuesday."},
			},
		},
		Actions: []recordingwire.MinutesAction{
			{ID: "a1", Who: "Bob", What: "Finalize release notes", By: "Monday"},
		},
		References: []recordingwire.MinutesReference{
			{N: 1, Kind: recordingwire.ArtifactDoc, Title: "Q4 Roadmap", URL: "https://docs.example.test/docx/roadmap", Sharer: "Alex", Cited: true},
		},
	}

	if handled := svc.OnMinutesReady(ctx, rec, mins); !handled {
		t.Fatal("OnMinutesReady returned false for Lark meeting recording")
	}

	upds = fs.updatedCardsSnapshot()
	finalUpd := upds[len(upds)-1]
	if finalUpd.MessageID != sent.MessageID {
		t.Fatalf("final update targeted %q, want original card %q", finalUpd.MessageID, sent.MessageID)
	}
	for _, want := range []string{
		"Minutes",
		"Team aligned on Tuesday launch for phase two.",
		"Ship phase two on Tuesday.",
		"Finalize release notes",
		"Q4 Roadmap",
		"Open full minutes",
		"/kb/recordings/view-" + recID, // proves DecorateOwnerCard ran
	} {
		if !strings.Contains(finalUpd.Content, want) {
			t.Errorf("final minutes card missing %q:\n%s", want, finalUpd.Content)
		}
	}
	if len(fs.sentCardsSnapshot()) != 1 {
		t.Fatalf("expected still 1 card sent total, got %d", len(fs.sentCardsSnapshot()))
	}

	// Non-Lark recording returns false so phone/computer recordings keep their existing push behavior.
	if svc.OnMinutesReady(ctx, recordingwire.Recording{ID: "44444444-4444-4444-8444-444444444444", Device: "phone"}, mins) {
		t.Fatal("OnMinutesReady must return false for non-Lark recordings")
	}
}

func TestLiveCardRestartRecoveryReusesPersistedCardID(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	fs := newFakeFeishuServer(t)
	fs.joinMeetingID = "7000555666777"
	fs.meetingTopic = "Incident Review"
	fs.meetingStatus = int(larkmeetingwire.MeetingStatusInProgress)

	recID := RecordingID("7000555666777")
	capPort := newFakeCapturePort(false)
	capPort.cardIDs[recID] = "om_persisted_before_restart"
	capPort.cardChatIDs[recID] = "oc_owner_dm"
	capPort.actives[recID] = recordingwire.ActiveCapture{
		ID:            recordingwire.ID(recID),
		Revision:      3,
		StartedAt:     time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC),
		Title:         "Incident Review",
		Device:        recordingwire.DeviceLark,
		Transcription: recordingwire.TranscriptionDevice,
		Attendance:    recordingwire.AttendanceListener,
		Capture: recordingwire.MeetingCapture{
			Kind:          recordingwire.CaptureKindLark,
			MeetingID:     "7000555666777",
			MeetingNo:     "555666777",
			BotOpenID:     "ou_bot_self",
			PageToken:     "tok_prev",
			CardMessageID: "om_persisted_before_restart",
			CardChatID:    "oc_owner_dm",
			Owner:         "ou_owner",
		},
	}

	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      fs.client(),
		ownerOpenID: "ou_owner",
		ownerChatID: "oc_owner_dm",
		botOpenID:   "ou_bot_self",
		enabled:     true,
		cap:         capPort,
		lang:        i18n.ZhHans,
		loc:         time.UTC,
		webBase:     "https://hub.example.test",
	}

	svc := NewService(host)
	svc.SetClock(func() time.Time { return time.Date(2026, 12, 7, 9, 5, 0, 0, time.UTC) })
	svc.SetIntervals(15*time.Millisecond, 200*time.Millisecond)
	svc.SetCardInterval(40 * time.Millisecond)
	svc.Start(ctx)

	// Must update the persisted card ID in place rather than sending a second card.
	waitUntil(t, "recovered session updates persisted card", func() bool {
		return len(fs.updatedCardsSnapshot()) >= 1
	})

	if n := len(fs.sentCardsSnapshot()); n != 0 {
		t.Fatalf("restart recovery sent %d new cards, want 0", n)
	}
	upd := fs.updatedCardsSnapshot()[0]
	if upd.MessageID != "om_persisted_before_restart" {
		t.Fatalf("recovery updated %q, want om_persisted_before_restart", upd.MessageID)
	}
	if !strings.Contains(upd.Content, "录制中") || !strings.Contains(upd.Content, "Incident Review") { // i18n-ignore: verifying localized zh-Hans meeting card copy
		t.Fatalf("expected zh-Hans recovered card, got:\n%s", upd.Content)
	}

	// Simulate another restart right after the meeting ended: a brand-new Service with no in-memory session
	// receives OnMinutesReady and must still update om_persisted_before_restart in place.
	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: "7000555666777"})
	_ = svc.Wait(ctx)

	restarted := NewService(host)
	handled := restarted.OnMinutesReady(ctx, recordingwire.Recording{
		ID:        recordingwire.ID(recID),
		Device:    recordingwire.DeviceLark,
		Title:     "Incident Review",
		StartedAt: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC),
		Duration:  600,
		Conv: &recordingwire.Meeting{
			Capture: &recordingwire.MeetingCapture{
				Kind:          recordingwire.CaptureKindLark,
				CardMessageID: "om_persisted_before_restart",
				CardChatID:    "oc_owner_dm",
				Owner:         "ou_owner",
			},
		},
	}, recordingwire.Minutes{
		Version:   1,
		Title:     "Incident Review",
		Decisions: []recordingwire.MinutesPoint{{Text: "Add automated circuit breaker"}},
	})
	if !handled {
		t.Fatal("restarted Service.OnMinutesReady returned false")
	}
	if len(fs.sentCardsSnapshot()) != 0 {
		t.Fatalf("restarted final minutes must update existing card, not send new; sent=%d", len(fs.sentCardsSnapshot()))
	}
	upds := fs.updatedCardsSnapshot()
	last := upds[len(upds)-1]
	if last.MessageID != "om_persisted_before_restart" || !strings.Contains(last.Content, "会议纪要") || !strings.Contains(last.Content, "Add automated circuit breaker") { // i18n-ignore: verifying localized zh-Hans meeting card copy
		t.Fatalf("unexpected restarted final update: %+v", last)
	}
}

// The rate limit is waited out on the clock of a synctest bubble.
func TestLiveCardFailureDegradationRateLimitAndSensitiveFallback(t *testing.T) {
	synctest.Test(t, liveCardFailureDegradationRateLimitAndSensitiveFallback)
}

func liveCardFailureDegradationRateLimitAndSensitiveFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	fs := newFakeFeishuInProcess(t)
	fs.joinMeetingID = "7000888999000"
	fs.meetingTopic = "Reliability Check"
	fs.eventPages = []map[string]any{
		{
			"code": 0,
			"data": map[string]any{
				"has_more": false,
				"events": []any{
					map[string]any{
						"event_type": "transcript_received",
						"transcript_received_items": []any{
							map[string]any{
								"sentence_id":   "s1",
								"speaker":       map[string]any{"id": map[string]any{"open_id": "ou_owner"}, "user_name": "Alex"},
								"text":          "Recording must never stop on Feishu 429.",
								"start_time_ms": 1000,
								"end_time_ms":   3000,
							},
						},
					},
				},
			},
		},
	}

	// First card send gets rate limited (code 230020); second succeeds.
	var sendAttempts atomic.Int32
	fs.sendCardFn = func(_ int, _ sentCardCall) (int, int, string) {
		if sendAttempts.Add(1) == 1 {
			return http.StatusTooManyRequests, 230020, "frequency limit"
		}
		return http.StatusOK, 0, ""
	}

	capPort := newFakeCapturePort(false)
	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      fs.client(),
		ownerOpenID: "ou_owner",
		ownerChatID: "oc_owner_dm",
		botOpenID:   "ou_bot_self",
		enabled:     true,
		cap:         capPort,
		lang:        i18n.En,
		webBase:     "https://hub.example.test",
	}

	svc := NewService(host)
	svc.SetIntervals(15*time.Millisecond, 80*time.Millisecond)
	svc.SetCardInterval(30 * time.Millisecond)
	svc.SetCardRetryDelays([]time.Duration{20 * time.Millisecond, 40 * time.Millisecond})

	svc.OnInvite(ctx, larkmeetingwire.Invite{
		MeetingNo:     "888999000",
		Topic:         "Reliability Check",
		InviterOpenID: "ou_owner",
	})

	// Even though initial send hit 429, recording captures the transcript and retries card send successfully.
	waitUntil(t, "recording continues and card send recovers after rate limit", func() bool {
		put, ok := capPort.lastPut()
		return ok && len(put.Segments) >= 1 && len(fs.sentCardsSnapshot()) == 1
	})

	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: "7000888999000"})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}

	recID := RecordingID("7000888999000")
	cardID := fs.sentCardsSnapshot()[0].MessageID

	// On final minutes: first attempt returns 230429 (rate limited), second attempt returns 230028 (content audit),
	// which must immediately degrade to BuildMeetingSafeCard and succeed!
	var finalAttempts atomic.Int32
	fs.mu.Lock()
	fs.updateCardFn = func(_ int, req updatedCardCall) (int, int, string) {
		n := finalAttempts.Add(1)
		if n == 1 {
			return http.StatusTooManyRequests, 230429, "rate limit"
		}
		if n == 2 && strings.Contains(req.Content, "audit-trigger@example.com") {
			return http.StatusBadRequest, 230028, "contain sensitive data: EMAIL_ADDRESS"
		}
		return http.StatusOK, 0, ""
	}
	fs.mu.Unlock()

	handled := svc.OnMinutesReady(ctx, recordingwire.Recording{
		ID:     recordingwire.ID(recID),
		Device: recordingwire.DeviceLark,
		Title:  "Reliability Check",
		Conv: &recordingwire.Meeting{
			Capture: &recordingwire.MeetingCapture{
				Kind:          recordingwire.CaptureKindLark,
				CardMessageID: recordingwire.CaptureCardID(cardID),
				Owner:         "ou_owner",
			},
		},
	}, recordingwire.Minutes{
		Version:   1,
		Title:     "audit-trigger@example.com",
		Decisions: []recordingwire.MinutesPoint{{Text: "Contact audit-trigger@example.com"}},
	})
	if !handled {
		t.Fatal("OnMinutesReady should return true even when first attempt is rate limited")
	}

	waitUntil(t, "final minutes retry recovers and degrades to safe card on 230028", func() bool {
		upds := fs.updatedCardsSnapshot()
		if len(upds) == 0 {
			return false
		}
		last := upds[len(upds)-1]
		return last.MessageID == cardID && strings.Contains(last.Content, "Open full minutes") && !strings.Contains(last.Content, "audit-trigger@example.com")
	})

	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait after final retry: %v", err)
	}
}

func TestLiveCardStopsUpdatingWhenMessageGone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	fs := newFakeFeishuServer(t)
	var updateCalls atomic.Int32
	fs.updateCardFn = func(_ int, _ updatedCardCall) (int, int, string) {
		updateCalls.Add(1)
		return http.StatusBadRequest, 230011, "message has been deleted"
	}

	capPort := newFakeCapturePort(false)
	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      fs.client(),
		ownerOpenID: "ou_owner",
		ownerChatID: "oc_owner_dm",
		enabled:     true,
		cap:         capPort,
		lang:        i18n.En,
	}
	svc := NewService(host)
	svc.SetCardRetryDelays([]time.Duration{10 * time.Millisecond})

	rec := recordingwire.Recording{
		ID:     "66666666-6666-4666-8666-666666666666",
		Device: recordingwire.DeviceLark,
		Title:  "Deleted Card Meeting",
		Conv: &recordingwire.Meeting{
			Capture: &recordingwire.MeetingCapture{
				Kind:          recordingwire.CaptureKindLark,
				CardMessageID: "om_deleted_card",
				Owner:         "ou_owner",
			},
		},
	}
	svc.OnMinutesReady(ctx, rec, recordingwire.Minutes{Version: 1, Title: "Deleted Card Meeting"})
	// Second version must not keep hitting Feishu once 230011 marked the card gone.
	svc.OnMinutesReady(ctx, rec, recordingwire.Minutes{Version: 2, Title: "Deleted Card Meeting v2"})

	if got := updateCalls.Load(); got != 1 {
		t.Fatalf("updateCard calls after 230011 = %d, want 1", got)
	}
}

func TestLiveCardRespectsMeetingsSwitchOff(t *testing.T) {
	ctx := context.Background()
	fs := newFakeFeishuServer(t)
	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      fs.client(),
		ownerOpenID: "ou_owner",
		ownerChatID: "oc_owner_dm",
		enabled:     false, // features.meetings off
		cap:         newFakeCapturePort(false),
	}
	svc := NewService(host)

	handled := svc.OnMinutesReady(ctx, recordingwire.Recording{
		ID:     "55555555-5555-4555-8555-555555555555",
		Device: recordingwire.DeviceLark,
		Title:  "Muted Meeting",
	}, recordingwire.Minutes{Version: 1, Title: "Muted Meeting"})
	if !handled {
		t.Fatal("expected OnMinutesReady to suppress Feishu delivery when meetings switch is off")
	}
	if len(fs.sentCardsSnapshot()) != 0 || len(fs.updatedCardsSnapshot()) != 0 {
		t.Fatalf("expected zero Feishu card calls when meetings switch is off; sent=%d updated=%d",
			len(fs.sentCardsSnapshot()), len(fs.updatedCardsSnapshot()))
	}
}

// Minutes told more than once, also after a restart, stay on the meeting's one card; minutes made again update it.
func TestMinutesToldAgainStayOnOneCard(t *testing.T) {
	fs := newFakeFeishuServer(t)
	host := &fakeHost{
		t: t, runCtx: t.Context(), client: fs.client(), ownerOpenID: "ou_owner", ownerChatID: "oc_owner_dm",
		enabled: true, cap: newFakeCapturePort(false), lang: i18n.En,
	}
	rec := recordingwire.Recording{
		ID: "77777777-7777-4777-8777-777777777777", Device: recordingwire.DeviceLark, Title: "Planning",
		Conv: &recordingwire.Meeting{Capture: &recordingwire.MeetingCapture{
			Kind: recordingwire.CaptureKindLark, CardMessageID: "om_card", CardChatID: "oc_owner_dm", Owner: "ou_owner"}},
	}
	tell := func(svc *Service, version int, decision string) {
		t.Helper()
		if !svc.OnMinutesReady(t.Context(), rec, recordingwire.Minutes{
			Version: version, Title: "Planning", Decisions: []recordingwire.MinutesPoint{{Text: decision}}}) {
			t.Fatal("the bot did not take its meeting's minutes")
		}
	}
	svc := NewService(host)
	tell(svc, 1, "Ship on Tuesday")
	tell(svc, 1, "Ship on Tuesday")
	if n := len(fs.updatedCardsSnapshot()); n != 1 {
		t.Fatalf("card updates after the same minutes twice = %d, want 1", n)
	}
	svc = NewService(host)
	tell(svc, 1, "Ship on Tuesday")
	tell(svc, 2, "Ship on Friday")
	updates := fs.updatedCardsSnapshot()
	for _, u := range updates {
		if u.MessageID != "om_card" {
			t.Fatalf("updated card %q, want om_card", u.MessageID)
		}
	}
	if last := updates[len(updates)-1]; !strings.Contains(last.Content, "Ship on Friday") {
		t.Fatalf("the card does not show the minutes made again:\n%s", last.Content)
	}
	if sent := fs.sentCardsSnapshot(); len(sent) != 0 {
		t.Fatalf("new cards sent = %+v, want none", sent)
	}
}
