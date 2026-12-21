package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/proto"
)

// anySharedBranchRepository reports whether this assistant has at least one saved repository configured for
// shared_branch workflow. When false (fresh installs and untouched settings), task_plan default workspace resolution
// skips repository/git-origin lookups completely and preserves existing behavior with zero extra RPCs.
func (s *Service) anySharedBranchRepository(ctx context.Context) (repositoryDocument, bool) {
	doc, err := s.repositoryDocument(ctx)
	if err != nil || !repository.HasSharedBranchWorkflow(len(doc.Repositories), func(i int) string { return doc.Repositories[i].TaskWorkflow }) {
		return repositoryDocument{}, false
	}
	return doc, true
}

func (s *Service) bindingForTaskRepo(doc repositoryDocument, row repository.TaskRepository) (RepositoryBinding, bool) {
	if i := repository.FindTaskRepositoryBindingIndex(len(doc.Repositories),
		func(i int) string { return doc.Repositories[i].ID },
		func(i int) bool { return s.sameRepository(doc.Repositories[i].Identity, row.SourceSnapshot.Identity) },
		row.RepoID); i >= 0 {
		return doc.Repositories[i], true
	}
	return RepositoryBinding{}, false
}

func bindingByGitOrigin(doc repositoryDocument, origin string) (RepositoryBinding, bool) {
	if i := repository.MatchBindingOriginIndex(origin, len(doc.Repositories), func(i int) (string, string) {
		return doc.Repositories[i].InstanceURL, doc.Repositories[i].Path
	}); i >= 0 {
		return doc.Repositories[i], true
	}
	return RepositoryBinding{}, false
}

// inferredSharedBranchContainerRepos returns the bound repository IDs when a writable task omits workspace policy,
// targets a multi-repository to-do (2+ bound repos), and the bound repositories opt into shared_branch without an
// explicit isolated override. Cooperates with #13143 container workspace dispatch.
func (s *Service) inferredSharedBranchContainerRepos(ctx context.Context, t PlanTask) []string {
	if t.Readonly {
		return nil
	}
	doc, ok := s.anySharedBranchRepository(ctx)
	if !ok {
		return nil
	}
	st := s.store()
	if _, ok := st.(todoRepositoryStore); !ok {
		return nil
	}
	if _, ok := st.(managedworkspace.PlanStore); !ok {
		return nil
	}
	if _, ok := st.(managedworkspace.OperationStore); !ok {
		return nil
	}
	todoID := firstNonEmpty(t.TodoID, t.ReuseTodo)
	if todoID == "" && t.Cwd == "" && t.PartOf != "" {
		todoID = t.PartOf
	}
	if todoID == "" {
		return nil
	}
	set, err := s.savedTodoRepositories(ctx, todoID)
	if err != nil {
		return nil
	}
	return repository.SharedBranchContainerRepoIDs(set.Repositories, managedworkspace.AutomaticRepository, func(row repository.TaskRepository) string {
		if b, found := s.bindingForTaskRepo(doc, row); found {
			return b.TaskWorkflow
		}
		return ""
	})
}

func (s *Service) canInferContainerWorkspace(ctx context.Context, t PlanTask) bool {
	return t.Workspace == nil && !t.Readonly && len(s.inferredSharedBranchContainerRepos(ctx, t)) >= 2
}

// resolvedTaskWorkflow resolves the optional per-repository task_workflow preference for a single-repo task whose
// workspace policy was omitted. Returns "" (or "isolated") when no shared_branch repository matches.
func (s *Service) resolvedTaskWorkflow(ctx context.Context, t PlanTask) string {
	doc, ok := s.anySharedBranchRepository(ctx)
	if !ok {
		return ""
	}
	if todoID := firstNonEmpty(t.TodoID, t.ReuseTodo); todoID != "" {
		if _, hasStore := s.store().(todoRepositoryStore); hasStore {
			if b, found := s.singleTaskRepoBinding(ctx, doc, todoID); found {
				return b.TaskWorkflow
			}
		}
	}
	if t.Cwd != "" {
		var id proto.RepositoryIdentity
		if err := s.call(ctx, t.Machine, "git.status", map[string]any{"cwd": t.Cwd, "identity_only": true}, &id); err == nil && id.IsRepo && id.Origin != "" {
			if b, found := bindingByGitOrigin(doc, id.Origin); found {
				return b.TaskWorkflow
			}
		}
	}
	if t.PartOf != "" {
		if _, hasStore := s.store().(todoRepositoryStore); hasStore {
			if b, found := s.singleTaskRepoBinding(ctx, doc, t.PartOf); found {
				return b.TaskWorkflow
			}
		}
	}
	return ""
}

func (s *Service) singleTaskRepoBinding(ctx context.Context, doc repositoryDocument, todoID string) (RepositoryBinding, bool) {
	set, err := s.savedTodoRepositories(ctx, todoID)
	if err != nil {
		return RepositoryBinding{}, false
	}
	chosen, ok := repository.SingleAutomaticTaskRepository(set.Repositories, managedworkspace.AutomaticRepository)
	if !ok {
		return RepositoryBinding{}, false
	}
	return s.bindingForTaskRepo(doc, *chosen)
}
