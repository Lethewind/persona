package rulebooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// rbLedgerProvStore faithfully simulates both assistant_entries ledger semantics (superseding,
// effective status, idempotency, active-key uniqueness) AND provenance storage for non-PG runs.
// When PERSONA_TEST_DATABASE_URL is set, tests use the REAL PostgreSQL *db.DB directly!
type rbLedgerProvStore struct {
	platform.Store
	mu       sync.Mutex
	entries  []proto.AssistantEntry
	byID     map[string]proto.AssistantEntry
	versions map[assistantwire.ProvenanceArtifactID][]assistantwire.ArtifactProvenanceVersion
	staged   map[assistantwire.ProvenanceStageID]assistantwire.ArtifactProvenanceStaged
	seq      int
}

func newRBLedgerProvStore(base platform.Store) *rbLedgerProvStore {
	return &rbLedgerProvStore{
		Store:    base,
		byID:     map[string]proto.AssistantEntry{},
		versions: map[assistantwire.ProvenanceArtifactID][]assistantwire.ArtifactProvenanceVersion{},
		staged:   map[assistantwire.ProvenanceStageID]assistantwire.ArtifactProvenanceStaged{},
	}
}

func (s *rbLedgerProvStore) VerifyWriterLease(context.Context) error { return nil }

func (s *rbLedgerProvStore) AppendAssistantEntry(_ context.Context, e proto.AssistantEntry) (proto.AssistantEntry, error) {
	w, err := s.WriteAssistantManagedEntry(context.Background(), db.ManagedEntryWrite{Entry: e})
	return w.Entry, err
}

func (s *rbLedgerProvStore) AssistantEntry(_ context.Context, id string) (proto.AssistantEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[id]
	if !ok {
		return proto.AssistantEntry{}, db.ErrEntryNotFound
	}
	return e, nil
}

func (s *rbLedgerProvStore) WriteAssistantManagedEntry(_ context.Context, w db.ManagedEntryWrite) (db.ManagedEntryWritten, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := w.Entry
	db.NormalizeAssistantEntry(&e)
	if err := db.ValidateAssistantEntry(e); err != nil {
		return db.ManagedEntryWritten{Entry: e}, err
	}
	if prev, ok := s.byID[string(e.ID)]; ok {
		return db.ManagedEntryWritten{Entry: prev, Deduplicated: true}, nil
	}
	e.At = time.Now().UTC()
	s.entries = append(s.entries, e)
	s.byID[string(e.ID)] = e
	return db.ManagedEntryWritten{Entry: e, ReplacedIDs: []string{}}, nil
}

func (s *rbLedgerProvStore) ListAssistantEntries(_ context.Context, p proto.AssistantEntriesParams, personal bool) (proto.AssistantEntriesResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	superseded := map[string]proto.AssistantEntryStatus{}
	for _, e := range s.entries {
		if e.Supersedes != "" {
			if e.Status == "wrong" {
				superseded[e.Supersedes] = "wrong"
			} else {
				superseded[e.Supersedes] = "superseded"
			}
		}
	}
	var out []proto.AssistantEntry
	for _, e := range s.entries {
		if !personal && e.Scope.Personal {
			continue
		}
		if p.Type != "" && e.Type != p.Type {
			continue
		}
		if p.Tag != "" && !slices.Contains(e.Tag, p.Tag) {
			continue
		}
		copyE := e
		if st, ok := superseded[string(e.ID)]; ok {
			copyE.Status = st
		}
		out = append(out, copyE)
	}
	return proto.AssistantEntriesResult{Entries: out}, nil
}

