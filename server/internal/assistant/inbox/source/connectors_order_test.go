package source

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type orderHost struct {
	ledger.Core
	Host
}

func (orderHost) Lang() i18n.Lang                          { return i18n.En }
func (orderHost) Now() time.Time                           { return time.Now() }
func (orderHost) OwnerActive(string, time.Time, time.Time) {}

func orderDesk() *Desk {
	return NewDesk(ledger.New(orderHost{}, nil, nil, nil, nil, nil, nil), orderHost{}, nil)
}

func orderMove(last string, at time.Time) connector.InboxThing {
	return connector.InboxThing{Thread: "review", Last: last, At: at, Kind: "review_requested", Tier: connector.TierAction}
}

func TestConnectorLateOwnerReplyKeepsMention(t *testing.T) {
	b := orderDesk()
	now := time.Now().UTC().Truncate(time.Second)
	mention := orderMove("comment:2", now)
	mention.Kind, mention.Preview = "mention", "Please review the latest revision"
	earlier := now.Add(-time.Minute)
	reply := orderMove("comment:1", earlier)
	reply.Kind, reply.Done, reply.Sender = "mention", connector.DoneReplied, "owner"
	item := orderItem(b, b.Things("github", "GitHub", []connector.InboxThing{mention}, nil, now, false)[0])
	b.Things("github", "GitHub", []connector.InboxThing{reply}, nil, now, false)
	if !item.Open() {
		t.Errorf("earlier reply filed newer mention: done_by=%s", item.DoneBy)
	}
	b.Things("github", "GitHub", []connector.InboxThing{mention}, nil, now, false)
	if !item.Open() || item.Last != mention.Last || item.Count != 1 || item.Section() != record.TierAction {
		t.Fatalf("after replay: done_by=%s last=%s count=%d section=%s", item.DoneBy, item.Last, item.Count, item.Section())
	}
}

func TestConnectorOlderTierKeepsRequest(t *testing.T) {
	b := orderDesk()
	now := time.Now().UTC()
	request := orderMove("new", now)
	request.Why = "review requested"
	item := orderItem(b, b.Things("github", "GitHub", []connector.InboxThing{request}, nil, now, false)[0])
	old := orderMove("old", now.Add(-time.Minute))
	old.Kind, old.Tier, old.Why = "mention", connector.TierFYI, "old bot mention"
	b.Things("github", "GitHub", []connector.InboxThing{old}, nil, now, false)
	if item.Last != request.Last || item.Tier != record.TierAction || item.Reason != request.Why {
		t.Fatalf("late event changed current row: last=%s tier=%s reason=%s", item.Last, item.Tier, item.Reason)
	}
}

func TestConnectorRequestOrder(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name           string
		request, other time.Time
	}{
		{"older", now, now.Add(-time.Minute)},
		{"tied", now, now},
		{"undated event", now, time.Time{}},
		{"undated request", time.Time{}, now},
		{"both undated", time.Time{}, time.Time{}},
	} {
		for _, kind := range []string{"reply", "info"} {
			for _, order := range []string{"request first", "request last"} {
				t.Run(tc.name+"/"+kind+"/"+order, func(t *testing.T) {
					b := orderDesk()
					request := orderMove("request", tc.request)
					request.Why = "review requested"
					other := orderMove("other", tc.other)
					other.Tier, other.Why = connector.TierFYI, "information"
					if kind == "reply" {
						other.Done = connector.DoneReplied
					}
					first, second := request, other
					if order == "request last" {
						first, second = second, first
					}
					b.Things("example", "Example", []connector.InboxThing{first}, nil, now, false)
					for _, move := range []connector.InboxThing{second, other, request} {
						b.Things("example", "Example", []connector.InboxThing{move}, nil, now, false)
						items := ledgertest.Look(b.book).Items()
						if len(items) != 1 {
							t.Fatalf("after %s got %d items", move.Last, len(items))
						}
						for _, it := range items {
							if !it.Open() || it.Last != request.Last || it.Tier != record.TierAction || it.Reason != request.Why || !it.UpdatedAt.Equal(request.At) {
								t.Fatalf("after %s: open=%v last=%s tier=%s reason=%s at=%v", move.Last, it.Open(), it.Last, it.Tier, it.Reason, it.UpdatedAt)
							}
						}
					}
				})
			}
		}
	}
}

