package provenance_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
	if in.LineageID != "" {
		for _, existing := range m.staged {
			if existing.ArtifactID == in.ArtifactID && existing.Status == assistantwire.ProvenanceStagePending &&
				existing.LineageID == in.LineageID && existing.BaseVersion == in.BaseVersion {
				return existing, nil
			}
		}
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

type purgeReceiptMode int

const (
	// purgeReceiptNone leaves the delete call without a verified receipt, like a legacy node that only deletes
	// its live file; the artifact purge stays unfinished.
	purgeReceiptNone purgeReceiptMode = iota
	// purgeReceiptValid answers the purge delete with a verified receipt matching the request's purge id and epoch.
	purgeReceiptValid
)

type fakeHost struct {
	platform.Base
	mux               *http.ServeMux
	store             platform.Store
	mu                sync.Mutex
	logs              []string
	activeMachine     string
	machineCwds       map[string]string
	offlineMachines   map[string]bool
	memoryFiles       map[string]string
	memoryByMachine   map[string]map[string]string
	memoryOps         []string
	skillArchives     map[string]string
	skillByMachine    map[string]map[string]string
	rulebooks         map[string]string
	offline           bool
	memErr            error
	memWriteCount     atomic.Int32
	resyncCount       atomic.Int32
	onWriteHook       func()
	onSkillHook       func()
	rejectDeleteIndex bool
	purgeReceipt      purgeReceiptMode
}

func newFakeHost(store platform.Store) *fakeHost {
	return &fakeHost{
		mux:             http.NewServeMux(),
		store:           store,
		memoryFiles:     map[string]string{},
		memoryByMachine: map[string]map[string]string{},
		skillArchives:   map[string]string{},
		skillByMachine:  map[string]map[string]string{},
		rulebooks:       map[string]string{},
	}
}

func (h *fakeHost) Handle(pattern string, fn http.HandlerFunc) { h.mux.HandleFunc(pattern, fn) }
func (h *fakeHost) Store() platform.Store                      { return h.store }
func (h *fakeHost) Logf(format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, fmt.Sprintf(format, args...))
}

func (h *fakeHost) ResolveMemoryTarget(_ context.Context, machine, space string) (string, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	target := strings.TrimSpace(machine)
	if target == "" {
		target = h.activeMachine
	}
	if target == "" {
		return "", "", nil
	}
	if h.offlineMachines[target] {
		return "", "", assistantwire.ErrNoDevice
	}
	if h.machineCwds != nil {
		if space != "" {
			if cwd, ok := h.machineCwds[target+":"+space]; ok {
				return target, cwd, nil
			}
		}
		cwd, ok := h.machineCwds[target]
		if !ok {
			return "", "", assistantwire.ErrNoDevice
		}
		return target, cwd, nil
	}
	return target, "", nil
}

func (h *fakeHost) memoryBucketLocked(machine string) map[string]string {
	if machine == "" {
		return h.memoryFiles
	}
	b := h.memoryByMachine[machine]
	if b == nil {
		b = map[string]string{}
		h.memoryByMachine[machine] = b
	}
	return b
}

