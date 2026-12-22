package skillimport

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type skillProvStore struct {
	platform.Store
	mu       sync.Mutex
	versions map[assistantwire.ProvenanceArtifactID][]assistantwire.ArtifactProvenanceVersion
	staged   map[assistantwire.ProvenanceStageID]assistantwire.ArtifactProvenanceStaged
}

func newSkillProvStore(base platform.Store) *skillProvStore {
	return &skillProvStore{
		Store:    base,
		versions: map[assistantwire.ProvenanceArtifactID][]assistantwire.ArtifactProvenanceVersion{},
		staged:   map[assistantwire.ProvenanceStageID]assistantwire.ArtifactProvenanceStaged{},
	}
}

func (s *skillProvStore) VerifyWriterLease(context.Context) error { return nil }

func (s *skillProvStore) AppendArtifactProvenanceVersion(_ context.Context, in db.ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.versions[in.ArtifactID]
	v := assistantwire.ArtifactProvenanceVersion{
		ArtifactID:    in.ArtifactID,
		Version:       int64(len(list) + 1),
		ArtifactKind:  in.ArtifactKind,
		Scope:         in.Scope,
		Name:          in.Name,
		Source:        in.Source,
		PinnedOwner:   in.PinnedOwner || in.Source.IsOwner(),
		Author:        in.Author,
		MachineID:     in.MachineID,
		ContentDigest: db.ArtifactContentDigest(in.ContentText),
		ContentText:   in.ContentText,
	}
	s.versions[in.ArtifactID] = append(list, v)
	return v, nil
}
func (s *skillProvStore) LatestArtifactProvenanceVersion(_ context.Context, id assistantwire.ProvenanceArtifactID) (assistantwire.ArtifactProvenanceVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.versions[id]
	if len(list) == 0 {
		return assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactProvenanceNotFound
	}
	return list[len(list)-1], nil
}
func (s *skillProvStore) GetArtifactProvenanceVersion(context.Context, assistantwire.ProvenanceArtifactID, int64) (assistantwire.ArtifactProvenanceVersion, error) {
	return assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactProvenanceNotFound
}
func (s *skillProvStore) ListArtifactProvenanceArtifacts(context.Context, db.ArtifactProvenanceFilter) ([]assistantwire.ArtifactProvenanceVersion, error) {
	return nil, nil
}
func (s *skillProvStore) ListArtifactProvenanceHistory(context.Context, assistantwire.ProvenanceArtifactID, int) ([]assistantwire.ArtifactProvenanceVersion, error) {
	return nil, nil
}
func (s *skillProvStore) CreateArtifactProvenanceStaged(_ context.Context, in db.ArtifactProvenanceStageCreate) (assistantwire.ArtifactProvenanceStaged, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := assistantwire.ArtifactProvenanceStaged{
		StageID:         "stg_skill_1",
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
		Status:          assistantwire.ProvenanceStagePending,
	}
	s.staged[st.StageID] = st
	return st, nil
}
func (s *skillProvStore) GetArtifactProvenanceStaged(_ context.Context, id assistantwire.ProvenanceStageID) (assistantwire.ArtifactProvenanceStaged, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.staged[id]
	if !ok {
		return assistantwire.ArtifactProvenanceStaged{}, db.ErrArtifactProvenanceNotFound
	}
	return st, nil
}
func (s *skillProvStore) ListArtifactProvenanceStaged(context.Context, assistantwire.ProvenanceStageStatus, int) ([]assistantwire.ArtifactProvenanceStaged, error) {
	return nil, nil
}
func (s *skillProvStore) DecideArtifactProvenanceStaged(context.Context, assistantwire.ProvenanceStageID, assistantwire.ProvenanceStageStatus, assistantwire.ProvenanceStageStatus, string) (assistantwire.ArtifactProvenanceStaged, error) {
	return assistantwire.ArtifactProvenanceStaged{}, db.ErrArtifactProvenanceNotFound
}
func (s *skillProvStore) ApproveAndAppendArtifactProvenanceStaged(context.Context, assistantwire.ProvenanceStageID, string, db.ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceStaged, assistantwire.ArtifactProvenanceVersion, error) {
	return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactProvenanceNotFound
}

