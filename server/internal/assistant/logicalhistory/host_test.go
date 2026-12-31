package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, with no hub, machine, feed or logical
// conversation behind it. A test that needs one of those answers gives this struct the field that says it.
type fakeHost struct {
	*platformtest.FakeBase
}

var errNoFake = errors.New("logicalhistory test: not faked")

func (fakeHost) CachedFeed(string, []proto.FeedID) []assistantwire.FeedItem { return nil }

func (fakeHost) Canonical(machine string) string { return machine }

func (fakeHost) ConversationAvailable(context.Context, string, string) error { return nil }

func (fakeHost) Handoff(string, []prompts.HandoffTurn, bool) (json.RawMessage, error) {
	return nil, errNoFake
}

func (fakeHost) HiddenFromExtension(context.Context, string) bool { return false }

func (fakeHost) HistoryAnswer(context.Context, string, string, json.RawMessage) (json.RawMessage, bool, error) {
	return nil, false, nil
}

func (fakeHost) HistoryRewound(string, string) {}

func (fakeHost) Hub() ports.Hub { return nil }

func (fakeHost) IsMain(context.Context, string, string) bool { return false }

func (fakeHost) ListedSession(context.Context, string, string) (proto.Session, bool) {
	return proto.Session{}, false
}

func (fakeHost) LogicalChanged() {}

func (fakeHost) LogicalConversation(context.Context, ports.LogicalConversationStore, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}

func (fakeHost) LogicalRewind(context.Context, string, devicewire.NodeCall) (json.RawMessage, bool, error) {
	return nil, false, nil
}

func (fakeHost) MissingTranscript(error) bool { return false }

func (fakeHost) PhysicalDevices() ports.Devices { return nil }

func (fakeHost) PresentFeed(context.Context, []assistantwire.FeedItem) {}

func (fakeHost) RawFeed(context.Context, string, time.Time) ([]assistantwire.FeedItem, error) {
	return nil, nil
}

func (fakeHost) ReadPhysical(context.Context, string, string, any) (json.RawMessage, error) {
	return nil, errNoFake
}

func (fakeHost) Refusal(_ context.Context, code string) error { return errors.New(code) }

func (fakeHost) SupersedeQuotes(context.Context, string, []string) {}

func (fakeHost) Supervises(context.Context, string) bool { return false }

func (fakeHost) UnwrittenSegmentReadable(context.Context, *db.LogicalConversation, logwire.Segment) bool {
	return false
}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package"); its route is
// the branch snapshot the apps read, and without a database it keeps a rewind's branch in its own book.
func TestNewTakesNoService(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	c.Routes()
	if got, want := base.Patterns(), []string{assistantwire.RouteConversationBranch, assistantwire.RouteSessionContextDetail}; !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
	ctx := t.Context()
	snap := db.ConversationBranchSnapshot{ID: "br_1", GroupID: "bg_1", MachineID: "server", SessionID: "main-chat",
		ReplacedItemID: "u1#0", Kind: proto.BranchKindEdit, Items: []proto.Item{{ID: "u1#0", Seq: 1, Text: "first"}}}
	if _, err := c.createPendingBranch(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if list, err := c.listCommittedBranches(ctx, "server", "main-chat"); err != nil || len(list) != 0 {
		t.Fatalf("a pending branch is listed before its rewind commits it: %v, %v", list, err)
	}
	if _, err := c.commitBranch(ctx, "br_1"); err != nil {
		t.Fatal(err)
	}
	list, err := c.listCommittedBranches(ctx, "server", "main-chat")
	if err != nil || len(list) != 1 || list[0].ID != "br_1" || list[0].VersionIndex != 1 || list[0].ItemCount != 1 {
		t.Fatalf("committed branches %+v, %v: want br_1 as version 1 of one item", list, err)
	}
	found, err := c.findArchivedBranchItem(ctx, "server", "main-chat", "u1#0")
	if err != nil || found == nil || found.Ref.BranchID != "br_1" || found.Ref.Total != 1 {
		t.Fatalf("archived item %+v, %v: want u1#0 found in br_1", found, err)
	}
}
