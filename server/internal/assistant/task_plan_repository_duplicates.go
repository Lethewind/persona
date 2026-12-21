package assistant

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistant/duphints"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TaskDistinctFrom explains why a new task is separate from an existing to-do
// whose repository links it references. The declaration stays in its brief.
type TaskDistinctFrom struct {
	TodoID string `json:"todo_id"`
	Reason string `json:"reason"`
}

func planRepositoryReferences(t PlanTask) (map[string]bool, error) {
	return repository.PlanReferences(t.Title + "\n" + t.Goal + "\n" + t.Prompt)
}

// previewPlanParents reads the relationship signals before the normal plan can save a card or dispatch.
func (s *Service) previewPlanParents(ctx context.Context, machine, self string, tasks []PlanTask) (string, error) {
	result := make([]assistantwire.ParentPreview, len(tasks))
	refs := make([]map[string]bool, len(tasks))
	var needsCandidates, needsLinks bool
	for i, task := range tasks {
		result[i].TaskNumber = i + 1
		result[i].PartOf = wireids.TodoID(strings.TrimSpace(task.PartOf))
		if task.ReuseTodo != "" || strings.TrimSpace(task.Continues) != "" || result[i].PartOf != "" {
			continue
		}
		links, err := planRepositoryReferences(task)
		if err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		refs[i] = links
		needsCandidates = true
		needsLinks = needsLinks || len(links) > 0
	}
	if needsCandidates {
		if err := s.findPlanParents(ctx, machine, self, tasks, refs, needsLinks, result); err != nil {
			return "", fmt.Errorf("verify parent candidate visibility: %w; nothing was dispatched", err)
		}
	}
	return dispatchmatch.ParentPreviewReceipt(result)
}

func (s *Service) findPlanParents(ctx context.Context, machine, self string, tasks []PlanTask, refs []map[string]bool, needsLinks bool, result []assistantwire.ParentPreview) error {
	if self == "" {
		return nil
	}
	current, _ := s.todoOfSession(ctx, machine, self)
	request := s.briefOrigin(ctx, machine, self).Request
	isHost := s.hostDirs(ctx)
	isLeader := s.supervisionRoleOf(ctx, self).IsLeader()
	// Match within the caller's task scope. Follow only part_of to a root within that same scope.
	book := map[string]Todo{}
	s.todos.mu.RLock()
	var matchIDs []string
	for id, todo := range s.todos.todos {
		if todo.Cancelled() {
			continue
		}
		supervisor := supervisorOf(*todo)
		owned := id == current.ID || todo.Origin == self || supervisor == self ||
			(supervisor == "" && todo.DirectionID == self && isLeader)
		if owned || (todo.Origin == "" && supervisor == "" && todo.DirectionID == "") {
			book[id] = copyTodoLocked(todo)
		}
		if owned {
			matchIDs = append(matchIDs, id)
		}
	}
	s.todos.mu.RUnlock()
	slices.Sort(matchIDs)
	var selected map[string]bool
	var batch map[string]*taskBrief
	if request != nil && request.MessageID != "" && request.Conversation != "" {
		links := s.briefLinksNow()
		selected = records.ConversationTodos(matchIDs, current.ID, request.Conversation, links.Of, links.Convs)
		var err error
		batch, err = links.history.Batch(ctx, &s.tbriefs.mu, links.hot, links.Of, selected)
		if err != nil {
			return err
		}
	}
	candidates := make([][]assistantwire.ParentCandidate, len(tasks))
	checkIDs := map[string]bool{}
	for _, id := range matchIDs {
		todo := book[id]
		root := planParentRoot(book, todo)
		if root == "" {
			continue
		}
		var links []string
		if needsLinks {
			links, _ = s.savedPlanRepositoryLinks(ctx, id) // A missing signal cannot turn into a suggestion.
			slices.Sort(links)
		}
		var source string
		if id == current.ID {
			source = "Source session is bound to this open task."
		} else if selected[id] {
			if brief, ok := s.briefFrom(id, batch); ok && brief.Request != nil &&
				brief.Request.Conversation == request.Conversation && brief.Request.MessageID == request.MessageID {
				source = "Task brief cites the same owner message."
			}
		}
		for i, task := range tasks {
			if refs[i] == nil || slices.Contains(cleanIDs(task.After), root) {
				continue
			}
			similar, sameDir := duphints.SimilarTodoTitle(dupTask(task), dupTodo(&todo), isHost)
			evidence := dispatchmatch.ParentSignals(source, links, refs[i], todo.DoneAt == nil && similar, sameDir)
			if len(evidence) == 0 {
				continue
			}
			candidates[i] = append(candidates[i], assistantwire.ParentCandidate{
				TodoID: wireids.TodoID(id), Title: todo.Title, SuggestedPartOf: wireids.TodoID(root), Evidence: evidence,
			})
			checkIDs[id], checkIDs[root] = true, true
		}
	}
	if len(checkIDs) == 0 {
		return nil
	}
	visible, err := s.todoVerdictsReadFor(ctx, slices.Sorted(maps.Keys(checkIDs)), nil, nil, func(policy TrackPolicy) bool { return policy.DenyMainRead })
	if err != nil {
		return err
	}
	for i, matches := range candidates {
		result[i].ParentCandidates = dispatchmatch.SelectParents(matches, func(id wireids.TodoID) bool {
			return visible[string(id)] == todoShown
		})
		result[i].ConfirmParent = len(result[i].ParentCandidates) > 0
	}
	return nil
}

