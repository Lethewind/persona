package node

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
)

// backgroundClaudes adapts the live Claude processes the node knows to the process rows the background-wait watch
// reads. The watch keeps its own lock and process snapshots.
func (n *Node) backgroundClaudes() []subagentlife.Claude {
	live := n.liveClaudes()
	out := make([]subagentlife.Claude, 0, len(live))
	for _, c := range live {
		out = append(out, subagentlife.NewClaude(c.SessionID, c.pid))
	}
	return out
}

func (n *Node) setAgyBackgroundWait(s *proto.Session, conversation string, tasks agy.BackgroundTasks, at time.Time) {
	if !agy.CanClassifyBackgroundWait(s) {
		return
	}
	hasShell, intentionalWait := false, false
	for task := range s.BlockingBackground() {
		kind, matched := tasks.FiniteShellKind(task.ID)
		if !matched || task.Kind != proto.BackgroundTaskKindShell || task.StartedAt.IsZero() {
			return
		}
		hasShell = true
		intentionalWait = intentionalWait || kind == agy.WaitKind
	}
	if !hasShell {
		return
	}
	id := agyAgent + "-" + conversation
	h := n.runtimes.ownerOf(id)
	if h == nil {
		return
	}
	h.mu.Lock()
	companion, worker := h.pid, h.agyACPPIDs[id]
	h.mu.Unlock()
	if companion <= 0 || worker <= 0 || companion == worker {
		return
	}
	idle := n.backgroundWatch.WorkerIdleSince(companion, worker, at, n.backgroundClaudes)
	if idle.IsZero() {
		return
	}

	brain, err := agyBrain(n.agyRootKnownFor(conversation), conversation)
	if err != nil {
		return
	}
	defer brain.Close()
	var output time.Time
	for task := range s.BlockingBackground() {
		name, _ := strings.CutPrefix(string(task.ID), conversation+"/")
		info, err := brain.Lstat(filepath.Join(".system_generated", "tasks", name+".log"))
		if err != nil || !info.Mode().IsRegular() {
			return
		}
		output = latest(output, latest(info.ModTime(), task.StartedAt))
	}
	s.BackgroundWaiting = at.Sub(output) >= subagentlife.OutputQuiet
	if quiet := latest(idle, output); s.BackgroundWaiting && !intentionalWait && at.Sub(quiet) >= subagentlife.StallAfter {
		s.BackgroundWaiting = false
		s.BackgroundStalledSince = proto.UnixTime32Of(quiet)
	}
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