func (s *rbLedgerProvStore) AppendArtifactProvenanceVersion(_ context.Context, in db.ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.versions[in.ArtifactID]
	var latestVer int64
	if len(list) > 0 {
		latestVer = list[len(list)-1].Version
	}
	if in.ExpectedVersion > 0 && latestVer != in.ExpectedVersion {
		return assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactVersionConflict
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
		ContentDigest:       db.ArtifactContentDigest(in.ContentText),
		ContentText:         in.ContentText,
		ContentBytes:        int64(len(in.ContentText)),
		RestoredFromVersion: in.RestoredFromVersion,
		Note:                in.Note,
		CreatedAt:           time.Now().UTC(),
	}
	s.versions[in.ArtifactID] = append(list, v)
	return v, nil
}
func (s *rbLedgerProvStore) LatestArtifactProvenanceVersion(_ context.Context, id assistantwire.ProvenanceArtifactID) (assistantwire.ArtifactProvenanceVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.versions[id]
	if len(list) == 0 {
		return assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactProvenanceNotFound
	}
	return list[len(list)-1], nil
}
func (s *rbLedgerProvStore) GetArtifactProvenanceVersion(_ context.Context, id assistantwire.ProvenanceArtifactID, version int64) (assistantwire.ArtifactProvenanceVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.versions[id] {
		if v.Version == version {
			return v, nil
		}
	}
	return assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactProvenanceNotFound
}
func (s *rbLedgerProvStore) ListArtifactProvenanceArtifacts(context.Context, db.ArtifactProvenanceFilter) ([]assistantwire.ArtifactProvenanceVersion, error) {
	return nil, nil
}
func (s *rbLedgerProvStore) ListArtifactProvenanceHistory(_ context.Context, id assistantwire.ProvenanceArtifactID, _ int) ([]assistantwire.ArtifactProvenanceVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.versions[id])
	slices.Reverse(out)
	return out, nil
}
func (s *rbLedgerProvStore) CreateArtifactProvenanceStaged(_ context.Context, in db.ArtifactProvenanceStageCreate) (assistantwire.ArtifactProvenanceStaged, error) {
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
	id := assistantwire.ProvenanceStageID(fmt.Sprintf("stg_rb_%d", s.seq))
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
		LineageID:       in.LineageID,
		Status:          assistantwire.ProvenanceStagePending,
		CreatedAt:       time.Now().UTC(),
	}
	s.staged[id] = st
	return st, nil
}
func (s *rbLedgerProvStore) GetArtifactProvenanceStaged(_ context.Context, id assistantwire.ProvenanceStageID) (assistantwire.ArtifactProvenanceStaged, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.staged[id]
	if !ok {
		return assistantwire.ArtifactProvenanceStaged{}, db.ErrArtifactProvenanceNotFound
	}
	return st, nil
}
func (s *rbLedgerProvStore) ListArtifactProvenanceStaged(_ context.Context, status assistantwire.ProvenanceStageStatus, _ int) ([]assistantwire.ArtifactProvenanceStaged, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []assistantwire.ArtifactProvenanceStaged
	for _, st := range s.staged {
		if status != "" && st.Status != status {
			continue
		}
		st.ProposedContent = ""
		out = append(out, st)
	}
	return out, nil
}
func (s *rbLedgerProvStore) DecideArtifactProvenanceStaged(_ context.Context, id assistantwire.ProvenanceStageID, expected, next assistantwire.ProvenanceStageStatus, by string) (assistantwire.ArtifactProvenanceStaged, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.staged[id]
	if !ok {
		return assistantwire.ArtifactProvenanceStaged{}, db.ErrArtifactProvenanceNotFound
	}
	if st.Status != expected {
		return assistantwire.ArtifactProvenanceStaged{}, db.ErrArtifactStagedAlreadyDecided
	}
	st.Status = next
	st.DecidedBy = by
	s.staged[id] = st
	return st, nil
}
func (s *rbLedgerProvStore) ApproveAndAppendArtifactProvenanceStaged(_ context.Context, id assistantwire.ProvenanceStageID, by string, in db.ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceStaged, assistantwire.ArtifactProvenanceVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.staged[id]
	if !ok {
		return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactProvenanceNotFound
	}
	if st.Status != assistantwire.ProvenanceStagePending {
		return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactStagedAlreadyDecided
	}
	list := s.versions[in.ArtifactID]
	var latestVer int64
	if len(list) > 0 {
		latestVer = list[len(list)-1].Version
	}
	if st.BaseVersion > 0 && latestVer != st.BaseVersion {
		return assistantwire.ArtifactProvenanceStaged{}, assistantwire.ArtifactProvenanceVersion{}, db.ErrArtifactVersionConflict
	}
	st.Status = assistantwire.ProvenanceStageApproved
	st.DecidedBy = by
	s.staged[id] = st
	v := assistantwire.ArtifactProvenanceVersion{
		ArtifactID:    in.ArtifactID,
		Version:       latestVer + 1,
		ArtifactKind:  in.ArtifactKind,
		Scope:         in.Scope,
		Name:          in.Name,
		Source:        in.Source,
		PinnedOwner:   in.PinnedOwner || in.Source.IsOwner(),
		Author:        in.Author,
		ContentDigest: db.ArtifactContentDigest(in.ContentText),
		ContentText:   in.ContentText,
		ContentBytes:  int64(len(in.ContentText)),
		Note:          in.Note,
	}
	s.versions[in.ArtifactID] = append(list, v)
	return st, v, nil
}

