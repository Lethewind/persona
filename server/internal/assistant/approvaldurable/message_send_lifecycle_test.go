package approvaldurable

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type lifecycleMemStore struct {
	*platformtest.MemStore
	rows           map[string]db.PreparedApprovalLifecycle
	records        map[string]*db.InteractionRecord
	logical        map[[2]string]*db.LogicalConversation
	sent           []db.SentAsUser
	finishedRoutes []string
	getLCErr       error
	getRecErr      error
}

var (
	_ preparedApprovalLifecycleStore = (*lifecycleMemStore)(nil)
	_ interactionRecords             = (*lifecycleMemStore)(nil)
	_ logicalConversationReader      = (*lifecycleMemStore)(nil)
	_ sentAsUserInteractionReader    = (*lifecycleMemStore)(nil)
	_ logicalInteractionFinisher     = (*lifecycleMemStore)(nil)
)

func newLifecycleMemStore() *lifecycleMemStore {
	return &lifecycleMemStore{
		MemStore: &platformtest.MemStore{},
		rows:     map[string]db.PreparedApprovalLifecycle{},
		records:  map[string]*db.InteractionRecord{},
		logical:  map[[2]string]*db.LogicalConversation{},
	}
}

func (s *lifecycleMemStore) SavePreparedApproval(ctx context.Context, id string, createdAt, expiresAt time.Time, family, toolName, machineID, sessionID, token string, envelope []byte) error {
	return s.SavePreparedApprovalTracked(ctx, db.PreparedApprovalLifecycle{
		InteractionID: id, CreatedAt: createdAt, ExpiresAt: expiresAt,
		Family: family, ToolName: toolName, MachineID: machineID, SessionID: sessionID,
		IdempotencyToken: token, Envelope: envelope,
	})
}

func (s *lifecycleMemStore) SavePreparedApprovalTracked(_ context.Context, rec db.PreparedApprovalLifecycle) error {
	if old, ok := s.rows[rec.InteractionID]; ok {
		if old.State == db.PreparedApprovalComposing || old.State == db.PreparedApprovalPending || old.State == db.PreparedApprovalExecuting || old.State == db.PreparedApprovalWithdrawn || !old.CreatedAt.Before(rec.CreatedAt) {
			return errors.New("already active, withdrawn, or newer")
		}
	}
	rec.State = db.PreparedApprovalPending
	rec.Envelope = slices.Clone(rec.Envelope)
	s.rows[rec.InteractionID] = rec
	return nil
}

func (s *lifecycleMemStore) ReservePreparedApprovalComposing(_ context.Context, rec db.PreparedApprovalLifecycle) error {
	if _, exists := s.rows[rec.InteractionID]; exists {
		return errors.New("already exists")
	}
	rec.State = db.PreparedApprovalComposing
	if len(rec.Envelope) == 0 {
		rec.Envelope = []byte(`{}`)
	}
	s.rows[rec.InteractionID] = rec
	return nil
}

func (s *lifecycleMemStore) CancelComposingPreparedApproval(_ context.Context, id string, createdAt time.Time) (bool, error) {
	rec, ok := s.rows[id]
	if !ok || !sameTimestampMicro(rec.CreatedAt, createdAt) || rec.State != db.PreparedApprovalComposing {
		return false, nil
	}
	rec.State = db.PreparedApprovalCancelled
	s.rows[id] = rec
	return true, nil
}

func (s *lifecycleMemStore) PromotePreparedApprovalFromComposing(_ context.Context, id string, createdAt, expiresAt time.Time, envelope []byte) (bool, string, error) {
	rec, ok := s.rows[id]
	if !ok || !sameTimestampMicro(rec.CreatedAt, createdAt) {
		return false, "", nil
	}
	if rec.State != db.PreparedApprovalComposing {
		return false, rec.State, nil
	}
	rec.State = db.PreparedApprovalPending
	rec.ExpiresAt = expiresAt.UTC()
	rec.Envelope = slices.Clone(envelope)
	s.rows[id] = rec
	return true, rec.State, nil
}

func (s *lifecycleMemStore) UpdatePreparedApprovalExpiry(_ context.Context, id string, _, expiresAt time.Time, envelope []byte) error {
	rec := s.rows[id]
	rec.ExpiresAt = expiresAt.UTC()
	rec.Envelope = slices.Clone(envelope)
	s.rows[id] = rec
	return nil
}

func (s *lifecycleMemStore) GetPreparedApproval(_ context.Context, id string) (string, time.Time, time.Time, []byte, bool, error) {
	rec, ok := s.rows[id]
	return rec.State, rec.CreatedAt, rec.ExpiresAt, slices.Clone(rec.Envelope), ok, nil
}

func (s *lifecycleMemStore) ClaimPreparedApprovalExecution(_ context.Context, id string, _, now time.Time) (bool, string, error) {
	rec, ok := s.rows[id]
	if !ok {
		return false, "", nil
	}
	if rec.State != db.PreparedApprovalPending || !rec.ExpiresAt.After(now) {
		return false, rec.State, nil
	}
	rec.State = db.PreparedApprovalExecuting
	s.rows[id] = rec
	return true, rec.State, nil
}

func (s *lifecycleMemStore) FinishPreparedApproval(_ context.Context, id string, _ time.Time, state string) error {
	rec, ok := s.rows[id]
	if !ok {
		return nil
	}
	switch rec.State {
	case db.PreparedApprovalComposing, db.PreparedApprovalPending, db.PreparedApprovalExecuting:
		rec.State = state
		s.rows[id] = rec
	}
	return nil
}

