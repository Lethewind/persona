package assistant

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/gitlabhost"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/i18n"
)

const repositoriesKey = "assistant.repositories"
const repositoriesMax = 200
const repositoryNameMax = 80

// providersListWait is how long GET …/repositories/providers waits for the providers to be listed after a restart.
var providersListWait = 2 * time.Second

type RepositoryBinding struct {
	repository.Identity
	ID       string   `json:"id"`
	Name     string   `json:"name,omitempty"`
	Aliases  []string `json:"aliases,omitempty"`
	Purpose  string   `json:"purpose,omitempty"`
	CloneURL string   `json:"clone_url,omitempty"`
	// ProviderName is a custom provider's name when the reference was saved (absent for built-ins).
	ProviderName string `json:"provider_name,omitempty"`
	// TaskWorkflow is an optional per-repository default task-collaboration cadence ("isolated" or "shared_branch").
	TaskWorkflow string `json:"task_workflow,omitempty"`
	// AgentCheckURL points to evidence supplied by an Agent. Verification comes only from a provider.
	AgentCheckURL string    `json:"agent_check_url,omitempty"`
	VerifiedAt    time.Time `json:"verified_at,omitzero"`
}

type repositoryVerificationStatus struct{ verified bool }

func (status repositoryVerificationStatus) MarshalText() ([]byte, error) {
	if status.verified {
		return []byte("verified"), nil
	}
	return []byte("unverified"), nil
}

type repositoryBindingView struct {
	RepositoryBinding
	VerificationStatus repositoryVerificationStatus `json:"verification_status"`
}

func (b RepositoryBinding) view() repositoryBindingView {
	return repositoryBindingView{
		RepositoryBinding:  b,
		VerificationStatus: repositoryVerificationStatus{verified: !b.VerifiedAt.IsZero()},
	}
}

type repositoryRemoved struct {
	Binding RepositoryBinding `json:"binding"`
	Receipt string            `json:"receipt"`
	At      time.Time         `json:"at"`
}

type repositoryDocument struct {
	Revision     int64               `json:"revision"`
	Repositories []RepositoryBinding `json:"repositories"`
	Removed      []repositoryRemoved `json:"removed,omitempty"`
}

func (doc repositoryDocument) taskCatalog() repository.Catalog {
	out := repository.Catalog{Revision: doc.Revision, Repositories: make([]repository.CatalogEntry, 0, len(doc.Repositories))}
	for _, entry := range doc.Repositories {
		out.Repositories = append(out.Repositories, repository.CatalogEntry{Identity: entry.Identity, ID: entry.ID, CloneURL: entry.CloneURL,
			ProviderName: entry.ProviderName, TaskWorkflow: entry.TaskWorkflow})
	}
	return out
}

type repositoryInput struct {
	URL           string   `json:"url"`
	Provider      string   `json:"provider"`
	Name          string   `json:"name"`
	Aliases       []string `json:"aliases"`
	Purpose       string   `json:"purpose"`
	CloneURL      *string  `json:"clone_url,omitempty"`
	TaskWorkflow  string   `json:"task_workflow,omitempty"`
	AgentCheckURL string   `json:"agent_check_url,omitempty"`
}

const repositorySaveReference = "reference"

type repositorySaveRequest struct {
	repositoryInput
	SaveMode string `json:"save_mode,omitempty"`
}

type repositoryProblem string

func (e repositoryProblem) Error() string { return string(e) }

func repositoryText(value string, max int) bool { return repository.ValidMetadataText(value, max) }

// binding normalizes an address for the built-in providers.
func (in repositoryInput) binding() (RepositoryBinding, error) {
	id, clone, name, prob := repository.ResolveBindingIdentity(in.URL, in.Provider, in.CloneURL, false, in.Name, repositoryNameMax)
	if prob != "" {
		return RepositoryBinding{}, repositoryProblem(prob)
	}
	in.Name = name
	return in.details(RepositoryBinding{Identity: id, CloneURL: clone})
}

func (in repositoryInput) referenceBinding() (RepositoryBinding, error) {
	id, clone, name, prob := repository.ResolveBindingIdentity(in.URL, in.Provider, in.CloneURL, true, in.Name, repositoryNameMax)
	if prob != "" {
		return RepositoryBinding{}, repositoryProblem(prob)
	}
	in.Name = name
	return in.details(RepositoryBinding{Identity: id, CloneURL: clone})
}

