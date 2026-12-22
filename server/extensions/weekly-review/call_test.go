package weeklyreview

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMeetingClockDoesNotBypassPendingManualCallApproval(t *testing.T) {
	t.Run("due window does not fire automatic ring or notification", func(t *testing.T) {
		fixture := bookedWeek(t)
		fixture.now = func() time.Time { return friday.Add(time.Minute) }

		autoRings := 0
		manualRings := 0
		answer(fixture.host, "appointments.ring", func(req wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
			if req.Mode == wire.AppointmentRingModeAutomatic {
				autoRings++
				return wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomeAccepted, Receipt: "auto-bypass"}, nil
			}
			manualRings++
			return wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomePending, ApprovalID: "appr-manual"}, nil
		})

		// Owner initiates a manual call whose approval is pending.
		fixture.send(t, "POST", meetingPath, `{"choice":"call"}`, 409)

		// Next meetingLoop tick must stay pending without falling through to an automatic ring.
		err := fixture.meetingClock(t.Context())
		if autoRings != 0 {
			t.Fatalf("meetingClock fired %d automatic ring(s) while manual approval was pending", autoRings)
		}
		if !errors.Is(err, errPending) {
			t.Fatalf("meetingClock error = %v, want errPending", err)
		}
		if manualRings < 2 {
			t.Fatalf("manualRings = %d, want at least 2 (initial + clock poll)", manualRings)
		}
		if len(fixture.pushes) != 0 {
			t.Fatalf("meetingClock sent %d push(es) while manual approval was pending", len(fixture.pushes))
		}
		var clock meetingRecord
		_, err = fixture.read(t.Context(), meetingKey, &clock)
		must(t, err)
		if clock.Manual != "appr-manual" || clock.State != (reviewMeetingCall{}) {
			t.Fatalf("meeting clock corrupted while manual approval pending: %+v", clock)
		}
	})

	t.Run("pre-due reminder window does not push reminder while manual call pending", func(t *testing.T) {
		fixture := bookedWeek(t)
		fixture.now = func() time.Time { return friday.Add(-2 * time.Minute) }

		answer(fixture.host, "appointments.ring", func(req wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
			if req.Mode != wire.AppointmentRingModeManual {
				t.Errorf("unexpected ring mode %q while manual approval pending", req.Mode)
			}
			return wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomePending, ApprovalID: "appr-manual-early"}, nil
		})

		fixture.send(t, "POST", meetingPath, `{"choice":"call"}`, 409)

		err := fixture.meetingClock(t.Context())
		if len(fixture.pushes) != 0 {
			t.Fatalf("meetingClock sent %d reminder push(es) while manual approval was pending", len(fixture.pushes))
		}
		if !errors.Is(err, errPending) {
			t.Fatalf("meetingClock error = %v, want errPending", err)
		}
		var clock meetingRecord
		_, err = fixture.read(t.Context(), meetingKey, &clock)
		must(t, err)
		if clock.Reminded || clock.Manual != "appr-manual-early" {
			t.Fatalf("meeting clock = %+v, want Reminded=false Manual=appr-manual-early", clock)
		}
	})
}
