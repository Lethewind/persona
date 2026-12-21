package provenance_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type memProvStore struct {
	platform.Store
	mu       sync.Mutex
	versions map[assistantwire.ProvenanceArtifactID][]assistantwire.ArtifactProvenanceVersion
	staged   map[assistantwire.ProvenanceStageID]assistantwire.ArtifactProvenanceStaged
	seq      int64
	leaseErr error
}

func newMemProvStore(t *testing.T) *memProvStore {
	t.Helper()
	return &memProvStore{
		Store:    platformtest.NewBase(t).MemStore(),
		versions: map[assistantwire.ProvenanceArtifactID][]assistantwire.ArtifactProvenanceVersion{},
		staged:   map[assistantwire.ProvenanceStageID]assistantwire.ArtifactProvenanceStaged{},
	}
}

func (m *memProvStore) VerifyWriterLease(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.leaseErr
}

func (m *memProvStore) AppendArtifactProvenanceVersion(_ context.Context, in db.ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceVersion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.leaseErr != nil {
		return assistantwire.ArtifactProvenanceVersion{}, m.leaseErr
	}
	list := m.versions[in.ArtifactID]
	var latestVer int64
	var prevDigest string
	if n := len(list); n > 0 {
		latestVer = list[n-1].Version
		prevDigest = list[n-1].ContentDigest
	}
	if in.ExpectedVersion > 0 && latestVer != in.ExpectedVersion {
		return assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactVersionConflict
	}
	digest := db.ArtifactContentDigest(in.ContentText)
	if in.ContentDigest != "" && in.ContentDigest != digest {
		return assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactDigestMismatch
	}
	v := assistantwire.ArtifactProvenanceVersion{
		ArtifactID:          in.ArtifactID,
		Version:             latestVer + 1,
		ArtifactKind:        in.ArtifactKind,
		Scope:               in.Scope,
		Name:                in.Name,
		Source:              in.Source,
		PinnedOwner:         in.PinnedOwner || in.Source.IsOwner(),
		Author:              in.Author,
		MachineID:           in.MachineID,
		SessionRef:          in.SessionRef,
		LineageID:           in.LineageID,
		PrevDigest:          prevDigest,
		ContentDigest:       digest,
		ContentText:         in.ContentText,
		ContentBytes:        int64(len(in.ContentText)),
		RestoredFromVersion: in.RestoredFromVersion,
		Note:                in.Note,
		CreatedAt:           time.Now().UTC(),
	}
	m.versions[in.ArtifactID] = append(list, v)
	return v, nil
}

func (m *memProvStore) LatestArtifactProvenanceVersion(_ context.Context, id assistantwire.ProvenanceArtifactID) (assistantwire.ArtifactProvenanceVersion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.versions[id]
	if len(list) == 0 {
		return assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactProvenanceNotFound
	}
	return list[len(list)-1], nil
}

func (m *memProvStore) GetArtifactProvenanceVersion(_ context.Context, id assistantwire.ProvenanceArtifactID, version int64) (assistantwire.ArtifactProvenanceVersion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, v := range m.versions[id] {
		if v.Version == version {
			return v, nil
		}
	}
	return assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactProvenanceNotFound
}

func (m *memProvStore) ListArtifactProvenanceArtifacts(_ context.Context, filter db.ArtifactProvenanceFilter) ([]assistantwire.ArtifactProvenanceVersion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []assistantwire.ArtifactProvenanceVersion
	for _, list := range m.versions {
		if len(list) == 0 {
			continue
		}
		v := list[len(list)-1]
		if filter.ArtifactKind != "" && v.ArtifactKind != filter.ArtifactKind {
			continue
		}
		if filter.Scope != "" && v.Scope != filter.Scope {
			continue
		}
		if filter.Name != "" && v.Name != filter.Name {
			continue
		}
		v.ContentText = ""
		out = append(out, v)
	}
	return out, nil
}

