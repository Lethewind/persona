package provenance

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type okResponse struct {
	OK bool `json:"ok"`
}

// Serve mounts the owner-only memory write/delete wrappers and the 6 provenance HTTP routes.
func Serve(host Host) *Service {
	svc := New(host)
	svc.registerRoutes()
	return svc
}

func (h boundHost) Handle(pattern string, fn http.HandlerFunc) {
	if h.routes != nil {
		h.routes.Handle(pattern, fn)
	}
}

func (s *Service) registerRoutes() {
	s.host.Handle("PUT /api/v1/assistant/memory/{name}", s.handleMemoryPut)
	s.host.Handle("PATCH /api/v1/assistant/memory/{name}", s.handleMemoryPatch)
	s.host.Handle("DELETE /api/v1/assistant/memory/{name}", s.handleMemoryDelete)
	s.host.Handle(assistantwire.RouteProvenanceList, s.handleList)
	s.host.Handle(assistantwire.RouteProvenanceHistory, s.handleHistory)
	s.host.Handle(assistantwire.RouteProvenanceRollback, s.handleRollback)
	s.host.Handle(assistantwire.RouteProvenanceStagedList, s.handleStagedList)
	s.host.Handle(assistantwire.RouteProvenanceStageApprove, s.handleStageApprove)
	s.host.Handle(assistantwire.RouteProvenanceStageReject, s.handleStageReject)
}

func (s *Service) handleMemoryPut(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change memory"))
		return
	}
	var in struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			apierr.Write(w, http.StatusRequestEntityTooLarge, err)
			return
		}
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	name := r.PathValue("name")
	space := r.URL.Query().Get("space")
	machine, cwd, err := s.host.ResolveMemoryTarget(r.Context(), "", space)
	if err != nil {
		apierr.Call(w, err)
		return
	}
	scope := assistantwire.MachineArtifactScope(wireids.MachineID(machine), cwd, space)
	artID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, scope, name)
	if err := validateTextParam(string(artID), 256, true); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	unlock := s.lockArtifact(artID)
	defer unlock()

	op := map[string]any{"op": "write", "name": name, "content": in.Content, "space": space}
	if machine != "" {
		op["machine_id"] = machine
	}
	if err := s.host.MemoryOp(r.Context(), op, nil); err != nil {
		apierr.Call(w, err)
		return
	}
	if st := s.store(); st != nil {
		req := NewWriteRequest(assistantwire.ArtifactKindMemoryFile, scope, name, assistantwire.ProvenanceSourceOwnerManual, in.Content).
			WithAuthor("owner").WithMachine(wireids.MachineID(machine))
		if _, err := RecordVersionLocked(r.Context(), st, req); err != nil {
			s.host.Logf("provenance: record memory write %s: %v", req.ArtifactID(), err)
		}
	}
	apierr.WriteJSON(w, okResponse{OK: true})
}

