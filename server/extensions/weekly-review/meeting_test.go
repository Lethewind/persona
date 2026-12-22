package weeklyreview

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func appointment(at time.Time) wire.AppointmentAvailability {
	return wire.AppointmentAvailability{Timezone: "UTC", Conflicts: []time.Time{}, Booking: wire.AppointmentBooking{State: wire.AppointmentStateBooked, Binding: "owned", DueAt: at}}
}

func bookedWeek(test *testing.T) *fixture {
	fixture := testService(test, friday)
	review := sampleReview()
	review.Meeting = &reviewMeeting{State: reviewMeetingStateBooked, Minutes: 30, At: stamp(friday, time.UTC)}
	must(test, fixture.saveReview(test.Context(), storedReview{reviewData: review}))
	answer(fixture.host, "appointments.availability", func(query wire.AppointmentQuery) (wire.AppointmentAvailability, error) {
		if query.ExternalRef != "2026-W49" {
			test.Error("wrong appointment reference")
		}
		return appointment(friday), nil
	})
	return fixture
}

func TestClockKeepsSameInstantAcrossZones(test *testing.T) {
	review := sampleReview()
	clock := meetingRecord{Week: review.ID, At: "2026-12-05T01:00:00+08:00", Reminded: true, Call: "receipt", State: reviewMeetingCallRinging, Manual: "approval"}
	got := clock.forBooking(review.ID, "2026-12-04T17:00:00Z")
	if !got.Reminded || got.Call != clock.Call || got.State != clock.State || got.Manual != clock.Manual {
		test.Fatalf("forgot active call: %+v", got)
	}
	for _, at := range []string{"2026-12-04T17:01:00Z", "invalid"} {
		if moved := clock.forBooking(review.ID, at); moved.Reminded || moved.on() || moved.Call != "" {
			test.Fatalf("kept stale clock: %+v", moved)
		}
	}
	fixture := bookedWeek(test)
	clock.Call, clock.State, clock.Manual = "", reviewMeetingCall{}, ""
	must(test, fixture.save(test.Context(), meetingKey, clock, ""))
	fixture.now = func() time.Time { return friday.Add(-time.Minute) }
	must(test, fixture.meetingClock(test.Context()))
	if len(fixture.pushes) != 0 {
		test.Fatal("duplicate reminder")
	}
}

func TestAvailabilityRefreshesQuietHoursAndOccurrence(test *testing.T) {
	for _, zone := range []string{"Asia/Shanghai", "UTC"} {
		fixture := bookedWeek(test)
		loc, err := time.LoadLocation(zone)
		must(test, err)
		available := appointment(friday.In(loc))
		available.Timezone = zone
		available.QuietHours = &wire.AppointmentQuietHours{StartMinute: 0, EndMinute: 120}
		answer(fixture.host, "appointments.availability", func(wire.AppointmentQuery) (wire.AppointmentAvailability, error) { return available, nil })
		settings := defaultSettings()
		settings.Call = reviewCallModeNotify
		must(test, fixture.save(test.Context(), settingKey, settings, ""))
		must(test, fixture.meetingClock(test.Context()))
		priority := "P1"
		if zone == "Asia/Shanghai" {
			priority = "P2"
		}
		fixture.checkPush(test, "time:2026-W49:2026-12-04T17:00:00Z", priority)
	}
}