func planParentRoot(book map[string]Todo, todo Todo) string {
	for hops := 0; hops < len(book); hops++ {
		if todo.PartOf == "" {
			return todo.ID
		}
		todo = book[todo.PartOf]
		if todo.ID == "" {
			return ""
		}
	}
	return ""
}

// checkPlanRepositoryDuplicates uses saved associations only, never the legacy
// import-on-read path, title similarity, agent activity or bare issue numbers.
func (s *Service) checkPlanRepositoryDuplicates(ctx context.Context, tasks []PlanTask) error {
	_, err := s.checkPlanRepositoryDuplicatesForPolicy(ctx, tasks, false)
	return err
}

func (s *Service) checkPlanRepositoryDuplicatesForPolicy(ctx context.Context, tasks []PlanTask, modelLed bool) ([]string, error) {
	warnings, conflicts, err := s.scanPlanRepositoryDuplicates(ctx, tasks, nil, modelLed, false)
	if err != nil {
		return nil, err
	}
	if len(conflicts) > 0 {
		return nil, conflicts[0].err
	}
	return warnings, nil
}

func (s *Service) checkPlanRepositoryDuplicatesAll(ctx context.Context, tasks []PlanTask, skip map[int]bool, modelLed bool) ([]planOverlapConflict, []string, error) {
	warnings, conflicts, err := s.scanPlanRepositoryDuplicates(ctx, tasks, skip, modelLed, true)
	return conflicts, warnings, err
}