func (s *Service) handleMemoryPatch(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
		return
	}
	var edit assistantwire.MemoryEdit
	in := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	if err := in.Decode(&edit); err != nil || edit.Revision == "" {
		apierr.WriteCode(w, http.StatusBadRequest, assistantwire.MemoryEditInvalid, i18n.Err("assistant-memory.invalid"))
		return
	}
	name := r.PathValue("name")
	space := r.URL.Query().Get("space")
	machine, cwd, err := s.host.ResolveMemoryTarget(r.Context(), "", space)
	if err != nil {
		apierr.Call(w, err)
		return
	}
	scope := assistantwire.MachineArtifactScope(wireids.MachineID(machine), cwd, space)
	artID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, scope, name)
	if err := validateTextParam(string(artID), 256, true); err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, assistantwire.MemoryEditInvalid, i18n.Err("assistant-memory.invalid"))
		return
	}
	unlock := s.lockArtifact(artID)
	defer unlock()

	var out json.RawMessage
	op := map[string]any{"op": "edit", "name": name, "edit": edit, "space": space}
	if machine != "" {
		op["machine_id"] = machine
	}
	err = s.host.MemoryOp(r.Context(), op, &out)
	if err != nil {
		var refusal *rpc.Error
		if errors.As(err, &refusal) {
			switch refusal.Code {
			case assistantwire.MemoryEditConflict:
				apierr.WriteCode(w, http.StatusConflict, refusal.Code, i18n.Err("assistant-memory.changed"))
				return
			case assistantwire.MemoryEditInvalid:
				apierr.WriteCode(w, http.StatusBadRequest, refusal.Code, i18n.Err("assistant-memory.invalid"))
				return
			case assistantwire.MemoryMetadataUnavailable:
				apierr.WriteCode(w, http.StatusConflict, refusal.Code, i18n.Err("assistant-memory.unavailable"))
				return
			}
		}
		apierr.Call(w, err)
		return
	}
	if st := s.store(); st != nil {
		fullContent, ok := s.readFullMemoryContent(r.Context(), machine, space, name, out)
		if ok {
			req := NewWriteRequest(assistantwire.ArtifactKindMemoryFile, scope, name, assistantwire.ProvenanceSourceOwnerManual, fullContent).
				WithAuthor("owner").WithMachine(wireids.MachineID(machine)).WithNote("memory card patch")
			if _, rerr := RecordVersionLocked(r.Context(), st, req); rerr != nil {
				s.host.Logf("provenance: record memory patch %s: %v", req.ArtifactID(), rerr)
			}
		}
	}
	apierr.WriteJSON(w, out)
}

func (s *Service) readFullMemoryContent(ctx context.Context, machine, space, name string, editOut json.RawMessage) (string, bool) {
	var listed struct {
		Files []struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		} `json:"files"`
	}
	listOp := map[string]any{"op": "list", "names": []string{name}, "space": space}
	if machine != "" {
		listOp["machine_id"] = machine
	}
	if err := s.host.MemoryOp(ctx, listOp, &listed); err == nil {
		for _, f := range listed.Files {
			if f.Name == name {
				return f.Content, true
			}
		}
	}
	var edited struct {
		Content string `json:"content"`
	}
	if len(editOut) > 0 && json.Unmarshal(editOut, &edited) == nil && edited.Content != "" {
		return edited.Content, true
	}
	return "", false
}

func (s *Service) handleMemoryDelete(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change memory"))
		return
	}
	name := r.PathValue("name")
	space := r.URL.Query().Get("space")
	machine, cwd, err := s.host.ResolveMemoryTarget(r.Context(), "", space)
	if err != nil {
		apierr.Call(w, err)
		return
	}
	scope := assistantwire.MachineArtifactScope(wireids.MachineID(machine), cwd, space)
	artID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, scope, name)
	if err := validateTextParam(string(artID), 256, true); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	unlock := s.lockArtifact(artID)
	defer unlock()

	op := map[string]any{"op": "delete", "name": name, "space": space}
	if machine != "" {
		op["machine_id"] = machine
	}
	if err := s.host.MemoryOp(r.Context(), op, nil); err != nil {
		apierr.Call(w, err)
		return
	}
	if st := s.store(); st != nil {
		req := NewWriteRequest(assistantwire.ArtifactKindMemoryFile, scope, name, assistantwire.ProvenanceSourceOwnerManual, "").
			WithAuthor("owner").WithMachine(wireids.MachineID(machine)).WithDeleteTombstone("")
		if _, err := RecordVersionLocked(r.Context(), st, req); err != nil {
			s.host.Logf("provenance: record memory delete %s: %v", req.ArtifactID(), err)
		}
	}
	apierr.WriteJSON(w, okResponse{OK: true})
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) {
	if !requireOwner(w, r) {
		return
	}
	q := r.URL.Query()
	kind := assistantwire.ArtifactKind(strings.TrimSpace(q.Get("kind")))
	if kind != "" && !kind.Valid() {
		apierr.Write(w, http.StatusBadRequest, ErrInvalidRequest)
		return
	}
	limit, ok := parseLimit(w, q.Get("limit"))
	if !ok {
		return
	}
	resp, err := s.List(r.Context(), db.ArtifactProvenanceFilter{
		ArtifactKind: kind,
		Scope:        strings.TrimSpace(q.Get("scope")),
		Name:         strings.TrimSpace(q.Get("name")),
		Limit:        limit,
	})
	if err != nil {
		writeError(w, err)
		return
	}
	writeNoStoreJSON(w, resp)
}

