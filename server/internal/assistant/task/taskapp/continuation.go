package taskapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A stored link identifies one attachment across queueing, reload and retry.
// Resolve the working directory from the current membership when waking waiters.
type storedLink struct {
	MachineID string    `json:"machine_id"`
	SessionID string    `json:"session_id"`
	LinkedAt  time.Time `json:"linked_at"`
}

type AgentLink struct {
	key storedLink
	cwd string
}

func NewAgentLink(machine, session string, linkedAt time.Time, cwd string) AgentLink {
	return AgentLink{key: storedLink{machine, session, linkedAt}, cwd: cwd}
}

func (a AgentLink) MachineID() string { return a.key.MachineID }
func (a AgentLink) SessionID() string { return a.key.SessionID }
func (a AgentLink) Cwd() string       { return a.cwd }

func (a AgentLink) MarshalJSON() ([]byte, error)    { return json.Marshal(a.key) }
func (a *AgentLink) UnmarshalJSON(raw []byte) error { return json.Unmarshal(raw, &a.key) }

type AgentLinks []AgentLink

func (links AgentLinks) Contains(machine, session string, at time.Time) bool {
	return slices.ContainsFunc(links, func(a AgentLink) bool {
		// The store keeps microseconds, while an in-memory plan can still have nanoseconds.
		return a.key.MachineID == machine && a.key.SessionID == session && a.key.LinkedAt.UnixMicro() == at.UnixMicro()
	})
}

// Replaced selects only links actually stopped by this continuation. A reused session,
// a later attachment of that session, or another Agent added meanwhile stays linked.
func (stopped AgentLinks) Replaced(current AgentLinks, machine, session string) AgentLinks {
	var old AgentLinks
	for _, a := range current {
		if (a.key.MachineID != machine || a.key.SessionID != session) && stopped.Contains(a.key.MachineID, a.key.SessionID, a.key.LinkedAt) {
			old = append(old, a)
		}
	}
	return old
}

type AgentReleaser interface {
	ReleaseTodoAgent(context.Context, string, string, string, time.Time) error
}

// Release runs under the caller's membership write lock. Publish just the committed
// prefix on error. A store without persistent links has only the in-memory update.
func (links AgentLinks) Release(ctx context.Context, store any, id string, at time.Time) (AgentLinks, error) {
	if st, ok := store.(AgentReleaser); ok {
		for i, a := range links {
			if err := st.ReleaseTodoAgent(ctx, id, a.key.MachineID, a.key.SessionID, at); err != nil {
				return links[:i], err
			}
		}
	}
	return links, nil
}

// Replacement records the release outcome separately from the already committed new link.
type Replacement struct {
	stopped, released AgentLinks
	err               error
}

func NewReplacement(stopped AgentLinks) *Replacement {
	if len(stopped) == 0 {
		return nil
	}
	return &Replacement{stopped: stopped}
}

func (r *Replacement) Release(ctx context.Context, store any, id string, current AgentLinks, machine, session string, at time.Time) {
	old := r.stopped.Replaced(current, machine, session)
	r.released, r.err = old.Release(ctx, store, id, at)
}

func (r *Replacement) Released() AgentLinks { return r.released }
func (r *Replacement) ReleaseFailed() bool  { return r != nil && r.err != nil }

// Finish runs after the new link and committed releases are visible and the write lock is free.
func (r *Replacement) Finish(ctx context.Context, drain func(context.Context, string, string)) error {
	if r == nil {
		return nil
	}
	for _, a := range r.released {
		drain(ctx, a.key.MachineID, a.cwd)
	}
	if r.err != nil {
		return fmt.Errorf("replacement linked but releasing predecessor links failed: %w", r.err)
	}
	return nil
}

