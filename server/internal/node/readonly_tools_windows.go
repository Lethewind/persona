//go:build windows

package node

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// A seam for testing unknown restricted tokens without modifying OS accounts.
var readonlyPeerRestrictedSIDs = peerRestrictedSIDs

func refreshReadonlySocket(ctx context.Context, n *Node, owner *socketOwner, path string) {
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		var last *socketBinding
		granted := map[string]string{}
		for ctx.Err() == nil {
			binding := owner.binding(path)
			if binding != last {
				clear(granted)
				last = binding
			}
			if binding != nil {
				refreshReadonlyGrants(ctx, n, owner, binding, granted)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

func refreshReadonlyGrants(ctx context.Context, n *Node, owner *socketOwner, binding *socketBinding, granted map[string]string) {
	for _, home := range n.readonlySocketHomes() {
		sid, err := readonlyCodexSID(home)
		if err != nil || granted[home] == sid.String() {
			continue
		}
		err = owner.write(ctx, 0, func() error {
			if owner.endpoints[binding.path].binding != binding || !binding.matchesPath() {
				return net.ErrClosed
			}
			return allowReadonlyCodexSocket(binding.path, home)
		})
		switch {
		case err == nil:
			granted[home] = sid.String()
		case errors.Is(err, net.ErrClosed), ctx.Err() != nil:
			return
		case !errors.Is(err, link.ErrLocked):
			n.logf("read-only Codex socket capability: %v", err)
		}
	}
}

// Inspect local homes associated with current panes, excluding historical and
// network inventories. This work never runs on the node startup path.
func (n *Node) readonlySocketHomes() []string {
	homes := []string{n.codexHome()}
	if r := n.codices; r != nil {
		r.mu.Lock()
		for _, home := range r.byPane {
			if len(homes) == 16 {
				break
			}
			if !slices.Contains(homes, home) {
				homes = append(homes, home)
			}
		}
		r.mu.Unlock()
	}
	return slices.DeleteFunc(homes, func(home string) bool { return !filepath.IsAbs(home) || strings.HasPrefix(home, `\\`) })
}

// Inspect the OS token before interpreting HTTP, hooks, tunnels or node commands.
func (n *Node) restrictReadonlySocket(ctx context.Context, c net.Conn) bool {
	restricted, err := readonlySocketRestricted(c)
	if err != nil {
		return true
	}
	if restricted {
		n.serveReadonlyTool(ctx, c)
		return true
	}
	return false
}

func readonlySocketRestricted(c net.Conn) (bool, error) {
	pid, err := ccPluginPeerPID(c)
	if err != nil {
		return false, err
	}
	sids, err := readonlyPeerRestrictedSIDs(pid)
	if err != nil {
		return false, err
	}
	// An old socket ACL can outlive the capability inventory across exec or a
	// home change. Unknown restricted tokens must never reach the full protocol.
	return len(sids) > 0, nil
}

func (n *Node) submitPlatformWorkerReport(ctx context.Context, c net.Conn, req sockRequest) (proto.ToolResult, bool) {
	pid, err := ccPluginPeerPID(c)
	if err != nil {
		return reportRefused(), true
	}
	session, pane, thread := n.readonlyAgentBinding(pid, req)
	if session == "" {
		return reportRefused(), true
	}
	return n.acceptWorkerReport(ctx, session, pane, thread, req.OpID, req.Args), true
}

func (n *Node) readonlyAgentCaller(pid int, req sockRequest) string {
	session, _, _ := n.readonlyAgentBinding(pid, req)
	return session
}

// Ownership comes from the kernel peer and a discovered, still-current Codex
// process for the same pane and thread, never from the request's environment.
func (n *Node) readonlyAgentBinding(pid int, req sockRequest) (session, pane, thread string) {
	if pid <= 1 || n.codices == nil {
		return "", "", ""
	}
	type root struct {
		pane, start string
		pid         int
	}
	var roots []root
	n.codices.mu.Lock()
	for pane, pid := range n.codices.byPanePID {
		roots = append(roots, root{pane, n.codices.byPanePIDStart[pane], pid})
	}
	n.codices.mu.Unlock()
	for _, ancestor := range readonlyProcessLineage(pid) {
		for _, root := range roots {
			if root.pid != ancestor || root.start == "" || procStartMarkOf(root.pid) != root.start {
				continue
			}
			id := n.paneCaller(root.pane)
			if id == "" || n.isAssistantSession(id) ||
				(req.CodexThreadID != "" && !n.codexSessionMatchesThread(id, req.CodexThreadID)) ||
				(req.Pane != "" && req.Pane != root.pane) {
				return "", "", ""
			}
			if req.CodexThreadID != "" && n.taskCodexCaller(req.CodexThreadID) == id {
				return id, "", req.CodexThreadID
			}
			return id, root.pane, ""
		}
	}
	return "", "", ""
}

func (n *Node) serveReadonlyTool(ctx context.Context, c net.Conn) {
	nodeclient.ServeReadonlyToolConn(ctx, c, n.ownPane, ccPluginPeerPID, n.readonlyAgentBinding, n.acceptWorkerReport, n.cliCall)
}
