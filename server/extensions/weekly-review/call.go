package weeklyreview

import (
	"context"
	"errors"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	remindBefore = 5 * time.Minute
	ringLate     = 10 * time.Minute
	briefMax     = 16000
	briefItemMax = 300
)

var (
	errNotBooked       = errors.New("meeting_not_booked")
	errCallOn          = errors.New("call_on")
	errCallQuiet       = errors.New("call_quiet")
	errCallUnavailable = errors.New("call_unavailable")
)

type meetingRecord struct {
	Week     reviewID                    `json:"review"`
	At       string                      `json:"at"`
	Reminded bool                        `json:"reminded,omitempty"`
	Call     wire.AppointmentCallReceipt `json:"call,omitempty"`
	State    reviewMeetingCall           `json:"state,omitzero"`
	Pending  *wire.AppointmentBookParams `json:"pending,omitempty"`
	Manual   wire.AppointmentApprovalID  `json:"manual,omitempty"`
}

func (clock meetingRecord) forBooking(id reviewID, at string) meetingRecord {
	prior, priorErr := time.Parse(time.RFC3339, clock.At)
	due, dueErr := time.Parse(time.RFC3339, at)
	if clock.Week != id || priorErr != nil || dueErr != nil || !prior.Equal(due) {
		return meetingRecord{Week: id, At: at, Pending: clock.Pending}
	}
	return clock
}

func (clock meetingRecord) on() bool {
	return clock.State == reviewMeetingCallRinging || clock.State == reviewMeetingCallAnswered
}

