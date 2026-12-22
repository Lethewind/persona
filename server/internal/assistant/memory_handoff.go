package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) handOffMemory(ctx context.Context, t PlanTask, machine string) assembled {
	if s.memoryEntrySrc() == nil && s.memoryExtension == nil || s.visitorTodo(ctx, t.TodoID) != "" { // a visitor's Agent gets none
		return assembled{}
	}
	personal := machine != "" && machine == s.settings(ctx).MachineID
	p := proto.AssistantEntriesParams{Scope: &proto.AssistantEntryScopeFilter{Executor: "any", Machine: []string{machine}}}
	entries, err := s.memoryEntriesFor(ctx, p, personal)
	if err != nil {
		s.logf("task %s: memory: %v", t.TodoID, err)
	}
	ext := s.memoryExtensionEntries(ctx, personal)
	rulesOn := memoryapp.HandoffRulesOn(s.memoryApplicabilityOn(ctx), s.memoryHandoffStandingOn(ctx))
	project := t.Project
	if rulesOn && strings.TrimSpace(project) == "" {
		dir := t.Cwd
		if dir == "" && t.WorkspaceResolved != nil {
			dir = t.WorkspaceResolved.Path // the prepared workspace is the directory the task actually runs in
		}
		project = ""
		if machine != "" && strings.TrimSpace(dir) != "" && s.knowledge != nil {
			project = memoryapp.UniqueProjectSlug(s.knowledge.ProjectSlugsForDir(ctx, machine, dir))
		}
	}
	t.Project = project
	f := assembleFor{Role: memoryapp.RoleHandOff, Query: strings.TrimSpace(t.Title + "\n" + t.Prompt)}
	s.checkMemoryApplicability(ctx, &f, cmp.Or(t.Origin, t.Supervisor), "worker", t.Project)
	if f.MemoryCheck && t.TodoID != "" {
		f.MemoryPlace = memoryapp.CurrentPlace(f.MemoryPlace[memoryapp.PlaceSystem], f.MemoryPlace[memoryapp.PlaceSpace], f.MemoryPlace[memoryapp.PlaceProject], t.TodoID)
	}
	if t.OwnerStarted && t.Parent == "" && len(t.MemoryTopic) > 0 {
		f.Topic, f.TopicKnown = t.MemoryTopic, true
	}
	all, info := s.memorySources(ctx, entries, ext, f)
	if len(all) == 0 {
		return assembled{}
	}
	if !rulesOn {
		a := assembleEntries(all, f, info)
		a.project = t.Project
		return a
	}
	f.ExtensionStanding = ext.standingBudget(s.memoryExtensionStandingBytes(ctx))
	a := assembleHandoffChannels(all, f, info, ext)
	a.project = t.Project
	return a
}

func assembleHandoffChannels(all []proto.AssistantEntry, f assembleFor, info func(proto.AssistantEntry) infoUse, ext memoryExtensionBatch) assembled {
	ruleIDs := make([]string, 0, len(ext.Entries))
	for _, e := range ext.Entries {
		if e.IsStanding() {
			ruleIDs = append(ruleIDs, memoryExtensionIDPrefix+e.ID())
		}
	}
	rules, facts := memoryapp.PartitionHandoff(all, ruleIDs)
	rf := f
	rf.Role = memoryapp.RoleHandOffRules
	ra := assembleEntries(rules, rf, info)
	fa := assembleEntries(facts, f, info)
	return assembled{Entries: memoryapp.MergeHandoff(ra.Entries, fa.Entries), Sensitive: memoryapp.MergeIDs(ra.Sensitive, fa.Sensitive)}
}

func (s *Service) handOffMemoryContext(ctx context.Context, t PlanTask, machine string) (string, assembled) {
	a := s.handOffMemory(ctx, t, machine)
	if len(a.Entries) == 0 {
		return "", assembled{}
	}
	s.journalMemory(ctx, t.Supervisor, "worker", "handoff", a.Entries, a.project, t.TodoID)
	return s.renderMemoryEntries(ctx, a), a
}

func (s *Service) renderMemoryEntries(ctx context.Context, a assembled) string {
	return memoryapp.RenderEntries(a.Entries, answerLanguage(s.hello(ctx).Locale))
}

// noteHandOffMemory writes into to-do todoID's brief which entries its first message carried, once the start went
// through, and once per set: a start tried again with the same entries notes nothing more. A to-do with no brief yet keeps no note (logged).
func (s *Service) noteHandOffMemory(ctx context.Context, todoID string, a assembled) {
	brief, ok := s.briefOfTodo(todoID)
	if todoID == "" || !ok {
		s.logf("task %s: memory: %d entries carried, no brief to note them in", todoID, len(a.Entries))
		return
	}
	ids, sensitive := memoryapp.EntryIDs(a.Entries), slices.Clone(a.Sensitive)
	if _, _, err := s.changeBrief(ctx, brief.ID, func(tb *taskBrief) bool {
		for i := len(tb.st.Log) - 1; i >= 0; i-- {
			if e := tb.st.Log[i]; e.Kind == briefEventMemory && e.Todo == todoID {
				if slices.Equal(e.Entries, ids) {
					return false
				}
				break
			}
		}
		tb.st.Log = append(tb.st.Log, BriefEvent{At: time.Now().UTC(), Kind: briefEventMemory, Todo: todoID, Entries: ids,
			SensitiveEntries: sensitive})
		return true
	}); err != nil {
		s.logf("task %s: memory: note in brief: %v", todoID, err)
	}
}
