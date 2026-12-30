package inboxlink

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type chainSignalEnv struct {
	d    *source.Desk
	book *ledger.Book
}

func newChainSignalEnv() *chainSignalEnv {
	book := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	return &chainSignalEnv{d: source.NewDesk(book, nil, nil), book: book}
}

func (e *chainSignalEnv) bare() *source.Pass { return e.d.At(ledgertest.Look(e.book).Step()) }

func chainSignalMessages(from, to int) []assistantwire.InboxChainMessage {
	out := make([]assistantwire.InboxChainMessage, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, assistantwire.InboxChainMessage{Sender: "Alice", Text: "m"})
	}
	return out
}

func chainSignalItem(at time.Time) *record.InboxItem {
	return &record.InboxItem{ID: "merge", Source: "chat", Kind: "dm", Title: "Topic", Sender: "Alice", Count: 1, Last: "1",
		StartedAt: at, UpdatedAt: at}
}

func signaledCount(it *record.InboxItem) int {
	count, _ := it.Agent.Signaled()
	return count
}

func TestInboxChainMergeSupervisorCounts(t *testing.T) {
	b := newChainSignalEnv()
	at := time.Now().Add(-time.Hour)
	it := chainSignalItem(at)
	it.Kind = "dm"
	it.Agent = &record.InboxAgent{TodoID: "todo"}
	b.bare().NoteReceived(it, source.Seen{}, chainSignalMessages(1, 1))
	if got, ok := NewsOf(it, true); !ok || got.Inbox() == nil || got.Inbox().Count != 1 || signaledCount(it) != 1 {
		t.Fatalf("first signal: %+v, ok %v, watermark %d", got.Inbox(), ok, signaledCount(it))
	}

	prev := source.SeenOf(it)
	it.Count, it.Last, it.UpdatedAt = 3, "3", at.Add(time.Minute)
	b.bare().NoteReceived(it, prev, chainSignalMessages(2, 3))
	if len(it.Chain) != 1 {
		t.Fatalf("batches did not merge: %+v", it.Chain)
	}
	if got, ok := NewsOf(it, false); !ok || got.Inbox() == nil || got.Inbox().Count != 2 || signaledCount(it) != 3 {
		t.Fatalf("merged signal: %+v, ok %v, watermark %d", got.Inbox(), ok, signaledCount(it))
	}

	it.Agent.SignalUpTo(it.Count, it.Last) // as loading a stored item leaves it (inboxBook.stored)
	prev = source.SeenOf(it)
	it.Count, it.Last, it.UpdatedAt = 5, "5", at.Add(2*time.Minute)
	b.bare().NoteReceived(it, prev, chainSignalMessages(4, 5))
	if got, ok := NewsOf(it, false); !ok || got.Inbox() == nil || got.Inbox().Count != 2 || signaledCount(it) != 5 {
		t.Fatalf("first signal after loading: %+v, ok %v, watermark %d", got.Inbox(), ok, signaledCount(it))
	}
}

func TestInboxChainMergeSupervisorMailCountFalls(t *testing.T) {
	it := &record.InboxItem{ID: "mail:1", Source: "mail", Kind: record.KindMail, Count: 5, Last: "5"}
	if _, seq := it.ReceivedSince(0, false); seq != 5 {
		t.Fatalf("watermark %d", seq)
	}
	it.Count, it.Last = 3, "6" // two mails read elsewhere, one new
	if n, seq := it.ReceivedSince(5, false); n != 1 || seq != 3 {
		t.Fatalf("after the count fell: %d messages, watermark %d", n, seq)
	}
}
