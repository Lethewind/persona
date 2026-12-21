package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// Agent folder rules: per computer, folders whose sessions are blocked (the node collects nothing of them, #10053) or
// hidden (collected, left out of Agents and the assistant's view: agents_list, live snapshots, tasks, pushes). The rules
// live with the computer beside its blocked Claude config folders (internal/devices agentdirs.go); this file decides
// what the assistant leaves out: every rule switched on, blocking ones included, so the sessions of a node that does
// not block yet are hidden at least. The authoritative pending interaction inventory is never filtered by them
// (pendingInteractions): hiding is a view, not a lifecycle change.

// AgentDirs is where each computer's hidden Agent folders are kept (internal/devices.Devices).
type AgentDirs interface {
	// HiddenAgentDirs are machine id's rules and its home ("" before its node said); an unknown machine has none.
	HiddenAgentDirs(ctx context.Context, id string) ([]proto.HiddenAgentDir, string, error)
	// EditHiddenAgentDirs replaces machine id's rules by what edit makes of the current ones, one edit at a time.
	EditHiddenAgentDirs(ctx context.Context, id string, edit func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error)) ([]proto.HiddenAgentDir, error)
}

// HiddenAgentDirsChanged shows the machine's sessions again by its new rules (devices.Options.HiddenAgentDirsChanged):
// session rows reach the clients before their pending cards are replayed, so a card of a session shown again finds
// its row.
func (s *Service) HiddenAgentDirsChanged(machine string) {
	s.snapshotStale()
	s.sessionsChanged(machine)
	s.refreshPendingCards()
	s.boardChanged()
}

// Active supervised tasks stay visible: hiding ambient activity must never sever
// a task's supervision. Merely having been started by Persona is not an exemption.
func (s *Service) hiddenByDirectory(machine string, sess proto.Session) bool {
	if sess.Assistant || s.agentDirs == nil {
		return false
	}
	// A failed read (retried by the devices after a few seconds) hides nothing: the rules are off by default, and
	// hiding is a view, so a database hiccup must not take every session of the computer out of the lists. Once read,
	// the rules stay cached (only this manager writes them), so this is only before the first successful read.
	rules, home, err := s.agentDirs.HiddenAgentDirs(context.Background(), machine)
	patterns := proto.HiddenAgentDirPatterns(rules)
	if err != nil || len(patterns) == 0 {
		return false
	}
	m, _ := s.fleetMachine(machine)
	if m.isAssistant(sess) {
		return false
	}
	if home == "" {
		home = m.Home
	}
	matched := proto.DirPatternMatchedOn(sess.Cwd, home, m.HomeReal, patterns) != ""
	return matched && !s.directorySessionSupervised(machine, sess.SessionID)
}

func (s *Service) directoryHiddenSession(machine, sid string) bool {
	sess, ok := s.nodeSession(machine, sid)
	return ok && s.hiddenByDirectory(machine, sess)
}

// workspaceDirHidden returns a predicate matching cwds covered by machine's enabled Agent folder rules
// (hide or block). It fails open when rules cannot be read and returns nil when no enabled rules exist.
func (s *Service) workspaceDirHidden(ctx context.Context, machine string) func(string) bool {
	if s.agentDirs == nil || machine == "" {
		return nil
	}
	canon := s.effectiveBoardMachine(machine)
	rules, home, err := s.agentDirs.HiddenAgentDirs(ctx, canon)
	patterns := proto.HiddenAgentDirPatterns(rules)
	if err != nil || len(patterns) == 0 {
		return nil
	}
	m, _ := s.fleetMachine(canon)
	if home == "" {
		home = m.Home
	}
	return func(cwd string) bool {
		return cwd != "" && proto.DirPatternMatchedOn(cwd, home, m.HomeReal, patterns) != ""
	}
}

func visibleDirectorySessions(list []proto.Session) []proto.Session {
	return slices.DeleteFunc(slices.Clone(list), func(c proto.Session) bool { return c.HiddenByDirectory() })
}

// Read persisted supervision before deciding visibility; publishing its links is
// queued outside decoration to avoid reentering the session-list pipeline.
func (s *Service) directorySessionSupervised(machine, sid string) bool {
	loaded, err := s.loadTodoInventory(context.Background())
	if err != nil {
		s.logf("directory visibility: supervision unavailable: %v", err)
		return true
	}
	if loaded {
		s.inOrder(func() { s.syncLinkedTodoTokens(); s.sweepSourceReports() })
	}
	key := [2]string{s.canonical(machine), sid}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	t := s.todos.todos[s.todos.activeBySession[key]]
	return t != nil && t.DoneAt == nil && t.Supervision != nil && t.Supervision.Supervisor != ""
}