func (s *Service) handleHistory(w http.ResponseWriter, r *http.Request) {
	if !requireOwner(w, r) {
		return
	}
	limit, ok := parseLimit(w, r.URL.Query().Get("limit"))
	if !ok {
		return
	}
	resp, err := s.History(r.Context(), assistantwire.ProvenanceArtifactID(r.PathValue("id")), limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeNoStoreJSON(w, resp)
}

func (s *Service) handleRollback(w http.ResponseWriter, r *http.Request) {
	if !requireOwner(w, r) {
		return
	}
	var req assistantwire.ProvenanceRollbackRequest
	if !apierr.ReadAdminJSON(w, r, &req) {
		return
	}
	resp, err := s.Rollback(r.Context(), assistantwire.ProvenanceArtifactID(r.PathValue("id")), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeNoStoreJSON(w, resp)
}

func (s *Service) handleStagedList(w http.ResponseWriter, r *http.Request) {
	if !requireOwner(w, r) {
		return
	}
	q := r.URL.Query()
	limit, ok := parseLimit(w, q.Get("limit"))
	if !ok {
		return
	}
	status := assistantwire.ProvenanceStageStatus(strings.TrimSpace(q.Get("status")))
	resp, err := s.ListStaged(r.Context(), status, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeNoStoreJSON(w, resp)
}

func (s *Service) handleStageApprove(w http.ResponseWriter, r *http.Request) {
	if !requireOwner(w, r) {
		return
	}
	var req assistantwire.ProvenanceStageDecisionRequest
	if !decodeOptionalJSON(w, r, &req) {
		return
	}
	resp, err := s.ApproveStaged(r.Context(), assistantwire.ProvenanceStageID(r.PathValue("id")), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeNoStoreJSON(w, resp)
}

func (s *Service) handleStageReject(w http.ResponseWriter, r *http.Request) {
	if !requireOwner(w, r) {
		return
	}
	var req assistantwire.ProvenanceStageDecisionRequest
	if !decodeOptionalJSON(w, r, &req) {
		return
	}
	resp, err := s.RejectStaged(r.Context(), assistantwire.ProvenanceStageID(r.PathValue("id")), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeNoStoreJSON(w, resp)
}

func requireOwner(w http.ResponseWriter, r *http.Request) bool {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
		return false
	}
	return true
}

func parseLimit(w http.ResponseWriter, raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		apierr.Write(w, http.StatusBadRequest, ErrInvalidRequest)
		return 0, false
	}
	return n, true
}

func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	if r.Body == nil {
		return true
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := dec.Decode(out); err != nil && !errors.Is(err, io.EOF) {
		apierr.Write(w, http.StatusBadRequest, err)
		return false
	}
	return true
}

func writeNoStoreJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, v)
}

func writeError(w http.ResponseWriter, err error) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case errors.Is(err, ErrInvalidRequest), errors.Is(err, db.ErrArtifactInvalidInput):
		apierr.Write(w, http.StatusBadRequest, err)
	case errors.Is(err, ErrNotFound):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, ErrConflict):
		apierr.WriteCode(w, http.StatusConflict, assistantwire.CodeConflict, err)
	case errors.Is(err, ErrDigestMismatch):
		apierr.Write(w, http.StatusUnprocessableEntity, err)
	case errors.Is(err, db.ErrArtifactContentTooLarge):
		apierr.Write(w, http.StatusRequestEntityTooLarge, err)
	case errors.Is(err, db.ErrWriterLeaseLost):
		apierr.Write(w, http.StatusServiceUnavailable, err)
	case isOfflineError(err):
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeMachineOffline, err)
	case errors.Is(err, ErrUnavailable):
		apierr.Write(w, http.StatusServiceUnavailable, err)
	default:
		apierr.Call(w, err)
	}
}
