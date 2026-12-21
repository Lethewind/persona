package executionpools

import (
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Routes registers the execution pool and topology routes (docs/assistant/execution-pools.md):
//
//	GET    /api/v1/execution/pools              the saved pools and rollback points
//	GET    /api/v1/execution/pools/{id}         one pool by id or alias
//	PUT    /api/v1/execution/pools/{id}         create, update, or materialize a pool (optional "revision"); {ok, pool, revision}
//	DELETE /api/v1/execution/pools/{id}         remove a saved pool (?revision=); {ok, revision}
//	POST   /api/v1/execution/pools/rollback     restore a rollback point ({revision?}); {ok, revision}
//	POST   /api/v1/execution/pools/resolve      resolve a pool to a machine and execution spec with diagnostics
//	GET    /api/v1/execution/topology           network device topology zones and project placement rules
//	PUT    /api/v1/execution/topology           update network device topology zones and project placement rules (full role)
//
// Reads and resolve take any role; mutations require a full role. No pool change stops a running session.
func (s *Service) Routes(handle func(pattern string, fn http.HandlerFunc)) {
	full := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !fullRole(r) {
				apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-execution.err_pool_role"))
				return
			}
			fn(w, r)
		}
	}
	changed := func(w http.ResponseWriter, r *http.Request, err error, out map[string]any) {
		switch {
		case errors.Is(err, errPoolRevision):
			apierr.Write(w, http.StatusConflict, poolErr(err))
		case errors.Is(err, errPoolNotFound), errors.Is(err, errPoolNoRollback):
			apierr.Write(w, http.StatusNotFound, poolErr(err))
		case err != nil:
			apierr.Write(w, http.StatusBadRequest, err)
		default:
			v, verr := s.executionPoolCatalogView(r.Context())
			if verr != nil {
				apierr.Write(w, http.StatusInternalServerError, verr)
				return
			}
			out["ok"], out["revision"] = true, v.Revision
			apierr.WriteJSON(w, out)
		}
	}

	handle("GET /api/v1/execution/pools", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.executionPoolCatalogView(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, v)
	})

	handle("GET /api/v1/execution/pools/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		ep, ok := s.lookupEffectivePool(r.Context(), id)
		if !ok {
			apierr.Write(w, http.StatusNotFound, poolErr(errPoolNotFound))
			return
		}
		view := s.buildExecutionPoolView(r.Context(), ep, s.h.ExecDecl(r.Context()))
		apierr.WriteJSON(w, view)
	})

	handle("PUT /api/v1/execution/pools/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			proto.ExecutionPoolConfig
			Revision *int64 `json:"revision,omitempty"`
		}
		if err := decodeBody(w, r, &in, 1<<20); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		in.ID = proto.ExecutionPoolID(r.PathValue("id"))
		saved, err := s.saveExecutionPool(r.Context(), in.ExecutionPoolConfig, in.Revision)
		out := map[string]any{}
		if err == nil {
			out["pool"] = saved
		}
		changed(w, r, err, out)
	}))

	handle("DELETE /api/v1/execution/pools/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		revision, ok := queryRevision(r)
		if !ok {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-execution.err_pool_revision"))
			return
		}
		changed(w, r, s.deleteExecutionPool(r.Context(), r.PathValue("id"), revision), map[string]any{})
	}))

	handle("POST /api/v1/execution/pools/rollback", full(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Revision *int64 `json:"revision,omitempty"`
		}
		if err := decodeOptionalBody(w, r, &in, 1<<12); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		changed(w, r, s.rollbackExecutionPools(r.Context(), in.Revision), map[string]any{})
	}))

	handle("POST /api/v1/execution/pools/resolve", func(w http.ResponseWriter, r *http.Request) {
		var in proto.ExecutionPoolResolveRequest
		if err := decodeBody(w, r, &in, 1<<14); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		res, err := s.resolveExecutionPool(r.Context(), in, s.h.RequestLang(r))
		if errors.Is(err, errPoolNotFound) {
			apierr.Write(w, http.StatusNotFound, poolErr(err))
			return
		}
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, res)
	})

	handle("GET /api/v1/execution/topology", func(w http.ResponseWriter, r *http.Request) {
		// The document and its revision are two settings: read between a save's, never one from before it with the
		// other from after, or the next save would pass its revision check over a change this reader never saw.
		s.mu.Lock()
		v, err := s.executionTopologyView(r.Context())
		s.mu.Unlock()
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, v)
	})

	handle("PUT /api/v1/execution/topology", full(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			proto.ExecutionTopologyConfig
			Revision *int64 `json:"revision,omitempty"`
		}
		if err := decodeBody(w, r, &in, 1<<20); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		saved, err := s.saveExecutionTopology(r.Context(), in.ExecutionTopologyConfig, in.Revision)
		if errors.Is(err, errPoolRevision) {
			apierr.Write(w, http.StatusConflict, poolErr(err))
			return
		}
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{
			"ok":             true,
			"revision":       saved.Revision,
			"zones":          saved.Zones,
			"project_routes": saved.ProjectRoutes,
		})
	}))
}