type skillProvHost struct {
	*fakeHost
	pStore *skillProvStore
}

func (h *skillProvHost) Store() platform.Store { return h.pStore }
func (h *skillProvHost) AssistantRel() string {
	return path.Join(compat.StateDir, identity.AssistantDirName(h.id))
}

func buildTestSkillZIP(t *testing.T, name, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct{ path, content string }{
		{"SKILL.md", "---\nname: " + name + "\ndescription: Real importer test skill.\n---\n# " + name + "\n"},
		{"payload.txt", body},
	} {
		w, err := zw.Create(f.path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSkillImportRealImporterProvenanceGuardAndRollback(t *testing.T) {
	skillsRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	userSkillsDir := filepath.Join(skillsRoot, "user-skills")
	t.Setenv("PERSONA_SKILLS_DIR", userSkillsDir)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	cwd := t.TempDir()

	realImporter := &assistantskills.Importer{}
	base := platformtest.NewBase(t)
	allow := true
	h := &fakeHost{FakeBase: base, machine: "server", id: "example", answer: proto.Resolution{Allow: &allow}}
	h.SetDevices(assistantwire.Device{ID: "server", Home: cwd, Name: "Example computer"})
	h.HandleCalls(func(ctx context.Context, _ string, method string, params any) (any, error) {
		if method != methodSkillsImport {
			return nil, errors.New("unexpected method " + method)
		}
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		req, _, scope, err := localext.ParseSkillImport(raw)
		if err != nil {
			return nil, &rpc.Error{Code: localext.SkillImportErrorCode(err), Message: err.Error()}
		}
		out, err := realImporter.Import(ctx, assistantskills.ImportTarget{Scope: scope, Cwd: cwd}, req)
		var ie *assistantskills.ImportError
		if errors.As(err, &ie) {
			return nil, &rpc.Error{Code: ie.Code, Message: ie.Code}
		}
		return out, err
	})
	pStore := newSkillProvStore(base.MemStore())
	c := New(&skillProvHost{fakeHost: h, pStore: pStore})

	zipV1 := buildTestSkillZIP(t, "shared-tool", "v1-exact-bytes")
	zipV2 := buildTestSkillZIP(t, "shared-tool", "v2-sync-bytes")
	otherZIP := buildTestSkillZIP(t, "other-tool", "other-bytes")
	b64V1 := base64.StdEncoding.EncodeToString(zipV1)
	b64V2 := base64.StdEncoding.EncodeToString(zipV2)
	b64Other := base64.StdEncoding.EncodeToString(otherZIP)

	// HTTP endpoint MUST reject op:"restore" and expected_name from external callers.
	if w := post(c, `{"op":"restore","archive":"`+b64V1+`","expected_name":"shared-tool"}`, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("HTTP restore must be 400, got %d %s", w.Code, w.Body.String())
	}

	// 1. Owner installs v1 via real preview -> install HTTP flow.
	prevW := post(c, `{"op":"preview","archive":"`+b64V1+`"}`, "")
	if prevW.Code != http.StatusOK {
		t.Fatalf("preview v1 status=%d body=%s", prevW.Code, prevW.Body.String())
	}
	var prevOut skillImportOutput
	if err := json.Unmarshal(prevW.Body.Bytes(), &prevOut); err != nil {
		t.Fatal(err)
	}
	instW := post(c, `{"op":"install","archive":"`+b64V1+`","reference":"`+prevOut.Reference+`","environment":"`+prevOut.Environment+`"}`, "")
	if instW.Code != http.StatusOK {
		t.Fatalf("install v1 status=%d body=%s", instW.Code, instW.Body.String())
	}
	skillScope := assistantwire.MachineArtifactScope("server", h.AssistantCwd(assistantwire.Device{ID: "server", Home: cwd}), "")
	artID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindSharedSkill, skillScope, "shared-tool")
	if vers := pStore.versions[artID]; len(vers) != 1 || vers[0].Source != assistantwire.ProvenanceSourceOwnerManual || vers[0].Author != "owner" || vers[0].MachineID != "server" {
		t.Fatalf("recorded v1 = %+v", vers)
	}
	diskFile := filepath.Join(userSkillsDir, "shared-tool", "payload.txt")
	diskV1, err := os.ReadFile(diskFile)
	if err != nil {
		t.Fatalf("read installed v1: %v", err)
	}
	shaV1 := sha256.Sum256(diskV1)

	// 2. Enforce mode blocks automated skill_sync over owner-pinned skill without modifying disk.
	t.Setenv(provenance.EnvGuardMode, "enforce")
	dec, err := c.SyncSkillArchive(t.Context(), "sess-sync", "shared-tool", zipV2)
	if err != nil || dec.Allowed() || dec.Staged().StageID == "" {
		t.Fatalf("enforce SyncSkillArchive: dec=%+v err=%v", dec, err)
	}
	if cur, err := os.ReadFile(diskFile); err != nil || sha256.Sum256(cur) != shaV1 {
		t.Fatalf("enforce skill_sync modified disk: %q err=%v", string(cur), err)
	}

	// 3. Observe mode allows automated skill_sync to replace existing user skill on real disk and records skill_sync v2.
	t.Setenv(provenance.EnvGuardMode, "observe")
	decObs, err := c.SyncSkillArchive(t.Context(), "sess-sync", "shared-tool", zipV2)
	if err != nil || !decObs.Allowed() || !decObs.WouldBlock() {
		t.Fatalf("observe SyncSkillArchive: dec=%+v err=%v", decObs, err)
	}
	if cur, err := os.ReadFile(diskFile); err != nil || string(cur) != "v2-sync-bytes" {
		t.Fatalf("disk after v2 sync = %q err=%v", string(cur), err)
	}
	if vers := pStore.versions[artID]; len(vers) != 2 || vers[1].Source != assistantwire.ProvenanceSourceSkillSync || vers[1].Author != "skill_sync" {
		t.Fatalf("recorded v2 = %+v", vers)
	}

	// 4. RestoreArchive rejects archive whose SKILL.md name != expectedName without touching disk.
	if err := c.RestoreArchive(t.Context(), "server", skillScope, "shared-tool", b64Other); err == nil {
		t.Fatal("expected mismatched skill archive name to fail")
	}
	if cur, err := os.ReadFile(diskFile); err != nil || string(cur) != "v2-sync-bytes" {
		t.Fatalf("mismatched restore touched disk: %q err=%v", string(cur), err)
	}

	// 5. RestoreArchive rolls back v2 -> v1 against REAL assistantskills.Importer with exact SHA-256 parity.
	if err := c.RestoreArchive(t.Context(), "server", skillScope, "shared-tool", b64V1); err != nil {
		t.Fatalf("RestoreArchive v1 over v2: %v", err)
	}
	restoredV1, err := os.ReadFile(diskFile)
	if err != nil {
		t.Fatalf("read restored v1: %v", err)
	}
	if sha256.Sum256(restoredV1) != shaV1 {
		t.Fatalf("restored disk SHA-256 mismatch: got %q", string(restoredV1))
	}
	_ = b64V2

	// 6. User-confirmed MCP Tool install records owner_manual with author "skill_import_tool".
	toolZIP := buildTestSkillZIP(t, "tool-skill", "tool-v1")
	toolB64 := base64.StdEncoding.EncodeToString(toolZIP)
	prevToolRaw, err := c.Tool(t.Context(), "server", "sess-tool", json.RawMessage(`{"op":"preview","archive":"`+toolB64+`"}`))
	if err != nil {
		t.Fatalf("tool preview: %v", err)
	}
	var prevTool skillImportOutput
	if err := json.Unmarshal([]byte(prevToolRaw), &prevTool); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Tool(t.Context(), "server", "sess-tool", json.RawMessage(`{"op":"install","archive":"`+toolB64+`","reference":"`+prevTool.Reference+`","environment":"`+prevTool.Environment+`"}`)); err != nil {
		t.Fatalf("tool install: %v", err)
	}
	toolArtID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindSharedSkill, skillScope, "tool-skill")
	if vers := pStore.versions[toolArtID]; len(vers) != 1 || vers[0].Source != assistantwire.ProvenanceSourceOwnerManual || vers[0].Author != "skill_import_tool" {
		t.Fatalf("tool install provenance = %+v", vers)
	}
}

func TestSkillImportMachineScopedIsolationAndTargetedRestore(t *testing.T) {
	base := platformtest.NewBase(t)
	h := &fakeHost{FakeBase: base, machine: "machine-A", id: "example"}
	h.SetDevices(
		assistantwire.Device{ID: "machine-A", Home: "/home/a", Name: "Machine A"},
		assistantwire.Device{ID: "machine-B", Home: "/home/b", Name: "Machine B"},
	)
	var calledMachines []string
	h.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
		if method != methodSkillsImport {
			return nil, errors.New("unexpected method " + method)
		}
		calledMachines = append(calledMachines, machine)
		return assistantskills.ImportResult{Status: "installed", Name: "shared-tool"}, nil
	})
	pStore := newSkillProvStore(base.MemStore())
	c := New(&skillProvHost{fakeHost: h, pStore: pStore})

	zipA := buildTestSkillZIP(t, "shared-tool", "machine-a-v1")
	zipB := buildTestSkillZIP(t, "shared-tool", "machine-b-v1")
	b64A := base64.StdEncoding.EncodeToString(zipA)

	// Sync on machine-A -> records machine-A scoped artifact.
	t.Setenv(provenance.EnvGuardMode, "observe")
	if _, err := c.SyncSkillArchive(t.Context(), "s1", "shared-tool", zipA); err != nil {
		t.Fatalf("sync machine-A: %v", err)
	}
	// Switch assistant to machine-B -> sync creates a SEPARATE artifact_id!
	h.machine = "machine-B"
	if _, err := c.SyncSkillArchive(t.Context(), "s2", "shared-tool", zipB); err != nil {
		t.Fatalf("sync machine-B: %v", err)
	}
	scopeA := assistantwire.MachineArtifactScope("machine-A", h.AssistantCwd(assistantwire.Device{ID: "machine-A", Home: "/home/a"}), "")
	scopeB := assistantwire.MachineArtifactScope("machine-B", h.AssistantCwd(assistantwire.Device{ID: "machine-B", Home: "/home/b"}), "")
	idA := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindSharedSkill, scopeA, "shared-tool")
	idB := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindSharedSkill, scopeB, "shared-tool")
	if idA == idB {
		t.Fatalf("machine-A and machine-B collided on shared_skill artifact_id: %s", idA)
	}
	if len(pStore.versions[idA]) != 1 || len(pStore.versions[idB]) != 1 {
		t.Fatalf("expected 1 version per machine: A=%d B=%d", len(pStore.versions[idA]), len(pStore.versions[idB]))
	}

	// RestoreArchive for machine-A while assistant is on machine-B MUST route to machine-A, NOT machine-B!
	calledMachines = nil
	if err := c.RestoreArchive(t.Context(), wireids.MachineID("machine-A"), scopeA, "shared-tool", b64A); err != nil {
		t.Fatalf("RestoreArchive machine-A while on machine-B: %v", err)
	}
	if len(calledMachines) != 1 || calledMachines[0] != "machine-A" {
		t.Fatalf("RestoreArchive targeted wrong machine: %v, want [machine-A]", calledMachines)
	}

	// Scope mismatch (e.g. machine-A's home/cwd changed) MUST fail with ErrConflict without calling any machine!
	calledMachines = nil
	if err := c.RestoreArchive(t.Context(), wireids.MachineID("machine-A"), scopeB, "shared-tool", b64A); !errors.Is(err, provenance.ErrConflict) {
		t.Fatalf("mismatched scope RestoreArchive: err=%v, want ErrConflict", err)
	}
	if len(calledMachines) != 0 {
		t.Fatalf("mismatched scope must not call node: %v", calledMachines)
	}

	// Offline/missing machine-A MUST fail with ErrNoDevice without touching machine-B!
	h.SetDevices(assistantwire.Device{ID: "machine-B", Home: "/home/b", Name: "Machine B"})
	if err := c.RestoreArchive(t.Context(), wireids.MachineID("machine-A"), scopeA, "shared-tool", b64A); !errors.Is(err, assistantwire.ErrNoDevice) {
		t.Fatalf("offline machine-A RestoreArchive: err=%v, want ErrNoDevice", err)
	}
	if len(calledMachines) != 0 {
		t.Fatalf("offline machine-A must not touch machine-B: %v", calledMachines)
	}
}