func (h *fakeHost) MemoryOp(_ context.Context, op map[string]any, out any) error {
	h.mu.Lock()
	hook := h.onWriteHook
	offline := h.offline
	memErr := h.memErr
	machine, _ := op["machine_id"].(string)
	if machine == "" {
		machine = h.activeMachine
	}
	machineOffline := machine != "" && h.offlineMachines[machine]
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	if memErr != nil {
		return memErr
	}
	if offline || machineOffline {
		return apierr.ErrOffline
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	name, _ := op["name"].(string)
	opName, _ := op["op"].(string)
	h.memoryOps = append(h.memoryOps, opName+":"+machine+":"+name)
	files := h.memoryBucketLocked(machine)
	switch opName {
	case "write":
		h.memWriteCount.Add(1)
		content, _ := op["content"].(string)
		files[name] = content
		if machine == "" || machine == h.activeMachine {
			h.memoryFiles[name] = content
		}
	case "edit":
		h.memWriteCount.Add(1)
		edit, _ := op["edit"].(assistantwire.MemoryEdit)
		body := ""
		if edit.Body != nil {
			body = *edit.Body
		}
		updated := "---\ntitle: Edited\n---\n\n" + body + "\n"
		files[name] = updated
		if machine == "" || machine == h.activeMachine {
			h.memoryFiles[name] = updated
		}
		if out != nil {
			raw, _ := json.Marshal(map[string]any{"name": name, "card": map[string]any{"body": body, "revision": "rev-2"}})
			_ = json.Unmarshal(raw, out)
		}
	case "list":
		names, _ := op["names"].([]string)
		var listed []map[string]any
		for _, n := range names {
			if c, ok := files[n]; ok {
				listed = append(listed, map[string]any{"name": n, "content": c})
			}
		}
		if out != nil {
			raw, _ := json.Marshal(map[string]any{"files": listed})
			_ = json.Unmarshal(raw, out)
		}
	case "delete":
		if h.rejectDeleteIndex && name == "MEMORY.md" {
			return errors.New("bad memory file name")
		}
		h.memWriteCount.Add(1)
		delete(files, name)
		if machine == "" || machine == h.activeMachine {
			delete(h.memoryFiles, name)
		}
		if out != nil {
			if id := fmt.Sprint(op["purge_id"]); id != "" && id != "<nil>" {
				receipt := map[string]any{"verified": h.purgeReceipt == purgeReceiptValid}
				if h.purgeReceipt == purgeReceiptValid {
					receipt["purge_id"] = id
					receipt["policy_epoch"] = op["policy_epoch"]
				}
				if raw, err := json.Marshal(receipt); err == nil {
					_ = json.Unmarshal(raw, out)
				}
			}
		}
	}
	return nil
}

func (h *fakeHost) RestoreSkill(_ context.Context, machine wireids.MachineID, _, name, content string) error {
	h.mu.Lock()
	hook := h.onSkillHook
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.memErr != nil {
		return h.memErr
	}
	m := string(machine)
	if h.offline || (m != "" && h.offlineMachines[m]) {
		return apierr.ErrOffline
	}
	if m != "" {
		if h.skillByMachine[m] == nil {
			h.skillByMachine[m] = map[string]string{}
		}
		h.skillByMachine[m][name] = content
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
	platStore, pStore, realDB := openRealOrMemStore(t)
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

	// Deletion semantics depend on the store capability. The in-memory store keeps the reversible delete-tombstone
	// chain; PostgreSQL erases recoverable history and the purge fence blocks rollback even at the correct version.
	if realDB == nil {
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
	} else {
		h.mu.Lock()
		h.purgeReceipt = purgeReceiptNone
		h.mu.Unlock()
		delRec := doHTTP(h.mux, http.MethodDelete, "/api/v1/assistant/memory/prefs.md", "full", nil)
		if delRec.Code != http.StatusOK {
			t.Fatalf("forget prefs.md: %d %s", delRec.Code, delRec.Body.String())
		}
		var delResp struct {
			PurgeID    assistantwire.PurgeID    `json:"purge_id"`
			PurgePhase assistantwire.PurgePhase `json:"purge_phase"`
		}
		if err := json.Unmarshal(delRec.Body.Bytes(), &delResp); err != nil || delResp.PurgeID == "" {
			t.Fatalf("forget response missing purge id: %s err=%v", delRec.Body.String(), err)
		}
		assertErasedForgottenHistory(t, realDB, memID, 3)
		assertRollbackBlockedByPurge(t, pStore, h, memID, 4, 1, "old expected version after forget")
		assertRollbackBlockedByPurge(t, pStore, h, memID, 3, 1, "correct expected version after forget")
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

	// Metadata NUL byte -> 400 on a live, unforgotten file; oversized PUT (> 1 MiB) -> 413.
	noteID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "notes.md")
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/notes.md", "full", map[string]string{"content": "note-v1"}); rec.Code != http.StatusOK {
		t.Fatalf("put notes.md for note validation: %d %s", rec.Code, rec.Body.String())
	}
	if badNote := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(noteID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 1, TargetVersion: 1, Note: "bad\x00note",
	}); badNote.Code != http.StatusBadRequest {
		t.Fatalf("NUL note status=%d, want 400", badNote.Code)
	}
	if hugePut := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/huge.md", "full", map[string]string{"content": strings.Repeat("x", (1<<20)+64)}); hugePut.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized PUT status=%d, want 413", hugePut.Code)
	}

	// T8: Concurrent rollbacks on an independent, never-forgotten file with identical expected_version ->
	// strictly 1 succeeds (200), others get 409 Conflict (-race clean).
	raceID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "race.md")
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/race.md", "full", map[string]string{"content": "race-v1"}); rec.Code != http.StatusOK {
		t.Fatalf("put race.md v1: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/race.md", "full", map[string]string{"content": "race-v2"}); rec.Code != http.StatusOK {
		t.Fatalf("put race.md v2: %d %s", rec.Code, rec.Body.String())
	}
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
			rec := doHTTP(mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(raceID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
				ExpectedVersion: 2, TargetVersion: 1,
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
	logicalhistory.DeviceServices
	layer ports.Devices
}

func (f *fakeLHWritePort) DeviceLayer() ports.Devices { return f.layer }

func TestResyncFleetSkillsThroughLogicalDevicesWrapper(t *testing.T) {
	r := &fakeResyncer{}
	phys := &fakePhysicalInvalidator{}
	wp := &fakeLHWritePort{}
	comp := logicalhistory.New(nil, logicalhistory.WithDeviceServices(wp))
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

func TestProvenanceMachineIsolationAndTargetedRollback(t *testing.T) {
	platStore, pStore, _ := openRealOrMemStore(t)
	h := newFakeHost(platStore)
	h.activeMachine = "machine-A"
	h.machineCwds = map[string]string{
		"machine-A": "/Users/a/.persona/assistant",
		"machine-B": "/Users/b/.persona/assistant",
	}
	h.offlineMachines = map[string]bool{}
	provenance.Serve(h)

	// Write MEMORY.md v1 and v2 on machine-A.
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/MEMORY.md", "full", map[string]string{"content": "A-v1"}); rec.Code != http.StatusOK {
		t.Fatalf("put A v1: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/MEMORY.md", "full", map[string]string{"content": "A-v2"}); rec.Code != http.StatusOK {
		t.Fatalf("put A v2: %d %s", rec.Code, rec.Body.String())
	}

	// Switch assistant to machine-B and write MEMORY.md v1 on machine-B.
	h.mu.Lock()
	h.activeMachine = "machine-B"
	h.mu.Unlock()
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/MEMORY.md", "full", map[string]string{"content": "B-v1"}); rec.Code != http.StatusOK {
		t.Fatalf("put B v1: %d %s", rec.Code, rec.Body.String())
	}

	scopeA := assistantwire.MachineArtifactScope("machine-A", "/Users/a/.persona/assistant", "")
	scopeB := assistantwire.MachineArtifactScope("machine-B", "/Users/b/.persona/assistant", "")
	idA := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, scopeA, "MEMORY.md")
	idB := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, scopeB, "MEMORY.md")
	if idA == idB {
		t.Fatalf("machine-A and machine-B collided on artifact_id %s", idA)
	}
	vA, err := pStore.LatestArtifactProvenanceVersion(t.Context(), idA)
	if err != nil || vA.Version != 2 || vA.MachineID != "machine-A" {
		t.Fatalf("machine-A latest = %+v err=%v", vA, err)
	}
	vB, err := pStore.LatestArtifactProvenanceVersion(t.Context(), idB)
	if err != nil || vB.Version != 1 || vB.MachineID != "machine-B" {
		t.Fatalf("machine-B latest = %+v err=%v", vB, err)
	}

	// Rollback machine-A artifact while active machine is machine-B -> MUST target machine-A, NEVER clobber machine-B!
	rbRec := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(idA)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 2, TargetVersion: 1,
	})
	if rbRec.Code != http.StatusOK {
		t.Fatalf("rollback machine-A while on machine-B: %d %s", rbRec.Code, rbRec.Body.String())
	}
	if h.memoryByMachine["machine-A"]["MEMORY.md"] != "A-v1" {
		t.Fatalf("machine-A not restored: got %q", h.memoryByMachine["machine-A"]["MEMORY.md"])
	}
	if h.memoryByMachine["machine-B"]["MEMORY.md"] != "B-v1" {
		t.Fatalf("rollback of machine-A clobbered machine-B! got %q", h.memoryByMachine["machine-B"]["MEMORY.md"])
	}

	// If machine-A is offline while assistant is on machine-B -> returns 503 machine_offline and NEVER touches machine-B!
	h.mu.Lock()
	h.offlineMachines["machine-A"] = true
	h.mu.Unlock()
	offRec := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(idA)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 3, TargetVersion: 2,
	})
	if offRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("offline machine-A rollback status=%d body=%s, want 503", offRec.Code, offRec.Body.String())
	}
	if h.memoryByMachine["machine-B"]["MEMORY.md"] != "B-v1" {
		t.Fatalf("offline machine-A rollback clobbered machine-B: %q", h.memoryByMachine["machine-B"]["MEMORY.md"])
	}

	// If machine-A's cwd changed so scope no longer matches -> returns 409 Conflict!
	h.mu.Lock()
	h.offlineMachines["machine-A"] = false
	h.machineCwds["machine-A"] = "/Users/a/.persona/relocated"
	h.mu.Unlock()
	cwdRec := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(idA)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 3, TargetVersion: 2,
	})
	if cwdRec.Code != http.StatusConflict {
		t.Fatalf("changed cwd rollback status=%d body=%s, want 409", cwdRec.Code, cwdRec.Body.String())
	}

	// Legal user track slug literally named "default" preserves ",space=default" and rolls back cleanly (never 409)!
	h.mu.Lock()
	h.activeMachine = "machine-A"
	h.machineCwds["machine-A:default"] = "/Users/a/.persona/track-default"
	h.mu.Unlock()
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/notes.md?space=default", "full", map[string]string{"content": "track-default-v1"}); rec.Code != http.StatusOK {
		t.Fatalf("put space=default v1: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/notes.md?space=default", "full", map[string]string{"content": "track-default-v2"}); rec.Code != http.StatusOK {
		t.Fatalf("put space=default v2: %d %s", rec.Code, rec.Body.String())
	}
	defTrackScope := assistantwire.MachineArtifactScope("machine-A", "/Users/a/.persona/track-default", "default")
	defTrackID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, defTrackScope, "notes.md")
	rbDefTrack := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(defTrackID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 2, TargetVersion: 1,
	})
	if rbDefTrack.Code != http.StatusOK {
		t.Fatalf("rollback space=default status=%d body=%s, want 200", rbDefTrack.Code, rbDefTrack.Body.String())
	}
	if h.memoryByMachine["machine-A"]["notes.md"] != "track-default-v1" {
		t.Fatalf("space=default rollback content=%q, want track-default-v1", h.memoryByMachine["machine-A"]["notes.md"])
	}
}