func TestConnectorReplyOrderAfterReload(t *testing.T) {
	b := orderDesk()
	now := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	request := orderMove("request", now)
	id := ItemID("github", request.Thread, request.Last)
	collect := func(moves ...connector.InboxThing) {
		b.Things("github", "GitHub", moves, nil, now, false)
	}
	reload := func() *record.InboxItem {
		t.Helper()
		var restored record.InboxItem
		if err := json.Unmarshal(record.StateOf(ledgertest.Look(b.book).Items()[id]), &restored); err != nil {
			t.Fatal(err)
		}
		b = orderDesk()
		ledgertest.Look(b.book).Items()[id] = &restored
		return &restored
	}
	collect(request)
	it := reload()
	reply := orderMove("reply", now.Add(time.Second))
	reply.Done = connector.DoneReplied
	reply.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Position: "old", At: now.Add(-time.Minute)}
	collect(reply)

	if !it.Open() || it.OwnerResponse != nil {
		t.Fatal("stale reply evidence reached settlement")
	}
	reply.OwnerResponse = nil
	collect(reply)
	it = reload()
	collect(request, reply)

	if it.Open() || it.DoneBy != connector.DoneReplied || it.Count != 1 {
		t.Fatalf("later reply after reload: open=%v done=%s count=%d", it.Open(), it.DoneBy, it.Count)
	}
}

func TestConnectorLaterReplyFirstInBatch(t *testing.T) {
	b := orderDesk()
	now := time.Now()
	reply := orderMove("reply", now)
	reply.Done = connector.DoneReplied
	request := orderMove("request", now.Add(-time.Minute))
	b.Things("example", "Example", []connector.InboxThing{reply, request}, nil, now, false)
	it := ledgertest.Look(b.book).Items()[ItemID("example", request.Thread, request.Last)]
	if it == nil || it.Open() || it.DoneBy != connector.DoneReplied {
		t.Fatal("later reply did not settle the earlier request")
	}
}

func TestConnectorUnclassifiedMoveKeepsActionUntilTriage(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	for _, at := range []time.Time{now, {}} {
		t.Run(at.String(), func(t *testing.T) {
			b := orderDesk()
			first := orderMove("om_101", now)
			first.Kind, first.Why = "mention", "needs review"
			it := orderItem(b, b.Things("example", "", []connector.InboxThing{first}, nil, now, false)[0])
			next := first
			next.Last, next.At, next.Tier, next.Why = "om_102", at, "", ""
			next.Preview, next.Context = "Another request", "Please check the revision"
			next.Extra = &connectorwire.ThingExtra{RuleTier: record.TierAction}
			for _, want := range []int{1, 0} {
				changed := b.Things("example", "", []connector.InboxThing{next}, nil, now, false)
				if len(changed) != want || it.Last != next.Last || it.Preview != next.Preview || it.Context != next.Context ||
					it.Count != 2 || it.Tiered() || !it.Open() || it.Tier != record.TierAction || it.Reason != first.Why {
					t.Fatalf("changed=%d last=%s count=%d tier=%s tiered=%t open=%t", len(changed), it.Last, it.Count, it.Tier, it.Tiered(), it.Open())
				}
			}
			next.Tier, next.Why = connector.TierFYI, "reviewed"
			b.Things("example", "", []connector.InboxThing{next}, nil, now, false)
			if !it.Tiered() || it.Tier != record.TierFYI || it.Count != 2 {
				t.Fatal("the classification for the new position did not take effect")
			}
		})
	}
}

func TestConnectorSameTimeOwnerReply(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name, request, reply, target string
		settles                      bool
	}{
		{"later position", "99", "100", "", true},
		{"earlier position", "100", "99", "", false},
		{"explicit target", "om_101", "om_102", "om_101", true},
		{"other target", "101", "102", "100", false},
		{"opaque positions", "om_101", "om_102", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := orderDesk()
			request := orderMove(tc.request, now)
			request.Kind = "dm"
			it := orderItem(b, b.Things("example", "", []connector.InboxThing{request}, nil, now, false)[0])
			reply := request
			reply.Last, reply.Tier, reply.Done = tc.reply, "", connector.DoneReplied
			if tc.target != "" {
				reply.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, On: tc.target, At: now}
			}
			for i := range 2 {
				changed := b.Things("example", "", []connector.InboxThing{reply}, nil, now, false)
				if it.Open() == tc.settles || tc.settles && it.DoneBy != connector.DoneReplied ||
					it.Count != 1 || len(ledgertest.Look(b.book).Items()) != 1 || i == 1 && len(changed) != 0 {
					t.Fatalf("delivery %d: open=%t done=%s count=%d changes=%d", i, it.Open(), it.DoneBy, it.Count, len(changed))
				}
			}
		})
	}
}

