package weeklyreview

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	meetingMinutes = 30
	slotDays       = 4
	slotsMax       = 3
	slotLead       = time.Hour
	activeMin      = 10
	activeShare    = 0.2
)

var usualHours = []int{10, 14, 16, 11, 15, 9, 17}

var (
	errReviewNotFound  = errors.New("not_found")
	errMeetingNotReady = errors.New("meeting_not_ready")
	errSlotGone        = errors.New("meeting_slot_gone")
	errPickInvalid     = errors.New("bad_request")
	errPending         = errors.New("pending")
)

func (svc *service) available(ctx context.Context, id reviewID) (wire.AppointmentAvailability, error) {
	record, err := svc.review(ctx, id)
	if err != nil {
		return wire.AppointmentAvailability{}, err
	}
	return svc.availability(ctx, id, record.Meeting)
}

func reference(id reviewID, meeting *reviewMeeting) wire.AppointmentRef {
	if meeting != nil && meeting.Reference != "" {
		return meeting.Reference
	}
	return wire.AppointmentRef(id.String())
}

func (svc *service) availability(ctx context.Context, id reviewID, meeting *reviewMeeting) (wire.AppointmentAvailability, error) {
	ref := reference(id, meeting)
	available, err := svc.hub.AppointmentsAvailability(ctx, wire.AppointmentQuery{ExternalRef: ref})
	available.Booking.ExternalRef = ref
	return available, err
}

func occurrence(id reviewID, booking wire.AppointmentBooking) wire.AppointmentOccurrence {
	return wire.AppointmentOccurrence{ExternalRef: booking.ExternalRef, NavigationRef: wire.AppointmentRef(id.String()), Binding: booking.Binding, ExpectedDueAt: booking.DueAt}
}

func (svc *service) detail(ctx context.Context, id reviewID) (reviewData, error) {
	record, err := svc.review(ctx, id)
	if err != nil {
		return reviewData{}, err
	}
	if record.ID == (reviewID{}) {
		return reviewData{}, errReviewNotFound
	}
	review := record.reviewData
	if review.State != reviewStateReady {
		return review, nil
	}
	newest, err := svc.newest(ctx, id)
	if err != nil {
		return reviewData{}, err
	}
	if !newest && (review.Meeting == nil || review.Meeting.State != reviewMeetingStateBooked) {
		review.Meeting = nil
		return review, nil
	}
	meeting := reviewMeeting{State: reviewMeetingStateOffered, Minutes: meetingMinutes}
	if review.Meeting != nil {
		meeting = *review.Meeting
		meeting.Slots = nil
		meeting.Call = reviewMeetingCall{}
	}
	available, err := svc.availability(ctx, id, record.Meeting)
	if err != nil {
		review.Meeting = &meeting
		return review, nil
	}
	svc = svc.inZone(available.Timezone)
	booking := available.Booking
	if booking.State == wire.AppointmentStateBooked {
		meeting.Reference = booking.ExternalRef
		meeting.State, meeting.At = reviewMeetingStateBooked, stamp(booking.DueAt, svc.loc)
		meeting.Call = svc.callState(ctx, id, booking)
	} else if meeting.State == reviewMeetingStateBooked {
		if booking.State == wire.AppointmentStateDone {
			var clock meetingRecord
			if _, err := svc.read(ctx, meetingKey, &clock); err == nil {
				clock = clock.forBooking(id, meeting.At)
				meeting.Call = clock.State
				if clock.on() {
					meeting.Call = reviewMeetingCallEnded
				}
			}
		} else if !newest {
			review.Meeting = nil
			return review, nil
		} else {
			meeting = reviewMeeting{State: reviewMeetingStateOffered, Minutes: meetingMinutes}
		}
	}
	if newest {
		for _, slot := range svc.slots(ctx, available) {
			if at := stamp(slot, svc.loc); at != meeting.At {
				meeting.Slots = append(meeting.Slots, at)
			}
		}
	}
	review.Meeting = &meeting
	return review, nil
}

func (svc *service) usualHours(ctx context.Context) []int {
	settings, _, err := svc.settings(ctx)
	if err != nil || !settings.Sources.Assistant {
		return usualHours
	}
	now := svc.now().In(svc.loc)
	activity, err := svc.activity(ctx, wire.ActivityReadParamsOwnerActivity, now.AddDate(0, 0, -28), now)
	if err != nil || activity.Truncated || messageCount(activity.Hours) < activeMin {
		return usualHours
	}
	var counts [24]int
	for _, hour := range activity.Hours {
		counts[hour.Hour] += hour.Count
	}
	peak := slices.Max(counts[:])
	var hours []int
	for hour, count := range counts {
		if float64(count) >= activeShare*float64(peak) {
			hours = append(hours, hour)
		}
	}
	slices.SortStableFunc(hours, func(left, right int) int { return cmp.Compare(counts[right], counts[left]) })
	return hours
}

