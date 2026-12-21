package node

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A start already gave its prompt to Codex as an argument. Leaving its dialog open would let it run that prompt
// later without a task tracking it. Close that start's pane before answering, including after cancellation. Unlike
// closeNewTab, failure is retained and reported: a retry must finish this cleanup before creating another pane.
//
// The node keeps its own lowercase-field shape so the white-box cleanup tests keep their keyed literals; the
// codexstart engine works on the exported AbandonedStart alias mapped at the boundary.
type codexAbandonedStart struct {
	launch    host.Launcher
	created   *host.Created
	workspace string
	session   string // only a fresh thread explicitly identified by this pane
}

func (s codexAbandonedStart) leaf() codexstart.AbandonedStart {
	return codexstart.NewAbandonedStart(s.launch, s.created, s.workspace, s.session)
}

// closeAbandonedCodex serializes cleanup only when failed panes are pending. Independent starts do not hold
// this lock while creating their tabs or waiting for threads, and can add failures while a cleanup is in flight.
func (n *Node) closeAbandonedCodex(ctx context.Context, key string) error {
	n.mu.Lock()
	pending := len(n.codexAbandoned[key]) > 0
	n.mu.Unlock()
	if !pending {
		return nil
	}
	defer n.execution().Writes().Take("codex-cleanup:" + key)()
	for {
		n.mu.Lock()
		starts := slices.Clone(n.codexAbandoned[key])
		n.mu.Unlock()
		if len(starts) == 0 {
			return nil
		}
		var failures []error
		for _, start := range starts {
			if err := n.closeFailedCodexStart(ctx, start); err != nil {
				failures = append(failures, err)
				continue
			}
			n.mu.Lock()
			n.codexAbandoned[key] = slices.DeleteFunc(n.codexAbandoned[key], func(s codexAbandonedStart) bool {
				return s.created == start.created
			})
			if len(n.codexAbandoned[key]) == 0 {
				delete(n.codexAbandoned, key)
			}
			n.mu.Unlock()
		}
		if len(failures) > 0 {
			return errors.Join(failures...)
		}
		// A concurrent start may have added another failed cleanup while these panes were closing.
	}
}

// The first message can be incomplete, so matching it cannot identify an orphan.
// Accept only the thread named by this pane, with a rollout begun by this launch;
// never infer ownership from a common directory or a matching first line.
func (n *Node) failedCodexSession(ctx context.Context, pane string, began time.Time) string {
	held := n.codexHeldThreads()
	id := ""
	if threads := held.byPane[pane]; len(threads) == 1 {
		id = threads[0].id
	} else if len(threads) > 1 {
		return "" // no unique writer identity
	} else {
		a, err := n.paneAgent(ctx, pane)
		if err != nil || a == nil || a.Agent != "codex" || !validID(a.SessionID()) {
			return ""
		}
		id = n.codexPublicID(n.codexPaneHome(pane), a.SessionID())
	}
	if owner := held.owner[id]; owner != "" && owner != pane {
		return ""
	}
	home, thread, ok := n.codexThread(id)
	if !ok {
		return ""
	}
	at, _ := codexThreadStart(rolloutPath(home, thread))
	if at.IsZero() || at.Before(began.Add(-2*time.Second)) || !n.claimCodexThread(pane, id) {
		return ""
	}
	return id
}

func (n *Node) codexCleanupPorts() codexstart.CleanupPorts {
	return codexstart.CleanupPorts{
		Logf:                  n.logf,
		PaneGone:              n.abandonedPaneGoneLeaf,
		DeleteAgent:           n.deleteFailedAgent,
		StopState:             func(session string) { n.state.stopped(session, proto.StopExit) },
		NativeArchive:         n.nativeArchiveLeaf,
		ArchiveBusyCode:       nativeArchiveBusy,
		AgentPane:             n.agentPaneForCleanup,
		Interrupt:             n.interruptCodex,
		Unclaim:               n.unclaimCodexThread,
		Notify:                n.notifySessions,
		CleanupFailedMessage:  cleanupFailedMessage,
		CleanupTimeoutMessage: cleanupTimeoutMessage,
	}
}

func cleanupFailedMessage(pane, reason string) string {
	return i18n.T(i18n.Default, "node-codex-start.cleanup_failed", i18n.Args{"pane": pane, "reason": reason})
}

func cleanupTimeoutMessage(reason string) string {
	return i18n.T(i18n.Default, "node-codex-start.session_cleanup_failed", i18n.Args{"reason": reason})
}

// closeFailedCodexStart delegates the close/archive state machine to the
// codexstart cleanup core; the Node supplies the archive/agent/state ports.
func (n *Node) closeFailedCodexStart(ctx context.Context, start codexAbandonedStart) error {
	return codexstart.CloseFailed(ctx, start.leaf(), n.codexCleanupPorts())
}

func (n *Node) deleteFailedAgent(session, pane string) {
	n.mu.Lock()
	if a, ok := n.agents[session]; ok && a.PaneID == pane {
		delete(n.agents, session)
	}
	n.mu.Unlock()
}

func (n *Node) nativeArchiveLeaf(ctx context.Context, id string) error {
	_, err := n.nativeArchive(ctx, id, true)
	return err
}

func (n *Node) agentPaneForCleanup(id string) (string, bool) {
	a, live := n.agent(id)
	return a.PaneID, live
}

func (n *Node) abandonedPaneGoneLeaf(ctx context.Context, start codexstart.AbandonedStart) bool {
	return abandonedCodexPaneGone(ctx, codexAbandonedStart{
		launch:    start.Launch,
		created:   start.Created,
		workspace: start.Workspace,
		session:   start.Session,
	})
}

// closeCodexStart stops one abandoned start independently of other starts in the same directory. It is the
// package-level shell retained for the terminal-guard naming table; the live failure path uses
// (*Node).closeFailedCodexStart with the full Node ports.
func closeCodexStart(ctx context.Context, start codexAbandonedStart) error {
	return codexstart.CloseStart(ctx, start.leaf(), abandonedCodexPaneGoneLeafFn, cleanupFailedMessage)
}

func abandonedCodexPaneGoneLeafFn(ctx context.Context, start codexstart.AbandonedStart) bool {
	return abandonedCodexPaneGone(ctx, codexAbandonedStart{
		launch:    start.Launch,
		created:   start.Created,
		workspace: start.Workspace,
		session:   start.Session,
	})
}

func abandonedCodexPaneGone(ctx context.Context, start codexAbandonedStart) bool {
	h, ok := start.launch.(*herdrHost)
	if !ok {
		return false
	}
	target, err := h.Target(ctx, start.created.Pane.ID)
	if err != nil {
		return false
	}
	// Host.Snapshot can substitute a cached named-session layout; only query this pane's actual server.
	layout, err := layoutOf(ctx, target.Client(), target.SessionName())
	if err != nil || layout == nil {
		return false
	}
	return codexstart.PaneGone(layout.Panes, layout.Agents, start.created.Pane.String())
}