func (m *memProvStore) ListArtifactProvenanceHistory(_ context.Context, id assistantwire.ProvenanceArtifactID, limit int) ([]assistantwire.ArtifactProvenanceVersion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := slices.Clone(m.versions[id])
	slices.Reverse(list)
	for i := range list {
		list[i].ContentText = ""
	}
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

func (m *memProvStore) CreateArtifactProvenanceStaged(_ context.Context, in db.ArtifactProvenanceStageCreate) (assistantwire.ArtifactProvenanceStaged, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.leaseErr != nil {
		return assistantwire.ArtifactProvenanceStaged{}, m.leaseErr
	}
	m.seq++
	id := in.StageID
	if id == "" {
		id = assistantwire.ProvenanceStageID(fmt.Sprintf("stg_%d", m.seq))
	}
	st := assistantwire.ArtifactProvenanceStaged{
		StageID:         id,
		ArtifactID:      in.ArtifactID,
		ArtifactKind:    in.ArtifactKind,
		Scope:           in.Scope,
		Name:            in.Name,
		Source:          in.Source,
		BaseVersion:     in.BaseVersion,
		BaseDigest:      in.BaseDigest,
		ProposedDigest:  db.ArtifactContentDigest(in.ProposedContent),
		ProposedContent: in.ProposedContent,
		Author:          in.Author,
		MachineID:       in.MachineID,
		SessionRef:      in.SessionRef,
		LineageID:       in.LineageID,
		Reason:          in.Reason,
		Status:          assistantwire.ProvenanceStagePending,
		CreatedAt:       time.Now().UTC(),
	}
	m.staged[id] = st
	return st, nil
}

func (m *memProvStore) GetArtifactProvenanceStaged(_ context.Context, id assistantwire.ProvenanceStageID) (assistantwire.ArtifactProvenanceStaged, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.staged[id]
	if !ok {
		return assistantwire.ArtifactProvenanceStaged{}, db.ErrArtifactProvenanceNotFound
	}
	return st, nil
}

func (m *memProvStore) ListArtifactProvenanceStaged(_ context.Context, status assistantwire.ProvenanceStageStatus, limit int) ([]assistantwire.ArtifactProvenanceStaged, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []assistantwire.ArtifactProvenanceStaged
	for _, st := range m.staged {
		if status != "" && st.Status != status {
			continue
		}
		st.ProposedContent = ""
		out = append(out, st)
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *memProvStore) DecideArtifactProvenanceStaged(_ context.Context, id assistantwire.ProvenanceStageID, expected, next assistantwire.ProvenanceStageStatus, by string) (assistantwire.ArtifactProvenanceStaged, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.leaseErr != nil {
		return assistantwire.ArtifactProvenanceStaged{}, m.leaseErr
	}
	st, ok := m.staged[id]
	if !ok {
		return assistantwire.ArtifactProvenanceStaged{}, db.ErrArtifactProvenanceNotFound
	}
	if st.Status != expected {
		return assistantwire.ArtifactProvenanceStaged{}, db.ErrArtifactStagedAlreadyDecided
	}
	st.Status = next
	st.DecidedBy = by
	st.DecidedAt = time.Now().UTC()
	m.staged[id] = st
	return st, nil
}

func (m *memProvStore) ApproveAndAppendArtifactProvenanceStaged(_ context.Context, id assistantwire.ProvenanceStageID, by string, in db.ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceStaged, assistantwire.ArtifactProvenanceVersion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.leaseErr != nil {
		return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, m.leaseErr
	}
	st, ok := m.staged[id]
	if !ok {
		return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactProvenanceNotFound
	}
	if st.Status != assistantwire.ProvenanceStagePending {
		return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactStagedAlreadyDecided
	}
	list := m.versions[in.ArtifactID]
	var latestVer int64
	var prevDigest string
	if n := len(list); n > 0 {
		latestVer = list[n-1].Version
		prevDigest = list[n-1].ContentDigest
	}
	if st.BaseVersion > 0 && (latestVer != st.BaseVersion || (st.BaseDigest != "" && prevDigest != st.BaseDigest)) {
		return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactVersionConflict
	}
	if in.ExpectedVersion > 0 && latestVer != in.ExpectedVersion {
		return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactVersionConflict
	}
	st.Status = assistantwire.ProvenanceStageApproved
	st.DecidedBy = by
	st.DecidedAt = time.Now().UTC()
	m.staged[id] = st

	v := assistantwire.ArtifactProvenanceVersion{
		ArtifactID:    in.ArtifactID,
		Version:       latestVer + 1,
		ArtifactKind:  in.ArtifactKind,
		Scope:         in.Scope,
		Name:          in.Name,
		Source:        in.Source,
		PinnedOwner:   in.PinnedOwner || in.Source.IsOwner(),
		Author:        in.Author,
		MachineID:     in.MachineID,
		SessionRef:    in.SessionRef,
		LineageID:     in.LineageID,
		PrevDigest:    prevDigest,
		ContentDigest: db.ArtifactContentDigest(in.ContentText),
		ContentText:   in.ContentText,
		ContentBytes:  int64(len(in.ContentText)),
		Note:          in.Note,
		CreatedAt:     time.Now().UTC(),
	}
	m.versions[in.ArtifactID] = append(list, v)
	return st, v, nil
}

type fakeHost struct {
	mux           *http.ServeMux
	store         platform.Store
	mu            sync.Mutex
	logs          []string
	memoryFiles   map[string]string
	skillArchives map[string]string
	rulebooks     map[string]string
	offline       bool
	memErr        error
	memWriteCount atomic.Int32
	resyncCount   atomic.Int32
	onWriteHook   func()
}

func newFakeHost(store platform.Store) *fakeHost {
	return &fakeHost{
		mux:           http.NewServeMux(),
		store:         store,
		memoryFiles:   map[string]string{},
		skillArchives: map[string]string{},
		rulebooks:     map[string]string{},
	}
}

func (h *fakeHost) Handle(pattern string, fn http.HandlerFunc) { h.mux.HandleFunc(pattern, fn) }
func (h *fakeHost) Store() platform.Store                      { return h.store }
func (h *fakeHost) Logf(format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, fmt.Sprintf(format, args...))
}

func (h *fakeHost) MemoryOp(_ context.Context, op map[string]any, out any) error {
	h.mu.Lock()
	hook := h.onWriteHook
	offline := h.offline
	memErr := h.memErr
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	if memErr != nil {
		return memErr
	}
	if offline {
		return apierr.ErrOffline
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	name, _ := op["name"].(string)
	switch op["op"] {
	case "write":
		h.memWriteCount.Add(1)
		content, _ := op["content"].(string)
		h.memoryFiles[name] = content
	case "edit":
		h.memWriteCount.Add(1)
		edit, _ := op["edit"].(assistantwire.MemoryEdit)
		body := ""
		if edit.Body != nil {
			body = *edit.Body
		}
		h.memoryFiles[name] = "---\ntitle: Edited\n---\n\n" + body + "\n"
		if out != nil {
			raw, _ := json.Marshal(map[string]any{"name": name, "card": map[string]any{"body": body, "revision": "rev-2"}})
			_ = json.Unmarshal(raw, out)
		}
	case "list":
		names, _ := op["names"].([]string)
		var files []map[string]any
		for _, n := range names {
			if c, ok := h.memoryFiles[n]; ok {
				files = append(files, map[string]any{"name": n, "content": c})
			}
		}
		if out != nil {
			raw, _ := json.Marshal(map[string]any{"files": files})
			_ = json.Unmarshal(raw, out)
		}
	case "delete":
		h.memWriteCount.Add(1)
		delete(h.memoryFiles, name)
	}
	return nil
}

func (h *fakeHost) RestoreSkill(_ context.Context, _, name, content string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.memErr != nil {
		return h.memErr
	}
	if h.offline {
		return apierr.ErrOffline
	}
	h.skillArchives[name] = content
	return nil
}

func (h *fakeHost) RestoreRulebook(_ context.Context, slug, content string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.memErr != nil {
		return "", h.memErr
	}
	if h.offline {
		return "", apierr.ErrOffline
	}
	h.rulebooks[slug] = content
	return content, nil
}

func (h *fakeHost) ResyncSkills(context.Context) { h.resyncCount.Add(1) }

func openRealOrMemStore(t *testing.T) (platform.Store, provenance.Store, *db.DB) {
	t.Helper()
	if url := os.Getenv("PERSONA_TEST_DATABASE_URL"); url != "" {
		d, err := db.Open(context.Background(), url, db.AllSets)
		if err != nil {
			t.Fatalf("db.Open: %v", err)
		}
		if err := d.TruncateForTest(context.Background()); err != nil {
			d.Close()
			t.Fatalf("TruncateForTest: %v", err)
		}
		t.Cleanup(d.Close)
		return d, d, d
	}
	ms := newMemProvStore(t)
	return ms, ms, nil
}

func doHTTP(mux *http.ServeMux, method, path, role string, body any) *httptest.ResponseRecorder {
	var rBody *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rBody = bytes.NewReader(b)
	} else {
		rBody = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rBody)
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestProvenanceOverwriteGuardObserveEnforceApproveReject(t *testing.T) {
	platStore, pStore, _ := openRealOrMemStore(t)
	h := newFakeHost(platStore)
	svc := provenance.Serve(h)

	// Owner creates v1 via PUT /api/v1/assistant/memory/dreaming.md.
	rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/dreaming.md", "full", map[string]string{"content": "owner-pref-v1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("owner PUT status=%d body=%s", rec.Code, rec.Body.String())
	}
	if h.memoryFiles["dreaming.md"] != "owner-pref-v1" {
		t.Fatalf("disk content = %q", h.memoryFiles["dreaming.md"])
	}

	// T6a: Observe mode (default) allows automated_retro overwrite, logs would_block, and records v2.
	t.Setenv(provenance.EnvGuardMode, "observe")
	autoReq := provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, "", "dreaming.md",
		assistantwire.ProvenanceSourceAutomatedRetro, "auto-pref-v2",
	).WithAuthor("memory_dream")
	dec, err := provenance.GuardAutomatedWrite(t.Context(), pStore, autoReq, h.Logf)
	if err != nil || !dec.Allowed() || !dec.WouldBlock() || dec.BaseVersion() != 1 {
		t.Fatalf("observe guard: dec=%+v err=%v", dec, err)
	}
	if !slices.ContainsFunc(h.logs, func(s string) bool { return strings.Contains(s, "would_block") }) {
		t.Fatalf("expected would_block log, got %v", h.logs)
	}
	h.memoryFiles["dreaming.md"] = "auto-pref-v2"
	if _, err := provenance.RecordVersion(t.Context(), pStore, autoReq); err != nil {
		t.Fatalf("record v2: %v", err)
	}

	// Owner updates again (v3, pinned_owner=true), then switch guard to enforce.
	rec = doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/dreaming.md", "full", map[string]string{"content": "owner-pref-v3"})
	if rec.Code != http.StatusOK {
		t.Fatalf("owner PUT v3 status=%d", rec.Code)
	}
	t.Setenv(provenance.EnvGuardMode, "enforce")
	svc.WithGuardMode(provenance.GuardMode)

	// T6b: Enforce mode blocks automated write -> disk unchanged, staged row created (pending).
	blockedReq := provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, "", "dreaming.md",
		assistantwire.ProvenanceSourceAutomatedRetro, "auto-blocked-v4",
	).WithAuthor("memory_dream").WithReason("nightly retro")
	dec2, err := provenance.GuardAutomatedWrite(t.Context(), pStore, blockedReq, h.Logf)
	if err != nil || dec2.Allowed() || dec2.Staged().StageID == "" || dec2.Staged().Status != assistantwire.ProvenanceStagePending {
		t.Fatalf("enforce guard: dec=%+v err=%v", dec2, err)
	}
	if h.memoryFiles["dreaming.md"] != "owner-pref-v3" {
		t.Fatalf("enforce mode must never modify disk: got %q", h.memoryFiles["dreaming.md"])
	}

	// GET /staged omits proposed_content (summary projection).
	listStagedRec := doHTTP(h.mux, http.MethodGet, "/api/v1/assistant/provenance/staged?status=pending", "full", nil)
	if listStagedRec.Code != http.StatusOK {
		t.Fatalf("list staged status=%d body=%s", listStagedRec.Code, listStagedRec.Body.String())
	}
	var stagedListResp assistantwire.ProvenanceStagedListResponse
	if err := json.Unmarshal(listStagedRec.Body.Bytes(), &stagedListResp); err != nil || len(stagedListResp.Items) != 1 || stagedListResp.Items[0].ProposedContent != "" {
		t.Fatalf("staged list must omit proposed_content: %+v err=%v", stagedListResp, err)
	}

	// Reject staged write -> disk NEVER modified, status becomes rejected, second decision returns 409.
	rejRec := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/staged/"+string(dec2.Staged().StageID)+"/reject", "full", nil)
	if rejRec.Code != http.StatusOK {
		t.Fatalf("reject status=%d body=%s", rejRec.Code, rejRec.Body.String())
	}
	if h.memoryFiles["dreaming.md"] != "owner-pref-v3" {
		t.Fatalf("reject must never touch disk: got %q", h.memoryFiles["dreaming.md"])
	}
	dupRec := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/staged/"+string(dec2.Staged().StageID)+"/approve", "full", nil)
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("approve after reject status=%d, want 409", dupRec.Code)
	}

	// Stage another automated write -> approve writes proposed content to disk (plus MEMORY.md link) & appends v4!
	approvedReq := provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, "", "dreaming.md",
		assistantwire.ProvenanceSourceAutomatedRetro, "auto-approved-v4",
	).WithAuthor("memory_dream")
	dec3, err := provenance.GuardAutomatedWrite(t.Context(), pStore, approvedReq, h.Logf)
	if err != nil || dec3.Allowed() {
		t.Fatalf("second enforce guard: dec=%+v err=%v", dec3, err)
	}
	appRec := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/staged/"+string(dec3.Staged().StageID)+"/approve", "full", assistantwire.ProvenanceStageDecisionRequest{DecidedBy: "owner"})
	if appRec.Code != http.StatusOK {
		t.Fatalf("approve status=%d body=%s", appRec.Code, appRec.Body.String())
	}
	if h.memoryFiles["dreaming.md"] != "auto-approved-v4" || !strings.Contains(h.memoryFiles["MEMORY.md"], "(dreaming.md)") {
		t.Fatalf("approve did not apply to disk/index: dreaming=%q index=%q", h.memoryFiles["dreaming.md"], h.memoryFiles["MEMORY.md"])
	}
	var appResp assistantwire.ProvenanceStageDecisionResponse
	if err := json.Unmarshal(appRec.Body.Bytes(), &appResp); err != nil || appResp.Applied == nil || appResp.Applied.Version != 4 || appResp.Staged.Status != assistantwire.ProvenanceStageApproved {
		t.Fatalf("approve resp: %+v err=%v", appResp, err)
	}

	// Non-full roles must get 403 on all 6 provenance routes + PATCH memory.
	for _, tc := range []struct{ method, path string }{
		{http.MethodPatch, "/api/v1/assistant/memory/dreaming.md"},
		{http.MethodGet, "/api/v1/assistant/provenance"},
		{http.MethodGet, "/api/v1/assistant/provenance/staged"},
		{http.MethodGet, "/api/v1/assistant/provenance/" + string(autoReq.ArtifactID()) + "/history"},
		{http.MethodPost, "/api/v1/assistant/provenance/" + string(autoReq.ArtifactID()) + "/rollback"},
		{http.MethodPost, "/api/v1/assistant/provenance/staged/" + string(dec3.Staged().StageID) + "/approve"},
		{http.MethodPost, "/api/v1/assistant/provenance/staged/" + string(dec3.Staged().StageID) + "/reject"},
	} {
		for _, role := range []string{"answer", "extension"} {
			if r := doHTTP(h.mux, tc.method, tc.path, role, nil); r.Code != http.StatusForbidden {
				t.Fatalf("%s %s as %s: status=%d, want 403", tc.method, tc.path, role, r.Code)
			}
		}
	}
}

