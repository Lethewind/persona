package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const channelAdmissionLeaseProbeKey = "channel_admission_lease_probe"

const (
	channelAdmissionLeaseCancelChannel    = "lease-cancel"
	channelAdmissionLeaseClearChannel     = "lease-clear"
	channelAdmissionLeaseDuplicateChannel = "lease-duplicate"
	channelAdmissionLeaseNewChannel       = "lease-new"
)

type channelAdmissionLeaseFixture struct {
	cancelSeq    int64
	clearSeq     int64
	duplicateSeq int64
}

type channelAdmissionLeaseSnapshot struct {
	receipts string
	settings string
}

type channelAdmissionLeaseOperation struct {
	name string
	run  func(context.Context, *DB) error
}

func channelAdmissionLeaseRow(channel, messageID, payload string) ChannelAdmission {
	return ChannelAdmission{
		ChannelAdmissionRef: ChannelAdmissionRef{Channel: channel, Topic: "topic"},
		MessageID:           messageID,
		Generation:          1,
		IdleTTL:             time.Minute,
		Payload:             []byte(payload),
	}
}

func seedChannelAdmissionLeaseFixture(t *testing.T, ctx context.Context, d *DB) channelAdmissionLeaseFixture {
	t.Helper()
	if err := d.PutSetting(ctx, channelAdmissionLeaseProbeKey, "before"); err != nil {
		t.Fatalf("seed setting: %v", err)
	}
	insert := func(channel, messageID, payload string) int64 {
		t.Helper()
		seq, err := d.InsertChannelAdmission(ctx, channelAdmissionLeaseRow(channel, messageID, payload), nil)
		if err != nil {
			t.Fatalf("seed admission %s/%s: %v", channel, messageID, err)
		}
		return seq
	}
	f := channelAdmissionLeaseFixture{
		cancelSeq:    insert(channelAdmissionLeaseCancelChannel, "cancel-message", "cancel-payload"),
		clearSeq:     insert(channelAdmissionLeaseClearChannel, "clear-message", "clear-payload"),
		duplicateSeq: insert(channelAdmissionLeaseDuplicateChannel, "duplicate-message", "original-payload"),
	}
	if _, err := d.pool.Exec(ctx, `UPDATE plugin_channel_admissions SET notice = 'keep-notice' WHERE seq = $1`, f.clearSeq); err != nil {
		t.Fatalf("seed notice: %v", err)
	}
	return f
}

func channelAdmissionLeaseOperations(f channelAdmissionLeaseFixture) []channelAdmissionLeaseOperation {
	return []channelAdmissionLeaseOperation{
		{
			name: "insert",
			run: func(ctx context.Context, d *DB) error {
				_, err := d.InsertChannelAdmission(ctx,
					channelAdmissionLeaseRow(channelAdmissionLeaseNewChannel, "new-message", "new-payload"),
					map[string]any{channelAdmissionLeaseProbeKey: "insert-after"})
				return err
			},
		},
		{
			name: "duplicate_insert",
			run: func(ctx context.Context, d *DB) error {
				_, err := d.InsertChannelAdmission(ctx,
					channelAdmissionLeaseRow(channelAdmissionLeaseDuplicateChannel, "duplicate-message", "replacement-payload"),
					map[string]any{channelAdmissionLeaseProbeKey: "duplicate-after"})
				return err
			},
		},
		{
			name: "cancel",
			run: func(ctx context.Context, d *DB) error {
				return d.CancelChannelAdmissions(ctx, channelAdmissionLeaseCancelChannel,
					map[string]any{channelAdmissionLeaseProbeKey: "cancel-after"})
			},
		},
		{
			name: "clear_notice",
			run: func(ctx context.Context, d *DB) error {
				return d.ClearChannelAdmissionNotice(ctx, f.clearSeq)
			},
		},
	}
}

