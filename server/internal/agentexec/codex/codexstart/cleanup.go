package codexstart

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// AbandonedStart is a start whose pane failed and whose cleanup is pending.
// The node root owns the launch/created values; the leaf drives the serialized
// close/archive state machine through CleanupPorts.
type AbandonedStart = abandonedStart

type abandonedStart struct {
	Launch    host.Launcher
	Created   *host.Created
	Workspace string
	Session   string // only a fresh thread explicitly identified by this pane
}

// NewAbandonedStart builds one abandoned-start record.
func NewAbandonedStart(launch host.Launcher, created *host.Created, workspace, session string) AbandonedStart {
	return AbandonedStart{Launch: launch, Created: created, Workspace: workspace, Session: session}
}

// CleanupPorts are the node boundaries the cleanup engine needs. The node binds
// its *Node methods; the leaf never imports internal/node. The exported alias
// over an unexported struct keeps the library record-free.
type CleanupPorts = cleanupPorts

type cleanupPorts struct {
	Logf            func(format string, args ...any)
	PaneGone        func(ctx context.Context, start AbandonedStart) bool
	DeleteAgent     func(session, pane string)
	StopState       func(session string)
	NativeArchive   func(ctx context.Context, id string) error
	ArchiveBusyCode string
	AgentPane       func(id string) (pane string, live bool)
	Interrupt       func(ctx context.Context, id string) error
	Unclaim         func(id string)
	Notify          func()
	// CleanupFailedMessage renders the localized pane-close failure.
	CleanupFailedMessage func(pane, reason string) string
	// CleanupTimeoutMessage renders the localized archive-timeout failure.
	CleanupTimeoutMessage func(reason string) string
}

// CloseFailed closes the failed pane and, for an identified fresh thread,
// archives it with the busy/interrupt retry loop. It is the faithful move of
// the node closeFailedCodexStart body.
func CloseFailed(ctx context.Context, start AbandonedStart, p CleanupPorts) error {
	if err := CloseStart(ctx, start, p.PaneGone, p.CleanupFailedMessage); err != nil {
		p.Logf("codex failed start pane %s: close failed: %v", start.Created.Pane.String(), err)
		return err
	}
	p.Logf("codex failed start pane %s: closed", start.Created.Pane.String())
	if start.Session == "" {
		return nil
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	p.DeleteAgent(start.Session, start.Created.Pane.String())
	p.StopState(start.Session)
	interrupted := false
	for {
		err := p.NativeArchive(cleanup, start.Session)
		if err == nil {
			p.Logf("codex failed start pane %s: native archive done for %s", start.Created.Pane.String(), start.Session)
			p.Unclaim(start.Session)
			p.Notify()
			return nil
		}
		var coded *rpc.Error
		if !interrupted && errors.As(err, &coded) && coded.Code == p.ArchiveBusyCode {
			// A shared app-server can keep a turn waiting for input after its
			// TUI exits. Only this failed launch's identified thread may stop.
			if pane, live := p.AgentPane(start.Session); live && pane != start.Created.Pane.String() {
				return err
			}
			_ = p.Interrupt(cleanup, start.Session)
			interrupted = true // a lost reply is resolved by the next archive attempt
		}
		select {
		case <-cleanup.Done():
			return errors.New(p.CleanupTimeoutMessage(err.Error()))
		case <-time.After(250 * time.Millisecond): // the closed process releases its rollout writer lock
		}
	}
}

// CloseStart stops one abandoned start independently of other starts in the
// same directory, mapping herdr pane/tab errors to the stalled refusal. gone
// proves a tab/workspace-not-found pane is absent from a fresh layout; message
// renders the localized cleanup-failure text.
func CloseStart(ctx context.Context, start AbandonedStart, gone func(ctx context.Context, start AbandonedStart) bool, message func(pane, reason string) string) error {
	org, ok := start.Launch.(host.Organizer)
	var err error
	if !ok {
		err = host.ErrUnsupported
	} else {
		space := start.Created.SpaceID
		if space == "" {
			space = start.Workspace
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		err = org.Close(cleanup, start.Created.Pane, space, start.Created.SlotID)
		var he *herdr.Error
		if errors.As(err, &he) {
			switch he.Code {
			case "pane_not_found":
				err = nil
			case "tab_not_found", "workspace_not_found":
				// A pane may have moved out of the missing tab. Only a fresh layout proving it absent clears it.
				if gone != nil && gone(cleanup, start) {
					err = nil
				}
			}
		}
		cancel()
	}
	if err != nil {
		return &rpc.Error{Code: proto.CodeAgentStartStalled,
			Message: message(start.Created.Pane.String(), err.Error())}
	}
	return nil
}

// PaneGone is the pure layout predicate the host adapter feeds: no pane or
// agent in the freshly queried layout references the failed pane.
func PaneGone(layoutPanes, layoutAgents []host.Agent, paneID string) bool {
	matches := func(a host.Agent) bool { return a.PaneID == paneID }
	return !slices.ContainsFunc(layoutPanes, matches) && !slices.ContainsFunc(layoutAgents, matches)
}
