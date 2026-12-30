package codexstart

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// AbandonedStart is a start whose pane failed and whose cleanup is pending.
// CloseFailed and CloseUnused take it through its close and archive.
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

// FailedSession is the session of one failed start, as the rest of the node sees it. It is told each step once, in the
// order a cleanup takes them.
type FailedSession interface {
	// PaneGone proves by a fresh layout that the start's pane is no longer there.
	PaneGone(ctx context.Context) bool
	// Drop takes the session's running agent off its pane.
	Drop()
	// Stopped records that nothing runs in the session any more.
	Stopped()
	// Archive puts the thread away in Codex; busy while a turn runs in it.
	Archive(ctx context.Context) (busy bool, err error)
	// RunsElsewhere reports an agent of this session in another pane.
	RunsElsewhere() bool
	Interrupt(ctx context.Context) error
	// Release lets another pane claim the thread and tells the clients.
	Release()
	Logf(format string, args ...any)
}

// CloseFailed closes the failed pane and, for an identified fresh thread, archives it, stopping its turn once.
func CloseFailed(ctx context.Context, start AbandonedStart, s FailedSession) error {
	return closeFailed(ctx, start, s, nil)
}

func closeFailed(ctx context.Context, start AbandonedStart, s FailedSession, used func() bool) error {
	pane := start.Created.Pane.String()
	if err := CloseStart(ctx, start, s.PaneGone); err != nil {
		s.Logf("codex failed start pane %s: close failed: %v", pane, err)
		return err
	}
	s.Logf("codex failed start pane %s: closed", pane)
	if start.Session == "" {
		return nil
	}
	if used != nil && used() {
		return ErrUsed
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	s.Drop()
	if used == nil {
		s.Stopped()
	}
	interrupted := false
	for attempt := 0; ; attempt++ {
		if attempt > 0 && used != nil && used() {
			return ErrUsed
		}
		busy, err := s.Archive(cleanup)
		if err == nil {
			if used != nil {
				s.Stopped()
			}
			s.Logf("codex failed start pane %s: native archive done for %s", pane, start.Session)
			s.Release()
			return nil
		}
		if !interrupted && busy {
			// A shared app-server can keep a turn waiting for input after its
			// TUI exits. Only this failed launch's identified thread may stop.
			if s.RunsElsewhere() {
				return err
			}
			_ = s.Interrupt(cleanup)
			interrupted = true // a lost reply is resolved by the next archive attempt
		}
		select {
		case <-cleanup.Done():
			return errors.New(i18n.T(i18n.From(ctx), "node-codex-start.session_cleanup_failed", i18n.Args{"reason": err.Error()}))
		case <-time.After(250 * time.Millisecond): // the closed process releases its rollout writer lock
		}
	}
}

// ErrUsed: the session that a failed start made is somebody's by now, or that cannot be told. It is left alone.
var ErrUsed = errors.New("the session has been used since, or that could not be checked")

// unusedArchiveWait is how long Codex is asked to archive the empty thread of a failed start, whose connection may be the
// very thing that failed.
const unusedArchiveWait = 3 * time.Second

// CloseUnused is CloseFailed for a session whose first message never went in, for as long as nobody has used it: used is
// asked before the pane is closed and before the thread is archived, and a turn that runs there is never stopped. Once
// the pane is closed nothing runs, so an empty thread that Codex does not archive keeps nobody from starting again. forget is
// called when the session is put away, so that the thread does not come back as a session while Codex still lists it.
func CloseUnused(ctx context.Context, start AbandonedStart, s FailedSession, used func() bool, forget func()) error {
	if used() {
		return ErrUsed
	}
	if err := closeFailed(ctx, start, &unusedSession{FailedSession: s, thread: start.Session}, used); err != nil {
		return err
	}
	forget()
	return nil
}

// unusedSession is a failed session nobody has used: no turn of it is ours to stop, and its thread is given up on.
type unusedSession struct {
	FailedSession
	thread string
	end    time.Time // when Codex is no longer asked to archive the thread, from the first time it is
}

func (*unusedSession) Interrupt(context.Context) error { return nil }

func (u *unusedSession) Archive(ctx context.Context) (bool, error) {
	if u.end.IsZero() {
		u.end = time.Now().Add(unusedArchiveWait)
	}
	ctx, cancel := context.WithDeadline(ctx, u.end)
	defer cancel()
	busy, err := u.FailedSession.Archive(ctx)
	if err != nil && !time.Now().Before(u.end) {
		u.Logf("codex %s: the empty thread of a failed start stays in Codex's list: %v", u.thread, err)
		return false, nil
	}
	return busy, err
}

// CloseStart stops one abandoned start independently of other starts in the
// same directory, mapping herdr pane/tab errors to the stalled refusal. gone
// proves a tab/workspace-not-found pane is absent from a fresh layout.
func CloseStart(ctx context.Context, start AbandonedStart, gone func(ctx context.Context) bool) error {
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
				if gone(cleanup) {
					err = nil
				}
			}
		}
		cancel()
	}
	if err != nil {
		return &rpc.Error{Code: proto.CodeAgentStartStalled, Message: i18n.T(i18n.From(ctx), "node-codex-start.cleanup_failed",
			i18n.Args{"pane": start.Created.Pane.String(), "reason": err.Error()})}
	}
	return nil
}

// PaneGone is the pure layout predicate the host adapter feeds: no pane or
// agent in the freshly queried layout references the failed pane.
func PaneGone(layoutPanes, layoutAgents []host.Agent, paneID string) bool {
	matches := func(a host.Agent) bool { return a.PaneID == paneID }
	return !slices.ContainsFunc(layoutPanes, matches) && !slices.ContainsFunc(layoutAgents, matches)
}
