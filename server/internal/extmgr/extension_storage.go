package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

type businessStorage interface {
	ExtensionStorage(context.Context, extension.StorageScope, json.RawMessage, db.StorageUpdate) (any, error)
	RetainedExtensionStorage(context.Context, extension.StorageScope) ([]db.ExtensionStorageRetained, error)
	RestoreExtensionStorage(context.Context, extension.StorageScope, string, string, string, json.RawMessage, db.StorageUpdate) error
}

type businessStorageReader interface {
	ExtensionStorageRead(context.Context, extension.StorageScope, db.StorageUpdate) (any, error)
}

type businessStorageScopeChecker interface {
	ExtensionStorageCheckScope(context.Context, extension.StorageScope) error
}

func (ps *extensions) storageScope(p *extension.Extension, run string) (storage.Scope, error) {
	if p == nil || !p.Record.UsesPublicRuntime() || p.Record.Granted.Storage == nil && p.Record.Granted.Secrets == nil || run == "" {
		return storage.Scope{}, storage.ErrDenied
	}
	return storage.Scope{Plugin: p.Record.StorageKey(), PublicID: p.Record.ID, InstalledAt: p.Record.InstalledAt, UpdatedAt: p.Record.UpdatedAt, Run: run, Granted: p.Record.Granted.Storage, Secrets: p.Record.Granted.Secrets}, nil
}

func storeError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	code, key := "storage_unavailable", "unavailable"
	switch {
	case errors.Is(err, storage.ErrDenied):
		code, key = extension.CodePermissionDenied, "denied"
	case errors.Is(err, storage.ErrInvalid):
		code, key = "invalid_params", "invalid"
	case errors.Is(err, storage.ErrQuota):
		code, key = "storage_quota", "quota"
	case errors.Is(err, storage.ErrConflict):
		code, key = "storage_conflict", "conflict"
	case errors.Is(err, storage.ErrNotFound):
		code, key = "not_found", "not_found"
	case errors.Is(err, storage.ErrStale):
		code, key = "storage_retired", "retired"
	case errors.Is(err, storage.ErrExpired):
		code, key = "storage_expired", "expired"
	case errors.Is(err, storage.ErrCorrupt):
		code, key = "storage_corrupt", "corrupt"
	case errors.Is(err, storage.ErrBusy):
		code, key = "storage_busy", "busy"
	case errors.Is(err, storage.ErrUnknown), errors.As(err, new(*extension.CommitUnknownError)):
		code, key = "storage_unknown", "unknown"
	case errors.Is(err, context.Canceled):
		code, key = "storage_canceled", "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		code, key = "storage_timeout", "timeout"
	}
	return &rpc.Error{Code: code, Message: i18n.T(i18n.From(ctx), "extension-storage."+key)}
}

func (ps *extensions) storageBackend() (businessStorage, error) {
	if ps.h == nil {
		return nil, storage.ErrUnavailable
	}
	backend, ok := ps.h.opts.Store.(businessStorage)
	if !ok {
		return nil, storage.ErrUnavailable
	}
	return backend, nil
}

// storageCall runs only on the authenticated stdio callback of this exact
// installation/run. A hub HTTP scope and public extension ID cannot call it.
func (ps *extensions) storageCall(ctx context.Context, p *extension.Extension, method string, params json.RawMessage) (any, error) {
	return ps.execStorageCall(ctx, p, host.InvocationRun(ctx), method, params)
}

func (ps *extensions) execStorageCall(ctx context.Context, p *extension.Extension, run, method string, params json.RawMessage) (any, error) {
	backend, err := ps.storageBackend()
	if err != nil {
		return nil, storeError(ctx, err)
	}
	scope, err := ps.storageScope(p, run)
	if err != nil || scope.Granted == nil {
		return nil, storeError(ctx, storage.ErrDenied)
	}
	var checkScope func(context.Context, storage.Scope) error
	if checker, ok := backend.(businessStorageScopeChecker); ok {
		checkScope = checker.ExtensionStorageCheckScope
	}
	var runRead func(context.Context, storage.Scope, func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error)
	if reader, ok := backend.(businessStorageReader); ok {
		runRead = func(c context.Context, s storage.Scope, u func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error) {
			return reader.ExtensionStorageRead(c, s, u)
		}
	}
	runWrite := func(c context.Context, s storage.Scope, init json.RawMessage, u func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error) {
		return backend.ExtensionStorage(c, s, init, u)
	}
	value, err := storage.RunCall(ctx, &ps.storageGate, scope, method, params, checkScope, runRead, runWrite)
	return value, storeError(ctx, err)
}

// storageStart binds the run in the same initialize attempt before any guest
// storage access. Replacing a run fences previous queue leases as unknown.
func (ps *extensions) storageStart(ctx context.Context, p *extension.Extension) error {
	if p.Record.Granted.Storage == nil && p.Record.Granted.Secrets == nil {
		return nil
	}
	backend, err := ps.storageBackend()
	if err != nil {
		return err
	}
	scope, err := ps.storageScope(p, host.InvocationRun(ctx))
	if err != nil {
		return err
	}
	scope.Start = true
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	initial, _ := json.Marshal(storage.NewState())
	_, err = backend.ExtensionStorage(call, scope, initial, func(raw json.RawMessage, previous string) (json.RawMessage, any, bool, error) {
		state, err := storage.Load(raw)
		if err != nil {
			return nil, nil, false, err
		}
		state.ReplaceRun(scope.Run)
		next, err := json.Marshal(state)
		return next, nil, previous != scope.Run, err
	})
	return err
}

