package pushgrade

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestOwnerAcceptedNotificationUsesRoutineDelivery(t *testing.T) {
	base := assistantwire.Notification{ID: "ntf_1", Subtitle: "Persona", DeviceID: "machine", SessionID: "session", Title: "Work", Body: "Accepted", Asked: true}
	first := ownerAcceptedNotification(base, "todo_1")
	second := ownerAcceptedNotification(base, "todo_1")
	if missing := ownerAcceptedNotification(base, " "); missing.RelatedKey != "" {
		t.Fatalf("missing to-do got a synthetic key: %q", missing.RelatedKey)
	}
	if first.Asked {
		t.Fatal("accepted work must not impersonate a notify_user call and bypass the routine quiet-hours gate")
	}
	if first.RelatedKey == "" {
		t.Fatal("accepted work needs a nonempty related key in the push ledger")
	}
	if first.RelatedKey != second.RelatedKey || !strings.Contains(first.RelatedKey, "todo_1") {
		t.Fatalf("related key is not stable and bound to the to-do: %q and %q", first.RelatedKey, second.RelatedKey)
	}
	if first.Level != "" && first.Level != assistantwire.LevelP1 {
		t.Fatalf("routine acceptance was promoted to %q", first.Level)
	}
}

func TestDeliverOwnerAcceptedAccountsForOutcome(t *testing.T) {
	one := 1
	for _, tc := range []struct {
		name, level, wantMissed string
		res                     assistantwire.NotifyResult
		err                     error
		wantCopies, wantNotify  int
	}{
		{name: "held in quiet hours", res: assistantwire.NotifyResult{Held: true, Reason: "quiet"}, wantMissed: MissedHeld, wantNotify: 1},
		{name: "routine delivery", res: assistantwire.NotifyResult{OK: true, Devices: &one}, wantCopies: 1, wantNotify: 1},
		{name: "queued is not permission to copy", res: assistantwire.NotifyResult{OK: true, Queued: true}, wantMissed: MissedHubAway, wantNotify: 1},
		{name: "urgent delivery stays deliverable", level: assistantwire.LevelP0, res: assistantwire.NotifyResult{OK: true, Devices: &one}, wantCopies: 1, wantNotify: 1},
		{name: "request failure is still accounted", err: errors.New("hub unavailable"), wantMissed: MissedRequestFailed, wantNotify: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent assistantwire.Notification
			var records []assistantwire.NotificationRecord
			copies, notifications, missed := 0, 0, ""
			keepOffChat := DeliverOwnerAccepted(context.Background(), assistantwire.Notification{ID: "ntf_1", DeviceID: "machine", SessionID: "session", Title: "Work", Body: "Accepted", Track: "space", Level: tc.level},
				"todo_1", "owner_accepted", true,
				func(_ context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error) {
					sent = n
					return tc.res, tc.err
				},
				func(_ context.Context, rec assistantwire.NotificationRecord, _ bool) { records = append(records, rec) },
				func(string, string, string, string) { copies++ },
				func(_ context.Context, _, _, m string) { notifications, missed = notifications+1, m })
			if sent.Asked || sent.RelatedKey == "" || sent.Level != tc.level {
				t.Fatalf("delivery changed the notification's routing: %+v", sent)
			}
			if len(records) != 1 {
				t.Fatalf("notification records = %d, want exactly one", len(records))
			}
			rec := records[0]
			if rec.ID != "ntf_1" || rec.TodoID != "todo_1" || rec.Source != "owner_accepted" || rec.Space != "space" || !rec.SpaceKnown ||
				rec.Held != tc.res.Held || rec.DeliveryFailed != (tc.err != nil) {
				t.Fatalf("record does not match the outcome: %+v", rec)
			}
			if copies != tc.wantCopies || keepOffChat != (tc.wantCopies == 0) || notifications != tc.wantNotify || missed != tc.wantMissed {
				t.Fatalf("copies, keep off chat, notifications, missed = %d, %t, %d, %q; want %d, %t, %d, %q", copies, keepOffChat, notifications, missed, tc.wantCopies, tc.wantCopies == 0, tc.wantNotify, tc.wantMissed)
			}
		})
	}
}

func TestOwnerAcceptedPreparationConcurrent(t *testing.T) {
	base := assistantwire.Notification{ID: "ntf_1", DeviceID: "machine", SessionID: "session", Title: "Work", Body: "Accepted"}
	const workers = 16
	var wg sync.WaitGroup
	keys := make(chan string, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := ownerAcceptedNotification(base, "todo_1")
			rec := ownerAcceptedRecord(n, "todo_1", "owner_accepted", false, assistantwire.NotifyResult{Held: true}, nil)
			if !rec.Held {
				t.Errorf("concurrent record lost the hold: %+v", rec)
			}
			keys <- n.RelatedKey
		}()
	}
	wg.Wait()
	close(keys)
	for key := range keys {
		if key == "" {
			t.Fatal("concurrent preparation returned an empty related key")
		}
	}
}
