package extmgr

import (
	"context"
	"encoding/json"
	"runtime"
	"sync"
	"time"
	"weak"

	"github.com/nwverse/persona/server/internal/extension"
	contract "github.com/nwverse/persona/server/internal/extension/hostmodule"
	"github.com/nwverse/persona/server/internal/extmgr/hostmodule"
	"github.com/nwverse/persona/server/internal/extmgr/nodecallback"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type nodeCallbackHost struct {
	router *nodecallback.Router
	mu     sync.Mutex
	gens   map[string]contract.Generation // extensionID -> active hostmodule generation (optional)
}

var nodeCallbackHosts struct {
	mu    sync.Mutex
	byMgr map[weak.Pointer[Manager]]*nodeCallbackHost
}

func (h *Manager) nodeCallbackHost(create bool) *nodeCallbackHost {
	if h == nil {
		return nil
	}
	wp := weak.Make(h)
	nodeCallbackHosts.mu.Lock()
	defer nodeCallbackHosts.mu.Unlock()
	if st := nodeCallbackHosts.byMgr[wp]; st != nil {
		return st
	}
	if !create {
		return nil
	}
	if nodeCallbackHosts.byMgr == nil {
		nodeCallbackHosts.byMgr = map[weak.Pointer[Manager]]*nodeCallbackHost{}
	}
	st := &nodeCallbackHost{
		router: nodecallback.NewRouter(nil, h.leaseNow),
		gens:   map[string]contract.Generation{},
	}
	nodeCallbackHosts.byMgr[wp] = st
	runtime.AddCleanup(h, func(key weak.Pointer[Manager]) {
		nodeCallbackHosts.mu.Lock()
		delete(nodeCallbackHosts.byMgr, key)
		nodeCallbackHosts.mu.Unlock()
	}, wp)
	return st
}

func (h *Manager) nodeCallbackRouter() *nodecallback.Router {
	if st := h.nodeCallbackHost(false); st != nil {
		return st.router
	}
	return nodecallback.NewRouter(nil, h.leaseNow)
}

// SetNodeCallbackStorageEnabled toggles the default-off v1 NodeSafe storage
// callbacks (storage.get, storage.list, storage.transaction) on this manager.
func (h *Manager) SetNodeCallbackStorageEnabled(enabled bool) {
	if h == nil {
		return
	}
	h.nodeCallbackHost(true).router.SetStorageEnabled(enabled)
}

// NodeCallbackStorageEnabled reports whether v1 NodeSafe storage callbacks are enabled.
func (h *Manager) NodeCallbackStorageEnabled() bool {
	if st := h.nodeCallbackHost(false); st != nil {
		return st.router.StorageEnabled()
	}
	return false
}

// NodeCallbackMethods returns the optional PluginNodeStart.CallbackMethods list
// for this manager (nil when default-off so legacy start wire JSON is unchanged).
func (h *Manager) NodeCallbackMethods() []string {
	if st := h.nodeCallbackHost(false); st != nil {
		return st.router.CallbackMethods()
	}
	return nil
}

// SetNodeCallbackGuard attaches an optional P3-P1 hostmodule.Guard fence to this
// manager's node callback router.
func (h *Manager) SetNodeCallbackGuard(guard *hostmodule.Guard) {
	if h == nil {
		return
	}
	h.nodeCallbackHost(true).router.SetGuard(guard)
}

// SetNodeCallbackGeneration records the active P3-P1 hostmodule generation for
// extensionID when a hostmodule.Guard is attached.
func (h *Manager) SetNodeCallbackGeneration(extensionID string, generation contract.Generation) {
	if h == nil {
		return
	}
	st := h.nodeCallbackHost(true)
	st.mu.Lock()
	if generation == 0 {
		delete(st.gens, extensionID)
	} else {
		st.gens[extensionID] = generation
	}
	st.mu.Unlock()
}

func (h *Manager) nodeCallbackGeneration(extensionID string) contract.Generation {
	st := h.nodeCallbackHost(false)
	if st == nil {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.gens[extensionID]
}

// BindNodeStorageRun initializes the extension storage row's active run token to
// the host-derived machine-bound run for (machineID, extensionID, processRun).
// Fails closed unless v1 node storage callbacks are enabled and the machine,
// installation, active lease, and storage grant are all verified by the host.
func (h *Manager) BindNodeStorageRun(ctx context.Context, machineID, extensionID, processRun string) (string, error) {
	if h == nil || !h.NodeCallbackStorageEnabled() {
		return "", nodecallback.ErrStorageDisabled
	}
	m := h.machineByID(machineID)
	if m == nil || h.extensions == nil || h.extensions.reg == nil {
		return "", &rpc.Error{Code: extension.CodePermissionDenied, Message: "storage.bind: not from a computer of this hub"}
	}
	ps := h.extensions
	pl := ps.reg.SnapshotExact(extensionID)
	if pl == nil || !pl.Record.Enabled {
		return "", &rpc.Error{Code: extension.CodePermissionDenied, Message: "storage.bind: no such extension program"}
	}
	if !ps.nodeRunsOn(ctx, pl, m) {
		return "", &rpc.Error{Code: extension.CodePermissionDenied, Message: "storage.bind: the extension is not switched on for this computer"}
	}
	leaseUntil, leaseKnown := h.leaseGrant(machineID, extensionID)
	if !leaseKnown || h.nodeStateExpired(extensionID, machineID) || h.leaseNow().After(leaseUntil) {
		return "", &rpc.Error{Code: extension.CodePermissionDenied, Message: "storage.bind: no active host lease"}
	}
	if !pl.Record.UsesPublicRuntime() || pl.Record.Granted.Storage == nil {
		return "", storeError(ctx, storage.ErrDenied)
	}
	boundRun, err := nodecallback.MachineBoundRun(
		machineID,
		pl.Record.StorageKey(),
		pl.Record.InstalledAt,
		extensionIdentityTimestamp(pl.Record.UpdatedAt),
		processRun,
	)
	if err != nil {
		return "", storeError(ctx, storage.ErrDenied)
	}
	backend, err := ps.storageBackend()
	if err != nil {
		return "", storeError(ctx, err)
	}
	scope, err := ps.storageScope(pl, boundRun)
	if err != nil || scope.Granted == nil {
		return "", storeError(ctx, storage.ErrDenied)
	}
	scope.Start = true
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	initial, _ := json.Marshal(storage.NewState())
	_, err = backend.ExtensionStorage(call, scope, initial, func(raw json.RawMessage, previous string) (json.RawMessage, any, bool, error) {
		state, loadErr := storage.Load(raw)
		if loadErr != nil {
			return nil, nil, false, loadErr
		}
		state.ReplaceRun(scope.Run)
		next, marshalErr := json.Marshal(state)
		return next, nil, previous != scope.Run, marshalErr
	})
	if err != nil {
		return "", storeError(ctx, err)
	}
	return boundRun, nil
}

func (h *Manager) nodeStateExpired(extensionID, machineID string) bool {
	if h == nil || h.extensions == nil {
		return false
	}
	pn := &h.extensions.nodes
	pn.mu.Lock()
	defer pn.mu.Unlock()
	st, ok := pn.states[extensionID][machineID]
	return ok && st.State == "lease_expired"
}

func (h *Manager) routeNodeProgramHubCall(ctx context.Context, machineID string, p proto.PluginNodeHubCall) (any, error) {
	rt := h.nodeCallbackRouter()
	id := string(p.ID)
	m := h.machineByID(machineID)
	var (
		binding nodecallback.Binding
		pl      *extension.Extension
		ps      *extensions
	)
	if m != nil && h.extensions != nil && h.extensions.reg != nil {
		ps = h.extensions
		pl = ps.reg.SnapshotExact(id)
		var (
			storageKey string
			installed  time.Time
			updatedAt  int64
			enabled    bool
			publicRun  bool
			hasStorage bool
		)
		if pl != nil {
			storageKey = pl.Record.StorageKey()
			installed = pl.Record.InstalledAt
			updatedAt = extensionIdentityTimestamp(pl.Record.UpdatedAt)
			enabled = pl.Record.Enabled
			publicRun = pl.Record.UsesPublicRuntime()
			hasStorage = pl.Record.Granted.Storage != nil
		}
		binding = nodecallback.NewBinding(machineID, id, storageKey, installed, updatedAt, nodeRevisionActive(pl, p.Revision)).
			WithEnabled(enabled).
			WithRunsOnMachine(pl != nil && ps.nodeRunsOn(ctx, pl, m)).
			WithProcessRun(p.Run).
			WithStorageGrant(publicRun, hasStorage).
			WithHubScopeChecker(func(scope string) bool {
				return ps.reg.HubScopeAllowed(id, scope)
			}).
			WithGuard(h.nodeCallbackGeneration(id), "")
		if h.nodeStateExpired(id, machineID) {
			binding = binding.WithLeaseExpired()
		} else if until, ok := h.leaseGrant(machineID, id); ok {
			binding = binding.WithLease(until)
		}
	}

	return rt.Route(ctx, binding, p.Method, json.RawMessage(p.Params), func(execCtx context.Context, resolved nodecallback.ResolvedCall) (any, error) {
		if resolved.Policy().LegacyKB() {
			return ps.extensionKBCall(execCtx, resolved.ExtensionID(), resolved.Method(), resolved.Params())
		}
		if resolved.Policy().Category() == nodecallback.CategoryStorage {
			return ps.nodeStorageCall(execCtx, pl, resolved.BoundRun(), resolved.Method(), resolved.Params())
		}
		return nil, &rpc.Error{Code: extension.CodeUnknownMethod, Message: "unknown method " + resolved.Method()}
	})
}

func (ps *extensions) nodeStorageCall(ctx context.Context, p *extension.Extension, boundRun, method string, params json.RawMessage) (any, error) {
	return ps.execStorageCall(ctx, p, boundRun, method, params)
}
