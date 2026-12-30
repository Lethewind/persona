package source

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

type trustCore struct{}

func (trustCore) Store() platform.Store { return nil }
func (trustCore) Now() time.Time        { return time.Now() }
func (trustCore) Lang() i18n.Lang       { return i18n.Lang("en") }
func (trustCore) Logf(string, ...any)   {}

func trustDesk(items ...*record.InboxItem) (*Desk, *ledger.Book) {
	book := ledger.New(trustCore{}, nil, nil, nil, nil, nil, nil)
	for _, it := range items {
		ledgertest.Look(book).Items()[it.ID] = it
	}
	return NewDesk(book, nil, nil), book
}

func marker(v bool) *bool { return &v }

// An event write can only lower trust: an untrusted source writing a trusted item clears it, and a trusted source
// writing an untrusted item does not upgrade it.
func TestGroupWriteTrustOnlyDowngrades(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name          string
		existingTrust bool
		sourceTrust   bool
		wantTrust     bool
	}{
		{"untrusted writes trusted", true, false, false},
		{"trusted writes untrusted", false, true, false},
		{"trusted writes trusted", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			existing := &record.InboxItem{
				ID: "evt1", Source: "example", Last: "m1", Tier: record.TierAction,
				SourceTrusted: marker(tc.existingTrust),
				Group:         &assistantwire.InboxGroup{Connector: "example", Thread: "chat:g"},
				Connector:     &assistantwire.InboxConnector{Thread: "chat:g"},
			}
			d, _ := trustDesk(existing)
			src := assistantwire.InboxSource{ID: "example", Trusted: tc.sourceTrust}
			thing := connector.InboxThing{ID: "evt1", Thread: "chat:g", Kind: "group", Last: "m2", At: now}
			g := d.Grouping(src, thing, ModelPlan(Plan("evt1", "m2")), false)
			got := g.Put(Plan("evt1", "m2"), connector.GroupAppend{}, thing)
			if got == (ledger.Ref{}) {
				t.Fatal("Put returned zero ref")
			}
			gotItem := ledgertest.Look(d.book).Step().Of(got)
			if gotItem == nil || gotItem.SourceTrusted == nil || *gotItem.SourceTrusted != tc.wantTrust {
				t.Fatalf("marker = %+v, want %v", gotItem, tc.wantTrust)
			}
		})
	}
}

// A trusted collection must not merge into an open item written by an untrusted source even with the same source and
// thread: the mismatch creates a separate item and never changes the old marker.
func TestApplyConnectorSeparatesTrustStates(t *testing.T) {
	old := &record.InboxItem{
		ID: "old", Source: "example", Last: "m1", Tier: record.TierAction,
		SourceTrusted: marker(false),
		Connector:     &assistantwire.InboxConnector{Thread: "t1"},
	}
	d, book := trustDesk(old)
	now := time.Now()
	d.collect(func(b *Pass) {
		b.ApplyConnector("example", "Example", []connector.InboxThing{
			{Thread: "t1", Last: "m2", Kind: "dm", Title: "hi", At: now},
		}, now, true)
	})
	var items []*record.InboxItem
	for _, it := range ledgertest.Look(book).Items() {
		if it.Source == "example" {
			items = append(items, it)
		}
	}
	if len(items) != 2 {
		t.Fatalf("want separate trusted and untrusted items, got %d: %+v", len(items), items)
	}
	if old.SourceTrusted == nil || *old.SourceTrusted {
		t.Fatalf("the old untrusted item must stay false: %+v", old.SourceTrusted)
	}
	var foundTrusted bool
	for _, it := range items {
		if it.ID != "old" && it.SourceTrusted != nil && *it.SourceTrusted {
			foundTrusted = true
		}
	}
	if !foundTrusted {
		t.Fatal("the new trusted item must be stamped true")
	}
}

