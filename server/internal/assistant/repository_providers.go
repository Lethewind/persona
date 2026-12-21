package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// Built-ins, node adapters, and extensions share the repository registry. A request's provider calls share one
// repository.CheckTimeout budget.

// The extensions' manager is what SetExtensions picks the providers up from, by assertion: a change to either side
// that would quietly leave the manager without them fails the build instead.
var _ interface {
	repository.Extensions
	Started() <-chan struct{}
} = (*extmgr.Manager)(nil)

func (s *Service) repositoryRegistry() repository.Registry {
	return repository.Registry{Extensions: s.repoExt, NodeAdapters: s.nodeRepositoryAdapters()}
}

// repositoryProviders puts the built-ins first and sorts custom sources by name and id.
func (s *Service) repositoryProviders(ctx context.Context) []repository.ProviderInfo {
	out := s.repositoryRegistry().Providers(ctx)
	repository.SortCustomProviders(out)
	return out
}

// repositoryProvider is a known custom provider by id, including offline providers.
func (s *Service) repositoryProvider(ctx context.Context, id string) (repository.ProviderInfo, bool) {
	return s.repositoryRegistry().ProviderByID(ctx, id)
}

type providerBudgetKey struct{}

// providerBudget is how long one request's provider calls may take together (repository.CheckTimeout; tests shorten it).
var providerBudget = repository.CheckTimeout

// withProviderBudget starts a request's provider budget: the provider calls made under ctx (parse, check, link,
// describe), and a wait for the providers to be listed, end together after providerBudget. The store's own work is not
// bound by it.
func withProviderBudget(ctx context.Context) context.Context {
	if _, ok := ctx.Value(providerBudgetKey{}).(time.Time); ok {
		return ctx
	}
	return context.WithValue(ctx, providerBudgetKey{}, time.Now().Add(providerBudget))
}

// providerCall is ctx for one provider call, ending with its request's budget (a budget of its own when none started).
func providerCall(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Value(providerBudgetKey{}).(time.Time)
	if !ok {
		deadline = time.Now().Add(providerBudget)
	}
	return context.WithDeadline(ctx, deadline)
}

// providerProblem is err as a provider error that names the provider: its own words, else saved (the name kept with
// the repository), else the contribution's id. An answer Persona refused, or any other error, is failed.
func providerProblem(err error, provider, saved string) *repository.ProviderError {
	return repository.NormalizeProviderError(err, provider, saved)
}

// noProvider is the error for a provider that is not installed.
func noProvider(provider, saved string) *repository.ProviderError {
	return providerProblem(&repository.ProviderError{Code: "no_provider"}, provider, saved)
}

// providerCode is a provider error's code as the catalog (repository_<code>) and the to-dos (task_repositories_<code>)
// say it; an unknown one is provider_failed.
func providerCode(pe *repository.ProviderError) string {
	return repository.ProviderErrorCode(pe, providersStartingCode)
}

// providerMessageCode uses computer-specific guidance while keeping the existing API error codes.
func providerMessageCode(pe *repository.ProviderError, code string) string {
	return repository.ProviderErrorMessageCode(pe, code)
}

// providerArgs are a provider error's text placeholders.
func providerArgs(pe *repository.ProviderError) i18n.Args {
	return i18n.Args{"provider": pe.Provider, "why": pe.Why}
}

func (s *Service) repositorySaveBinding(ctx context.Context, in repositorySaveRequest, id string, checkNode bool) (RepositoryBinding, error) {
	switch in.SaveMode {
	case repositorySaveReference:
		return in.referenceBinding()
	case "":
		return s.repositoryBinding(ctx, in.repositoryInput, id, checkNode)
	default:
		return RepositoryBinding{}, repositoryProblem("metadata")
	}
}

