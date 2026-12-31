package resident

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/node/startreceipt"
)

// Books are what the sessions of this process wait with, kept for as long as it runs. Each belongs to the package that
// declares it, with a lock and rules of its own; they share a lifetime and nothing else. The zero Books are empty and
// ready, with an execution directory of their own.
type Books struct {
	switches   switchflow.Book         // agents being started again, and the switches that wait for a message
	picks      modelpool.TerminalPicks // modes, efforts and models that wait to be typed
	assistants assistant.Sessions      // the execution of assistant conversations
	titles     claude.PendingTitles    // custom titles awaiting a transcript
	starts     startreceipt.Store      // start-idempotency waiters; the disk receipt stays authoritative
}

func newBooks(directory *sessionexec.Directory) *Books {
	return &Books{assistants: assistant.NewSessions(directory)}
}

func (b *Books) Switches() *switchflow.Book      { return &b.switches }
func (b *Books) Picks() *modelpool.TerminalPicks { return &b.picks }
func (b *Books) Assistants() *assistant.Sessions { return &b.assistants }
func (b *Books) Titles() *claude.PendingTitles   { return &b.titles }
func (b *Books) Starts() *startreceipt.Store     { return &b.starts }