func TestConnectorSameTimeReplyEvidenceRespectsSettlement(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name, position, target string
		at                     time.Time
		wantEvidence           bool
	}{
		{"later reply position", "102", "", now, true},
		{"explicit target", "opaque", "101", now, true},
		{"other target", "102", "100", now, false},
		{"earlier time", "102", "101", now.Add(-time.Second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := orderDesk()
			request := orderMove("101", now)
			it := orderItem(b, b.Things("example", "", []connector.InboxThing{request}, nil, now, false)[0])
			reply := orderMove("outgoing", now)
			reply.Done = connector.DoneReplied
			reply.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Position: tc.position, On: tc.target, At: tc.at}
			for i := range 2 {
				changed := b.Things("example", "", []connector.InboxThing{reply}, nil, now, false)
				if !it.Open() || (it.OwnerResponse != nil) != tc.wantEvidence || i == 1 && len(changed) != 0 {
					t.Fatalf("delivery %d: open=%t evidence=%v changes=%d", i, it.Open(), it.OwnerResponse, len(changed))
				}
			}
		})
	}
}

func TestConnectorOrderedBatch(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	current := orderMove("103", now)
	current.Kind, current.Preview = "dm", "Current request"
	current.LastIsPosition = true
	reply, old := current, current
	reply.Last, reply.Done = "102", connector.DoneReplied
	old.Last, old.Tier, old.Preview = "101", "", "Old request"
	for _, at := range []time.Time{now, {}} {
		old.At = at
		for _, batch := range [][]connector.InboxThing{{reply, current, old}, {current, old, reply}, {reply, old, current}} {
			t.Run(batch[0].Last+"-"+batch[1].Last+"-"+batch[2].Last+"/"+at.String(), func(t *testing.T) {
				b := orderDesk()
				b.Things("telegram", "", batch, nil, now, false)
				items := ledgertest.Look(b.book).Items()
				if len(items) != 1 {
					t.Fatalf("got %d rows", len(items))
				}
				for _, it := range items {
					if !it.Open() || it.Last != current.Last || it.Preview != current.Preview || it.Read {
						t.Fatalf("open=%t last=%s preview=%q read=%t", it.Open(), it.Last, it.Preview, it.Read)
					}
				}
			})
		}
	}
}

func TestConnectorOrderedReplay(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	current := orderMove("103", now)
	current.Kind, current.Preview, current.Context = "dm", "Current", "Current context"
	for _, at := range []time.Time{now, {}} {
		t.Run(at.String(), func(t *testing.T) {
			b := orderDesk()
			row := orderItem(b, b.Things("telegram", "", []connector.InboxThing{current}, nil, now, false)[0])
			var restored record.InboxItem
			if err := json.Unmarshal(record.StateOf(row), &restored); err != nil {
				t.Fatal(err)
			}
			b = orderDesk()
			ledgertest.Look(b.book).Items()[row.ID] = &restored
			old := current
			old.LastIsPosition = true
			old.Last, old.At, old.Read, old.Tier = "101", at, true, ""
			old.Preview, old.Context = "Old", "Old context"
			classified := old
			classified.Tier = connector.TierFYI
			for _, move := range []connector.InboxThing{old, current, old, current, classified} {
				b.Things("telegram", "", []connector.InboxThing{move}, nil, now, false)
				if restored.Last != current.Last || restored.Read || restored.Count != 1 || restored.Preview != current.Preview ||
					restored.Context != current.Context || !restored.UpdatedAt.Equal(now) || restored.Tier != record.TierAction ||
					!restored.Open() || len(ledgertest.Look(b.book).Items()) != 1 {
					t.Fatalf("after %s last=%s read=%t count=%d preview=%q context=%q tier=%s", move.Last, restored.Last, restored.Read, restored.Count, restored.Preview, restored.Context, restored.Tier)
				}
			}
		})
	}
}

func TestConnectorUnclassifiedCursorOrder(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct{ source, first, next string }{
		{"telegram", "99", "100"},
		{"telegram", "opaque", "101"},
		{"larkx", "70000001", "103"},
		{"example", "103", "101"},
	} {
		t.Run(tc.source+"/"+tc.first, func(t *testing.T) {
			b := orderDesk()
			move := orderMove(tc.first, now)
			move.Kind = "dm"
			move.LastIsPosition = tc.source == "telegram"
			it := orderItem(b, b.Things(tc.source, "", []connector.InboxThing{move}, nil, now, false)[0])
			move.Last, move.Tier = tc.next, ""
			b.Things(tc.source, "", []connector.InboxThing{move}, nil, now, false)
			if it.Last != tc.next || it.Count != 2 || it.Tiered() {
				t.Fatalf("last=%s count=%d tiered=%t", it.Last, it.Count, it.Tiered())
			}
			move.Tier = connector.TierFYI
			b.Things(tc.source, "", []connector.InboxThing{move}, nil, now, false)
			if !it.Tiered() || it.Tier != record.TierFYI || it.Count != 2 {
				t.Fatal("new message was not classified exactly once")
			}
		})
	}
}