func TestProvenanceMemoryPatchProtectsInEnforceMode(t *testing.T) {
	platStore, pStore, _ := openRealOrMemStore(t)
	h := newFakeHost(platStore)
	provenance.Serve(h)

	body := "Keep replies brief."
	rec := doHTTP(h.mux, http.MethodPatch, "/api/v1/assistant/memory/dreaming.md", "full", assistantwire.MemoryEdit{
		Revision: "rev-1",
		Body:     &body,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH memory status=%d body=%s", rec.Code, rec.Body.String())
	}
	artID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "", "dreaming.md")
	v1, err := pStore.LatestArtifactProvenanceVersion(t.Context(), artID)
	if err != nil || v1.Version != 1 || v1.Source != assistantwire.ProvenanceSourceOwnerManual || !v1.PinnedOwner || !strings.Contains(v1.ContentText, "Keep replies brief.") {
		t.Fatalf("PATCH did not record owner_manual provenance: v1=%+v err=%v", v1, err)
	}

	// Subsequent automated_retro in enforce mode MUST be blocked and staged!
	t.Setenv(provenance.EnvGuardMode, "enforce")
	dec, err := provenance.GuardAutomatedWrite(t.Context(), pStore, provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, "", "dreaming.md",
		assistantwire.ProvenanceSourceAutomatedRetro, "auto-overwrite",
	), h.Logf)
	if err != nil || dec.Allowed() || dec.Staged().BaseVersion != 1 {
		t.Fatalf("enforce after PATCH: dec=%+v err=%v", dec, err)
	}
}

