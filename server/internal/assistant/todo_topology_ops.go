package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	maxTodoSplitChildren = 20
	maxTodoTopologyBody  = 128 << 10
)

type topologyBadRequestError struct{ err error }

func (e topologyBadRequestError) Error() string { return e.err.Error() }
func (e topologyBadRequestError) Unwrap() error { return e.err }

type topologyConflictError = topology.Conflict

type todoSplitChildInput struct {
	Title          string   `json:"title"`
	Notes          string   `json:"notes,omitempty"`
	Priority       string   `json:"priority,omitempty"`
	AfterIndices   []int    `json:"after_indices,omitempty"`
	After          []string `json:"after,omitempty"`
	MoveBlockerIDs []string `json:"move_blocker_ids,omitempty"`
	CopyRepoLinks  bool     `json:"copy_repo_links,omitempty"`
}

type todoSplitRequest struct {
	Children []todoSplitChildInput `json:"children"`
}

type todoMergeRequest struct {
	SourceID             string `json:"source_id"`
	ForceWithActiveAgent bool   `json:"force_with_active_agent,omitempty"`
}

// todoTopologyOpsRoutes registers atomic split and merge endpoints strictly gated under todos_v2=true (#16433).
func (s *Service) todoTopologyOpsRoutes() {
	s.handle("POST /api/v1/todos/{id}/split", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		ctx := r.Context()
		var in todoSplitRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTodoTopologyBody)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		res, err := s.splitTodo(ctx, strings.TrimSpace(r.PathValue("id")), in)
		if err != nil {
			writeTopologyError(w, err)
			return
		}
		apierr.WriteJSON(w, res)
	})

	s.handle("POST /api/v1/todos/{id}/merge", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		ctx := r.Context()
		var in todoMergeRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTodoTopologyBody)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		res, err := s.mergeTodos(ctx, strings.TrimSpace(r.PathValue("id")), in)
		if err != nil {
			writeTopologyError(w, err)
			return
		}
		apierr.WriteJSON(w, res)
	})
}

func writeTopologyError(w http.ResponseWriter, err error) {
	var badReq topologyBadRequestError
	var conflict topologyConflictError
	var pe *pieceError
	switch {
	case errors.As(err, &badReq), errors.As(err, &pe):
		apierr.Write(w, http.StatusBadRequest, err)
	case errors.As(err, &conflict), errors.Is(err, db.ErrTodoCompleted):
		apierr.Write(w, http.StatusConflict, err)
	case errors.Is(err, db.ErrTodoNotFound), errors.Is(err, topology.ErrBlockerNotFound):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, errTodosUnavailable):
		apierr.Write(w, http.StatusServiceUnavailable, err)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

func normalizeTopologyPriority(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "", "normal":
		return "", nil
	case "high", "low":
		return p, nil
	default:
		return "", fmt.Errorf("invalid priority %q: must be high, normal, or low", raw)
	}
}

