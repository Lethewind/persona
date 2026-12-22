package sidebar

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestOfflinePreserveHostFailsClosedWhenIncomplete(t *testing.T) {
	host := NewOfflinePreserveHost(nil, nil, nil, nil, nil)
	pins := []assistantwire.ConversationPin{{ConversationID: wireids.ConversationID("pin"), MachineID: wireids.MachineID("host")}}
	got := PreserveOffline(t.Context(), "", "host", "", "", pins, nil, host)
	if len(got) != 0 {
		t.Fatalf("incomplete host emitted placeholders: %+v", got)
	}
}

func TestOfflinePreserveLogicalIndexError(t *testing.T) {
	useLastGood := true
	host := NewOfflinePreserveHost(nil, nil, nil, nil, nil).WithOfflineLedgers(
		func(context.Context, []string) ([]PreservedDeletion, error) { return nil, nil },
		func(context.Context) (map[string]bool, error) { return nil, nil },
		func(context.Context, []string) (map[string]string, error) { return nil, nil },
		func(lastGood bool, _ ...bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
			useLastGood = lastGood
			return nil, nil, errors.New("index unavailable")
		},
		func(context.Context, string, string) ([]string, bool, error) { return nil, false, nil },
	).WithOfflineViews(
		func(context.Context) map[string]*assistantwire.SessionView { return nil },
		func() map[string]assistantwire.SessionView { return nil },
		func([]string) map[[2]string]time.Time { return nil },
		func([]string) map[string]time.Time { return nil },
		nil,
	).WithOfflineMetadata(
		func(string) (string, time.Time) { return "", time.Time{} },
		func(context.Context, string) string { return "" },
		nil,
		func(*proto.Session) {},
		func(*proto.Session) {},
	)
	pins := []assistantwire.ConversationPin{{ConversationID: wireids.ConversationID("retired-segment"), MachineID: wireids.MachineID("host")}}
	if got := PreserveOffline(t.Context(), "", "host", "", "", pins, nil, host); len(got) != 0 {
		t.Fatalf("logical index error emitted an offline placeholder: %+v", got)
	}
	if useLastGood {
		t.Fatal("offline preservation accepted a stale logical index")
	}
}
