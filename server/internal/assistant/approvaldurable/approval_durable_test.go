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

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// preparedRow is one prepared_approvals row as preparedStore keeps it.
type preparedRow struct {
	state                string
	createdAt, expiresAt time.Time
	envelope             []byte
}

// preparedStore is the platform's MemStore with the prepared_approvals rows and the interaction history in memory,
// so the component's store side runs without a database.
type preparedStore struct {
	*platformtest.MemStore
	rows    map[string]preparedRow
	records map[string]*db.InteractionRecord
}

var (
	_ preparedApprovalStore = (*preparedStore)(nil)
	_ interactionRecords    = (*preparedStore)(nil)
)

func newPreparedStore() *preparedStore {
	return &preparedStore{MemStore: &platformtest.MemStore{}, rows: map[string]preparedRow{}, records: map[string]*db.InteractionRecord{}}
}

func (s *preparedStore) SavePreparedApproval(_ context.Context, id string, createdAt, expiresAt time.Time, _, _, _, _, _ string, envelope []byte) error {
	s.rows[id] = preparedRow{state: db.PreparedApprovalPending, createdAt: createdAt, expiresAt: expiresAt, envelope: envelope}
	return nil
}

func (s *preparedStore) UpdatePreparedApprovalExpiry(_ context.Context, id string, _, expiresAt time.Time, envelope []byte) error {
	row := s.rows[id]
	row.expiresAt, row.envelope = expiresAt, envelope
	s.rows[id] = row
	return nil
}

func (s *preparedStore) GetPreparedApproval(_ context.Context, id string) (string, time.Time, time.Time, []byte, bool, error) {
	row, ok := s.rows[id]
	return row.state, row.createdAt, row.expiresAt, row.envelope, ok, nil
}

func (s *preparedStore) ClaimPreparedApprovalExecution(_ context.Context, id string, _, _ time.Time) (bool, string, error) {
	row, ok := s.rows[id]
	if !ok || row.state != db.PreparedApprovalPending {
		return false, row.state, nil
	}
	row.state = db.PreparedApprovalExecuting
	s.rows[id] = row
	return true, row.state, nil
}

func (s *preparedStore) FinishPreparedApproval(_ context.Context, id string, _ time.Time, state string) error {
	row := s.rows[id]
	row.state = state
	s.rows[id] = row
	return nil
}