func quiet(at time.Time, hours *wire.AppointmentQuietHours) bool {
	if hours == nil {
		return false
	}
	minute := at.Hour()*60 + at.Minute()
	start, end := hours.StartMinute, hours.EndMinute
	if start > end {
		return minute >= start || minute < end
	}
	return minute >= start && minute < end
}

func (svc *service) slots(ctx context.Context, available wire.AppointmentAvailability) []time.Time {
	now := svc.now().In(svc.loc)
	hours := svc.usualHours(ctx)
	free := func(at time.Time) bool {
		if at.Before(now.Add(slotLead)) {
			return false
		}
		for minute := range meetingMinutes {
			if quiet(at.Add(time.Duration(minute)*time.Minute), available.QuietHours) {
				return false
			}
		}
		return !slices.ContainsFunc(available.Conflicts, func(due time.Time) bool { return due.Sub(at).Abs() < meetingMinutes*time.Minute })
	}
	var picked, rest []time.Time
	for offset := range slotDays {
		day := now.AddDate(0, 0, offset)
		first := true
		for _, hour := range hours {
			at := time.Date(day.Year(), day.Month(), day.Day(), hour, 0, 0, 0, svc.loc)
			if !free(at) {
				continue
			}
			if first {
				picked = append(picked, at)
				first = false
			} else {
				rest = append(rest, at)
			}
		}
	}
	picked = append(picked, rest...)
	picked = picked[:min(slotsMax, len(picked))]
	slices.SortFunc(picked, time.Time.Compare)
	return picked
}

func (svc *service) pick(ctx context.Context, id reviewID, pick reviewMeetingPick) (reviewData, error) {
	svc.callMu.Lock()
	defer svc.callMu.Unlock()
	if pick.Choice != reviewMeetingChoiceSlot && pick.At != "" {
		return reviewData{}, errPickInvalid
	}
	record, err := svc.review(ctx, id)
	if err != nil {
		return reviewData{}, err
	}
	if record.ID == (reviewID{}) {
		return reviewData{}, errReviewNotFound
	}
	newest, err := svc.newest(ctx, id)
	if err != nil {
		return reviewData{}, err
	}
	if record.State != reviewStateReady || !newest && (record.Meeting == nil || record.Meeting.State != reviewMeetingStateBooked) {
		return reviewData{}, errMeetingNotReady
	}
	available, err := svc.availability(ctx, id, record.Meeting)
	if err != nil {
		return reviewData{}, err
	}
	svc = svc.inZone(available.Timezone)
	booking := available.Booking
	booked := booking.State == wire.AppointmentStateBooked
	if !newest && !booked {
		return reviewData{}, errMeetingNotReady
	}
	var clock meetingRecord
	rev, err := svc.read(ctx, meetingKey, &clock)
	if err != nil {
		return reviewData{}, err
	}
	switch pick.Choice {
	case reviewMeetingChoiceCall:
		if !newest || !booked {
			return reviewData{}, errNotBooked
		}
		clock = clock.forBooking(id, stamp(booking.DueAt, svc.loc))
		if pick.Preview {
			request := wire.AppointmentRingParams{Occurrence: occurrence(id, booking), Mode: wire.AppointmentRingModeManual,
				Brief: brief(svc.lang, svc.assistantName(ctx), svc.loc, record.reviewData)}
			return reviewData{ID: id, Ring: &request}, nil
		}
		if pick.Approval != "" {
			if clock.on() {
				if err := svc.follow(ctx, record.reviewData, booking, clock, rev); err != nil {
					return reviewData{}, err
				}
				rev, err = svc.read(ctx, meetingKey, &clock)
				if err != nil || clock.on() {
					return reviewData{}, cmp.Or(err, errCallOn)
				}
			}
			clock.Manual = pick.Approval
		}
		err = svc.callNow(ctx, record.reviewData, available, clock, rev)
	case reviewMeetingChoiceSlot:
		if !newest {
			return reviewData{}, errMeetingNotReady
		}
		at, parseErr := time.Parse(time.RFC3339, pick.At)
		if parseErr != nil {
			return reviewData{}, errPickInvalid
		}
		if booked && at.Equal(booking.DueAt) {
			return svc.detail(ctx, id)
		}
		if !slices.ContainsFunc(svc.slots(ctx, available), at.Equal) {
			return reviewData{}, errSlotGone
		}
		request := wire.AppointmentBookParams{ExternalRef: booking.ExternalRef, DueAt: at}
		if booked {
			request.Binding, request.ExpectedDueAt = booking.Binding, booking.DueAt
		} else {
			if booking.State != wire.AppointmentStateAbsent || request.ExternalRef == wire.AppointmentRef(id.String()) {
				request.ExternalRef = wire.AppointmentRef(rand.Text())
				if pick.Preview {
					record.Meeting = &reviewMeeting{State: reviewMeetingStateOffered, Reference: request.ExternalRef, Minutes: meetingMinutes}
					svc.mu.Lock()
					err = svc.saveReview(ctx, record)
					svc.mu.Unlock()
					if err != nil {
						return reviewData{}, err
					}
				}
			}
			request.Title = textFor(svc.lang, "meeting_todo_title", arguments{"week": strconv.Itoa(weekOf(record.reviewData, svc.loc))})
		}
		if pick.Preview {
			return reviewData{ID: id, Book: &request}, nil
		}
		if pick.Approval != "" {
			request.ApprovalID = pick.Approval
		} else if prior := clock.Pending; prior != nil && prior.ExternalRef == wire.AppointmentRef(id.String()) && prior.DueAt.Equal(at) && prior.Binding == request.Binding && prior.ExpectedDueAt.Equal(request.ExpectedDueAt) {
			request = *prior
		}
		err = svc.book(ctx, id, request, clock, rev)
	case reviewMeetingChoiceDocument, reviewMeetingChoiceSkip:
		if booked {
			if _, err = svc.hub.AppointmentsCancel(ctx, occurrence(id, booking)); err != nil {
				return reviewData{}, err
			}
		}
		var meeting *reviewMeeting
		if newest {
			meeting = &reviewMeeting{State: reviewMeetingStateDocument, Minutes: meetingMinutes}
			if pick.Choice == reviewMeetingChoiceSkip {
				meeting.State = reviewMeetingStateSkipped
			}
		}
		if clock.Pending != nil && clock.Pending.ExternalRef == wire.AppointmentRef(id.String()) {
			clock.Pending = nil
		}
		if clock.Week == id {
			clock.Manual = ""
		}
		err = svc.setMeeting(ctx, id, meeting, clock, rev)
	default:
		return reviewData{}, errPickInvalid
	}
	if err != nil {
		return reviewData{}, err
	}
	return svc.detail(ctx, id)
}

