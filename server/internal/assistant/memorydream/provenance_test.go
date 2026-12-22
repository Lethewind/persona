package memorydream

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type dreamProvHost struct {
	page      Page
	noteRaw   *string
	body      string
	brandNew  bool
	generated string
	applied   []string
	logs      []string
	nonce     string
}

func (h *dreamProvHost) Recent(context.Context, string, string) (Page, error) { return h.page, nil }
func (h *dreamProvHost) Memory(context.Context, string, string) (Snapshot, error) {
	body := h.body
	if body == "" && h.noteRaw == nil && !h.brandNew {
		body = "owner-note"
	}
	return Snapshot{Transactional: true, Revision: "rev-1", Note: h.noteRaw, Body: body}, nil
}
func (h *dreamProvHost) Generate(context.Context, string) (string, error) { return h.generated, nil }
func (h *dreamProvHost) CanWrite(context.Context, string, string) bool    { return true }
func (h *dreamProvHost) Apply(_ context.Context, _ Run, change Change, _ bool) (WriteState, error) {
	h.applied = append(h.applied, change.After)
	return Applied, nil
}
func (h *dreamProvHost) Message(item proto.Item) (string, bool) { return preferenceMessage(item) }
func (h *dreamProvHost) Nonce() string {
	if h.nonce != "" {
		return h.nonce
	}
	return "0123456789abcdef"
}
func (h *dreamProvHost) Log(line string, args ...any) {
	h.logs = append(h.logs, fmt.Sprintf(line, args...))
}

type dreamProvStore struct {
	preferencesTestStore
	mu        sync.Mutex
	versions  map[assistantwire.ProvenanceArtifactID][]assistantwire.ArtifactProvenanceVersion
	staged    map[assistantwire.ProvenanceStageID]assistantwire.ArtifactProvenanceStaged
	seq       int
	latestErr error
}

func newDreamProvStore() *dreamProvStore {
	return &dreamProvStore{
		preferencesTestStore: make(preferencesTestStore),
		versions:             map[assistantwire.ProvenanceArtifactID][]assistantwire.ArtifactProvenanceVersion{},
		staged:               map[assistantwire.ProvenanceStageID]assistantwire.ArtifactProvenanceStaged{},
	}
}

func (s *dreamProvStore) VerifyWriterLease(context.Context) error { return nil }

func (s *dreamProvStore) AppendArtifactProvenanceVersion(_ context.Context, in db.ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceVersion, error) {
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
		LineageID:     in.LineageID,
		ContentDigest: db.ArtifactContentDigest(in.ContentText),
		ContentText:   in.ContentText,
		ContentBytes:  int64(len(in.ContentText)),
		Note:          in.Note,
	}
	s.versions[in.ArtifactID] = append(list, v)
	return v, nil
}

func (s *dreamProvStore) LatestArtifactProvenanceVersion(_ context.Context, id assistantwire.ProvenanceArtifactID) (assistantwire.ArtifactProvenanceVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.latestErr != nil {
		return assistantwire.ArtifactProvenanceVersion{}, s.latestErr
	}
	list := s.versions[id]
	if len(list) == 0 {
		return assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactProvenanceNotFound
	}
	return list[len(list)-1], nil
}

func (s *dreamProvStore) GetArtifactProvenanceVersion(_ context.Context, id assistantwire.ProvenanceArtifactID, version int64) (assistantwire.ArtifactProvenanceVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.versions[id] {
		if v.Version == version {
			return v, nil
		}
	}
	return assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactProvenanceNotFound
}

func (s *dreamProvStore) ListArtifactProvenanceArtifacts(context.Context, db.ArtifactProvenanceFilter) ([]assistantwire.ArtifactProvenanceVersion, error) {
	return nil, nil
}

func (s *dreamProvStore) ListArtifactProvenanceHistory(_ context.Context, id assistantwire.ProvenanceArtifactID, _ int) ([]assistantwire.ArtifactProvenanceVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.versions[id])
	slices.Reverse(out)
	return out, nil
}