func TestProvenanceConcurrentSerializationAndCASCompensation(t *testing.T) {
	platStore, pStore, _ := openRealOrMemStore(t)
	h := newFakeHost(platStore)
	svc := provenance.Serve(h)

	// (a) Layer 1: concurrent Rollback vs RecordVersion / GuardAutomatedWrite serialize cleanly (-race clean).
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/serial.md", "full", map[string]string{"content": "v1"}); rec.Code != http.StatusOK {
		t.Fatalf("put v1: %d", rec.Code)
	}
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/serial.md", "full", map[string]string{"content": "v2"}); rec.Code != http.StatusOK {
		t.Fatalf("put v2: %d", rec.Code)
	}
	serialID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "serial.md")
	t.Setenv(provenance.EnvGuardMode, "observe")

	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		_, _ = svc.Rollback(t.Context(), serialID, assistantwire.ProvenanceRollbackRequest{
			ExpectedVersion: 2, TargetVersion: 1,
		})
	})
	wg.Go(func() {
		<-start
		req := provenance.NewWriteRequest(
			assistantwire.ArtifactKindMemoryFile, "default", "serial.md",
			assistantwire.ProvenanceSourceAutomatedRetro, "auto-concurrent",
		)
		_, _ = provenance.GuardAutomatedWrite(t.Context(), pStore, req, h.Logf)
		_, _ = provenance.RecordVersion(t.Context(), pStore, req)
	})
	wg.Go(func() {
		<-start
		_ = doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/serial.md", "full", map[string]string{"content": "owner-concurrent"})
	})
	close(start)
	wg.Wait()

	// (b) Layer 2: Fault-injection advancing DB version right inside applyTarget proves Rollback compensates live state back to latest!
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/comp.md", "full", map[string]string{"content": "comp-v1"}); rec.Code != http.StatusOK {
		t.Fatalf("put comp v1: %d", rec.Code)
	}
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/comp.md", "full", map[string]string{"content": "comp-v2"}); rec.Code != http.StatusOK {
		t.Fatalf("put comp v2: %d", rec.Code)
	}
	compID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "comp.md")

	var injected atomic.Bool
	h.mu.Lock()
	h.onWriteHook = func() {
		if injected.CompareAndSwap(false, true) {
			// Simulate external process advancing DB version to v3 right during applyTarget!
			_, _ = pStore.AppendArtifactProvenanceVersion(context.Background(), db.ArtifactProvenanceAppend{
				ArtifactID:   compID,
				ArtifactKind: assistantwire.ArtifactKindMemoryFile,
				Scope:        "default",
				Name:         "comp.md",
				Source:       assistantwire.ProvenanceSourceOwnerManual,
				ContentText:  "external-v3",
			})
		}
	}
	h.mu.Unlock()

	rbComp := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(compID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 2, TargetVersion: 1,
	})
	h.mu.Lock()
	h.onWriteHook = nil
	diskAfterRbComp := h.memoryFiles["comp.md"]
	h.mu.Unlock()
	if rbComp.Code != http.StatusConflict {
		t.Fatalf("fault-injected rollback status=%d body=%s, want 409", rbComp.Code, rbComp.Body.String())
	}
	if diskAfterRbComp != "external-v3" {
		t.Fatalf("Rollback compensation MUST restore winning committed v3 (not stale v2)! got %q, want %q", diskAfterRbComp, "external-v3")
	}

	// Same Layer 2 compensation test for ApproveStaged on shared_skill (restoring winning external v2 + ResyncSkills)!
	t.Setenv(provenance.EnvGuardMode, "enforce")
	skillID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindSharedSkill, "default", "comp-skill")
	archV1 := base64.StdEncoding.EncodeToString([]byte("PK-comp-v1"))
	archExternalV2 := base64.StdEncoding.EncodeToString([]byte("PK-external-v2"))
	archProposed := base64.StdEncoding.EncodeToString([]byte("PK-comp-proposed"))
	if _, err := provenance.RecordVersion(t.Context(), pStore, provenance.NewWriteRequest(
		assistantwire.ArtifactKindSharedSkill, "default", "comp-skill",
		assistantwire.ProvenanceSourceOwnerManual, archV1,
	)); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.skillArchives["comp-skill"] = archV1
	h.mu.Unlock()
	decStage, err := provenance.GuardAutomatedWrite(t.Context(), pStore, provenance.NewWriteRequest(
		assistantwire.ArtifactKindSharedSkill, "default", "comp-skill",
		assistantwire.ProvenanceSourceSkillSync, archProposed,
	), h.Logf)
	if err != nil || decStage.Allowed() {
		t.Fatalf("stage comp-skill: dec=%+v err=%v", decStage, err)
	}

	var skillInjected atomic.Bool
	resyncsBefore := h.resyncCount.Load()
	h.mu.Lock()
	h.onSkillHook = func() {
		if skillInjected.CompareAndSwap(false, true) {
			_, _ = pStore.AppendArtifactProvenanceVersion(context.Background(), db.ArtifactProvenanceAppend{
				ArtifactID:   skillID,
				ArtifactKind: assistantwire.ArtifactKindSharedSkill,
				Scope:        "default",
				Name:         "comp-skill",
				Source:       assistantwire.ProvenanceSourceOwnerManual,
				ContentText:  archExternalV2,
			})
		}
	}
	h.mu.Unlock()
	appComp := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/staged/"+string(decStage.Staged().StageID)+"/approve", "full", nil)
	h.mu.Lock()
	h.onSkillHook = nil
	skillAfterComp := h.skillArchives["comp-skill"]
	h.mu.Unlock()
	if appComp.Code != http.StatusConflict {
		t.Fatalf("fault-injected approve status=%d body=%s, want 409", appComp.Code, appComp.Body.String())
	}
	if skillAfterComp != archExternalV2 {
		t.Fatalf("ApproveStaged compensation MUST restore winning external v2! got %q want %q", skillAfterComp, archExternalV2)
	}
	if h.resyncCount.Load() != resyncsBefore+1 {
		t.Fatalf("ApproveStaged skill compensation must call ResyncSkills: before=%d after=%d", resyncsBefore, h.resyncCount.Load())
	}

	// When RejectStaged wins mid-apply (no new version committed), compensation restores latest committed v2!
	decRejectRace, err := provenance.GuardAutomatedWrite(t.Context(), pStore, provenance.NewWriteRequest(
		assistantwire.ArtifactKindSharedSkill, "default", "comp-skill",
		assistantwire.ProvenanceSourceSkillSync, archProposed,
	), h.Logf)
	if err != nil || decRejectRace.Allowed() {
		t.Fatalf("stage reject-race skill: dec=%+v err=%v", decRejectRace, err)
	}
	var rejectInjected atomic.Bool
	h.mu.Lock()
	h.onSkillHook = func() {
		if rejectInjected.CompareAndSwap(false, true) {
			_, _ = pStore.DecideArtifactProvenanceStaged(context.Background(), decRejectRace.Staged().StageID,
				assistantwire.ProvenanceStagePending, assistantwire.ProvenanceStageRejected, "other-manager")
		}
	}
	h.mu.Unlock()
	appRej := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/staged/"+string(decRejectRace.Staged().StageID)+"/approve", "full", nil)
	h.mu.Lock()
	h.onSkillHook = nil
	skillAfterRejComp := h.skillArchives["comp-skill"]
	h.mu.Unlock()
	if appRej.Code != http.StatusConflict || skillAfterRejComp != archExternalV2 {
		t.Fatalf("ApproveStaged after external RejectStaged: status=%d skill=%q want 409 & %q", appRej.Code, skillAfterRejComp, archExternalV2)
	}
}