// Across random trusted/untrusted collections of the same source and thread, items never merge across trust states and
// an item created untrusted is never upgraded by a later collection.
func TestTrustSeparationRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		d, book := trustDesk()
		now := time.Now()
		createdTrusted := map[string]bool{}
		for i := 0; i < 12; i++ {
			trusted := rapid.Bool().Draw(rt, "trusted")
			last := fmt.Sprintf("m%d", i)
			d.collect(func(b *Pass) {
				b.ApplyConnector("example", "Example", []connector.InboxThing{
					{Thread: "t1", Last: last, Kind: "dm", Title: "hi", At: now.Add(time.Duration(i) * time.Second)},
				}, now.Add(time.Duration(i)*time.Second), trusted)
			})
			// Record the item this collection created.
			for _, it := range ledgertest.Look(book).Items() {
				if it.Source == "example" && it.Connector != nil && it.Connector.Thread == "t1" && it.Last == last {
					createdTrusted[it.ID] = trusted
				}
			}
			for _, it := range ledgertest.Look(book).Items() {
				if it.Source != "example" || it.Connector == nil || it.Connector.Thread != "t1" {
					continue
				}
				if got := it.FromTrustedSource(); got != createdTrusted[it.ID] {
					rt.Fatalf("item %s trust=%v want %v after mixed collections", it.ID, got, createdTrusted[it.ID])
				}
			}
		}

		// Merge, follow-update and Undo of same-source untrusted members must never leave a marker true once their
		// body is in the survivor.
		for i := 0; i < 8; i++ {
			token := fmt.Sprintf("untrusted-body-%d", i)
			sameBody := rapid.Bool().Draw(rt, "same-body")
			body := token
			if sameBody {
				body = "survivor body"
			}
			// Generate both an explicit false marker and an un-backfillable legacy row (nil marker, no connector block).
			markerKind := rapid.SampledFrom([]string{"explicit-false", "legacy-nil-plugin"}).Draw(rt, "marker-kind")
			memConnector := &assistantwire.InboxConnector{Thread: "t1"}
			memTrust := marker(false)
			if markerKind == "legacy-nil-plugin" {
				memTrust = nil
				memConnector = nil
			}
			sv := &record.InboxItem{
				ID: fmt.Sprintf("sv-%d", i), Source: "example", Kind: "dm", Tier: record.TierAction,
				Context: "survivor body", SourceTrusted: marker(true),
				StartedAt: now, UpdatedAt: now, Connector: &assistantwire.InboxConnector{Thread: "t1"},
			}
			mem := &record.InboxItem{
				ID: fmt.Sprintf("mem-%d", i), Source: "example", Kind: "dm", Tier: record.TierAction,
				Context: body, SourceTrusted: memTrust,
				StartedAt: now, UpdatedAt: now, Connector: memConnector,
			}
			wantDowngrade := !mem.FromTrustedSource()
			ledgertest.Look(book).Items()[sv.ID] = sv
			ledgertest.Look(book).Items()[mem.ID] = mem
			d.collect(func(b *Pass) {
				book.MergeKeeping([]*record.InboxItem{sv, mem}, now, sv)
				if rapid.Bool().Draw(rt, "follow") {
					mem.MergedInto = sv.ID
					mem.UpdatedAt = now.Add(time.Minute)
					if !sameBody {
						mem.Context = token + "-follow"
					}
					book.FollowMerged([]*record.InboxItem{mem}, now.Add(time.Minute))
				}
				if rapid.Bool().Draw(rt, "undo") {
					book.Unmerge(sv, now)
				}
			})
			if wantDowngrade && sv.FromTrustedSource() {
				rt.Fatalf("survivor stayed trusted after same-source untrusted member (%s, sameBody=%v): %s", markerKind, sameBody, sv.Context)
			}
			if !sameBody && strings.Contains(sv.Context, token) && sv.FromTrustedSource() {
				rt.Fatalf("survivor stayed trusted after same-source untrusted body: %s", sv.Context)
			}
		}
	})
}

// A replay must not recover an untrusted plugin row that claimed the same source, thread and message id as a real
// trusted item (group write-back can create such a row with Extra.Source=larkcli and the real Thread/Last).
func TestGatherReplaySelectsOnlyMatchingTrust(t *testing.T) {
	now := time.Now()
	trusted := &record.InboxItem{
		ID: "real", Source: "larkcli", Kind: "bot_handoff", Last: "om1", Tier: record.TierAction,
		SourceTrusted: marker(true), Connector: &assistantwire.InboxConnector{Thread: "chat:1"},
	}
	spoof := &record.InboxItem{
		ID: "spoof", Source: "larkcli", Kind: "bot_handoff", Last: "om1", Tier: record.TierAction,
		SourceTrusted: marker(false), Connector: &assistantwire.InboxConnector{Thread: "chat:1"},
	}
	d, _ := trustDesk(trusted, spoof)
	d.Begin(true, false, EntityStates{})
	round := assistantwire.InboxRound{Replay: true, Sources: []assistantwire.InboxSource{{
		ID: "larkcli", Trusted: true,
		Things: []connector.InboxThing{{Thread: "chat:1", Last: "om1"}},
	}}}
	d.Gather(round, nil, now)
	collected := d.Finish(nil, EntityStates{}, now)
	got := map[string]bool{}
	for _, m := range collected.Recovered() {
		got[m.ID()] = true
	}
	if !got["real"] || got["spoof"] {
		t.Fatalf("recovered=%v, want only the trusted row", got)
	}
}

// A trusted pure-Feishu replay still selects its row when the cursor hits only via LastAlias (HoldsLast).
func TestGatherReplaySelectsTrustedAliasLast(t *testing.T) {
	now := time.Now()
	it := &record.InboxItem{
		ID: "real", Source: "larkcli", Kind: "bot_handoff", Last: "om-new", LastAlias: "om-old", Tier: record.TierAction,
		SourceTrusted: marker(true), Connector: &assistantwire.InboxConnector{Thread: "chat:1"},
	}
	d, _ := trustDesk(it)
	d.Begin(true, false, EntityStates{})
	round := assistantwire.InboxRound{Replay: true, Sources: []assistantwire.InboxSource{{
		ID: "larkcli", Trusted: true,
		Things: []connector.InboxThing{{Thread: "chat:1", Last: "om-old"}},
	}}}
	d.Gather(round, nil, now)
	collected := d.Finish(nil, EntityStates{}, now)
	var ids []string
	for _, m := range collected.Recovered() {
		ids = append(ids, m.ID())
	}
	if len(ids) != 1 || ids[0] != "real" {
		t.Fatalf("recovered=%v, want [real] via LastAlias", ids)
	}
}