func (svc *service) book(ctx context.Context, id reviewID, request wire.AppointmentBookParams, clock meetingRecord, rev string) error {
	if request.ExternalRef == wire.AppointmentRef(id.String()) {
		current, err := svc.review(ctx, id)
		if err != nil {
			return err
		}
		request.ExternalRef = reference(id, current.Meeting)
	}
	booking, err := svc.hub.AppointmentsBook(ctx, request)
	if err != nil {
		if request.ApprovalID != "" && terminalApprovalError(err) {
			clock.Pending = nil
			if saveErr := svc.save(ctx, meetingKey, clock, rev); saveErr != nil {
				return saveErr
			}
		}
		return err
	}
	if booking.State == wire.AppointmentStatePending {
		if request.ApprovalID == "" {
			request.ApprovalID = booking.ApprovalID
			ref := request.ExternalRef
			request.ExternalRef = wire.AppointmentRef(id.String())
			clock.Pending = &request
			if request.Binding == "" {
				err = svc.setMeeting(ctx, id, &reviewMeeting{State: reviewMeetingStateOffered, Reference: ref, Minutes: meetingMinutes}, clock, rev)
			} else {
				err = svc.save(ctx, meetingKey, clock, rev)
			}
			if err != nil {
				return err
			}
		}
		return errPending
	}
	if booking.State != wire.AppointmentStateBooked {
		return errSlotGone
	}
	at := stamp(booking.DueAt, svc.loc)
	return svc.setMeeting(ctx, id, &reviewMeeting{State: reviewMeetingStateBooked, Reference: request.ExternalRef, At: at, Minutes: meetingMinutes}, meetingRecord{Week: id, At: at}, rev)
}

func terminalApprovalError(err error) bool {
	switch rpcCode(err) {
	case "permission_denied", "appointment_conflict", "invalid_params", "quiet_hours":
		return true
	}
	return false
}

func (svc *service) setMeeting(ctx context.Context, id reviewID, meeting *reviewMeeting, clock meetingRecord, rev string) error {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	current, err := svc.review(ctx, id)
	if err != nil {
		return err
	}
	if current.ID == (reviewID{}) {
		return errReviewNotFound
	}
	if meeting != nil && meeting.Reference == "" && current.Meeting != nil {
		meeting.Reference = current.Meeting.Reference
	}
	current.Meeting = meeting
	op, err := put(meetingKey, clock, &rev)
	if err != nil {
		return err
	}
	return svc.saveReview(ctx, current, op)
}