type dynamicNonComparableStore struct {
	provenance.Store
	meta any
}

func TestProvenanceStoreOfTypedNilAndNonComparableWrapper(t *testing.T) {
	var typedNil *memProvStore
	if got, ok := provenance.StoreOf(typedNil); ok || got != nil {
		t.Fatalf("StoreOf(typedNil) = (%v, %v), want (nil, false)", got, ok)
	}
	// Value-struct wrapper whose any field holds a non-comparable []byte must NEVER panic in LockArtifact!
	wrapped := dynamicNonComparableStore{
		Store: newMemProvStore(t),
		meta:  []byte("non-comparable-runtime-value"),
	}
	if err := provenance.WithArtifactLock(wrapped, "memory_file:default:safe.md", func() error { return nil }); err != nil {
		t.Fatalf("WithArtifactLock on dynamicNonComparableStore: %v", err)
	}
}

func TestProvenanceEmptyMemoryFileVsDeletionTombstone(t *testing.T) {
	platStore, pStore, realDB := openRealOrMemStore(t)
	h := newFakeHost(platStore)
	h.rejectDeleteIndex = true // matches node/memory.go: deleting MEMORY.md is forbidden!
	provenance.Serve(h)

	// (a) 0-byte PUT on MEMORY.md (v1) -> non-empty PUT (v2) -> rollback to v1 MUST call op:"write" (content:""), NOT op:"delete"!
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/MEMORY.md", "full", map[string]string{"content": ""}); rec.Code != http.StatusOK {
		t.Fatalf("put empty MEMORY.md: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/MEMORY.md", "full", map[string]string{"content": "index-v2"}); rec.Code != http.StatusOK {
		t.Fatalf("put v2 MEMORY.md: %d %s", rec.Code, rec.Body.String())
	}
	memIndexID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "MEMORY.md")
	h.mu.Lock()
	h.memoryOps = nil
	h.mu.Unlock()
	rbEmptyIdx := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(memIndexID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 2, TargetVersion: 1,
	})
	if rbEmptyIdx.Code != http.StatusOK {
		t.Fatalf("rollback MEMORY.md to 0-byte PUT failed: status=%d body=%s", rbEmptyIdx.Code, rbEmptyIdx.Body.String())
	}
	h.mu.Lock()
	idxContent, idxExists := h.memoryFiles["MEMORY.md"]
	idxOps := slices.Clone(h.memoryOps)
	h.mu.Unlock()
	if !idxExists || idxContent != "" || !slices.Equal(idxOps, []string{"write::MEMORY.md"}) {
		t.Fatalf("0-byte MEMORY.md rollback must write empty file, not delete: exists=%v content=%q ops=%v", idxExists, idxContent, idxOps)
	}

	// Same for notes.md: 0-byte PUT (v1) -> non-empty PUT (v2) -> rollback to v1 keeps 0-byte file on disk!
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/notes.md", "full", map[string]string{"content": ""}); rec.Code != http.StatusOK {
		t.Fatalf("put empty notes.md: %d", rec.Code)
	}
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/notes.md", "full", map[string]string{"content": "notes-v2"}); rec.Code != http.StatusOK {
		t.Fatalf("put v2 notes.md: %d", rec.Code)
	}
	notesID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "notes.md")
	h.mu.Lock()
	h.memoryOps = nil
	h.mu.Unlock()
	if rec := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(notesID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 2, TargetVersion: 1,
	}); rec.Code != http.StatusOK {
		t.Fatalf("rollback notes.md to 0-byte PUT: %d %s", rec.Code, rec.Body.String())
	}
	h.mu.Lock()
	notesContent, notesExists := h.memoryFiles["notes.md"]
	notesOps := slices.Clone(h.memoryOps)
	h.mu.Unlock()
	if !notesExists || notesContent != "" || !slices.Equal(notesOps, []string{"write::notes.md"}) {
		t.Fatalf("0-byte notes.md rollback must write empty file, not delete: exists=%v content=%q ops=%v", notesExists, notesContent, notesOps)
	}

	// Spoofing DeleteTombstoneNote on a non-tombstone rollback MUST be rejected with 400!
	if spoof := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(notesID)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 3, TargetVersion: 1, Note: provenance.DeleteTombstoneNote,
	}); spoof.Code != http.StatusBadRequest {
		t.Fatalf("spoofed tombstone note status=%d, want 400", spoof.Code)
	}

	// The reversible delete-tombstone chain is a memory-store behaviour: an explicit DELETE appends an empty
	// tombstone version that rollback can restore from and roll back to again. The PostgreSQL store instead erases
	// recoverable history, so the same chain is asserted separately against an explicit in-memory fixture.
	testReversibleDeleteTombstoneChain(t)

	if realDB == nil {
		return
	}
	testPostgresForgetErasesHistoryAndBlocksRollback(t, h, platStore, pStore, realDB, notesID)
}