func (s *preparedStore) ScanPreparedApprovalsByState(_ context.Context, state string, visit func(string, time.Time, time.Time, []byte) error) error {
	for _, id := range slices.Sorted(maps.Keys(s.rows)) {
		if row := s.rows[id]; row.state == state {
			if err := visit(id, row.createdAt, row.expiresAt, row.envelope); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *preparedStore) InteractionRecord(_ context.Context, id string) (*db.InteractionRecord, error) {
	return s.records[id], nil
}

// storedHost is a fakeHost on a preparedStore.
func storedHost(t *testing.T) (*fakeHost, *preparedStore) {
	h := newFakeHost(t)
	st := newPreparedStore()
	h.SetStore(st)
	return h, st
}

// sendCard is a message_send card on machine m1's session s1 and its durable descriptor (outbound_messages.go builds
// the root's, with the send's arguments and meta).
func sendCard(t *testing.T, id string, created, expires time.Time) (proto.Interaction, *approvalops.Durable) {
	t.Helper()
	ix := proto.Interaction{ID: id, Kind: proto.IxPermission, MachineID: "m1", SessionID: "s1", ToolName: "message_send", CreatedAt: created, ExpiresAt: expires, Resumable: true}
	d, err := approvalops.NewDurable(approvalops.FamilyMessageSend, "message_send", json.RawMessage(`{"channel":"mail","text":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	d = d.WithOrigin("m1", "s1").WithOccurrence(id, created, expires).WithOutcomeText("replaced", "denied", "unanswered")
	return ix, &d
}

// run carries answer r to durable card d out with d's family's executor, as a restored card's answer does.
func run(c *Component, d approvalops.Durable, r proto.Resolution) (string, error) {
	entry, ok := c.preparedExecutorFor(d.Family())
	if !ok {
		return "", approvalops.ErrNotApplied
	}
	return entry.execute(context.Background(), d, r)
}

func allow() proto.Resolution {
	yes := true
	return proto.Resolution{Allow: &yes}
}

// A card's descriptor is saved with its occurrence and an idempotency token of its own; a family without an executor,
// or a store without prepared approvals, keeps the card in memory only.
func TestPersistSavesTheCardsOccurrence(t *testing.T) {
	h, st := storedHost(t)
	c := New(h)
	created := time.Now().UTC().Truncate(time.Microsecond)
	ix, d := sendCard(t, "ix1", created, created.Add(time.Hour))
	saved, ok := c.Persist(context.Background(), ix, approvalops.Operation{Durable: d})
	if !ok || saved == nil {
		t.Fatal("the message_send card's descriptor was not saved")
	}
	if saved.InteractionID() != "ix1" || !saved.CreatedAt().Equal(created) || saved.IdempotencyToken() != "prep:ix1:"+created.Format(time.RFC3339Nano) {
		t.Fatalf("saved %s at %v with token %q", saved.InteractionID(), saved.CreatedAt(), saved.IdempotencyToken())
	}
	var stored approvalops.Durable
	if row, found := st.rows["ix1"]; !found || row.state != db.PreparedApprovalPending || json.Unmarshal(row.envelope, &stored) != nil {
		t.Fatalf("row %+v found %v", row, found)
	}
	if stored.Family() != approvalops.FamilyMessageSend || stored.MachineID() != "m1" {
		t.Fatalf("stored %s from %s", stored.Family(), stored.MachineID())
	}

	ext, err := approvalops.NewDurable(approvalops.FamilyExtConnector, "connector", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Persist(context.Background(), proto.Interaction{ID: "ix2"}, approvalops.Operation{Durable: &ext}); ok {
		t.Fatal("a family without an executor was saved")
	}
	plain := newFakeHost(t)
	if _, ok := New(plain).Persist(context.Background(), ix, approvalops.Operation{Durable: d}); ok {
		t.Fatal("saved on a store without prepared approvals")
	}
}

// A claim runs an answer once: the second claim is no longer claimable, and a row an execution began is uncertain.
func TestClaimRunsAnAnswerOnce(t *testing.T) {
	h, st := storedHost(t)
	c := New(h)
	created := time.Now().UTC()
	ix, d := sendCard(t, "ix1", created, created.Add(time.Hour))
	if err := c.Claim(context.Background(), ix, nil); err != nil {
		t.Fatalf("a card without a descriptor: %v", err)
	}
	st.rows["ix1"] = preparedRow{state: db.PreparedApprovalPending, createdAt: created}
	if err := c.Claim(context.Background(), ix, d); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	if err := c.Claim(context.Background(), ix, d); !errors.Is(err, ErrExecutionUncertain) {
		t.Fatalf("claim of an executing row: %v, want ErrExecutionUncertain", err)
	}
	c.Finish(context.Background(), ix, d, TerminalState("resolved"))
	if got := st.rows["ix1"].state; got != db.PreparedApprovalCompleted {
		t.Fatalf("finished row %q", got)
	}
	if err := c.Claim(context.Background(), ix, d); !errors.Is(err, approvalops.ErrNotApplied) || errors.Is(err, ErrExecutionUncertain) {
		t.Fatalf("claim of a completed row: %v, want ErrNotApplied", err)
	}
	st.rows["ix1"] = preparedRow{state: db.PreparedApprovalUncertain, createdAt: created}
	if err := c.Claim(context.Background(), ix, d); !errors.Is(err, ErrExecutionUncertain) {
		t.Fatalf("claim of an uncertain row: %v, want ErrExecutionUncertain", err)
	}
	if got := st.rows["ix1"].state; got != db.PreparedApprovalUncertain {
		t.Fatalf("uncertain row mutated to %q", got)
	}
	out, err := c.ClassifyEndedMessageSend(context.Background(), "ix1", &db.PreparedApprovalLifecycle{State: db.PreparedApprovalUncertain}, nil, created)
	if err != nil || !strings.Contains(out, WithdrawStatusExecutionUncertain) {
		t.Fatalf("ClassifyEndedMessageSend(uncertain) = %q, %v; want %q", out, err, WithdrawStatusExecutionUncertain)
	}
}

func TestTerminalState(t *testing.T) {
	for status, want := range map[string]string{
		"resolved":  db.PreparedApprovalCompleted,
		"denied":    db.PreparedApprovalDenied,
		"expired":   db.PreparedApprovalExpired,
		"failed":    db.PreparedApprovalFailed,
		"cancelled": db.PreparedApprovalCancelled,
		"":          db.PreparedApprovalCancelled,
	} {
		if got := TerminalState(status); got != want {
			t.Errorf("TerminalState(%q) = %q, want %q", status, got, want)
		}
	}
}

// A restart never runs an interrupted execution again: the row and the card fail, the apps and the conversation are
// told, and an execution this manager still runs is left alone.
func TestReconcileInterruptedFailsClosed(t *testing.T) {
	h, st := storedHost(t)
	c := New(h)
	created := time.Now().UTC().Truncate(time.Microsecond)
	for _, id := range []string{"gone", "live"} {
		_, d := sendCard(t, id, created, created.Add(time.Hour))
		env, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		st.rows[id] = preparedRow{state: db.PreparedApprovalExecuting, createdAt: created, envelope: env}
	}
	h.live["live"] = created
	c.ReconcileInterrupted(context.Background())
	if got := st.rows["gone"].state; got != db.PreparedApprovalFailed {
		t.Fatalf("interrupted row %q, want failed", got)
	}
	if got := st.rows["live"].state; got != db.PreparedApprovalExecuting {
		t.Fatalf("the live execution's row %q", got)
	}
	want := []string{"end gone failed by " + db.EndedByCleared, "resolved gone", "journal gone failed finalized"}
	if !slices.Equal(h.asked, want) {
		t.Fatalf("asked %q, want %q", h.asked, want)
	}
}

// A waiting card comes back with its family's executor and the earlier of its two deadlines; one that never waited
// past the call's own wait gets the waiting window from its creation; a row that already ran or ended does not.
func TestRestoreLocked(t *testing.T) {
	h, st := storedHost(t)
	c := New(h)
	ctx := context.Background()
	created := time.Now().UTC().Truncate(time.Microsecond)
	ix, d := sendCard(t, "ix1", created, created.Add(time.Hour))
	env, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}

	if snap, err := c.ReadForRestore(ctx, st, ix); err != nil || snap.Found() {
		t.Fatalf("no row: %+v %v", snap, err)
	}
	if keep, _, cleanup := c.RestoreLocked(ix, RestoreSnapshot{}, nil); !keep || cleanup != "" {
		t.Fatalf("a card without a row: keep %v cleanup %q", keep, cleanup)
	}

	st.rows["ix1"] = preparedRow{state: db.PreparedApprovalPending, createdAt: created, expiresAt: created.Add(30 * time.Minute), envelope: env}
	snap, err := c.ReadForRestore(ctx, st, ix)
	if err != nil || !snap.Found() || snap.HasJournal() {
		t.Fatalf("pending row: found %v journal %v err %v", snap.Found(), snap.HasJournal(), err)
	}
	var armed approvalops.Operation
	var deadline time.Time
	keep, promote, cleanup := c.RestoreLocked(ix, snap, func(op approvalops.Operation, at time.Time) { armed, deadline = op, at })
	if !keep || cleanup != "" || !promote.IsZero() || !deadline.Equal(created.Add(30*time.Minute)) {
		t.Fatalf("keep %v promote %v cleanup %q deadline %v", keep, promote, cleanup, deadline)
	}
	if out, err := armed.Apply(ctx, allow()); err != nil || out != `{"sent":true}` {
		t.Fatalf("the restored card's answer: %q %v", out, err)
	}
	armed.Discard(ctx, "denied")
	want := []string{"send m1/s1 ix1", "discard send ix1 denied"}
	if !slices.Equal(h.asked, want) {
		t.Fatalf("asked %q, want %q", h.asked, want)
	}

	h.window = 2 * time.Hour
	if _, promote, _ := c.RestoreLocked(ix, snap, func(approvalops.Operation, time.Time) {}); !promote.Equal(created.Add(2 * time.Hour)) {
		t.Fatalf("promoted to %v, want the waiting window from creation", promote)
	}
	h.journal = true
	if snap, _ = c.ReadForRestore(ctx, st, ix); !snap.HasJournal() {
		t.Fatal("the journal's entry was not read")
	}
	if _, promote, _ := c.RestoreLocked(ix, snap, func(approvalops.Operation, time.Time) {}); !promote.IsZero() {
		t.Fatalf("a card past the call's wait promoted to %v", promote)
	}

	st.rows["ix1"] = preparedRow{state: db.PreparedApprovalExecuting, createdAt: created, expiresAt: created.Add(time.Hour), envelope: env}
	snap, _ = c.ReadForRestore(ctx, st, ix)
	if keep, _, cleanup := c.RestoreLocked(ix, snap, nil); keep || cleanup != db.PreparedApprovalExecuting {
		t.Fatalf("an executing row: keep %v cleanup %q", keep, cleanup)
	}
	st.rows["ix1"] = preparedRow{state: db.PreparedApprovalPending, createdAt: created, expiresAt: created.Add(-time.Minute), envelope: env}
	snap, _ = c.ReadForRestore(ctx, st, ix)
	if keep, _, cleanup := c.RestoreLocked(ix, snap, nil); keep || cleanup != db.PreparedApprovalExpired {
		t.Fatalf("an expired row: keep %v cleanup %q", keep, cleanup)
	}

	ix.ToolName = "restores_itself"
	if snap, _ := c.ReadForRestore(ctx, st, ix); snap.Found() {
		t.Fatal("read the row of a card that comes back by itself")
	}
}

// A card that cannot come back ends in its row, its history and, once the call stopped waiting, its journal.
func TestFinalizeUnrestoredEndsTheCard(t *testing.T) {
	h, st := storedHost(t)
	c := New(h)
	ctx := context.Background()
	created := time.Now().UTC().Truncate(time.Microsecond)
	ix, d := sendCard(t, "ix1", created, created.Add(-time.Minute))
	env, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	st.rows["ix1"] = preparedRow{state: db.PreparedApprovalPending, createdAt: created, expiresAt: created.Add(-time.Minute), envelope: env}
	h.journal = true
	snap, err := c.ReadForRestore(ctx, st, ix)
	if err != nil {
		t.Fatal(err)
	}
	c.FinalizeUnrestored(ctx, ix, snap, db.PreparedApprovalExpired)
	if got := st.rows["ix1"].state; got != db.PreparedApprovalExpired {
		t.Fatalf("row %q, want expired", got)
	}
	want := []string{"end ix1 expired", "resolved ix1", "journal ix1 expired finalized"}
	if !slices.Equal(h.asked, want) {
		t.Fatalf("asked %q, want %q", h.asked, want)
	}
}

// An own setting's card carries out only the owner's own yes, with what its card proposed; a sensitive change is
// never durable.
func TestAssistantSettingNeedsTheOwnersYes(t *testing.T) {
	h := newFakeHost(t)
	c := New(h)
	call := assistantwire.ToolCall{MachineID: "m1", SessionID: "s1"}
	card := proto.Interaction{ID: "ix1", CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC()}
	if BuildAssistantSetting(call, "persona_settings", "set", "k", json.RawMessage(`1`), i18n.Lang("en"), "p", "dg", true, false, card, "", "", "") != nil {
		t.Fatal("a sensitive change got a durable descriptor")
	}
	d := BuildAssistantSetting(call, "persona_settings", "set", "k", json.RawMessage(`1`), i18n.Lang("en"), "p", "dg", false, false, card, "", "", "")
	if d == nil {
		t.Fatal("no durable descriptor")
	}
	if _, err := run(c, *d, proto.Resolution{Dismiss: true}); !errors.Is(err, approvalops.ErrNotApplied) {
		t.Fatalf("a dismissed card: %v, want ErrNotApplied", err)
	}
	if len(h.asked) != 0 {
		t.Fatalf("a dismissed card asked %q", h.asked)
	}
	if out, err := run(c, *d, allow()); err != nil || out != "ok" {
		t.Fatalf("an allowed card: %q %v", out, err)
	}
	if want := []string{"own m1/s1 set k=1 en p dg"}; !slices.Equal(h.asked, want) {
		t.Fatalf("asked %q, want %q", h.asked, want)
	}
}

// A setting the hub keeps is applied or discarded by the hub, by card, and only an owner's own allow applies it.
func TestHubSettingGoesToTheHub(t *testing.T) {
	h := newFakeHost(t)
	h.hubKeeps = true
	c := New(h)
	d := BuildHubSetting(proto.Interaction{ID: "ix1", MachineID: "m1", SessionID: "s1"}, "", "", "")
	if d == nil || d.ToolName() != "persona_settings" {
		t.Fatalf("descriptor %+v", d)
	}
	if _, err := run(c, *d, proto.Resolution{Dismiss: true}); !errors.Is(err, approvalops.ErrNotApplied) {
		t.Fatalf("a dismissed card: %v, want ErrNotApplied", err)
	}
	if len(h.asked) != 0 {
		t.Fatalf("a dismissed card asked %q", h.asked)
	}
	if out, err := run(c, *d, allow()); err != nil || out != "applied" {
		t.Fatalf("applied %q %v", out, err)
	}
	entry, _ := c.preparedExecutorFor(approvalops.FamilyHubSetting)
	entry.discard(context.Background(), *d, "expired")
	if want := []string{"hub apply ix1", "hub discard ix1 expired"}; !slices.Equal(h.asked, want) {
		t.Fatalf("asked %q, want %q", h.asked, want)
	}
}

func TestRestoreLockedUsesDBNowUnderManagerPostgresClockSkew(t *testing.T) {
	h := newFakeHost(t)
	c := New(h)
	now := time.Now().UTC()
	created := now.Add(-time.Minute)
	goDeadline := now.Add(15 * time.Minute)
	ix := proto.Interaction{
		ID: "ix_skew_restore", Kind: proto.IxPermission, MachineID: "m1", SessionID: "s1",
		ToolName: "message_send", CreatedAt: created, ExpiresAt: goDeadline, Resumable: true,
	}
	d, err := approvalops.NewDurable(approvalops.FamilyMessageSend, "message_send", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	d = d.WithOrigin("m1", "s1").WithOccurrence(ix.ID, created, goDeadline)

	// Manager Go clock is +20m ahead of Postgres: snap.expiresAt (PG clock = now - 5m) is
	// in the past relative to Go time.Now(), but 15m ahead of snap.dbNow (PG clock = now - 20m).
	pgNow := now.Add(-20 * time.Minute)
	snap := RestoreSnapshot{
		found:        true,
		state:        db.PreparedApprovalPending,
		createdAt:    created,
		expiresAt:    pgNow.Add(15*time.Minute - 10*time.Millisecond), // small PG roundtrip jitter
		dbNow:        pgNow,
		durable:      d,
		validDurable: true,
		hasJournal:   true,
	}
	var armedDeadline time.Time
	keep, _, cleanup := c.RestoreLocked(ix, snap, func(_ approvalops.Operation, deadline time.Time) {
		armedDeadline = deadline
	})
	if !keep || cleanup != "" {
		t.Fatalf("RestoreLocked(+20m manager clock ahead of PG) = (keep=%v, cleanup=%q), want (true, \"\")", keep, cleanup)
	}
	if !armedDeadline.Equal(goDeadline) {
		t.Fatalf("armedDeadline = %v, want preserved Go deadline %v", armedDeadline, goDeadline)
	}

	// Conversely, if Postgres says the row expired (expiresAt <= dbNow), reject even if Go clock still thinks it's live.
	snapExpired := snap
	snapExpired.expiresAt = pgNow.Add(-time.Second)
	keep, _, cleanup = c.RestoreLocked(ix, snapExpired, func(approvalops.Operation, time.Time) {})
	if keep || cleanup != db.PreparedApprovalExpired {
		t.Fatalf("RestoreLocked(PG-expired) = (keep=%v, cleanup=%q), want (false, expired)", keep, cleanup)
	}
}

type clockedLifecycleStore struct {
	*preparedStore
	dbNow time.Time
}

var _ preparedApprovalLifecycleStore = (*clockedLifecycleStore)(nil)

func (s *clockedLifecycleStore) SavePreparedApprovalTracked(_ context.Context, rec db.PreparedApprovalLifecycle) error {
	s.rows[rec.InteractionID] = preparedRow{state: db.PreparedApprovalPending, createdAt: rec.CreatedAt, expiresAt: rec.ExpiresAt, envelope: rec.Envelope}
	return nil
}

func (s *clockedLifecycleStore) ReservePreparedApprovalComposing(_ context.Context, rec db.PreparedApprovalLifecycle) error {
	s.rows[rec.InteractionID] = preparedRow{state: db.PreparedApprovalComposing, createdAt: rec.CreatedAt, expiresAt: rec.ExpiresAt, envelope: rec.Envelope}
	return nil
}

func (s *clockedLifecycleStore) CancelComposingPreparedApproval(_ context.Context, id string, _ time.Time) (bool, error) {
	row, ok := s.rows[id]
	if !ok || row.state != db.PreparedApprovalComposing {
		return false, nil
	}
	row.state = db.PreparedApprovalCancelled
	s.rows[id] = row
	return true, nil
}

func (s *clockedLifecycleStore) PromotePreparedApprovalFromComposing(_ context.Context, id string, _, expiresAt time.Time, envelope []byte) (bool, string, error) {
	row, ok := s.rows[id]
	if !ok || row.state != db.PreparedApprovalComposing {
		return false, row.state, nil
	}
	row.state, row.expiresAt, row.envelope = db.PreparedApprovalPending, expiresAt, envelope
	s.rows[id] = row
	return true, row.state, nil
}

func (s *clockedLifecycleStore) WithdrawPreparedApproval(_ context.Context, id, reason string, _ time.Time) (bool, db.PreparedApprovalLifecycle, bool, error) {
	row, ok := s.rows[id]
	if !ok {
		return false, db.PreparedApprovalLifecycle{}, false, nil
	}
	return false, db.PreparedApprovalLifecycle{
		InteractionID: id, State: row.state, CreatedAt: row.createdAt, ExpiresAt: row.expiresAt,
		Envelope: row.envelope, WithdrawReason: reason, DBNow: s.dbNow,
	}, true, nil
}

func (s *clockedLifecycleStore) GetPreparedApprovalLifecycle(_ context.Context, id string) (db.PreparedApprovalLifecycle, bool, error) {
	row, ok := s.rows[id]
	if !ok {
		return db.PreparedApprovalLifecycle{}, false, nil
	}
	return db.PreparedApprovalLifecycle{
		InteractionID: id, State: row.state, CreatedAt: row.createdAt, ExpiresAt: row.expiresAt,
		Envelope: row.envelope, DBNow: s.dbNow,
	}, true, nil
}

func (s *clockedLifecycleStore) FindActiveMessageSendByOrigin(_ context.Context, _ []string, _, _, _, _ string, _ time.Time) (*db.PreparedApprovalLifecycle, *db.PreparedApprovalLifecycle, error) {
	return nil, nil, nil
}

func (s *clockedLifecycleStore) ListActiveMessageSendApprovalsForOrigin(_ context.Context, _ []string, _ string, _ time.Time, _ int) ([]db.PreparedApprovalLifecycle, error) {
	return nil, nil
}

func TestPreparedApprovalReadWithClockAndLifecyclePaths(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	created := now.Add(-time.Minute)
	goDeadline := now.Add(15 * time.Minute)

	makeRow := func(t *testing.T, id string) (proto.Interaction, []byte) {
		t.Helper()
		ix, d := sendCard(t, id, created, goDeadline)
		env, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		return ix, env
	}

	// 1. Lifecycle store with Manager Go clock +20m ahead of Postgres (pgNow = now - 20m):
	// pgExpires = pgNow + 15m (= now - 5m, in the past vs Go time.Now(), but +15m alive vs pgNow).
	t.Run("lifecycle-store-manager-ahead-20m", func(t *testing.T) {
		pgNow := now.Add(-20 * time.Minute)
		pgLiveExp := pgNow.Add(15*time.Minute - 5*time.Millisecond)
		pgDeadExp := pgNow.Add(-time.Second)

		h := newFakeHost(t)
		st := &clockedLifecycleStore{preparedStore: newPreparedStore(), dbNow: pgNow}
		h.SetStore(st)
		h.journal = true
		c := New(h)

		// readPreparedApprovalWithClock captures non-zero DBNow from GetPreparedApprovalLifecycle.
		ixLive, envLive := makeRow(t, "ix_lc_live")
		st.rows[ixLive.ID] = preparedRow{state: db.PreparedApprovalPending, createdAt: created, expiresAt: pgLiveExp, envelope: envLive}
		st.records[ixLive.ID] = &db.InteractionRecord{Interaction: ixLive, Status: "pending"}

		state, _, gotExp, gotDBNow, _, found, err := readPreparedApprovalWithClock(ctx, st, ixLive.ID)
		if err != nil || !found || state != db.PreparedApprovalPending || !gotExp.Equal(pgLiveExp) || !gotDBNow.Equal(pgNow) {
			t.Fatalf("readPreparedApprovalWithClock(lifecycle) = (state=%q, exp=%v, dbNow=%v, found=%v, err=%v)", state, gotExp, gotDBNow, found, err)
		}

		// ReadForRestore -> RestoreLocked keeps the card and preserves the Go deadline despite pgLiveExp < time.Now().
		snap, err := c.ReadForRestore(ctx, st, ixLive)
		if err != nil || !snap.Found() || !snap.dbNow.Equal(pgNow) {
			t.Fatalf("ReadForRestore(lifecycle) = (%+v, err=%v)", snap, err)
		}
		var armed time.Time
		keep, _, cleanup := c.RestoreLocked(ixLive, snap, func(_ approvalops.Operation, dl time.Time) { armed = dl })
		if !keep || cleanup != "" || !armed.Equal(goDeadline) {
			t.Fatalf("RestoreLocked(lifecycle live) = (keep=%v, cleanup=%q, armed=%v), want (true, \"\", %v)", keep, cleanup, armed, goDeadline)
		}

		// RetainWaitingWithAbort keeps the live PG row even though pgLiveExp < time.Now().
		retained, err := c.RetainWaitingWithAbort(ctx, JournalEntry{ID: ixLive.ID, CreatedAt: created}, func() bool { return false }, nil)
		if err != nil || !retained {
			t.Fatalf("RetainWaitingWithAbort(lifecycle live) = (%v, %v), want (true, nil)", retained, err)
		}

		// FinishExpired finishes an unexpired PG row as 'cancelled' (NOT 'expired') even though pgLiveExp < time.Now().
		c.FinishExpired(ctx, ixLive)
		if got := st.rows[ixLive.ID].state; got != db.PreparedApprovalCancelled {
			t.Fatalf("FinishExpired(lifecycle live) state = %q, want %q", got, db.PreparedApprovalCancelled)
		}

		// PG-expired row (pgDeadExp < pgNow): RetainWaitingWithAbort rejects, ReadForRestore/RestoreLocked returns expired,
		// and FinishExpired marks it 'expired' even when Manager Go clock is behind PG (pgDeadExp > time.Now()).
		ixDead, envDead := makeRow(t, "ix_lc_dead")
		st.rows[ixDead.ID] = preparedRow{state: db.PreparedApprovalPending, createdAt: created, expiresAt: pgDeadExp, envelope: envDead}
		st.records[ixDead.ID] = &db.InteractionRecord{Interaction: ixDead, Status: "pending"}

		retained, err = c.RetainWaitingWithAbort(ctx, JournalEntry{ID: ixDead.ID, CreatedAt: created}, func() bool { return false }, nil)
		if err != nil || retained {
			t.Fatalf("RetainWaitingWithAbort(lifecycle PG-expired) = (%v, %v), want (false, nil)", retained, err)
		}
		snapDead, err := c.ReadForRestore(ctx, st, ixDead)
		if err != nil || !snapDead.Found() {
			t.Fatalf("ReadForRestore(lifecycle dead) = (%+v, err=%v)", snapDead, err)
		}
		if keep, _, cleanup := c.RestoreLocked(ixDead, snapDead, func(approvalops.Operation, time.Time) {}); keep || cleanup != db.PreparedApprovalExpired {
			t.Fatalf("RestoreLocked(lifecycle PG-expired) = (%v, %q), want (false, expired)", keep, cleanup)
		}

		// Also verify FinishExpired marks PG-expired row as 'expired' when Manager Go clock lags PG by 20m
		// (pgNow = now + 20m, so pgExpires = pgNow - 1s is STILL > Go time.Now()!).
		st.dbNow = now.Add(20 * time.Minute)
		st.rows[ixDead.ID] = preparedRow{state: db.PreparedApprovalPending, createdAt: created, expiresAt: st.dbNow.Add(-time.Second), envelope: envDead}
		c.FinishExpired(ctx, ixDead)
		if got := st.rows[ixDead.ID].state; got != db.PreparedApprovalExpired {
			t.Fatalf("FinishExpired(lifecycle PG-expired under lagging Go clock) state = %q, want %q", got, db.PreparedApprovalExpired)
		}
	})

	// 2. Plain preparedApprovalStore (no lifecycle store, DBNow.IsZero()): falls back cleanly to Go time.Now().
	t.Run("plain-store-fallback-zero-dbnow", func(t *testing.T) {
		h, st := storedHost(t)
		h.journal = true
		c := New(h)

		ixLive, envLive := makeRow(t, "ix_plain_live")
		st.rows[ixLive.ID] = preparedRow{state: db.PreparedApprovalPending, createdAt: created, expiresAt: goDeadline, envelope: envLive}
		st.records[ixLive.ID] = &db.InteractionRecord{Interaction: ixLive, Status: "pending"}

		_, _, _, gotDBNow, _, found, err := readPreparedApprovalWithClock(ctx, st, ixLive.ID)
		if err != nil || !found || !gotDBNow.IsZero() {
			t.Fatalf("readPreparedApprovalWithClock(plain) = (dbNow=%v, found=%v, err=%v), want zero dbNow", gotDBNow, found, err)
		}
		snap, err := c.ReadForRestore(ctx, st, ixLive)
		if err != nil || !snap.Found() || !snap.dbNow.IsZero() {
			t.Fatalf("ReadForRestore(plain) = (%+v, err=%v)", snap, err)
		}
		var armed time.Time
		if keep, _, cleanup := c.RestoreLocked(ixLive, snap, func(_ approvalops.Operation, dl time.Time) { armed = dl }); !keep || cleanup != "" || !armed.Equal(goDeadline) {
			t.Fatalf("RestoreLocked(plain live) = (%v, %q, %v)", keep, cleanup, armed)
		}
		if retained, err := c.RetainWaitingWithAbort(ctx, JournalEntry{ID: ixLive.ID, CreatedAt: created}, func() bool { return false }, nil); err != nil || !retained {
			t.Fatalf("RetainWaitingWithAbort(plain live) = (%v, %v), want (true, nil)", retained, err)
		}
		c.FinishExpired(ctx, ixLive)
		if got := st.rows[ixLive.ID].state; got != db.PreparedApprovalCancelled {
			t.Fatalf("FinishExpired(plain live) state = %q, want %q", got, db.PreparedApprovalCancelled)
		}

		ixExp, envExp := makeRow(t, "ix_plain_exp")
		st.rows[ixExp.ID] = preparedRow{state: db.PreparedApprovalPending, createdAt: created, expiresAt: now.Add(-time.Minute), envelope: envExp}
		st.records[ixExp.ID] = &db.InteractionRecord{Interaction: ixExp, Status: "pending"}
		if retained, err := c.RetainWaitingWithAbort(ctx, JournalEntry{ID: ixExp.ID, CreatedAt: created}, func() bool { return false }, nil); err != nil || retained {
			t.Fatalf("RetainWaitingWithAbort(plain expired) = (%v, %v), want (false, nil)", retained, err)
		}
		c.FinishExpired(ctx, ixExp)
		if got := st.rows[ixExp.ID].state; got != db.PreparedApprovalExpired {
			t.Fatalf("FinishExpired(plain expired) state = %q, want %q", got, db.PreparedApprovalExpired)
		}
	})
}

type drUncertainJournalHost struct {
	*fakeHost
	onFinish func(context.Context, proto.Interaction, string, string, bool)
}

func (h *drUncertainJournalHost) FinishJournal(ctx context.Context, ix proto.Interaction, status, text string, finalized bool) {
	h.fakeHost.FinishJournal(ctx, ix, status, text, finalized)
	if h.onFinish != nil {
		h.onFinish(ctx, ix, status, text, finalized)
	}
}

type drUncertainJournalPort struct {
	*platformtest.FakeBase
	retainDurable func(context.Context, JournalEntry) (bool, error)
	reconcile     func(context.Context)
	delivered     chan JournalEntry
	finished      []JournalEntry
}

func (p *drUncertainJournalPort) LeaseContext() context.Context { return context.Background() }
func (p *drUncertainJournalPort) DeliverResult(_ context.Context, entry JournalEntry) error {
	p.delivered <- entry
	return nil
}
func (p *drUncertainJournalPort) FinishRecovered(entry JournalEntry) error {
	p.finished = append(p.finished, entry)
	return nil
}
func (p *drUncertainJournalPort) RevokeDetachedGrant(context.Context, JournalEntry) error {
	return nil
}
func (p *drUncertainJournalPort) RetainDetachedWaiting(context.Context, JournalEntry) (bool, error) {
	return false, nil
}
func (p *drUncertainJournalPort) RetainDurableWaiting(ctx context.Context, entry JournalEntry) (bool, error) {
	return p.retainDurable(ctx, entry)
}
func (p *drUncertainJournalPort) OwnsDetachedWaiting(JournalEntry) bool { return false }
func (p *drUncertainJournalPort) OwnsDurableWaiting(JournalEntry) bool  { return false }
func (p *drUncertainJournalPort) RestoreInteractions(context.Context)   {}
func (p *drUncertainJournalPort) ReconcileInterrupted(ctx context.Context) {
	p.reconcile(ctx)
}
func (p *drUncertainJournalPort) HistoryTimeout() time.Duration { return time.Second }

// DR promotion transitions in-flight prepared_approvals to 'uncertain'. On restart,
// JournalFlow.Recover -> RetainWaitingWithAbort must mark the surviving journal entry
// "failed" with journalUncertainApplyText and NEVER rewrite it as "cancelled / nothing applied".
func TestJournalFlowRecoverDRUncertainNeverCancelled(t *testing.T) {
	ctx := t.Context()
	baseHost, st := storedHost(t)
	created := time.Now().UTC().Truncate(time.Microsecond)
	expires := created.Add(time.Hour)
	ix, d := sendCard(t, "ix_dr_uncertain", created, expires)
	env, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	st.rows[ix.ID] = preparedRow{state: db.PreparedApprovalUncertain, createdAt: created, expiresAt: expires, envelope: env}
	st.records[ix.ID] = &db.InteractionRecord{Interaction: ix, Status: "pending"}

	// Seed an unanswered waiting journal entry (exact shape persisted before DR failover).
	if err := st.PutSetting(ctx, JournalSetting, []JournalEntry{{
		ID:           ix.ID,
		MachineID:    ix.MachineID,
		SessionID:    ix.SessionID,
		CreatedAt:    created,
		Kind:         proto.IxPermission,
		Summary:      "Send mail",
		WaitingUntil: expires,
		UpdatedAt:    created,
	}}); err != nil {
		t.Fatal(err)
	}

	var flow JournalFlow
	port := &drUncertainJournalPort{
		FakeBase:  baseHost.FakeBase,
		delivered: make(chan JournalEntry, 4),
	}
	host := &drUncertainJournalHost{
		fakeHost: baseHost,
		onFinish: func(fCtx context.Context, fix proto.Interaction, status, text string, finalized bool) {
			flow.Finished(port, fCtx, fix, status, text, finalized)
		},
	}
	c := New(host)
	port.reconcile = func(rCtx context.Context) { c.ReconcileInterrupted(rCtx) }
	port.retainDurable = func(rCtx context.Context, entry JournalEntry) (bool, error) {
		return c.RetainWaitingWithAbort(rCtx, entry, func() bool { return false }, nil)
	}

	flow.Recover(port, ctx)

	var delivered JournalEntry
	select {
	case delivered = <-port.delivered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for recovered uncertain approval delivery")
	}
	if delivered.Status != "failed" {
		t.Fatalf("delivered status = %q, want failed (must NEVER be cancelled)", delivered.Status)
	}
	if !strings.Contains(delivered.Result, journalUncertainApplyText) {
		t.Fatalf("delivered result = %q, want uncertain apply warning", delivered.Result)
	}
	if strings.Contains(delivered.Result, journalRestartCancelledText) {
		t.Fatalf("delivered result falsely claims nothing was applied: %q", delivered.Result)
	}
	if got := st.rows[ix.ID].state; got != db.PreparedApprovalUncertain {
		t.Fatalf("prepared_approvals state mutated to %q, want uncertain", got)
	}
	if !slices.Contains(host.asked, "end "+ix.ID+" failed") {
		t.Fatalf("expected interaction end as failed, asked=%q", host.asked)
	}

	// Mismatched occurrence (different CreatedAt under same ID) must NOT be misclassified.
	baseHost2, st2 := storedHost(t)
	st2.rows[ix.ID] = preparedRow{state: db.PreparedApprovalUncertain, createdAt: created.Add(-time.Hour), expiresAt: expires, envelope: env}
	c2 := New(baseHost2)
	keep, err := c2.RetainWaitingWithAbort(ctx, JournalEntry{
		ID: ix.ID, MachineID: ix.MachineID, SessionID: ix.SessionID, CreatedAt: created.Add(time.Minute),
	}, func() bool { return false }, nil)
	if err != nil || keep || len(baseHost2.asked) != 0 {
		t.Fatalf("mismatched occurrence should not finalize: keep=%v err=%v asked=%q", keep, err, baseHost2.asked)
	}
}
