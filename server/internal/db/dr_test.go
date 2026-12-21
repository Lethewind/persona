package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDRQuarantineAndEventsCRUD(t *testing.T) {
	ctx, d := t.Context(), open(t)

	q, err := d.GetDRQuarantine(ctx)
	if err != nil {
		t.Fatalf("GetDRQuarantine empty: %v", err)
	}
	if q.Active || q.Cause != "" {
		t.Fatalf("empty quarantine = %+v, want inactive", q)
	}

	if err := d.SetDRQuarantine(ctx, DRQuarantine{Active: true, Cause: "bogus"}); err == nil {
		t.Fatal("expected error for invalid quarantine cause")
	}
	if err := d.SetDRQuarantine(ctx, DRQuarantine{Active: true, Cause: DRQuarantineCauseNone}); err == nil {
		t.Fatal("expected error for active quarantine with empty cause")
	}
	if _, err := DRQuarantineTable("bogus"); err == nil {
		t.Fatal("expected error for invalid DRQuarantineTable part")
	}
	if _, err := DREventsTable("bogus"); err == nil {
		t.Fatal("expected error for invalid DREventsTable part")
	}
	if _, err := d.ListDRUncertainSideEffects(ctx, "", "bogus_state", 10); err == nil {
		t.Fatal("expected error for invalid uncertain state filter")
	}

	want := DRQuarantine{
		Active:       true,
		Cause:        DRQuarantineCauseSelfFenced,
		PromoteRef:   "prom-1",
		LocalTerm:    12,
		ObservedTerm: 112,
		ObservedFrom: "hub-peer-2",
		Reason:       "higher term observed",
		Operator:     "ops",
	}
	if err := d.SetDRQuarantine(ctx, want); err != nil {
		t.Fatalf("SetDRQuarantine active: %v", err)
	}
	got, err := d.GetDRQuarantine(ctx)
	if err != nil {
		t.Fatalf("GetDRQuarantine active: %v", err)
	}
	if !got.Active || got.Cause != want.Cause || got.PromoteRef != want.PromoteRef ||
		got.LocalTerm != 12 || got.ObservedTerm != 112 || got.ObservedFrom != "hub-peer-2" ||
		got.ActivatedAt.IsZero() || !got.LiftedAt.IsZero() {
		t.Fatalf("quarantine mismatch: got %+v", got)
	}

	if err := d.SetDRQuarantine(ctx, DRQuarantine{
		Active:     false,
		Cause:      DRQuarantineCauseNone,
		PromoteRef: "prom-1",
		Operator:   "ops",
	}); err != nil {
		t.Fatalf("SetDRQuarantine lift: %v", err)
	}
	lifted, err := d.GetDRQuarantine(ctx)
	if err != nil {
		t.Fatalf("GetDRQuarantine lifted: %v", err)
	}
	if lifted.Active || lifted.LiftedAt.IsZero() || lifted.ActivatedAt.IsZero() {
		t.Fatalf("lifted quarantine = %+v", lifted)
	}

	if _, err := d.RecordDREvent(ctx, DREvent{Event: "bogus", Outcome: DREventOutcomeOK}); err == nil {
		t.Fatal("expected error for invalid event kind")
	}
	if _, err := d.RecordDREvent(ctx, DREvent{Event: DREventKindVerify, Outcome: "bogus"}); err == nil {
		t.Fatal("expected error for invalid event outcome")
	}
	if _, err := d.RecordDREvent(ctx, DREvent{Event: DREventKindVerify, Outcome: DREventOutcomeOK, Detail: json.RawMessage(`[]`)}); err == nil {
		t.Fatal("expected error for non-object event detail")
	}

	seq1, err := d.RecordDREvent(ctx, DREvent{
		Event:    DREventKindBackup,
		Outcome:  DREventOutcomeOK,
		Operator: "cron",
		Detail:   json.RawMessage(`{"bytes":1234}`),
	})
	if err != nil || seq1 <= 0 {
		t.Fatalf("RecordDREvent backup: seq=%d err=%v", seq1, err)
	}
	seq2, err := d.RecordDREvent(ctx, DREvent{
		Event:    DREventKindVerify,
		Outcome:  DREventOutcomeOK,
		Operator: "drill",
	})
	if err != nil || seq2 <= seq1 {
		t.Fatalf("RecordDREvent verify: seq=%d err=%v", seq2, err)
	}

	events, err := d.ListDREvents(ctx, "", 10)
	if err != nil || len(events) != 2 || events[0].Seq != seq2 || events[1].Seq != seq1 {
		t.Fatalf("ListDREvents = %+v, err=%v", events, err)
	}
	// DREvent.Detail must serialize as a JSON object, never base64.
	encoded, err := json.Marshal(events[1])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"detail":{"bytes":1234}`) {
		t.Fatalf("DREvent.Detail did not serialize as JSON object: %s", encoded)
	}
	latest, ok, err := d.LatestDREvent(ctx, DREventKindVerify, DREventOutcomeOK)
	if err != nil || !ok || latest.Seq != seq2 {
		t.Fatalf("LatestDREvent = %+v ok=%v err=%v", latest, ok, err)
	}
	// Explicit part routing on AllSets separates hub_dr_* and manager_dr_*.
	if err := d.SetDRQuarantineFor(ctx, "hub", DRQuarantine{Active: true, Cause: DRQuarantineCauseManual, Reason: "hub test"}); err != nil {
		t.Fatalf("SetDRQuarantineFor(hub): %v", err)
	}
	hq, err := d.GetDRQuarantineFor(ctx, "hub")
	if err != nil || !hq.Active || hq.Cause != DRQuarantineCauseManual {
		t.Fatalf("GetDRQuarantineFor(hub) = %+v, err=%v", hq, err)
	}
	mq, err := d.GetDRQuarantineFor(ctx, "manager")
	if err != nil || mq.Active {
		t.Fatalf("GetDRQuarantineFor(manager) should still be inactive, got %+v, err=%v", mq, err)
	}
}

func TestPromoteHubDBTxRealPG(t *testing.T) {
	ctx := t.Context()
	d, err := Open(ctx, migratedDatabase(t, HubSet), HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)

	if err := d.SaveMeshGroup(ctx, "hub-a", "hub-a", 5); err != nil {
		t.Fatal(err)
	}
	if err := d.SaveBusIdentity(ctx, BusIdentity{ID: "assistant", Role: "manager", Name: "Assistant"}, "hash-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE bus_identities SET bus_epoch = 3, writer_epoch = 7 WHERE id = 'assistant'`); err != nil {
		t.Fatal(err)
	}
	if err := d.PutSetting(ctx, "hub.event_log", map[string]any{"stream": "s1", "seq": 42}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO sent_messages (client_msg_id, machine_id, session_id, state) VALUES
			('sm-inflight', 'm1', 's1', 'sending'),
			('sm-done', 'm1', 's1', 'delivered');
		INSERT INTO client_ops (id, device_id, kind, target, digest, state, recovered_at) VALUES
			('11111111-1111-1111-1111-111111111111', 'd1', 'send', '{}', 'dig1', 'pending', NULL),
			('33333333-3333-3333-3333-333333333333', 'd1', 'send', '{}', 'dig3', 'unknown', now()),
			('22222222-2222-2222-2222-222222222222', 'd1', 'send', '{}', 'dig2', 'done', NULL);
		INSERT INTO hub_push_sent (push_id, at, level, manager, outcome) VALUES
			('push-pending', now(), 'alert', 'assistant', 'pending'),
			('push-accepted', now(), 'alert', 'assistant', 'accepted');
	`); err != nil {
		t.Fatal(err)
	}

	wmBefore, err := d.ReadDRWatermark(ctx, "hub")
	if err != nil {
		t.Fatalf("ReadDRWatermark hub: %v", err)
	}
	if wmBefore.MeshTerm != 5 || wmBefore.MaxBusEpoch != 3 || wmBefore.MaxWriterEpoch != 7 || wmBefore.TableRows["sent_messages"] != 2 {
		t.Fatalf("unexpected hub watermark: %+v", wmBefore)
	}

	res, err := d.PromoteHubDBTx(ctx, "prom-hub-1", "hub-a", "ops", "region failover", "inst-new-1")
	if err != nil {
		t.Fatalf("PromoteHubDBTx: %v", err)
	}
	if res.MeshTerm != 105 || res.BusIdentitiesBumped != 1 || res.MaxBusEpoch != 103 || res.MaxWriterEpoch != 107 ||
		res.SentMessagesMarked != 1 || res.ClientOpsMarked != 2 || res.HubPushesMarked != 1 || res.EventSeq <= 0 {
		t.Fatalf("unexpected PromoteHubDBTx result: %+v", res)
	}

	// Verify quarantine active with bumped local_term.
	q, err := d.GetDRQuarantine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !q.Active || q.Cause != DRQuarantineCausePromote || q.PromoteRef != "prom-hub-1" || q.LocalTerm != 105 {
		t.Fatalf("hub quarantine = %+v", q)
	}

	// Verify mesh_group term and bus_identities epochs bumped monotonically by +100.
	_, term, ok, err := d.MeshGroup(ctx, "hub-a")
	if err != nil || !ok || term != 105 {
		t.Fatalf("MeshGroup = (%d, %v, %v), want 105", term, ok, err)
	}
	var busEpoch, writerEpoch int64
	if err := d.pool.QueryRow(ctx, `SELECT bus_epoch, writer_epoch FROM bus_identities WHERE id = 'assistant'`).Scan(&busEpoch, &writerEpoch); err != nil {
		t.Fatal(err)
	}
	if busEpoch != 103 || writerEpoch != 107 {
		t.Fatalf("bus_identities epochs = (%d, %d), want (103, 107)", busEpoch, writerEpoch)
	}

	// Verify dr.instance_id updated and hub.event_log removed.
	var inst string
	if found, err := d.Setting(ctx, DRInstanceSettingKey, &inst); err != nil || !found || inst != "inst-new-1" {
		t.Fatalf("dr.instance_id = (%q, %v, %v)", inst, found, err)
	}
	var dummy json.RawMessage
	if found, err := d.Setting(ctx, "hub.event_log", &dummy); err != nil || found {
		t.Fatalf("hub.event_log should be cleared, found=%v err=%v", found, err)
	}

	// Verify in-flight Hub side effects transitioned without touching settled rows.
	if st, err := d.SendState(ctx, "sm-inflight"); err != nil || st != SendStateUnknown {
		t.Fatalf("sm-inflight state = %q, err=%v", st, err)
	}
	if st, err := d.SendState(ctx, "sm-done"); err != nil || st != SendStateDelivered {
		t.Fatalf("sm-done state = %q, err=%v", st, err)
	}
	// Both pending and previously-recovered unknown client_ops must have recovered_at cleared
	// so neither FinishClientOp nor ForgetClientOp from a pre-DR slot can mutate or delete them.
	for _, id := range []string{"11111111-1111-1111-1111-111111111111", "33333333-3333-3333-3333-333333333333"} {
		op, err := d.ClientOp(ctx, id)
		if err != nil || op == nil || op.State != "unknown" || op.RecoveredAt != nil {
			t.Fatalf("client_op %s = %+v, err=%v", id, op, err)
		}
		if err := d.FinishClientOp(ctx, id, "done", json.RawMessage(`{"ok":true}`)); err != nil {
			t.Fatal(err)
		}
		if err := d.ForgetClientOp(ctx, id); err != nil {
			t.Fatal(err)
		}
		if opAfter, err := d.ClientOp(ctx, id); err != nil || opAfter == nil || opAfter.State != "unknown" {
			t.Fatalf("client_op %s after late finish/forget = %+v, err=%v", id, opAfter, err)
		}
	}
	var pushPendingOutcome, pushAcceptedOutcome string
	if err := d.pool.QueryRow(ctx, `SELECT outcome FROM hub_push_sent WHERE push_id = 'push-pending'`).Scan(&pushPendingOutcome); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT outcome FROM hub_push_sent WHERE push_id = 'push-accepted'`).Scan(&pushAcceptedOutcome); err != nil {
		t.Fatal(err)
	}
	if pushPendingOutcome != "unknown" || pushAcceptedOutcome != "accepted" {
		t.Fatalf("hub_push_sent outcomes = (%q, %q), want (unknown, accepted)", pushPendingOutcome, pushAcceptedOutcome)
	}
}