// testReversibleDeleteTombstoneChain keeps the legacy reversible deletion semantics on the in-memory store:
// DELETE writes a tombstone (v4), rollback restores v2 (v5), rollback to the tombstone deletes again (v6), and
// rolling back to the rollback tombstone (v8) deletes once more. This fixture proves nothing about PostgreSQL
// forgetting; that is covered by testPostgresForgetErasesHistoryAndBlocksRollback.
func testReversibleDeleteTombstoneChain(t *testing.T) {
	t.Helper()
	st := newMemProvStore(t)
	h := newFakeHost(st)
	provenance.Serve(h)
	id := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "notes.md")

	seed := []string{"", "notes-v2"}
	for i, content := range seed {
		rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/notes.md", "full", map[string]string{"content": content})
		if rec.Code != http.StatusOK {
			t.Fatalf("seed put %d: %d %s", i+1, rec.Code, rec.Body.String())
		}
	}
	// Roll the empty v1 back so the tombstone chain starts from the same three versions as the shared fixture.
	if rec := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(id)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 2, TargetVersion: 1,
	}); rec.Code != http.StatusOK {
		t.Fatalf("seed empty-file rollback: %d %s", rec.Code, rec.Body.String())
	}

	if delRec := doHTTP(h.mux, http.MethodDelete, "/api/v1/assistant/memory/notes.md", "full", nil); delRec.Code != http.StatusOK {
		t.Fatalf("delete notes.md: %d %s", delRec.Code, delRec.Body.String())
	}
	if rbRestore := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(id)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 4, TargetVersion: 2,
	}); rbRestore.Code != http.StatusOK || h.memoryFiles["notes.md"] != "notes-v2" {
		t.Fatalf("rollback from tombstone to v2: status=%d content=%q", rbRestore.Code, h.memoryFiles["notes.md"])
	}
	h.mu.Lock()
	h.memoryOps = nil
	h.mu.Unlock()
	if rbToTomb := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(id)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 5, TargetVersion: 4, Note: "re-delete",
	}); rbToTomb.Code != http.StatusOK {
		t.Fatalf("rollback to tombstone: status=%d body=%s", rbToTomb.Code, rbToTomb.Body.String())
	}
	h.mu.Lock()
	_, existsAfterTomb := h.memoryFiles["notes.md"]
	tombOps := slices.Clone(h.memoryOps)
	h.mu.Unlock()
	if existsAfterTomb || !slices.Equal(tombOps, []string{"delete::notes.md"}) {
		t.Fatalf("rollback to tombstone must execute op:delete: exists=%v ops=%v", existsAfterTomb, tombOps)
	}

	// Rolling back to v6 (a rollback-of-tombstone) after restoring v2 MUST STILL execute op:delete!
	if rbAgain := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(id)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 6, TargetVersion: 2,
	}); rbAgain.Code != http.StatusOK {
		t.Fatalf("restore v2 before v6 check: %d %s", rbAgain.Code, rbAgain.Body.String())
	}
	h.mu.Lock()
	h.memoryOps = nil
	h.mu.Unlock()
	if rbToV6 := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(id)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 7, TargetVersion: 6,
	}); rbToV6.Code != http.StatusOK {
		t.Fatalf("rollback to v6 tombstone: %d %s", rbToV6.Code, rbToV6.Body.String())
	}
	if _, exists := h.memoryFiles["notes.md"]; exists {
		t.Fatal("rollback to rollback-tombstone v6 must still delete file")
	}
}

