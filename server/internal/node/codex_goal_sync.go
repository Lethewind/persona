package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec/goalpause"
)

// Goal parking used to infer waiting from rollout reports and poll the manager every few seconds.
// A failed terminal command was not remembered, so an unchanged active goal was retyped on every
// pass. This file is the event-driven replacement: the manager names the wait generation, and the
// node attempts that transition once. Only a pause this node owns is resumed, except by a live hub
// wake, which resumes every pause its ledger does not record as the owner's own (goalpause, #33849).

const codexGoalSyncTimeout = 30 * time.Second

// Codex 0.172 added status-only /goal pause and /goal resume to the TUI.
var codexGoalPauseMinVersion = [3]int{0, 172, 0}

// codexGoalPauseOwnership is the durable ledger needed after a node restart (goalpause). It stores no goal text.
// Offset/Digest identify the exact rollout update that proved the guard's pause. Released says the guard holds no
// pause on this goal, so a pause found now is the owner's own; an older node reads that as "not the guard's pause".
type codexGoalPauseOwnership struct {
	Turn       string `json:"turn,omitempty"`
	Offset     int64  `json:"offset,omitempty"`
	Digest     string `json:"digest,omitempty"`
	Generation string `json:"generation,omitempty"`
	Released   bool   `json:"released,omitempty"`
}

type codexGoalSyncState struct {
	// attempted is the last wait generation tried, with its desired direction. A failure stays
	// recorded until a new generation or an explicit reconnect reconciliation.
	attempted    string
	attemptWait  bool
	pauseOwned   bool
	lastFailure  string
	lastCode     assistantwire.GoalSyncErrorCode
	failureSent  bool
	reconciledAt time.Time
}

type codexGoalSyncBook struct {
	mu       sync.Mutex
	sessions map[string]*codexGoalSyncState
}

func (b *codexGoalSyncBook) get(id string) codexGoalSyncState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return *b.stateLocked(id)
}

func (b *codexGoalSyncBook) stateLocked(id string) *codexGoalSyncState {
	if b.sessions == nil {
		b.sessions = map[string]*codexGoalSyncState{}
	}
	s := b.sessions[id]
	if s == nil {
		s = &codexGoalSyncState{}
		b.sessions[id] = s
	}
	return s
}

func (b *codexGoalSyncBook) update(id string, change func(*codexGoalSyncState)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change(b.stateLocked(id))
}

func (n *Node) codexGoalSync(ctx context.Context, p assistantwire.GoalSyncParams) (assistantwire.GoalSyncReply, error) {
	id := p.SessionID.String()
	if id == "" {
		return assistantwire.GoalSyncReply{}, errors.New("session_id is required")
	}
	return codexhome.RunGoalSync(ctx, id, p, codexhome.NewSyncRunPorts(
		n.logf,
		func(id string) codexhome.SyncState {
			s := n.goalSync.get(id)
			return codexhome.NewSyncState(s.attempted, s.attemptWait, s.pauseOwned, s.lastFailure, s.lastCode, s.failureSent, s.reconciledAt)
		},
		func(id string, change func(*codexhome.SyncState)) {
			n.goalSync.update(id, func(s *codexGoalSyncState) {
				cs := codexhome.NewSyncState(s.attempted, s.attemptWait, s.pauseOwned, s.lastFailure, s.lastCode, s.failureSent, s.reconciledAt)
				change(&cs)
				s.attempted, s.attemptWait = cs.Attempted(), cs.AttemptWait()
				s.pauseOwned = cs.PauseOwned()
				s.lastFailure, s.lastCode = cs.LastFailure(), cs.LastCode()
				s.failureSent = cs.FailureSent()
				s.reconciledAt = cs.ReconciledAt()
			})
		},
		func(id string) (bool, bool) {
			saved, _ := n.state.get(id)
			stored := cmp.Or(saved.CodexGoalPause, &codexGoalPauseOwnership{})
			return stored.Generation != "" || stored.Digest != "", stored.Released
		},
		goalpause.LedgerOf,
		func(id string, released bool, generation, digest string) {
			n.saveCodexGoalPauseOwnership(id, codexGoalPauseOwnership{
				Released: released, Generation: generation, Digest: digest,
			})
		},
		goalpause.Guard,
		goalpause.Released,
		goalpause.Resumable,
		goalpause.Next,
		n.syncCodexGoal,
		n.checkCodexGoalWakeInput,
		codexGoalErrorCode,
		n.codexPath,
		func(path string) string {
			latest, err := codexhome.LatestGoalUpdate(path, 0)
			if err != nil {
				return ""
			}
			return latest.Digest()
		},
		codexGoalSyncTimeout,
	)), nil
}

// checkCodexGoalWakeInput distinguishes "no goal needs resuming" from "the terminal cannot accept a wake". It never
// answers a trust, hooks, permission or usage dialog; the existing send policy owns those decisions.
func (n *Node) checkCodexGoalWakeInput(ctx context.Context, id string) error {
	if _, _, err := n.codexOwnerCtx(ctx, id); err == nil {
		return nil // app-server delivery does not type into the terminal
	} else if !errors.Is(err, errCodexNoOwner) && !errors.Is(err, errCodexMultipleOwners) {
		return err
	}
	pane := n.paneOf(id)
	if pane == "" {
		return nil // engine/screenless sessions use their own send path
	}
	unlock, ok := n.execution().Writes().TryTake(id)
	if !ok {
		return errors.New("another message is being typed; wake delivery was not confirmed")
	}
	defer unlock()
	return n.checkPane(ctx, pane, "codex", "")
}