// repositoryBinding normalizes a catalog input. A PUT with a saved custom repository's own address keeps its identity
// offline. A new node binding on the save path normalizes and verifies access in one call.
func (s *Service) repositoryBinding(ctx context.Context, in repositoryInput, id string, checkNode bool) (RepositoryBinding, error) {
	if saved, ok := s.savedProviderRepository(ctx, in, id); ok {
		out := RepositoryBinding{Identity: saved.Identity, ProviderName: saved.ProviderName}
		if in.CloneURL != nil {
			if *in.CloneURL == "" || *in.CloneURL != saved.CloneURL {
				if repository.IsExtensionProvider(saved.Provider) {
					if err := s.providersReady(ctx, saved.Provider, saved.ProviderName); err != nil {
						return out, err
					}
				}
				info, ok := s.repositoryProvider(ctx, saved.Provider)
				if !ok {
					return out, noProvider(saved.Provider, saved.ProviderName)
				}
				if repositorywire.IsNodeAdapterProvider(saved.Provider) && info.State != repository.ProviderAvailable {
					return out, providerProblem(&repository.ProviderError{Code: "provider_off"}, saved.Provider, saved.ProviderName)
				}
				if repository.CheckProviderClone(info, *in.CloneURL) != nil {
					return out, repositoryProblem("remote")
				}
			}
			out.CloneURL = *in.CloneURL
		}
		return in.details(out)
	}
	if repository.IsExtensionProvider(in.Provider) {
		if err := s.providersReady(ctx, in.Provider, ""); err != nil {
			return RepositoryBinding{}, err
		}
	}
	registry := s.repositoryRegistry()
	call, cancel := providerCall(ctx)
	defer cancel()
	lookup := registry
	starting := in.Provider == "" && providerAddress(in) && !s.providersListed()
	if starting {
		lookup.Extensions = nil
	}
	info, custom, err := lookup.Provider(call, in.URL, in.Provider)
	if starting && (!custom || info.State != repository.ProviderAvailable) && err == nil {
		if err := s.providersReady(ctx, "", ""); err != nil {
			return RepositoryBinding{}, err
		}
		info, custom, err = registry.Provider(call, in.URL, "")
	}
	if err != nil {
		return RepositoryBinding{}, catalogProviderError(err, in.Provider, "")
	}
	if !custom {
		return in.binding()
	}
	checked := checkNode && repositorywire.IsNodeAdapterProvider(info.ID)
	parsed, err := registry.ParseProvider(call, info, in.URL, checked)
	if err != nil {
		return RepositoryBinding{}, catalogProviderError(err, info.ID, info.Name)
	}
	// A repository saved before its extension was renamed keeps the identity it was saved with.
	out := RepositoryBinding{Identity: s.catalogIdentity(ctx, id, parsed.Identity), ProviderName: cmp.Or(parsed.ProviderName, info.Name),
		CloneURL: parsed.CloneURL}
	if checked {
		out.VerifiedAt = time.Now().UTC()
	}
	if in.CloneURL != nil {
		if repository.CheckProviderClone(info, *in.CloneURL) != nil {
			return out, repositoryProblem("remote")
		}
		out.CloneURL = *in.CloneURL
	}
	if strings.TrimSpace(in.Name) == "" && repositoryText(parsed.DisplayName, repositoryNameMax) {
		in.Name = parsed.DisplayName
	}
	return in.details(out)
}

// providerAddress reports whether a custom provider may take the input.
func providerAddress(in repositoryInput) bool {
	return repository.IsCustomProviderAddress(in.Provider, in.URL)
}

// providersReady waits, within ctx's provider budget, for the providers to be listed (right after a restart); still
// not listed, the error is providers_starting, never a provider missing or an address no one takes.
func (s *Service) providersReady(ctx context.Context, provider, saved string) error {
	if s.providersListed() {
		return nil
	}
	wait, cancel := providerCall(ctx)
	s.awaitProviders(wait)
	cancel()
	if s.providersListed() {
		return nil
	}
	return providerProblem(providersStarting, provider, saved)
}

// catalogIdentity is identity as the catalog saved it: a saved repository that is the same one under an earlier id of
// its extension (sameRepository) keeps its own, id's first. No call.
func (s *Service) catalogIdentity(ctx context.Context, id string, identity repository.Identity) repository.Identity {
	if !repository.IsExtensionProvider(identity.Provider) {
		return identity
	}
	doc, err := s.repositoryDocument(ctx)
	if err != nil {
		return identity
	}
	return s.savedIdentity(doc, id, identity)
}

// savedIdentity is catalogIdentity for doc.
func (s *Service) savedIdentity(doc repositoryDocument, id string, identity repository.Identity) repository.Identity {
	if !repository.IsExtensionProvider(identity.Provider) {
		return identity
	}
	saved := make([]repository.Identity, 0, len(doc.Repositories))
	for _, b := range doc.Repositories {
		if b.ID == id {
			saved = append([]repository.Identity{b.Identity}, saved...)
		} else {
			saved = append(saved, b.Identity)
		}
	}
	return s.storedIdentity(identity, saved)
}

// catalogProviderError is a failed parse as the catalog says it: an address no provider takes is remote.
func catalogProviderError(err error, provider, saved string) error {
	if errors.Is(err, repository.ErrRemote) {
		return repositoryProblem("remote")
	}
	return providerProblem(err, provider, saved)
}

// savedProviderRepository returns a saved custom repository when a PUT retains its canonical address and provider.
func (s *Service) savedProviderRepository(ctx context.Context, in repositoryInput, id string) (RepositoryBinding, bool) {
	if id == "" || in.Provider == repository.GitHub || in.Provider == repository.GitLab {
		return RepositoryBinding{}, false
	}
	if host, ok := repository.RemoteHost(in.URL); !ok || slices.Contains(repository.BuiltinHosts, host) {
		return RepositoryBinding{}, false
	}
	doc, err := s.repositoryDocument(ctx)
	if err != nil {
		return RepositoryBinding{}, false
	}
	for _, saved := range doc.Repositories {
		if saved.ID == id {
			return saved, repository.IsCustomProvider(saved.Provider) && in.URL == saved.CanonicalURL &&
				(in.Provider == "" || s.sameProvider(in.Provider, saved.Provider))
		}
	}
	return RepositoryBinding{}, false
}

// checkProviderRepository verifies access through a custom provider.
func (s *Service) checkProviderRepository(ctx context.Context, id repository.Identity) error {
	call, cancel := providerCall(ctx)
	defer cancel()
	if err := s.repositoryRegistry().Check(call, id); err != nil {
		return providerProblem(err, id.Provider, "")
	}
	return nil
}