func (s *dreamProvStore) CreateArtifactProvenanceStaged(_ context.Context, in db.ArtifactProvenanceStageCreate) (assistantwire.ArtifactProvenanceStaged, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if in.LineageID != "" {
		for _, existing := range s.staged {
			if existing.ArtifactID == in.ArtifactID && existing.Status == assistantwire.ProvenanceStagePending &&
				existing.LineageID == in.LineageID && existing.BaseVersion == in.BaseVersion {
				return existing, nil
			}
		}
	}
	s.seq++
	id := assistantwire.ProvenanceStageID(fmt.Sprintf("stg_%d", s.seq))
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
		MachineID:       in.MachineID,
		LineageID:       in.LineageID,
		Status:          assistantwire.ProvenanceStagePending,
	}
	s.staged[id] = st
	return st, nil
}

func (s *dreamProvStore) GetArtifactProvenanceStaged(_ context.Context, id assistantwire.ProvenanceStageID) (assistantwire.ArtifactProvenanceStaged, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.staged[id]
	if !ok {
		return assistantwire.ArtifactProvenanceStaged{}, db.ErrArtifactProvenanceNotFound
	}
	return st, nil
}

func (s *dreamProvStore) ListArtifactProvenanceStaged(_ context.Context, _ assistantwire.ProvenanceStageStatus, _ int) ([]assistantwire.ArtifactProvenanceStaged, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []assistantwire.ArtifactProvenanceStaged
	for _, st := range s.staged {
		st.ProposedContent = ""
		out = append(out, st)
	}
	return out, nil
}

func (s *dreamProvStore) DecideArtifactProvenanceStaged(context.Context, assistantwire.ProvenanceStageID, assistantwire.ProvenanceStageStatus, assistantwire.ProvenanceStageStatus, string) (assistantwire.ArtifactProvenanceStaged, error) {
	return assistantwire.ArtifactProvenanceStaged{}, db.ErrArtifactProvenanceNotFound
}

func (s *dreamProvStore) ApproveAndAppendArtifactProvenanceStaged(context.Context, assistantwire.ProvenanceStageID, string, db.ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceStaged, assistantwire.ArtifactProvenanceVersion, error) {
	return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactProvenanceNotFound
}

func openDreamProvStore(t *testing.T) (Store, provenance.Store) {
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
		return d, d
	}
	ms := newDreamProvStore()
	return ms, ms
}

