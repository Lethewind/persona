package source

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type chainFlows struct{}

func (chainFlows) LoadBeside(context.Context) bool { return true }
func (chainFlows) Configure(context.Context)       {}
func (chainFlows) Handoffs(context.Context)        {}
func (chainFlows) ItemsLoaded(context.Context)     {}
func (chainFlows) Account() int                    { return 0 }
func (chainFlows) Forgotten(string)                {}
func (chainFlows) RuleVisibility(context.Context, bool) (inboxcontext.RuleVisSnapshot, bool) {
	return inboxcontext.RuleVisSnapshot{}, true
}

type chainEnv struct {
	d    *Desk
	book *ledger.Book
}

func newChainEnv() *chainEnv {
	book := ledger.New(botMentionCore{}, chainFlows{}, nil, nil, nil, nil, nil)
	return &chainEnv{d: NewDesk(book, nil, nil), book: book}
}

func (e *chainEnv) bare() *Pass { return e.d.At(ledgertest.Look(e.book).Step()) }
func (e *chainEnv) NoteTierLocked(it *record.InboxItem) {
	ledgertest.Look(e.book).Step().NoteTier(it)
}
func (e *chainEnv) Stored(it *record.InboxItem) { e.book.Stored(it) }

func chainMergeItem(at time.Time) *record.InboxItem {
	return &record.InboxItem{ID: "merge", Source: "chat", Kind: "group", Title: "Topic", Sender: "Alice", Count: 1, Last: "1",
		StartedAt: at, UpdatedAt: at, Connector: &assistantwire.InboxConnector{Thread: "thread", URL: "https://example.com/first"}}
}

func chainMergeMessages(from, to int) []assistantwire.InboxChainMessage {
	out := make([]assistantwire.InboxChainMessage, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, assistantwire.InboxChainMessage{Sender: "Alice", Text: fmt.Sprintf("message-%d", i)})
	}
	return out
}

func TestInboxChainMergesConsecutiveReceived(t *testing.T) {
	b := newChainEnv()
	at := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	it := chainMergeItem(at)
	it.Count, it.Last = 8, "8"
	b.bare().NoteReceived(it, Seen{}, chainMergeMessages(1, 8))

	prev := SeenOf(it)
	it.Count, it.Last, it.UpdatedAt = 13, "13", at.Add(time.Minute)
	it.Connector.URL = "https://example.com/second"
	b.bare().NoteReceived(it, prev, chainMergeMessages(9, 13))

	if len(it.Chain) != 1 || it.ChainSeq != 1 {
		t.Fatalf("merged chain: seq %d, %+v", it.ChainSeq, it.Chain)
	}
	e := it.Chain[0]
	wantText := i18n.T(i18n.En, "assistant-inbox_chain.received_from", i18n.Args{"count": 13, "sender": "Alice"})
	if e.ID != "c1" || e.Count != 13 || !e.At.Equal(it.UpdatedAt) || e.Sender != "Alice" || e.Text != wantText || e.Via != "chat" {
		t.Fatalf("merged entry: %+v", e)
	}
	if e.Link == nil || e.Link.URL != "https://example.com/first" {
		t.Fatalf("the first batch's link stays: %+v", e.Link)
	}
	if len(e.Messages) != 10 || e.Messages[0].Text != "message-4" || e.Messages[10-1].Text != "message-13" {
		t.Fatalf("newest messages: %+v", e.Messages)
	}
}

func TestInboxChainMergedReceivedClearsDifferentSender(t *testing.T) {
	b := newChainEnv()
	at := time.Now().Add(-time.Hour)
	it := chainMergeItem(at)
	b.bare().NoteReceived(it, Seen{}, chainMergeMessages(1, 1))
	prev := SeenOf(it)
	it.Count, it.Last, it.UpdatedAt, it.Sender = 2, "2", at.Add(time.Minute), "Bob"
	messages := chainMergeMessages(2, 2)
	messages[0].Sender = "Bob"
	b.bare().NoteReceived(it, prev, messages)

	e := it.Chain[0]
	wantText := i18n.T(i18n.En, "assistant-inbox_chain.received", i18n.Args{"count": 2})
	if len(it.Chain) != 1 || e.Sender != "" || e.Text != wantText {
		t.Fatalf("different senders: %+v", e)
	}
}