func TestPromoteHubDBTxSeedsUnseededMeshGroup(t *testing.T) {
	ctx := t.Context()
	d, err := Open(ctx, migratedDatabase(t, HubSet), HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)

	if err := d.PutSetting(ctx, "hub_id", "hub-solo"); err != nil {
		t.Fatal(err)
	}
	res, err := d.PromoteHubDBTx(ctx, "prom-solo", "", "ops", "", "")
	if err != nil {
		t.Fatalf("PromoteHubDBTx solo: %v", err)
	}
	if res.MeshTerm != DRPromoteEpochBump {
		t.Fatalf("solo MeshTerm = %d, want %d", res.MeshTerm, DRPromoteEpochBump)
	}
	center, term, ok, err := d.MeshGroup(ctx, "hub-solo")
	if err != nil || !ok || center != "hub-solo" || term != DRPromoteEpochBump {
		t.Fatalf("MeshGroup solo = (%q, %d, %v, %v)", center, term, ok, err)
	}

	// Standby with an unseeded selfHubID must inherit max(bumped existing term, DRPromoteEpochBump), not 100.
	if err := d.SaveMeshGroup(ctx, "hub-primary", "hub-primary", 120); err != nil {
		t.Fatal(err)
	}
	res2, err := d.PromoteHubDBTx(ctx, "prom-standby", " hub-standby ", "ops", "standby failover", "")
	if err != nil {
		t.Fatalf("PromoteHubDBTx standby: %v", err)
	}
	if res2.MeshTerm != 220 {
		t.Fatalf("standby MeshTerm = %d, want 220", res2.MeshTerm)
	}
	center2, term2, ok2, err := d.MeshGroup(ctx, "hub-standby")
	if err != nil || !ok2 || center2 != "hub-standby" || term2 != 220 {
		t.Fatalf("MeshGroup standby = (%q, %d, %v, %v), want 220", center2, term2, ok2, err)
	}
}