// codexGoalErrorCode classifies a goal-sync failure into a stable wire code. The
// decision table lives in codexhome; the node supplies the terminal sentinel,
// the typed Codex error and the shared goal-pause text rules.
func codexGoalErrorCode(err error) assistantwire.GoalSyncErrorCode {
	return codexhome.GoalErrorCode(err, codexhome.NewGoalErrorPorts(
		func(e error) bool { return errors.Is(e, errTerminalFinished) },
		func(e error) (string, bool) {
			var codexErr *codexError
			if errors.As(e, &codexErr) {
				return codexErr.Message, true
			}
			return "", false
		},
		goalpause.TextCode,
	))
}

// saveCodexGoalPauseOwnership stores the ledger. A release is stored too, never cleared to nothing: it is what
// tells a later pause as the owner's, and an empty record would let an older stored pause win the state merge.
func (n *Node) saveCodexGoalPauseOwnership(id string, next codexGoalPauseOwnership) {
	n.state.updateOrCreate(id, sessionState{Launcher: "codex"}, func(st *sessionState) bool {
		st.CodexGoalPause = &next
		return true
	})
}

// syncCodexGoal reads the goal before mutating it. It deliberately returns unchanged for a missing goal and for
// every status this sync may not touch. status is the goal's live status afterwards, as read when nothing changed.
func (n *Node) syncCodexGoal(ctx context.Context, id string, waiting, resumable bool) (action, status string, err error) {
	if c, t, err := n.codexOwnerCtx(ctx, id); err == nil {
		return n.syncCodexGoalRPC(ctx, c, t.id, waiting, resumable)
	} else if !errors.Is(err, errCodexNoOwner) && !errors.Is(err, errCodexMultipleOwners) {
		return "", "", err
	}
	path := n.codexPath(id)
	if path == "" {
		return assistantwire.GoalSyncUnchanged, "", nil
	}
	latest, err := codexhome.LatestGoalUpdate(path, 0)
	if err != nil {
		return "", "", err
	}
	action, err = n.syncCodexGoalTerminal(ctx, id, path, latest.Status(), waiting, resumable)
	return action, goalpause.After(action, latest.Status()), err
}

type codexGoalGetResponse struct {
	Goal *struct {
		Status string `json:"status"`
	} `json:"goal"`
}

func (n *Node) syncCodexGoalRPC(ctx context.Context, c *codexRemote, thread string, waiting, resumable bool) (string, string, error) {
	return codexhome.SyncGoalRPC(ctx, thread, waiting, resumable, codexhome.NewGoalRPCPorts(
		func(ctx context.Context, thread string) (string, error) {
			var got codexGoalGetResponse
			if err := c.wire.call(ctx, "thread/goal/get", map[string]any{"threadId": thread}, &got); err != nil {
				return "", err
			}
			if got.Goal == nil {
				return "", nil
			}
			return goalpause.NormalizeStatus(got.Goal.Status), nil
		},
		goalpause.Transition,
		func(ctx context.Context, thread, status string) error {
			// Status-only mutation: objective and budget are absent so Codex preserves them.
			return c.wire.call(ctx, "thread/goal/set", map[string]any{"threadId": thread, "status": status}, nil)
		},
		func(ctx context.Context, thread string) error {
			// A set answer is not enough when a terminal/dialog race or a stale app-server state prevented the transition.
			var confirmed codexGoalGetResponse
			if err := c.wire.call(ctx, "thread/goal/get", map[string]any{"threadId": thread}, &confirmed); err != nil {
				return fmt.Errorf("resume was sent but its active state could not be confirmed: %w", err)
			}
			if confirmed.Goal == nil || goalpause.NormalizeStatus(confirmed.Goal.Status) != proto.GoalActive {
				return errors.New("resume was not confirmed: the Codex goal is not active")
			}
			return nil
		},
	))
}

func (n *Node) syncCodexGoalTerminal(ctx context.Context, id, path, status string, waiting, resumable bool) (string, error) {
	action, ok := goalpause.Transition(status, waiting, resumable)
	if !ok {
		return assistantwire.GoalSyncUnchanged, nil
	}
	pane := n.paneOf(id)
	if pane == "" {
		return assistantwire.GoalSyncUnchanged, nil
	}
	plan, supported := codexhome.PlanTerminalGoal(action, codexRolloutVersion(path), codexGoalPauseMinVersion)
	if !supported {
		return assistantwire.GoalSyncUnchanged, nil
	}
	if _, err := n.typeCodexGoalCommand(ctx, id, pane, path, plan.Command(), plan.Want()); err != nil {
		return "", err
	}
	return plan.Result(), nil
}

// typeCodexGoalCommand is the terminal fallback for a Codex session with no app-server owner. It is
// called at most once per wait generation now, unlike the old list-driven guard. The typed command
// flow and its rollout confirmation poll live in codexhome.TypeGoalCommand.
func (n *Node) typeCodexGoalCommand(ctx context.Context, id, pane, path, cmd, status string) (codexGoalPauseOwnership, error) {
	proof, err := codexhome.TypeGoalCommand(ctx, id, pane, path, cmd, status, codexhome.NewGoalCommandPorts(
		func(id string) (func(), bool) { return n.execution().Writes().TryTake(id) },
		func(ctx context.Context, pane string) error { return n.checkPane(ctx, pane, "codex", "") },
		n.prompt,
		func(pane, cmd string) { n.execution().Input().Typed(pane, cmd) },
		uncertain,
		codexConfirm,
		codexStep,
	))
	if err != nil {
		return codexGoalPauseOwnership{}, err
	}
	return codexGoalPauseOwnership{Offset: proof.Offset(), Digest: proof.Digest()}, nil
}

func init() {
	nodeRPC(methodName(assistantwire.NodeGoalSync), (*Node).codexGoalSync)
}