func (s *Service) scanPlanRepositoryDuplicates(ctx context.Context, tasks []PlanTask, skip map[int]bool, modelLed, collectAll bool) ([]string, []planOverlapConflict, error) {
	var warnings []string
	var foundConflicts []planOverlapConflict
	type linkedTodo struct {
		todo Todo
		refs []string
	}
	var linked []linkedTodo
	loaded := false
	for i := range tasks {
		t := &tasks[i]
		if (skip != nil && skip[i]) || t.Skipped {
			continue
		}
		refs, err := planRepositoryReferences(*t)
		if err != nil {
			return nil, nil, fmt.Errorf("task %d: %w", i+1, err)
		}
		if strings.TrimSpace(t.Continues) != "" || t.ReuseTodo != "" {
			if len(t.DistinctFrom) != 0 {
				return nil, nil, fmt.Errorf("task %d: distinct_from is only for new tasks without continues or todo_id", i+1)
			}
			continue
		}
		distinct := map[string]bool{}
		for j := range t.DistinctFrom {
			d := &t.DistinctFrom[j]
			d.TodoID, d.Reason = strings.TrimSpace(d.TodoID), strings.TrimSpace(d.Reason)
			if d.TodoID == "" || d.Reason == "" || distinct[d.TodoID] {
				return nil, nil, fmt.Errorf("task %d: distinct_from for todo_id %q needs a unique todo_id and a nonempty reason", i+1, d.TodoID)
			}
			distinct[d.TodoID] = true
		}
		if len(refs) == 0 {
			continue
		}
		if !loaded {
			s.todos.mu.RLock()
			var open []Todo
			for _, todo := range s.todos.todos {
				if todo.DoneAt == nil && !todo.Cancelled() {
					open = append(open, copyTodoLocked(todo))
				}
			}
			s.todos.mu.RUnlock()
			slices.SortFunc(open, func(a, b Todo) int { return strings.Compare(a.ID, b.ID) })
			for _, todo := range open {
				links, err := s.savedPlanRepositoryLinks(ctx, todo.ID)
				if err != nil {
					return nil, nil, fmt.Errorf("task %d: %w; nothing was dispatched", i+1, err)
				}
				linked = append(linked, linkedTodo{todo: todo, refs: links})
			}
			loaded = true
		}
		var conflicts []string
		var firstConflict Todo
		var extraConflictIDs []wireids.TodoID
		for _, row := range linked {
			var shared []string
			for _, ref := range row.refs {
				if refs[ref] {
					shared = append(shared, ref)
				}
			}
			if len(shared) == 0 {
				continue
			}
			if distinct[row.todo.ID] {
				delete(distinct, row.todo.ID)
				continue
			}
			if firstConflict.ID == "" {
				firstConflict = row.todo
			} else {
				extraConflictIDs = append(extraConflictIDs, wireids.TodoID(row.todo.ID))
			}
			conflicts = append(conflicts, fmt.Sprintf("to-do %s (%q): %s", row.todo.ID, row.todo.Title, strings.Join(shared, ", ")))
		}
		if len(conflicts) != 0 {
			if modelLed {
				label := fmt.Sprintf("task %d (%s)", i+1, t.Title)
				if strings.TrimSpace(t.Title) == "" {
					label = fmt.Sprintf("task %d", i+1)
				}
				warn := fmt.Sprintf("Advisory: %s references repository links already bound to open %s.",
					label, strings.Join(conflicts, "; "))
				for _, c := range conflicts {
					if !slices.Contains(t.RepositoryDuplicateWarnings, c) {
						t.RepositoryDuplicateWarnings = append(t.RepositoryDuplicateWarnings, c)
					}
				}
				warnings = append(warnings, warn)
				continue
			}
			ovErr := dispatchOverlap{
				error: fmt.Errorf("task %d (%s): repository references already belong to open %s. For the same work, send to its Agent with agent_send if available, or use continues "+
					"with continues_why, or todo_id, naming that to-do; do not create another one. For different work, give "+
					"distinct_from: [{\"todo_id\":\"<existing to-do>\",\"reason\":\"<why this is separate work>\"}] for every "+
					"conflicting to-do; the reasons are kept in the new task's brief. Nothing was dispatched",
					i+1, t.Title, strings.Join(conflicts, "; ")),
				todoID:    firstConflict.ID,
				todoTitle: firstConflict.Title,
				taskIndex: i,
				certainty: assistantwire.PlanOverlapCertaintySuspected,
				todoState: s.todoOverlapState(ctx, firstConflict),
			}
			conflict := planOverlapConflict{
				taskIndex:  i,
				certainty:  assistantwire.PlanOverlapCertaintySuspected,
				todo:       wireids.TodoID(firstConflict.ID),
				extraTodos: extraConflictIDs,
				todoTitle:  firstConflict.Title,
				todoURL:    s.planOverlapTodoURL(ctx, firstConflict.ID),
				todoState:  ovErr.todoState,
				err:        ovErr,
			}
			if !collectAll {
				return nil, []planOverlapConflict{conflict}, nil
			}
			foundConflicts = append(foundConflicts, conflict)
		}
	}
	return warnings, foundConflicts, nil
}

func (s *Service) savedPlanRepositoryLinks(ctx context.Context, id string) ([]string, error) {
	st, ok := s.store().(todoRepositoryStore)
	if !ok {
		return nil, errors.New("repository links are unavailable")
	}
	set, err := st.TodoRepositories(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read repository links for to-do %s: %w", id, err)
	}
	var links []string
	for _, repo := range set.Repositories {
		for _, link := range repo.Links {
			links = append(links, link.CanonicalURL)
		}
	}
	return links, nil
}
