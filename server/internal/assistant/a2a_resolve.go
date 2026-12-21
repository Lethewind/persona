package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// a2aResolve is the session an Agent names, as its computer lists it now (#14395): ref itself when a row has its id,
// else the one row whose aliases name it. A row's aliases are the other ids its conversation went by on that computer,
// none of them listed (proto.Session.Aliases, set by the node). An Antigravity CLI conversation is listed under its
// terminal pane's row while a pane shows it and under its own id otherwise (node/agyaliases.go), so an address an Agent
// took from a quote or from a2a_sessions while one was listed still names the conversation once the other is. ref is
// left as it is when no row names it, when two rows do, and on a computer out of A2A scope: the checks that follow
// answer for it as before.
func (s *Service) a2aResolve(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef) a2aRef {
	if ref.Session == "" || !s.a2aMachineAllowed(ctx, cfg, ref.Machine) {
		return ref
	}
	_, listed, err := s.readNodeSession(ref.Machine, ref.Session)
	if err != nil {
		return ref // Never remap an address from an unreadable logical index.
	}
	target := relaypriority.A2AAliasTarget(ref.Session, listed, func() []proto.Session { return s.a2aSessionsOn(ctx, ref.Machine) })
	if target != ref.Session {
		s.logf("a2a: %s on %s is listed as %s now", ref.Session, ref.Machine, target)
	}
	return a2aRef{Machine: ref.Machine, Session: target}
}