func TestConnectorConflictingReplyPositions(t *testing.T) {
	b := orderDesk()
	now := time.Now().UTC().Truncate(time.Second)
	it := orderItem(b, b.Things("example", "", []connector.InboxThing{orderMove("103", now)}, nil, now, false)[0])
	reply := orderMove("104", now)
	reply.Done = connector.DoneReplied
	reply.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Position: "102", At: now}
	b.Things("example", "", []connector.InboxThing{reply}, nil, now, false)
	if !it.Open() || it.OwnerResponse == nil {
		t.Fatal("expected deferred evidence from the later Last")
	}
}

func TestConnectorPositionOptIn(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name, source, payload, want string
	}{
		{"legacy connector", "telegram", `{"last":"101"}`, "101"},
		{"mixed cursors", "larkx", `{"last":"101"}`, "101"},
		{"explicitly unordered", "example", `{"last":"101","last_is_position":false}`, "101"},
		{"declared position", "example", `{"last":"101","last_is_position":true}`, "103"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := orderDesk()
			current := orderMove("103", now)
			it := orderItem(b, b.Things(tc.source, "", []connector.InboxThing{current}, nil, now, false)[0])
			next := current
			next.Tier = ""
			if err := json.Unmarshal([]byte(tc.payload), &next); err != nil {
				t.Fatal(err)
			}
			b.Things(tc.source, "", []connector.InboxThing{next}, nil, now, false)
			if it.Last != tc.want || !it.Open() {
				t.Fatalf("last=%s open=%t", it.Last, it.Open())
			}
		})
	}
}

func orderItem(b *Desk, r ledger.Ref) *record.InboxItem {
	return ledgertest.Look(b.book).Step().Of(r)
}

func TestConnectorLowerTierPosition(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name    string
		at      time.Time
		last    string
		tier    connector.Tier
		advance bool
	}{
		{"equal time", now, "104", connector.TierFYI, true},
		{"missing time", time.Time{}, "104", connector.TierNoise, true},
		{"unknown order", now, "opaque", connector.TierFYI, false},
		{"older position", now, "102", connector.TierAction, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := orderDesk()
			request := orderMove("103", now)
			request.Kind, request.Preview, request.LastIsPosition = "dm", "Request", true
			row := orderItem(b, b.Things("example", "", []connector.InboxThing{request}, nil, now, false)[0])
			move := request
			move.At, move.Last, move.Tier = tc.at, tc.last, tc.tier
			move.Preview, move.Read = "Update", true
			b.Things("example", "", []connector.InboxThing{move}, nil, now, false)
			want, count := request, 1
			if tc.advance {
				want, count = move, 2
			}
			if row.Last != want.Last || row.Tier != string(want.Tier) || row.Preview != want.Preview || row.Count != count || row.Read != want.Read {
				t.Fatalf("last=%s tier=%s preview=%q count=%d read=%t", row.Last, row.Tier, row.Preview, row.Count, row.Read)
			}
		})
	}
}

func TestMoveAppliesProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Keep the source ranks alongside their wire representation. A zero
		// timestamp or an opaque ID supplies no ordering evidence.
		type move struct {
			rank, tick int
			opaque     bool
			thing      connector.InboxThing
		}
		draw := func() move {
			m := move{rank: rapid.IntRange(0, 120).Draw(t, "rank"), tick: rapid.IntRange(0, 3).Draw(t, "tick"), opaque: rapid.Bool().Draw(t, "opaque")}
			m.thing.Last = strconv.Itoa(m.rank)
			if m.opaque {
				m.thing.Last = rapid.SampledFrom([]string{"", "cursor", "id-42"}).Draw(t, "opaque ID")
			}
			if m.tick > 0 {
				m.thing.At = time.Unix(int64(m.tick), 0)
			}
			m.thing.LastIsPosition = rapid.Bool().Draw(t, "position")
			m.thing.Tier = rapid.SampledFrom([]connector.Tier{"", connector.TierAction, connector.TierFYI, connector.TierNoise}).Draw(t, "tier")
			return m
		}
		current := draw()
		for range 24 {
			next := draw()
			order := 0
			if current.tick*next.tick != 0 {
				order = next.tick - current.tick
			}
			if order == 0 && next.thing.LastIsPosition && !current.opaque && !next.opaque {
				order = next.rank - current.rank
			}
			downgrade := current.thing.Tier == connector.TierAction && (next.thing.Tier == connector.TierFYI || next.thing.Tier == connector.TierNoise)
			want := order > 0 || order == 0 && !downgrade
			open := &record.InboxItem{Last: current.thing.Last, UpdatedAt: current.thing.At, Tier: string(current.thing.Tier)}
			if got := moveApplies(open, next.thing); got != want {
				t.Fatalf("move %q -> %q: order=%d downgrade=%t got=%t", open.Last, next.thing.Last, order, downgrade, got)
			}
			if want {
				if next.thing.Tier == "" {
					next.thing.Tier = current.thing.Tier
				}
				current = next
			}
		}
	})
}
