package recording

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestDayRecapDoesNotTreatLegacyPhoneReceiptAsPermission(t *testing.T) {
	for _, result := range []NotifyResult{
		{OK: true, Held: true, Reason: "quiet"},
		{OK: true, Queued: true},
		{OK: true, Unknown: true},
		{OK: true, Reason: "muted"},
		{OK: true, Reason: "ln_notify_cooldown_10m"},
	} {
		h := newHubFixture(t)
		h.f.notifyResult = result
		_, err := h.s.dayRecapWritten(t.Context(), func(string, recordingwire.ID) []recordingwire.DayRecap { return nil },
			recordingwire.Recording{ID: "rec-day", Day: "2026-12-17", RecapPushTook: []string{dayPushPhone}}, recordingwire.DayRecap{Day: "2026-12-17"})
		h.s.mu.Lock()
		copies := h.s.channelPushToCnt + h.s.feishuPushCnt
		h.s.mu.Unlock()
		if err != nil || copies != 0 {
			t.Errorf("legacy phone receipt with %+v: %d copies, err %v", result, copies, err)
		}
	}
}

func TestDayRecapWithPhoneAlreadySettledKeepsCopyRetries(t *testing.T) {
	h := newHubFixture(t)
	h.f.notifyResult = NotifyResult{OK: true, Held: true, Reason: "quiet"}
	took, err := h.s.dayRecapWritten(context.Background(), func(string, recordingwire.ID) []recordingwire.DayRecap { return nil },
		recordingwire.Recording{ID: "rec-day", Day: "2026-12-17", RecapPushTook: []string{dayPushPhone, dayCopiesReleased}}, recordingwire.DayRecap{Day: "2026-12-17"})
	if err != nil {
		t.Fatal(err)
	}
	h.s.mu.Lock()
	copies := h.s.channelPushToCnt + h.s.feishuPushCnt
	h.s.mu.Unlock()
	if copies != 2 || len(took) == 0 {
		t.Fatalf("copies = %d, took = %v, want existing channel retries", copies, took)
	}
	h.f.mu.Lock()
	pushes := len(h.f.pushes)
	h.f.mu.Unlock()
	if pushes != 0 {
		t.Fatalf("phone notification repeated %d times", pushes)
	}
}