func TestMemoryDreamProvenanceGuardObserveAndEnforce(t *testing.T) {
	st, pStore := openDreamProvStore(t)

	// Owner pins dreaming.md (v1) on machine "server" (/home/me) with full YAML frontmatter.
	scope := dreamArtifactScope("server", "/home/me")
	v1Raw := dreamNoteHeader + "owner manual preference\n"
	ownerReq := provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, scope, "dreaming.md",
		assistantwire.ProvenanceSourceOwnerManual, v1Raw,
	).WithAuthor("owner").WithMachine(wireids.MachineID("server"))
	if _, err := provenance.RecordVersion(t.Context(), pStore, ownerReq); err != nil {
		t.Fatal(err)
	}

	seedProgress := func(seq int) {
		t.Helper()
		if err := st.PutSetting(t.Context(), ProgressKey, Progress{
			Machine: "server", Session: "main", Seq: seq, History: "h1",
			CheckedAt: time.Now().UTC().Add(-25 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// T6 Observe: MemoryDream logs would_block, applies to disk, and records v2 with full YAML frontmatter!
	t.Setenv(provenance.EnvGuardMode, "observe")
	seedProgress(0)
	hObserve := &dreamProvHost{
		page:      Page{History: "h1", Items: []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Prefer short answers."}}},
		noteRaw:   &v1Raw,
		body:      "owner manual preference",
		generated: "auto-dream-v2",
	}
	PreferencesOn(st, hObserve).Run(t.Context(), "server", "main", "/home/me", "default")
	if len(hObserve.applied) != 1 || hObserve.applied[0] != "auto-dream-v2" {
		t.Fatalf("observe mode should apply: applied=%v", hObserve.applied)
	}
	if !slices.ContainsFunc(hObserve.logs, func(s string) bool { return strings.Contains(s, "would_block") }) {
		t.Fatalf("observe mode should log would_block: logs=%v", hObserve.logs)
	}
	wantV2Raw := dreamNoteHeader + "auto-dream-v2\n"
	latest, err := pStore.LatestArtifactProvenanceVersion(t.Context(), ownerReq.ArtifactID())
	if err != nil || latest.Version != 2 || latest.Source != assistantwire.ProvenanceSourceAutomatedRetro ||
		latest.ContentText != wantV2Raw || latest.LineageID == "" {
		t.Fatalf("observe should record full-file v2 with frontmatter & lineage: latest=%+v err=%v", latest, err)
	}

	// Owner pins v3, then enforce mode blocks MemoryDream from touching disk and stages full-file proposal with frontmatter.
	v3Raw := dreamNoteHeader + "owner-v3\n"
	if _, err := provenance.RecordVersion(t.Context(), pStore, provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, scope, "dreaming.md",
		assistantwire.ProvenanceSourceOwnerManual, v3Raw,
	).WithMachine(wireids.MachineID("server"))); err != nil {
		t.Fatal(err)
	}
	t.Setenv(provenance.EnvGuardMode, "enforce")
	seedProgress(1)
	hEnforce := &dreamProvHost{
		page:      Page{History: "h1", Items: []proto.Item{{Seq: 2, Role: "user", Kind: proto.KindText, Text: "Prefer verbose answers."}}},
		noteRaw:   &v3Raw,
		body:      "owner-v3",
		generated: "auto-dream-blocked-v4",
	}
	PreferencesOn(st, hEnforce).Run(t.Context(), "server", "main", "/home/me", "default")
	if len(hEnforce.applied) != 0 {
		t.Fatalf("enforce mode MUST NOT call Apply on disk: applied=%v", hEnforce.applied)
	}
	stagedList, err := pStore.ListArtifactProvenanceStaged(t.Context(), assistantwire.ProvenanceStagePending, 10)
	if err != nil || len(stagedList) != 1 || stagedList[0].BaseVersion != 3 {
		t.Fatalf("enforce mode should stage pending overwrite: staged=%+v err=%v", stagedList, err)
	}
	fullStaged, err := pStore.GetArtifactProvenanceStaged(t.Context(), stagedList[0].StageID)
	wantV4Raw := dreamNoteHeader + "auto-dream-blocked-v4\n"
	if err != nil || fullStaged.ProposedContent != wantV4Raw {
		t.Fatalf("staged proposal must preserve YAML frontmatter: got=%q want=%q err=%v", fullStaged.ProposedContent, wantV4Raw, err)
	}
}

type undoProvHost struct {
	*fakeHost
	pStore platform.Store
	idle   bool
}

func (h *undoProvHost) Store() platform.Store { return h.pStore }
func (h *undoProvHost) SessionBusy(ctx context.Context, m, s string) bool {
	if h.idle {
		return false
	}
	return h.fakeHost.SessionBusy(ctx, m, s)
}

func TestMemoryDreamLegacyBaselineFrontmatterDedupAndUndo(t *testing.T) {
	st, pStore := openDreamProvStore(t)

	// Pre-W7-3b legacy owner dreaming.md with CUSTOM YAML frontmatter and ZERO prior provenance rows in PG.
	customBefore := "---\ntitle: My Custom Preferences\ndescription: Custom frontmatter must survive\nmetadata:\n  type: user\n---\n\n- Original owner rule\n"
	wantCustomAfter := "---\ntitle: My Custom Preferences\ndescription: Custom frontmatter must survive\nmetadata:\n  type: user\n---\n\n- Dream updated rule\n"
	if got := renderDreamNoteContent(&customBefore, "- Dream updated rule"); got != wantCustomAfter {
		t.Fatalf("renderDreamNoteContent mismatch:\ngot:  %q\nwant: %q", got, wantCustomAfter)
	}

	if err := st.PutSetting(t.Context(), ProgressKey, Progress{
		Machine: "server", Session: "main", Seq: 0, History: "h-legacy",
		CheckedAt: time.Now().UTC().Add(-25 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(provenance.EnvGuardMode, "observe")
	h := &dreamProvHost{
		page:      Page{History: "h-legacy", Items: []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Remember this."}}},
		noteRaw:   &customBefore,
		body:      "- Original owner rule",
		generated: "- Dream updated rule",
		nonce:     "aabbccddeeff0011",
	}
	PreferencesOn(st, h).Run(t.Context(), "server", "main", "/home/me", "default")

	artID := dreamArtifactID("server", "/home/me")
	v1, err := pStore.GetArtifactProvenanceVersion(t.Context(), artID, 1)
	if err != nil || v1.Source != assistantwire.ProvenanceSourceOwnerManual || !v1.PinnedOwner || v1.ContentText != customBefore {
		t.Fatalf("legacy baseline v1 = %+v err=%v", v1, err)
	}
	v2, err := pStore.GetArtifactProvenanceVersion(t.Context(), artID, 2)
	if err != nil || v2.Source != assistantwire.ProvenanceSourceAutomatedRetro || v2.ContentText != wantCustomAfter || v2.LineageID == "" {
		t.Fatalf("dream v2 = %+v err=%v", v2, err)
	}

	// Crash-recovery dedup: replaying recordDreamProvenanceDedupLocked with same run.ID + content MUST NOT append v3!
	dupReq := provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, dreamArtifactScope("server", "/home/me"), "dreaming.md",
		assistantwire.ProvenanceSourceAutomatedRetro, wantCustomAfter,
	).WithMachine(wireids.MachineID("server")).WithLineage(v2.LineageID)
	if err := recordDreamProvenanceDedupLocked(t.Context(), pStore, dupReq, assistantwire.MemoryDreamOperationID(v2.LineageID), wantCustomAfter); err != nil {
		t.Fatalf("dedup replay: %v", err)
	}
	latestAfterDedup, err := pStore.LatestArtifactProvenanceVersion(t.Context(), artID)
	if err != nil || latestAfterDedup.Version != 2 {
		t.Fatalf("crash recovery must not duplicate version: latest=%+v err=%v", latestAfterDedup, err)
	}

	// Undo records owner_rollback version restoring exact BeforeRaw (with custom frontmatter preserved!).
	platStore, ok := pStore.(platform.Store)
	if !ok {
		// Wrap dreamProvStore with platformtest MemStore so Component.finishMemoryDreamUndo uses the same store.
		base := platformtest.NewBase(t)
		fh := &fakeHost{FakeBase: base}
		fh.HandleCalls(func(_ context.Context, _, _ string, _ any) (any, error) {
			return WriteResult{State: Undone}, nil
		})
		// Seed journal entry into MemStore and run undo directly against it.
		runID := assistantwire.MemoryDreamOperationID(v2.LineageID)
		entry := Entry{
			MemoryDreamRunIntent: Run{
				ID:   runID,
				Kind: assistantwire.MemoryDreamKindPreferences,
				Change: &Change{
					Before:    "- Original owner rule",
					After:     "- Dream updated rule",
					BeforeRaw: customBefore,
					AfterRaw:  wantCustomAfter,
					Progress:  &Progress{Machine: "server", Session: "main"},
					Cwd:       "/home/me",
				},
			},
			State: assistantwire.MemoryDreamStateChanged,
			Undo:  assistantwire.MemoryDreamUndoPending,
		}
		if err := base.MemStore().PutSetting(t.Context(), settingKey, book{History: []Entry{entry}}); err != nil {
			t.Fatal(err)
		}
		comp := New(&undoProvHost{fakeHost: fh, pStore: &memPlatformProvStore{Store: base.MemStore(), pStore: pStore}})
		undoRes, err := comp.finishMemoryDreamUndo(t.Context(), entry)
		if err != nil || undoRes != assistantwire.MemoryDreamUndoUndone {
			t.Fatalf("finishMemoryDreamUndo = %v err=%v", undoRes, err)
		}
	} else {
		fh := &fakeHost{FakeBase: platformtest.NewBase(t)}
		fh.HandleCalls(func(_ context.Context, _, _ string, _ any) (any, error) {
			return WriteResult{State: Undone}, nil
		})
		runID := assistantwire.MemoryDreamOperationID(v2.LineageID)
		entry := Entry{
			MemoryDreamRunIntent: Run{
				ID:   runID,
				Kind: assistantwire.MemoryDreamKindPreferences,
				Change: &Change{
					Before:    "- Original owner rule",
					After:     "- Dream updated rule",
					BeforeRaw: customBefore,
					AfterRaw:  wantCustomAfter,
					Progress:  &Progress{Machine: "server", Session: "main"},
					Cwd:       "/home/me",
				},
			},
			State: assistantwire.MemoryDreamStateChanged,
			Undo:  assistantwire.MemoryDreamUndoPending,
		}
		if err := st.PutSetting(t.Context(), settingKey, book{History: []Entry{entry}}); err != nil {
			t.Fatal(err)
		}
		comp := New(&undoProvHost{fakeHost: fh, pStore: platStore})
		undoRes, err := comp.finishMemoryDreamUndo(t.Context(), entry)
		if err != nil || undoRes != assistantwire.MemoryDreamUndoUndone {
			t.Fatalf("finishMemoryDreamUndo (PG) = %v err=%v", undoRes, err)
		}
	}

	v3, err := pStore.LatestArtifactProvenanceVersion(t.Context(), artID)
	if err != nil || v3.Version != 3 || v3.Source != assistantwire.ProvenanceSourceOwnerRollback || !v3.PinnedOwner || v3.ContentText != customBefore {
		t.Fatalf("undo rollback provenance v3 = %+v err=%v", v3, err)
	}
}

func TestMemoryDreamLegacyBodyOnlyIntentDoesNotInventFrontmatter(t *testing.T) {
	st, pStore := openDreamProvStore(t)

	// Legacy pre-PR journaled intent: Before != "" (body only), BeforeRaw == "", AfterRaw == "".
	legacyChange := Change{
		Before:   "- Custom owner rule",
		After:    "- Updated dream rule",
		Cwd:      "/home/me",
		Progress: &Progress{Machine: "machine-legacy", Session: "main"},
	}
	if raw, ok := dreamBeforeRaw(legacyChange); ok || raw != "" {
		t.Fatalf("legacy BeforeRaw must not synthesize YAML header: raw=%q ok=%v", raw, ok)
	}
	if raw, ok := dreamAfterRaw(legacyChange); ok || raw != "" {
		t.Fatalf("legacy AfterRaw must not synthesize YAML header: raw=%q ok=%v", raw, ok)
	}
	if err := ensureDreamBaselineLocked(t.Context(), pStore, "machine-legacy", "main", legacyChange); err != nil {
		t.Fatalf("ensureDreamBaselineLocked: %v", err)
	}
	artID := dreamArtifactID("machine-legacy", "/home/me")
	if _, err := pStore.LatestArtifactProvenanceVersion(t.Context(), artID); !errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		t.Fatalf("legacy body-only intent must NOT synthesize baseline version: err=%v", err)
	}

	// Undo of legacy body-only intent MUST NOT store fabricated YAML frontmatter.
	platStore, isPlat := pStore.(platform.Store)
	base := platformtest.NewBase(t)
	if !isPlat {
		platStore = &memPlatformProvStore{Store: base.MemStore(), pStore: pStore}
	}
	fh := &fakeHost{FakeBase: base}
	fh.HandleCalls(func(_ context.Context, _, _ string, _ any) (any, error) {
		return WriteResult{State: Undone}, nil
	})
	entry := Entry{
		MemoryDreamRunIntent: Run{
			ID:     "legacy-run-1",
			Kind:   assistantwire.MemoryDreamKindPreferences,
			Change: &legacyChange,
		},
		State: assistantwire.MemoryDreamStateChanged,
		Undo:  assistantwire.MemoryDreamUndoPending,
	}
	if err := platStore.PutSetting(t.Context(), settingKey, book{History: []Entry{entry}}); err != nil {
		t.Fatal(err)
	}
	comp := New(&undoProvHost{fakeHost: fh, pStore: platStore})
	undoRes, err := comp.finishMemoryDreamUndo(t.Context(), entry)
	if err != nil || undoRes != assistantwire.MemoryDreamUndoUndone {
		t.Fatalf("finishMemoryDreamUndo legacy = %v err=%v", undoRes, err)
	}
	if _, err := pStore.LatestArtifactProvenanceVersion(t.Context(), artID); !errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		t.Fatalf("legacy undo must NOT store fabricated frontmatter version: err=%v", err)
	}

	// Machine isolation: machine-A and machine-B produce completely separate dreaming.md chains.
	t.Setenv(provenance.EnvGuardMode, "enforce")
	rawA := dreamNoteHeader + "only on machine A\n"
	if _, err := provenance.RecordVersion(t.Context(), pStore, provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, dreamArtifactScope("machine-A", "/home/me"), "dreaming.md",
		assistantwire.ProvenanceSourceOwnerManual, rawA,
	).WithAuthor("owner").WithMachine("machine-A")); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), ProgressKey, Progress{
		Machine: "machine-B", Session: "main", Seq: 0, History: "h-b",
		CheckedAt: time.Now().UTC().Add(-25 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	hB := &dreamProvHost{
		page:      Page{History: "h-b", Items: []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Use Go."}}},
		brandNew:  true,
		generated: "machine-B pref",
		nonce:     "bbbbbbbbbbbbbbbb",
	}
	PreferencesOn(st, hB).Run(t.Context(), "machine-B", "main", "/home/me", "default")
	if len(hB.applied) != 1 {
		t.Fatalf("owner pin on machine-A must NOT block unpinned machine-B: applied=%v", hB.applied)
	}
	idA := dreamArtifactID("machine-A", "/home/me")
	idB := dreamArtifactID("machine-B", "/home/me")
	if idA == idB {
		t.Fatalf("machine-A and machine-B collided on dreaming.md artifact_id: %s", idA)
	}
	vA, err := pStore.LatestArtifactProvenanceVersion(t.Context(), idA)
	if err != nil || vA.Version != 1 || vA.ContentText != rawA {
		t.Fatalf("machine-A chain polluted: vA=%+v err=%v", vA, err)
	}
	vB, err := pStore.LatestArtifactProvenanceVersion(t.Context(), idB)
	if err != nil || vB.Version != 1 || vB.MachineID != "machine-B" || vB.ContentText != dreamNoteHeader+"machine-B pref\n" {
		t.Fatalf("machine-B chain missing: vB=%+v err=%v", vB, err)
	}
}

func TestMemoryDreamEnforcePinCheckFailsClosedOnStoreError(t *testing.T) {
	ms := newDreamProvStore()
	ms.latestErr = errors.New("transient pg connection reset")
	if err := ms.PutSetting(t.Context(), ProgressKey, Progress{
		Machine: "server", Session: "main", Seq: 0, History: "h-err",
		CheckedAt: time.Now().UTC().Add(-25 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	// Preferences.Run with Note == nil && Body != "" (no raw frontmatter) MUST fail closed in enforce mode on DB error!
	t.Setenv(provenance.EnvGuardMode, "enforce")
	hRun := &dreamProvHost{
		page:      Page{History: "h-err", Items: []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Use tabs."}}},
		noteRaw:   nil,
		body:      "existing body without raw",
		generated: "updated body",
		nonce:     "eeeeeeeeeeeeeeee",
	}
	PreferencesOn(ms, hRun).Run(t.Context(), "server", "main", "/home/me", "default")
	if len(hRun.applied) != 0 {
		t.Fatalf("enforce mode MUST fail closed on DB pin-check error without calling Apply: applied=%v", hRun.applied)
	}

	// memoryDreamOutcome recovery of a legacy body-only intent MUST also fail closed on DB error without calling dream-apply!
	base := platformtest.NewBase(t)
	fh := &fakeHost{FakeBase: base, binding: NewBinding("server", "main", true, func(context.Context) string { return "server" })}
	var applyCalled bool
	fh.HandleCalls(func(_ context.Context, _, _ string, _ any) (any, error) {
		applyCalled = true
		return WriteResult{State: Applied}, nil
	})
	comp := New(&undoProvHost{fakeHost: fh, pStore: &memPlatformProvStore{Store: base.MemStore(), pStore: ms}, idle: true})
	state, reason, err := comp.memoryDreamOutcome(t.Context(), Run{
		ID:        "legacy-recover-err",
		Kind:      assistantwire.MemoryDreamKindPreferences,
		StartedAt: time.Now(),
		Change: &Change{
			Before:   "legacy body",
			After:    "new body",
			Cwd:      "/home/me",
			Progress: &Progress{Machine: "server", Session: "main"},
		},
	})
	if err == nil || state != dreamFailed || reason != assistantwire.MemoryDreamReasonMemory || applyCalled {
		t.Fatalf("recovery enforce pin-check must fail closed: state=%v reason=%v err=%v applyCalled=%v", state, reason, err, applyCalled)
	}
}

func TestMemoryDreamZeroByteFileParityAndUndo(t *testing.T) {
	st, pStore := openDreamProvStore(t)

	// 1. Existing 0-byte dreaming.md (Note = &"") MUST match localext.dreamUpdatedPair (NO dreamNoteHeader!).
	empty := ""
	if got := renderDreamNoteContent(&empty, "- Keep it brief"); got != "- Keep it brief" {
		t.Fatalf("renderDreamNoteContent(&empty) = %q, want %q (no fabricated header)", got, "- Keep it brief")
	}
	if got := renderDreamNoteContent(nil, "- Keep it brief"); got != dreamNoteHeader+"- Keep it brief\n" {
		t.Fatalf("renderDreamNoteContent(nil) = %q, want standard header", got)
	}

	if err := st.PutSetting(t.Context(), ProgressKey, Progress{
		Machine: "zero-box", Session: "main", Seq: 0, History: "h-zero",
		CheckedAt: time.Now().UTC().Add(-25 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(provenance.EnvGuardMode, "observe")
	hZero := &dreamProvHost{
		page:      Page{History: "h-zero", Items: []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Brief answers."}}},
		noteRaw:   &empty,
		body:      "",
		generated: "- Keep it brief",
		nonce:     "0000000000000001",
	}
	PreferencesOn(st, hZero).Run(t.Context(), "zero-box", "main", "/home/zero", "default")
	zeroID := dreamArtifactID("zero-box", "/home/zero")
	v1, err := pStore.LatestArtifactProvenanceVersion(t.Context(), zeroID)
	if err != nil || v1.Version != 1 || v1.ContentText != "- Keep it brief" {
		t.Fatalf("existing 0-byte dreaming.md recorded wrong content: v1=%+v err=%v", v1, err)
	}

	// Undo of existing 0-byte dreaming.md restores 0-byte file (NOT DeleteTombstoneNote)!
	platStore, isPlat := pStore.(platform.Store)
	base := platformtest.NewBase(t)
	if !isPlat {
		platStore = &memPlatformProvStore{Store: base.MemStore(), pStore: pStore}
	}
	fh := &fakeHost{FakeBase: base}
	fh.HandleCalls(func(_ context.Context, _, _ string, _ any) (any, error) {
		return WriteResult{State: Undone}, nil
	})
	zeroEntry := Entry{
		MemoryDreamRunIntent: Run{
			ID:   "zero-undo-1",
			Kind: assistantwire.MemoryDreamKindPreferences,
			Change: &Change{
				Before:    "",
				BeforeRaw: "",
				After:     "- Keep it brief",
				AfterRaw:  "- Keep it brief",
				Cwd:       "/home/zero",
				Progress:  &Progress{Machine: "zero-box", Session: "main"},
			},
		},
		State: assistantwire.MemoryDreamStateChanged,
		Undo:  assistantwire.MemoryDreamUndoPending,
	}
	brandNewEntry := Entry{
		MemoryDreamRunIntent: Run{
			ID:   "brandnew-undo-1",
			Kind: assistantwire.MemoryDreamKindPreferences,
			Change: &Change{
				Before:    "",
				BeforeRaw: "",
				After:     "- Brand new pref",
				AfterRaw:  dreamNoteHeader + "- Brand new pref\n",
				Cwd:       "/home/new",
				Progress:  &Progress{Machine: "new-box", Session: "main"},
			},
		},
		State: assistantwire.MemoryDreamStateChanged,
		Undo:  assistantwire.MemoryDreamUndoPending,
	}
	if err := platStore.PutSetting(t.Context(), settingKey, book{History: []Entry{zeroEntry, brandNewEntry}}); err != nil {
		t.Fatal(err)
	}
	comp := New(&undoProvHost{fakeHost: fh, pStore: platStore})

	if res, err := comp.finishMemoryDreamUndo(t.Context(), zeroEntry); err != nil || res != assistantwire.MemoryDreamUndoUndone {
		t.Fatalf("undo existing 0-byte: res=%v err=%v", res, err)
	}
	zeroUndoVer, err := pStore.LatestArtifactProvenanceVersion(t.Context(), zeroID)
	if err != nil || zeroUndoVer.Version != 2 || zeroUndoVer.ContentText != "" || strings.HasPrefix(zeroUndoVer.Note, provenance.DeleteTombstoneNote) {
		t.Fatalf("existing 0-byte undo MUST NOT set DeleteTombstoneNote: ver=%+v err=%v", zeroUndoVer, err)
	}

	if res, err := comp.finishMemoryDreamUndo(t.Context(), brandNewEntry); err != nil || res != assistantwire.MemoryDreamUndoUndone {
		t.Fatalf("undo brand-new: res=%v err=%v", res, err)
	}
	newID := dreamArtifactID("new-box", "/home/new")
	newUndoVer, err := pStore.LatestArtifactProvenanceVersion(t.Context(), newID)
	if err != nil || newUndoVer.Version != 1 || newUndoVer.ContentText != "" || !strings.HasPrefix(newUndoVer.Note, provenance.DeleteTombstoneNote) {
		t.Fatalf("brand-new file undo MUST set DeleteTombstoneNote: ver=%+v err=%v", newUndoVer, err)
	}
}

type memPlatformProvStore struct {
	platform.Store
	pStore provenance.Store
}

func (m *memPlatformProvStore) VerifyWriterLease(ctx context.Context) error {
	return m.pStore.VerifyWriterLease(ctx)
}
func (m *memPlatformProvStore) AppendArtifactProvenanceVersion(ctx context.Context, in db.ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceVersion, error) {
	return m.pStore.AppendArtifactProvenanceVersion(ctx, in)
}
func (m *memPlatformProvStore) LatestArtifactProvenanceVersion(ctx context.Context, id assistantwire.ProvenanceArtifactID) (assistantwire.ArtifactProvenanceVersion, error) {
	return m.pStore.LatestArtifactProvenanceVersion(ctx, id)
}
func (m *memPlatformProvStore) GetArtifactProvenanceVersion(ctx context.Context, id assistantwire.ProvenanceArtifactID, v int64) (assistantwire.ArtifactProvenanceVersion, error) {
	return m.pStore.GetArtifactProvenanceVersion(ctx, id, v)
}
func (m *memPlatformProvStore) ListArtifactProvenanceArtifacts(ctx context.Context, f db.ArtifactProvenanceFilter) ([]assistantwire.ArtifactProvenanceVersion, error) {
	return m.pStore.ListArtifactProvenanceArtifacts(ctx, f)
}
func (m *memPlatformProvStore) ListArtifactProvenanceHistory(ctx context.Context, id assistantwire.ProvenanceArtifactID, l int) ([]assistantwire.ArtifactProvenanceVersion, error) {
	return m.pStore.ListArtifactProvenanceHistory(ctx, id, l)
}
func (m *memPlatformProvStore) CreateArtifactProvenanceStaged(ctx context.Context, in db.ArtifactProvenanceStageCreate) (assistantwire.ArtifactProvenanceStaged, error) {
	return m.pStore.CreateArtifactProvenanceStaged(ctx, in)
}
func (m *memPlatformProvStore) GetArtifactProvenanceStaged(ctx context.Context, id assistantwire.ProvenanceStageID) (assistantwire.ArtifactProvenanceStaged, error) {
	return m.pStore.GetArtifactProvenanceStaged(ctx, id)
}
func (m *memPlatformProvStore) ListArtifactProvenanceStaged(ctx context.Context, st assistantwire.ProvenanceStageStatus, l int) ([]assistantwire.ArtifactProvenanceStaged, error) {
	return m.pStore.ListArtifactProvenanceStaged(ctx, st, l)
}
func (m *memPlatformProvStore) DecideArtifactProvenanceStaged(ctx context.Context, id assistantwire.ProvenanceStageID, exp, next assistantwire.ProvenanceStageStatus, by string) (assistantwire.ArtifactProvenanceStaged, error) {
	return m.pStore.DecideArtifactProvenanceStaged(ctx, id, exp, next, by)
}
func (m *memPlatformProvStore) ApproveAndAppendArtifactProvenanceStaged(ctx context.Context, id assistantwire.ProvenanceStageID, by string, in db.ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceStaged, assistantwire.ArtifactProvenanceVersion, error) {
	return m.pStore.ApproveAndAppendArtifactProvenanceStaged(ctx, id, by, in)
}