// hiddenDirSetting is persona_settings agents.hidden_dirs, the same get / add / remove as
// agents.blocked_claude_dirs beside it; add also switches an existing rule on or off.
func (s *Service) hiddenDirSetting() ownSetting {
	return ownSetting{Setting: settings.HiddenAgentDirsEntry(), get: s.getHiddenAgentDirs, change: s.changeHiddenAgentDirs}
}

func (s *Service) getHiddenAgentDirs(ctx context.Context) (string, error) {
	if s.agentDirs == nil {
		return "No machines.", nil
	}
	var b strings.Builder
	for _, m := range s.strictFleetMachines() {
		rules, home, err := s.agentDirs.HiddenAgentDirs(ctx, m.ID)
		if err != nil {
			return "", err
		}
		if home == "" {
			home = m.Home
		}
		fmt.Fprintf(&b, "%s (%s):", m.ID, m.Name)
		if len(rules) == 0 {
			b.WriteString(" no hidden folders\n")
			continue
		}
		b.WriteByte('\n')
		var sessions []proto.Session
		if s.devs != nil {
			sessions, _ = s.devs.Sessions(m.ID)
		}
		for _, r := range rules {
			if !r.Enabled {
				fmt.Fprintf(&b, "  - %s (%s, off)\n", r.Pattern, r.Action)
				continue
			}
			n := 0
			for _, sess := range sessions {
				// What the rule hides now: assistant conversations and active supervised tasks are exempt.
				if proto.DirPatternMatchedOn(sess.Cwd, home, m.HomeReal, []string{r.Pattern}) != "" && s.hiddenByDirectory(m.ID, sess) {
					n++
				}
			}
			fmt.Fprintf(&b, "  - %s (%s, on; matches %d sessions)\n", r.Pattern, r.Action, n)
		}
	}
	if b.Len() == 0 {
		return "No machines.", nil
	}
	return b.String(), nil
}

func (s *Service) changeHiddenAgentDirs(ctx context.Context, action string, v json.RawMessage) (*ownChange, error) {
	if s.agentDirs == nil {
		return nil, errors.New("hidden Agent folders are kept with the computers, and this manager carries none")
	}
	in, err := settings.ParseHiddenAgentDirInput(action, v)
	if err != nil {
		return nil, err
	}
	m, ok := s.fleetMachine(strings.TrimSpace(in.Machine()))
	if !ok {
		return nil, fmt.Errorf("no machine %q", in.Machine())
	}
	p, ok := proto.CleanDirPattern(in.Pattern())
	if !ok || !proto.ValidDirPattern(p) {
		return nil, fmt.Errorf("bad pattern %q: a path or glob starting with / or ~/ (on Windows also a drive or share: C:\\…, \\\\server\\share\\…), or a folder name glob starting with *", in.Pattern())
	}
	rules, _, err := s.agentDirs.HiddenAgentDirs(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	plan, err := settings.PlanHiddenAgentDirChange(action, m.ID, m.Name, p, in, rules)
	if err != nil {
		return nil, err
	}
	if plan.Noop() != "" {
		return &ownChange{summary: plan.Noop()}, nil
	}
	ch := &ownChange{
		summary:  plan.Summary(),
		cardText: plan.CardText,
		apply: func(ctx context.Context) (string, error) {
			// The edit is made on the rules as they are then, so a change made meanwhile is kept.
			if _, err := s.agentDirs.EditHiddenAgentDirs(ctx, m.ID, plan.Edit); err != nil {
				return "", err
			}
			return plan.Applied(), nil
		},
	}
	if s.confirmedFleetMachine(ctx, m.ID) {
		ch.reversible = &reversibleSetting{
			before: plan.Before(), after: plan.After(), restoreArgs: plan.RestoreArgs(),
			customSave: func(ctx context.Context) (string, error) {
				if _, err := s.agentDirs.EditHiddenAgentDirs(ctx, m.ID, plan.CheckedEdit); err != nil {
					return "", err
				}
				return plan.Applied(), nil
			},
		}
	}
	return ch, nil
}
