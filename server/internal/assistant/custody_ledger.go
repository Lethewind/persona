package assistant

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/custody/custodyadapt"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/db"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome" // the package's tests declare an outcome
	"github.com/nwverse/persona/server/internal/i18n"
)

// Custody: who answers for a dispatched agent (package custody). Every launch path records the party that started an
// agent in one table (assistant_custody), next to the
// records it already kept: the in-memory subagent index (A2A, dispatch and task_spawn links, subagent_index.go) and a
// to-do's supervision. Reads go through custodyRows, which takes the stored record first and the older records after
// it, so agents started before the table existed resolve the same way. The chain an agent's cards climb is
// custodyChain: the agents that started it, the conversation that dispatched it, the active supervisor of its
// space, and main. The owner is never on it.
//
// A to-do's agents answer to the to-do's current supervisor while supervision still keeps its own record (a
// supervisor moves without touching custody): the read takes the to-do's supervisor for an agent the to-do holds, and
// the stored row keeps how and for which to-do it was started.

// custodyDepth bounds how many parent agents a chain walks: agents dispatching agents never nest this deep, and a
// record that loops stops here rather than reading forever.
const custodyDepth = 8

// custodyWriteTimeout bounds a custody write made on a launch path that holds no request context of its own.
const custodyWriteTimeout = 2 * time.Second

// custodyUnsetMain is a non-matching placeholder passed to custody.NewLedger when Settings.Main is unset (for example
// in unit tests), so direct custody parents and space leads still authorize without matching any real conversation.
const custodyUnsetMain = "\x00unset-main"

type custodyStore interface {
	PutCustody(ctx context.Context, r db.CustodyRow) error
	Custody(ctx context.Context, machine, session string) (*db.CustodyRow, error)
}

func (s *Service) custodyStore() custodyStore {
	st, ok := s.store().(custodyStore)
	if !ok || st == nil {
		return nil
	}
	return st
}

// noteCustody records that the party parentMachine/parentSession started the agent machine/session, beside the
// launch path's own record. The parent's kind is told here (custodyParentKind); a failed write is logged and the
// older records still answer for the agent.
func (s *Service) noteCustody(ctx context.Context, row db.CustodyRow) {
	st := s.custodyStore()
	if st == nil || row.ChildMachine == "" || row.ChildSession == "" || row.ParentSession == "" {
		return
	}
	if row.ParentKind == "" {
		row.ParentKind = s.custodyParentKind(ctx, row.ParentMachine, row.ParentSession)
	}
	if ctx == nil || ctx.Err() != nil {
		ctx = s.runCtx()
	}
	ctx, cancel := context.WithTimeout(ctx, custodyWriteTimeout)
	defer cancel()
	if err := st.PutCustody(ctx, row); err != nil {
		s.logf("custody: record %s/%s: %v", row.ChildMachine, row.ChildSession, err)
	}
}

// noteTodoCustody records the custody of an agent a to-do linked: the to-do's supervisor (its origin before one is
// set) answers for it. An agent task_spawn started for another agent keeps that agent (recordSubagentLink writes it),
// and a to-do with neither a supervisor nor an origin (one the owner made by hand) records nothing.
func (s *Service) noteTodoCustody(ctx context.Context, todoID, machine, session, source string) {
	if source == sourceSpawned {
		return
	}
	t, ok := s.todoNow(todoID)
	if !ok {
		return
	}
	kind, mid, sid := todoCustodyParent(cmp.Or(supervisorOf(t), t.Origin))
	s.noteCustody(ctx, db.CustodyRow{ChildMachine: machine, ChildSession: session, ParentKind: kind, ParentMachine: mid, ParentSession: sid, Origin: "todo", TodoID: todoID})
}

func todoCustodyParent(ref string) (string, string, string) {
	if machine, session, ok := parseLeaderRef(ref); ok {
		return db.CustodyParentAgent, machine, session
	}
	return db.CustodyParentConversation, "", ref
}