func TestProvenanceStaleStagedApproveRaceAndWriterLeasePreFence(t *testing.T) {
	platStore, pStore, realDB := openRealOrMemStore(t)
	h := newFakeHost(platStore)
	provenance.Serve(h)

	// Seed v1 (owner_manual) -> stage v2 proposal in enforce mode.
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/guard.md", "full", map[string]string{"content": "owner-v1"}); rec.Code != http.StatusOK {
		t.Fatalf("put v1: %d", rec.Code)
	}
	t.Setenv(provenance.EnvGuardMode, "enforce")
	decStale, err := provenance.GuardAutomatedWrite(t.Context(), pStore, provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, "", "guard.md",
		assistantwire.ProvenanceSourceAutomatedRetro, "auto-based-on-v1",
	), h.Logf)
	if err != nil || decStale.Allowed() {
		t.Fatalf("stage stale proposal: dec=%+v err=%v", decStale, err)
	}

	// Owner edits guard.md to v2 AFTER staging -> approving the stale proposal MUST return 409 WITHOUT touching disk!
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/guard.md", "full", map[string]string{"content": "owner-v2-newer"}); rec.Code != http.StatusOK {
		t.Fatalf("put v2: %d", rec.Code)
	}
	writesBeforeStale := h.memWriteCount.Load()
	staleApprove := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/staged/"+string(decStale.Staged().StageID)+"/approve", "full", nil)
	if staleApprove.Code != http.StatusConflict {
		t.Fatalf("stale staged approve status=%d body=%s, want 409", staleApprove.Code, staleApprove.Body.String())
	}
	if h.memWriteCount.Load() != writesBeforeStale || h.memoryFiles["guard.md"] != "owner-v2-newer" {
		t.Fatalf("stale approve clobbered disk! writes=%d content=%q", h.memWriteCount.Load(), h.memoryFiles["guard.md"])
	}

	// Concurrent approve vs reject race on fresh proposal against v2 (-race clean, zero split state).
	decRace, err := provenance.GuardAutomatedWrite(t.Context(), pStore, provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, "", "guard.md",
		assistantwire.ProvenanceSourceAutomatedRetro, "auto-race-v3",
	), h.Logf)
	if err != nil || decRace.Allowed() {
		t.Fatalf("stage race proposal: dec=%+v err=%v", decRace, err)
	}
	var raceOK, raceConflict atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 6 {
		action := "approve"
		if i%2 == 1 {
			action = "reject"
		}
		wg.Go(func() {
			<-start
			rec := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/staged/"+string(decRace.Staged().StageID)+"/"+action, "full", nil)
			switch rec.Code {
			case http.StatusOK:
				raceOK.Add(1)
			case http.StatusConflict:
				raceConflict.Add(1)
			default:
				t.Errorf("unexpected %s status=%d body=%s", action, rec.Code, rec.Body.String())
			}
		})
	}
	close(start)
	wg.Wait()
	if raceOK.Load() != 1 || raceConflict.Load() != 5 {
		t.Fatalf("approve vs reject race: ok=%d conflict=%d, want 1 and 5", raceOK.Load(), raceConflict.Load())
	}
	finalRace, err := pStore.GetArtifactProvenanceStaged(t.Context(), decRace.Staged().StageID)
	if err != nil {
		t.Fatal(err)
	}
	artID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "", "guard.md")
	latestAfterRace, err := pStore.LatestArtifactProvenanceVersion(t.Context(), artID)
	if err != nil {
		t.Fatal(err)
	}
	if finalRace.Status == assistantwire.ProvenanceStageRejected && (h.memoryFiles["guard.md"] != "owner-v2-newer" || latestAfterRace.Version != 2) {
		t.Fatalf("rejected proposal mutated disk or version: disk=%q latest=%+v", h.memoryFiles["guard.md"], latestAfterRace)
	}
	if finalRace.Status == assistantwire.ProvenanceStageApproved && (h.memoryFiles["guard.md"] != "auto-race-v3" || latestAfterRace.Version != 3) {
		t.Fatalf("approved proposal missing disk or version: disk=%q latest=%+v", h.memoryFiles["guard.md"], latestAfterRace)
	}

	// Pre-write writer-lease fence: stale lease MUST block Rollback AND ApproveStaged with 503 BEFORE any disk write or skill resync!
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/guard.md", "full", map[string]string{"content": "owner-before-fence"}); rec.Code != http.StatusOK {
		t.Fatalf("put before fence: %d", rec.Code)
	}
	decFence, err := provenance.GuardAutomatedWrite(t.Context(), pStore, provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, "", "guard.md",
		assistantwire.ProvenanceSourceAutomatedRetro, "fenced-auto",
	), h.Logf)
	if err != nil || decFence.Allowed() {
		t.Fatalf("stage before fence: dec=%+v err=%v", decFence, err)
	}
	latestPreFence, err := pStore.LatestArtifactProvenanceVersion(t.Context(), artID)
	if err != nil {
		t.Fatal(err)
	}

	if realDB != nil {
		leaseA, err := realDB.AcquireManagerWriterLease(t.Context(), "prov-svc-a", 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := realDB.TakeoverManagerWriterLease(t.Context(), "prov-svc-b", 10*time.Second); err != nil {
			t.Fatal(err)
		}
		realDB.SetWriterLease(leaseA)
		t.Cleanup(func() { realDB.SetWriterLease(nil) })
	} else {
		ms := platStore.(*memProvStore)
		ms.mu.Lock()
		ms.leaseErr = db.ErrWriterLeaseLost
		ms.mu.Unlock()
	}

	writesBeforeFence := h.memWriteCount.Load()
	resyncsBeforeFence := h.resyncCount.Load()
	rbFence := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(artID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: latestPreFence.Version, TargetVersion: 1,
	})
	if rbFence.Code != http.StatusServiceUnavailable {
		t.Fatalf("fenced rollback status=%d body=%s, want 503", rbFence.Code, rbFence.Body.String())
	}
	appFence := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/staged/"+string(decFence.Staged().StageID)+"/approve", "full", nil)
	if appFence.Code != http.StatusServiceUnavailable {
		t.Fatalf("fenced approve status=%d body=%s, want 503", appFence.Code, appFence.Body.String())
	}
	if h.memWriteCount.Load() != writesBeforeFence || h.resyncCount.Load() != resyncsBeforeFence {
		t.Fatalf("fenced manager mutated target before checking writer lease! writes=%d->%d resyncs=%d->%d",
			writesBeforeFence, h.memWriteCount.Load(), resyncsBeforeFence, h.resyncCount.Load())
	}
}