func TestBookingApprovalMoveCancelAndExternalEdits(test *testing.T) {
	fixture := testService(test, friday)
	ctx := test.Context()
	must(test, fixture.saveReview(ctx, storedReview{reviewData: sampleReview()}))
	available := wire.AppointmentAvailability{Timezone: "UTC", Conflicts: []time.Time{time.Date(2026, 12, 5, 10, 10, 0, 0, time.UTC)}, QuietHours: &wire.AppointmentQuietHours{StartMinute: 22 * 60, EndMinute: 11 * 60}, Booking: wire.AppointmentBooking{State: wire.AppointmentStateAbsent}}
	answer(fixture.host, "appointments.availability", func(query wire.AppointmentQuery) (wire.AppointmentAvailability, error) { return available, nil })
	books, cancels := 0, 0
	var ref wire.AppointmentRef
	answer(fixture.host, "appointments.book", func(request wire.AppointmentBookParams) (wire.AppointmentBooking, error) {
		if ref == "" {
			ref = request.ExternalRef
		}
		if ref == "2026-W49" || ref == "" || request.ExternalRef != ref {
			test.Error("wrong external reference")
		}
		if request.ApprovalID == "" {
			return wire.AppointmentBooking{State: wire.AppointmentStatePending, ApprovalID: "decision"}, nil
		}
		if request.ApprovalID != "decision" {
			test.Error("wrong approval")
		}
		if books == 0 && (request.Title == "" || request.Binding != "") || books == 1 && (request.Title != "" || request.Binding != "owned" || !request.ExpectedDueAt.Equal(available.Booking.DueAt)) {
			test.Errorf("create or move: %+v", request)
		}
		books++
		available.Booking = appointment(request.DueAt).Booking
		return available.Booking, nil
	})
	answer(fixture.host, "appointments.cancel", func(request wire.AppointmentOccurrence) (wire.AppointmentBooking, error) {
		if request.Binding != "owned" || !request.ExpectedDueAt.Equal(available.Booking.DueAt) {
			test.Errorf("stale cancel: %+v", request)
		}
		cancels++
		available.Booking = wire.AppointmentBooking{State: wire.AppointmentStateCancelled}
		return available.Booking, nil
	})
	detail, err := fixture.detail(ctx, weekID("2026-W49"))
	must(test, err)
	if len(detail.Meeting.Slots) != 3 || detail.Meeting.Slots[0] != "2026-12-05T14:00:00Z" {
		test.Fatalf("quiet/conflicting slots: %+v", detail.Meeting)
	}
	slot := `{"choice":"slot","at":"` + detail.Meeting.Slots[0] + `"}`
	fixture.send(test, "POST", meetingPath, slot, 409)
	if books != 0 {
		test.Fatal("pending was treated as consent")
	}
	must(test, fixture.meetingClock(ctx))
	fixture.send(test, "POST", meetingPath, slot, 200)
	if books != 1 {
		test.Fatalf("duplicate booking: %d", books)
	}
	slot = `{"choice":"slot","at":"` + detail.Meeting.Slots[1] + `"}`
	fixture.send(test, "POST", meetingPath, slot, 409)
	fixture.send(test, "POST", meetingPath, slot, 200)
	if books != 2 {
		test.Fatal("move not redeemed")
	}
	available.Booking.DueAt = available.Booking.DueAt.Add(time.Hour)
	detail, err = fixture.detail(ctx, weekID("2026-W49"))
	must(test, err)
	if detail.Meeting.At != stamp(available.Booking.DueAt, time.UTC) {
		test.Fatal("calendar edit not reflected")
	}
	fixture.send(test, "POST", meetingPath, `{"choice":"document"}`, 200)
	fixture.send(test, "POST", meetingPath, `{"choice":"skip"}`, 200)
	if cancels != 1 {
		test.Fatalf("cancelled %d times", cancels)
	}
	available.Booking = appointment(friday).Booking
	detail, err = fixture.detail(ctx, weekID("2026-W49"))
	must(test, err)
	if detail.Meeting.State != reviewMeetingStateBooked {
		test.Fatal("authoritative booking missing")
	}
	available.Booking = wire.AppointmentBooking{State: wire.AppointmentStateCancelled}
	if err = fixture.meetingClock(ctx); err != nil || len(fixture.pushes) != 0 {
		test.Fatalf("deleted appointment: %v", err)
	}
}

func TestCancelledMeetingClockKeepsAnAcknowledgedRing(test *testing.T) {
	fixture := bookedWeek(test)
	ctx, cancel := context.WithCancel(test.Context())
	defer cancel()
	rings := 0
	answer(fixture.host, "appointments.ring", func(request wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
		rings++
		cancel()
		if request.Mode != "automatic" || request.Occurrence.Binding != "owned" || request.Occurrence.ExternalRef != "2026-W49" || !strings.Contains(request.Brief, "Week 49 review") {
			test.Errorf("wrong request: %+v", request)
		}
		return wire.AppointmentRingResult{Outcome: "accepted", Receipt: "acknowledged"}, nil
	})
	answer(fixture.host, "appointments.status", func(request wire.AppointmentStatusParams) (wire.AppointmentCallStatus, error) {
		if request.Receipt != "acknowledged" {
			test.Error("wrong receipt")
		}
		return wire.AppointmentCallStatus{Found: true, State: "ringing"}, nil
	})
	must(test, fixture.meetingClock(ctx))
	var clock meetingRecord
	_, err := fixture.read(test.Context(), meetingKey, &clock)
	must(test, err)
	if clock.Call != "acknowledged" || !clock.on() {
		test.Fatalf("lost admitted ring: %+v", clock)
	}
	must(test, fixture.meetingClock(test.Context()))
	if rings != 1 || len(fixture.pushes) != 0 {
		test.Fatalf("restarted: %d rings, %d alerts", rings, len(fixture.pushes))
	}
}