// The verifier is a different pool from the writer, so every assertion reads committed PostgreSQL state.
func readChannelAdmissionLeaseSnapshot(t *testing.T, ctx context.Context, verifier *DB, settingKeys ...string) channelAdmissionLeaseSnapshot {
	t.Helper()
	var out channelAdmissionLeaseSnapshot
	if err := verifier.pool.QueryRow(ctx, `SELECT coalesce(string_agg(row_to_json(a)::text, E'\n' ORDER BY a.seq), '')
		FROM plugin_channel_admissions a`).Scan(&out.receipts); err != nil {
		t.Fatalf("snapshot receipts: %v", err)
	}
	if err := verifier.pool.QueryRow(ctx, `SELECT coalesce(string_agg(key || '=' || value::text || '#' || revision::text, E'\n' ORDER BY key), '')
		FROM settings WHERE key = ANY($1::text[])`, settingKeys).Scan(&out.settings); err != nil {
		t.Fatalf("snapshot settings: %v", err)
	}
	return out
}

func requireChannelAdmissionLeaseRejected(t *testing.T, ctx context.Context, writer, verifier *DB,
	ops []channelAdmissionLeaseOperation, want error, settingKeys ...string) {
	t.Helper()
	before := readChannelAdmissionLeaseSnapshot(t, ctx, verifier, settingKeys...)
	for _, op := range ops {
		t.Run(op.name, func(t *testing.T) {
			if err := op.run(ctx, writer); !errors.Is(err, want) {
				t.Fatalf("error = %v, want %v", err, want)
			}
			after := readChannelAdmissionLeaseSnapshot(t, ctx, verifier, settingKeys...)
			if after != before {
				t.Fatalf("rejected write changed committed state\nbefore: %+v\nafter:  %+v", before, after)
			}
		})
	}
}

func requireChannelAdmissionLeaseFixtureIntact(t *testing.T, ctx context.Context, verifier *DB, f channelAdmissionLeaseFixture) {
	t.Helper()
	checks := []struct {
		seq     int64
		payload string
		notice  string
	}{
		{f.cancelSeq, "cancel-payload", ""},
		{f.clearSeq, "clear-payload", "keep-notice"},
		{f.duplicateSeq, "original-payload", ""},
	}
	for _, check := range checks {
		row, err := verifier.ChannelAdmission(ctx, check.seq)
		if err != nil {
			t.Fatalf("read admission %d: %v", check.seq, err)
		}
		if row.State != assistantwire.ChannelAccepted || string(row.Payload) != check.payload ||
			row.Notice != check.notice || row.Revision != 0 {
			t.Fatalf("admission %d changed: state=%q payload=%q notice=%q revision=%d",
				check.seq, row.State, row.Payload, row.Notice, row.Revision)
		}
	}
	exists, err := verifier.HasChannelAdmission(ctx, channelAdmissionLeaseNewChannel, "new-message")
	if err != nil {
		t.Fatalf("read rejected insert: %v", err)
	}
	if exists {
		t.Fatal("rejected insert persisted a new receipt")
	}
	var value string
	found, err := verifier.Setting(ctx, channelAdmissionLeaseProbeKey, &value)
	if err != nil || !found || value != "before" {
		t.Fatalf("probe setting = (%v, %q, %v), want (true, %q, nil)", found, value, err, "before")
	}
}

