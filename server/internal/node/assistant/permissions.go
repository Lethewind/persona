package assistant

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/osproc"
)

// ResetPermissions drops grants installed by older nodes inside the agent process. An
// interrupt alone is insufficient for Codex: its process and session permissions survive the turn.
// The next message resumes the transcript; the hub remains the authority for future grants.
// The caller clears the task record only when a local process has exited.
func (o *Owner) ResetPermissions(ctx context.Context, id string, owned bool, connection *sync.Mutex, grants *larkgate.Always, runtimeSession func(string) bool) (restartRequired, exited bool, err error) {
	if id == "" || !owned {
		return true, false, fmt.Errorf("not an assistant conversation")
	}
	connection.Lock()
	grants.Forget(id) // in one hold with the process lookup: no "always" from before outlives the reset
	p := o.Session(id)
	connection.Unlock()
	if runtimeSession(id) {
		// The runtime protocol has no operation that clears session permissions. Do not pretend
		// session.interrupt does that or close a conversation the runtime might delete permanently.
		return true, false, nil
	}
	if p == nil || !p.Alive() {
		return false, false, nil
	}
	// A graceful stop can reap the launcher before its agent child exits, leaving cached
	// permissions alive. Revocation terminates the launcher's whole session immediately: a shell with job control runs
	// the agent in a process group of its own, which a signal to the launcher's group misses.
	if err := osproc.StopSession(p.PID(), true); err != nil && p.Alive() {
		return true, false, fmt.Errorf("stop assistant permission cache: %w", err)
	}
	// A child forked while that signal went out can miss it (macOS): sweep until the group is empty, so nothing of
	// the conversation lives on (#5942).
	osproc.SweepGroup(p.PID(), time.Second)
	p.CloseInput()
	select {
	case <-p.Exited():
		return false, true, nil
	case <-ctx.Done():
		return true, false, ctx.Err()
	}
}
