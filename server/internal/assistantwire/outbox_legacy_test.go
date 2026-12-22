package assistantwire

import "testing"

func TestLegacyOutboxNotificationFailsClosedOnlyForBareOK(t *testing.T) {
	zero := 0
	for _, tc := range []struct {
		name    string
		result  NotifyResult
		unknown bool
	}{
		{name: "old bare OK", result: NotifyResult{OK: true}, unknown: true},
		{name: "old held", result: NotifyResult{OK: true, Held: true, Reason: "quiet"}},
		{name: "new allowed", result: NotifyResult{OK: true, Devices: &zero}},
		{name: "delivery drop", result: NotifyResult{OK: true, Reason: "no_device"}},
		{name: "already unknown", result: NotifyResult{OK: true, Unknown: true}, unknown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := LegacyOutboxNotification("ntf_1", tc.result)
			if got.ID != "ntf_1" || got.Result.Unknown != tc.unknown {
				t.Fatalf("legacy result = %+v, want unknown %v", got, tc.unknown)
			}
		})
	}
}
