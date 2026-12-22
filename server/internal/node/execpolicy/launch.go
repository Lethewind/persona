package execpolicy

import (
	"maps"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// Check applies the same unknown-policy protection to files and commands.
// A launch marker alone can tighten a decision but never authorize a write.
func (p Snapshot) Check(protected, vouched bool, home string, roots func(proto.AssistantWriteBoundary) []string, unknownReason string, check func(writeboundary.Boundary) writeboundary.Decision) writeboundary.Decision {
	return p.CheckWithOSConfinement(protected, vouched, "", home, roots, unknownReason, check)
}

func (p Snapshot) CheckWithOSConfinement(protected, vouched bool, confinementKey, home string, roots func(proto.AssistantWriteBoundary) []string, unknownReason string, check func(writeboundary.Boundary) writeboundary.Decision) writeboundary.Decision {
	policy, _, known := p.Boundary()
	if policy.IsZero() && (known || !protected) {
		return writeboundary.Decision{}
	}
	var writable []string
	confined := false
	if known {
		writable = roots(policy)
		wantKey := writeboundary.ConfinementKey(home, !policy.IsZero(), policy.OSSandbox, writable)
		confined = wantKey != "" && confinementKey != "" && confinementKey == wantKey
	} else {
		policy.Mode = proto.AssistantWriteEnforce
	}
	d := check(writeboundary.New(string(policy.Mode), home, writable).WithOSConfinement(confined))
	if !known && (d.Action() == writeboundary.Confirm || d.Action() == writeboundary.Deny) {
		return d.AsDenied().WithReason(unknownReason)
	}
	if vouched && d.Action() == writeboundary.Allow {
		return writeboundary.Decision{}
	}
	return d
}

// LaunchPolicy distinguishes a verified off switch from a missing policy.
func (p Snapshot) LaunchPolicy() (proto.AssistantWriteBoundary, bool, bool) {
	b, _, current := p.Boundary()
	if b.IsZero() {
		return proto.AssistantWriteBoundary{}, current, current
	}
	b.Mode = proto.AssistantWriteEnforce
	if !b.OSSandbox || !current {
		b.WritableRoots = nil
	}
	return b, true, current
}

func KeepSandbox(own, held proto.AssistantWriteBoundary) bool {
	return own.OSSandbox && !held.OSSandbox
}

// Launches retains the protection of processes between connections.
type Launches struct {
	kept map[string]proto.AssistantWriteBoundary
}

func (l *Launches) Keep(id string, b proto.AssistantWriteBoundary) {
	if id == "" || b.IsZero() {
		return
	}
	if l.kept == nil {
		l.kept = make(map[string]proto.AssistantWriteBoundary)
	}
	l.kept[id] = cloneBoundary(b)
}

func (l *Launches) Merge(other Launches) {
	for id, b := range other.kept {
		if _, ok := l.kept[id]; !ok {
			l.Keep(id, b)
		}
	}
}

func (s *PolicyStore) Keep(id string, b proto.AssistantWriteBoundary) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.launches.Keep(id, b)
}

func (s *PolicyStore) Launches() Launches {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Launches{maps.Clone(s.launches.kept)}
}

func (s *PolicyStore) Adopt(l *Launches) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l.Merge(s.launches)
	s.launches = *l
	*l = Launches{}
}

func (s *PolicyStore) HasLaunch(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.launches.kept[id]
	return ok
}

func (s *PolicyStore) Forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.launches.kept, id)
}

func (s *PolicyStore) Launch(id string) proto.AssistantWriteBoundary {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, known, current := s.current.LaunchPolicy()
	kept, ok := s.launches.kept[id]
	if !known || (!current && KeepSandbox(kept, b)) {
		return cloneBoundary(kept)
	}
	if ok && current {
		if b.IsZero() {
			delete(s.launches.kept, id)
		} else {
			s.launches.kept[id] = cloneBoundary(b)
		}
	}
	return b
}
