package assistant

import (
	"context"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memorylab"
	"github.com/nwverse/persona/server/internal/proto"
)

// The memory assembler (#13532, docs/assistant/health.md "Memory by scene"): scope and usage select ledger and extension entries for standing, recall, hand-off and Inbox; memoryEntryUses/memoryExtensionUses classify sources.

// assembleFor is where entries go.
type assembleFor struct {
	Scene             memoryapp.Scene
	Role              int
	Space             string
	SpaceKnown        bool
	Topic             []string
	TopicKnown        bool
	Query             string
	ExtensionStanding int
	MemoryCheck       bool
	MemoryPlace       [4]string
	MemoryMain        bool
	MemoryRole        string
	MemoryNow         time.Time
	MemoryLang        string
	MemoryTodoClosed  func(string) bool
	renderStanding    bool
	handoffRules      bool
}

// assembled is what an assembly carries, in the ledger's order, and the ids of the sensitive ones among them.
type assembled struct {
	Entries   []proto.AssistantEntry
	Sensitive []string
	project   string
}

// memoryAssembly projects the manager's policy into the shared memory selector.
func memoryAssembly(f assembleFor) memoryapp.Assembly {
	return memoryapp.NewAssembly(f.Scene, int(f.Role), f.Query).WithSource(f.Space, f.SpaceKnown, f.Topic, f.TopicKnown).
		WithMemory(f.MemoryCheck, f.MemoryPlace, f.MemoryMain, f.MemoryRole, f.MemoryNow, f.MemoryLang, f.MemoryTodoClosed).WithBudget(f.ExtensionStanding, f.renderStanding)
}
func memoryUsage(info infoUse, sc scene) usageRule { return usage(info, sc, extensionGrant{}) }
func assembleEntries(entries []proto.AssistantEntry, f assembleFor, info func(proto.AssistantEntry) infoUse) assembled {
	entries, sensitive := memoryapp.SelectEntries(entries, memoryAssembly(f), info, memoryUsage)
	return assembled{Entries: entries, Sensitive: sensitive}
}
func (s *Service) memoryEntriesFor(ctx context.Context, p proto.AssistantEntriesParams, personal bool) ([]proto.AssistantEntry, error) {
	return memoryapp.ReadEntries(ctx, s.memoryEntrySrc(), p, personal)
}

// assembleMemory reads the selected ledger and extension entries (standing-only for that scene) and assembles them.
func (s *Service) assembleMemory(ctx context.Context, f assembleFor, p proto.AssistantEntriesParams, personal bool) (assembled, error) {
	entries, err := s.memoryEntriesFor(ctx, p, personal)
	ext := s.memoryExtensionEntries(ctx, personal)
	if f.Role == memoryapp.RoleStanding {
		ext = ext.standingOnly()
	}
	f.ExtensionStanding = ext.standingBudget(s.memoryExtensionStandingBytes(ctx))
	all, info := s.memorySources(ctx, entries, ext, f)
	if len(all) == 0 {
		return assembled{}, err
	}
	return assembleEntries(all, f, info), err
}

// assembleForConversation fills the conversation's track and category topic.
func (s *Service) assembleForConversation(ctx context.Context, sid string, r int) assembleFor {
	space, known := s.conversationSpace(ctx, sid)
	current, query := memoryapp.Turn(ctx)
	if current != "" {
		space, known = current, true
	}
	u := s.conversationUse(ctx, sid)
	f := assembleFor{Role: r, Query: query, Space: space, SpaceKnown: known, Topic: u.Categories, TopicKnown: u.Known}
	s.checkMemoryApplicability(ctx, &f, sid, "", "", space)
	return f
}

// memoryApplicabilityOn reports assistant.memory_applicability; unset or unreadable is off.
func (s *Service) memoryApplicabilityOn(ctx context.Context) bool {
	v, ok := s.settingsLastGood(ctx)
	return ok && v.MemoryApplicability != nil && *v.MemoryApplicability
}

func (s *Service) memoryHandoffStandingOn(ctx context.Context) bool {
	v, _ := s.settingsLastGood(ctx)
	return v.MemoryHandoffStanding != nil && *v.MemoryHandoffStanding
}