// custodyParentKind tells whether the party machine/session that started an agent is an assistant conversation or an
// agent, from what the manager holds in memory: it runs on launch paths, so it never calls a computer. Main and the
// leaders are conversations; a session the node lists says what it is; a session a launch or an open to-do names is an
// agent. A party none of them tells is read as a conversation, the usual dispatcher; its machine is kept either way.
func (s *Service) custodyParentKind(ctx context.Context, machine, session string) string {
	if role := s.supervisionRoleOf(ctx, session); machine == "" || role.IsMain() || role.IsLeader() {
		return db.CustodyParentConversation
	}
	if s.listedAssistant(machine, session) {
		return db.CustodyParentConversation
	} else if _, listed := s.nodeSession(machine, session); listed {
		return db.CustodyParentAgent
	}
	key := [2]string{machine, session}
	s.fleet.subagentsMu.RLock()
	_, launched := s.fleet.subagents[key]
	s.fleet.subagentsMu.RUnlock()
	s.todos.mu.RLock()
	_, working := s.todos.activeBySession[key]
	s.todos.mu.RUnlock()
	if launched || working {
		return db.CustodyParentAgent
	}
	return db.CustodyParentConversation
}

// custodyRows are the records of the agent machine/session, the one that decides first: a to-do the agent works for
// (its current supervisor), the stored custody record, then the subagent index (A2A, dispatch and task_spawn links
// kept before the table existed).
func (s *Service) custodyRows(ctx context.Context, machine, session string) []db.CustodyRow {
	if machine == "" || session == "" {
		return nil
	}
	var rows []db.CustodyRow
	var stored *db.CustodyRow
	if st := s.custodyStore(); st != nil {
		r, err := st.Custody(ctx, machine, session)
		if err != nil {
			s.logf("custody: read %s/%s: %v", machine, session, err)
		}
		if r != nil && r.ParentKind == db.CustodyParentAgent && s.listedAssistant(r.ParentMachine, r.ParentSession) {
			r.ParentKind = db.CustodyParentConversation // written while unmarked node rows read conversations as agents
		}
		stored = r
	}
	if r, ok := s.custodyOfTodo(ctx, machine, session, stored); ok {
		rows = append(rows, r)
	}
	if stored != nil {
		rows = append(rows, *stored)
	}
	if link, ok := s.lookupSubagentLink(ctx, machine, session); ok && link.ParentSession != "" {
		rows = append(rows, db.CustodyRow{
			ChildMachine: machine, ChildSession: session,
			ParentKind:    s.custodyParentKind(ctx, link.ParentMachine, link.ParentSession),
			ParentMachine: link.ParentMachine, ParentSession: link.ParentSession,
			Origin: link.Origin, A2ATaskID: link.A2ATaskID,
		})
	}
	return rows
}

// custodyOfTodo is the record of an agent an open to-do holds: the to-do's supervisor (its origin before one is set)
// answers for it. An agent task_spawn started for another agent keeps that agent as its parent (the stored record or
// the subagent index says so), and so does any agent whose stored record names an agent.
func (s *Service) custodyOfTodo(ctx context.Context, machine, session string, stored *db.CustodyRow) (db.CustodyRow, bool) {
	if stored != nil && stored.ParentKind == db.CustodyParentAgent {
		return db.CustodyRow{}, false
	}
	if link, ok := s.lookupSubagentLink(ctx, machine, session); ok && link.ParentSession != "" &&
		s.custodyParentKind(ctx, link.ParentMachine, link.ParentSession) == db.CustodyParentAgent {
		return db.CustodyRow{}, false
	}
	s.todos.mu.RLock()
	id := s.todos.activeBySession[[2]string{machine, session}]
	t := s.todos.todos[id]
	var parent string
	if t != nil {
		parent = cmp.Or(supervisorOf(*t), t.Origin)
	}
	s.todos.mu.RUnlock()
	if id == "" || parent == "" {
		return db.CustodyRow{}, false
	}
	kind, mid, sid := todoCustodyParent(parent)
	return db.CustodyRow{ChildMachine: machine, ChildSession: session, ParentKind: kind, ParentMachine: mid, ParentSession: sid, Origin: "todo", TodoID: id}, true
}

