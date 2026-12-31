package logicalhistory

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type allFeedHost struct {
	fakeHost
	store *db.DB
}

func (h allFeedHost) Store() platform.Store { return h.store }
func (h allFeedHost) RawFeed(ctx context.Context, conversation string, since time.Time) ([]assistantwire.FeedItem, error) {
	return feedwindow.AllFeedItems(ctx, h.store, conversation, since)
}

func TestBranchArchiveCollectsMoreThanFiveHundredFeedRows(t *testing.T) {
	database := openRewindDB(t)
	ctx := t.Context()
	const conversation = "conv-branch-archive"
	base := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	const total = 550
	for i := 0; i < total; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		row := db.FeedRow{ID: "feed-" + itoaArchive(i), Conversation: conversation, At: at, Kind: "notice",
			Body: json.RawMessage(`{"text":"history"}`)}
		if i >= 520 {
			row.Kind = "message"
			row.Ref = "inbox-" + itoaArchive(i)
			row.TurnID = "u2#0"
			row.AfterItemID = "u2#0"
			row.Body = json.RawMessage(`{"draft":"pending"}`)
		}
		if err := database.AppendFeed(ctx, row); err != nil {
			t.Fatal(err)
		}
	}

	c := New(allFeedHost{fakeHost{platformtest.NewBase(t)}, database})
	cutoff := base.Add(519*time.Second + 500*time.Millisecond)
	target := proto.Item{ID: "u2#0", Seq: 520, TS: cutoff, Role: "user", Kind: proto.KindText, Text: "rewind here"}
	b := &rewoundBranch{machine: "server", sid: conversation, history: "h1", assistant: true, target: target,
		items: []proto.Item{target}}
	if err := c.keepPending(ctx, b); err != nil {
		t.Fatalf("keepPending: %v", err)
	}
	if _, err := c.commitBranch(ctx, b.id); err != nil {
		t.Fatalf("commitBranch: %v", err)
	}
	branches, err := c.listCommittedBranches(ctx, "server", conversation)
	if err != nil || len(branches) != 1 {
		t.Fatalf("committed branches = %+v err=%v", branches, err)
	}
	archivedIDs := map[proto.FeedID]bool{}
	for _, id := range branches[0].FeedIDs {
		archivedIDs[id] = true
	}
	if len(archivedIDs) != 30 {
		t.Fatalf("archived feed ids = %d (%v), want 30 recent anchored rows", len(archivedIDs), branches[0].FeedIDs)
	}
	for i := 520; i < total; i++ {
		id := proto.FeedID("feed-" + itoaArchive(i))
		if !archivedIDs[id] {
			t.Fatalf("recent anchored card %s missing from branch.feed_ids", id)
		}
	}
	storedArchived, err := database.ArchivedFeedIDs(ctx, wireids.SessionID(conversation))
	if err != nil || len(storedArchived) != 30 {
		t.Fatalf("ArchivedFeedIDs = %d err=%v, want 30", len(storedArchived), err)
	}
	for id := range archivedIDs {
		if !storedArchived[id] {
			t.Fatalf("archived id %s not persisted", id)
		}
	}

	allRows, err := database.FeedAll(ctx, conversation)
	if err != nil || len(allRows) != total {
		t.Fatalf("FeedAll = %d err=%v, want %d", len(allRows), err, total)
	}
	allItems := make([]assistantwire.FeedItem, 0, len(allRows))
	for _, r := range allRows {
		allItems = append(allItems, feedwindow.FeedItemOfRow(r))
	}
	feedKept := c.FilterArchivedFeed(ctx, conversation, append([]assistantwire.FeedItem{}, allItems...))
	tailRows, err := database.FeedTail(ctx, conversation, time.Time{}, base.Add(2*time.Hour), time.Time{}, "", 600)
	if err != nil {
		t.Fatal(err)
	}
	tailItems := make([]assistantwire.FeedItem, 0, len(tailRows))
	for _, r := range tailRows {
		tailItems = append(tailItems, feedwindow.FeedItemOfRow(r))
	}
	tailKept := c.FilterArchivedFeed(ctx, conversation, tailItems)
	pageRows, err := database.FeedPage(ctx, conversation, time.Time{}, base.Add(2*time.Hour), time.Time{}, "", 600)
	if err != nil {
		t.Fatal(err)
	}
	pageItems := make([]assistantwire.FeedItem, 0, len(pageRows))
	for _, r := range pageRows {
		pageItems = append(pageItems, feedwindow.FeedItemOfRow(r))
	}
	pageKept := c.FilterArchivedFeed(ctx, conversation, pageItems)
	units, err := database.FeedPending(ctx, conversation, time.Time{}, base.Add(2*time.Hour), false, 0, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	var pendingItems []assistantwire.FeedItem
	for _, u := range units {
		for _, r := range u.Items {
			pendingItems = append(pendingItems, feedwindow.FeedItemOfRow(r))
		}
	}
	pendingKept := c.FilterArchivedFeed(ctx, conversation, pendingItems)
	for name, items := range map[string][]assistantwire.FeedItem{"Feed": feedKept, "Tail": tailKept, "Page": pageKept, "Pending": pendingKept} {
		for _, it := range items {
			if archivedIDs[proto.FeedID(it.ID)] {
				t.Fatalf("%s resurrected archived card %s", name, it.ID)
			}
		}
	}
	if len(feedKept) != total-30 {
		t.Fatalf("Feed kept %d rows, want %d", len(feedKept), total-30)
	}
	if len(tailKept) != total-30 || len(pageKept) != total-30 {
		t.Fatalf("Tail/Page kept %d/%d rows, want %d", len(tailKept), len(pageKept), total-30)
	}
	for i := 0; i < 520; i++ {
		id := "feed-" + itoaArchive(i)
		found := false
		for _, it := range feedKept {
			if it.ID == id {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("active history card %s was dropped", id)
		}
	}
}

func itoaArchive(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