func (s *lifecycleMemStore) ScanPreparedApprovalsByState(_ context.Context, state string, visit func(string, time.Time, time.Time, []byte) error) error {
	for _, id := range slices.Sorted(maps.Keys(s.rows)) {
		if rec := s.rows[id]; rec.State == state {
			if err := visit(id, rec.CreatedAt, rec.ExpiresAt, slices.Clone(rec.Envelope)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *lifecycleMemStore) WithdrawPreparedApproval(_ context.Context, id, reason string, now time.Time) (bool, db.PreparedApprovalLifecycle, bool, error) {
	rec, ok := s.rows[id]
	if !ok {
		return false, db.PreparedApprovalLifecycle{}, false, nil
	}
	if rec.State == db.PreparedApprovalComposing || (rec.State == db.PreparedApprovalPending && rec.ExpiresAt.After(now)) {
		rec.State = db.PreparedApprovalWithdrawn
		rec.WithdrawReason = reason
		rec.UpdatedAt = now.UTC()
		s.rows[id] = rec
		return true, rec, true, nil
	}
	return false, rec, true, nil
}

func (s *lifecycleMemStore) GetPreparedApprovalLifecycle(_ context.Context, id string) (db.PreparedApprovalLifecycle, bool, error) {
	if s.getLCErr != nil {
		return db.PreparedApprovalLifecycle{}, false, s.getLCErr
	}
	rec, ok := s.rows[id]
	return rec, ok, nil
}

func (s *lifecycleMemStore) FindActiveMessageSendByOrigin(_ context.Context, lms []string, ls, targetKey, draftHash, sendID string, now time.Time) (*db.PreparedApprovalLifecycle, *db.PreparedApprovalLifecycle, error) {
	if len(lms) == 0 || ls == "" {
		return nil, nil, nil
	}
	var bySend, byHash *db.PreparedApprovalLifecycle
	for _, id := range slices.Sorted(maps.Keys(s.rows)) {
		rec := s.rows[id]
		if rec.Family != approvalops.FamilyMessageSend || !slices.Contains(lms, rec.LogicalMachine) || rec.LogicalSession != ls {
			continue
		}
		if sendID != "" && rec.SendID == sendID {
			cp := rec
			if bySend == nil || rec.CreatedAt.After(bySend.CreatedAt) {
				bySend = &cp
			}
		}
		active := rec.State == db.PreparedApprovalComposing || (rec.State == db.PreparedApprovalPending && rec.ExpiresAt.After(now))
		if active && targetKey != "" && draftHash != "" && rec.TargetKey == targetKey && rec.DraftPayloadHash == draftHash {
			cp := rec
			if byHash == nil || rec.CreatedAt.After(byHash.CreatedAt) {
				byHash = &cp
			}
		}
	}
	return bySend, byHash, nil
}

func (s *lifecycleMemStore) ListActiveMessageSendApprovalsForOrigin(_ context.Context, lms []string, ls string, now time.Time, limit int) ([]db.PreparedApprovalLifecycle, error) {
	var out []db.PreparedApprovalLifecycle
	for _, id := range slices.Sorted(maps.Keys(s.rows)) {
		rec := s.rows[id]
		if rec.Family != approvalops.FamilyMessageSend || !slices.Contains(lms, rec.LogicalMachine) || rec.LogicalSession != ls {
			continue
		}
		if rec.State == db.PreparedApprovalComposing || (rec.State == db.PreparedApprovalPending && rec.ExpiresAt.After(now)) {
			out = append(out, rec)
		}
	}
	slices.SortFunc(out, func(a, b db.PreparedApprovalLifecycle) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.InteractionID, a.InteractionID)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *lifecycleMemStore) InteractionRecord(_ context.Context, id string) (*db.InteractionRecord, error) {
	if s.getRecErr != nil {
		return nil, s.getRecErr
	}
	return s.records[id], nil
}

func (s *lifecycleMemStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	return s.logical[[2]string{machine, session}], nil
}

func (s *lifecycleMemStore) FinishConversationInteraction(_ context.Context, id string) error {
	s.finishedRoutes = append(s.finishedRoutes, id)
	return nil
}

func (s *lifecycleMemStore) SentAsUsersForInteractions(_ context.Context, ids []string, _ time.Time) ([]db.SentAsUser, error) {
	var out []db.SentAsUser
	for _, row := range s.sent {
		for _, id := range ids {
			if strings.Contains(string(row.LetThrough), id) {
				out = append(out, row)
				break
			}
		}
	}
	return out, nil
}

func TestLogicalOriginAuthAcrossRotationAliasesAndDeleted(t *testing.T) {
	h := newFakeHost(t)
	st := newLifecycleMemStore()
	h.SetStore(st)
	c := New(h)
	ctx := context.Background()

	conv := &db.LogicalConversation{
		MachineID: "mac-canon",
		SessionID: "conv-root",
		Segments: []logwire.Segment{
			{ID: "seg-1", MachineID: "mac-canon", SessionID: "conv-root", State: "frozen"},
			{ID: "seg-2", MachineID: "mac-alias", SessionID: "seg-active", State: "active"},
		},
	}
	st.logical[[2]string{"mac-canon", "conv-root"}] = conv
	st.logical[[2]string{"mac-alias", "seg-active"}] = conv
	st.logical[[2]string{"mac-canon", "deleted-conv"}] = &db.LogicalConversation{MachineID: "mac-canon", SessionID: "deleted-conv", Deleted: true}

	aliases := func(m string) []string {
		if m == "mac-canon" || m == "mac-alias" {
			return []string{"mac-alias", "mac-canon"}
		}
		return []string{m}
	}

	// Active segment on physical alias resolves to logical root.
	lm, ls, ok := c.ResolveCallerLogicalOrigin(ctx, "mac-alias", "seg-active", aliases)
	if !ok || lm != "mac-canon" || ls != "conv-root" {
		t.Fatalf("active segment caller = (%q, %q, %v), want (mac-canon, conv-root, true)", lm, ls, ok)
	}
	// Retired physical segment calling directly is rejected.
	if _, _, ok := c.ResolveCallerLogicalOrigin(ctx, "mac-canon", "conv-root", aliases); ok {
		t.Fatal("retired physical segment was allowed")
	}
	// Deleted logical conversation is rejected.
	if _, _, ok := c.ResolveCallerLogicalOrigin(ctx, "mac-canon", "deleted-conv", aliases); ok {
		t.Fatal("deleted logical conversation was allowed")
	}
	// Pre-migration card created on retired segment resolves to the same logical root!
	clm, cls, ok := c.ResolveCardLogicalOrigin(ctx, "mac-canon", "conv-root", "", "", aliases)
	if !ok || !SameLogicalOrigin(lm, ls, clm, cls, aliases) {
		t.Fatalf("card origin (%q, %q, %v) did not match rotated active caller (%q, %q)", clm, cls, ok, lm, ls)
	}
}

func TestComposingAntiResurrectionClaimWithdrawnAndReconcile(t *testing.T) {
	h := newFakeHost(t)
	st := newLifecycleMemStore()
	h.SetStore(st)
	c := New(h)
	ctx := context.Background()

	created := time.Now().UTC().Truncate(time.Microsecond)
	expires := created.Add(time.Hour)
	ix, d := sendCard(t, "ix_comp_1", created, expires)
	op := approvalops.Operation{Durable: d}

	if err := c.ReserveComposing(ctx, ix, "m1", "s1", MessageSendTargetKey("larkcli", "oc_g1", "", false, ""), "hash-1", "obe_11111111111111111111111111111111", "outbound:k1"); err != nil {
		t.Fatalf("ReserveComposing: %v", err)
	}
	won, row, found, err := c.WithdrawCAS(ctx, ix.ID, "changed mind", created.Add(time.Second))
	if err != nil || !won || !found || row.State != db.PreparedApprovalWithdrawn {
		t.Fatalf("WithdrawCAS = (won=%v, found=%v, state=%q, err=%v)", won, found, row.State, err)
	}
	if _, ok, err := c.PromoteOrPersist(ctx, ix, op, nil); !errors.Is(err, ErrWithdrawn) || ok {
		t.Fatalf("PromoteOrPersist after withdraw = (ok=%v, err=%v), want ErrWithdrawn", ok, err)
	}
	if err := c.Claim(ctx, ix, d); !errors.Is(err, ErrWithdrawn) || !errors.Is(err, approvalops.ErrNotApplied) {
		t.Fatalf("Claim on withdrawn = %v, want ErrWithdrawn + ErrNotApplied", err)
	}

	// ReconcileInterrupted cancels orphaned composing rows and aborts their journal, skipping live composing IDs.
	liveIx, _ := sendCard(t, "ix_comp_live", created.Add(2*time.Second), expires)
	if err := c.ReserveComposing(ctx, liveIx, "m1", "s1", "tk", "h-live", "", "outbound:live"); err != nil {
		t.Fatal(err)
	}
	orphanIx, _ := sendCard(t, "ix_comp_orphan", created.Add(3*time.Second), expires)
	st.rows[orphanIx.ID] = db.PreparedApprovalLifecycle{
		InteractionID: orphanIx.ID, CreatedAt: orphanIx.CreatedAt, ExpiresAt: expires,
		Family: approvalops.FamilyMessageSend, ToolName: "message_send",
		MachineID: "m1", SessionID: "s1", State: db.PreparedApprovalComposing,
		IdempotencyToken: "outbound:orphan:" + orphanIx.ID,
	}
	var aborted []string
	c.ReconcileInterruptedWithAbort(ctx, func(_ context.Context, ix proto.Interaction) {
		aborted = append(aborted, ix.ID)
	})
	if st.rows[liveIx.ID].State != db.PreparedApprovalComposing {
		t.Fatalf("live composing row mutated to %q", st.rows[liveIx.ID].State)
	}
	if st.rows[orphanIx.ID].State != db.PreparedApprovalCancelled {
		t.Fatalf("orphan composing row state = %q, want cancelled", st.rows[orphanIx.ID].State)
	}
	if len(aborted) != 1 || aborted[0] != orphanIx.ID {
		t.Fatalf("aborted composing journals = %v, want [%s]", aborted, orphanIx.ID)
	}
}

func TestClassifyEndedMessageSendAndCoalescingAndSelfView(t *testing.T) {
	h := newFakeHost(t)
	st := newLifecycleMemStore()
	h.SetStore(st)
	c := New(h)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// Already sent reads outbound_event_id from row, envelope fallback, or SentAsUsersForInteractions fallback.
	st.sent = []db.SentAsUser{{
		LetThrough: json.RawMessage(`{"interaction_id":"ix_sent_ledger","outbound_event_id":"obe_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`),
	}}
	for _, tc := range []struct {
		name      string
		id        string
		row       db.PreparedApprovalLifecycle
		wantState string
		wantEvent string
		wantIdem  bool
	}{
		{"withdrawn", "ix_w", db.PreparedApprovalLifecycle{State: db.PreparedApprovalWithdrawn, WithdrawReason: "obsolete"}, WithdrawStatusWithdrawn, "", true},
		{"sent_col", "ix_sc", db.PreparedApprovalLifecycle{State: db.PreparedApprovalCompleted, OutboundEventID: "obe_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}, WithdrawStatusAlreadySent, "obe_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", false},
		{"sent_ledger", "ix_sent_ledger", db.PreparedApprovalLifecycle{State: db.PreparedApprovalCompleted}, WithdrawStatusAlreadySent, "obe_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", false},
		{"executing", "ix_ex", db.PreparedApprovalLifecycle{State: db.PreparedApprovalExecuting}, WithdrawStatusExecutionInProgress, "", false},
		{"failed", "ix_fail", db.PreparedApprovalLifecycle{State: db.PreparedApprovalFailed}, WithdrawStatusExecutionUncertain, "", false},
		{"denied", "ix_den", db.PreparedApprovalLifecycle{State: db.PreparedApprovalDenied}, WithdrawStatusAlreadyDenied, "", false},
		{"expired_pending", "ix_ep", db.PreparedApprovalLifecycle{State: db.PreparedApprovalPending, ExpiresAt: now.Add(-time.Second)}, WithdrawStatusExpired, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := c.ClassifyEndedMessageSend(ctx, tc.id, &tc.row, nil, now)
			if err != nil {
				t.Fatalf("ClassifyEndedMessageSend error: %v", err)
			}
			var parsed map[string]any
			if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
				t.Fatalf("json %q: %v", raw, err)
			}
			if parsed["status"] != tc.wantState {
				t.Fatalf("status = %v, want %q (%s)", parsed["status"], tc.wantState, raw)
			}
			if tc.wantEvent != "" && parsed["outbound_event_id"] != tc.wantEvent {
				t.Fatalf("outbound_event_id = %v, want %q", parsed["outbound_event_id"], tc.wantEvent)
			}
			if tc.wantIdem && parsed["idempotent"] != true {
				t.Fatalf("expected idempotent=true in %s", raw)
			}
		})
	}

	// D2 coalescing rules.
	tk := MessageSendTargetKey("larkcli", "oc_group", "", false, "")
	st.rows["ix_active"] = db.PreparedApprovalLifecycle{
		InteractionID: "ix_active", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Family: approvalops.FamilyMessageSend, ToolName: "message_send",
		LogicalMachine: "m1", LogicalSession: "s1", TargetKey: tk,
		DraftPayloadHash: "hash-A", SendID: "outbound:k1", State: db.PreparedApprovalPending,
	}
	aliases := func(m string) []string {
		if m == "m1-alias" || m == "m1" {
			return []string{"m1-alias", "m1"}
		}
		return []string{m}
	}
	// Same key + same hash (including via machine alias P3-1) -> coalesce.
	gotID, err := c.CheckMessageSendCoalesce(ctx, "m1-alias", "s1", tk, "hash-A", "outbound:k1", now, aliases, nil)
	if err != nil || gotID != "ix_active" {
		t.Fatalf("same key/hash via alias = (%q, %v), want ix_active", gotID, err)
	}
	// Same key + different hash without clarification -> conflict error.
	if _, err := c.CheckMessageSendCoalesce(ctx, "m1", "s1", tk, "hash-B", "outbound:k1", now, nil, nil); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("same key diff hash = %v, want conflict", err)
	}
	// Same key + different hash during clarification replacement -> allowed!
	if gotID, err := c.CheckMessageSendCoalesce(ctx, "m1", "s1", tk, "hash-B", "outbound:k1", now, nil, func(id string) bool { return id == "ix_active" }); err != nil || gotID != "" {
		t.Fatalf("clarify replace = (%q, %v), want empty/nil", gotID, err)
	}
	// New key + same hash -> coalesce!
	gotID, err = c.CheckMessageSendCoalesce(ctx, "m1", "s1", tk, "hash-A", "outbound:k2", now, nil, nil)
	if err != nil || gotID != "ix_active" {
		t.Fatalf("new key same hash = (%q, %v), want ix_active", gotID, err)
	}
	// Cross-session -> never coalesces!
	gotID, err = c.CheckMessageSendCoalesce(ctx, "m1", "s2", tk, "hash-A", "outbound:k2", now, nil, nil)
	if err != nil || gotID != "" {
		t.Fatalf("cross session = (%q, %v), want empty", gotID, err)
	}
	// Self-view summary: own origin (and machine alias) sees ix_active (<=600B), unrelated origin sees "".
	summary := c.FormatOwnPendingMessageSends(ctx, "m1-alias", "s1", aliases)
	if !strings.Contains(summary, "ix_active") || !strings.Contains(summary, "ask_user_withdraw") || len(summary) > pendingSummaryMaxBytes {
		t.Fatalf("FormatOwnPendingMessageSends(own) = %q (len=%d)", summary, len(summary))
	}
	if other := c.FormatOwnPendingMessageSends(ctx, "m1", "s2", nil); other != "" {
		t.Fatalf("FormatOwnPendingMessageSends(other) = %q, want empty", other)
	}
	waits := c.AppendOwnPendingMessageSendWaits(ctx, nil, "m1", "s1", nil)
	if len(waits) != 1 || !strings.Contains(waits[0].Text, "ix_active") {
		t.Fatalf("AppendOwnPendingMessageSendWaits = %+v", waits)
	}
	if otherWaits := c.AppendOwnPendingMessageSendWaits(ctx, []prompts.RecoveryEntry{}, "m1", "s2", nil); len(otherWaits) != 0 {
		t.Fatalf("AppendOwnPendingMessageSendWaits(other) = %+v, want empty", otherWaits)
	}
}

func TestSafeTargetUTF8AndSanitization(t *testing.T) {
	// P1-2: >61-byte CJK target must produce valid UTF-8 <= 64 bytes (never leave orphaned leading byte).
	longCJK := strings.Repeat("发布核心公告", 12)
	tk := MessageSendTargetKey("larkcli", longCJK, "", false, "")
	got := formatSafeTargetFromKey(tk)
	if !utf8.ValidString(got) {
		t.Fatalf("formatSafeTargetFromKey produced invalid UTF-8: %x", got)
	}
	if len(got) > 64 {
		t.Fatalf("formatSafeTargetFromKey len = %d, want <= 64 (%q)", len(got), got)
	}
	// Control chars, newlines, and < > tags must be sanitized out.
	dirtyTK := MessageSendTargetKey("lark\ncli", "<script>alert(1)</script>\r\n\t\x00group", "", false, "")
	clean := formatSafeTargetFromKey(dirtyTK)
	if strings.ContainsAny(clean, "<>\n\r\t\x00") {
		t.Fatalf("formatSafeTargetFromKey did not sanitize control/tag chars: %q", clean)
	}
	if !strings.Contains(clean, "group") {
		t.Fatalf("formatSafeTargetFromKey dropped safe text: %q", clean)
	}
}

func TestPersistTrackedPrefersBaselineDraftHashAndNonMessageSendNoToolDisclosure(t *testing.T) {
	h := newFakeHost(t)
	st := newLifecycleMemStore()
	h.SetStore(st)
	c := New(h)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// P1-7: PersistTracked stores baseline_draft_hash over post-compose draft_payload_hash.
	ix, baseD := sendCard(t, "ix_sync_compose", now, now.Add(time.Hour))
	d, err := baseD.WithMeta(json.RawMessage(`{"send_id":"outbound:sync1","outbound_event_id":"obe_123","baseline_draft_hash":"hash-baseline-pre","draft_payload_hash":"hash-composed-post"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.PersistTracked(ctx, ix, approvalops.Operation{Durable: &d}, nil); !ok {
		t.Fatal("PersistTracked returned false")
	}
	if got := st.rows[ix.ID].DraftPayloadHash; got != "hash-baseline-pre" {
		t.Fatalf("persisted draft_payload_hash = %q, want baseline hash-baseline-pre", got)
	}

	// P1-4: PromoteOrPersist keeps composing protection until ClearComposing is explicitly called.
	compIx, compD := sendCard(t, "ix_prom_protect", now.Add(time.Second), now.Add(time.Hour))
	if err := c.ReserveComposing(ctx, compIx, "m1", "s1", "tk", "h1", "", "outbound:p1"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := c.PromoteOrPersist(ctx, compIx, approvalops.Operation{Durable: compD}, nil); err != nil || !ok {
		t.Fatalf("PromoteOrPersist = (%v, %v)", ok, err)
	}
	if !c.isLiveComposing(compIx.ID, compIx.CreatedAt) {
		t.Fatal("PromoteOrPersist cleared composing map prematurely before caller installed live card")
	}
	c.ClearComposing(compIx.ID)
	if c.isLiveComposing(compIx.ID, compIx.CreatedAt) {
		t.Fatal("ClearComposing did not release composing protection")
	}

	// P2-2: Non-message_send durable row error omits row.ToolName.
	st.rows["ix_secret_row"] = db.PreparedApprovalLifecycle{
		InteractionID: "ix_secret_row", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Family: "assistant.secret_run", ToolName: "secret_run", MachineID: "m1", SessionID: "s1",
		State: db.PreparedApprovalPending,
	}
	if _, _, _, err := c.AuthorizeMessageSendWithdraw(ctx, "ix_secret_row", "m1", "s2", "reason", nil, nil); err == nil || strings.Contains(err.Error(), "secret_run") {
		t.Fatalf("AuthorizeMessageSendWithdraw non-message_send err = %v (must not leak tool name)", err)
	}
	if _, _, err := c.LookupNonLiveWithdraw(ctx, "ix_secret_row", "m1", "s2", false, "", "", "", ""); err == nil || strings.Contains(err.Error(), "secret_run") {
		t.Fatalf("LookupNonLiveWithdraw non-message_send err = %v (must not leak tool name)", err)
	}

	// P2-4: WithdrawNonLiveMessageSend passes envelope d.CreatedAt() to abortJournal.
	envAt := now.Add(5 * time.Second)
	envIx, envD := sendCard(t, "ix_env_ts", envAt, envAt.Add(time.Hour))
	envBytes, _ := json.Marshal(envD)
	st.rows[envIx.ID] = db.PreparedApprovalLifecycle{
		InteractionID: envIx.ID, CreatedAt: now, ExpiresAt: envAt.Add(time.Hour),
		Family: approvalops.FamilyMessageSend, ToolName: "message_send",
		MachineID: "m1", SessionID: "s1", LogicalMachine: "m1", LogicalSession: "s1",
		State: db.PreparedApprovalComposing, Envelope: envBytes,
	}
	var abortedAt time.Time
	if _, err := c.WithdrawNonLiveMessageSend(ctx, envIx.ID, "obsolete", nil, now.Add(time.Second), func(_ context.Context, ix proto.Interaction) {
		abortedAt = ix.CreatedAt
	}, nil); err != nil {
		t.Fatalf("WithdrawNonLiveMessageSend: %v", err)
	}
	if !abortedAt.Equal(envAt) {
		t.Fatalf("abortJournal CreatedAt = %v, want envelope CreatedAt %v", abortedAt, envAt)
	}
}

func TestWithdrawMessageSendSettledTimeoutAndDBErrorPropagation(t *testing.T) {
	h := newFakeHost(t)
	st := newLifecycleMemStore()
	h.SetStore(st)
	c := New(h)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	prevTimeout := settledWaitTimeout
	settledWaitTimeout = 20 * time.Millisecond
	t.Cleanup(func() { settledWaitTimeout = prevTimeout })

	ix, _ := sendCard(t, "ix_slow_allow", now, now.Add(time.Hour))
	st.rows[ix.ID] = db.PreparedApprovalLifecycle{
		InteractionID: ix.ID, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Family: approvalops.FamilyMessageSend, ToolName: "message_send",
		MachineID: "m1", SessionID: "s1", LogicalMachine: "m1", LogicalSession: "s1",
		State: db.PreparedApprovalExecuting,
	}
	// P1-8: Slow blocking Allow (unclosed wait channel) returns execution_in_progress promptly!
	neverClosed := make(chan struct{})
	out, err := c.WithdrawMessageSend(ctx, ix.ID, "m1", "s1", "obsolete", nil, &ix, nil, func() (string, proto.Interaction, bool, <-chan struct{}, func(), func()) {
		return "settled", ix, true, neverClosed, nil, nil
	}, nil, nil)
	if err != nil {
		t.Fatalf("WithdrawMessageSend(settled timeout): %v", err)
	}
	var parsed map[string]any
	_ = json.Unmarshal([]byte(out), &parsed)
	if parsed["status"] != WithdrawStatusExecutionInProgress {
		t.Fatalf("status = %v, want %q (%s)", parsed["status"], WithdrawStatusExecutionInProgress, out)
	}

	// P1-8: GetLifecycle DB error during settled classification is propagated (never downgraded to cancelled).
	closedWait := make(chan struct{})
	close(closedWait)
	dbBoom := errors.New("postgres read timeout")
	callCount := 0
	outErr, err := c.WithdrawMessageSend(ctx, ix.ID, "m1", "s1", "obsolete", nil, &ix, nil, func() (string, proto.Interaction, bool, <-chan struct{}, func(), func()) {
		callCount++
		st.getLCErr = dbBoom
		return "settled", ix, true, closedWait, nil, nil
	}, nil, nil)
	if !errors.Is(err, dbBoom) {
		t.Fatalf("WithdrawMessageSend(DB error) = (out=%q, err=%v), want %v", outErr, err, dbBoom)
	}
	st.getLCErr = nil

	// P1-8: InteractionRecord DB error in ClassifyEndedMessageSend is propagated (never downgraded to cancelled).
	st.getRecErr = dbBoom
	if _, err := c.ClassifyEndedMessageSend(ctx, ix.ID, nil, nil, now); !errors.Is(err, dbBoom) {
		t.Fatalf("ClassifyEndedMessageSend(InteractionRecord error) = %v, want %v", err, dbBoom)
	}
}

type checkedReserveStubStore struct {
	*lifecycleMemStore
	onReserve func(rec db.PreparedApprovalLifecycle, allowReplaceID string, now time.Time) (*db.PreparedApprovalLifecycle, *db.PreparedApprovalLifecycle, bool, error)
}

func (s *checkedReserveStubStore) ReservePreparedApprovalComposingChecked(
	_ context.Context,
	rec db.PreparedApprovalLifecycle,
	_ []string,
	allowReplaceID string,
	now time.Time,
) (*db.PreparedApprovalLifecycle, *db.PreparedApprovalLifecycle, bool, error) {
	return s.onReserve(rec, allowReplaceID, now)
}

func TestHandleAsyncReserveFailureConflictAndBoundaryFailClosedAndAliasLock(t *testing.T) {
	h := newFakeHost(t)
	baseSt := newLifecycleMemStore()
	h.SetStore(baseSt)
	c := New(h)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tk := MessageSendTargetKey("larkcli", "oc_group", "", false, "")

	// Pass 2 P1: HandleAsyncReserveFailure propagates idempotency_key conflict and executing/failed
	// errors without falling back to sync card creation (needFreshID must be false).
	cases := []struct {
		name string
		row  db.PreparedApprovalLifecycle
	}{
		{
			name: "active_mismatch",
			row: db.PreparedApprovalLifecycle{
				InteractionID: "ix_conf_active", State: db.PreparedApprovalPending, ExpiresAt: now.Add(time.Hour),
				Family: approvalops.FamilyMessageSend, TargetKey: tk, DraftPayloadHash: "hash-orig",
			},
		},
		{
			name: "completed_mismatch",
			row: db.PreparedApprovalLifecycle{
				InteractionID: "ix_conf_done", State: db.PreparedApprovalCompleted,
				Family: approvalops.FamilyMessageSend, TargetKey: tk, DraftPayloadHash: "hash-orig",
			},
		},
		{
			name: "executing",
			row: db.PreparedApprovalLifecycle{
				InteractionID: "ix_conf_exec", State: db.PreparedApprovalExecuting,
				Family: approvalops.FamilyMessageSend, TargetKey: tk, DraftPayloadHash: "hash-new",
			},
		},
		{
			name: "failed",
			row: db.PreparedApprovalLifecycle{
				InteractionID: "ix_conf_fail", State: db.PreparedApprovalFailed,
				Family: approvalops.FamilyMessageSend, TargetKey: tk, DraftPayloadHash: "hash-new",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, evalErr := evaluateMessageSendCoalesce(&tc.row, nil, tk, "hash-new", now, nil)
			if !errors.Is(evalErr, ErrMessageSendConflict) {
				t.Fatalf("evaluateMessageSendCoalesce(%s) err = %v, want ErrMessageSendConflict", tc.name, evalErr)
			}
			cid, needFresh, err := c.HandleAsyncReserveFailure(ctx, "ix_new", now, true, "", evalErr)
			if cid != "" || needFresh || !errors.Is(err, ErrMessageSendConflict) {
				t.Fatalf("HandleAsyncReserveFailure(%s) = (cid=%q, fresh=%v, err=%v), want conflict without fallback", tc.name, cid, needFresh, err)
			}
		})
	}

	// Pass 2 P2: ReserveComposingWithJournal fails closed (never calling startJournal) if DB reports
	// !reserved and evaluateMessageSendCoalesce returns ("", nil) on boundary expiry (both first attempt and retry).
	ix, _ := sendCard(t, "ix_bound_1", now, now.Add(time.Hour))
	journalCalls := 0
	startJournal := func(_ context.Context, _ proto.Interaction) error {
		journalCalls++
		return nil
	}
	stub := &checkedReserveStubStore{lifecycleMemStore: baseSt}
	h.SetStore(stub)

	// (a) Initial attempt returns !reserved with expired row (evaluate returns "", nil) -> must fail closed!
	stub.onReserve = func(_ db.PreparedApprovalLifecycle, _ string, ts time.Time) (*db.PreparedApprovalLifecycle, *db.PreparedApprovalLifecycle, bool, error) {
		expired := &db.PreparedApprovalLifecycle{
			InteractionID: "ix_exp_boundary", State: db.PreparedApprovalPending, ExpiresAt: ts,
			Family: approvalops.FamilyMessageSend, TargetKey: tk, DraftPayloadHash: "hash-new",
		}
		return expired, nil, false, nil
	}
	cid, err := c.ReserveComposingWithJournal(ctx, ix, "m1", "s1", tk, "hash-new", "obe_1", "outbound:b1", nil, nil, startJournal)
	if cid != "" || !errors.Is(err, ErrMessageSendConflict) || journalCalls != 0 {
		t.Fatalf("boundary fail-closed (initial) = (cid=%q, err=%v, journalCalls=%d)", cid, err, journalCalls)
	}

	// (b) Clarify-replace retry also returns !reserved with boundary-expired row -> must fail closed!
	attempt := 0
	stub.onReserve = func(_ db.PreparedApprovalLifecycle, allowReplaceID string, ts time.Time) (*db.PreparedApprovalLifecycle, *db.PreparedApprovalLifecycle, bool, error) {
		attempt++
		if attempt == 1 {
			activeOther := &db.PreparedApprovalLifecycle{
				InteractionID: "ix_clarify_old", State: db.PreparedApprovalPending, ExpiresAt: ts.Add(time.Hour),
				Family: approvalops.FamilyMessageSend, TargetKey: tk, DraftPayloadHash: "hash-old",
			}
			return activeOther, nil, false, nil
		}
		if allowReplaceID != "ix_clarify_old" {
			t.Errorf("retry allowReplaceID = %q, want ix_clarify_old", allowReplaceID)
		}
		expired2 := &db.PreparedApprovalLifecycle{
			InteractionID: "ix_clarify_old", State: db.PreparedApprovalPending, ExpiresAt: ts,
			Family: approvalops.FamilyMessageSend, TargetKey: tk, DraftPayloadHash: "hash-old",
		}
		return expired2, nil, false, nil
	}
	cid, err = c.ReserveComposingWithJournal(ctx, ix, "m1", "s1", tk, "hash-new", "obe_1", "outbound:b1", nil, func(id string) bool { return id == "ix_clarify_old" }, startJournal)
	if cid != "" || !errors.Is(err, ErrMessageSendConflict) || journalCalls != 0 || attempt != 2 {
		t.Fatalf("boundary fail-closed (retry) = (cid=%q, err=%v, journalCalls=%d, attempt=%d)", cid, err, journalCalls, attempt)
	}

	// Pass 2 P3: Two aliases for the same machine serialize on the same canonical lock key.
	aliases := func(m string) []string {
		if m == "mac-z" || m == "mac-a" {
			return []string{"mac-z", "mac-a"}
		}
		return []string{m}
	}
	unlock1 := c.LockMessageSendOrigin("mac-z", "conv-alias", aliases)
	acquired2 := make(chan struct{})
	go func() {
		unlock2 := c.LockMessageSendOrigin("mac-a", "conv-alias", aliases)
		close(acquired2)
		unlock2()
	}()
	timer := time.NewTimer(25 * time.Millisecond)
	select {
	case <-acquired2:
		timer.Stop()
		unlock1()
		t.Fatal("alias mac-a acquired lock while mac-z still held it")
	case <-timer.C:
	}
	unlock1()
	select {
	case <-acquired2:
	case <-time.After(2 * time.Second):
		t.Fatal("alias mac-a did not acquire lock after mac-z unlocked")
	}
}

func TestWithdrawNonLiveMaterializedPendingCardFinalizesInteractionRouteAndTellResolved(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// (a) Materialized pending card (owned by another manager, not in live fleet map):
	// winning CAS must abort journal, RecordEndBy(cancelled, withdrawn), finish logical route,
	// emit TellResolved, and invoke onFinalized.
	h := newFakeHost(t)
	st := newLifecycleMemStore()
	h.SetStore(st)
	c := New(h)

	ix, d := sendCard(t, "ix_nonlive_pending", now, now.Add(time.Hour))
	ix.Summary = "Release Group"
	envBytes, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	st.rows[ix.ID] = db.PreparedApprovalLifecycle{
		InteractionID: ix.ID, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Family: approvalops.FamilyMessageSend, ToolName: "message_send",
		MachineID: "m1", SessionID: "s1", LogicalMachine: "m1", LogicalSession: "s1",
		State: db.PreparedApprovalPending, Envelope: envBytes,
	}
	st.records[ix.ID] = &db.InteractionRecord{Interaction: ix, Status: "pending"}

	var abortedIx proto.Interaction
	var finalizedIx proto.Interaction
	var finalizedRes proto.Resolution
	out, err := c.WithdrawNonLiveMessageSend(ctx, ix.ID, "superseded", nil, now.Add(time.Second),
		func(_ context.Context, got proto.Interaction) { abortedIx = got },
		func(got proto.Interaction, r proto.Resolution) { finalizedIx, finalizedRes = got, r },
	)
	if err != nil {
		t.Fatalf("WithdrawNonLiveMessageSend(materialized): %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil || parsed["status"] != WithdrawStatusWithdrawn || parsed["withdrawn"] != true {
		t.Fatalf("outcome = %q (err=%v)", out, err)
	}
	if abortedIx.ID != ix.ID || !abortedIx.CreatedAt.Equal(now) {
		t.Fatalf("abortJournal got %+v, want ID=%s CreatedAt=%v", abortedIx, ix.ID, now)
	}
	wantAsked := []string{"end ix_nonlive_pending cancelled by withdrawn", "resolved ix_nonlive_pending"}
	if !slices.Equal(h.asked, wantAsked) {
		t.Fatalf("host asked = %q, want %q", h.asked, wantAsked)
	}
	if !slices.Equal(st.finishedRoutes, []string{ix.ID}) {
		t.Fatalf("finishedRoutes = %q, want [%s]", st.finishedRoutes, ix.ID)
	}
	if finalizedIx.ID != ix.ID || finalizedIx.Summary != "Release Group" || !finalizedRes.Dismiss || finalizedRes.Reason != proto.DismissedWithdrawn {
		t.Fatalf("onFinalized got ix=%+v res=%+v", finalizedIx, finalizedRes)
	}

	// (b) Raw composing reservation (never materialized into an interaction card):
	// winning CAS must abort placeholder journal ONLY — no RecordEndBy, route finish, or TellResolved.
	h2 := newFakeHost(t)
	st2 := newLifecycleMemStore()
	h2.SetStore(st2)
	c2 := New(h2)
	compIx, _ := sendCard(t, "ix_nonlive_composing", now, now.Add(time.Hour))
	st2.rows[compIx.ID] = db.PreparedApprovalLifecycle{
		InteractionID: compIx.ID, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Family: approvalops.FamilyMessageSend, ToolName: "message_send",
		MachineID: "m1", SessionID: "s1", LogicalMachine: "m1", LogicalSession: "s1",
		State: db.PreparedApprovalComposing, Envelope: []byte(`{}`),
	}
	abortedComp := false
	finalizedComp := false
	if _, err := c2.WithdrawNonLiveMessageSend(ctx, compIx.ID, "changed mind", nil, now.Add(time.Second),
		func(_ context.Context, got proto.Interaction) { abortedComp = got.ID == compIx.ID },
		func(proto.Interaction, proto.Resolution) { finalizedComp = true },
	); err != nil {
		t.Fatalf("WithdrawNonLiveMessageSend(composing): %v", err)
	}
	if !abortedComp {
		t.Fatal("composing placeholder journal was not aborted")
	}
	if finalizedComp || len(h2.asked) != 0 || len(st2.finishedRoutes) != 0 {
		t.Fatalf("composing withdrawal unexpectedly finalized card: finalized=%v asked=%q routes=%q", finalizedComp, h2.asked, st2.finishedRoutes)
	}
}

func TestFinalizeUnrestoredAndRetainWaitingAbortWithdrawnJournal(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// (a) Crash right after WithdrawPreparedApproval CAS before approvalJournalAborted:
	// FinalizeUnrestored (and FinalizeUnrestoredWithAbort) must finalize the interaction with
	// EndedByWithdrawn, finish route, TellResolved, and abort the surviving journal entry cleanly
	// WITHOUT calling FinishJournal with generic restart-cancellation text.
	h := newFakeHost(t)
	st := newLifecycleMemStore()
	h.SetStore(st)
	c := New(h)

	ix, d := sendCard(t, "ix_crash_withdrawn", now, now.Add(time.Hour))
	envBytes, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	st.rows[ix.ID] = db.PreparedApprovalLifecycle{
		InteractionID: ix.ID, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Family: approvalops.FamilyMessageSend, ToolName: "message_send",
		MachineID: "m1", SessionID: "s1", LogicalMachine: "m1", LogicalSession: "s1",
		State: db.PreparedApprovalWithdrawn, WithdrawReason: "obsolete", Envelope: envBytes,
	}
	var jb JournalBook
	if err := jb.Start(ctx, st, ix, now, "", now.Add(time.Hour)); err != nil {
		t.Fatalf("jb.Start: %v", err)
	}
	h.journal = true
	snap, err := c.ReadForRestore(ctx, st, ix)
	if err != nil {
		t.Fatalf("ReadForRestore: %v", err)
	}
	keep, _, cleanupState := c.RestoreLocked(ix, snap, func(approvalops.Operation, time.Time) {
		t.Fatal("withdrawn card must never be restored")
	})
	if keep || cleanupState != db.PreparedApprovalWithdrawn {
		t.Fatalf("RestoreLocked = (keep=%v, state=%q), want (false, withdrawn)", keep, cleanupState)
	}
	// Exercise fallback FinalizeUnrestored (nil abort hook -> aborts directly in JournalBook store).
	c.FinalizeUnrestored(ctx, ix, snap, cleanupState)
	wantAsked := []string{"end ix_crash_withdrawn cancelled by withdrawn", "resolved ix_crash_withdrawn"}
	if !slices.Equal(h.asked, wantAsked) {
		t.Fatalf("FinalizeUnrestored(withdrawn) asked = %q, want %q (must NOT call FinishJournal)", h.asked, wantAsked)
	}
	if !slices.Equal(st.finishedRoutes, []string{ix.ID}) {
		t.Fatalf("finishedRoutes = %q, want [%s]", st.finishedRoutes, ix.ID)
	}
	var reloaded JournalBook
	if err := reloaded.Load(ctx, st); err != nil {
		t.Fatalf("reloaded.Load: %v", err)
	}
	if len(reloaded.List()) != 0 {
		t.Fatalf("surviving journal entries after FinalizeUnrestored(withdrawn) = %+v, want empty", reloaded.List())
	}

	// (b) Restart order where recoverApprovalJournals runs BEFORE restoreInteractions:
	// RetainWaitingWithAbort must abort the surviving journal entry and finalize the withdrawn card
	// so RestartTerminalize cannot emit generic restart-cancellation text.
	h2 := newFakeHost(t)
	st2 := newLifecycleMemStore()
	h2.SetStore(st2)
	c2 := New(h2)
	ix2, d2 := sendCard(t, "ix_crash_withdrawn_2", now, now.Add(time.Hour))
	envBytes2, _ := json.Marshal(d2)
	st2.rows[ix2.ID] = db.PreparedApprovalLifecycle{
		InteractionID: ix2.ID, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Family: approvalops.FamilyMessageSend, ToolName: "message_send",
		MachineID: "m1", SessionID: "s1", LogicalMachine: "m1", LogicalSession: "s1",
		State: db.PreparedApprovalWithdrawn, WithdrawReason: "obsolete", Envelope: envBytes2,
	}
	st2.records[ix2.ID] = &db.InteractionRecord{Interaction: ix2, Status: "pending"}
	var jb2 JournalBook
	if err := jb2.Start(ctx, st2, ix2, now, "", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	entry := jb2.List()[0]
	abortedID := ""
	keep2, err := c2.RetainWaitingWithAbort(ctx, entry, func() bool { return false }, func(actx context.Context, aix proto.Interaction) {
		abortedID = aix.ID
		_ = jb2.Aborted(actx, st2, aix)
	})
	if err != nil || keep2 {
		t.Fatalf("RetainWaitingWithAbort = (keep=%v, err=%v), want (false, nil)", keep2, err)
	}
	if abortedID != ix2.ID || len(jb2.List()) != 0 {
		t.Fatalf("RetainWaitingWithAbort did not abort journal: abortedID=%q list=%+v", abortedID, jb2.List())
	}
	wantAsked2 := []string{"end ix_crash_withdrawn_2 cancelled by withdrawn", "resolved ix_crash_withdrawn_2"}
	if !slices.Equal(h2.asked, wantAsked2) {
		t.Fatalf("RetainWaitingWithAbort asked = %q, want %q", h2.asked, wantAsked2)
	}
	if !slices.Equal(st2.finishedRoutes, []string{ix2.ID}) {
		t.Fatalf("RetainWaitingWithAbort finishedRoutes = %q, want [%s]", st2.finishedRoutes, ix2.ID)
	}
}

type occurrenceMemStore struct {
	*lifecycleMemStore
	finishErr error
}

func (s *occurrenceMemStore) FinishInteractionOccurrence(_ context.Context, ix proto.Interaction, status string, res *proto.Resolution) (bool, bool, error) {
	if s.finishErr != nil {
		return false, false, s.finishErr
	}
	rec := s.records[ix.ID]
	if rec == nil {
		rec = &db.InteractionRecord{Interaction: ix, Status: "pending"}
		s.records[ix.ID] = rec
	}
	if !sameInteractionOrigin(ix, rec.Interaction) || !rec.Interaction.CreatedAt.Equal(ix.CreatedAt) {
		return false, rec.Status != "pending", nil
	}
	if rec.Status == "pending" {
		rec.Status = status
		if res != nil {
			cp := *res
			rec.Resolution = &cp
		}
		return true, true, nil
	}
	if rec.Status != status {
		return false, true, errors.New("interaction occurrence already has a different terminal status")
	}
	return true, true, nil
}

func TestWithdrawnRecoveryTransientWriteFailureKeepsJournalRetryable(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	dbDown := errors.New("transient pg write failure")

	// (a) RetainWaitingWithAbort: transient FinishInteractionOccurrence failure keeps the
	// journal entry intact (NOT aborted), leaves route/TellResolved/cardNotice untouched,
	// and returns an error so recoverApprovalJournals retries cleanly; retry after recovery succeeds.
	h := newFakeHost(t)
	st := &occurrenceMemStore{lifecycleMemStore: newLifecycleMemStore(), finishErr: dbDown}
	h.SetStore(st)
	c := New(h)

	ix, d := sendCard(t, "ix_retry_retain", now, now.Add(time.Hour))
	envBytes, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	st.rows[ix.ID] = db.PreparedApprovalLifecycle{
		InteractionID: ix.ID, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Family: approvalops.FamilyMessageSend, ToolName: "message_send",
		MachineID: "m1", SessionID: "s1", LogicalMachine: "m1", LogicalSession: "s1",
		State: db.PreparedApprovalWithdrawn, WithdrawReason: "obsolete", Envelope: envBytes,
	}
	st.records[ix.ID] = &db.InteractionRecord{Interaction: ix, Status: "pending"}
	c.SetCardNotice(ix.ID, ix.CreatedAt, "concurrent update")
	var jb JournalBook
	if err := jb.Start(ctx, st, ix, now, "", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	entry := jb.List()[0]

	aborted := 0
	keep, err := c.RetainWaitingWithAbort(ctx, entry, func() bool { return false }, func(actx context.Context, aix proto.Interaction) {
		aborted++
		_ = jb.Aborted(actx, st, aix)
	})
	if !errors.Is(err, dbDown) || keep {
		t.Fatalf("RetainWaitingWithAbort(transient err) = (keep=%v, err=%v), want (false, dbDown)", keep, err)
	}
	if aborted != 0 || len(jb.List()) != 1 {
		t.Fatalf("journal was aborted on transient write error: aborted=%d list=%+v", aborted, jb.List())
	}
	if len(st.finishedRoutes) != 0 || len(h.asked) != 0 {
		t.Fatalf("route or TellResolved fired on transient write error: routes=%q asked=%q", st.finishedRoutes, h.asked)
	}
	if got := c.CardNotice(ix.ID, ix.CreatedAt); got == "" {
		t.Fatal("card notice cleared before occurrence finalization succeeded")
	}
	if st.records[ix.ID].Status != "pending" {
		t.Fatalf("interaction status = %q, want pending", st.records[ix.ID].Status)
	}

	// Transient InteractionRecord read failure also returns err without aborting journal.
	st.getRecErr = dbDown
	if keep, err := c.RetainWaitingWithAbort(ctx, entry, func() bool { return false }, func(context.Context, proto.Interaction) {
		aborted++
	}); !errors.Is(err, dbDown) || keep || aborted != 0 {
		t.Fatalf("RetainWaitingWithAbort(read err) = (keep=%v, err=%v, aborted=%d), want (false, dbDown, 0)", keep, err, aborted)
	}
	st.getRecErr = nil

	// Once DB recovers, retrying RetainWaitingWithAbort finalizes, aborts journal, closes route, and notifies.
	st.finishErr = nil
	keep, err = c.RetainWaitingWithAbort(ctx, entry, func() bool { return false }, func(actx context.Context, aix proto.Interaction) {
		aborted++
		_ = jb.Aborted(actx, st, aix)
	})
	if err != nil || keep {
		t.Fatalf("RetainWaitingWithAbort(retry) = (keep=%v, err=%v), want (false, nil)", keep, err)
	}
	if aborted != 1 || len(jb.List()) != 0 {
		t.Fatalf("retry did not abort journal: aborted=%d list=%+v", aborted, jb.List())
	}
	if st.records[ix.ID].Status != "cancelled" || !slices.Equal(st.finishedRoutes, []string{ix.ID}) || !slices.Equal(h.asked, []string{"resolved " + ix.ID}) {
		t.Fatalf("retry post-state: rec=%+v routes=%q asked=%q", st.records[ix.ID], st.finishedRoutes, h.asked)
	}
	if got := c.CardNotice(ix.ID, ix.CreatedAt); got != "" {
		t.Fatalf("card notice not cleared after retry: %q", got)
	}

	// (b) FinalizeUnrestoredWithAbort: transient error (both occurrence store & RecordEndBy fallback)
	// keeps journal intact and returns err so restoreInteractionSnapshots retries.
	h2 := newFakeHost(t)
	h2.recordEndErr = dbDown
	st2 := newLifecycleMemStore()
	h2.SetStore(st2)
	c2 := New(h2)
	ix2, d2 := sendCard(t, "ix_retry_unrestored", now, now.Add(time.Hour))
	env2, _ := json.Marshal(d2)
	st2.rows[ix2.ID] = db.PreparedApprovalLifecycle{
		InteractionID: ix2.ID, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Family: approvalops.FamilyMessageSend, ToolName: "message_send",
		MachineID: "m1", SessionID: "s1", LogicalMachine: "m1", LogicalSession: "s1",
		State: db.PreparedApprovalWithdrawn, WithdrawReason: "obsolete", Envelope: env2,
	}
	var jb2 JournalBook
	if err := jb2.Start(ctx, st2, ix2, now, "", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	h2.journal = true
	snap2, err := c2.ReadForRestore(ctx, st2, ix2)
	if err != nil {
		t.Fatal(err)
	}
	aborted2 := 0
	if err := c2.FinalizeUnrestoredWithAbort(ctx, ix2, snap2, db.PreparedApprovalWithdrawn, func(actx context.Context, aix proto.Interaction) {
		aborted2++
		_ = jb2.Aborted(actx, st2, aix)
	}); !errors.Is(err, dbDown) {
		t.Fatalf("FinalizeUnrestoredWithAbort(transient err) = %v, want dbDown", err)
	}
	if aborted2 != 0 || len(jb2.List()) != 1 || len(st2.finishedRoutes) != 0 {
		t.Fatalf("FinalizeUnrestoredWithAbort mutated state on error: aborted=%d jb=%+v routes=%q", aborted2, jb2.List(), st2.finishedRoutes)
	}
	h2.recordEndErr = nil
	if err := c2.FinalizeUnrestoredWithAbort(ctx, ix2, snap2, db.PreparedApprovalWithdrawn, func(actx context.Context, aix proto.Interaction) {
		aborted2++
		_ = jb2.Aborted(actx, st2, aix)
	}); err != nil {
		t.Fatalf("FinalizeUnrestoredWithAbort(retry) = %v, want nil", err)
	}
	if aborted2 != 1 || len(jb2.List()) != 0 || !slices.Equal(st2.finishedRoutes, []string{ix2.ID}) {
		t.Fatalf("FinalizeUnrestoredWithAbort retry post-state: aborted=%d jb=%+v routes=%q", aborted2, jb2.List(), st2.finishedRoutes)
	}

	// (c) WithdrawNonLiveMessageSend: CAS commits 'withdrawn', transient FinishInteractionOccurrence
	// error keeps journal intact for crash recovery and skips route finish / TellResolved / onFinalized.
	h3 := newFakeHost(t)
	st3 := &occurrenceMemStore{lifecycleMemStore: newLifecycleMemStore(), finishErr: dbDown}
	h3.SetStore(st3)
	c3 := New(h3)
	ix3, d3 := sendCard(t, "ix_nonlive_transient", now, now.Add(time.Hour))
	env3, _ := json.Marshal(d3)
	st3.rows[ix3.ID] = db.PreparedApprovalLifecycle{
		InteractionID: ix3.ID, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Family: approvalops.FamilyMessageSend, ToolName: "message_send",
		MachineID: "m1", SessionID: "s1", LogicalMachine: "m1", LogicalSession: "s1",
		State: db.PreparedApprovalPending, Envelope: env3,
	}
	st3.records[ix3.ID] = &db.InteractionRecord{Interaction: ix3, Status: "pending"}
	aborted3, finalized3 := 0, 0
	out3, err := c3.WithdrawNonLiveMessageSend(ctx, ix3.ID, "superseded", nil, now.Add(time.Second),
		func(context.Context, proto.Interaction) { aborted3++ },
		func(proto.Interaction, proto.Resolution) { finalized3++ },
	)
	if err != nil || !strings.Contains(out3, `"withdrawn":true`) {
		t.Fatalf("WithdrawNonLiveMessageSend(transient err) = (%q, %v), want withdrawn outcome", out3, err)
	}
	if aborted3 != 0 || finalized3 != 0 || len(st3.finishedRoutes) != 0 || len(h3.asked) != 0 {
		t.Fatalf("WithdrawNonLiveMessageSend cleared state despite write error: aborted=%d finalized=%d routes=%q asked=%q",
			aborted3, finalized3, st3.finishedRoutes, h3.asked)
	}
}

func TestWithdrawnRecoveryAndNonLivePreserveReplacedOccurrence(t *testing.T) {
	ctx := context.Background()
	t1 := time.Now().UTC().Truncate(time.Microsecond)
	t2 := t1.Add(5 * time.Second)

	setupReplaced := func(t *testing.T, id, rowState string) (*fakeHost, *occurrenceMemStore, *Component, proto.Interaction, proto.Interaction, *JournalBook) {
		t.Helper()
		h := newFakeHost(t)
		st := &occurrenceMemStore{lifecycleMemStore: newLifecycleMemStore()}
		h.SetStore(st)
		c := New(h)

		oldIx, oldD := sendCard(t, id, t1, t1.Add(time.Hour))
		newIx, _ := sendCard(t, id, t2, t2.Add(time.Hour))
		envBytes, err := json.Marshal(oldD)
		if err != nil {
			t.Fatal(err)
		}
		st.rows[id] = db.PreparedApprovalLifecycle{
			InteractionID: id, CreatedAt: t1, ExpiresAt: t1.Add(time.Hour),
			Family: approvalops.FamilyMessageSend, ToolName: "message_send",
			MachineID: "m1", SessionID: "s1", LogicalMachine: "m1", LogicalSession: "s1",
			State: rowState, WithdrawReason: "obsolete", Envelope: envBytes,
		}
		// Newer pending occurrence owns the interactions row under the same ID!
		st.records[id] = &db.InteractionRecord{Interaction: newIx, Status: "pending"}
		c.SetCardNotice(id, t1, "old notice")
		c.SetCardNotice(id, t2, "new notice")

		jb := &JournalBook{}
		if err := jb.Start(ctx, st, oldIx, t1, "", t1.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := jb.Start(ctx, st, newIx, t2, "", t2.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return h, st, c, oldIx, newIx, jb
	}

	verifyPreserved := func(t *testing.T, label string, h *fakeHost, st *occurrenceMemStore, c *Component, id string, jb *JournalBook) {
		t.Helper()
		rec := st.records[id]
		if rec == nil || rec.Status != "pending" || !rec.Interaction.CreatedAt.Equal(t2) {
			t.Fatalf("%s: replacement interaction corrupted: %+v", label, rec)
		}
		if len(st.finishedRoutes) != 0 {
			t.Fatalf("%s: FinishConversationInteraction wiped replacement route: %q", label, st.finishedRoutes)
		}
		if len(h.asked) != 0 {
			t.Fatalf("%s: TellResolved/RecordEnd emitted for superseded occurrence: %q", label, h.asked)
		}
		if got := c.CardNotice(id, t1); got != "" {
			t.Fatalf("%s: old card notice not cleared: %q", label, got)
		}
		if got := c.CardNotice(id, t2); got != "new notice" {
			t.Fatalf("%s: replacement card notice corrupted: %q", label, got)
		}
		if entries := jb.List(); len(entries) != 1 || !entries[0].CreatedAt.Equal(t2) {
			t.Fatalf("%s: journal entries = %+v, want only replacement t2", label, entries)
		}
	}

	// (a) RetainWaitingWithAbort
	h1, st1, c1, _, _, jb1 := setupReplaced(t, "ix_rep_retain", db.PreparedApprovalWithdrawn)
	oldEntry := jb1.List()[0]
	keep, err := c1.RetainWaitingWithAbort(ctx, oldEntry, func() bool { return false }, func(actx context.Context, aix proto.Interaction) {
		_ = jb1.Aborted(actx, st1, aix)
	})
	if err != nil || keep {
		t.Fatalf("RetainWaitingWithAbort(replaced) = (keep=%v, err=%v), want (false, nil)", keep, err)
	}
	verifyPreserved(t, "RetainWaitingWithAbort", h1, st1, c1, "ix_rep_retain", jb1)

	// (b) FinalizeUnrestoredWithAbort
	h2, st2, c2, oldIx2, _, jb2 := setupReplaced(t, "ix_rep_unrestored", db.PreparedApprovalWithdrawn)
	h2.journal = true
	snap2, err := c2.ReadForRestore(ctx, st2, oldIx2)
	if err != nil {
		t.Fatal(err)
	}
	if err := c2.FinalizeUnrestoredWithAbort(ctx, oldIx2, snap2, db.PreparedApprovalWithdrawn, func(actx context.Context, aix proto.Interaction) {
		_ = jb2.Aborted(actx, st2, aix)
	}); err != nil {
		t.Fatalf("FinalizeUnrestoredWithAbort(replaced) = %v, want nil", err)
	}
	verifyPreserved(t, "FinalizeUnrestoredWithAbort", h2, st2, c2, "ix_rep_unrestored", jb2)

	// (c) WithdrawNonLiveMessageSend
	h3, st3, c3, _, _, jb3 := setupReplaced(t, "ix_rep_nonlive", db.PreparedApprovalPending)
	finalized3 := false
	out3, err := c3.WithdrawNonLiveMessageSend(ctx, "ix_rep_nonlive", "superseded", nil, t1.Add(time.Second),
		func(actx context.Context, aix proto.Interaction) { _ = jb3.Aborted(actx, st3, aix) },
		func(proto.Interaction, proto.Resolution) { finalized3 = true },
	)
	if err != nil || !strings.Contains(out3, `"withdrawn":true`) {
		t.Fatalf("WithdrawNonLiveMessageSend(replaced) = (%q, %v)", out3, err)
	}
	if finalized3 {
		t.Fatal("WithdrawNonLiveMessageSend fired onFinalized for superseded occurrence")
	}
	verifyPreserved(t, "WithdrawNonLiveMessageSend", h3, st3, c3, "ix_rep_nonlive", jb3)
}

func TestMessageSendLifecyclePrefersDBNowUnderSkewedGoClock(t *testing.T) {
	ctx := context.Background()
	dbNow := time.Date(2026, 12, 19, 16, 0, 0, 0, time.UTC)
	fastGoNow := dbNow.Add(10 * time.Minute)
	slowGoNow := dbNow.Add(-10 * time.Minute)

	// 1. Go clock +10m fast vs Postgres: DBNow shows C1 active (+5m), so coalesce returns C1 instead of conflict.
	liveRow := &db.PreparedApprovalLifecycle{
		InteractionID:    "ix_live_dbnow",
		State:            db.PreparedApprovalPending,
		Family:           approvalops.FamilyMessageSend,
		TargetKey:        `["larkcli","oc_1","",false,""]`,
		DraftPayloadHash: "hash-1",
		ExpiresAt:        dbNow.Add(5 * time.Minute),
		DBNow:            dbNow,
	}
	cid, err := evaluateMessageSendCoalesce(liveRow, liveRow, liveRow.TargetKey, liveRow.DraftPayloadHash, fastGoNow, nil)
	if err != nil || cid != liveRow.InteractionID {
		t.Fatalf("evaluateMessageSendCoalesce(+10m fast Go, DBNow active) = (%q, %v), want (%q, nil)", cid, err, liveRow.InteractionID)
	}

	// 2. Go clock -10m slow vs Postgres: DBNow shows pending row expired (-5m), so ClassifyEndedMessageSend reports expired.
	expRow := &db.PreparedApprovalLifecycle{
		InteractionID: "ix_exp_dbnow",
		State:         db.PreparedApprovalPending,
		ExpiresAt:     dbNow.Add(-5 * time.Minute),
		DBNow:         dbNow,
	}
	h := newFakeHost(t)
	h.SetStore(newLifecycleMemStore())
	c := New(h)
	out, err := c.ClassifyEndedMessageSend(ctx, expRow.InteractionID, expRow, nil, slowGoNow)
	if err != nil || !strings.Contains(out, `"status":"expired"`) {
		t.Fatalf("ClassifyEndedMessageSend(-10m slow Go, DBNow expired) = (%q, %v), want expired", out, err)
	}

	// 3. Fallback when DBNow is zero (in-memory mock store): uses caller's now.
	mockRow := &db.PreparedApprovalLifecycle{
		InteractionID: "ix_mock_zero_dbnow",
		State:         db.PreparedApprovalPending,
		ExpiresAt:     dbNow.Add(5 * time.Minute),
	}
	out2, err := c.ClassifyEndedMessageSend(ctx, mockRow.InteractionID, mockRow, nil, dbNow)
	if err != nil || !strings.Contains(out2, `"status":"execution_in_progress"`) {
		t.Fatalf("ClassifyEndedMessageSend(zero DBNow, active) = (%q, %v), want execution_in_progress", out2, err)
	}
}