func repositoryPathName(path string) string { return repository.PathName(path, repositoryNameMax) }

// details are in's name, purpose and aliases on out, checked.
func (in repositoryInput) details(out RepositoryBinding) (RepositoryBinding, error) {
	name, purpose, aliases, wf, prob := repository.ValidateBindingDetails(in.Name, in.Purpose, in.Aliases, in.TaskWorkflow, in.AgentCheckURL, repositoryNameMax)
	if prob != "" {
		return out, repositoryProblem(prob)
	}
	out.Name, out.Purpose, out.Aliases, out.TaskWorkflow, out.AgentCheckURL = name, purpose, aliases, wf, in.AgentCheckURL
	return out, nil
}

func (s *Service) repositoryDocument(ctx context.Context) (repositoryDocument, error) {
	doc := repositoryDocument{Repositories: []RepositoryBinding{}}
	st := s.store()
	if st == nil {
		return doc, repositoryProblem("store")
	}
	if _, err := st.Setting(ctx, repositoriesKey, &doc); err != nil {
		return doc, repositoryProblem("store")
	}
	if doc.Repositories == nil {
		doc.Repositories = []RepositoryBinding{}
	}
	return doc, nil
}

// changeRepositories serializes local writers and uses the existing Settings CAS
// to refuse concurrent changes from another process. Failed reads never erase data.
func (s *Service) changeRepositories(ctx context.Context, change func(*repositoryDocument) error) error {
	s.repositoriesMu.Lock()
	defer s.repositoriesMu.Unlock()
	doc, err := s.repositoryDocument(ctx)
	if err != nil {
		return err
	}
	st, ok := s.store().(standingCASStore)
	if !ok {
		return repositoryProblem("store")
	}
	expected := doc.Revision
	if err := change(&doc); err != nil {
		return err
	}
	doc.Revision++
	saved, err := st.CompareSetting(ctx, repositoriesKey, expected, doc)
	if err != nil {
		return repositoryProblem("store")
	}
	if !saved {
		return repositoryProblem("conflict")
	}
	return nil
}

func (s *Service) checkRepository(ctx context.Context, id repository.Identity) error {
	if repository.IsCustomProvider(id.Provider) {
		return s.checkProviderRepository(ctx, id)
	}
	if s.repositoryCheck != nil {
		return s.repositoryCheck(ctx, id)
	}
	checker, err := gitlabhost.RepositoryChecker(s.repositoryConfig)
	if err != nil {
		return repositoryProblem("store")
	}
	return checker.Check(ctx, id)
}

func (s *Service) sameCatalogRepository(a, b repository.Identity) bool {
	if a.Provider == repository.ReferenceProvider || b.Provider == repository.ReferenceProvider {
		return a.CanonicalURL == b.CanonicalURL
	}
	return s.sameRepository(a, b)
}

func (s *Service) saveRepository(ctx context.Context, id string, binding RepositoryBinding) (RepositoryBinding, error) {
	err := s.changeRepositories(ctx, func(doc *repositoryDocument) error {
		index := slices.IndexFunc(doc.Repositories, func(b RepositoryBinding) bool { return b.ID == id })
		if id != "" && index < 0 {
			return repositoryProblem("not_found")
		}
		// A repository saved before its extension was renamed is the same one under the provider's current id.
		binding.Identity = s.savedIdentity(*doc, id, binding.Identity)
		if slices.ContainsFunc(doc.Repositories, func(b RepositoryBinding) bool {
			return b.ID != id && s.sameCatalogRepository(b.Identity, binding.Identity)
		}) {
			return repositoryProblem("duplicate")
		}
		if id == "" && len(doc.Repositories) >= repositoriesMax {
			return repositoryProblem("full")
		}
		binding.ID = id
		if index >= 0 {
			p := doc.Repositories[index]
			binding.VerifiedAt, binding.CloneURL, binding.AgentCheckURL = repository.PreserveBindingFields(
				p.Identity, binding.Identity, p.VerifiedAt, binding.VerifiedAt, p.CloneURL, binding.CloneURL, p.AgentCheckURL, binding.AgentCheckURL)
		}
		if binding.Provider != repository.ReferenceProvider && binding.VerifiedAt.IsZero() {
			if err := s.checkRepository(ctx, binding.Identity); err != nil {
				return err
			}
			binding.VerifiedAt = time.Now().UTC()
		}
		if index < 0 {
			binding.ID = "repo_" + randomHex(16)
			doc.Repositories = append(doc.Repositories, binding)
		} else {
			doc.Repositories[index] = binding
		}
		return nil
	})
	return binding, err
}