// splitTodo creates children, their dependencies, copied links and the source's audit in one write.
func (s *Service) splitTodo(ctx context.Context, sourceID string, in todoSplitRequest) (assistantwire.WorkspaceSplitResult, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return assistantwire.WorkspaceSplitResult{}, errTodosUnavailable
	}
	sourceID = strings.TrimSpace(sourceID)
	if sourceID == "" {
		return assistantwire.WorkspaceSplitResult{}, topologyBadRequestError{err: errors.New("source todo id is required")}
	}
	if len(in.Children) == 0 || len(in.Children) > maxTodoSplitChildren {
		return assistantwire.WorkspaceSplitResult{}, topologyBadRequestError{
			err: fmt.Errorf("children must contain between 1 and %d items", maxTodoSplitChildren),
		}
	}
	after := make([][]int, len(in.Children))
	for i, child := range in.Children {
		after[i] = child.AfterIndices
	}
	order, err := topology.OrderChildren(after)
	if err != nil {
		return assistantwire.WorkspaceSplitResult{}, topologyBadRequestError{err}
	}

	children := slices.Clone(in.Children)
	blockerMoves := make(map[string]int)
	copyLinks := false
	for i, c := range children {
		c.Title = strings.TrimSpace(c.Title)
		if c.Title == "" {
			return assistantwire.WorkspaceSplitResult{}, topologyBadRequestError{err: fmt.Errorf("child %d: title is required", i)}
		}
		c.Notes = strings.TrimSpace(c.Notes)
		c.Priority, err = normalizeTopologyPriority(c.Priority)
		if err != nil {
			return assistantwire.WorkspaceSplitResult{}, topologyBadRequestError{err: fmt.Errorf("child %d: %w", i, err)}
		}
		c.After = cleanIDs(c.After)
		c.AfterIndices = topology.UniqueSplitIndices(c.AfterIndices)
		c.MoveBlockerIDs = cleanIDs(c.MoveBlockerIDs)
		slices.Sort(c.MoveBlockerIDs)
		for _, bid := range c.MoveBlockerIDs {
			if prev, dup := blockerMoves[bid]; dup {
				return assistantwire.WorkspaceSplitResult{}, topologyBadRequestError{
					err: fmt.Errorf("blocker %q cannot be moved to both child %d and child %d", bid, prev, i),
				}
			}
			blockerMoves[bid] = i
		}
		children[i] = c
		copyLinks = copyLinks || c.CopyRepoLinks
	}
	childIDs, err := topology.SplitChildIDs(sourceID, children)
	if err != nil {
		return assistantwire.WorkspaceSplitResult{}, err
	}

	result := assistantwire.WorkspaceSplitResult{
		SourceID:      assistantwire.TaskID(sourceID),
		Children:      make([]assistantwire.WorkspaceSplitChildResult, len(children)),
		MovedBlockers: len(blockerMoves),
	}
	_, err = s.writeTodoTopology(ctx, nil, func(w *todoTopologyWrite) error {
		source, ok := s.todoNow(sourceID)
		if !ok {
			return db.ErrTodoNotFound
		}
		found := 0
		for i, id := range childIDs {
			if cur, ok := s.todoNow(id); ok {
				if cur.PartOf != sourceID || cur.SplitFrom != "" && cur.SplitFrom != sourceID {
					return topology.NewConflict(i18n.Err("assistant-todos.split_children_changed"))
				}
				result.Children[i] = splitChildResult(cur.ID, cur.Title, cur.After)
				found++
			}
		}
		if found == len(children) {
			return nil
		}
		if found != 0 {
			return topology.NewConflict(i18n.Err("assistant-todos.split_children_changed"))
		}
		if source.DoneAt != nil || source.Cancelled() {
			return topology.NewConflict(db.ErrTodoCompleted)
		}
		if source.PartOf != "" {
			return topology.NewConflict(fmt.Errorf("cannot split %q: it is already a child piece of %q", source.ID, source.PartOf))
		}

		checkIDs := []string{sourceID}
		rows := make([]db.TodoRow, len(children))
		for i, c := range children {
			for _, depID := range c.After {
				dep, exists := s.todoNow(depID)
				if !exists || dep.PartOf != source.ID {
					return topologyBadRequestError{err: fmt.Errorf("child %d: after todo %q must be a sibling child of %q", i, depID, source.ID)}
				}
				checkIDs = append(checkIDs, depID)
			}
			after := slices.Clone(c.After)
			for _, dep := range c.AfterIndices {
				after = append(after, childIDs[dep])
			}
			rows[i] = db.TodoRow{
				ID: childIDs[i], Title: c.Title, Notes: c.Notes, Priority: c.Priority, PartOf: source.ID,
				After: cleanIDs(after), DirectionID: source.DirectionID, DirectionStored: true, ConversationID: source.ConversationID, Project: source.Project, ItemType: source.ItemType,
				CreatedAt: w.at, UpdatedAt: w.at,
			}
		}
		if err := w.lockTodos(ctx, checkIDs); err != nil {
			return err
		}

		blockers := w.blockers()
		sourceBlockers, err := splitSourceBlockers(ctx, blockers, sourceID, blockerMoves)
		if err != nil {
			return err
		}
		var links []repository.LinkInput
		if copyLinks {
			links, err = w.collectRepoLinks(ctx, sourceID, true)
			if err != nil {
				return err
			}
		}
		var command topology.RelationCommand
		for _, i := range order {
			row := rows[i]
			var copyLinks []repository.LinkInput
			if children[i].CopyRepoLinks {
				copyLinks = links
			}
			command.Split(row, sourceID, copyLinks)
			for _, bid := range children[i].MoveBlockerIDs {
				edge := sourceBlockers[bid]
				command.Edge(edge, topology.RetargetEdge(), row.ID, edge.TargetRef)
			}
		}
		if err := command.Apply(ctx, w, w.at, newTodoBlockerID); err != nil {
			return err
		}
		for _, row := range w.created {
			i := slices.Index(childIDs, row.ID)
			result.Children[i] = splitChildResult(row.ID, row.Title, row.After)
		}
		return nil
	})
	if err != nil {
		return assistantwire.WorkspaceSplitResult{}, err
	}
	return result, nil
}