// checkMemoryApplicability fills place/role/time facts and returns off; space is an optional read value, project overrides for a task.
func (s *Service) checkMemoryApplicability(ctx context.Context, f *assembleFor, session, role, project string, space ...string) {
	check := s.memoryApplicabilityOn(ctx)
	task, taskContext, _ := s.taskConversationOf(ctx, "", session)
	if taskContext {
		check = true
		if role == "" {
			role = "worker"
		}
		if project == "" {
			project = task.Project
		}
	}
	physical := session
	if session != "" {
		session = s.logicalSessionRoot(ctx, session)
	}
	if role == "" {
		switch {
		case s.isMain(ctx, session):
			role = "main"
		case s.supervisionRoleOf(ctx, session).IsLeader():
			role = "leader"
		case s.isBackgroundSession(ctx, session):
			role = "background"
		}
	}
	sp := ""
	if len(space) > 0 {
		sp = space[0]
	} else if session != "" {
		sp, _ = s.conversationSpace(ctx, session)
	}
	if session != physical && session != "" && sp == "" {
		sp, _ = s.conversationSpace(ctx, session)
	}
	if project == "" && role == "leader" && session != "" && sp == "" {
		project, _ = s.leaderBoundProject(ctx, session)
	}
	p := s.spaceProfile(ctx, sp)
	if project != "" {
		p.Projects = []string{project}
	} else if len(p.Projects) > 0 {
		project = p.Projects[0]
	}
	f.Scene = memoryapp.NewScene(sp, p.Domain, p.Projects, p.Assembly).WithQuery(f.Query)
	if taskContext && f.Role == memoryapp.RoleStanding {
		f.Scene = f.Scene.ForTask()
	}
	f.MemoryCheck, f.MemoryMain, f.MemoryRole = check, role == "main", role
	f.MemoryPlace = memoryapp.CurrentPlace(memoryapp.SystemPersona, sp, project, session)
	if taskContext {
		f.MemoryPlace = memoryapp.CurrentPlace(memoryapp.SystemPersona, sp, project, task.ID)
	}
	f.MemoryLang = answerLanguage(s.hello(ctx).Locale)
	if !check {
		return
	}
	f.MemoryNow = time.Now().In(s.location(ctx))
	f.MemoryTodoClosed = func(ref string) bool {
		if ref == "" {
			return false
		}
		st, ok := s.store().(todoStore)
		if !ok {
			return false
		}
		row, err := st.GetTodo(ctx, ref)
		return err == nil && row != nil && row.DoneAt != nil
	}
}

// journalMemory records one section's extension ids; off/no-DB/no-entry is a no-op and errors never change memory.
func (s *Service) journalMemory(ctx context.Context, session, role, scene string, entries []proto.AssistantEntry, extra ...string) {
	if len(entries) == 0 {
		return
	}
	taskID := ""
	if len(extra) > 1 {
		taskID = extra[1]
	}
	deliveries := memorylab.RecordTaskInjections(os.Getenv, taskID, scene, entries, time.Now().UTC())
	if !s.memoryApplicabilityOn(ctx) {
		return
	}
	var f assembleFor
	p := ""
	if len(extra) > 0 {
		p = extra[0]
	}
	if session == "" && taskID != "" {
		if st, ok := s.store().(todoStore); ok {
			if row, err := st.GetTodo(ctx, taskID); err == nil && row != nil {
				session = row.Origin
			}
		}
	}
	s.checkMemoryApplicability(ctx, &f, session, role, p)
	st, ok := s.store().(memoryapp.DeliveryStore)
	if !ok {
		return
	}
	err := memoryapp.RecordDeliveries(ctx, st, proto.AssistantMemoryDelivery{
		DeliveredAt: time.Now().UTC(), ConversationID: proto.AssistantMemoryConversationID(session), Actor: proto.AssistantMemoryRole(f.MemoryRole), Scene: scene,
		Space: f.MemoryPlace[memoryapp.PlaceSpace], Project: f.MemoryPlace[memoryapp.PlaceProject],
	}, deliveries)
	if err != nil {
		s.logf("memory: delivery journal: %v", err)
	}
}

// standingMemory is the ledger's standing-channel selection for sid (assistant/any executor).
func (s *Service) standingMemory(ctx context.Context, sid string) (assembled, error) {
	f := s.assembleForConversation(ctx, sid, memoryapp.RoleStanding)
	return s.assembleMemory(ctx, f, proto.AssistantEntriesParams{Scope: &proto.AssistantEntryScopeFilter{Executor: "assistant"}}, true)
}

// recallMemory is entries, read on request in conversation sid (decisions_query), as a recall takes them.
func (s *Service) recallMemory(ctx context.Context, sid string, entries []proto.AssistantEntry) assembled {
	if len(entries) == 0 {
		return assembled{Entries: entries}
	}
	return assembleEntries(entries, s.assembleForConversation(ctx, sid, memoryapp.RoleRecall), s.memoryEntryUses(ctx, entries))
}

// inboxMemory is the ledger's general, message-relevant Inbox selection, never sensitive entries.
func (s *Service) inboxMemory(ctx context.Context, text string) (assembled, error) {
	f := assembleFor{Role: memoryapp.RoleInbox, Query: text}
	s.checkMemoryApplicability(ctx, &f, "", "background", "")
	return s.assembleMemory(ctx, f, proto.AssistantEntriesParams{Scope: &proto.AssistantEntryScopeFilter{Executor: "assistant"}}, true)
}