// testPostgresForgetErasesHistoryAndBlocksRollback proves the real PostgreSQL forgetting semantics: DELETE
// returns a purge id and phase, every pre-delete content version and staged proposal is erased, the retained latest
// version is an emptied tombstone, and rollback is refused both with the old expected version and with the correct
// one — the latter proving the purge guard (not a version conflict) blocks restoration. The device receipt state
// independently decides whether the purge completes; neither state restores history.
func testPostgresForgetErasesHistoryAndBlocksRollback(t *testing.T, h *fakeHost, platStore platform.Store, pStore provenance.Store, realDB *db.DB, id assistantwire.ProvenanceArtifactID) {
	t.Helper()
	ctx := t.Context()
	purgeStore := memorypurge.StoreOf(platStore)
	if purgeStore == nil {
		t.Fatal("postgres store must implement the purge ledger Store")
	}

	// A pending staged proposal for the forgotten file must be erased too.
	if _, err := realDB.CreateArtifactProvenanceStaged(ctx, db.ArtifactProvenanceStageCreate{
		ArtifactID:      id,
		ArtifactKind:    assistantwire.ArtifactKindMemoryFile,
		Scope:           "default",
		Name:            "notes.md",
		Source:          assistantwire.ProvenanceSourceAutomatedRetro,
		BaseVersion:     3,
		ProposedContent: "staged note that must not survive forgetting",
		Author:          "automated_retro",
	}); err != nil {
		t.Fatalf("create staged proposal: %v", err)
	}

	// No valid device receipt: the live file is deleted but the purge stays fenced/unfinished.
	h.mu.Lock()
	h.purgeReceipt = purgeReceiptNone
	h.memoryOps = nil
	h.mu.Unlock()
	delRec := doHTTP(h.mux, http.MethodDelete, "/api/v1/assistant/memory/notes.md", "full", nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete notes.md (no receipt): %d %s", delRec.Code, delRec.Body.String())
	}
	var delResp struct {
		OK         bool                     `json:"ok"`
		PurgeID    assistantwire.PurgeID    `json:"purge_id"`
		PurgePhase assistantwire.PurgePhase `json:"purge_phase"`
	}
	if err := json.Unmarshal(delRec.Body.Bytes(), &delResp); err != nil || !delResp.OK || delResp.PurgeID == "" {
		t.Fatalf("delete response missing purge id: %s err=%v", delRec.Body.String(), err)
	}
	if delResp.PurgePhase != assistantwire.PurgeFenced {
		t.Fatalf("purge phase without receipt = %q, want %q", delResp.PurgePhase, assistantwire.PurgeFenced)
	}
	ledger, err := memorypurge.Load(ctx, purgeStore)
	if err != nil {
		t.Fatalf("load purge ledger: %v", err)
	}
	if intent, ok := ledger.Intents[delResp.PurgeID]; !ok || intent.ArtifactDone {
		t.Fatalf("artifact purge must stay unfinished without a verified receipt: %+v ok=%v", intent, ok)
	}
	if _, exists := h.memoryFiles["notes.md"]; exists {
		t.Fatal("live file must be deleted even without a verified receipt")
	}

	assertErasedForgottenHistory(t, realDB, id, 3)
	assertRollbackBlockedByPurge(t, pStore, h, id, 4, 3, "old expected version")
	assertRollbackBlockedByPurge(t, pStore, h, id, 3, 2, "correct expected version")

	// A second file with a verified matching receipt completes the purge.
	doneID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "done.md")
	if rec := doHTTP(h.mux, http.MethodPut, "/api/v1/assistant/memory/done.md", "full", map[string]string{"content": "done-v1"}); rec.Code != http.StatusOK {
		t.Fatalf("put done.md: %d %s", rec.Code, rec.Body.String())
	}
	h.mu.Lock()
	h.purgeReceipt = purgeReceiptValid
	h.memoryOps = nil
	h.mu.Unlock()
	doneDel := doHTTP(h.mux, http.MethodDelete, "/api/v1/assistant/memory/done.md", "full", nil)
	if doneDel.Code != http.StatusOK {
		t.Fatalf("delete done.md (valid receipt): %d %s", doneDel.Code, doneDel.Body.String())
	}
	var doneResp struct {
		PurgeID    assistantwire.PurgeID    `json:"purge_id"`
		PurgePhase assistantwire.PurgePhase `json:"purge_phase"`
	}
	if err := json.Unmarshal(doneDel.Body.Bytes(), &doneResp); err != nil || doneResp.PurgeID == "" {
		t.Fatalf("done delete response: %s err=%v", doneDel.Body.String(), err)
	}
	if doneResp.PurgePhase != assistantwire.PurgeComplete {
		t.Fatalf("purge phase with valid receipt = %q, want %q", doneResp.PurgePhase, assistantwire.PurgeComplete)
	}
	ledger, err = memorypurge.Load(ctx, purgeStore)
	if err != nil {
		t.Fatalf("reload purge ledger: %v", err)
	}
	if intent, ok := ledger.Intents[doneResp.PurgeID]; !ok || !intent.ArtifactDone {
		t.Fatalf("artifact purge must complete with a verified receipt: %+v ok=%v", intent, ok)
	}
	assertErasedForgottenHistory(t, realDB, doneID, 1)
	assertRollbackBlockedByPurge(t, pStore, h, doneID, 1, 1, "correct expected version")
}