func (s *Service) repositoryByID(ctx context.Context, id string) (RepositoryBinding, error) {
	doc, err := s.repositoryDocument(ctx)
	if err != nil {
		return RepositoryBinding{}, err
	}
	for _, binding := range doc.Repositories {
		if binding.ID == id {
			return binding, nil
		}
	}
	return RepositoryBinding{}, repositoryProblem("not_found")
}

func (s *Service) unbindRepository(ctx context.Context, id string) (string, error) {
	receipt := ""
	err := s.changeRepositories(ctx, func(doc *repositoryDocument) error {
		index := slices.IndexFunc(doc.Repositories, func(b RepositoryBinding) bool { return b.ID == id })
		if index < 0 {
			return repositoryProblem("not_found")
		}
		receipt = randomHex(16)
		doc.Removed = append(doc.Removed, repositoryRemoved{doc.Repositories[index], receipt, time.Now().UTC()})
		// A bounded undo history, kept in the manager's database rather than in a
		// browser draft. Retrying a lost DELETE cannot manufacture another receipt.
		if len(doc.Removed) > 20 {
			doc.Removed = doc.Removed[len(doc.Removed)-20:]
		}
		doc.Repositories = slices.Delete(doc.Repositories, index, index+1)
		return nil
	})
	return receipt, err
}

func (s *Service) restoreRepository(ctx context.Context, id, receipt string) (RepositoryBinding, error) {
	var binding RepositoryBinding
	err := s.changeRepositories(ctx, func(doc *repositoryDocument) error {
		index := slices.IndexFunc(doc.Removed, func(b repositoryRemoved) bool {
			return b.Binding.ID == id && b.Receipt == receipt && time.Since(b.At) < 10*time.Minute
		})
		if receipt == "" || index < 0 {
			return repositoryProblem("conflict")
		}
		binding = doc.Removed[index].Binding
		if len(doc.Repositories) >= repositoriesMax || slices.ContainsFunc(doc.Repositories, func(b RepositoryBinding) bool {
			return b.ID == id || s.sameCatalogRepository(b.Identity, binding.Identity)
		}) {
			return repositoryProblem("conflict")
		}
		doc.Repositories = append(doc.Repositories, binding)
		doc.Removed = slices.Delete(doc.Removed, index, index+1)
		return nil // restore saved evidence, never fabricate a new verification
	})
	return binding, err
}

func repositoryError(w http.ResponseWriter, err error) {
	code, status := "store", http.StatusServiceUnavailable
	var problem repositoryProblem
	var check *repository.CheckError
	var provider *repository.ProviderError
	switch {
	case errors.As(err, &problem):
		code, status = string(problem), repository.ProblemHTTPStatus(string(problem))
	case errors.As(err, &check):
		code, status = check.Code, http.StatusUnprocessableEntity
	case errors.As(err, &provider):
		code, status = providerCode(provider), http.StatusUnprocessableEntity
		if code == "no_provider" || code == "provider_off" || code == providersStartingCode {
			status = http.StatusConflict
		}
		apierr.WriteCode(w, status, "repository_"+code, i18n.Err("assistant-repositories."+providerMessageCode(provider, code), providerArgs(provider)))
		return
	}
	if status == 0 { // a code without a status is never written as one
		code, status = "store", http.StatusServiceUnavailable
	}
	apierr.WriteCode(w, status, "repository_"+code, i18n.Err("assistant-repositories."+code))
}

// Strict, bounded input excludes client-supplied verification, credentials, IDs,
// scope selectors and trailing JSON at every mutation/preview boundary.
func repositoryBody(w http.ResponseWriter, r *http.Request, out any) bool {
	if !fullRole(r) {
		repositoryError(w, repositoryProblem("readonly"))
		return false
	}
	if !repository.DecodeStrictBody(w, r, out, 16<<10) {
		repositoryError(w, repositoryProblem("metadata"))
		return false
	}
	return true
}

func includeRepositoryReferences(r *http.Request) bool {
	return r.URL.Query().Get("include_references") == "true"
}

