package codexstart_test

import (
	"errors"
	"testing"
	"testing/synctest"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

// Whatever the pane, Codex and whoever may use the session do, an unused start is forgotten exactly when it was put away: its pane
// closed, nobody used the session at any look, and Codex archived the thread or took no longer to answer than it may. It is never
// forgotten twice, a turn there is never stopped, and nothing is archived before the pane is closed or once the session is used.
func TestRapidCloseUnusedForgetsOnlyWhatItPutAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type virtualTB struct{ *testing.T }
		rapid.Check(virtualTB{t}, func(rt *rapid.T) {
			closeErr := rapid.SampledFrom([]error{nil, &herdr.Error{Code: "pane_not_found"}, errors.New("herdr is gone")}).Draw(rt, "close")
			looks := rapid.SliceOfN(rapid.Bool(), 0, 4).Draw(rt, "used")
			// At most one failed archive; one that never answers is TestCodexStartRefusedItsFirstMessageLeavesNothing's.
			archives := rapid.SliceOfN(rapid.SampledFrom([]error{errTurnRuns, errors.New("Codex is gone")}), 0, 1).Draw(rt, "archive")
			used := func() bool {
				if len(looks) == 0 {
					return false
				}
				u := looks[0]
				looks = looks[1:]
				return u
			}
			var sawUse, closed, archived bool
			looked := func() bool { u := used(); sawUse = sawUse || u; return u }
			org := &stubOrganizer{closeErr: closeErr}
			forgot := 0
			p := &failedSession{archives: archives}
			p.onAsk = func() {
				closed = org.closed > 0
				if sawUse || !closed {
					rt.Fatalf("archived with the pane closed %v, the session used %v", closed, sawUse)
				}
				archived = len(p.archives) == 0
			}
			created := &host.Created{Pane: host.ParsePane("w1:p2"), SpaceID: "w1", SlotID: "w1:t2"}
			err := codexstart.CloseUnused(t.Context(), codexstart.NewAbandonedStart(org, created, "w1", "thread-1"), p, looked, func() { forgot++ })
			switch {
			case p.count("interrupt") != 0:
				rt.Fatalf("a turn was stopped %d times", p.count("interrupt"))
			case forgot > 1 || (forgot == 1) != (err == nil):
				rt.Fatalf("forgotten %d times, with %v", forgot, err)
			case sawUse && (err == nil || !errors.Is(err, codexstart.ErrUsed) && closeErr == nil):
				rt.Fatalf("a used session: %v", err)
			case err == nil && (org.closed == 0 || sawUse):
				rt.Fatalf("put away with the pane closed %d times, used %v", org.closed, sawUse)
			case err != nil && !sawUse && closeErr == nil && archived:
				rt.Fatalf("archived, not used, and still kept: %v", err)
			}
		})
	})
}
