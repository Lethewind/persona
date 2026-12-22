package feedwindow

import (
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

func TestTailRequestSelectors(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	for _, raw := range []string{"tail=1", "tail=500", "older_cursor=token", "pending_cursor=token"} {
		query, err := url.ParseQuery(raw)
		if err != nil {
			t.Fatal(err)
		}
		read, err := Parse(query, nil, now)
		if err != nil || !read.Tail() || read.Bounded() || read.Paginated() ||
			read.TailContinuation() == query.Has("tail") {
			t.Fatalf("%s: %+v %v", raw, read, err)
		}
	}
	for _, raw := range []string{"tail=", "tail=0", "tail=-1", "tail=501", "tail=1.5", "tail=2&tail=3",
		"older_cursor=", "pending_cursor=", "tail=2&older_cursor=token", "older_cursor=token&pending_cursor=token",
		"tail=2&since=", "tail=2&cursor=token", "tail=2&paginate=1", "tail=2&before_clear=1"} {
		query, err := url.ParseQuery(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Parse(query, nil, now); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestTailCursorKeepsLaneConversationAndFloor(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	floor := now.Add(-time.Hour)
	first := tailRequest{now: now, limit: 10, lane: "tail"}
	start, err := first.position("chat", &floor, true)
	if err != nil {
		t.Fatal(err)
	}
	start.ID, start.At, start.Kind = "edge", now.Add(-time.Minute), 1
	for _, lane := range []string{"older_cursor", "pending_cursor"} {
		next := tailRequest{now: now.Add(time.Minute), lane: lane, token: start.encode(lane)}
		got, err := next.position("chat", &floor, true)
		if err != nil || !got.Until.Equal(now) || got.Limit != 10 || got.ID != "edge" {
			t.Fatalf("%s: %+v %v", lane, got, err)
		}
		if _, err := next.position("other", &floor, true); !errors.Is(err, ErrCursor) {
			t.Fatalf("%s accepted another conversation: %v", lane, err)
		}
		if _, err := next.position("chat", &floor, false); !errors.Is(err, ErrCursor) {
			t.Fatalf("%s accepted another scope: %v", lane, err)
		}
		if _, err := next.position("chat", &now, true); !errors.Is(err, ErrCursor) {
			t.Fatalf("%s survived a clear: %v", lane, err)
		}
	}
	older := start.encode("older_cursor")
	if _, err := (tailRequest{now: now, lane: "pending_cursor", token: older}).position("chat", &floor, true); !errors.Is(err, ErrCursor) {
		t.Fatalf("pending cursor accepted older cursor: %v", err)
	}
	if _, err := Resume(older, "chat", &floor, false); !errors.Is(err, ErrCursor) {
		t.Fatalf("forward cursor accepted older cursor: %v", err)
	}
}

func TestTailAddFieldsFiltersTimelineMetaToExposedLanes(t *testing.T) {
	page := TailPage{lane: "tail", timeline: map[string]bool{"main": true}}
	items := []assistantwire.FeedItem{
		{ID: "main", Kind: "report"},
		{ID: "pending", Kind: "task"},
		{ID: "answered", Kind: "message", Body: []byte(`{"sent_at":"2026-12-22T09:00:00Z"}`)},
	}
	meta := func(id string) timelinewire.TimelineEntryMeta {
		return timelinewire.TimelineEntryMeta{ID: timelinewire.TimelineEntryID("feed:" + id),
			Anchor: timelinewire.TimelineAnchor{ItemID: timelinewire.TimelineItemID(id)}}
	}
	out := map[string]any{"timeline_entries": []timelinewire.TimelineEntryMeta{meta("main"), meta("pending"), meta("answered")}}
	page.AddFields(out, items)
	entries := out["timeline_entries"].([]timelinewire.TimelineEntryMeta)
	if len(entries) != 2 || string(entries[0].Anchor.ItemID) != "main" || string(entries[1].Anchor.ItemID) != "pending" {
		t.Fatalf("timeline entries after lane split = %+v, want main and pending only", entries)
	}
}
