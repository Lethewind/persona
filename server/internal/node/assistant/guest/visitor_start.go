package guest

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// VisitorRegistry holds the runtime's process table. Registration precedes
// reserving the session in the record store and contacting the companion.
type VisitorRegistry[H comparable] interface {
	StartsVisitor(H, string) bool
	VisitorsStart(func(*nodekit.SessionProcesses, string), string)
	RunsIn(string, string) string
}

func ClaimVisitor(rows *record.Store, id string, before map[string]bool, start recordwire.VisitorStart, valid bool) error {
	if before == nil || before[id] || !valid || !rows.ReserveVisitor(id, start) {
		return nodekit.ErrVisitorMismatch
	}
	return nil
}

// Visit retains the original identity throughout a single runtime start.
type Visit[H comparable] struct {
	rows     *record.Store
	registry VisitorRegistry[H]
	before   map[string]bool
	id       string
	start    recordwire.VisitorStart
}

// StartVisitor records the assigned id before the program can ask for tools.
func StartVisitor[H comparable](ctx context.Context, rows *record.Store, registry VisitorRegistry[H], h H, runtime string, before map[string]bool, id string, flags Visitors, valid bool, start recordwire.VisitorStart) (*Visit[H], error) {
	if nodekit.VisitorRuntime(ctx) == "" {
		return nil, nil
	}
	known := flags.Visitor(id)
	if nodekit.VisitorElsewhere(ctx, runtime) || !known && before[id] {
		return nil, nodekit.ErrVisitorMismatch
	}
	if !registry.StartsVisitor(h, id) {
		return nil, nodekit.ErrVisitorSystem
	}
	start.Process = registry.RunsIn(id, "")
	start.Began = time.Now().UTC()
	if !known {
		if err := ClaimVisitor(rows, id, before, start, valid); err != nil {
			registry.VisitorsStart((*nodekit.SessionProcesses).NotStarted, id)
			return nil, err
		}
	}
	rows.NoteVisitorProcesses(registry.RunsIn)
	return &Visit[H]{rows, registry, before, id, start}, nil
}

// NeedsSnapshot restricts a second lookup to a new, unexpected identity.
// An earlier or concurrent owner always wins.
func (v *Visit[H]) NeedsSnapshot(answer string, err error, runtime string, underWay *nodekit.StartsUnderWay) bool {
	return v != nil && err == nil && answer != v.id && answer != "" && !v.before[answer] && !underWay.MayBe(runtime, answer)
}

// Answer never transfers an existing owner's session to a visitor. Only
// an unclaimed session that this start created may be interrupted.
func (v *Visit[H]) Answer(answer string, err error, now map[string]bool, valid bool, stop func(string) bool) error {
	if v == nil {
		return err
	}
	if err == nil && answer != v.id {
		theirs := ClaimVisitor(v.rows, answer, now, v.start, valid) == nil
		v.registry.VisitorsStart(func(s *nodekit.SessionProcesses, id string) {
			s.Astray(id, map[bool]string{false: answer}[v.before[answer]], theirs)
		}, v.id)
		if theirs && stop(answer) {
			v.registry.VisitorsStart((*nodekit.SessionProcesses).Stopped, v.id)
		}
		err = nodekit.ErrVisitorMismatch
	} else if runtimeextras.StartRefused(err) {
		v.registry.VisitorsStart((*nodekit.SessionProcesses).NotStarted, v.id)
	}
	v.rows.NoteVisitorProcesses(v.registry.RunsIn)
	return err
}
