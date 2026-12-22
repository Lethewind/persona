package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
)

func (s *Service) sameMachine(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if s.devs != nil {
		return s.physicalSameMachine(a, b)
	}
	return a == b
}

func (s *Service) beginAssistantStartSpace(machine, space, sessionID string) func() {
	if s.devs != nil {
		machine = s.devs.Canonical(machine)
	}
	return s.startingAssistants.Begin(machine, space, sessionID)
}

func (s *Service) startingSpace(machine, sessionID string) (space string, known, ambiguous bool) {
	if machine == "" {
		return "", false, false
	}
	if s.devs != nil {
		machine = s.devs.Canonical(machine)
	}
	return s.startingAssistants.Space(machine, sessionID)
}

func (s *Service) startedAssistantOn(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" {
		return false
	}
	s.origins.mu.Lock()
	defer s.origins.mu.Unlock()
	if !s.originsLocked(ctx) {
		return false
	}
	o := s.origins.m[session]
	return o != nil && o.By == originByStart && s.sameMachine(machine, o.MachineID)
}

// assistantCaller checks the connection's machine before considering the session. The node's
// assistant flag selects the tool set; it does not grant access to it. Unknown sessions on the
// configured machines are permitted during startup (including Codex's temporary proc-* IDs).
func (s *Service) assistantCaller(ctx context.Context, machine, session string) bool {
	if machine == "" {
		return false
	}
	cfg := s.settings(ctx)
	allowed := s.sameMachine(machine, cfg.MachineID) ||
		s.sameMachine(machine, s.hello(ctx).Models.InboxAgentMachine) ||
		s.startingAssistants.Active(s.canonical(machine))
	startedHere := s.startedAssistantOn(ctx, machine, session)
	if startedHere {
		allowed = true
	} else if session != "" && !allowed && s.isBackgroundCallerOn(ctx, machine, session) {
		allowed = true
	}
	if !allowed {
		return false
	}
	sess, known := s.nodeSession(machine, session)
	if known && sess.PaneID != "" {
		return false
	}
	if _, guest, err := s.guestOf(ctx, machine, session); err != nil {
		return false
	} else if guest {
		return true
	} // its tool whitelist and no-context rule are enforced separately
	if known && sess.Cwd != "" {
		m, ok := s.fleetMachine(machine)
		if ok && m.isAssistant(sess) {
			return true
		}
		// A background supervisor or its forked round branch (no host pane) keeps its assistant tool
		// authorization even if its listed cwd drifted (e.g. after a Bash cd or forked transcript).
		if s.isBackgroundCallerOn(ctx, machine, session) {
			return true
		}
		// A headless conversation started by this manager (originByStart) stays authorized in custom
		// working directories (#20844) and before fleetMachine's home is populated, excluding plain guest
		// directories and other managers' assistant directories.
		return startedHere && sessionauth.AllowsStartedCustomCwd(sess.Cwd, s.id, m.Home, m.DataDir)
	}
	return true
}

// Runtime tool discovery has no session ID, even when reconnecting an existing assistant.
// A machine the manager has started an assistant on can rediscover the schema; calls still
// require assistantCaller and the recorded session. Backfilled node claims grant neither.
func (s *Service) assistantDiscovery(ctx context.Context, machine, session string) bool {
	if s.assistantCaller(ctx, machine, session) {
		return true
	}
	if session != "" || machine == "" {
		return false
	}
	s.origins.mu.Lock()
	defer s.origins.mu.Unlock()
	if !s.originsLocked(ctx) {
		return false
	}
	for _, o := range s.origins.m {
		if o.By == originByStart && s.sameMachine(machine, o.MachineID) {
			return true
		}
	}
	return false
}