func (svc *service) meetingLoop(ctx context.Context) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := svc.current(ctx).meetingClock(ctx); err != nil && !errors.Is(err, errPending) {
			log.Printf("meeting: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func weekOf(review reviewData, loc *time.Location) int {
	end, err := time.Parse(time.RFC3339, review.To)
	if err != nil {
		return 0
	}
	_, _, _, week := windowAt(end, loc)
	return week
}

func (svc *service) push(ctx context.Context, review reviewData, kind string, at time.Time, title, body string, alert bool) error {
	if svc.client == nil {
		return errHTTPUnavailable
	}
	key := kind + ":" + review.ID.String()
	if !at.IsZero() {
		key += ":" + at.UTC().Format(time.RFC3339Nano)
	}
	level := wire.NotificationPriorityP2
	if alert {
		level = wire.NotificationPriorityP1
	}
	return svc.client.SendOccurrence(ctx, svc.hub, ext.NotifyRequest{
		OccurrenceKey: wire.NotifyOccurrenceKey(key), Destination: &wire.NotifyDestination{Review: review.ID.String()},
		PushLevel: string(level), Title: textFor(svc.lang, title, arguments{"week": strconv.Itoa(weekOf(review, svc.loc))}), Body: textFor(svc.lang, body),
	})
}

func (svc *service) meetingClock(ctx context.Context) error {
	svc.callMu.Lock()
	defer svc.callMu.Unlock()
	index, _, err := svc.list(ctx)
	if err != nil || len(index.Reviews) == 0 {
		return err
	}
	id := index.Reviews[0].ID
	var clock meetingRecord
	rev, err := svc.read(ctx, meetingKey, &clock)
	if err != nil {
		return err
	}
	available, err := svc.available(ctx, id)
	if err != nil {
		return err
	}
	svc = svc.inZone(available.Timezone)
	booking := available.Booking
	if pending := clock.Pending; pending != nil && pending.ExternalRef == wire.AppointmentRef(id.String()) {
		if booking.State == wire.AppointmentStateBooked && booking.DueAt.Equal(pending.DueAt) {
			at := stamp(booking.DueAt, svc.loc)
			return svc.setMeeting(ctx, id, &reviewMeeting{State: reviewMeetingStateBooked, At: at, Minutes: meetingMinutes}, meetingRecord{Week: id, At: at}, rev)
		}
		if err = svc.book(ctx, id, *pending, clock, rev); !errors.Is(err, errPending) {
			return err
		}
	}
	if booking.State != wire.AppointmentStateBooked {
		return nil
	}
	record, err := svc.review(ctx, id)
	if err != nil || record.ID == (reviewID{}) {
		return err
	}
	due, now := booking.DueAt, svc.now()
	clock = clock.forBooking(id, stamp(due, svc.loc))
	if clock.Manual != "" {
		return svc.callNow(ctx, record.reviewData, available, clock, rev)
	}
	if clock.on() {
		return svc.follow(ctx, record.reviewData, booking, clock, rev)
	}
	if clock.State != (reviewMeetingCall{}) || now.Before(due.Add(-remindBefore)) || !now.Before(due.Add(meetingMinutes*time.Minute)) {
		return nil
	}
	settings, _, err := svc.settings(ctx)
	if err != nil {
		return err
	}
	ring := settings.Call == reviewCallModeRing
	if now.Before(due) {
		if clock.Reminded {
			return nil
		}
		title := "remind_title"
		if ring {
			title = "remind_call_title"
		}
		if err = svc.push(ctx, record.reviewData, "remind", due, title, "remind_push_body", false); err != nil {
			return err
		}
		clock.Reminded = true
		return svc.save(ctx, meetingKey, clock, rev)
	}
	alert := !quiet(now.In(svc.loc), available.QuietHours)
	if ring && now.Before(due.Add(ringLate)) {
		result, err := svc.ring(ctx, record.reviewData, booking, wire.AppointmentRingModeAutomatic, "")
		if err != nil {
			return err
		}
		switch result.Outcome {
		case wire.AppointmentRingOutcomeAccepted:
			return svc.rememberRing(ctx, clock, rev, result.Receipt)
		case wire.AppointmentRingOutcomeQuiet:
			alert = false
		case wire.AppointmentRingOutcomeBusy, wire.AppointmentRingOutcomeNoDevice:
		default:
			return errCallUnavailable
		}
	}
	if err = svc.push(ctx, record.reviewData, "time", due, "time_push_title", "time_push_body", alert); err != nil {
		return err
	}
	clock.State = reviewMeetingCallNotified
	return svc.save(ctx, meetingKey, clock, rev)
}

func (svc *service) ring(ctx context.Context, review reviewData, booking wire.AppointmentBooking, mode wire.AppointmentRingMode, approval wire.AppointmentApprovalID) (wire.AppointmentRingResult, error) {
	name := svc.assistantName(ctx)
	if err := ctx.Err(); err != nil {
		return wire.AppointmentRingResult{}, err
	}
	attempt, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	return svc.hub.AppointmentsRing(attempt, wire.AppointmentRingParams{Occurrence: occurrence(review.ID, booking), Mode: mode, ApprovalID: approval, Brief: brief(svc.lang, name, svc.loc, review)})
}

func (svc *service) rememberRing(ctx context.Context, clock meetingRecord, rev string, receipt wire.AppointmentCallReceipt) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	clock.Call, clock.State, clock.Reminded, clock.Manual = receipt, reviewMeetingCallRinging, true, ""
	return svc.save(write, meetingKey, clock, rev)
}

func (svc *service) status(ctx context.Context, booking wire.AppointmentBooking, clock meetingRecord) (reviewMeetingCall, error) {
	status, err := svc.hub.AppointmentsStatus(ctx, wire.AppointmentStatusParams{Occurrence: occurrence(clock.Week, booking), Receipt: clock.Call})
	if err != nil {
		return clock.State, err
	}
	if !status.Found {
		return reviewMeetingCallMissed, nil
	}
	return reviewMeetingCall{wireText{string(status.State)}}, nil
}