func TestPromoteHubDBTxSharedDBRecordsSentMessagesUncertain(t *testing.T) {
	ctx, d := t.Context(), open(t)
	if _, err := d.pool.Exec(ctx, `INSERT INTO sent_messages (client_msg_id, machine_id, session_id, state) VALUES ('shared-sm-1', 'm1', 's1', 'sending')`); err != nil {
		t.Fatal(err)
	}
	res, err := d.PromoteHubDBTx(ctx, "prom-shared-1", "hub-shared", "ops", "shared failover", "")
	if err != nil {
		t.Fatalf("PromoteHubDBTx shared: %v", err)
	}
	if res.SentMessagesMarked != 1 {
		t.Fatalf("SentMessagesMarked = %d, want 1", res.SentMessagesMarked)
	}
	items, err := d.ListDRUncertainSideEffects(ctx, "prom-shared-1", DRUncertainStateUncertain, 10)
	if err != nil || len(items) != 1 || items[0].SourceTable != "sent_messages" || items[0].RowKey != "shared-sm-1" {
		t.Fatalf("shared-DB uncertain items = %+v, err=%v", items, err)
	}
}

func TestPromoteManagerDBTxRealPG(t *testing.T) {
	ctx := t.Context()
	d, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)

	// Acquire a live writer lease (epoch=1) simulating the pre-disaster Manager.
	oldLease, err := d.AcquireManagerWriterLease(ctx, "old-mgr", 30*time.Second)
	if err != nil || oldLease == nil || oldLease.Epoch != 1 {
		t.Fatalf("AcquireManagerWriterLease = (%+v, %v)", oldLease, err)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	promoteAt := now.Add(5 * time.Minute)

	// Seed in-flight and settled rows across all DR-fenced Manager tables.
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO manager_outbox (id, kind, body, created_at) VALUES
			('ob-push-1', 'push', '\x7b2261223a317d', now()),
			('ob-bcast-1', 'broadcast', '\x7b2262223a327d', now())`, nil},
		{`INSERT INTO prepared_approvals (interaction_id, created_at, expires_at, family, tool_name, machine_id, session_id, idempotency_token, state, envelope) VALUES
			('ix-composing', $1, $2, 'assistant.message_send', 'send', 'm1', 's1', 'tok-1', 'composing', '{"v":1}'),
			('ix-pending',   $1, $2, 'assistant.message_send', 'send', 'm1', 's1', 'tok-2', 'pending',   '{"v":2}'),
			('ix-executing', $1, $2, 'assistant.message_send', 'send', 'm1', 's1', 'tok-3', 'executing', '{"v":3}'),
			('ix-completed', $1, $2, 'assistant.message_send', 'send', 'm1', 's1', 'tok-4', 'completed', '{"v":4}')`, []any{now, now.Add(time.Hour)}},
		{`INSERT INTO sent_messages (client_msg_id, machine_id, session_id, state) VALUES
			('mgr-sm-inflight', 'm1', 's1', 'sending'),
			('mgr-sm-done',     'm1', 's1', 'delivered')`, nil},
		{`INSERT INTO sent_as_user (connector, action, summary, let_through) VALUES
			('mail', 'send', 'draft reply', '{"outcome":"pending"}'),
			('mail', 'send', 'already sent', '{"outcome":"sent"}')`, nil},
		{`INSERT INTO extension_schedules (extension, contribution, installed_at, trigger, next_due, paused_at, run_id, run_due, attempt, lease_token, lease_until, started_at) VALUES
			('ext-a', 'job-1', now(), '0 * * * *', $1, NULL, 'run-1', $1, 1, 'lease-tok', $2, now()),
			('ext-b', 'job-2', now(), '0 * * * *', $3, NULL, '', NULL, 0, '', NULL, NULL),
			('ext-paused', 'job-3', now(), '0 * * * *', NULL, $4, '', NULL, 0, '', NULL, NULL)`, []any{now.Add(-10 * time.Minute), now.Add(time.Hour), promoteAt.Add(time.Hour), now.Add(-2 * time.Hour)}},
		{`INSERT INTO conversation_histories (machine_id, session_id, history, revision, tail_seq) VALUES
			('m1', 's1', 'h1', 3, 17)`, nil},
	} {
		if _, err := d.pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}

	futureArmed := promoteAt.Add(2 * time.Hour).UTC().Format(time.RFC3339Nano)
	futureIntervalAt := promoteAt.Add(30 * time.Minute).UTC().Format(time.RFC3339)
	tasksJSON := `[
		{"id":"t-daily","title":"Daily","repeat":"daily","enabled":true,"time":"09:00","extra_keep":"yes"},
		{"id":"t-daily-future","title":"FutureDaily","repeat":"daily","enabled":true,"time":"09:00","armed_at":"` + futureArmed + `"},
		{"id":"t-interval-past","title":"IntervalPast","repeat":"interval","enabled":true,"every_minutes":15,"at":"2026-12-20T00:00:00Z"},
		{"id":"t-interval-floor","title":"IntervalFloor","repeat":"interval","enabled":true,"every_minutes":0},
		{"id":"t-interval-future","title":"IntervalFuture","repeat":"interval","enabled":true,"every_minutes":20,"at":"` + futureIntervalAt + `","armed_at":"` + futureArmed + `"},
		{"id":"t-once","title":"OneShot","repeat":"once","enabled":true,"at":"2026-12-20T01:00:00Z"},
		{"id":"t-off","title":"Off","repeat":"once","enabled":false}
	]`
	if _, err := d.pool.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ('assistant.tasks', $1::jsonb, now())`, tasksJSON); err != nil {
		t.Fatal(err)
	}

	wmBefore, err := d.ReadDRWatermark(ctx, "manager")
	if err != nil {
		t.Fatalf("ReadDRWatermark manager: %v", err)
	}
	if wmBefore.LeaseEpoch != 1 || wmBefore.TailSeq < 17 || wmBefore.TableRows["manager_outbox"] != 2 {
		t.Fatalf("unexpected manager watermark: %+v", wmBefore)
	}

	res, err := d.PromoteManagerDBTx(ctx, "prom-mgr-1", "ops", "dr cutover", promoteAt)
	if err != nil {
		t.Fatalf("PromoteManagerDBTx: %v", err)
	}
	if res.LeaseEpoch != 101 || res.OutboxMoved != 2 || res.ApprovalsMarked != 3 ||
		res.SentMessagesMarked != 1 || res.SentAsUserMarked != 1 ||
		res.SchedulesDisarmed != 2 || res.TasksDisarmed != 4 || res.UnresolvedUncertain != 8 || res.EventSeq <= 0 {
		t.Fatalf("unexpected PromoteManagerDBTx result: %+v", res)
	}

	// 1. Old writer lease must be fenced immediately, while a fresh manager can acquire epoch 102.
	if err := d.RenewManagerWriterLease(ctx, oldLease, 30*time.Second); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("old lease renew err = %v, want ErrWriterLeaseLost", err)
	}
	if err := d.ReclaimManagerWriterLease(ctx, oldLease, 30*time.Second); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("old lease reclaim err = %v, want ErrWriterLeaseLost", err)
	}
	newLease, err := d.AcquireManagerWriterLease(ctx, "new-mgr", 30*time.Second)
	if err != nil || newLease == nil || newLease.Epoch != 102 {
		t.Fatalf("new manager AcquireManagerWriterLease = (%+v, %v), want epoch 102", newLease, err)
	}

	// 2. manager_outbox must be empty (0 replay possible).
	var outboxCount int64
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM manager_outbox`).Scan(&outboxCount); err != nil || outboxCount != 0 {
		t.Fatalf("manager_outbox count = %d, err=%v; want 0", outboxCount, err)
	}

	// 3. In-flight prepared_approvals -> 'uncertain', unclaimable, and completed row untouched.
	for _, id := range []string{"ix-composing", "ix-pending", "ix-executing"} {
		claimed, state, err := d.ClaimPreparedApprovalExecution(ctx, id, now, now)
		if err != nil || claimed || state != PreparedApprovalUncertain {
			t.Fatalf("Claim(%s) = (claimed=%v, state=%q, err=%v), want (false, uncertain, nil)", id, claimed, state, err)
		}
	}
	stCompleted, _, _, _, found, err := d.GetPreparedApproval(ctx, "ix-completed")
	if err != nil || !found || stCompleted != PreparedApprovalCompleted {
		t.Fatalf("ix-completed = (%q, %v, %v)", stCompleted, found, err)
	}

	// 4. sent_messages and sent_as_user transitions.
	if st, err := d.SendState(ctx, "mgr-sm-inflight"); err != nil || st != SendStateUnknown {
		t.Fatalf("mgr-sm-inflight = %q, err=%v", st, err)
	}
	if st, err := d.SendState(ctx, "mgr-sm-done"); err != nil || st != SendStateDelivered {
		t.Fatalf("mgr-sm-done = %q, err=%v", st, err)
	}
	var outcome string
	var settledSeq int64
	if err := d.pool.QueryRow(ctx, `SELECT let_through->>'outcome', COALESCE(settled_seq, 0) FROM sent_as_user WHERE summary = 'draft reply'`).Scan(&outcome, &settledSeq); err != nil {
		t.Fatal(err)
	}
	if outcome != "outcome_unknown" || settledSeq <= 0 {
		t.Fatalf("sent_as_user pending after promote = (%q, settled_seq=%d)", outcome, settledSeq)
	}

	// 5. extension_schedules disarmed with PauseExtensionSchedule semantics (paused_at set, next_due NULL)
	// so ClaimExtensionSchedule refuses claims and reconcile re-arms cleanly with zero catch-up.
	for _, ext := range []string{"ext-a", "ext-b"} {
		var leaseTok, runID string
		var pausedAt, nextDue sql.NullTime
		if err := d.pool.QueryRow(ctx, `SELECT lease_token, run_id, paused_at, next_due FROM extension_schedules WHERE extension = $1`, ext).
			Scan(&leaseTok, &runID, &pausedAt, &nextDue); err != nil {
			t.Fatal(err)
		}
		if leaseTok != "" || runID != "" || !pausedAt.Valid || !pausedAt.Time.UTC().Equal(promoteAt) || nextDue.Valid {
			t.Fatalf("%s after promote: lease=%q run=%q pausedAt=%v nextDue=%v", ext, leaseTok, runID, pausedAt, nextDue)
		}
		_, claimed, cErr := d.ClaimExtensionSchedule(ctx, ExtensionScheduleKey{Extension: ext, Contribution: map[string]string{"ext-a": "job-1", "ext-b": "job-2"}[ext]},
			"tok-probe", time.Minute, func(time.Time, ExtensionScheduleRow) (ExtensionScheduleClaim, bool) {
				t.Fatalf("ClaimExtensionSchedule invoked decide on paused %s", ext)
				return ExtensionScheduleClaim{}, false
			})
		if cErr != nil || claimed {
			t.Fatalf("ClaimExtensionSchedule(%s) = (claimed=%v, err=%v), want (false, nil)", ext, claimed, cErr)
		}
	}
	var priorPaused sql.NullTime
	if err := d.pool.QueryRow(ctx, `SELECT paused_at FROM extension_schedules WHERE extension = 'ext-paused'`).Scan(&priorPaused); err != nil {
		t.Fatal(err)
	}
	if !priorPaused.Valid || !priorPaused.Time.UTC().Equal(now.Add(-2*time.Hour)) {
		t.Fatalf("already-paused schedule paused_at mutated: %v", priorPaused)
	}

	// 6. assistant.tasks disarmed losslessly (daily, interval with floor 5, future preservation, one-shot).
	var rawTasks []byte
	if err := d.pool.QueryRow(ctx, `SELECT value FROM settings WHERE key = 'assistant.tasks'`).Scan(&rawTasks); err != nil {
		t.Fatal(err)
	}
	var decodedTasks []map[string]any
	if err := json.Unmarshal(rawTasks, &decodedTasks); err != nil || len(decodedTasks) != 7 {
		t.Fatalf("decoded tasks = %v, err=%v", decodedTasks, err)
	}
	if decodedTasks[0]["enabled"] != true || decodedTasks[0]["armed_at"] != promoteAt.Format(time.RFC3339Nano) || decodedTasks[0]["extra_keep"] != "yes" {
		t.Fatalf("periodic task after promote: %+v", decodedTasks[0])
	}
	if decodedTasks[1]["armed_at"] != futureArmed {
		t.Fatalf("future armed_at regressed: %+v", decodedTasks[1])
	}
	if decodedTasks[2]["at"] != promoteAt.Add(15*time.Minute).UTC().Format(time.RFC3339) || decodedTasks[2]["armed_at"] != promoteAt.Format(time.RFC3339Nano) {
		t.Fatalf("past interval task not advanced by every_minutes: %+v", decodedTasks[2])
	}
	if decodedTasks[3]["at"] != promoteAt.Add(5*time.Minute).UTC().Format(time.RFC3339) {
		t.Fatalf("interval task with every_minutes=0 did not use 5m floor: %+v", decodedTasks[3])
	}
	if decodedTasks[4]["at"] != futureIntervalAt || decodedTasks[4]["armed_at"] != futureArmed {
		t.Fatalf("future interval task regressed: %+v", decodedTasks[4])
	}
	if decodedTasks[5]["enabled"] != false || decodedTasks[5]["disabled_at"] != promoteAt.Format(time.RFC3339Nano) {
		t.Fatalf("one-shot task after promote: %+v", decodedTasks[5])
	}
	if decodedTasks[6]["enabled"] != false {
		t.Fatalf("disabled task mutated: %+v", decodedTasks[6])
	}

	// 7. Quarantine active and dr_uncertain_side_effects list/resolve/count work end-to-end.
	q, err := d.GetDRQuarantine(ctx)
	if err != nil || !q.Active || q.Cause != DRQuarantineCausePromote || q.PromoteRef != "prom-mgr-1" {
		t.Fatalf("manager quarantine = %+v, err=%v", q, err)
	}
	items, err := d.ListDRUncertainSideEffects(ctx, "prom-mgr-1", DRUncertainStateUncertain, 50)
	if err != nil || len(items) != 8 {
		t.Fatalf("ListDRUncertainSideEffects len=%d err=%v", len(items), err)
	}
	resolved, err := d.ResolveDRUncertainSideEffect(ctx, items[0].Seq, DRUncertainStateDiscarded, "confirmed not delivered")
	if err != nil || !resolved {
		t.Fatalf("ResolveDRUncertainSideEffect = (%v, %v)", resolved, err)
	}
	// Second resolve on same item must be a no-op returning false.
	again, err := d.ResolveDRUncertainSideEffect(ctx, items[0].Seq, DRUncertainStateConfirmedSent, "duplicate")
	if err != nil || again {
		t.Fatalf("second ResolveDRUncertainSideEffect = (%v, %v), want (false, nil)", again, err)
	}
	remaining, err := d.CountUnresolvedDRUncertain(ctx, "prom-mgr-1")
	if err != nil || remaining != 7 {
		t.Fatalf("CountUnresolvedDRUncertain = (%d, %v), want 7", remaining, err)
	}
}

func TestPromoteManagerDBTxConcurrentNoDeadlockRealPG(t *testing.T) {
	ctx := t.Context()
	mgrURL := migratedDatabase(t, ManagerSet)
	d, err := Open(ctx, mgrURL, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)

	for round := range 10 {
		lease, err := d.AcquireManagerWriterLease(ctx, "live-mgr", 30*time.Second)
		if err != nil || lease == nil {
			t.Fatalf("round %d acquire lease: (%+v, %v)", round, lease, err)
		}
		d.SetWriterLease(lease)

		var tasks []map[string]any
		rev, found, err := d.SettingWithRevision(ctx, "assistant.tasks", &tasks)
		if err != nil {
			t.Fatalf("round %d SettingWithRevision: %v", round, err)
		}
		if !found {
			rev, _, err = d.CompareSettingRevision(ctx, "assistant.tasks", 0, []map[string]any{
				{"id": "t1", "repeat": "daily", "enabled": true, "time": "09:00"},
			})
			if err != nil {
				t.Fatalf("round %d seed tasks: %v", round, err)
			}
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 3)

		// Two concurrent CompareSettingRevision writers contending on assistant.tasks while
		// PromoteManagerDBTx bumps manager_writer_leases and disarms assistant.tasks.
		for w := range 2 {
			wg.Add(1)
			go func(worker int, curRev int64) {
				defer wg.Done()
				<-start
				for iter := range 12 {
					newRev, ok, cErr := d.CompareSettingRevision(ctx, "assistant.tasks", curRev, []map[string]any{
						{"id": "t1", "repeat": "daily", "enabled": true, "time": "09:00", "w": worker, "i": iter},
					})
					if cErr != nil {
						var pgErr *pgconn.PgError
						if errors.As(cErr, &pgErr) && pgErr.Code == "40P01" {
							errCh <- cErr
							return
						}
						if errors.Is(cErr, ErrWriterLeaseLost) {
							return
						}
						errCh <- cErr
						return
					}
					if ok {
						curRev = newRev
					} else {
						var tmp []map[string]any
						if r, _, rErr := d.SettingWithRevision(ctx, "assistant.tasks", &tmp); rErr == nil {
							curRev = r
						}
					}
				}
			}(w, rev)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, pErr := d.PromoteManagerDBTx(ctx, "prom-race-"+string(rune('a'+round)), "ops", "deadlock check", time.Now().UTC())
			if pErr != nil {
				errCh <- pErr
			}
		}()

		close(start)
		wg.Wait()
		close(errCh)
		d.SetWriterLease(nil)
		for gotErr := range errCh {
			t.Fatalf("round %d concurrent PromoteManagerDBTx / CompareSettingRevision failed: %v", round, gotErr)
		}
	}
}

func TestReadDRWatermarkIgnoresTempTablesAndRejectsBadDBsRealPG(t *testing.T) {
	ctx := t.Context()
	hubURL := migratedDatabase(t, HubSet)
	hubDB, err := Open(ctx, hubURL, HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hubDB.Close)

	// Hold an open concurrent session with a PG temp table (pg_temp_* schema).
	tempConn, err := pgx.Connect(ctx, hubURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tempConn.Close(ctx) }()
	if _, err := tempConn.Exec(ctx, `CREATE TEMP TABLE dr_tmp_probe (id int); INSERT INTO dr_tmp_probe VALUES (1)`); err != nil {
		t.Fatal(err)
	}

	// Oversized numeric seq string in hub.event_log must NOT cause bigint overflow.
	if err := hubDB.PutSetting(ctx, "hub.event_log", map[string]any{"seq": "99999999999999999999999999"}); err != nil {
		t.Fatal(err)
	}

	wm, err := hubDB.ReadDRWatermark(ctx, "hub")
	if err != nil {
		t.Fatalf("ReadDRWatermark with concurrent temp table & oversized seq: %v", err)
	}
	for tbl := range wm.TableRows {
		if strings.Contains(tbl, "dr_tmp_probe") || strings.HasPrefix(tbl, "pg_temp") {
			t.Fatalf("pg_temp table leaked into watermark: %s", tbl)
		}
	}

	// Swapped part must fail immediately.
	if _, err := hubDB.ReadDRWatermark(ctx, "manager"); err == nil {
		t.Fatal("expected error reading manager watermark on hub-only database")
	}

	mgrURL := migratedDatabase(t, ManagerSet)
	mgrDB, err := Open(ctx, mgrURL, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgrDB.Close)
	if _, err := mgrDB.ReadDRWatermark(ctx, "hub"); err == nil {
		t.Fatal("expected error reading hub watermark on manager-only database")
	}
}

func TestManagerDRWritesEnforceWriterLeaseRealPG(t *testing.T) {
	ctx := t.Context()
	mgrURL := migratedDatabase(t, ManagerSet)
	d, err := Open(ctx, mgrURL, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)

	// Seed one uncertain side effect so ResolveDRUncertainSideEffect has a real target row.
	if _, err := d.pool.Exec(ctx, `INSERT INTO dr_uncertain_side_effects (promote_ref, source_table, row_key, item_kind, prior_state, state, summary)
		VALUES ('prom-lease', 'manager_outbox', 'ob-1', 'outbox_push', 'queued', 'uncertain', 'test')`); err != nil {
		t.Fatal(err)
	}
	items, err := d.ListDRUncertainSideEffects(ctx, "prom-lease", DRUncertainStateUncertain, 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("ListDRUncertainSideEffects = (%+v, %v)", items, err)
	}
	itemSeq := items[0].Seq

	lease1, err := d.AcquireManagerWriterLease(ctx, "mgr-1", 30*time.Second)
	if err != nil || lease1 == nil {
		t.Fatalf("AcquireManagerWriterLease: (%+v, %v)", lease1, err)
	}
	d.SetWriterLease(lease1)

	// Writes succeed while lease1 is live.
	if err := d.SetDRQuarantine(ctx, DRQuarantine{Active: true, Cause: DRQuarantineCauseManual, Reason: "live"}); err != nil {
		t.Fatalf("live SetDRQuarantine: %v", err)
	}
	if _, err := d.RecordDREvent(ctx, DREvent{Event: DREventKindVerify, Outcome: DREventOutcomeOK, Operator: "mgr-1"}); err != nil {
		t.Fatalf("live RecordDREvent: %v", err)
	}

	// Another manager takes over the lease, making lease1 stale.
	if _, err := d.TakeoverManagerWriterLease(ctx, "mgr-2", 30*time.Second); err != nil {
		t.Fatalf("TakeoverManagerWriterLease: %v", err)
	}

	// All 3 Manager DR write methods must reject stale lease1 with ErrWriterLeaseLost.
	if err := d.SetDRQuarantine(ctx, DRQuarantine{Active: false, Cause: DRQuarantineCauseNone}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale SetDRQuarantine err = %v, want ErrWriterLeaseLost", err)
	}
	if _, err := d.RecordDREvent(ctx, DREvent{Event: DREventKindVerify, Outcome: DREventOutcomeFailed, Operator: "stale"}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale RecordDREvent err = %v, want ErrWriterLeaseLost", err)
	}
	if _, err := d.ResolveDRUncertainSideEffect(ctx, itemSeq, DRUncertainStateDiscarded, "stale"); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale ResolveDRUncertainSideEffect err = %v, want ErrWriterLeaseLost", err)
	}

	// Verify 0 mutations occurred from the fenced writes.
	d.SetWriterLease(nil)
	q, err := d.GetDRQuarantine(ctx)
	if err != nil || !q.Active {
		t.Fatalf("quarantine mutated by stale writer: %+v, err=%v", q, err)
	}
	cnt, err := d.CountUnresolvedDRUncertain(ctx, "prom-lease")
	if err != nil || cnt != 1 {
		t.Fatalf("uncertain item mutated by stale writer: count=%d err=%v", cnt, err)
	}
}