func TestSkillImportHTTPInstallHoldsArtifactLockAgainstSync(t *testing.T) {
	skillsRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	userSkillsDir := filepath.Join(skillsRoot, "user-skills")
	t.Setenv("PERSONA_SKILLS_DIR", userSkillsDir)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	cwd := t.TempDir()

	realImporter := &assistantskills.Importer{}
	base := platformtest.NewBase(t)
	h := &fakeHost{FakeBase: base, machine: "server", id: "example"}
	h.SetDevices(assistantwire.Device{ID: "server", Home: cwd, Name: "Example computer"})

	installStarted := make(chan struct{})
	releaseInstall := make(chan struct{})
	h.HandleCalls(func(ctx context.Context, _ string, method string, params any) (any, error) {
		if method != methodSkillsImport {
			return nil, errors.New("unexpected method " + method)
		}
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		req, _, scope, err := localext.ParseSkillImport(raw)
		if err != nil {
			return nil, &rpc.Error{Code: localext.SkillImportErrorCode(err), Message: err.Error()}
		}
		if req.Op == "install" {
			close(installStarted)
			<-releaseInstall
		}
		out, err := realImporter.Import(ctx, assistantskills.ImportTarget{Scope: scope, Cwd: cwd}, req)
		var ie *assistantskills.ImportError
		if errors.As(err, &ie) {
			return nil, &rpc.Error{Code: ie.Code, Message: ie.Code}
		}
		return out, err
	})
	pStore := newSkillProvStore(base.MemStore())
	c := New(&skillProvHost{fakeHost: h, pStore: pStore})

	zipV1 := buildTestSkillZIP(t, "lock-skill", "owner-v1")
	zipSync := buildTestSkillZIP(t, "lock-skill", "auto-sync-v2")
	b64V1 := base64.StdEncoding.EncodeToString(zipV1)

	prevW := post(c, `{"op":"preview","archive":"`+b64V1+`"}`, "")
	if prevW.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", prevW.Code, prevW.Body.String())
	}
	var prevOut skillImportOutput
	if err := json.Unmarshal(prevW.Body.Bytes(), &prevOut); err != nil {
		t.Fatal(err)
	}

	t.Setenv(provenance.EnvGuardMode, "enforce")
	var installCode int
	var syncDec provenance.GuardDecision
	var syncErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		w := post(c, `{"op":"install","archive":"`+b64V1+`","reference":"`+prevOut.Reference+`","environment":"`+prevOut.Environment+`"}`, "")
		installCode = w.Code
	})

	// Wait until HTTP install is inside the node RPC (holding ArtifactLock), then launch concurrent SyncSkillArchive.
	<-installStarted
	syncDone := make(chan struct{})
	wg.Go(func() {
		defer close(syncDone)
		syncDec, syncErr = c.SyncSkillArchive(t.Context(), "sess-sync", "lock-skill", zipSync)
	})

	// SyncSkillArchive must block on ArtifactLock until HTTP install finishes BOTH disk write AND provenance record.
	close(releaseInstall)
	<-syncDone
	wg.Wait()

	if installCode != http.StatusOK {
		t.Fatalf("HTTP install status=%d, want 200", installCode)
	}
	if syncErr != nil || syncDec.Allowed() || syncDec.Staged().StageID == "" {
		t.Fatalf("SyncSkillArchive bypassed enforce guard during HTTP install! dec=%+v err=%v", syncDec, syncErr)
	}
	diskData, err := os.ReadFile(filepath.Join(userSkillsDir, "lock-skill", "payload.txt"))
	if err != nil || string(diskData) != "owner-v1" {
		t.Fatalf("disk content = %q err=%v, want owner-v1", string(diskData), err)
	}
}