func (svc *service) callState(ctx context.Context, id reviewID, booking wire.AppointmentBooking) reviewMeetingCall {
	var clock meetingRecord
	if _, err := svc.read(ctx, meetingKey, &clock); err != nil {
		return reviewMeetingCall{}
	}
	clock = clock.forBooking(id, stamp(booking.DueAt, svc.loc))
	if clock.on() {
		state, _ := svc.status(ctx, booking, clock)
		return state
	}
	return clock.State
}

func (svc *service) follow(ctx context.Context, review reviewData, booking wire.AppointmentBooking, clock meetingRecord, rev string) error {
	state, err := svc.status(ctx, booking, clock)
	if err != nil || state == clock.State {
		return err
	}
	switch state {
	case reviewMeetingCallMissed:
		err = svc.push(ctx, review, "missed", booking.DueAt, "missed_push_title", "missed_push_body", true)
	case reviewMeetingCallEnded:
		_, err = svc.hub.AppointmentsFinish(ctx, occurrence(review.ID, booking))
	}
	if err != nil {
		return err
	}
	clock.State = state
	return svc.save(ctx, meetingKey, clock, rev)
}

func (svc *service) callNow(ctx context.Context, review reviewData, available wire.AppointmentAvailability, clock meetingRecord, rev string) error {
	svc = svc.inZone(available.Timezone)
	if clock.on() {
		if err := svc.follow(ctx, review, available.Booking, clock, rev); err != nil {
			return err
		}
		var err error
		rev, err = svc.read(ctx, meetingKey, &clock)
		if err != nil {
			return err
		}
		if clock.on() {
			return errCallOn
		}
	}
	if clock.State == reviewMeetingCallEnded {
		return errNotBooked
	}
	if quiet(svc.now().In(svc.loc), available.QuietHours) && clock.Manual == "" {
		return errCallQuiet
	}
	result, err := svc.ring(ctx, review, available.Booking, wire.AppointmentRingModeManual, clock.Manual)
	if err != nil && !terminalApprovalError(err) {
		return err
	}
	if result.Outcome == wire.AppointmentRingOutcomePending {
		if clock.Manual == "" {
			clock.Manual = result.ApprovalID
			if err = svc.save(ctx, meetingKey, clock, rev); err != nil {
				return err
			}
		}
		return errPending
	}
	if result.Outcome == wire.AppointmentRingOutcomeAccepted {
		return svc.rememberRing(ctx, clock, rev, result.Receipt)
	}
	if clock.Manual != "" {
		clock.Manual = ""
		if saveErr := svc.save(ctx, meetingKey, clock, rev); saveErr != nil {
			return saveErr
		}
	}
	if err != nil {
		return err
	}
	if result.Outcome == wire.AppointmentRingOutcomeQuiet {
		return errCallQuiet
	}
	return errCallUnavailable
}

func brief(lang string, name string, loc *time.Location, review reviewData) string {
	period := ""
	from, err1 := time.Parse(time.RFC3339, review.From)
	to, err2 := time.Parse(time.RFC3339, review.To)
	if err1 == nil && err2 == nil {
		period = from.In(loc).Format(time.DateOnly) + " – " + to.Add(-time.Nanosecond).In(loc).Format(time.DateOnly)
	}
	in := promptData{Language: languageName(lang), Assistant: name, Title: review.Title, Period: period}
	size := 0
	for _, source := range review.Pages {
		page := briefPage{Title: source.Title, Lead: source.Lead, Script: source.Script}
		for _, it := range source.Items {
			line := it.Text
			if it.Detail != "" {
				line += ": " + it.Detail
			}
			page.Items = append(page.Items, clip(strings.Join(strings.Fields(line), " "), briefItemMax))
		}
		pageBytes := len(page.Title) + len(page.Lead) + len(page.Script)
		for _, it := range page.Items {
			pageBytes += len(it)
		}
		if size+pageBytes > briefMax {
			break
		}
		size += pageBytes
		in.Pages = append(in.Pages, page)
	}
	return clip(renderPrompt("meeting", in), briefMax)
}