func splitChildResult(id, title string, after []string) assistantwire.WorkspaceSplitChildResult {
	return assistantwire.WorkspaceSplitChildResult{
		ID: assistantwire.TaskID(id), Title: assistantwire.TaskTitle(title), After: workspaceIDs[assistantwire.TaskID](after),
	}
}

func splitSourceBlockers(ctx context.Context, st topology.Edges, sourceID string, moves map[string]int) (map[string]db.TodoBlockerRow, error) {
	if len(moves) == 0 {
		return nil, nil
	}
	if st == nil {
		return nil, errors.New("todo blockers store unavailable")
	}
	rows, err := st.Blockers(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]db.TodoBlockerRow, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	for id := range moves {
		row, found := byID[id]
		if !found {
			return nil, topologyBadRequestError{err: fmt.Errorf("move_blocker_ids: blocker %q not found on source todo %q", id, sourceID)}
		}
		if row.State != db.TodoBlockerStateActive {
			return nil, topology.NewConflict(fmt.Errorf("move_blocker_ids: blocker %q is not active (state=%s)", id, row.State))
		}
	}
	return byID, nil
}

// mergeTodos transfers the source's links, blockers, active decisions and children before closing it.
func (s *Service) mergeTodos(ctx context.Context, targetID string, in todoMergeRequest) (assistantwire.WorkspaceMergeResult, error) {
	empty := assistantwire.WorkspaceMergeResult{ReparentedChildren: []assistantwire.TaskID{}}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return empty, errTodosUnavailable
	}
	targetID = strings.TrimSpace(targetID)
	sourceID := strings.TrimSpace(in.SourceID)
	if targetID == "" {
		return empty, topologyBadRequestError{err: errors.New("target todo id is required")}
	}
	if sourceID == "" {
		return empty, topologyBadRequestError{err: errors.New("source_id is required")}
	}
	if sourceID == targetID {
		return empty, topologyBadRequestError{err: errors.New("source_id and target_id must differ")}
	}

	s.loadSeen(ctx)
	_ = s.loadTaskActivity(ctx)
	var cancelChecked, staleChecked []TodoAgent
	var cancelGone, staleGone bool
	if pre, ok := s.todoNow(sourceID); ok && pre.DoneAt == nil {
		cancelChecked, cancelGone = s.checkStaleInvestigationCancelWorkers(ctx, pre)
		staleChecked, staleGone = s.probeConfirmedStaleWorkers(ctx, pre)
	}
	var source, target Todo
	var replay bool
	result := empty
	result.TargetID, result.SourceID = assistantwire.TaskID(targetID), assistantwire.TaskID(sourceID)
	prepare := func() error {
		var ok bool
		source, ok = s.todoNow(sourceID)
		if !ok {
			return db.ErrTodoNotFound
		}
		target, ok = s.todoNow(targetID)
		if !ok {
			return db.ErrTodoNotFound
		}
		replay = source.DoneAt != nil && source.MergedInto == targetID
		if replay {
			return nil
		}
		if target.DoneAt != nil || target.Cancelled() {
			return topology.NewConflict(errors.New("target todo is already closed"))
		}
		if source.DoneAt != nil || source.Cancelled() {
			return topology.NewConflict(errors.New("source todo is already closed"))
		}
		if source.isConcern() {
			return topology.NewConflict(db.ErrConcernUnreported)
		}
		if todoHasActiveAgent(source) && !in.ForceWithActiveAgent {
			return topology.NewConflict(errors.New("source todo has an active agent; release or stop it first, or pass force_with_active_agent=true"))
		}
		if err := s.taskCloseSnapshotError(source, time.Now()); err != nil {
			return err
		}
		return s.reviewInvestigationCloseErrorLocked(ctx, source, true, cancelChecked, cancelGone, staleChecked, staleGone)
	}
	_, err := s.writeTodoTopology(ctx, prepare, func(w *todoTopologyWrite) error {
		if replay {
			return nil
		}

		hierarchy := s.todoHierarchy()
		parents := hierarchy.Ancestors(target.PartOf)
		if slices.Contains(parents, sourceID) {
			return topology.NewConflict(fmt.Errorf("cannot merge %q into its descendant %q", sourceID, targetID))
		}
		children := hierarchy.Children(sourceID)
		result.ReparentedChildren = workspaceIDs[assistantwire.TaskID](children)
		incoming, err := w.incoming(ctx, sourceID)
		if err != nil {
			return err
		}
		checkIDs := slices.Concat([]string{sourceID, targetID}, parents, children)
		for _, edge := range incoming {
			checkIDs = append(checkIDs, edge.TodoID)
		}
		if err := w.lockTodos(ctx, checkIDs); err != nil {
			return err
		}
		incoming, err = w.incoming(ctx, sourceID)
		if err != nil {
			return err
		}
		for _, edge := range incoming {
			if !slices.Contains(checkIDs, edge.TodoID) {
				return topology.ErrChanged
			}
		}

		links, err := w.collectRepoLinks(ctx, sourceID, false)
		if err != nil {
			return err
		}
		result.TransferredLinks, err = w.applyRepoLinks(ctx, targetID, links)
		if err != nil {
			return err
		}
		if w.pg != nil {
			if err := w.pg.CopyDecisions(ctx, sourceID, targetID, func() string { return "dec_" + randomHex(8) }); err != nil {
				return err
			}
		}

		var command topology.RelationCommand
		command.Merge(sourceID, targetID)
		for _, id := range children {
			cur, _ := s.todoNow(id)
			command.Edit(todoRowOf(cur), db.TodoEdit{PartOf: &targetID})
		}
		result.TransferredBlockers, err = command.PlanMergeEdges(ctx, w.blockers(), incoming)
		if err != nil {
			return err
		}
		if err := command.Apply(ctx, w, w.at, newTodoBlockerID); err != nil {
			return err
		}
		return s.taskCloseSnapshotError(source, time.Now())
	})
	if err != nil {
		return empty, err
	}
	if !replay {
		s.todoPushOver(sourceID)
		s.onTodoWorkspaceReleased(ctx, source, false)
	}
	return result, nil
}

