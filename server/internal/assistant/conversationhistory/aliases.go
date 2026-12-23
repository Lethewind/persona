package conversationhistory

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type Computers interface {
	Canonical(string) string
}

// Physical equivalence comes from authenticated devices, never node-supplied identities or the public transport projection.
func SamePhysicalMachine(d Computers, a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if d != nil {
		return d.Canonical(a) == d.Canonical(b)
	}
	return a == b
}

// RootMachine is the id c is registered under when machine only names the same computer by another of its ids, and
// machine itself otherwise. c must come from PhysicalConversation, which refuses ids that name different roots.
func RootMachine(d Computers, c *db.LogicalConversation, machine, session string) string {
	if c != nil && c.SessionID == session && SamePhysicalMachine(d, c.MachineID, machine) {
		return c.MachineID
	}
	return machine
}

func PhysicalAliases(d Computers, machine string) []string {
	out := []string{machine}
	if d != nil {
		out = append(out, d.Canonical(machine))
		if aliases, ok := d.(interface{ PhysicalAliases(string) []string }); ok {
			out = append(out, aliases.PhysicalAliases(machine)...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Resolve every physical alias, including when the first key matches.
// A merge that exposes two distinct logical roots must fail closed.
func resolvePhysical(aliases []string, session string, lookup LogicalLookup) (*db.LogicalConversation, error) {
	var found *db.LogicalConversation
	for _, alias := range aliases {
		c, err := lookup(alias, session)
		if err != nil {
			return nil, err
		}
		if c == nil {
			continue
		}
		if found != nil && (found.MachineID != c.MachineID || found.SessionID != c.SessionID) {
			return nil, db.ErrConversationEpoch
		}
		found = c
	}
	return found, nil
}

// PhysicalConversation reads the durable store, where deleted rows still
// exist and must reject a lookup through any of the computer's aliases.
func PhysicalConversation(ctx context.Context, lookup func(context.Context, string, string) (*db.LogicalConversation, error), aliases []string, session string) (*db.LogicalConversation, error) {
	return resolvePhysical(aliases, session, func(alias, id string) (*db.LogicalConversation, error) {
		c, err := lookup(ctx, alias, id)
		if err == nil && c != nil && c.Deleted {
			return nil, db.ErrConversationDeleted
		}
		return c, err
	})
}

// IndexLookup resolves physical sessions against an already loaded index.
// All readers use the same conflict rule, including live usage attribution.
func IndexLookup(index map[[2]string]*db.LogicalConversation, aliases func(string) []string) LogicalLookup {
	return func(machine, session string) (*db.LogicalConversation, error) {
		return resolvePhysical(aliases(machine), session, func(alias, id string) (*db.LogicalConversation, error) {
			return index[[2]string{alias, id}], nil
		})
	}
}

// Lookup considers both forms of a transcript prefix in one ambiguity check.
// Each caller supplies only the visible registrations on its own machines.
func Lookup(machines []string, id string, readPrefix bool, allow func(proto.Session) bool,
	sessions func(string) ([]proto.Session, error), registrations func(string) []proto.Session,
	canonical func(string) string, dedupe func([]proto.Session) []proto.Session) (proto.Session, error) {
	var alias string
	if readPrefix && len(id) >= 8 && !strings.HasPrefix(id, "agy-") {
		alias = "agy-" + id
	}
	var listErr error
	seen := map[[2]string]bool{}
	var found []proto.Session
	for i, machine := range machines {
		list, err := sessions(machine)
		if err != nil {
			if i == 0 {
				listErr = err // a registered durable row may still be recoverable
			}
			continue
		}
		for _, c := range list {
			mid := cmp.Or(c.MachineID, machine)
			key := [2]string{canonical(mid), c.SessionID}
			if seen[key] {
				continue
			}
			seen[key] = true
			if !c.Assistant || allow != nil && !allow(c) {
				continue
			}
			c.MachineID = mid
			if c.SessionID == id {
				return c, nil
			}
			if len(id) >= 8 && (strings.HasPrefix(c.SessionID, id) || alias != "" && strings.HasPrefix(c.SessionID, alias)) {
				found = append(found, c)
			}
		}
	}
	if len(found) == 0 {
		registered := registrations(id)
		if alias != "" {
			registered = append(registered, registrations(alias)...)
		}
		for _, c := range registered {
			if !c.Assistant || allow != nil && !allow(c) {
				continue
			}
			if c.SessionID == id {
				return c, nil
			}
			found = append(found, c)
		}
	}
	found = dedupe(found)
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		if listErr != nil {
			return proto.Session{}, listErr
		}
		return proto.Session{}, fmt.Errorf("no conversation %q (conversations_list has the ids)", id)
	}
	return proto.Session{}, fmt.Errorf("%q is the start of %d conversations: give more of the id", id, len(found))
}