func TestChannelAdmissionWriteLeaseAllowsActiveHolderAndProtectsLeaseKey(t *testing.T) {
	ctx := t.Context()
	writer := open(t)
	verifier := connectTestDB(t)

	lease, err := writer.AcquireManagerWriterLease(ctx, "channel-admission-active", 10*time.Second)
	if err != nil || lease == nil {
		t.Fatalf("acquire lease: %+v %v", lease, err)
	}
	writer.SetWriterLease(lease)
	f := seedChannelAdmissionLeaseFixture(t, ctx, writer)

	insertedSeq, err := writer.InsertChannelAdmission(ctx,
		channelAdmissionLeaseRow(channelAdmissionLeaseNewChannel, "new-message", "new-payload"),
		map[string]any{channelAdmissionLeaseProbeKey: "inserted"})
	if err != nil || insertedSeq == 0 {
		t.Fatalf("active insert seq=%d err=%v", insertedSeq, err)
	}
	inserted, err := verifier.ChannelAdmission(ctx, insertedSeq)
	if err != nil || inserted.MessageID != "new-message" || string(inserted.Payload) != "new-payload" {
		t.Fatalf("verifier read inserted row: %+v %v", inserted, err)
	}
	insertedRev, found, err := verifier.SettingWithRevision(ctx, channelAdmissionLeaseProbeKey, new(string))
	if err != nil || !found {
		t.Fatalf("read inserted setting: found=%v err=%v", found, err)
	}

	// A duplicate input still succeeds idempotently and must not replace the payload or write settings.
	if _, err := writer.InsertChannelAdmission(ctx,
		channelAdmissionLeaseRow(channelAdmissionLeaseNewChannel, "new-message", "replacement-payload"),
		map[string]any{channelAdmissionLeaseProbeKey: "duplicate"}); err != nil {
		t.Fatalf("duplicate insert: %v", err)
	}
	duplicate, err := verifier.ChannelAdmission(ctx, insertedSeq)
	if err != nil || string(duplicate.Payload) != "new-payload" {
		t.Fatalf("duplicate replaced payload: %q err=%v", duplicate.Payload, err)
	}
	duplicateRev, _, err := verifier.SettingWithRevision(ctx, channelAdmissionLeaseProbeKey, new(string))
	if err != nil || duplicateRev != insertedRev {
		t.Fatalf("duplicate wrote settings revision %d -> %d (err=%v)", insertedRev, duplicateRev, err)
	}

	if err := writer.CancelChannelAdmissions(ctx, channelAdmissionLeaseCancelChannel,
		map[string]any{channelAdmissionLeaseProbeKey: "cancelled"}); err != nil {
		t.Fatalf("active cancel: %v", err)
	}
	cancelled, err := verifier.ChannelAdmission(ctx, f.cancelSeq)
	if err != nil || cancelled.State != assistantwire.ChannelFailed || cancelled.Payload != nil ||
		cancelled.Checkpoint != nil || cancelled.Notice != "" || cancelled.Revision != 1 {
		t.Fatalf("cancel result: %+v err=%v", cancelled, err)
	}

	if err := writer.ClearChannelAdmissionNotice(ctx, f.clearSeq); err != nil {
		t.Fatalf("active clear notice: %v", err)
	}
	cleared, err := verifier.ChannelAdmission(ctx, f.clearSeq)
	if err != nil || cleared.Notice != "" || cleared.Revision != 0 {
		t.Fatalf("clear result: notice=%q revision=%d err=%v", cleared.Notice, cleared.Revision, err)
	}

	// Ordinary channel settings can never overwrite the writer-lease mirror.
	beforeGuard := readChannelAdmissionLeaseSnapshot(t, ctx, verifier, ManagerWriterLeaseKey)
	_, err = writer.InsertChannelAdmission(ctx,
		channelAdmissionLeaseRow(channelAdmissionLeaseNewChannel, "lease-key-insert", "must-not-persist"),
		map[string]any{ManagerWriterLeaseKey: map[string]any{"epoch": 999}})
	if !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("insert with lease key = %v, want ErrWriterLeaseLost", err)
	}
	err = writer.CancelChannelAdmissions(ctx, channelAdmissionLeaseCancelChannel,
		map[string]any{ManagerWriterLeaseKey: map[string]any{"epoch": 999}})
	if !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("cancel with lease key = %v, want ErrWriterLeaseLost", err)
	}
	afterGuard := readChannelAdmissionLeaseSnapshot(t, ctx, verifier, ManagerWriterLeaseKey)
	if afterGuard != beforeGuard {
		t.Fatalf("lease-key guard changed state\nbefore: %+v\nafter:  %+v", beforeGuard, afterGuard)
	}
}

