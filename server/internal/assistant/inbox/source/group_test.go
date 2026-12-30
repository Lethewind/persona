package source

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// groupDesk is a desk whose Inbox has the items.
func groupDesk(items ...*record.InboxItem) (*Desk, *ledger.Book) {
	book := ledger.New(nil, nil, nil, nil, nil, nil, nil)
	for _, it := range items {
		ledgertest.Look(book).Items()[it.ID] = it
	}
	return NewDesk(book, nil, nil), book
}

func event(id, tier string, done bool) *record.InboxItem {
	it := &record.InboxItem{ID: id, Tier: tier, Group: &assistantwire.InboxGroup{Connector: "lark", Thread: "chat:g"}}
	if done {
		now := time.Now()
		it.DoneAt = &now
	}
	return it
}

func shape(d *Desk, thread string, plan *GroupPlan) []Planned {
	d.Grouping(assistantwire.InboxSource{ID: "lark"}, connector.InboxThing{Thread: thread}, plan, false).Shape()
	return plan.events
}

// Noise is one event per atom: the noise a batch opens joins the conversation's open noise event (one event for it
// all when there is none), and a noise event never takes what is sorted higher.
func TestInboxNoiseOneEventPerAtom(t *testing.T) {
	d, _ := groupDesk(event("n1", record.TierNoise, false))
	got := shape(d, "chat:g", ModelPlan(
		Plan("", "m1").Worded("an advert", "", "").Ranked(record.TierNoise, "", false),
		Plan("", "m2").Worded("another", "", "").Ranked(record.TierNoise, "", false),
		Plan("n1", "m3").Worded("a question", "", "").Ranked(record.TierAction, "", false),
		Plan("", "m4").Worded("progress", "", "").Ranked(record.TierFYI, "", false),
	))
	if len(got) != 3 || got[0].existing != "n1" || len(got[0].messages) != 2 {
		t.Fatalf("noise into the open noise event: %+v", got)
	}
	if got[1].existing != "" || got[1].tier != record.TierAction {
		t.Fatalf("not escalated into the noise event: %+v", got[1])
	}
	// Another conversation has no noise event yet: its noise is one new event.
	got = shape(d, "chat:other", ModelPlan(Plan("", "a").Ranked(record.TierNoise, "", false), Plan("", "b").Ranked(record.TierNoise, "", false)))
	if len(got) != 1 || got[0].existing != "" || len(got[0].messages) != 2 {
		t.Fatalf("one new noise event: %+v", got)
	}
}

// Noise folding leaves every plan entry aimed at a done event alone: it neither absorbs those messages nor redirects
// them to a new event, while unrelated new noise still folds into the conversation's open noise event.
func TestInboxGroupFoldNoiseSkipsDoneEvents(t *testing.T) {
	d, _ := groupDesk(event("open-noise", record.TierNoise, false), event("done-noise", record.TierNoise, true),
		event("done-action", record.TierAction, true), event("done-noise-high", record.TierNoise, true))
	got := shape(d, "chat:g", RulePlan(nil,
		Plan("done-noise", "m1").Ranked(record.TierNoise, "", false),
		Plan("", "m2").Ranked(record.TierNoise, "", false),
		Plan("done-action", "m3").Ranked(record.TierNoise, "", false),
		Plan("done-noise-high", "m4").Ranked(record.TierAction, "", false),
	))
	if len(got) != 4 {
		t.Fatalf("folded plan %+v", got)
	}
	for i, id := range []string{"done-noise", "open-noise", "done-action", "done-noise-high"} {
		if got[i].existing != id || !slices.Equal(got[i].messages, []string{fmt.Sprintf("m%d", i+1)}) {
			t.Errorf("plan %d %+v, want only %s's own message", i, got[i], id)
		}
	}
}

