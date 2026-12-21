package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	machineops "github.com/nwverse/persona/server/internal/machineops"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sysmon"
)

// Machine health (#20496, docs/server/machines.md "Health problems"): what keeps this computer from running Agents, a
// disk nearly full, the user's processes or the node's open files near their limit (sysmon.Health). The cache and
// refresh engine live in machineops (health.go); this shell keeps the Node fields and the coded start refusal.

// healthEvery is the cache TTL; the canonical value lives with the engine.
const healthEvery = machineops.HealthEvery

// machineHealth is the node-visible alias for the engine's monitor, so the
// white-box suite keeps its read/readDisk injection fields.
type machineHealth = machineops.HealthMonitor

// healthChanges/healthLine are the pure health-log rendering in node/netdiag; the lowercase wrappers keep the root
// refresh loop and its tests on the old entry points.
func healthChanges(before, after []proto.MachineProblem) []string {
	return machineops.HealthChanges(before, after)
}

func healthLine(p proto.MachineProblem) string { return machineops.HealthLine(p) }

// machineProblems is the health for the sample taken at now: read again when older than healthEvery.
func (n *Node) machineProblems(now time.Time) []proto.MachineProblem {
	return n.health.Problems(now, n.home, n.dir, n.logf)
}

// machineDisks are the writable disks the latest health read saw, with their free space: they go out with the sample
// for the hub's free-disk line, and cost no read of their own.
func (n *Node) machineDisks() []proto.DiskSpace {
	return n.health.Disks()
}

// refreshHealth reads the health now, keeps it for the samples, and logs what appeared, changed or went away.
func (n *Node) refreshHealth(now time.Time) []proto.MachineProblem {
	return n.health.Refresh(now, n.home, n.dir, n.logf)
}

// healthPaths are the directories whose disks matter.
func (n *Node) healthPaths() []sysmon.HealthPath {
	return n.health.Paths(n.home, n.dir)
}

// noteWorkspace puts dir first among the directories whose disk is checked.
func (n *Node) noteWorkspace(dir string) {
	n.health.NoteWorkspace(dir)
}

// startHealthRefusal is the refusal of an Agent start in cwd that a critical problem would break; nil when none would.
func (n *Node) startHealthRefusal(ctx context.Context, cwd string) error {
	blocking := n.health.StartBlocking(ctx, cwd, time.Now(), n.home, n.dir, n.logf)
	if blocking == nil {
		return nil
	}
	return refusal(proto.MachineUnhealthy, apierr.MachineProblemText(i18n.From(ctx), *blocking), apierr.MachineProblemData(*blocking))
}