func TestChannelAdmissionWriteLeaseRejectsLostExpiredAndHandedOver(t *testing.T) {
	for _, scenario := range []string{"takeover", "expired", "handed_over"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			oldWriter := open(t)
			newWriter := connectTestDB(t)
			verifier := connectTestDB(t)

			lease, err := oldWriter.AcquireManagerWriterLease(ctx, "channel-admission-old", 10*time.Second)
			if err != nil || lease == nil {
				t.Fatalf("acquire lease: %+v %v", lease, err)
			}
			oldWriter.SetWriterLease(lease)
			f := seedChannelAdmissionLeaseFixture(t, ctx, oldWriter)

			switch scenario {
			case "takeover":
				if _, err := newWriter.TakeoverManagerWriterLease(ctx, "channel-admission-new", 10*time.Second); err != nil {
					t.Fatalf("takeover: %v", err)
				}
			case "expired":
				if _, err := newWriter.pool.Exec(ctx, `UPDATE manager_writer_leases
					SET expires_at = clock_timestamp() - interval '1 second' WHERE lease_key = $1`,
					ManagerWriterLeaseKey); err != nil {
					t.Fatalf("expire lease: %v", err)
				}
			case "handed_over":
				if err := oldWriter.HandoverManagerWriterLease(ctx, lease, "channel-admission-successor",
					"channel-admission-takeback", 30*time.Second); err != nil {
					t.Fatalf("handover: %v", err)
				}
			}

			ops := channelAdmissionLeaseOperations(f)
			requireChannelAdmissionLeaseRejected(t, ctx, oldWriter, verifier, ops, ErrWriterLeaseLost,
				channelAdmissionLeaseProbeKey)
			requireChannelAdmissionLeaseFixtureIntact(t, ctx, verifier, f)
		})
	}
}

func TestChannelAdmissionWriteLeaseProbationRejectsWithoutBuffering(t *testing.T) {
	ctx := t.Context()
	oldWriter := open(t)
	probationWriter := connectTestDB(t)
	verifier := connectTestDB(t)

	lease, err := oldWriter.AcquireManagerWriterLease(ctx, "channel-admission-parent", 10*time.Second)
	if err != nil || lease == nil {
		t.Fatalf("acquire parent lease: %+v %v", lease, err)
	}
	oldWriter.SetWriterLease(lease)
	f := seedChannelAdmissionLeaseFixture(t, ctx, oldWriter)

	if err := oldWriter.HandoverManagerWriterLease(ctx, lease, "channel-admission-probation",
		"channel-admission-probation-takeback", 30*time.Second); err != nil {
		t.Fatalf("handover: %v", err)
	}
	probationLease, err := probationWriter.AdoptManagerWriterLease(ctx, "channel-admission-probation",
		"channel-admission-probation", 10*time.Second)
	if err != nil || probationLease == nil || !probationLease.Probation {
		t.Fatalf("adopt: %+v %v", probationLease, err)
	}
	probationWriter.SetWriterLease(probationLease)
	probationWriter.EnableProbationOverlay(channelAdmissionLeaseProbeKey)

	before := readChannelAdmissionLeaseSnapshot(t, ctx, verifier, channelAdmissionLeaseProbeKey)
	ops := channelAdmissionLeaseOperations(f)
	requireChannelAdmissionLeaseRejected(t, ctx, probationWriter, verifier, ops, ErrWriterLeaseProbation,
		channelAdmissionLeaseProbeKey)
	requireChannelAdmissionLeaseFixtureIntact(t, ctx, verifier, f)

	// Confirm flushes the overlay. None of the rejected writes may have entered it or appear afterwards.
	if err := probationWriter.ConfirmManagerWriterLease(ctx, probationLease, nil); err != nil {
		t.Fatalf("confirm probation lease: %v", err)
	}
	afterConfirm := readChannelAdmissionLeaseSnapshot(t, ctx, verifier, channelAdmissionLeaseProbeKey)
	if afterConfirm != before {
		t.Fatalf("probation rejection surfaced during confirm\nbefore: %+v\nafter:  %+v", before, afterConfirm)
	}
	requireChannelAdmissionLeaseFixtureIntact(t, ctx, verifier, f)

	// The confirmed writer can make progress; the earlier rejection did not poison later writes.
	if err := probationWriter.ClearChannelAdmissionNotice(ctx, f.clearSeq); err != nil {
		t.Fatalf("clear after confirm: %v", err)
	}
	cleared, err := verifier.ChannelAdmission(ctx, f.clearSeq)
	if err != nil || cleared.Notice != "" {
		t.Fatalf("clear after confirm: notice=%q err=%v", cleared.Notice, err)
	}
}