// custodyChain is the chain the cards of the agent machine/session climb, and whether one could be told: an agent no
// record names (one the owner started by hand) has none, and its cards stay where they go today.
func (s *Service) custodyChain(ctx context.Context, machine, session string) (custody.Chain, bool) {
	main, facts := s.custodyFacts(ctx, machine, session)
	child := custodyadapt.Record{Kind: db.CustodyParentAgent, Machine: machine, Session: session}
	chain, f := kitoutcome.Unpack(facts.Resolve(main, child))
	return chain, f == nil
}

func (s *Service) custodyConversationChain(ctx context.Context, conversation string) (custody.Chain, bool) {
	var zero custody.Chain
	main := s.settings(ctx).Main
	if main == "" || conversation == "" {
		return zero, false
	}
	var facts custodyadapt.Facts
	s.custodyPlaces(ctx, map[string]bool{conversation: true}, &facts)
	chain, f := kitoutcome.Unpack(facts.ResolveConversation(main, conversation))
	return chain, f == nil
}

func (s *Service) custodyFacts(ctx context.Context, machine, session string) (string, custodyadapt.Facts) {
	main := s.settings(ctx).Main
	var rows []db.CustodyRow
	conversations := map[string]bool{}
	seen := map[[2]string]bool{}
	m, sid := machine, session
	for range custodyDepth {
		if seen[[2]string{m, sid}] {
			break
		}
		seen[[2]string{m, sid}] = true
		found := s.custodyRows(ctx, m, sid)
		if len(found) == 0 {
			break
		}
		rows = append(rows, found...)
		first := found[0]
		if first.ParentKind != db.CustodyParentAgent {
			conversations[first.ParentSession] = true
			break
		}
		m, sid = first.ParentMachine, first.ParentSession
	}
	var facts custodyadapt.Facts
	for _, r := range rows {
		facts.Link(custodyadapt.Record{Kind: db.CustodyParentAgent, Machine: r.ChildMachine, Session: r.ChildSession},
			custodyadapt.Record{Kind: r.ParentKind, Machine: r.ParentMachine, Session: r.ParentSession})
	}
	s.custodyPlaces(ctx, conversations, &facts)
	return main, facts
}

// custodyPlaces resolves every lead from one snapshot.
func (s *Service) custodyPlaces(ctx context.Context, conversations map[string]bool, facts *custodyadapt.Facts) {
	main := s.settings(ctx).Main
	ids := slices.DeleteFunc(slices.Sorted(maps.Keys(conversations)), func(id string) bool { return id == "" || id == main })
	if len(ids) == 0 {
		return
	}
	told := s.conversationSpaces(ctx, ids)
	s.supervisors(ctx).Place(ctx, ids, func(id string) (string, bool) {
		t := told[id]
		return t.space, t.known
	}, facts.Place)
}

