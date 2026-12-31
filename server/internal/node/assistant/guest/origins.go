package guest

import (
	"context"
	"iter"
	"slices"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Origins collects the processes that can speak for visitor sessions in
// this lookup. A companion can run several sessions, including the owner's.
type Origins struct {
	flags   Visitors
	process func(int) (string, int)
	at      nodekit.VisitorProcesses
	live    bool
}

// Visitors queries the session owner's record and launch evidence.
type Visitors interface{ Visitor(string) bool }

func NewOrigins(flags Visitors, process func(int) (string, int)) Origins {
	return Origins{flags: flags, process: process, at: nodekit.VisitorProcesses{}}
}

// Isolated workers run outside the companion's process. OpenCode reports
// this per session rather than for the whole connection.
func (o *Origins) Isolated(listed, supported bool, runtime string, alone func() bool) bool {
	o.live = o.live || listed
	return listed && (supported || runtime == "opencode" && alone())
}

func (o *Origins) Track(id, process, runtime string, listed bool, pid int, pidOf func(string) int) {
	if kept, alone := nodekit.VisitorProcessRunning(process); kept > 0 {
		o.live = true
		o.at.Add(kept, id, alone)
	}
	if listed {
		o.at.Add(pid, id, false)
		if runtime == "pi-files" {
			o.at.Add(pidOf("pi-web"), id, false)
		}
	}
}

func (o *Origins) ObserveLocal(running, ended bool, assistant func() bool) {
	o.live = o.live || running || !ended && !assistant()
}

func (o Origins) Live() bool { return o.live }

func (o Origins) MayAsk(pid int, unnamed bool, owns func() bool) bool {
	return !unnamed || o.at[pid] == nil || owns()
}

func CanAsk(id string, unsure []string, session string, owns func(string) bool) bool {
	return len(unsure) == 0 && (id == "" || session == id && owns(id))
}

func (o Origins) Below(line, node []int, self int) []int {
	delete(o.at, self)
	return nodekit.Below(line, node)
}

// Active avoids a pane refresh when no visitor can own this process.
func (o Origins) Active(line []int) bool {
	return o.live || slices.ContainsFunc(line, func(pid int) bool {
		id, _ := o.process(pid)
		return o.flags.Visitor(id)
	})
}

// Attribute inspects the outermost runtime first. An inner runtime cannot
// claim the owner's identity from inside a visitor session.
func (o Origins) Attribute(line []int, candidates iter.Seq2[string, bool]) (string, []string) {
	for id, recordedVisitor := range candidates {
		if recordedVisitor || o.flags.Visitor(id) {
			return id, nil
		}
	}
	for i := len(line) - 1; i >= 0; i-- { // from the outside: a runtime inside a visitor's session does not say whose a process is
		id, runtime := o.process(line[i])
		if in, unsure := o.at.Of(line[slices.Index(line, runtime)+1:]); id == "" || in != "" || len(unsure) > 0 {
			continue
		} else if o.flags.Visitor(id) {
			return id, nil
		}
		delete(o.at, runtime) // the owner's: what else that runtime runs is not asking
	}
	return o.at.Of(line)
}

func ProcessSession(rows *record.Store, session, asked string) string {
	if asked != "" {
		if _, recorded := rows.Get(session); !recorded {
			return asked
		}
	}
	return session
}

// Left accounts for a visitor program even when its session is no longer
// listed by a connected runtime.
func (o Origins) Left(session string, unsure []string, line []int, inPane func(int) bool) (string, []string) {
	left, may := nodekit.VisitorLeft(line, o.flags.Visitor, inPane)
	if left != "" || session == "" && len(unsure) == 0 {
		return left, may
	}
	return session, unsure
}

// NeedsBinding keeps the discovery reply available during reload. The tools
// endpoint reports missing state itself. Every actual call must wait.
func NeedsBinding(ctx context.Context, req *nodeclient.Request, loaded func(context.Context) error) (bind, allow bool) {
	if req.Kind != "mcp.tools" && req.Kind != "mcp.call" && req.Kind != "cli.call" {
		return false, true
	}
	if loaded(ctx) != nil {
		return false, req.Kind == "mcp.tools"
	}
	return true, false
}

// Binding accepts a claimed session only when it is the sole possible visitor.
func Binding(claimed, id string, unsure []string) (string, bool) {
	if len(unsure) == 1 && claimed == unsure[0] {
		return claimed, true
	}
	return id, len(unsure) == 0
}

func Bind(req *nodeclient.Request, id, paneSession, codexSession string) {
	req.SessionID = id
	if paneSession != id {
		req.Pane = ""
	}
	if codexSession != id {
		req.CodexThreadID = ""
	}
}

func (d Sessions) Caller(id string, known bool) bool {
	if !known || id == "" {
		return false
	}
	guest, _, _, _, _ := d.Resolve(id, "")
	return guest
}
