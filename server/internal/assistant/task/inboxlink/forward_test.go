package inboxlink

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/i18n"
)

type reachCore struct{}

func (reachCore) Store() platform.Store { return nil }
func (reachCore) Now() time.Time        { return time.Now() }
func (reachCore) Lang() i18n.Lang       { return i18n.ZhHans }
func (reachCore) Logf(string, ...any)   {}

func reachBook(t *testing.T, it *record.InboxItem) *ledger.Book {
	t.Helper()
	b := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	b.Publish(it.ID, it)
	return b
}

func forwardRef(b *ledger.Book, it *record.InboxItem) ledger.Ref {
	var r ledger.Ref
	b.Step(func(st *ledger.Step) { r = st.Ref(it) })
	return r
}

// Reached advances the supervisor cursor only while the same item, last version and task are still current.
func TestReachedAdvancesTheCursorForTheSameItemAndTask(t *testing.T) {
	it := &record.InboxItem{ID: "github:pr1", Last: "c1", Count: 3,
		Agent: &record.InboxAgent{TodoID: "task-1"}}
	b := reachBook(t, it)
	f := Forward{ref: forwardRef(b, it), snap: inboxread.Clone(*it)}

	ruledLinker(b).Reached(f, "task-1")
	if n, last := it.Agent.Signaled(); n != 3 || last != "c1" {
		t.Fatalf("cursor = %d %q, want 3 c1", n, last)
	}

	// A stale pointer must not move the current item's cursor.
	it2 := &record.InboxItem{ID: "github:pr1", Last: "c2", Count: 4,
		Agent: &record.InboxAgent{TodoID: "task-1"}}
	b.Publish(it2.ID, it2)
	stale := Forward{ref: forwardRef(b, it), snap: inboxread.Clone(*it)}
	ruledLinker(b).Reached(stale, "task-1")
	if n, _ := it2.Agent.Signaled(); n != 0 {
		t.Fatalf("the old pointer moved the new item's cursor to %d", n)
	}

	// The current item for another task must not be advanced for this forward.
	current := Forward{ref: forwardRef(b, it2), snap: inboxread.Clone(*it2)}
	ruledLinker(b).Reached(current, "task-other")
	if n, last := it2.Agent.Signaled(); n != 0 || last != "" {
		t.Fatalf("another task moved the cursor: %d %q", n, last)
	}

	// The matching current item and task advances it.
	ruledLinker(b).Reached(current, "task-1")
	if n, last := it2.Agent.Signaled(); n != 4 || last != "c2" {
		t.Fatalf("cursor = %d %q, want 4 c2", n, last)
	}
}
