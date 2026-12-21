package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
)

// FindInterruptibleRun returns the /stop callback for the live run matching match, or nil when none is interruptible.
// The returned callback rechecks under prog.mu then c.mu (global order prog.mu -> c.mu, never reversed).
func (h larkHost) FindInterruptibleRun(match func(*channel.Run) bool) func(proto.Session, func(string) string) {
	c := &h.s.chans
	c.mu.Lock()
	index := channelpace.SelectInterruptible(c.st.Runs, match)
	if index < 0 {
		c.mu.Unlock()
		return nil
	}
	run := c.st.Runs[index]
	prog := c.live[run.ID]
	c.mu.Unlock()
	if prog == nil {
		return nil
	}
	return func(session proto.Session, interrupt func(string) string) {
		prog.mu.Lock()
		defer prog.mu.Unlock()
		c.mu.Lock()
		current := channelpace.InterruptCurrent(
			run, session,
			slices.Contains(c.st.Runs, run), c.live[run.ID] == prog,
			match, c.answering[run.ID], prog.finished, prog.failing)
		c.mu.Unlock()
		if current {
			prog.stoppedCard = interrupt(prog.stoppedCard)
		}
	}
}

// stopOutcome is what interrupting the current turn came to; the caller renders /stop or the card toast.
type stopOutcome struct {
	kind    string // success | info | error
	message string
}

var turnOver = channelpace.TurnOver

func (s *Service) turnPending(machine, session string) bool {
	return session != "" && channelpace.PendingTurn(s.channelRuns(channel.Feishu), machine, session)
}
func (s *Service) interruptBotConversation(ctx context.Context, rt resolvedTarget) stopOutcome {
	l := s.botLang(ctx)
	err := s.call(ctx, rt.machine, "session.interrupt", map[string]any{"session_id": rt.session.SessionID}, nil)
	kind, message := channelpace.StopNotice(l, rt.label, err)
	return stopOutcome{kind: kind, message: message}
}