// storageRuntimeContext keeps a restored process alive until the manager stops,
// not merely until the authenticated restore HTTP request has returned.
func (ps *extensions) storageRuntimeContext() context.Context {
	return ps.runtimeContext(nil)
}

func (h *Manager) storageRoutes(api *http.ServeMux) {
	owner := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			p := principalOf(r.Context())
			if !p.Owner || p.Extension != "" || p.Paired || p.Role == roleAnswer || h.extensions == nil {
				writeExtensionResponseError(w, r, http.StatusForbidden, "permission_denied", i18n.Err("extension-storage.denied"))
				return
			}
			next(w, r)
		}
	}
	api.HandleFunc("GET /api/v1/extensions/{id}/-/storage/retained", owner(func(w http.ResponseWriter, r *http.Request) {
		scope := storage.Scope{PublicID: r.PathValue("id"), Owner: true}
		backend, err := h.extensions.storageBackend()
		if err != nil {
			writeStorageHTTPError(w, r, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		rows, err := backend.RetainedExtensionStorage(ctx, scope)
		if err != nil {
			writeStorageHTTPError(w, r, err)
			return
		}
		writeExtensionJSON(w, r, map[string]any{"items": rows})
	}))
	api.HandleFunc("POST /api/v1/extensions/{id}/-/storage/purge", owner(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Source     string    `json:"source"`
			Generation time.Time `json:"generation"`
		}
		if !readStorageRequest(w, r, &in) || in.Source == "" || len(in.Source) > 80 || in.Generation.IsZero() {
			writeStorageHTTPError(w, r, storage.ErrInvalid)
			return
		}
		scope := storage.Scope{PublicID: r.PathValue("id"), InstalledAt: in.Generation, Owner: true}
		ps := h.extensions
		ps.packageMu.Lock()
		defer ps.packageMu.Unlock()
		purged, err := ps.reg.PurgeRetainedSpace(r.Context(), scope, in.Source, actorOr(r, "owner"))
		var left *extension.LeftoverError
		if errors.As(err, &left) {
			h.logf("extensions: removing retained files in %s: %v", left.Path, left.Err)
			writeExtensionResponseError(w, r, http.StatusInternalServerError, "cleanup_failed",
				i18n.Err("extension-storage.cleanup_failed", i18n.Args{"path": left.Path}))
			return
		}
		if err != nil {
			h.logf("extensions: purging retained data for %s: %v", scope.PublicID, err)
			writeStorageHTTPError(w, r, err)
			return
		}
		writeExtensionJSON(w, r, map[string]bool{"purged": purged})
	}))
	api.HandleFunc("POST /api/v1/extensions/{id}/-/storage/restore", owner(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Source    string `json:"source"`
			RequestID string `json:"request_id"`
		}
		if !readStorageRequest(w, r, &in) || in.Source == "" || len(in.Source) > 80 || len(in.RequestID) > 80 || in.RequestID == "" {
			writeStorageHTTPError(w, r, storage.ErrInvalid)
			return
		}
		p := h.extensions.reg.SnapshotExact(r.PathValue("id"))
		scope, err := h.extensions.storageScope(p, "owner-restore")
		if err != nil {
			writeStorageHTTPError(w, r, err)
			return
		}
		scope.Owner = true
		backend, err := h.extensions.storageBackend()
		if err != nil {
			writeStorageHTTPError(w, r, err)
			return
		}
		canonical, _ := json.Marshal(in)
		sum := sha256.Sum256(canonical)
		fingerprint := hex.EncodeToString(sum[:])
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		initial, _ := json.Marshal(storage.NewState())
		err = backend.RestoreExtensionStorage(ctx, scope, in.Source, in.RequestID, fingerprint, initial, func(raw json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
			state, err := storage.Load(raw)
			if err != nil {
				return nil, nil, false, err
			}
			state.ReplaceRun("")
			// Receipts belong to their old installation, not the new replay namespace.
			state.Receipts = map[string]storage.Receipt{}
			next, err := json.Marshal(state)
			return next, nil, true, err
		})
		if err != nil {
			writeStorageHTTPError(w, r, err)
			return
		}
		// Replace the runtime after commit so initialization binds the restored
		// space. Its lifetime is the manager's, not this finished HTTP request.
		// A replay is harmless; a failed restore never restarts the guest.
		h.extensions.apply(h.extensions.storageRuntimeContext(), scope.PublicID)
		writeExtensionJSON(w, r, map[string]bool{"restored": true})
	}))
}

func readStorageRequest(w http.ResponseWriter, r *http.Request, in any) bool {
	reader := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	reader.DisallowUnknownFields()
	return reader.Decode(in) == nil && reader.Decode(new(any)) == io.EOF
}

func writeStorageHTTPError(w http.ResponseWriter, r *http.Request, err error) {
	public := storeError(r.Context(), err).(*rpc.Error)
	status := http.StatusBadRequest
	switch public.Code {
	case extension.CodePermissionDenied:
		status = http.StatusForbidden
	case "storage_conflict", "storage_retired":
		status = http.StatusConflict
	case "storage_quota":
		status = http.StatusInsufficientStorage
	case "storage_busy":
		status = http.StatusTooManyRequests
	case "storage_unavailable", "storage_unknown":
		status = http.StatusServiceUnavailable
	}
	writeExtensionResponseError(w, r, status, public.Code, errors.New(public.Message))
}