func TestInboxChainReceivedDoesNotMergeAcrossTriaged(t *testing.T) {
	b := newChainEnv()
	at := time.Now().Add(-time.Hour)
	it := chainMergeItem(at)
	it.Tier = record.TierAction
	b.bare().NoteReceived(it, Seen{}, chainMergeMessages(1, 1))
	b.NoteTierLocked(it)
	prev := SeenOf(it)
	it.Count, it.Last, it.UpdatedAt = 2, "2", at.Add(time.Minute)
	b.bare().NoteReceived(it, prev, chainMergeMessages(2, 2))

	if len(it.Chain) != 3 || it.Chain[0].Kind != record.ChainReceived || it.Chain[1].Kind != record.ChainTriaged || it.Chain[2].Kind != record.ChainReceived {
		t.Fatalf("separate batches: %+v", it.Chain)
	}
	if it.Chain[0].Via != "chat" || it.Chain[1].Via != record.ViaAssistant || it.Chain[2].Via != "chat" {
		t.Fatalf("via: %+v", it.Chain)
	}

	old := chainMergeItem(at)
	old.Count, old.Last, old.Tier = 2, "2", record.TierFYI
	synthesized := record.SynthesizedChain(i18n.En, old)
	if len(synthesized) != 2 || synthesized[0].Via != "chat" || synthesized[1].Via != record.ViaAssistant {
		t.Fatalf("synthesized via: %+v", synthesized)
	}
}

func TestInboxChainMergedMailKeepsFirstUID(t *testing.T) {
	b := newChainEnv()
	at := time.Now().Add(-time.Hour)
	it := &record.InboxItem{ID: "mail", Source: "mail", Kind: record.KindMail, Sender: "alice@example.com", Count: 1, Last: "3",
		UpdatedAt: at, Mail: &record.InboxMail{AccountID: "account", UIDs: []uint32{3}}}
	b.bare().NoteReceived(it, Seen{}, []assistantwire.InboxChainMessage{{Sender: "alice@example.com", Text: "first"}})
	prev := SeenOf(it)
	it.Count, it.Last, it.UpdatedAt, it.Sender = 2, "5", at.Add(time.Minute), "bob@example.com"
	it.Mail.UIDs = []uint32{3, 5}
	b.bare().NoteReceived(it, prev, []assistantwire.InboxChainMessage{{Sender: "bob@example.com", Text: "second"}})

	if len(it.Chain) != 1 {
		t.Fatalf("mail chain: %+v", it.Chain)
	}
	e := it.Chain[0]
	wantText := i18n.T(i18n.En, "assistant-inbox_chain.received_mail", i18n.Args{"count": 2})
	if e.Count != 2 || e.Link == nil || e.Link.UID != 3 || e.Text != wantText || len(e.Messages) != 2 {
		t.Fatalf("merged mail: %+v", e)
	}
}

func TestInboxChainMergeDoesNotGrowFullChain(t *testing.T) {
	b := newChainEnv()
	at := time.Now().Add(-time.Hour)
	it := chainMergeItem(at)
	it.Count, it.Last, it.ChainSeq = 2, "2", record.ChainMax
	it.Chain = make([]record.InboxChainEntry, record.ChainMax)
	for i := 0; i < record.ChainMax-1; i++ {
		it.Chain[i] = record.InboxChainEntry{ID: fmt.Sprintf("c%d", i+1), Kind: record.ChainSent, At: at.Add(-time.Hour)}
	}
	it.Chain[record.ChainMax-1] = record.InboxChainEntry{ID: "c50", Kind: record.ChainReceived, Count: 1, Sender: "Alice", At: at.Add(-time.Minute),
		Link: &record.InboxChainLink{Type: record.LinkSource, URL: "https://example.com/first"}}
	b.bare().NoteReceived(it, SeenOf(&record.InboxItem{Last: "1", Count: 1}), chainMergeMessages(2, 2))

	if len(it.Chain) != record.ChainMax || it.ChainSeq != record.ChainMax {
		t.Fatalf("full chain grew: len %d, seq %d", len(it.Chain), it.ChainSeq)
	}
	if e := it.Chain[record.ChainMax-1]; e.ID != "c50" || e.Count != 2 {
		t.Fatalf("last entry: %+v", e)
	}
}