// assertErasedForgottenHistory verifies the database retains only the emptied latest version and no staged rows.
func assertErasedForgottenHistory(t *testing.T, realDB *db.DB, id assistantwire.ProvenanceArtifactID, latestVersion int64) {
	t.Helper()
	ctx := t.Context()
	for _, version := range []int64{1, 2} {
		if latestVersion <= version {
			continue
		}
		if _, err := realDB.GetArtifactProvenanceVersion(ctx, id, version); !errors.Is(err, db.ErrArtifactProvenanceNotFound) {
			t.Fatalf("forgotten version %d still readable: err=%v", version, err)
		}
	}
	latest, err := realDB.LatestArtifactProvenanceVersion(ctx, id)
	if err != nil {
		t.Fatalf("latest version after erase: %v", err)
	}
	if latest.Version != latestVersion {
		t.Fatalf("retained version = %d, want %d", latest.Version, latestVersion)
	}
	if latest.ContentText != "" || latest.ContentBytes != 0 || latest.PrevDigest != "" ||
		latest.SessionRef != "" || latest.LineageID != "" || latest.RestoredFromVersion != 0 {
		t.Fatalf("erased version still carries content: %+v", latest)
	}
	if latest.ContentDigest != db.ArtifactContentDigest("") {
		t.Fatalf("erased content digest = %q, want empty-content digest", latest.ContentDigest)
	}
	if latest.Note != "deleted:owner_tombstone" || latest.Source != assistantwire.ProvenanceSourceOwnerManual || !latest.PinnedOwner {
		t.Fatalf("erased version marker/owner wrong: %+v", latest)
	}
	history, err := realDB.ListArtifactProvenanceHistory(ctx, id, 50)
	if err != nil {
		t.Fatalf("list history after erase: %v", err)
	}
	if len(history) != 1 || history[0].Version != latestVersion {
		t.Fatalf("history after erase = %d versions %+v, want only v%d", len(history), history, latestVersion)
	}
	staged, err := realDB.ListArtifactProvenanceStaged(ctx, "", 100)
	if err != nil {
		t.Fatalf("list staged after erase: %v", err)
	}
	for _, s := range staged {
		if s.ArtifactID == id {
			t.Fatalf("staged proposal survived forgetting: %+v", s)
		}
	}
}