func TestReminderMissedManualRetryAndFinish(test *testing.T) {
	fixture := bookedWeek(test)
	ctx := test.Context()
	now := friday.Add(-6 * time.Minute)
	fixture.now = func() time.Time { return now }
	state := wire.AppointmentCallStateRinging
	automatic, manual, finished := 0, 0, 0
	answer(fixture.host, "appointments.ring", func(request wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
		if request.Mode == wire.AppointmentRingModeAutomatic {
			automatic++
			return wire.AppointmentRingResult{Outcome: "accepted", Receipt: "auto"}, nil
		}
		if request.ApprovalID == "" {
			return wire.AppointmentRingResult{Outcome: "pending", ApprovalID: "manual-retry"}, nil
		}
		if request.ApprovalID != "manual-retry" {
			test.Error("no matching approval")
		}
		manual++
		return wire.AppointmentRingResult{Outcome: "accepted", Receipt: "retry"}, nil
	})
	answer(fixture.host, "appointments.status", func(request wire.AppointmentStatusParams) (wire.AppointmentCallStatus, error) {
		return wire.AppointmentCallStatus{Found: true, State: state}, nil
	})
	answer(fixture.host, "appointments.finish", func(request wire.AppointmentOccurrence) (wire.AppointmentBooking, error) {
		finished++
		return wire.AppointmentBooking{State: wire.AppointmentStateDone}, nil
	})
	must(test, fixture.meetingClock(ctx))
	if len(fixture.pushes) != 0 {
		test.Fatal("early reminder")
	}
	now = friday.Add(-5 * time.Minute)
	must(test, fixture.meetingClock(ctx))
	must(test, fixture.meetingClock(ctx))
	fixture.checkPush(test, "remind:2026-W49:2026-12-04T17:00:00Z", "P2")
	now = friday
	must(test, fixture.meetingClock(ctx))
	must(test, fixture.meetingClock(ctx))
	fixture.send(test, "POST", meetingPath, `{"choice":"call"}`, 409)
	state = wire.AppointmentCallStateMissed
	must(test, fixture.meetingClock(ctx))
	must(test, fixture.meetingClock(ctx))
	fixture.checkPush(test, "missed:2026-W49:2026-12-04T17:00:00Z", "P1")
	fixture.send(test, "POST", meetingPath, `{"choice":"call"}`, 409)
	state = wire.AppointmentCallStateRinging
	must(test, fixture.meetingClock(ctx))
	state = wire.AppointmentCallStateAnswered
	must(test, fixture.meetingClock(ctx))
	state = wire.AppointmentCallStateEnded
	fixture.send(test, "POST", meetingPath, `{"choice":"call"}`, 409)
	must(test, fixture.meetingClock(ctx))
	if automatic != 1 || manual != 1 || finished != 1 || len(fixture.pushes) != 0 {
		test.Fatalf("automatic=%d manual=%d finished=%d", automatic, manual, finished)
	}
}

func TestMeetingDeadlineAndFallback(test *testing.T) {
	for _, example := range []struct {
		mode     reviewCallMode
		offset   time.Duration
		outcome  wire.AppointmentRingOutcome
		priority string
	}{
		{reviewCallModeNotify, 0, "", "P1"}, {reviewCallModeRing, time.Minute, "quiet", "P2"}, {reviewCallModeRing, 9 * time.Minute, "no_device", "P1"}, {reviewCallModeRing, 0, "busy", "P1"}, {reviewCallModeRing, 10 * time.Minute, "", "P1"}, {reviewCallModeRing, 30 * time.Minute, "", ""},
	} {
		fixture := bookedWeek(test)
		ctx := test.Context()
		fixture.now = func() time.Time { return friday.Add(example.offset) }
		settings := defaultSettings()
		settings.Call = example.mode
		must(test, fixture.save(ctx, settingKey, settings, ""))
		answer(fixture.host, "appointments.ring", func(wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
			if example.outcome == "" {
				test.Error("unexpected ring")
			}
			return wire.AppointmentRingResult{Outcome: example.outcome}, nil
		})
		must(test, fixture.meetingClock(ctx))
		must(test, fixture.meetingClock(ctx))
		if example.priority != "" {
			fixture.checkPush(test, "time:2026-W49:2026-12-04T17:00:00Z", example.priority)
		}
		if len(fixture.pushes) != 0 {
			test.Error("duplicate time notification")
		}
	}
}