// A batch's last_text is its newest message, which may belong to another event split from the batch: no event the hub
// writes from it, new or existing, carries it, so watch rules match those events on the preview.
func TestInboxGroupComposedEventsDropTheBatchLastText(t *testing.T) {
	d, _ := groupDesk()
	batch := connector.InboxThing{Thread: "chat:C1", Preview: "The interface changed", Mentioned: true,
		LastText: "Please review https://git.example.com/group/repo/-/merge_requests/1", Group: &connector.ThingGroup{New: []string{"m2", "m3"}}}
	g := d.Grouping(assistantwire.InboxSource{ID: "examplechat"}, batch, nil, false)
	for _, a := range []connector.GroupAppend{{Messages: []string{"m2"}}, {Event: "examplechat:chat:C1#m1", Messages: []string{"m3"}}} {
		if got := g.Compose(a); got.LastText != "" || got.Mentioned || got.Preview != batch.Preview {
			t.Fatalf("event for %v has last_text %q, mentioned %v and preview %q; want neither and the batch's preview", a.Messages, got.LastText, got.Mentioned, got.Preview)
		}
	}
}

// An event that waited for its route is not put over one the running round started meanwhile.
func TestWaitingEventLeavesTheRunningRoundsAlone(t *testing.T) {
	d, book := groupDesk()
	g := d.Grouping(assistantwire.InboxSource{ID: "lark"}, connector.InboxThing{}, nil, false)
	refOf := func(it *record.InboxItem) ledger.Ref {
		var r ledger.Ref
		book.Step(func(b *ledger.Step) { r = b.Ref(it) })
		return r
	}
	g.waiting["both"], g.waiting["mine"] = refOf(event("both", record.TierFYI, false)), refOf(event("mine", record.TierFYI, false))
	d.aside(func(b *Pass) {
		b.Begin(false)
		b.Round().Stage(event("both", record.TierFYI, false), "lark")
	})
	g.Publish()
	if items := ledgertest.Look(book).Items(); items["mine"] == nil || items["both"] != nil {
		t.Fatalf("published %v", items)
	}
}

// What the manager filed an event on counts as the connector's reply report at or before that position: reopened by
// hand, a repeated report doesn't file it again; a report at a newer position, or mail / to-do evidence, doesn't count.
func TestGroupStateHasSelfReplyReadsSettledOf(t *testing.T) {
	it := &record.InboxItem{SettledOf: "1052"}
	if !SelfReplied(it, "1051") || !SelfReplied(it, "1052") || SelfReplied(it, "1053") {
		t.Fatal("conversation evidence")
	}
	for _, ev := range []string{"todo:t1", "mail:7", ""} {
		if SelfReplied(&record.InboxItem{SettledOf: ev}, "1") {
			t.Fatalf("%q counted", ev)
		}
	}
}

// A row stored before replied_of has only its self_replied entry, which still marks the position while the chain keeps
// it; replied_of marks only its own position.
func TestGroupStateHasSelfReplyReadsRepliedOf(t *testing.T) {
	var older record.InboxItem
	raw := `{"id":"event-older","last":"m10","chain":[{"id":"c1","kind":"self_replied","link":{"type":"source","position":"m10"}}]}`
	if err := json.Unmarshal([]byte(raw), &older); err != nil {
		t.Fatal(err)
	}
	if older.RepliedOf != "" || !SelfReplied(&older, "m10") || SelfReplied(&older, "m11") {
		t.Fatalf("an older row's self_replied entry: replied_of %q", older.RepliedOf)
	}
	it := &record.InboxItem{RepliedOf: "m10"}
	if !SelfReplied(it, "m10") || SelfReplied(it, "m11") || SelfReplied(&record.InboxItem{}, "") {
		t.Fatal("replied_of")
	}
}

// An item whose source the hub does not yet know as built in (its rule tier is "", not a tier) still resolves to a real
// one: FYI, not action, now that nothing says otherwise.
func TestInboxGroupFallbackTierDefaultsConnectorWithNoRuleToFYI(t *testing.T) {
	d, _ := groupDesk()
	it := &record.InboxItem{Connector: &assistantwire.InboxConnector{Thread: "t1"}, Source: "not-yet-known"}
	if got := d.RuleTier(it); got != "" {
		t.Fatalf("RuleTier = %q, want none (the source is neither a known extension nor a known built-in yet)", got)
	}
	if got := d.EventTier(connector.InboxThing{}, it); got != record.TierFYI {
		t.Fatalf("EventTier with nothing from the connector or the rules = %q, want %q", got, record.TierFYI)
	}
}
