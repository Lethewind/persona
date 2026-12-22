package logicalrow

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLogicalUndeliveredMessagesSayWhyAndWhere(t *testing.T) {
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	in := func(machine, session, id, state string) db.ConversationUndeliveredInput {
		return db.ConversationUndeliveredInput{LogicalMachine: machine, LogicalSession: session, Input: db.ConversationInput{ClientMsgID: id, State: state, ClaimedAt: at}, Text: id, CreatedAt: at, ExpiredAt: at.Add(time.Minute)}
	}
	switching := in("m", "b", "q2", "queued")
	switching.SwitchPending = true
	got := UndeliveredMessages(i18n.Lang("en"), []db.ConversationUndeliveredInput{
		in("m", "a", "old", db.ConversationInputExpired), in("m", "a", "head", "in_doubt"), in("m", "a", "q1", "queued"), in("m", "a", "q2", "queued"),
		switching,
	}, 2*time.Minute)
	a := got[[2]string{"m", "a"}]
	if len(a) != 4 || a[0].Reason != proto.UndeliveredReceiptExpired || a[0].State != proto.UndeliveredFailed || !a[0].Since.Equal(at.Add(time.Minute)) {
		t.Fatalf("expired: %+v", a)
	}
	if a[1].Reason != proto.UndeliveredAwaitingReceipt || a[1].Behind != 2 || !a[1].Deadline.Equal(at.Add(2*time.Minute)) {
		t.Fatalf("head: %+v", a[1])
	}
	if a[2].Reason != proto.UndeliveredBehindUnconfirmed || a[2].BlockedBy != "head" || a[2].Ahead != 1 || a[3].Ahead != 2 {
		t.Fatalf("queued behind: %+v %+v", a[2], a[3])
	}
	if b := got[[2]string{"m", "b"}]; len(b) != 1 || b[0].Reason != proto.UndeliveredSwitchPending || b[0].Ahead != 0 {
		t.Fatalf("switching: %+v", b)
	}
	for _, m := range append(a, got[[2]string{"m", "b"}]...) {
		if m.Error == "" || strings.HasPrefix(m.Error, "assistant-undelivered.") || !m.Reason.Valid() {
			t.Fatalf("line missing for %+v", m)
		}
	}
}

func TestLogicalDeliveryStateLeavesOtherRowsAlone(t *testing.T) {
	kept := []proto.UndeliveredMessage{{ID: "k", State: proto.UndeliveredFailed}} // #10194's kept message: no reason
	for _, row := range []proto.Session{{State: proto.StateIdle}, {State: proto.StateIdle, Undelivered: &kept}} {
		if got := DeliveryState(&row); got != proto.StateIdle {
			t.Fatalf("row changed: %s", got)
		}
	}
	waiting := []proto.UndeliveredMessage{{ID: "w", State: proto.UndeliveredWaiting, Reason: proto.UndeliveredQueued}}
	if got := DeliveryState(&proto.Session{State: proto.StateNeedsYou, Undelivered: &waiting}); got != proto.StateNeedsYou {
		t.Fatalf("needs-you lowered to %s", got)
	}
}

func TestExpiredReceiptIsHistoryAlongsideLiveInput(t *testing.T) {
	messages := []proto.UndeliveredMessage{{ID: "old", State: proto.UndeliveredFailed, Reason: proto.UndeliveredReceiptExpired}}
	for _, state := range []string{proto.StateIdle, proto.StateUnread, proto.StateUnknown, proto.StateWorking, proto.StateNeedsYou, proto.StateOffline} {
		row := proto.Session{State: state, Undelivered: &messages}
		if got := DeliveryState(&row); got != state || HasPendingInput(&row) {
			t.Fatalf("expired receipt changed %s to %s or prevented idle work", state, got)
		}
	}
	for _, reason := range []proto.UndeliveredReason{proto.UndeliveredQueued, proto.UndeliveredAwaitingReceipt, proto.UndeliveredBehindUnconfirmed, proto.UndeliveredSwitchPending} {
		mixed := append(messages, proto.UndeliveredMessage{ID: "new", State: proto.UndeliveredWaiting, Reason: reason})
		row := proto.Session{State: proto.StateIdle, Undelivered: &mixed}
		if got := DeliveryState(&row); got != proto.StateWorking || !HasPendingInput(&row) {
			t.Fatalf("active input %s lost behind a failure: %s", reason, got)
		}
	}
}

func TestLogicalDeliveryWhileInterrupted(t *testing.T) {
	pending := []proto.UndeliveredMessage{{Reason: proto.UndeliveredAwaitingReceipt, State: proto.UndeliveredWaiting}}
	for _, state := range []string{"", proto.StateOffline} {
		s := proto.Session{Status: proto.StatusInterrupted, State: state, Undelivered: &pending}
		if got := DeliveryState(&s); got != proto.StateWorking {
			t.Fatalf("interrupted with pending delivery: %q", got)
		}
		s.Status = proto.StatusOffline
		if got := DeliveryState(&s); got != state {
			t.Fatalf("unrelated offline state changed to %q", got)
		}
	}
}