type rbProvHost struct {
	*platformtest.FakeBase
	store        platform.Store
	books        []assistantwire.RulebookConfig
	mu           sync.Mutex
	materialized []assistantwire.ViewMaterializeRequest
	nodeErr      error
}

func (h *rbProvHost) Store() platform.Store { return h.store }
func (h *rbProvHost) NodeCall(_ context.Context, _ string, method string, params any, _ any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.nodeErr != nil {
		return h.nodeErr
	}
	if method == assistantwire.MethodViewMaterialize {
		if req, ok := params.(assistantwire.ViewMaterializeRequest); ok {
			h.materialized = append(h.materialized, req)
		}
	}
	return nil
}
func (h *rbProvHost) Running() bool                                                 { return false }
func (h *rbProvHost) StoreInstalled() bool                                          { return true }
func (h *rbProvHost) SavedRulebooks(context.Context) []assistantwire.RulebookConfig { return h.books }
func (h *rbProvHost) SavedFactbooks(context.Context) []assistantwire.FactbookConfig { return nil }
func (h *rbProvHost) SaveRulebooks(context.Context, []assistantwire.RulebookConfig) error {
	return nil
}
func (h *rbProvHost) SaveFactbooks(context.Context, []assistantwire.FactbookConfig) error {
	return nil
}
func (h *rbProvHost) SettingsChanged(context.Context)                            {}
func (h *rbProvHost) OwnMachine(context.Context) string                          { return "box-1" }
func (h *rbProvHost) MainConversation(context.Context) string                    { return "main" }
func (h *rbProvHost) OwnerReader(context.Context, string, string) bool           { return true }
func (h *rbProvHost) IsLeader(context.Context, string) bool                      { return false }
func (h *rbProvHost) DirectionProject(context.Context, string) (string, bool)    { return "", false }
func (h *rbProvHost) EntriesReadAccess(string) (bool, bool)                      { return true, true }
func (h *rbProvHost) EntriesChanged(assistantwire.AssistantEntriesChanged) error { return nil }

type rbNoopRoutes struct{}

func (rbNoopRoutes) Handle(string, http.HandlerFunc) {}

func openRulebookProvStore(t *testing.T, base *platformtest.FakeBase) (platform.Store, provenance.Store) {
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
	s := newRBLedgerProvStore(base.MemStore())
	return s, s
}

