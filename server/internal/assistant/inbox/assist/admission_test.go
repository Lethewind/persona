package assist

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/i18n"
)

type admitCore struct{}

func (admitCore) Store() platform.Store { return nil }
func (admitCore) Now() time.Time        { return time.Now() }
func (admitCore) Lang() i18n.Lang       { return i18n.ZhHans }
func (admitCore) Logf(string, ...any)   {}

type admitHost struct{}

func (admitHost) OwnerActive(string, time.Time, time.Time) {}
func (admitHost) Claim(string) string                      { return "" }

func admitSorter(t *testing.T) (*Sorter, *ledger.Book) {
	t.Helper()
	b := ledger.New(admitCore{}, nil, nil, nil, nil, nil, nil)
	desk := source.NewDesk(b, admitHost{}, nil)
	return NewSorter(b, desk, &triagepace.Book{}), b
}

func admitItem(id, last string) *record.InboxItem {
	return &record.InboxItem{ID: id, Source: "mail", Kind: record.KindMail, Last: last, Context: "周报",
		UpdatedAt: time.Now(), Mail: &record.InboxMail{AccountID: "acc1"}}
}

func admitRef(b *ledger.Book, it *record.InboxItem) ledger.Ref {
	var r ledger.Ref
	b.Step(func(st *ledger.Step) { r = st.Ref(it) })
	return r
}

func admit(s *Sorter, b *ledger.Book, it *record.InboxItem) Admission {
	round := b.BeginRound(false)
	a := s.Admit(round, []ledger.Ref{admitRef(b, it)}, []Verdict{{}}, source.EntityStates{})
	b.EndRound()
	return a
}

// A stale verdict for an id a newer round already admitted and the user filed is skipped before it publishes or writes;
// an id absent from the inbox is admitted as before (#43790).
func TestAdmitSkipsAnItemTheUserFiledInANewerRound(t *testing.T) {
	s, b := admitSorter(t)
	newer := admitItem("mail:1", "b")
	if a := admit(s, b, newer); len(a.Writes()) != 1 {
		t.Fatalf("the newer round admission returned %d writes", len(a.Writes()))
	}
	if _, err := b.StageDone(newer.ID, true, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	older := admitItem("mail:1", "a")
	if a := admit(s, b, older); len(a.Writes()) != 0 {
		t.Fatalf("the stale round wrote %d items over the filed one", len(a.Writes()))
	}
	var cur *record.InboxItem
	b.Step(func(st *ledger.Step) { cur = st.Item(newer.ID) })
	if cur != newer || cur.DoneBy != "user" || cur.DoneAt == nil {
		t.Fatalf("the filed item changed in memory: %+v", cur)
	}

	// The same object as the current entry is admitted as before, so a re-answer for it still applies.
	if a := admit(s, b, newer); len(a.Writes()) != 1 {
		t.Fatalf("the current pointer was not admitted: %d writes", len(a.Writes()))
	}

	other := admitItem("mail:2", "c")
	if a := admit(s, b, other); len(a.Writes()) != 1 {
		t.Fatalf("an id absent from the inbox was not admitted: %d writes", len(a.Writes()))
	}
}

// Sort settles an item read elsewhere only while it is still open: an item the user filed while the model thought
// stays filed by the user instead of being marked read (#43790).
func TestSortDoesNotOverwriteAUserFiledItem(t *testing.T) {
	v := NewVerdict(record.TierFYI, "fyi", "r", false, "")
	s, b := admitSorter(t)
	filed := admitItem("mail:1", "a")
	filed.Read, filed.Tier = true, record.TierFYI
	b.Publish(filed.ID, filed)
	if _, err := b.StageDone(filed.ID, true, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.Sort(admitRef(b, filed), "a", v, time.Now())
	if filed.DoneBy != "user" {
		t.Fatalf("user filing overwritten by sort: DoneBy=%q", filed.DoneBy)
	}

	read := admitItem("mail:2", "a")
	read.Read, read.Tier = true, record.TierFYI
	b.Publish(read.ID, read)
	s.Sort(admitRef(b, read), "a", v, time.Now())
	if read.DoneBy != "read" {
		t.Fatalf("an open read item should be settled as read, DoneBy=%q", read.DoneBy)
	}
}