// listRepositoryProviders gives providers a moment to register after a Manager restart.
func (s *Service) listRepositoryProviders(ctx context.Context) []repository.ProviderInfo {
	wait, cancel := context.WithTimeout(ctx, providersListWait)
	defer cancel()
	s.awaitProviders(wait)
	return s.repositoryProviders(ctx)
}

func (s *Service) saveRepositoryInput(ctx context.Context, id string, in repositorySaveRequest) (RepositoryBinding, error) {
	ctx = withProviderBudget(ctx) // the provider's parse and check share one budget
	binding, err := s.repositorySaveBinding(ctx, in, id, true)
	if err != nil {
		return RepositoryBinding{}, err
	}
	return s.saveRepository(ctx, id, binding)
}

func (s *Service) repositoryRoutes() {
	s.handle("GET /api/v1/assistant/repositories", func(w http.ResponseWriter, r *http.Request) {
		doc, err := s.repositoryDocument(r.Context())
		if err != nil {
			repositoryError(w, err)
			return
		}
		includeReferences := includeRepositoryReferences(r)
		bindings := make([]repositoryBindingView, 0, len(doc.Repositories))
		for _, binding := range doc.Repositories {
			if includeReferences || !binding.VerifiedAt.IsZero() {
				bindings = append(bindings, binding.view())
			}
		}
		apierr.WriteJSON(w, map[string]any{"manager": s.managerIdentity(), "repositories": bindings,
			"catalog_revision": doc.Revision, "supports_repository_references": true})
	})
	s.handle("GET /api/v1/assistant/repositories/{id}", func(w http.ResponseWriter, r *http.Request) {
		binding, err := s.repositoryByID(r.Context(), r.PathValue("id"))
		if err == nil && binding.VerifiedAt.IsZero() && !includeRepositoryReferences(r) {
			err = repositoryProblem("not_found")
		}
		if err != nil {
			repositoryError(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"manager": s.managerIdentity(), "repository": binding.view(), "supports_repository_references": true})
	})
	// The sources of repositories are built-ins, online node adapters, and installed extension providers.
	s.handle("GET /api/v1/assistant/repositories/providers", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteJSON(w, map[string]any{"manager": s.managerIdentity(), "providers": s.listRepositoryProviders(r.Context())})
	})
	s.handle("POST /api/v1/assistant/repositories/preview", func(w http.ResponseWriter, r *http.Request) {
		var in repositorySaveRequest
		if !repositoryBody(w, r, &in) {
			return
		}
		binding, err := s.repositorySaveBinding(withProviderBudget(r.Context()), in, "", false)
		if err != nil {
			repositoryError(w, err)
			return
		}
		out := map[string]any{"manager": s.managerIdentity(), "identity": binding.Identity}
		if binding.ProviderName != "" {
			out["provider_name"] = binding.ProviderName
		}
		if in.SaveMode == repositorySaveReference {
			out["name"] = binding.Name
		}
		if binding.AgentCheckURL != "" {
			out["agent_check_url"] = binding.AgentCheckURL
		}
		apierr.WriteJSON(w, out)
	})
	save := func(w http.ResponseWriter, r *http.Request) {
		var in repositorySaveRequest
		if !repositoryBody(w, r, &in) {
			return
		}
		binding, err := s.saveRepositoryInput(r.Context(), r.PathValue("id"), in)
		if err != nil {
			repositoryError(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"manager": s.managerIdentity(), "repository": binding.view()})
	}
	s.handle("POST /api/v1/assistant/repositories", save)
	s.handle("PUT /api/v1/assistant/repositories/{id}", save)
	s.handle("DELETE /api/v1/assistant/repositories/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			repositoryError(w, repositoryProblem("readonly"))
			return
		}
		receipt, err := s.unbindRepository(r.Context(), r.PathValue("id"))
		if err != nil {
			repositoryError(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"manager": s.managerIdentity(), "receipt": receipt})
	})
	s.handle("POST /api/v1/assistant/repositories/{id}/restore", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Receipt string `json:"receipt"`
		}
		if !repositoryBody(w, r, &in) {
			return
		}
		binding, err := s.restoreRepository(r.Context(), r.PathValue("id"), in.Receipt)
		if err != nil {
			repositoryError(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"manager": s.managerIdentity(), "repository": binding.view()})
	})
}