func (s *Service) todoHierarchy() topology.Hierarchy {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	parents := make(map[string]string, len(s.todos.todos))
	for id, todo := range s.todos.todos {
		parents[id] = todo.PartOf
	}
	return topology.NewHierarchy(parents)
}

func (w *todoTopologyWrite) incoming(ctx context.Context, source string) ([]db.TodoBlockerRow, error) {
	if w.pg != nil {
		return w.pg.Incoming(ctx, source)
	}
	if st := w.s.todoBlockerDB(); st != nil {
		rows, err := st.ListActiveTodoBlockersByTarget(ctx, source)
		return slices.DeleteFunc(rows, func(row db.TodoBlockerRow) bool { return row.Kind != topology.TodoDone }), err
	}
	return nil, nil
}

// collectRepoLinks reads saved repository links without looking up live provider data.
// When asReference is true, every returned link is marked with LinkRoleReference so copied links
// on split children do not hijack the source todo's delivery gate.
func (w *todoTopologyWrite) collectRepoLinks(ctx context.Context, todoID string, asReference bool) ([]repository.LinkInput, error) {
	set, err := w.repoLinks(ctx, todoID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var out []repository.LinkInput
	for _, row := range set.Repositories {
		for _, link := range row.Links {
			u := strings.TrimSpace(link.CanonicalURL)
			if u == "" {
				continue
			}
			key := normalizePRKey(u)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			role := link.Role
			if asReference {
				role = repository.LinkRoleReference
			} else if role == "" {
				role = repository.LinkRoleDelivery
			}
			in := repository.LinkInput{
				URL:   u,
				Title: link.Title,
				Role:  role,
			}
			if repository.IsCustomProvider(row.SourceSnapshot.Identity.Provider) {
				linkCopy := link
				linkCopy.Role = role
				in.Resolved = &repository.ResolvedLink{
					Source: row.SourceSnapshot,
					Link:   linkCopy,
				}
			}
			out = append(out, in)
		}
	}
	return out, nil
}

// applyRepoLinks imports links onto destTodoID, deduplicating against already-saved links on destTodoID,
// and returns the count of newly added links.
func (w *todoTopologyWrite) applyRepoLinks(ctx context.Context, destTodoID string, links []repository.LinkInput) (int, error) {
	if len(links) == 0 {
		return 0, nil
	}
	set, err := w.repoLinks(ctx, destTodoID)
	if err != nil {
		return 0, err
	}
	existing := make(map[string]bool)
	for _, row := range set.Repositories {
		for _, link := range row.Links {
			if key := normalizePRKey(link.CanonicalURL); key != "" {
				existing[key] = true
			}
		}
	}
	toAdd := make([]repository.LinkInput, 0, len(links))
	for _, l := range links {
		key := normalizePRKey(l.URL)
		if key == "" || existing[key] {
			continue
		}
		existing[key] = true
		toAdd = append(toAdd, l)
	}
	if len(toAdd) == 0 {
		return 0, nil
	}
	if w.pg != nil {
		err := w.pg.ImportLinks(ctx, destTodoID, toAdd)
		if err != nil {
			return 0, err
		}
		return len(toAdd), nil
	}
	if st, ok := w.s.store().(todoRepositoryLinkDetailsStore); ok {
		_, _, err := st.ImportTodoRepositoryLinkDetails(ctx, destTodoID, toAdd, "explicit")
		if err != nil {
			return 0, err
		}
		return len(toAdd), nil
	}
	if st, ok := w.s.store().(todoRepositoryImportStore); ok {
		urls := make([]string, 0, len(toAdd))
		for _, link := range toAdd {
			urls = append(urls, link.URL)
		}
		_, _, err := st.ImportTodoRepositoryLinks(ctx, destTodoID, urls, "explicit")
		if err != nil {
			return 0, err
		}
		return len(toAdd), nil
	}
	return 0, nil
}

func (w *todoTopologyWrite) repoLinks(ctx context.Context, todoID string) (repository.TaskSet, error) {
	st, ok := w.s.store().(todoRepositoryStore)
	if !ok {
		return repository.TaskSet{}, nil
	}
	if w.pg != nil {
		return w.pg.RepoLinks(ctx, todoID)
	}
	return st.TodoRepositories(ctx, todoID)
}

// ---- Assistant MCP tool handlers ----

func (s *Service) toolTodoSplit(ctx context.Context, args json.RawMessage) (string, error) {
	var a struct {
		ID       string                `json:"id"`
		Children []todoSplitChildInput `json:"children"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	res, err := s.splitTodo(ctx, a.ID, todoSplitRequest{
		Children: a.Children,
	})
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(res)
	return string(raw), err
}

func (s *Service) toolTodoMerge(ctx context.Context, args json.RawMessage) (string, error) {
	var a struct {
		TargetID             string `json:"target_id"`
		SourceID             string `json:"source_id"`
		ForceWithActiveAgent bool   `json:"force_with_active_agent,omitempty"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	res, err := s.mergeTodos(ctx, a.TargetID, todoMergeRequest{
		SourceID:             a.SourceID,
		ForceWithActiveAgent: a.ForceWithActiveAgent,
	})
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(res)
	return string(raw), err
}
