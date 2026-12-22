package recording

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestRecordingCopiesFollowNotifyOutcome(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result NotifyResult
		copies bool
	}{
		{name: "allowed", result: NotifyResult{OK: true, Devices: new(1)}, copies: true},
		{name: "bare legacy acknowledgment", result: NotifyResult{OK: true}},
		{name: "negative acknowledgment", result: NotifyResult{Devices: new(1)}},
		{name: "no device", result: NotifyResult{OK: true, Reason: "no_device"}, copies: true},
		{name: "filtered", result: NotifyResult{OK: true, Reason: "filtered"}, copies: true},
		{name: "held", result: NotifyResult{OK: true, Held: true, Reason: "quiet"}},
		{name: "queued", result: NotifyResult{OK: true, Queued: true}},
		{name: "unknown", result: NotifyResult{OK: true, Unknown: true}},
		{name: "muted", result: NotifyResult{OK: true, Reason: "muted"}},
		{name: "cooldown", result: NotifyResult{OK: true, Reason: "ln_notify_cooldown_10m"}},
	} {
		t.Run("minutes "+tc.name, func(t *testing.T) {
			h := newHubFixture(t)
			h.f.notifyResult = tc.result
			h.s.minutesWritten(context.Background(), recordingwire.Recording{ID: "rec-minutes", Device: "phone"}, recordingwire.Minutes{Version: 1, Title: "Weekly sync"})
			h.s.mu.Lock()
			copies := h.s.channelsPushedCnt + h.s.channelPushToCnt
			h.s.mu.Unlock()
			if (copies > 0) != tc.copies {
				t.Fatalf("independent copies = %d, want copies %v for result %+v", copies, tc.copies, tc.result)
			}
		})
		t.Run("minutes failure "+tc.name, func(t *testing.T) {
			h := newHubFixture(t)
			h.f.notifyResult = tc.result
			h.s.minutesFailed(context.Background(), recordingwire.Recording{ID: "rec-minutes-failed", Name: "Weekly sync", MinutesFailReason: recordingwire.MinutesFailTimeout})
			h.s.mu.Lock()
			copies := h.s.channelsPushedCnt + h.s.channelPushToCnt
			h.s.mu.Unlock()
			if (copies > 0) != tc.copies {
				t.Fatalf("independent copies = %d, want copies %v for result %+v", copies, tc.copies, tc.result)
			}
		})
		t.Run("day recap "+tc.name, func(t *testing.T) {
			h := newHubFixture(t)
			h.f.notifyResult = tc.result
			took, err := h.s.dayRecapWritten(context.Background(), func(string, recordingwire.ID) []recordingwire.DayRecap { return nil },
				recordingwire.Recording{ID: "rec-day", Day: "2026-12-17"}, recordingwire.DayRecap{Day: "2026-12-17"})
			if err != nil {
				t.Fatal(err)
			}
			h.s.mu.Lock()
			copies := h.s.channelsPushedCnt + h.s.channelPushToCnt + h.s.feishuPushCnt
			h.s.mu.Unlock()
			if (copies > 0) != tc.copies || (len(took) > 0) != tc.copies {
				t.Fatalf("independent copies = %d, took = %v, want copies %v for result %+v", copies, took, tc.copies, tc.result)
			}
		})
	}
}