// A Companion needs a provisional role link before its first prompt can arrive. For
// an accepted activation the old links are released at the new link's timestamp,
// which also identifies the successor for archiving. A refusal retires only the
// unused identity. Both decisions are rechecked at the membership write boundary.
func (stopped AgentLinks) SettleActivation(ctx context.Context, id string, target AgentLink, accepted bool,
	current func() AgentLinks, changed error,
	release func(context.Context, string, AgentLinks, time.Time, ...func() bool) error) error {
	links := current()
	owns := func(links AgentLinks) bool {
		return links.Contains(target.key.MachineID, target.key.SessionID, target.key.LinkedAt)
	}
	if !owns(links) {
		return changed
	}
	old := stopped.Replaced(links, target.key.MachineID, target.key.SessionID)
	if !accepted {
		for _, a := range stopped {
			if a.key.MachineID == target.key.MachineID && a.key.SessionID == target.key.SessionID {
				return nil // the session is also the predecessor
			}
		}
		return release(ctx, id, AgentLinks{target}, time.Now().UTC(), func() bool { return owns(current()) })
	}
	return release(ctx, id, old, target.key.LinkedAt, func() bool {
		now := current()
		return owns(now) && slices.Equal(old, stopped.Replaced(now, target.key.MachineID, target.key.SessionID))
	})
}

// ActivateCompanion uses the original client message ID. The Companion enforces
// read-only dispatch in default mode, irrespective of the launcher's requested mode.
func ActivateCompanion(ctx context.Context, machine, session, text, clientMsgID, permission string, images []proto.Image, readonly bool,
	timeout time.Duration, call func(context.Context, string, string, any, any) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	params := map[string]any{"session_id": session, "text": text, "client_msg_id": clientMsgID}
	if readonly {
		params["permission_mode"] = proto.ModeDefault
	} else if permission != "" {
		params["permission_mode"] = permission
	}
	if len(images) > 0 {
		params["images"] = images
	}
	return call(ctx, machine, assistantwire.DeviceSessionSend, params, nil)
}

// CompleteCompanion discards a session only when it provably never got its first
// prompt. An uncertain send leaves both links intact and must not be retried.
func CompleteCompanion(ctx context.Context, id string, target AgentLink, stopped AgentLinks, linkedDone bool, linkErr error,
	timeout time.Duration, activate func() error, unknown func(error) bool,
	call func(context.Context, string, string, any, any) error, logf func(string, ...any),
	settle func(context.Context, bool) error) (launched bool, unconfirmed, err error) {
	err = linkErr
	if err == nil && !linkedDone {
		err = activate()
		if err != nil && unknown(err) {
			logf("task %s: deferred Companion activation has an unknown result; keeping the linked session: %v", id, err)
			return true, err, nil
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if err != nil || linkedDone {
		if stopErr := call(ctx, target.key.MachineID, "session.stop", map[string]any{"session_id": target.key.SessionID}, nil); stopErr != nil {
			logf("task %s: close deferred Companion session %s/%s: %v", id, target.key.MachineID, target.key.SessionID, stopErr)
			return true, nil, err
		}
	}
	if len(stopped) == 0 || linkedDone || linkErr != nil {
		return true, nil, err
	}
	if releaseErr := settle(ctx, err == nil); releaseErr != nil {
		logf("task %s: settle deferred handoff: %v", id, releaseErr)
		if err != nil {
			return true, nil, errors.Join(err, releaseErr)
		}
		return true, releaseErr, nil
	}
	return err == nil, nil, err
}

// RecordPlannedHandoff gives the outcome its own bounded write even when the
// original launch timed out. Include the full identity if the write fails.
func RecordPlannedHandoff(ctx context.Context, timeout time.Duration, todo, id, machine, session, agent, status, detail string,
	record func(context.Context, string, string, string, string, string, string) (assistantwire.TodoContextHandoff, error),
	logf func(string, ...any)) {
	if id == "" {
		return
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if _, err := record(write, id, machine, session, agent, status, detail); err != nil {
		logf("to-do %s: record %s handoff %s: %v", todo, status, id, err)
	}
}
