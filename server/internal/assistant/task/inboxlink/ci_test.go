package inboxlink

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

// Only the item its supervisor was told of counts, not one that is merely there, another task's, or a newer failure that
// took its row.
func TestToldCINamesTheItemThatWasTold(t *testing.T) {
	b := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	it := &record.InboxItem{ID: "ci", Kind: "ci_failed", Last: "pr-ci:first", Agent: &record.InboxAgent{TodoID: "task"}}
	b.Publish(it.ID, it)
	l := ruledLinker(b)
	if l.ToldCI("task", "first") {
		t.Fatal("an item nobody was told of counts as told")
	}
	it.Agent.SignalUpTo(1, it.Last)
	it.Last = "pr-ci:second"
	if !l.ToldCI("task", "first") || l.ToldCI("task", "second") || l.ToldCI("other", "first") {
		t.Fatal("told of another item, or another task")
	}
}
