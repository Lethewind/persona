package db

import (
	"testing"
	"time"
)

// The conversations' origins are read from the manager's book (settings assistant.origins, as assistant/origins.go
// writes it): the origin and the opening extension by session id, none before anything is noted (#24949).
func TestConversationOrigins(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	if got, err := d.ConversationOrigins(ctx); err != nil || len(got) != 0 {
		t.Fatalf("nothing noted: %v %v", got, err)
	}
	book := map[string]any{
		"duty": map[string]any{"machine_id": "server", "origin": "extension", "ref": "example-duty", "ext": "example-duty", "by": "start", "at": "2026-12-03T02:38:52Z"},
		"mine": map[string]any{"machine_id": "server", "origin": "user", "by": "start"},
	}
	if err := d.PutSetting(ctx, "assistant.origins", book); err != nil {
		t.Fatal(err)
	}
	got, err := d.ConversationOrigins(ctx)
	at := time.Date(2026, 12, 3, 2, 38, 52, 0, time.UTC)
	if err != nil || got["duty"] != (ConversationOrigin{MachineID: "server", Origin: "extension", Ref: "example-duty", Ext: "example-duty", At: at}) ||
		got["mine"] != (ConversationOrigin{MachineID: "server", Origin: "user"}) {
		t.Fatalf("the book: %+v %v", got, err)
	}
	if got, err := d.GuestConversations(ctx); err != nil || len(got) != 0 {
		t.Fatalf("no guest noted: %v %v", got, err)
	}
	guests := map[string]any{ // as assistant/guest.go writes the book (#25203)
		"check": map[string]any{"machine_id": "server", "tools": []string{"example_search"}, "at": "2026-12-03T11:36:21Z"},
		"room":  map[string]any{"machine_id": "server", "tools": []string{"meeting_lines"}, "kind": "meeting", "recording": "r1"},
	}
	if err := d.PutSetting(ctx, "assistant.guests", guests); err != nil {
		t.Fatal(err)
	}
	if got, err := d.GuestConversations(ctx); err != nil || len(got) != 2 || got["room"] != "meeting" {
		t.Fatalf("the guests: %v %v", got, err)
	} else if kind, ok := got["check"]; !ok || kind != "" {
		t.Fatalf("a guest opened with guest tools: %q %v", kind, ok)
	}
	titles := map[string]any{"mine": map[string]any{"machine_id": "server", "title": "Find a flat", "by": "model"}, "none": map[string]any{"machine_id": "server", "by": "model"}}
	if err := d.PutSetting(ctx, "assistant.titles", titles); err != nil {
		t.Fatal(err)
	}
	if got, err := d.ConversationTitles(ctx); err != nil || len(got) != 1 || got["mine"] != "Find a flat" {
		t.Fatalf("the titles: %v %v", got, err)
	}
	if err := d.PutSearchItems(ctx, "server", "mine", "h1", 0, []SearchItemRow{
		{Seq: 1, ItemID: "i1", Role: "user", TS: at, Body: "words", Folded: "words"},
		{Seq: 2, ItemID: "i2", Role: "assistant", TS: at.Add(time.Hour), Body: "reply", Folded: "reply"},
		{Seq: 3, ItemID: "line1#0", Role: "user", TS: at, Body: "old words", Folded: "old words"},
		{Seq: 4, ItemID: "line1#0", Role: "user", TS: at, Body: "current words", Folded: "current words"},
	}, false); err != nil {
		t.Fatal(err)
	}
	if got, err := d.SearchLastActivity(ctx); err != nil || !got["mine"].Equal(at.Add(time.Hour)) || len(got) != 1 {
		t.Fatalf("the latest message each conversation's index holds: %v %v", got, err)
	}
	present, err := d.ConversationItemBodies(ctx, "server", "mine", []string{"i1", "missing"})
	if err != nil || len(present) != 1 || len(present["i1"]) != 1 || present["i1"][0] != "words" {
		t.Fatalf("the conversation's items: %v %v", present, err)
	}
	versions, err := d.ConversationItemBodies(ctx, "server", "mine", []string{"line1#0"})
	bodies := versions["line1#0"]
	if err != nil || len(bodies) != 2 || !((bodies[0] == "old words" && bodies[1] == "current words") || (bodies[1] == "old words" && bodies[0] == "current words")) {
		t.Fatalf("all positional versions must survive independent of row order: %v %v", bodies, err)
	}
	if other, err := d.ConversationItemBodies(ctx, "server", "other", []string{"i1"}); err != nil || len(other) != 0 {
		t.Fatalf("another conversation's items: %v %v", other, err)
	}
	if none, err := d.ConversationItemBodies(ctx, "server", "mine", nil); err != nil || len(none) != 0 {
		t.Fatalf("no items asked: %v %v", none, err)
	}
}
