package ledger

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

var benchSizes = []int{1000, 4000}

// benchItems are n stored rows, one a minute back from now: chats and code threads in turn, one in four open, each with
// some conversation text and a chain, one in eight with an agent's draft.
func benchItems(n int, now time.Time) []*item {
	text := strings.Repeat("a line of the conversation as the model reads it\n", 40)
	items := make([]*item, n)
	for i := range items {
		at := now.Add(-time.Duration(i) * time.Minute)
		it := &item{
			ID: fmt.Sprintf("row:%06d", i), Source: "chat", Kind: record.KindMention, Title: fmt.Sprintf("Chat %d", i),
			Sender: fmt.Sprintf("Person %d", i%50), Preview: fmt.Sprintf("please look at run %d before tonight", i),
			Summary: "a short summary of the thread", Tier: record.TierFYI, Count: 3, StartedAt: at.Add(-time.Hour), UpdatedAt: at,
			Last: fmt.Sprintf("m%d", i), Context: text, Meta: json.RawMessage(`{"messages":["m1","m2","m3"],"group":"g1"}`),
			Connector: &assistantwire.InboxConnector{Thread: fmt.Sprintf("t%d", i), Label: "Mention", CanReply: true, Tags: []connectorwire.Tag{
				{Key: "chat", Name: fmt.Sprintf("Chat %d", i), Value: fmt.Sprintf("c%d", i)},
				{Key: "sender", Name: fmt.Sprintf("Person %d", i%50), Value: fmt.Sprintf("p%d", i%50)},
			}},
		}
		if i%2 == 1 {
			it.Source, it.Kind, it.Connector.Label = "code", "review_requested", "Review requested"
			it.Connector.URL = "https://example.com/pull/1"
		}
		for c := range 6 {
			it.Chain = append(it.Chain, record.InboxChainEntry{ID: fmt.Sprintf("c%d", c+1), At: at, Kind: record.ChainReceived,
				Text: "New message", Sender: it.Sender, Count: 1, Messages: []assistantwire.InboxChainMessage{{Sender: it.Sender, Text: "hello"}}})
		}
		it.ChainSeq = len(it.Chain)
		if i%4 != 0 {
			it.DoneAt, it.DoneBy = &at, "user"
		}
		if i%8 == 0 {
			it.Agent = &record.InboxAgent{State: record.AgentDrafted, MachineID: "m", SessionID: fmt.Sprintf("s%d", i), StartedAt: &at, Of: it.Last}
			it.Handling = &assistantwire.InboxHandling{Owner: record.HandlingOwner, State: record.HandlingDone, MachineID: "m", SessionID: it.Agent.SessionID}
		}
		items[i] = it
	}
	return items
}

// BenchmarkCloneItems copies every stored row once.
func BenchmarkCloneItems(b *testing.B) {
	for _, n := range benchSizes {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			items := benchItems(n, time.Now())
			b.ReportAllocs()
			for b.Loop() {
				for _, it := range items {
					_ = inboxread.Clone(*it)
				}
			}
		})
	}
}

// BenchmarkBookList lists the book: its open rows and the newest ListDone of the others.
func BenchmarkBookList(b *testing.B) {
	for _, n := range benchSizes {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			now := time.Now()
			bk, h, _ := loaded(b, benchItems(n, now)...)
			h.now = now
			if got := len(bk.List(NewListQuery(true)).Items()); got < n/4 {
				b.Fatalf("%d rows listed of %d", got, n)
			}
			b.ReportAllocs()
			for b.Loop() {
				_ = bk.List(NewListQuery(true))
			}
		})
	}
}
