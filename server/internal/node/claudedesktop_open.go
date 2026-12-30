package node

import (
	"context"
	"log"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	claudepeer "github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/proto"
)

// Sending through Claude's desktop app: whose session it is, what runs it now and
// the delivery. The wait for the app, its timing knobs and the readiness decision
// are node/agentexec/claude/desktop's (Opening).

// sendThroughDesktopApp sends text to session id through the desktop app when its index or persisted launcher owns it
// and nothing runs it: pending imports retain the same transcript, then the app opens its inbox. Desktop failures are
// handled refusals, so a retry never starts a terminal claude against the app's transcript.
func (n *Node) sendThroughDesktopApp(ctx context.Context, id, text string, images []proto.Image) (handled bool, err error) {
	// A scoped node's home may still be the user's real home. Its own offline sessions continue through the regular
	// route; never inspect or open the user's desktop sessions while deciding that route.
	if n.sessionScope != nil || !claudeDesktopOpens {
		return false, nil
	}
	local := desktop.ReadIndex(n.home).About[id].Local
	if local == "" {
		if n.state == nil {
			return false, nil
		}
		if err := n.state.loaded(ctx); err != nil {
			return true, err
		}
		if st, _ := n.state.get(id); st.Launcher != claudeDesktopLauncher {
			return false, nil
		}
	}
	if err := n.desktopOpenElsewhere(id); err != nil {
		return true, err
	}
	owner, slash := ownerDeliveryOf(ctx) != nil, strings.HasPrefix(strings.TrimSpace(text), "/")
	if slash && (!claude.CCPluginSafeSlash(text) || !owner || len(images) > 0) {
		// Only safe commands from the owner may try the app's native plugin input after opening.
		return true, desktop.NoCommands()
	}
	if local == "" {
		if err := n.ensureDesktopImport(ctx, id); err != nil {
			return true, err
		}
		if local = desktop.ReadIndex(n.home).About[id].Local; local == "" {
			return true, desktop.OpenTimedOut()
		}
	}
	open, err := desktop.Open(ctx, n.home, id, local, owner, slash)
	if err != nil {
		return true, err
	}
	for {
		cur := open.Transcript()
		ready, err := open.Ready(ctx, n.probeDesktopClaude(cur))
		if err != nil {
			return true, err
		}
		if !ready {
			continue
		}
		if cur != id {
			log.Printf("send %s: the desktop app went on in %s", id, cur)
			n.transferDesktopSettings(id, cur)
		}
		log.Printf("send %s: opened in the desktop app", cur)
		if handled, err := n.sendOutsideOf(ctx, cur, text, images, "", true); handled {
			return true, err
		}
		_, running := n.outsideClaudeOf(cur, true) // it was there: gone, or it takes no message
		return true, desktop.NotSent(running)
	}
}

// desktopOpenElsewhere refuses a session another client has open. The app's own spare claude for its session is that
// session's claude, not one open elsewhere (#37657).
func (n *Node) desktopOpenElsewhere(id string) error {
	for _, c := range n.liveClaudes() {
		if c.SessionID == id && claude.DesktopAppSpare(claudeEvidence(c)) {
			return n.openElsewhereRefusal(id, c.pid)
		}
	}
	return n.openElsewhereRefusal(id)
}

// probeDesktopClaude is what runs transcript cur now, and which input it has.
func (n *Node) probeDesktopClaude(cur string) desktop.DesktopOpenProbe {
	c, live := n.outsideClaudeOf(cur, true)
	if !live {
		return desktop.DesktopOpenProbe{}
	}
	peer, hasPeer := peerOf(c)
	reachable, inbox := false, false
	if hasPeer {
		reachable, inbox = peerReachable(peer), claudepeer.InboxExists(peer.Socket())
	}
	return desktop.NewDesktopOpenProbe(true, n.ccPluginInput(cur, c.pid), hasPeer, reachable, inbox)
}

// wentOnKey marks a send that already went on from an earlier transcript (sendWentOn): it goes on once at most.
type wentOnKey struct{}

// desktopWentOn is the transcript the desktop app's session runs now when that session went on from transcript id and
// is unarchived (#14394); "" for any other id.
func (n *Node) desktopWentOn(ctx context.Context, id string) string {
	if n.sessionScope != nil || !claudeDesktopOpens || !validID(id) || ctx.Value(wentOnKey{}) != nil {
		return ""
	}
	return desktop.DesktopOpenWentOnTranscript(desktop.ReadIndex(n.home), id, false, func(x string) bool {
		_, _, open := n.claudeOpenElsewhere(x)
		return open
	})
}

// sendWentOn sends the message for transcript id, which its desktop session went on from, as one to the transcript
// the session runs now (cur): the inbox of its claude, or the app opens it (sendThroughDesktopApp), never a claude
// --resume of id in a terminal beside the app's session. The settings queued for id go with it.
func (n *Node) sendWentOn(ctx context.Context, id, cur, text string, images []proto.Image, opts sendOpts) error {
	log.Printf("send %s: its desktop session went on in %s", id, cur)
	n.transferDesktopSettings(id, cur)
	ctx = context.WithValue(context.WithValue(ctx, startHostKey{}, ""), wentOnKey{}, id)
	return n.send(ctx, cur, text, images, opts)
}

func (n *Node) transferDesktopSettings(oldID, newID string) {
	if oldID == "" || newID == "" || oldID == newID {
		return
	}
	n.ccPlugins.moveQueuedSettings(oldID, newID)
	n.mu.Lock()
	if m, ok := n.modes[oldID]; ok {
		cur := n.modes[newID]
		if m.Model != nil {
			cur.Model = m.Model
		}
		if m.Effort != "" {
			cur.Effort, cur.EffortAt = m.Effort, m.EffortAt
		}
		n.modes[newID] = cur
	}
	n.mu.Unlock()
}