func (s *Service) supervisors(ctx context.Context) supervisionstore.Directory {
	cfg := s.settings(ctx)
	return supervisionstore.Open(s.store(), cfg.Main, cfg.BackgroundSupervisor, func(ctx context.Context, id string) bool {
		origin, guest := s.conversationAgyRestriction(ctx, id)
		_, _, external, err := s.externalAgentOriginOf(ctx, "", id)
		source, _, _, _, _, sourceErr := s.conversationOriginOf(ctx, "", id)
		return guest || origin == OriginInbox || external || err != nil || sourceErr != nil ||
			supervisionstore.RestrictedOrigin(source) || s.activeTodoOf(cfg.MachineID, id) != ""
	}).Shared(&s.directions.seats, cfg.Leaders, func(ctx context.Context, add func(string, string, string)) {
		for _, e := range s.tracks(ctx) {
			if !e.Archived {
				add(e.Slug, e.Supervisor, e.Title)
			}
		}
	}, func(ctx context.Context, before, after []string) {
		s.prefs.profile.Expire()
		s.tracksChanged()
		for _, id := range before {
			s.handOverEndedSeat(ctx, id)
		}
		// Space-only conversations keep their fingerprint in the role supplement.
		spaceOnly := func(id string) bool { return s.directionOf(id) == nil }
		s.directionRolesChanged(ctx, slices.DeleteFunc(before, spaceOnly), slices.DeleteFunc(after, spaceOnly))
		s.mcpChanges.Notify()
	})
}

func (s *Service) migrateSupervisors(ctx context.Context) {
	s.supervisors(ctx).Migrate(ctx, func(slug string, err error) {
		s.logf("space supervisor migration %q: %v", slug, err)
		if main := s.settings(ctx).Main; main != "" && errors.Is(err, supervisionstore.ErrAssignment) {
			s.relayOrQueue(ctx, main, relayMsg{From: "supervisors", FromTitle: "Persona", Tool: taskEndTool, WakeReason: "supervisor_migration:" + slug, Text: i18n.T(s.lang(ctx), "assistant-supervisors.warning", i18n.Args{"space": slug}), At: time.Now().UTC()})
		}
	})
	s.tracksChanged()
}

func (s *Service) supervisionRoleOf(ctx context.Context, id string) supervisionrole.Role {
	return s.supervisors(ctx).SupervisionRoleOf(ctx, id)
}

func (s *Service) activeSupervisor(ctx context.Context, id string) (supervisionstore.Record, bool) {
	return s.supervisors(ctx).ActiveSupervisor(ctx, id)
}

func (s *Service) spaceSupervisorOf(ctx context.Context, slug string) (supervisionstore.Record, bool) {
	return s.supervisors(ctx).SpaceSupervisorOf(ctx, slug)
}

func (s *Service) supervisionChainAbove(ctx context.Context, id string) []string {
	space, _ := s.conversationSpace(ctx, id)
	return s.supervisors(ctx).SupervisionChainAbove(ctx, id, space)
}

func (s *Service) canGovern(ctx context.Context, id string, t supervisionstore.Target) bool {
	return s.supervisors(ctx).CanGovern(ctx, id, t)
}

// custodyLevels is the chain of the agent machine/session as rows, nearest first; nil when no record names it.
func (s *Service) custodyLevels(ctx context.Context, machine, session string) []custodyadapt.Record {
	chain, ok := s.custodyChain(ctx, machine, session)
	if !ok {
		return nil
	}
	return custodyadapt.Levels(chain)
}

// custodyCallerRecord turns a caller (assistant conversation or agent) into a custodyadapt.Record: an assistant
// conversation is named by its session id alone even when the caller passed its home machine id (as A2A tools do).
func (s *Service) custodyCallerRecord(ctx context.Context, callerMachine, callerSession string) custodyadapt.Record {
	if callerMachine == "" || s.custodyParentKind(ctx, callerMachine, callerSession) == db.CustodyParentConversation {
		return custodyadapt.Record{Kind: db.CustodyParentConversation, Session: callerSession}
	}
	return custodyadapt.Record{Kind: db.CustodyParentAgent, Machine: callerMachine, Session: callerSession}
}