func TestInboxChainMergedLarkKeepsFirstPosition(t *testing.T) {
	b := newChainEnv()
	at := time.Now().Add(-time.Hour)
	it := &record.InboxItem{ID: "lark:1", Source: "lark", Kind: "dm", Title: "Alice", Sender: "Alice", Count: 3, Last: "102",
		StartedAt: at, UpdatedAt: at, Lark: &assistantwire.InboxLark{FeedID: "f", StartPosition: "100"}}
	b.bare().NoteReceived(it, Seen{}, chainMergeMessages(1, 3))
	if e := it.Chain[0]; e.Link == nil || e.Link.Position != "100" || e.Count != 3 {
		t.Fatalf("first batch: %+v", e)
	}
	prev := SeenOf(it)
	it.Count, it.Last, it.UpdatedAt = 5, "104", at.Add(time.Minute)
	b.bare().NoteReceived(it, prev, chainMergeMessages(4, 5))
	if len(it.Chain) != 1 {
		t.Fatalf("the batches did not merge: %+v", it.Chain)
	}
	e := it.Chain[0]
	// The latest batch alone would start at 103; the run keeps where it began.
	if e.Count != 5 || e.Link == nil || e.Link.Position != "100" {
		t.Fatalf("merged entry: %+v, link %+v", e, e.Link)
	}
}

func TestInboxChainMergedReceivedSenderStaysCleared(t *testing.T) {
	b := newChainEnv()
	at := time.Now().Add(-time.Hour)
	it := chainMergeItem(at)
	b.bare().NoteReceived(it, Seen{}, chainMergeMessages(1, 1))
	prev := SeenOf(it)
	it.Count, it.Last, it.UpdatedAt, it.Sender = 2, "2", at.Add(time.Minute), "Bob"
	b.bare().NoteReceived(it, prev, []assistantwire.InboxChainMessage{{Sender: "Bob", Text: "b"}})
	prev = SeenOf(it)
	it.Count, it.Last, it.UpdatedAt, it.Sender = 3, "3", at.Add(2*time.Minute), "Alice"
	b.bare().NoteReceived(it, prev, []assistantwire.InboxChainMessage{{Sender: "Alice", Text: "a"}})
	e := it.Chain[0]
	if len(it.Chain) != 1 || e.Sender != "" || e.Text != i18n.T(i18n.En, "assistant-inbox_chain.received", i18n.Args{"count": 3}) {
		t.Fatalf("sender came back: %+v", e)
	}
}

func TestInboxChainOldConsecutiveReceivedsStay(t *testing.T) {
	b := newChainEnv()
	at := time.Now().Add(-time.Hour)
	it := &record.InboxItem{ID: "old", Source: "chat", Kind: "group", Sender: "Alice", Count: 3, Last: "3", StartedAt: at, UpdatedAt: at,
		ChainSeq: 2, Chain: []record.InboxChainEntry{
			{ID: "c1", Kind: record.ChainReceived, Count: 1, Sender: "Alice", At: at},
			{ID: "c2", Kind: record.ChainReceived, Count: 2, Sender: "Alice", At: at.Add(time.Minute)},
		}}
	prev := SeenOf(it)
	it.Count, it.Last, it.UpdatedAt = 5, "5", at.Add(2*time.Minute)
	b.bare().NoteReceived(it, prev, chainMergeMessages(4, 5))
	if len(it.Chain) != 2 || it.Chain[0].Count != 1 || it.Chain[1].ID != "c2" || it.Chain[1].Count != 4 {
		t.Fatalf("old run rewritten: %+v", it.Chain)
	}
}

func TestInboxChainMergesIntoSynthesizedReceived(t *testing.T) {
	b := newChainEnv()
	at := time.Now().Add(-time.Hour)
	old := &record.InboxItem{ID: "pre", Source: "chat", Kind: "group", Title: "Topic", Sender: "Alice", Count: 2, Last: "2",
		StartedAt: at, UpdatedAt: at, Connector: &assistantwire.InboxConnector{Thread: "t"}}
	b.Stored(old)
	if len(old.Chain) != 1 || old.Chain[0].Via != "chat" {
		t.Fatalf("backfill: %+v", old.Chain)
	}
	prev := SeenOf(old)
	old.Count, old.Last, old.UpdatedAt = 4, "4", at.Add(time.Minute)
	b.bare().NoteReceived(old, prev, chainMergeMessages(3, 4))
	if len(old.Chain) != 1 || old.ChainSeq != 1 {
		t.Fatalf("backfilled entry not merged into: seq %d, %+v", old.ChainSeq, old.Chain)
	}
	if e := old.Chain[0]; e.ID != "c1" || e.Count != 4 || len(e.Messages) != 2 {
		t.Fatalf("merged backfill: %+v", e)
	}
}
