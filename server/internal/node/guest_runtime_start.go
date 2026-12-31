package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// sessionsBefore collects existing identities from the record, terminal and
// runtime owners. Each registry is released before reading the next.
func (n *Node) sessionsBefore(capture bool) map[string]bool {
	if !capture {
		return nil
	}
	ids := map[string]bool{}
	for _, id := range n.state.SessionIDs() {
		ids[id] = true
	}
	v := n.panes.View()
	for id := range v.Agents() {
		ids[id] = true
	}
	for _, w := range v.Waits() {
		ids[w.ID()] = true
	}
	if n.runtimes != nil {
		n.runtimes.mu.Lock()
		defer n.runtimes.mu.Unlock()
		for _, h := range n.runtimes.conns {
			h.mu.Lock()
			for _, s := range h.sessions {
				ids[s.SessionID] = true
			}
			h.mu.Unlock()
		}
	}
	return ids
}

func (n *Node) startVisitorAs(ctx context.Context, h *runtimeConn, before map[string]bool, id, cwd, launcher string) (func(string, error) error, error) {
	runtime := h.id()
	visit, err := assistantguest.StartVisitor(ctx, n.state, n.runtimes, h, runtime, before, id, n.sessionFlags(), runtimeIDRe.MatchString(id), recordwire.VisitorStart{Launcher: launcher, Cwd: cwd, Engine: engineRuntimes[runtime]})
	if err != nil {
		return nil, err
	}
	return func(answer string, err error) error {
		now := n.sessionsBefore(visit.NeedsSnapshot(answer, err, runtime, &n.runtimes.underWay))
		return visit.Answer(answer, err, now, runtimeIDRe.MatchString(answer), func(answer string) bool {
			n.logf("%s", nodekit.VisitorUnisolatedLog(answer, runtime))
			stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = h.peer.Call(stop, "session.interrupt", nodekit.InterruptParams(answer, false, "visitor_astray", "unmatched_visitor_session"), nil)
			return n.closeUnattestedRuntimeSession(ctx, h, answer) == nil && h.closes()
		})
	}, nil
}

func (n *Node) noteUnisolatedVisitorStart(before map[string]bool, visitor bool, s *proto.Session, err error, runtime string) error {
	warning, err := n.sessionFlags().UnisolatedStart(before, visitor, s, err, runtime, n.resolveAlias)
	if warning != "" {
		n.logf("%s", warning)
	}
	return err
}

func (n *Node) beginRuntimeGuestPolicy(h *runtimeConn, params map[string]any, kind string, tools []string, launcher, cwd, roomID, expectedID string, forceDefaultMode bool) *runtimereg.PendingToken[*runtimeConn] {
	pending, guest := n.beginGuestIsolation(h, kind, tools, launcher, cwd, roomID, expectedID)
	var env map[string]string
	if forceDefaultMode {
		env = n.guestEnvForRuntime(h)
	}
	nodekit.ApplyGuestPolicyParams(params, guest.Token, guest.Policy, env, forceDefaultMode)
	return pending
}

// beginGuestIsolation waits for h to prove, with the token it is given, that it keeps the session apart by the policy.
func (n *Node) beginGuestIsolation(h *runtimeConn, kind string, tools []string, launcher, cwd, roomID, expectedID string) (*runtimereg.PendingToken[*runtimeConn], *agentexec.GuestIsolation) {
	token := randHex(16)
	pending := n.runtimes.beginGuestStart(h, token, kind, tools, launcher, cwd, roomID, expectedID)
	return pending, assistantguest.Isolation(pending, token, kind, tools, cwd, expectedID, n.sessionsBefore)
}
