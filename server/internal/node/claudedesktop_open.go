package node

import (
	"context"
	"log"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/proto"
)

// Claude Desktop send-through-the-app open-and-wait orchestration is sunk behind
// desktop.DesktopOpenPort in agentexec/claude/desktop/openflow.go. This file keeps
// the timing knobs, the context markers and the node adapter; the index/peer
// readiness decision and the deadline loop live in the sink.

// desktopOpenWait bounds the wait for the app to start the session's claude and its input route; desktopInboxGrace is how
// long a claude seen without an inbox is given to name one before it is taken for one that has none.
var (
	desktopOpenWait   = 30 * time.Second
	desktopInboxGrace = 3 * time.Second
)

const (
	desktopOpenFailed     = desktop.DesktopOpenFailedCode
	desktopOpenTimeoutMsg = desktop.DesktopOpenTimeoutMessage
)

// sendThroughDesktopApp sends text to session id through the desktop app when its index or persisted launcher owns it
// and nothing runs it: pending imports retain the same transcript, then the app opens its inbox. Desktop failures are
// handled refusals, so a retry never starts a terminal claude against the app's transcript.
func (n *Node) sendThroughDesktopApp(ctx context.Context, id, text string, images []proto.Image) (handled bool, err error) {
	return n.desktopOpenFlow().SendThrough(ctx, id, text, images)
}

// wentOnKey marks a send that already went on from an earlier transcript (sendWentOn): it goes on once at most.
type wentOnKey struct{}

// desktopWentOn is the transcript the desktop app's session runs now when that session went on from transcript id and
// is unarchived (#14394); "" for any other id.
func (n *Node) desktopWentOn(ctx context.Context, id string) string {
	if n.sessionScope != nil || !claudeDesktopOpens || !validID(id) || ctx.Value(wentOnKey{}) != nil {
		return ""
	}
	return desktop.DesktopOpenWentOnTranscript(readClaudeDesktopIndex(n.home), id, false, func(x string) bool {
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

// --- DesktopOpenPort adapter -----------------------------------------------

type desktopOpenDeps struct{ desktopBaseDeps }

func (d *desktopOpenDeps) Logf(format string, args ...any)        { log.Printf(format, args...) }
func (d *desktopOpenDeps) OpenTimeout() time.Duration             { return desktopOpenWait }
func (d *desktopOpenDeps) InboxGrace() time.Duration              { return desktopInboxGrace }
func (d *desktopOpenDeps) OwnerDelivery(ctx context.Context) bool { return ownerDeliveryOf(ctx) != nil }
func (d *desktopOpenDeps) SafeSlash(text string) bool             { return claude.CCPluginSafeSlash(text) }
func (d *desktopOpenDeps) EnsureImport(ctx context.Context, id string) error {
	return d.n.ensureDesktopImport(ctx, id)
}
func (d *desktopOpenDeps) OpenLink(ctx context.Context, link string) error {
	return openDesktopLink(ctx, link)
}
func (d *desktopOpenDeps) TransferSettings(oldID, newID string) {
	d.n.transferDesktopSettings(oldID, newID)
}

// The app's own spare claude for its session is that session's claude, not one open elsewhere (#37657).
func (d *desktopOpenDeps) OutsideExists(id string) bool {
	_, ok := d.flow().OutsideClaude(id, outsidePaneGrace, paneClaudeForget)
	return ok
}
func (d *desktopOpenDeps) SendOutside(ctx context.Context, id, text string, images []proto.Image) (bool, error) {
	return bgw9bOutcomeError(d.flow().SendOutsidePriority(
		ctx, id, text, images, "", peerConfirmWait, outsidePaneGrace, paneClaudeForget,
	))
}
func (d *desktopOpenDeps) OpenElsewhereRefusal(id string) error {
	return d.n.openElsewhereRefusal(id, d.flow().DesktopAppSparePID(id))
}
func (d *desktopOpenDeps) flow() *claude.BgFlow {
	return claude.NewBgFlow(bgw9bPort{n: d.n}).ForDesktopSession()
}
func (d *desktopOpenDeps) PeerCommandRefusal() error {
	return refusal(peerCommand, peerCommandMsg, nil)
}
func (d *desktopOpenDeps) OpenTimeoutRefusal() error {
	return refusal(desktopOpenFailed, desktopOpenTimeoutMsg, nil)
}
func (d *desktopOpenDeps) PeerUnreachableRefusal() error {
	return refusal(peerUnreachable, peerUnreachMsg, nil)
}
func (d *desktopOpenDeps) PeerUnsupportedRefusal() error {
	return refusal(peerUnsupported, peerNoInboxMsg, nil)
}
func (d *desktopOpenDeps) ProbeOutside(cur string) desktop.DesktopOpenProbe {
	p, live := d.flow().OutsideClaude(cur, outsidePaneGrace, paneClaudeForget)
	if !live {
		return desktop.NewDesktopOpenProbe(false, false, false, false, false)
	}
	c := bgw9bFromProc(p)
	peer, hasPeer := peerOf(c)
	reachable, inbox := false, false
	if hasPeer {
		reachable, inbox = peerReachable(peer), peerInboxExists(peer.Socket())
	}
	return desktop.NewDesktopOpenProbe(true, d.n.ccPluginInput(cur, c.pid), hasPeer, reachable, inbox)
}