// custodyAuthorize decides whether caller may perform action on targetMachine/targetSession (running in optional
// targetSpace): custody ancestors, the space lead, and main are allowed directly without user confirmation; others
// defer to space defaults for list/read or require user confirmation for mutating actions.
func (s *Service) custodyAuthorize(ctx context.Context, callerMachine, callerSession, targetMachine, targetSession, targetSpace string, action custody.Action) custody.Access {
	if callerSession == "" {
		if action == custody.ActionList() || action == custody.ActionRead() {
			return custody.AccessSpaceDefault()
		}
		return custody.AccessConfirm()
	}
	main, facts := s.custodyFacts(ctx, targetMachine, targetSession)
	if main == "" {
		main = custodyUnsetMain
	}
	caller := s.custodyCallerRecord(ctx, callerMachine, callerSession)
	target := custodyadapt.Record{Kind: db.CustodyParentAgent, Machine: targetMachine, Session: targetSession}
	return facts.Authorize(main, caller, target, targetSpace, action)
}

// custodyIsDescendant says whether targetMachine/targetSession is caller's own custody descendant: dispatched or
// supervised by caller, by an agent under caller, or by a conversation in a space caller leads. Main only matches
// agents dispatched or supervised directly by main (or an agent under main), never another conversation's agent via
// main's global level-4 fallback.
func (s *Service) custodyIsDescendant(ctx context.Context, callerMachine, callerSession, targetMachine, targetSession string) bool {
	if callerSession == "" || targetMachine == "" || targetSession == "" {
		return false
	}
	main, facts := s.custodyFacts(ctx, targetMachine, targetSession)
	if main == "" {
		main = custodyUnsetMain
	}
	child := custodyadapt.Record{Kind: db.CustodyParentAgent, Machine: targetMachine, Session: targetSession}
	chain, f := kitoutcome.Unpack(facts.Resolve(main, child))
	if f != nil {
		return false
	}
	caller := s.custodyCallerRecord(ctx, callerMachine, callerSession)
	hasNonMainOwner := false
	for _, lvl := range custodyadapt.Levels(chain) {
		switch lvl.Kind {
		case "agent":
			if caller.Kind == db.CustodyParentAgent && caller.Machine == lvl.Machine && caller.Session == lvl.Session {
				return true
			}
		case "session", "lead":
			hasNonMainOwner = true
			if caller.Kind == db.CustodyParentConversation && caller.Session == lvl.Session {
				return true
			}
		case "main":
			if !hasNonMainOwner && caller.Kind == db.CustodyParentConversation && caller.Session == lvl.Session {
				return true
			}
		}
	}
	return false
}

// custodySpaceOfAgent returns the space of the dispatching conversation on machine/session's custody chain, or "" when
// the agent has no custody record or its dispatching conversation is in the main space.
func (s *Service) custodySpaceOfAgent(ctx context.Context, machine, session string) string {
	main, facts := s.custodyFacts(ctx, machine, session)
	if main == "" {
		main = custodyUnsetMain
	}
	child := custodyadapt.Record{Kind: db.CustodyParentAgent, Machine: machine, Session: session}
	chain, f := kitoutcome.Unpack(facts.Resolve(main, child))
	if f != nil {
		return ""
	}
	for _, lvl := range custodyadapt.Levels(chain) {
		if lvl.Kind == "session" || lvl.Kind == "lead" {
			if sp, ok := s.selfSpace(ctx, lvl.Session); ok && sp != "" {
				return sp
			}
		}
	}
	return ""
}

// custodyCovers says whether the caller (a conversation, named by its session id with no machine, or an agent
// machine/session) answers for the agent machine/session: it started it, leads the space of the conversation that
// did, or is main. Main answers for every agent, a record or not.
func (s *Service) custodyCovers(ctx context.Context, callerMachine, callerSession, machine, session string) bool {
	if callerSession == "" {
		return false
	}
	if callerMachine == "" && s.isMain(ctx, callerSession) {
		return true
	}
	chain, ok := s.custodyChain(ctx, machine, session)
	if !ok {
		return false
	}
	caller := s.custodyCallerRecord(ctx, callerMachine, callerSession)
	party, f := kitoutcome.Unpack(custodyadapt.Party(caller))
	return f == nil && chain.Covers(party)
}