// assertRollbackBlockedByPurge demands a conflict whose error chain names the purge fence, and proves the rejected
// call neither touched the device nor changed database state.
func assertRollbackBlockedByPurge(t *testing.T, pStore provenance.Store, h *fakeHost, id assistantwire.ProvenanceArtifactID, expected, target int64, label string) {
	t.Helper()
	ctx := t.Context()
	h.mu.Lock()
	opsBefore := len(h.memoryOps)
	filesBefore := len(h.memoryFiles)
	h.mu.Unlock()
	latestBefore, err := pStore.LatestArtifactProvenanceVersion(ctx, id)
	if err != nil {
		t.Fatalf("%s: latest before rollback: %v", label, err)
	}

	rec := doHTTP(h.mux, http.MethodPost, "/api/v1/assistant/provenance/"+string(id)+"/rollback", "full", assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: expected, TargetVersion: target,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("%s: rollback status=%d body=%s, want 409", label, rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: decode conflict body: %v", label, err)
	}
	if body["code"] != assistantwire.CodeConflict || !strings.Contains(fmt.Sprint(body["error"]), "memory policy revision revoked") {
		t.Fatalf("%s: conflict must name the purge fence, body=%s", label, rec.Body.String())
	}

	h.mu.Lock()
	opsAfter := len(h.memoryOps)
	filesAfter := len(h.memoryFiles)
	h.mu.Unlock()
	if opsAfter != opsBefore {
		t.Fatalf("%s: rollback issued %d device op(s) despite purge", label, opsAfter-opsBefore)
	}
	if filesAfter != filesBefore {
		t.Fatalf("%s: device file set changed despite purge: %d -> %d", label, filesBefore, filesAfter)
	}
	latestAfter, err := pStore.LatestArtifactProvenanceVersion(ctx, id)
	if err != nil {
		t.Fatalf("%s: latest after rollback: %v", label, err)
	}
	if latestAfter.Version != latestBefore.Version || latestAfter.ContentDigest != latestBefore.ContentDigest {
		t.Fatalf("%s: database history changed after rejected rollback: before=%+v after=%+v", label, latestBefore, latestAfter)
	}
}

// Keep errors import used when compiling with build variations.
var _ = errors.New