func TestRulebookRealLedgerStagingApprovalAndViewLoopRollback(t *testing.T) {
	base := platformtest.NewBase(t)
	platStore, pStore := openRulebookProvStore(t, base)
	cfg := assistantwire.RulebookConfig{
		Slug:  "team-rules",
		Title: "Team Rules",
		Writers: assistantwire.RulebookWriters{
			AppUI: true,
			Roles: []string{"main"},
		},
		Materialize: assistantwire.RulebookMaterialize{
			Enabled:    true,
			MachineID:  "box-1",
			TargetSlug: "team-rules-view",
		},
	}
	h := &rbProvHost{FakeBase: base, store: platStore, books: []assistantwire.RulebookConfig{cfg}}
	c := New(h)
	provSvc := provenance.New(provenance.NewHost(h, rbNoopRoutes{}, nil, nil, nil, c.RestoreSnapshot, nil))

	ownerCtx := assistantwire.WithEntriesWriter(t.Context(), "ext-ui", true)
	agentCtx := assistantwire.WithEntriesWriter(t.Context(), "ext-bot", false)

	// 1. Owner writes Rule A (k1) and Rule B (k2) through real writeRulebookEntry -> full snapshots v1, v2.
	writeRule := func(ctx context.Context, key, text, idem, caller string) (assistantwire.EntriesWriteResult, error) {
		return c.writeRulebookEntry(ctx, assistantwire.EntriesWriteParams{
			CallerSession:  caller,
			IdempotencyKey: idem,
			Entry: proto.AssistantEntry{
				Type: "rule",
				Text: text,
				Rule: &proto.AssistantEntryRule{Rulebook: "team-rules", Key: key},
			},
		}, time.Now().UTC())
	}
	resA, err := writeRule(ownerCtx, "k1", "Be concise.", "owner-a", "")
	if err != nil {
		t.Fatalf("write rule A: %v", err)
	}
	resB, err := writeRule(ownerCtx, "k2", "Always run tests.", "owner-b", "")
	if err != nil {
		t.Fatalf("write rule B: %v", err)
	}

	rbID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindRulebook, "", "team-rules")
	v2, err := pStore.LatestArtifactProvenanceVersion(t.Context(), rbID)
	if err != nil || v2.Version != 2 || !v2.PinnedOwner {
		t.Fatalf("expected owner-pinned v2 snapshot: v2=%+v err=%v", v2, err)
	}
	var snapV2 rulebookSnapshot
	if err := json.Unmarshal([]byte(v2.ContentText), &snapV2); err != nil || snapV2.Format != rulebookSnapshotFormat || len(snapV2.ActiveEntries) != 2 {
		t.Fatalf("v2 snapshot JSON invalid: %+v err=%v", snapV2, err)
	}

	// 2. Enforce mode: idempotent retry of committed write returns Deduplicated without staging!
	t.Setenv(provenance.EnvGuardMode, "enforce")
	dupB, err := writeRule(ownerCtx, "k2", "Always run tests.", "owner-b", "")
	if err != nil || !dupB.Deduplicated || dupB.ID != resB.ID {
		t.Fatalf("idempotent replay: %+v err=%v", dupB, err)
	}

	// 3. Enforce mode: agent writes Rule C -> blocked & staged as rulebook_op_v1; ledger untouched!
	_, err = writeRule(agentCtx, "k3", "Use strict types.", "agent-c", "main")
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "provenance_staged" {
		t.Fatalf("expected provenance_staged, got %v", err)
	}
	stagedPending, err := pStore.ListArtifactProvenanceStaged(t.Context(), assistantwire.ProvenanceStagePending, 10)
	if err != nil || len(stagedPending) != 1 {
		t.Fatalf("staged pending = %+v err=%v", stagedPending, err)
	}
	// Approve staged write -> replays against real ledger; Rule A, B, AND C must ALL be active!
	appResp, err := provSvc.ApproveStaged(t.Context(), stagedPending[0].StageID, assistantwire.ProvenanceStageDecisionRequest{DecidedBy: "owner"})
	if err != nil || appResp.Applied == nil || appResp.Applied.Version != 3 {
		t.Fatalf("approve staged write: resp=%+v err=%v", appResp, err)
	}
	activeAfterC := activeTexts(t, c, "team-rules")
	if !slices.Contains(activeAfterC, "Be concise.") || !slices.Contains(activeAfterC, "Always run tests.") || !slices.Contains(activeAfterC, "Use strict types.") {
		t.Fatalf("approve staged write wiped existing rules! active=%v", activeAfterC)
	}

	// 4. Owner pins v4 (Rule D), then agent withdraws Rule B (reason "outdated") -> staged & approved!
	// Approval MUST withdraw ONLY Rule B — NEVER overwrite the rulebook with "outdated"!
	if _, err := writeRule(ownerCtx, "k4", "Owner pin rule.", "owner-d", ""); err != nil {
		t.Fatalf("write rule D: %v", err)
	}
	_, err = c.withdrawRulebookEntry(agentCtx, assistantwire.EntriesWithdrawParams{
		ID:            resB.ID,
		Status:        assistantwire.EntryWithdrawSuperseded,
		Reason:        "outdated",
		CallerSession: "main",
	})
	if !errors.As(err, &re) || re.Code != "provenance_staged" {
		t.Fatalf("expected provenance_staged on withdraw, got %v", err)
	}
	stagedWithdraw, err := pStore.ListArtifactProvenanceStaged(t.Context(), assistantwire.ProvenanceStagePending, 10)
	if err != nil || len(stagedWithdraw) != 1 {
		t.Fatalf("staged withdraw = %+v err=%v", stagedWithdraw, err)
	}
	if _, err := provSvc.ApproveStaged(t.Context(), stagedWithdraw[0].StageID, assistantwire.ProvenanceStageDecisionRequest{DecidedBy: "owner"}); err != nil {
		t.Fatalf("approve staged withdraw: %v", err)
	}
	activeAfterWithdraw := activeTexts(t, c, "team-rules")
	if slices.Contains(activeAfterWithdraw, "Always run tests.") ||
		!slices.Contains(activeAfterWithdraw, "Be concise.") ||
		!slices.Contains(activeAfterWithdraw, "Use strict types.") ||
		!slices.Contains(activeAfterWithdraw, "Owner pin rule.") {
		t.Fatalf("approve staged withdraw corrupted ledger! active=%v", activeAfterWithdraw)
	}
	h.mu.Lock()
	lastMat := h.materialized[len(h.materialized)-1].ActiveMarkdown
	h.mu.Unlock()
	if strings.Contains(lastMat, "outdated") || !strings.Contains(lastMat, "Be concise.") {
		t.Fatalf("approve withdraw corrupted materialized markdown: %q", lastMat)
	}

	// 5. One-click Rollback to v2 (only Rule A & Rule B active) reconciles ledger + updates views.sent
	// so subsequent ViewLoop / checkRulebookViews tick NEVER reverts the rollback!
	if _, err := provSvc.Rollback(t.Context(), rbID, assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 5,
		TargetVersion:   2,
		Note:            "revert to v2",
	}); err != nil {
		t.Fatalf("rollback to v2: %v", err)
	}
	activeAfterRollback := activeTexts(t, c, "team-rules")
	slices.Sort(activeAfterRollback)
	if !slices.Equal(activeAfterRollback, []string{"Always run tests.", "Be concise."}) {
		t.Fatalf("ledger after rollback to v2 = %v, want [Always run tests., Be concise.]", activeAfterRollback)
	}
	h.mu.Lock()
	matCountAfterRollback := len(h.materialized)
	rbMat := h.materialized[matCountAfterRollback-1]
	h.mu.Unlock()
	if rbMat.Reason != "rollback" || !strings.Contains(rbMat.ActiveMarkdown, "Always run tests.") || strings.Contains(rbMat.ActiveMarkdown, "Use strict types.") {
		t.Fatalf("materialized rollback view = %+v", rbMat)
	}

	// Simulate ViewLoop periodic check (force=false): digest matches views.sent -> ZERO extra pushes!
	c.checkRulebookViews(t.Context())
	h.mu.Lock()
	matCountAfterTick := len(h.materialized)
	h.mu.Unlock()
	if matCountAfterTick != matCountAfterRollback {
		t.Fatalf("ViewLoop tick re-pushed after rollback! count=%d want=%d", matCountAfterTick, matCountAfterRollback)
	}
	// Even a forced ViewLoop push renders the EXACT same rolled-back markdown from the reconciled ledger!
	c.pushRulebookView(t.Context(), "team-rules", rulebookViewChange, true)
	h.mu.Lock()
	forcedMat := h.materialized[len(h.materialized)-1]
	h.mu.Unlock()
	if forcedMat.ActiveMarkdown != rbMat.ActiveMarkdown {
		t.Fatalf("ViewLoop force push reverted rollback!\ngot:  %q\nwant: %q", forcedMat.ActiveMarkdown, rbMat.ActiveMarkdown)
	}

	// 6. Unknown slug MUST return ErrNotFound (never silent nil)!
	if _, err := c.RestoreSnapshot(t.Context(), "no-such-rulebook", v2.ContentText); !errors.Is(err, provenance.ErrNotFound) {
		t.Fatalf("unknown slug RestoreSnapshot: err=%v, want ErrNotFound", err)
	}

	// 7. Offline materialized node: Rollback AND ApproveStaged commit PG entries, record provenance,
	// succeed (200), clear views.sent[slug] + queue pending, and ViewLoop catches up once online!
	h.mu.Lock()
	h.nodeErr = apierr.ErrOffline
	matCountBeforeOffline := len(h.materialized)
	h.mu.Unlock()

	rbOff, err := provSvc.Rollback(t.Context(), rbID, assistantwire.ProvenanceRollbackRequest{
		ExpectedVersion: 6,
		TargetVersion:   1,
		Note:            "offline rollback to v1",
	})
	if err != nil || rbOff.Version.Version != 7 || rbOff.Version.RestoredFromVersion != 1 {
		t.Fatalf("offline rulebook rollback must succeed after PG commit: resp=%+v err=%v", rbOff, err)
	}
	if active := activeTexts(t, c, "team-rules"); !slices.Equal(active, []string{"Be concise."}) {
		t.Fatalf("ledger after offline rollback = %v, want [Be concise.]", active)
	}
	c.views.mu.Lock()
	_, sentPresent := c.views.sent["team-rules"]
	_, pendingPresent := c.views.pending["box-1"]["team-rules"]
	c.views.mu.Unlock()
	if sentPresent || !pendingPresent {
		t.Fatalf("offline rollback must clear views.sent and queue pending: sentPresent=%v pendingPresent=%v", sentPresent, pendingPresent)
	}

	// Bring node back online -> next ViewLoop tick (force=false) materializes the rolled-back v1!
	h.mu.Lock()
	h.nodeErr = nil
	h.mu.Unlock()
	c.checkRulebookViews(t.Context())
	h.mu.Lock()
	matCountAfterCatchup := len(h.materialized)
	catchupMat := h.materialized[matCountAfterCatchup-1]
	h.mu.Unlock()
	if matCountAfterCatchup != matCountBeforeOffline+1 || !strings.Contains(catchupMat.ActiveMarkdown, "Be concise.") || strings.Contains(catchupMat.ActiveMarkdown, "Always run tests.") {
		t.Fatalf("ViewLoop catch-up after offline rollback failed: count=%d->%d md=%q", matCountBeforeOffline, matCountAfterCatchup, catchupMat.ActiveMarkdown)
	}

	// Same offline honesty check for ApproveStaged (with proto.CodeNoMachine error too!).
	_, err = writeRule(agentCtx, "k5", "Offline approved rule.", "agent-offline-approve", "main")
	if !errors.As(err, &re) || re.Code != "provenance_staged" {
		t.Fatalf("expected provenance_staged for offline approve test, got %v", err)
	}
	pendingForOffApp, err := pStore.ListArtifactProvenanceStaged(t.Context(), assistantwire.ProvenanceStagePending, 10)
	if err != nil || len(pendingForOffApp) != 1 {
		t.Fatalf("pending staged = %+v err=%v", pendingForOffApp, err)
	}
	h.mu.Lock()
	h.nodeErr = &rpc.Error{Code: proto.CodeNoMachine, Message: "no machine"}
	matBeforeOffApp := len(h.materialized)
	h.mu.Unlock()
	appOff, err := provSvc.ApproveStaged(t.Context(), pendingForOffApp[0].StageID, assistantwire.ProvenanceStageDecisionRequest{DecidedBy: "owner"})
	if err != nil || appOff.Applied == nil || appOff.Applied.Version != 8 {
		t.Fatalf("offline rulebook ApproveStaged must succeed after PG commit: resp=%+v err=%v", appOff, err)
	}
	if active := activeTexts(t, c, "team-rules"); !slices.Contains(active, "Offline approved rule.") {
		t.Fatalf("ledger after offline approve missing rule: %v", active)
	}
	h.mu.Lock()
	h.nodeErr = nil
	h.mu.Unlock()
	c.checkRulebookViews(t.Context())
	h.mu.Lock()
	matAfterOffApp := len(h.materialized)
	appCatchupMat := h.materialized[matAfterOffApp-1]
	h.mu.Unlock()
	if matAfterOffApp != matBeforeOffApp+1 || !strings.Contains(appCatchupMat.ActiveMarkdown, "Offline approved rule.") {
		t.Fatalf("ViewLoop catch-up after offline approve failed: count=%d->%d md=%q", matBeforeOffApp, matAfterOffApp, appCatchupMat.ActiveMarkdown)
	}
	_ = resA
}