func TestManualCallApprovalDenialAndUnavailableDevice(test *testing.T) {
	fixture := bookedWeek(test)
	approval := "first"
	answer(fixture.host, "appointments.ring", func(request wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
		if request.Mode != wire.AppointmentRingModeManual {
			test.Error("explicit request used automatic admission")
		}
		if request.ApprovalID == "" {
			return wire.AppointmentRingResult{Outcome: "pending", ApprovalID: wire.AppointmentApprovalID(approval)}, nil
		}
		if string(request.ApprovalID) != approval {
			test.Error("retried a rejected approval")
		}
		if approval == "first" {
			return wire.AppointmentRingResult{}, &ext.Error{Code: "permission_denied"}
		}
		return wire.AppointmentRingResult{Outcome: "no_device"}, nil
	})
	for _, code := range []int{403, 503} {
		fixture.send(test, "POST", meetingPath, `{"choice":"call"}`, 409)
		fixture.send(test, "POST", meetingPath, `{"choice":"call"}`, code)
		var clock meetingRecord
		_, err := fixture.read(test.Context(), meetingKey, &clock)
		must(test, err)
		if clock.Manual != "" || clock.on() || len(fixture.pushes) > 0 {
			test.Fatalf("retained failed manual attempt: %+v", clock)
		}
		approval = "second"
	}
}

func TestHotWeeklyReviewJoinsBothJobsAndKeepsHistory(test *testing.T) {
	fixture := bookedWeek(test)
	ctx := test.Context()
	settings := defaultSettings()
	settings.Sources = reviewSettingsSources{Conversations: true}
	must(test, fixture.save(ctx, settingKey, settings, ""))
	initial, err := fixture.begin(ctx, friday, false)
	must(test, err)
	if initial.Meeting == nil {
		test.Fatal("preparation lost booking")
	}
	answer(fixture.host, "activity.read", func(query wire.ActivityReadParams) (wire.ActivityReadResult, error) {
		result := activityResult(query)
		result.Words = []wire.ActivityOwnerWord{{Conversation: "Notes", At: query.From, Text: "Progress"}}
		return result, nil
	})
	waiting, release, ring := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(release)
	answer(fixture.host, "model.complete", func(input wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		close(waiting)
		<-release
		return modelAnswer("Progress"), nil
	})
	answer(fixture.host, "appointments.ring", func(request wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
		<-waiting
		close(ring)
		return wire.AppointmentRingResult{Outcome: "accepted", Receipt: "independent"}, nil
	})
	running := fixture.start()
	select {
	case <-ring:
	case <-time.After(3 * time.Second):
		test.Fatal("blocked model delayed meeting")
	}
	fixture.stop()
	joined := make(chan struct{})
	go func() { running.workers.Wait(); close(joined) }()
	select {
	case <-joined:
	case <-time.After(3 * time.Second):
		test.Fatal("workers did not join")
	}
	var clock meetingRecord
	_, err = fixture.read(ctx, meetingKey, &clock)
	must(test, err)
	if clock.Call != "independent" {
		test.Fatalf("lost ring on disable: %+v", clock)
	}
	kept, err := fixture.review(ctx, initial.ID)
	must(test, err)
	if kept.State != reviewStatePreparing || kept.Version != initial.Version || kept.Meeting == nil {
		test.Fatalf("lost preparing review: %+v", kept)
	}
}

func TestReplayAfterLostReceiptWrite(test *testing.T) {
	fixture := bookedWeek(test)
	ctx := test.Context()
	var accepted wire.AppointmentOccurrence
	calls := 0
	answer(fixture.host, "appointments.ring", func(request wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
		if calls == 0 {
			accepted = request.Occurrence
		} else if request.Occurrence != accepted || request.Mode != "automatic" {
			test.Error("occurrence changed across retry")
		}
		calls++
		return wire.AppointmentRingResult{Outcome: "accepted", Receipt: "same"}, nil
	})
	fixture.host.Answer("storage.transaction", func(json.RawMessage) (any, error) { return nil, &ext.Error{Code: "storage_unavailable"} })
	if err := fixture.meetingClock(ctx); err == nil {
		test.Fatal("receipt failure hidden")
	}
	answer(fixture.host, "storage.transaction", fixture.storage.commit)
	must(test, fixture.meetingClock(ctx))
	if calls != 2 || len(fixture.pushes) != 0 {
		test.Fatalf("unexpected fallback after replay: %d", calls)
	}
	fixture.host.Answer("appointments.status", func(json.RawMessage) (any, error) { return nil, errors.New("temporary failure") })
	if err := fixture.meetingClock(ctx); err == nil || len(fixture.pushes) != 0 {
		test.Fatal("status failure was treated as a missed call")
	}
}

