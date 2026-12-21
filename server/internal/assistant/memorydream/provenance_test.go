package memorydream

import (
	"context"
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
)

type dreamProvHost struct {
	page      Page
	noteRaw   *string
	body      string
	generated string
	applied   []string
	logs      []string
	nonce     string
}

func (h *dreamProvHost) Recent(context.Context, string, string) (Page, error) { return h.page, nil }
func (h *dreamProvHost) Memory(context.Context, string, string) (Snapshot, error) {
	body := h.body
	if body == "" && h.noteRaw == nil {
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
	mu       sync.Mutex
	versions map[assistantwire.ProvenanceArtifactID][]assistantwire.ArtifactProvenanceVersion
	staged   map[assistantwire.ProvenanceStageID]assistantwire.ArtifactProvenanceStaged
	seq      int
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

	// Owner pins dreaming.md (v1) with full YAML frontmatter.
	v1Raw := dreamNoteHeader + "owner manual preference\n"
	ownerReq := provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, "", "dreaming.md",
		assistantwire.ProvenanceSourceOwnerManual, v1Raw,
	).WithAuthor("owner")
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
		assistantwire.ArtifactKindMemoryFile, "", "dreaming.md",
		assistantwire.ProvenanceSourceOwnerManual, v3Raw,
	)); err != nil {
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
}

func (h *undoProvHost) Store() platform.Store { return h.pStore }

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

	artID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "", "dreaming.md")
	v1, err := pStore.GetArtifactProvenanceVersion(t.Context(), artID, 1)
	if err != nil || v1.Source != assistantwire.ProvenanceSourceOwnerManual || !v1.PinnedOwner || v1.ContentText != customBefore {
		t.Fatalf("legacy baseline v1 = %+v err=%v", v1, err)
	}
	v2, err := pStore.GetArtifactProvenanceVersion(t.Context(), artID, 2)
	if err != nil || v2.Source != assistantwire.ProvenanceSourceAutomatedRetro || v2.ContentText != wantCustomAfter || v2.LineageID == "" {
		t.Fatalf("dream v2 = %+v err=%v", v2, err)
	}

	// Crash-recovery dedup: replaying recordDreamProvenanceDedup with same run.ID + content MUST NOT append v3!
	dupReq := provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, "", "dreaming.md",
		assistantwire.ProvenanceSourceAutomatedRetro, wantCustomAfter,
	).WithLineage(v2.LineageID)
	if err := recordDreamProvenanceDedup(t.Context(), pStore, dupReq, assistantwire.MemoryDreamOperationID(v2.LineageID), wantCustomAfter); err != nil {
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