func TestRulebookEnforceIdempotentPendingStageReuse(t *testing.T) {
	base := platformtest.NewBase(t)
	platStore, pStore := openRulebookProvStore(t, base)
	cfg := assistantwire.RulebookConfig{
		Slug:  "idem-rules",
		Title: "Idempotent Rules",
		Writers: assistantwire.RulebookWriters{
			AppUI: true,
			Roles: []string{"main"},
		},
	}
	h := &rbProvHost{FakeBase: base, store: platStore, books: []assistantwire.RulebookConfig{cfg}}
	c := New(h)

	ownerCtx := assistantwire.WithEntriesWriter(t.Context(), "ext-ui", true)
	agentCtx := assistantwire.WithEntriesWriter(t.Context(), "ext-bot", false)

	// Owner seeds 2 rules (owner-pinned v2).
	w1, err := c.writeRulebookEntry(ownerCtx, assistantwire.EntriesWriteParams{
		IdempotencyKey: "seed-1",
		Entry:          proto.AssistantEntry{Type: "rule", Text: "Rule one.", Rule: &proto.AssistantEntryRule{Rulebook: "idem-rules", Key: "r1"}},
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	w2, err := c.writeRulebookEntry(ownerCtx, assistantwire.EntriesWriteParams{
		IdempotencyKey: "seed-2",
		Entry:          proto.AssistantEntry{Type: "rule", Text: "Rule two.", Rule: &proto.AssistantEntryRule{Rulebook: "idem-rules", Key: "r2"}},
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	// Enforce mode: retrying the SAME nonempty idempotency_key for write returns the EXACT SAME StageID and leaves 1 pending row.
	t.Setenv(provenance.EnvGuardMode, "enforce")
	var re1, re2 *rpc.Error
	_, err1 := c.writeRulebookEntry(agentCtx, assistantwire.EntriesWriteParams{
		CallerSession:  "main",
		IdempotencyKey: "agent-write-retry",
		Entry:          proto.AssistantEntry{Type: "rule", Text: "Agent rule.", Rule: &proto.AssistantEntryRule{Rulebook: "idem-rules", Key: "r3"}},
	}, time.Now().UTC())
	_, err2 := c.writeRulebookEntry(agentCtx, assistantwire.EntriesWriteParams{
		CallerSession:  "main",
		IdempotencyKey: "agent-write-retry",
		Entry:          proto.AssistantEntry{Type: "rule", Text: "Agent rule.", Rule: &proto.AssistantEntryRule{Rulebook: "idem-rules", Key: "r3"}},
	}, time.Now().UTC())
	if !errors.As(err1, &re1) || !errors.As(err2, &re2) || re1.Code != "provenance_staged" || re2.Code != "provenance_staged" {
		t.Fatalf("expected provenance_staged on both retries: err1=%v err2=%v", err1, err2)
	}
	if re1.Message != re2.Message {
		t.Fatalf("idempotent write retry created different stage: first=%q second=%q", re1.Message, re2.Message)
	}
	pendingWrite, err := pStore.ListArtifactProvenanceStaged(t.Context(), assistantwire.ProvenanceStagePending, 20)
	if err != nil || len(pendingWrite) != 1 {
		t.Fatalf("expected strictly 1 pending staged row after write retry, got %d (%+v) err=%v", len(pendingWrite), pendingWrite, err)
	}

	// Enforce mode: retrying the SAME nonempty idempotency_key for withdraw returns the EXACT SAME StageID and adds only 1 row!
	var wr1, wr2 *rpc.Error
	_, wErr1 := c.withdrawRulebookEntry(agentCtx, assistantwire.EntriesWithdrawParams{
		ID:             w1.ID,
		Status:         assistantwire.EntryWithdrawSuperseded,
		Reason:         "stale rule",
		IdempotencyKey: "agent-withdraw-retry",
		CallerSession:  "main",
	})
	_, wErr2 := c.withdrawRulebookEntry(agentCtx, assistantwire.EntriesWithdrawParams{
		ID:             w1.ID,
		Status:         assistantwire.EntryWithdrawSuperseded,
		Reason:         "stale rule",
		IdempotencyKey: "agent-withdraw-retry",
		CallerSession:  "main",
	})
	if !errors.As(wErr1, &wr1) || !errors.As(wErr2, &wr2) || wr1.Code != "provenance_staged" || wr2.Code != "provenance_staged" {
		t.Fatalf("expected provenance_staged on withdraw retries: err1=%v err2=%v", wErr1, wErr2)
	}
	if wr1.Message != wr2.Message {
		t.Fatalf("idempotent withdraw retry created different stage: first=%q second=%q", wr1.Message, wr2.Message)
	}
	pendingAfterWithdraw, err := pStore.ListArtifactProvenanceStaged(t.Context(), assistantwire.ProvenanceStagePending, 20)
	if err != nil || len(pendingAfterWithdraw) != 2 {
		t.Fatalf("expected strictly 2 pending rows (1 write + 1 withdraw), got %d err=%v", len(pendingAfterWithdraw), err)
	}

	// Reusing the SAME withdraw idempotency_key against a DIFFERENT target entry returns Conflict!
	var conflictErr *rpc.Error
	_, cErr := c.withdrawRulebookEntry(agentCtx, assistantwire.EntriesWithdrawParams{
		ID:             w2.ID,
		Status:         assistantwire.EntryWithdrawSuperseded,
		Reason:         "wrong target",
		IdempotencyKey: "agent-withdraw-retry",
		CallerSession:  "main",
	})
	if !errors.As(cErr, &conflictErr) || conflictErr.Code != assistantwire.CodeConflict {
		t.Fatalf("reused withdraw idempotency_key on different target: err=%v, want conflict", cErr)
	}
}

func TestRulebookApproveCrossRulebookIdempotencyConflict(t *testing.T) {
	base := platformtest.NewBase(t)
	platStore, pStore := openRulebookProvStore(t, base)
	books := []assistantwire.RulebookConfig{
		{Slug: "rb-a", Title: "Rulebook A", Writers: assistantwire.RulebookWriters{AppUI: true, Roles: []string{"main"}}},
		{Slug: "rb-b", Title: "Rulebook B", Writers: assistantwire.RulebookWriters{AppUI: true, Roles: []string{"main"}}},
	}
	h := &rbProvHost{FakeBase: base, store: platStore, books: books}
	c := New(h)
	provSvc := provenance.New(provenance.NewHost(h, rbNoopRoutes{}, nil, nil, nil, c.RestoreSnapshot, nil))

	ownerCtx := assistantwire.WithEntriesWriter(t.Context(), "ext-ui", true)
	agentCtx := assistantwire.WithEntriesWriter(t.Context(), "ext-bot", false)

	// Owner pins both rb-a and rb-b (v1 each).
	for _, slug := range []string{"rb-a", "rb-b"} {
		if _, err := c.writeRulebookEntry(ownerCtx, assistantwire.EntriesWriteParams{
			IdempotencyKey: "seed-" + slug,
			Entry:          proto.AssistantEntry{Type: "rule", Text: "Owner pin " + slug, Rule: &proto.AssistantEntryRule{Rulebook: slug, Key: "k0"}},
		}, time.Now().UTC()); err != nil {
			t.Fatalf("seed %s: %v", slug, err)
		}
	}

	// Enforce mode: agent stages the SAME idempotency_key across BOTH rb-a and rb-b!
	t.Setenv(provenance.EnvGuardMode, "enforce")
	for _, slug := range []string{"rb-a", "rb-b"} {
		_, err := c.writeRulebookEntry(agentCtx, assistantwire.EntriesWriteParams{
			CallerSession:  "main",
			IdempotencyKey: "shared-cross-rb-key",
			Entry:          proto.AssistantEntry{Type: "rule", Text: "Cross write " + slug, Rule: &proto.AssistantEntryRule{Rulebook: slug, Key: "k1"}},
		}, time.Now().UTC())
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "provenance_staged" {
			t.Fatalf("stage %s: err=%v, want provenance_staged", slug, err)
		}
	}

	pending, err := pStore.ListArtifactProvenanceStaged(t.Context(), assistantwire.ProvenanceStagePending, 10)
	if err != nil || len(pending) != 2 {
		t.Fatalf("expected 2 pending stages, got %+v err=%v", pending, err)
	}
	var stageA, stageB assistantwire.ProvenanceStageID
	for _, st := range pending {
		if st.Name == "rb-a" {
			stageA = st.StageID
		} else if st.Name == "rb-b" {
			stageB = st.StageID
		}
	}
	if stageA == "" || stageB == "" {
		t.Fatalf("missing stages: A=%q B=%q", stageA, stageB)
	}

	// Approving rb-a succeeds (commits shared entry ID to rb-a).
	if _, err := provSvc.ApproveStaged(t.Context(), stageA, assistantwire.ProvenanceStageDecisionRequest{DecidedBy: "owner"}); err != nil {
		t.Fatalf("approve rb-a: %v", err)
	}
	// Approving rb-b with the same deduplicated entry ID belonging to rb-a MUST return ErrConflict!
	if _, err := provSvc.ApproveStaged(t.Context(), stageB, assistantwire.ProvenanceStageDecisionRequest{DecidedBy: "owner"}); !errors.Is(err, provenance.ErrConflict) {
		t.Fatalf("approve cross-rulebook duplicate stageB: err=%v, want provenance.ErrConflict", err)
	}
	stB, err := pStore.GetArtifactProvenanceStaged(t.Context(), stageB)
	if err != nil || stB.Status != assistantwire.ProvenanceStagePending {
		t.Fatalf("conflicted stageB must stay pending: %+v err=%v", stB, err)
	}
	vB, err := pStore.LatestArtifactProvenanceVersion(t.Context(), rulebookArtifactID("rb-b"))
	if err != nil || vB.Version != 1 {
		t.Fatalf("conflicted rb-b must remain at v1: %+v err=%v", vB, err)
	}

	// If c.Entries fails inside materializeRulebookNow (e.g. canceled context against real PG), views.sent[slug] is cleared.
	if os.Getenv("PERSONA_TEST_DATABASE_URL") != "" {
		matCfg := books[0]
		matCfg.Materialize = assistantwire.RulebookMaterialize{Enabled: true, MachineID: "box-1", TargetSlug: "rb-a-view"}
		c.views.mu.Lock()
		if c.views.sent == nil {
			c.views.sent = map[string]string{}
		}
		c.views.sent["rb-a"] = "stale-digest"
		c.views.mu.Unlock()
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := c.materializeRulebookNow(canceledCtx, matCfg, "rollback"); err == nil {
			t.Fatal("expected canceled materializeRulebookNow to fail on c.Entries")
		}
		c.views.mu.Lock()
		_, stillSent := c.views.sent["rb-a"]
		c.views.mu.Unlock()
		if stillSent {
			t.Fatal("failed c.Entries in materializeRulebookNow must clear stale views.sent[slug]")
		}
	}
}

func activeTexts(t *testing.T, c *Component, slug string) []string {
	t.Helper()
	entries, err := c.Entries(t.Context(), slug, true)
	if err != nil {
		t.Fatalf("Entries(%s): %v", slug, err)
	}
	now := time.Now()
	var out []string
	for _, e := range entries {
		if e.Rule != nil && e.Rule.Rulebook == slug && Active(e, now) {
			out = append(out, e.Text)
		}
	}
	return out
}