func TestDetailAndPickRespectAvailabilityTimezone(test *testing.T) {
	fixture := testService(test, friday)
	ctx := test.Context()
	must(test, fixture.saveReview(ctx, storedReview{reviewData: sampleReview()}))

	shanghai, err := time.LoadLocation("Asia/Shanghai")
	must(test, err)
	quietHours := &wire.AppointmentQuietHours{StartMinute: 22 * 60, EndMinute: 11 * 60}
	available := wire.AppointmentAvailability{
		Timezone:   "Asia/Shanghai",
		QuietHours: quietHours,
		Booking:    wire.AppointmentBooking{State: wire.AppointmentStateAbsent},
	}
	answer(fixture.host, "appointments.availability", func(wire.AppointmentQuery) (wire.AppointmentAvailability, error) {
		return available, nil
	})
	var bookedAt time.Time
	answer(fixture.host, "appointments.book", func(request wire.AppointmentBookParams) (wire.AppointmentBooking, error) {
		bookedAt = request.DueAt
		available.Booking = appointment(request.DueAt).Booking
		return available.Booking, nil
	})

	detail, err := fixture.detail(ctx, weekID("2026-W49"))
	must(test, err)
	if detail.Meeting == nil || len(detail.Meeting.Slots) == 0 {
		test.Fatalf("expected offered slots, got %+v", detail.Meeting)
	}
	if detail.Meeting.Slots[0] != "2026-12-05T14:00:00+08:00" {
		test.Fatalf("first slot = %q, want 2026-12-05T14:00:00+08:00 (all slots: %v)", detail.Meeting.Slots[0], detail.Meeting.Slots)
	}
	for _, raw := range detail.Meeting.Slots {
		parsed, parseErr := time.Parse(time.RFC3339, raw)
		must(test, parseErr)
		if !strings.HasSuffix(raw, "+08:00") {
			test.Errorf("slot %q not stamped in Asia/Shanghai", raw)
		}
		if quiet(parsed.In(shanghai), quietHours) {
			test.Errorf("offered slot %q falls inside Asia/Shanghai quiet hours", raw)
		}
	}

	// 2026-12-05T14:00:00Z is 22:00 in Asia/Shanghai (quiet hours) and must be rejected by pick().
	if _, err := fixture.pick(ctx, weekID("2026-W49"), reviewMeetingPick{
		Choice: reviewMeetingChoiceSlot,
		At:     "2026-12-05T14:00:00Z",
	}); !errors.Is(err, errSlotGone) {
		test.Fatalf("pick during Asia/Shanghai quiet hours err = %v, want errSlotGone", err)
	}
	if !bookedAt.IsZero() {
		test.Fatalf("quiet-hours slot was booked at %v", bookedAt)
	}

	// Picking a valid Asia/Shanghai slot succeeds and stamps Meeting.At in Asia/Shanghai.
	picked, err := fixture.pick(ctx, weekID("2026-W49"), reviewMeetingPick{
		Choice: reviewMeetingChoiceSlot,
		At:     detail.Meeting.Slots[0],
	})
	must(test, err)
	if picked.Meeting == nil || picked.Meeting.At != "2026-12-05T14:00:00+08:00" {
		test.Fatalf("picked meeting = %+v, want At=2026-12-05T14:00:00+08:00", picked.Meeting)
	}
}

func TestDetailMatchesDoneCallClockAcrossZones(test *testing.T) {
	fixture := testService(test, friday)
	ctx := test.Context()
	review := sampleReview()
	review.Meeting = &reviewMeeting{State: reviewMeetingStateBooked, Minutes: 30, At: "2026-12-04T17:00:00Z"}
	must(test, fixture.saveReview(ctx, storedReview{reviewData: review}))
	must(test, fixture.save(ctx, meetingKey, meetingRecord{
		Week:  review.ID,
		At:    "2026-12-05T01:00:00+08:00",
		State: reviewMeetingCallEnded,
	}, ""))
	answer(fixture.host, "appointments.availability", func(wire.AppointmentQuery) (wire.AppointmentAvailability, error) {
		return wire.AppointmentAvailability{
			Timezone: "Asia/Shanghai",
			Booking:  wire.AppointmentBooking{State: wire.AppointmentStateDone},
		}, nil
	})

	detail, err := fixture.detail(ctx, review.ID)
	must(test, err)
	if detail.Meeting == nil || detail.Meeting.Call != reviewMeetingCallEnded {
		test.Fatalf("completed meeting call state = %+v, want %q", detail.Meeting, reviewMeetingCallEnded)
	}
}
