package source

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/i18n"
)

// fixedCore is a hub with a clock that stands still and a language.
type fixedCore struct {
	ledger.Core
	now time.Time
}

func (c fixedCore) Now() time.Time { return c.now }
func (fixedCore) Lang() i18n.Lang  { return i18n.En }

// Two pull requests can fail on one branch, whose thread they share. A failure moves only its own pull request's item.
func TestCIFailuresOfOneBranchStayWithTheirPullRequest(t *testing.T) {
	const first, second = "https://github.com/example/app/pull/12", "https://github.com/example/app/pull/13"
	now := time.Now().UTC()
	saved := func(id, url string, at time.Time) *record.InboxItem {
		it := &record.InboxItem{ID: id, Source: "github", Count: 1}
		FillConnector(it, platformtest.CINotification("github", url, at).Sources[0].Things[0])
		return it
	}
	a, b := saved("first", first, now.Add(-2*time.Minute)), saved("second", second, now.Add(-time.Minute))
	book := ledger.New(fixedCore{now: now}, nil, nil, nil, nil, nil, nil)
	ledgertest.Look(book).SetItems(map[string]*record.InboxItem{a.ID: a, b.ID: b})
	was, move := b.Last, platformtest.CINotification("github", first, now).Sources[0].Things
	NewDesk(book, nil, nil).Things("github", "GitHub", move, nil, now, false)
	if a.Last != move[0].Last || b.Last != was || len(ledgertest.Look(book).Items()) != 2 {
		t.Fatalf("first at %s, second at %s: the failure of the first pull request is %s", a.Last, b.Last, move[0].Last)
	}
}
