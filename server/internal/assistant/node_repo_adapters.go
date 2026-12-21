package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/nodeadapters"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// nodeRepoInventoryCache is the Service's field type (service.go): the computers' adapter inventories, which the
// package nodeadapters keeps and reads.
type nodeRepoInventoryCache = nodeadapters.Cache

type nodeRepositoryAdapters struct {
	devs       Devices
	cache      *nodeRepoInventoryCache
	cachedOnly bool
}

func (s *Service) nodeRepositoryAdapters() nodeRepositoryAdapters {
	return nodeRepositoryAdapters{devs: s.logicalHistory().PhysicalDevices(), cache: &s.nodeRepoInventory}
}

// adapters is n as the package's value: the inventory and the routing are nodeadapters'.
func (n nodeRepositoryAdapters) adapters() nodeadapters.Adapters {
	return nodeadapters.New(n.devs, n.cache, n.cachedOnly)
}

func (n nodeRepositoryAdapters) connections() map[string]time.Time { return n.adapters().Connections() }

func (n nodeRepositoryAdapters) missingInventory(online map[string]time.Time) map[string]time.Time {
	return n.adapters().MissingInventory(online)
}

func (n nodeRepositoryAdapters) NodeProviders(ctx context.Context) []repository.ProviderInfo {
	return n.adapters().NodeProviders(ctx)
}

type taskRepoMachineKey struct{}

func (s *Service) withTaskRepoMachine(ctx context.Context, taskID string) context.Context {
	if task, ok := s.todoNow(taskID); ok {
		if machine := lastAgent(task).MachineID; machine != "" {
			return context.WithValue(ctx, taskRepoMachineKey{}, machine)
		}
	}
	return ctx
}

// CallAdapter prefers the tool caller's computer, then the task's (withTaskRepoMachine): both are read off ctx here.
func (n nodeRepositoryAdapters) CallAdapter(ctx context.Context, hosts []string, req repositorywire.AdapterCallRequest) (repositorywire.AdapterInfo, repositorywire.AdapterCallResponse, error) {
	taskMachine, _ := ctx.Value(taskRepoMachineKey{}).(string)
	return n.adapters().CallAdapter(ctx, toolCallerMachine(ctx), taskMachine, hosts, req)
}
