package keptwatch

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// SessionLister lists one machine's conversations.
type SessionLister func(ctx context.Context, machine string) ([]proto.Session, error)

// SessionFinder is the fallback identity/alias-aware session lookup.
type SessionFinder func(ctx context.Context, id, preferred string) (string, proto.Session, bool)

// FindTargetSession resolves a conversation id among the preferred machine and every announced device, then through
// the manager's alias-aware fallback. It is read-only and never starts or restarts a conversation.
func FindTargetSession(ctx context.Context, targetID, preferred string, deviceIDs []string, canonical func(string) string, sessions SessionLister, find SessionFinder) (string, proto.Session, bool) {
	var machines []string
	seen := map[string]bool{}
	add := func(m string) {
		if m == "" {
			return
		}
		canon := m
		if canonical != nil {
			canon = canonical(m)
		}
		if seen[canon] {
			return
		}
		seen[canon] = true
		machines = append(machines, m)
	}
	add(preferred)
	for _, id := range deviceIDs {
		add(id)
	}
	for _, m := range machines {
		if list, err := sessions(ctx, m); err == nil {
			for _, c := range list {
				if c.SessionID == targetID {
					machine := c.MachineID
					if machine == "" {
						machine = m
					}
					return machine, c, true
				}
			}
		}
	}
	return find(ctx, targetID, preferred)
}