func TestProvenanceRollbackSkillResyncOfflineHonestyAndConcurrency(t *testing.T) {
	platStore, pStore, _ := openRealOrMemStore(t)
	h := newFakeHost(platStore)
	provenance.Serve(h)

	// T7a: Memory file one-click rollback restores exact SHA-256 and appends owner_rollback version.
	memID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "prefs.md")
	v1Body := "line-1: use dark mode\n"
	v2Body := "line-1: auto overwritten\n"
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/prefs.md", "full", map[string]string{"content": v1Body}); rec.Code != http.StatusOK {
		t.Fatalf("put v1: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := provenance.RecordVersion(t.Context(), pStore, provenance.NewWriteRequest(assistantwire.ArtifactKindMemoryFile, "", "prefs.md", assistantwire.ProvenanceSourceAutomatedRetro, v2Body)); err != nil {
		t.Fatal(err)
	}
	h.memoryFiles["prefs.md"] = v2Body

	// T7b: Offline node (ErrOffline, ErrReconnecting, rpc.ErrSuspended, proto.CodeNoMachine) returns 503 machine_offline without writing PG!
	for _, offlineErr := range []error{
		apierr.ErrOffline,
		apierr.ErrReconnecting,
		rpc.ErrSuspended,
		&rpc.Error{Code: proto.CodeNoMachine, Message: "no machine configured"},
	} {
		h.memErr = offlineErr
		offRec := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(memID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
			ExpectedVersion: 2, TargetVersion: 1,
		})
		if offRec.Code != http.StatusServiceUnavailable || !strings.Contains(offRec.Body.String(), assistantwire.CodeMachineOffline) {
			t.Fatalf("offline rollback (%v): status=%d body=%s", offlineErr, offRec.Code, offRec.Body.String())
		}
	}
	h.memErr = nil
	latestAfterOffline, err := pStore.LatestArtifactProvenanceVersion(t.Context(), memID)
	if err != nil || latestAfterOffline.Version != 2 {
		t.Fatalf("offline rollback wrote bogus PG version: latest=%+v err=%v", latestAfterOffline, err)
	}

	// Now online: rollback restores exact file SHA-256 and creates v3 (owner_rollback, pinned_owner=true, restored_from=1).
	rbRec := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(memID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 2, TargetVersion: 1, Note: "restore prefs",
	})
	if rbRec.Code != http.StatusOK {
		t.Fatalf("online rollback: status=%d body=%s", rbRec.Code, rbRec.Body.String())
	}
	if db.ArtifactContentDigest(h.memoryFiles["prefs.md"]) != db.ArtifactContentDigest(v1Body) {
		t.Fatalf("restored disk content mismatch: got %q want %q", h.memoryFiles["prefs.md"], v1Body)
	}
	var rbResp assistantwire.ProvenanceRollbackResponse
	if err := json.Unmarshal(rbRec.Body.Bytes(), &rbResp); err != nil || rbResp.Version.Version != 3 ||
		rbResp.Version.Source != assistantwire.ProvenanceSourceOwnerRollback || !rbResp.Version.PinnedOwner ||
		rbResp.Version.RestoredFromVersion != 1 {
		t.Fatalf("rollback response: %+v err=%v", rbResp, err)
	}

	// Tombstone handling: delete memory file (v4 tombstone ""), roll back from tombstone to v1, and roll back TO tombstone (deletes file).
	if delRec := doHTTP(h.mux, http.MethodDelete, "/api/v1/assistant/memory/prefs.md", "full", nil); delRec.Code != http.StatusOK {
		t.Fatalf("delete prefs.md: %d", delRec.Code)
	}
	if rbFromTomb := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(memID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 4, TargetVersion: 1,
	}); rbFromTomb.Code != http.StatusOK || h.memoryFiles["prefs.md"] != v1Body {
		t.Fatalf("rollback from tombstone: status=%d content=%q", rbFromTomb.Code, h.memoryFiles["prefs.md"])
	}
	if rbToTomb := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(memID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 5, TargetVersion: 4,
	}); rbToTomb.Code != http.StatusOK {
		t.Fatalf("rollback to memory tombstone: status=%d body=%s", rbToTomb.Code, rbToTomb.Body.String())
	}
	if _, exists := h.memoryFiles["prefs.md"]; exists {
		t.Fatalf("rollback to memory tombstone should delete file, got %q", h.memoryFiles["prefs.md"])
	}

	// Shared skill tombstone rollback -> clean 400 Bad Request; normal skill rollback -> restores & resyncs.
	skillID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindSharedSkill, "default", "deploy-helper")
	archV1 := base64.StdEncoding.EncodeToString([]byte("PK-skill-v1"))
	if _, err := provenance.RecordVersion(t.Context(), pStore, provenance.NewWriteRequest(assistantwire.ArtifactKindSharedSkill, "", "deploy-helper", assistantwire.ProvenanceSourceOwnerManual, archV1)); err != nil {
		t.Fatal(err)
	}
	if _, err := provenance.RecordVersion(t.Context(), pStore, provenance.NewWriteRequest(assistantwire.ArtifactKindSharedSkill, "", "deploy-helper", assistantwire.ProvenanceSourceOwnerRollback, "").WithNote("skill_import undo")); err != nil {
		t.Fatal(err)
	}
	if tombSkillRb := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(skillID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 2, TargetVersion: 2,
	}); tombSkillRb.Code != http.StatusBadRequest {
		t.Fatalf("rollback to empty shared_skill tombstone: status=%d body=%s, want 400", tombSkillRb.Code, tombSkillRb.Body.String())
	}
	skillRb := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(skillID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 2, TargetVersion: 1,
	})
	if skillRb.Code != http.StatusOK {
		t.Fatalf("skill rollback from tombstone to v1: status=%d body=%s", skillRb.Code, skillRb.Body.String())
	}
	var skillResp assistantwire.ProvenanceRollbackResponse
	if err := json.Unmarshal(skillRb.Body.Bytes(), &skillResp); err != nil || !skillResp.Resynced || skillResp.Version.Version != 3 || h.resyncCount.Load() != 1 || h.skillArchives["deploy-helper"] != archV1 {
		t.Fatalf("skill rollback result: resp=%+v resync=%d arch=%q err=%v", skillResp, h.resyncCount.Load(), h.skillArchives["deploy-helper"], err)
	}

	// ProjectLesson target restore MUST return 400 without calling MemoryOp!
	lessonID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindProjectLesson, "repo", "lesson-1")
	if _, err := provenance.RecordVersion(t.Context(), pStore, provenance.NewWriteRequest(assistantwire.ArtifactKindProjectLesson, "repo", "lesson-1", assistantwire.ProvenanceSourceOwnerManual, "lesson text")); err != nil {
		t.Fatal(err)
	}
	writesBeforeLesson := h.memWriteCount.Load()
	if lessonRb := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(lessonID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 1, TargetVersion: 1,
	}); lessonRb.Code != http.StatusBadRequest || h.memWriteCount.Load() != writesBeforeLesson {
		t.Fatalf("project_lesson rollback: status=%d writes=%d->%d", lessonRb.Code, writesBeforeLesson, h.memWriteCount.Load())
	}

	// Metadata NUL byte / overlong -> 400; oversized PUT (> 1 MiB) -> 413.
	if badNote := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(memID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 6, TargetVersion: 1, Note: "bad\x00note",
	}); badNote.Code != http.StatusBadRequest {
		t.Fatalf("NUL note status=%d, want 400", badNote.Code)
	}
	if hugePut := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/huge.md", "full", map[string]string{"content": strings.Repeat("x", (1<<20)+64)}); hugePut.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized PUT status=%d, want 413", hugePut.Code)
	}

	// T8: Concurrent rollbacks with identical expected_version -> strictly 1 succeeds (200), others get 409 Conflict (-race clean).
	h2 := newFakeHost(platStore)
	provenance.Serve(h2)
	const racers = 4
	var ok200, conflict409 atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range racers {
		mux := h.mux
		if i%2 == 1 {
			mux = h2.mux
		}
		wg.Go(func() {
			<-start
			rec := doHTTP(mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(memID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
				ExpectedVersion: 6, TargetVersion: 1,
			})
			switch rec.Code {
			case http.StatusOK:
				ok200.Add(1)
			case http.StatusConflict:
				conflict409.Add(1)
			default:
				t.Errorf("unexpected status %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
	close(start)
	wg.Wait()
	if ok200.Load() != 1 || conflict409.Load() != racers-1 {
		t.Fatalf("concurrent rollbacks: ok200=%d conflict409=%d, want 1 and %d", ok200.Load(), conflict409.Load(), racers-1)
	}
}

type fakeResyncer struct{ calls atomic.Int32 }

func (f *fakeResyncer) ResyncAgentSkills(context.Context) { f.calls.Add(1) }

type fakePhysicalInvalidator struct {
	ports.Devices
	mu  sync.Mutex
	ids []string
}

func (f *fakePhysicalInvalidator) InvalidateCapabilityManifest(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids = append(f.ids, id)
}

type fakeLHWritePort struct {
	logicalhistory.WritePort
	layer ports.Devices
}

func (f *fakeLHWritePort) DeviceLayer() ports.Devices { return f.layer }

func TestResyncFleetSkillsThroughLogicalDevicesWrapper(t *testing.T) {
	r := &fakeResyncer{}
	phys := &fakePhysicalInvalidator{}
	wp := &fakeLHWritePort{}
	comp := logicalhistory.New(nil, wp)
	wrapped := logicalhistory.NewLogicalDevices(phys, comp)
	wp.layer = wrapped

	// Passing the wrapped *logicalhistory.LogicalDevices directly misses InvalidateCapabilityManifest!
	provenance.ResyncFleetSkills(t.Context(), r, wrapped, []assistantwire.Device{{ID: "m1"}, {ID: "m2"}})
	if len(phys.ids) != 0 {
		t.Fatalf("wrapped LogicalDevices unexpectedly promoted InvalidateCapabilityManifest: %v", phys.ids)
	}

	// Passing comp.PhysicalDevices() (as wired in assistant/profile.go) invokes InvalidateCapabilityManifest on all machines!
	provenance.ResyncFleetSkills(t.Context(), r, comp.PhysicalDevices(), []assistantwire.Device{{ID: "m1"}, {ID: "m2"}})
	if r.calls.Load() != 2 || !slices.Equal(phys.ids, []string{"m1", "m2"}) {
		t.Fatalf("ResyncFleetSkills(PhysicalDevices()): resync=%d invalidated=%v", r.calls.Load(), phys.ids)
	}
}

// Keep errors import used when compiling with build variations.
var _ = errors.New
