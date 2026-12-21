package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func openIntegrationManagerDB(t *testing.T) *db.DB {
	t.Helper()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	d, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(d.Close)
	if err := d.TruncateForTest(t.Context()); err != nil {
		t.Fatalf("TruncateForTest: %v", err)
	}
	return d
}

func TestAllEightClassCHandoverParticipantsRoundTripPostgres(t *testing.T) {
	ctx := t.Context()
	d := openIntegrationManagerDB(t)
	lease, err := d.AcquireManagerWriterLease(ctx, "mgr-handover-test", 30*time.Second)
	if err != nil || lease == nil {
		t.Fatalf("acquire writer lease: %+v %v", lease, err)
	}
	d.SetWriterLease(lease)

	svc1 := assistant.New(assistant.Options{Store: func() assistant.Store { return d }, Build: "build-v1"})
	wantParticipants := []string{
		"agent_send_waits",
		"card_reminders",
		"channel_and_push_mem",
		"inbox_task_events",
		"notif_followups",
		"relay_mem",
		"schedule_mem",
		"supervise_mem",
	}
	gotNames := assistant.HandoverRegistry(svc1).Names()
	if !slices.Equal(gotNames, wantParticipants) {
		t.Fatalf("registered participants = %v, want %v", gotNames, wantParticipants)
	}

	// Seed rich, non-empty v1 payloads for ALL 8 Class-C participants into svc1 via Restore -> live Service books.
	now := time.Now().UTC().Truncate(time.Second)
	seedPayloads := map[string][]byte{
		"agent_send_waits": mustJSON(t, map[string]any{
			"Batches": map[string]any{
				writerlease.PackTuple("lead-1", "todo-1"): map[string]any{
					"LastAt": now.Add(-2 * time.Minute), "Epoch": 7, "WakeKey": "wk-7",
					"Targets": map[string]any{
						writerlease.PackTuple("m1", "s1"): map[string]any{
							"SentAt": now.Add(-3 * time.Minute), "Input": "in-1", "Label": "Worker", "BaseRev": 4, "Saw": true, "Set": true, "SetAt": now.Add(-time.Minute), "Outcome": "replied",
						},
					},
				},
			},
			"Handled": mustJSON(t, map[string]any{
				"epoch":   7,
				"handled": map[string]any{writerlease.PackTuple("lead-1", "m1", "s2"): now.Add(-time.Minute)},
				"todos":   map[string]any{writerlease.PackTuple("lead-1", "todo-2"): now.Add(-time.Minute)},
				"retract": map[string]any{writerlease.PackTuple("todo-1|agent_send", "wk-6"): now.Add(-time.Minute)},
				"pend":    map[string]any{"todo-3": now.Add(-time.Minute)},
			}),
		}),
		"inbox_task_events": mustJSON(t, map[string]any{
			"events": []map[string]any{
				{"task": "t-1", "title": "Fix bug", "summary": "done", "event_at": now.Add(-time.Minute), "event_tag": "done", "personal": true},
				{"task": "t-2", "title": "Blocked", "summary": "ci", "event_at": now.Add(-30 * time.Second), "progress": true, "progress_tag": "blocked", "transition_key": "k2"},
			},
		}),
		"notif_followups": mustJSON(t, map[string]any{
			"turns":  map[string]any{"conv-1": map[string]any{"sent_at": now.Add(-5 * time.Minute), "started": true}},
			"copied": map[string]any{"notif-1": now.Add(-2 * time.Minute)},
			"claims": map[string]any{"p0fb_1234": now.Add(-time.Hour)},
		}),
		"card_reminders": mustJSON(t, map[string]any{
			"card-1": map[string]any{"Reminded": true},
			"card-2": map[string]any{"Reminded": false, "RemindAt": now.Add(15 * time.Minute)},
		}),
		"schedule_mem": mustJSON(t, map[string]any{
			"held":         map[string]any{"sched-1": now.Add(20 * time.Minute)},
			"deleted_by":   map[string]any{"sched-old": map[string]any{"session": "conv-1", "at": now.Add(-time.Minute)}},
			"clean":        map[string]any{"conv-1": "sched-1"},
			"wait_told":    map[string]any{"sched-2": "wk-2"},
			"ended_rounds": map[string]any{"m1\x00s1": now.Add(-time.Minute)},
			"rounds":       map[string]any{"m1\x00s1": []map[string]any{{"task": "sched-1", "run": "run-1", "at": now.Add(-5 * time.Minute), "basis": "cron", "briefing": true}}},
		}),
		"supervise_mem": mustJSON(t, map[string]any{
			"Batch":       map[string]any{"lead-1": now.Add(5 * time.Minute), "expired-lead": now.Add(-26 * time.Hour)},
			"Told":        map[string]any{"lead-1": now.Add(-time.Minute)},
			"TodoTold":    map[string]any{"lead-1|todo-1": now.Add(-time.Minute)},
			"Taken":       map[string]any{"todo-1|idle": "k-taken"},
			"Sent":        map[string]any{"todo-1|idle": "k-sent"},
			"Asks":        map[string]any{"todo-1": "which branch?"},
			"Interval":    int64(5 * time.Minute),
			"Last":        now.Add(-time.Minute),
			"Outage":      now.Add(-10 * time.Minute),
			"EndedHolds":  map[string]any{"conv-1": map[string]any{"At": now.Add(-time.Minute), "Machine": "m1", "Relay": "r-1", "Visible": true}},
			"PendingMeta": map[string]any{"todo-9|idle": map[string]any{"To": "lead-1", "Until": now.Add(3 * time.Minute), "Urgency": "routine"}},
			"FailSeen":    map[string]any{"todo-8": map[string]any{"At": now.Add(-time.Minute), "To": "lead-1"}, "todo-expired": map[string]any{"At": now.Add(-26 * time.Hour), "To": "lead-1"}},
			"Wakes":       map[string]any{"todo-7": map[string]any{"Key": "w-7", "At": now.Add(-time.Minute), "Seq": 3}},
		}),
		"relay_mem": mustJSON(t, map[string]any{
			"Sent":      map[string]any{writerlease.PackTuple("lead", "worker"): []time.Time{now.Add(-time.Minute), now.Add(-26 * time.Hour)}},
			"A2A":       map[string]any{writerlease.PackTuple("a", "b"): []time.Time{now.Add(-time.Minute)}},
			"Doubted":   map[string]any{"msg-1": now.Add(-time.Minute), "msg-expired": now.Add(-26 * time.Hour)},
			"Failed":    map[string]any{"conv-1": now.Add(-time.Minute)},
			"MsgFail":   map[string]any{"conv-1": map[string]any{"msg-2": now.Add(-time.Minute)}},
			"MsgBack":   map[string]any{"conv-1": map[string]any{"msg-2": int64(30 * time.Second)}},
			"Gone":      map[string]any{"msg-3": 2},
			"Perm":      map[string]any{"msg-4": 1},
			"Wait":      map[string]any{"conv-2": true},
			"Owner":     map[string]any{"conv-1": map[string]any{"Msg": "cm-1", "At": now.Add(-time.Minute), "Working": true, "SinceInput": true}},
			"Announced": []string{"conv-3/msg-5", "conv-1/msg-5", "conv-2/msg-5"},
			"Woke":      map[string]any{"conv-1": now.Add(-time.Minute)},
			"Quoted":    map[string]any{"conv-1|q1": now.Add(-time.Minute)},
			"Rnd":       map[string]any{"conv-1": now.Add(-time.Minute)},
		}),
		"channel_and_push_mem": mustJSON(t, map[string]any{
			"Answered": map[string]any{writerlease.PackTuple("m1", "s1"): now.Add(-time.Minute), writerlease.PackTuple("m1", "old"): now.Add(-26 * time.Hour)},
			"Notified": map[string]any{writerlease.PackTuple("feishu", "m1", "s1"): now.Add(-time.Minute)},
			"StopSigs": mustJSON(t, map[string]any{
				"stop":   map[string]any{writerlease.PackTuple("m1", "s1"): "sig-1"},
				"pushed": map[string]any{writerlease.PackTuple("m1", "s1"): "sig-1"},
			}),
			"Turns": mustJSON(t, map[string]any{
				"m1/s1": map[string]any{"start": now.Add(-5 * time.Minute), "ended_at": now.Add(-time.Minute), "gen": 2, "background": true},
			}),
		}),
	}

	// Restore each seeded payload into svc1's live internal books, then capture into real Postgres (gen 1 & gen 2).
	reg1 := assistant.HandoverRegistry(svc1)
	seedStore := &seedHandoverEnvStore{pay: seedPayloads}
	if gen, err := reg1.RestoreLatest(ctx, seedStore, nil); err != nil || gen != 1 {
		t.Fatalf("seed RestoreLatest into svc1: gen=%d err=%v", gen, err)
	}
	gen1, err := assistant.CaptureHandoverSnapshot(ctx, svc1)
	if err != nil || gen1 != 1 {
		t.Fatalf("CaptureHandoverSnapshot gen 1: gen=%d err=%v", gen1, err)
	}
	gen2, err := assistant.CaptureHandoverSnapshot(ctx, svc1)
	if err != nil || gen2 != 2 {
		t.Fatalf("CaptureHandoverSnapshot gen 2: gen=%d err=%v", gen2, err)
	}

	// Read raw Postgres envelope: verify gen 2 current + gen 1 previous + non-empty SHA-256 digests + all 8 participants.
	var stored struct {
		Current  *rawHandoverGen `json:"current"`
		Previous *rawHandoverGen `json:"previous"`
	}
	if ok, err := d.Setting(ctx, writerlease.HandoverSettingKey, &stored); err != nil || !ok || stored.Current == nil || stored.Previous == nil {
		t.Fatalf("Postgres assistant.handover envelope invalid: ok=%v err=%v stored=%+v", ok, err, stored)
	}
	if stored.Current.Generation != 2 || stored.Previous.Generation != 1 || len(stored.Current.Digest) != 64 {
		t.Fatalf("unexpected generations/digest: cur=%+v prev=%+v", stored.Current, stored.Previous)
	}
	for _, name := range wantParticipants {
		part, ok := stored.Current.Participants[name]
		if !ok || part.Version != 1 || len(part.Payload) <= 2 {
			t.Fatalf("participant %q missing or empty after live svc1 capture: %+v", name, part)
		}
	}

	// Restore gen 2 into a brand-new svc2, trigger first relayLocked (via RunConversationPatrol) to prove
	// restored relay_mem maps are NOT wiped ([B-P0-1]), and verify FleetUp consumes card_reminders ([B-P0-2])!
	if err := d.InsertInteraction(ctx, proto.Interaction{
		ID: "card-2", MachineID: "m1", SessionID: "s1", Kind: proto.IxPermission, OutwardWrite: true,
		CreatedAt: now.Add(-2 * time.Minute), ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("InsertInteraction card-2: %v", err)
	}
	if ok, err := d.MarkInteractionResumable(ctx, "card-2"); err != nil || !ok {
		t.Fatalf("MarkInteractionResumable card-2: ok=%v err=%v", ok, err)
	}
	resumable, err := d.ResumableInteractions(ctx)
	if err != nil || len(resumable) != 1 {
		t.Fatalf("ResumableInteractions = %+v, err=%v", resumable, err)
	}
	hub2 := newBatchTestHub("en", false, assistant.Device{ID: "m1", Name: "M1", Home: "/tmp", Online: true})
	svc2 := assistant.New(assistant.Options{
		Hub:     hub2,
		Devices: devices.New(devices.Options{}),
		Store:   func() assistant.Store { return d },
		Build:   "build-v2",
		Logf:    t.Logf,
	})
	restoredGen, err := assistant.RestoreHandoverSnapshot(ctx, svc2)
	if err != nil || restoredGen != 2 {
		t.Fatalf("RestoreHandoverSnapshot into svc2: gen=%d err=%v", restoredGen, err)
	}
	_ = svc2.RunConversationPatrol(ctx, now)
	svc2.FleetUp(ctx)
	// Verify card-2 was consumed from deferred handover storage onto the live restored pending card (not left orphaned).
	var stillDeferred []string
	assistant.HandoverRegistry(svc2).ForEachDeferredCardReminder(time.Now(), func(c string, _ bool, _ time.Time) {
		stillDeferred = append(stillDeferred, c)
	})
	if slices.Contains(stillDeferred, "card-2") {
		t.Fatalf("expected FleetUp -> restoreInteractionSnapshots to consume deferred card-2 reminder, still deferred: %v", stillDeferred)
	}
	gen3, err := assistant.CaptureHandoverSnapshot(ctx, svc2)
	if err != nil || gen3 != 3 {
		t.Fatalf("CaptureHandoverSnapshot from svc2: gen=%d err=%v", gen3, err)
	}
	var afterSvc2 struct {
		Current *rawHandoverGen `json:"current"`
	}
	if ok, err := d.Setting(ctx, writerlease.HandoverSettingKey, &afterSvc2); err != nil || !ok {
		t.Fatalf("read afterSvc2: ok=%v err=%v", ok, err)
	}
	for _, name := range wantParticipants {
		before := stored.Current.Participants[name].Payload
		after := afterSvc2.Current.Participants[name].Payload
		if !bytes.Equal(before, after) {
			t.Fatalf("participant %q round-trip mismatch:\nbefore=%s\nafter =%s", name, before, after)
		}
	}
	// [B-P0-4] b.taken MUST NOT be carried over; [B-P0-3] expired entries MUST be pruned on restore.
	if supPay := afterSvc2.Current.Participants["supervise_mem"].Payload; bytes.Contains(supPay, []byte("k-taken")) || bytes.Contains(supPay, []byte("expired-lead")) || bytes.Contains(supPay, []byte("todo-expired")) {
		t.Fatalf("supervise_mem leaked taken or expired entries: %s", supPay)
	}
	// [B-P1-2] relay_mem.Announced MUST be deterministically sorted and expired entries pruned.
	if relPay := afterSvc2.Current.Participants["relay_mem"].Payload; !bytes.Contains(relPay, []byte(`["conv-1/msg-5","conv-2/msg-5","conv-3/msg-5"]`)) || bytes.Contains(relPay, []byte("msg-expired")) {
		t.Fatalf("relay_mem Announced not sorted or expired leaked: %s", relPay)
	}
	if chPay := afterSvc2.Current.Participants["channel_and_push_mem"].Payload; bytes.Contains(chPay, []byte(`"old"`)) {
		t.Fatalf("channel_and_push_mem leaked expired entry: %s", chPay)
	}

	// Corrupt current digest in Postgres -> RestoreHandoverSnapshot falls back to previous generation (gen 2).
	var rawEnv map[string]map[string]any
	_, _ = d.Setting(ctx, writerlease.HandoverSettingKey, &rawEnv)
	rawEnv["current"]["digest"] = "corrupted"
	if err := d.PutSetting(ctx, writerlease.HandoverSettingKey, rawEnv); err != nil {
		t.Fatal(err)
	}
	svc3 := assistant.New(assistant.Options{Store: func() assistant.Store { return d }, Build: "build-v3"})
	if gen, err := assistant.RestoreHandoverSnapshot(ctx, svc3); err != nil || gen != 2 {
		t.Fatalf("corrupt-current fallback = (%d, %v), want (2, nil)", gen, err)
	}
	// Corrupt both -> fails with ErrHandoverCorrupt without panicking.
	rawEnv["previous"]["digest"] = "corrupted-too"
	if err := d.PutSetting(ctx, writerlease.HandoverSettingKey, rawEnv); err != nil {
		t.Fatal(err)
	}
	if gen, err := assistant.RestoreHandoverSnapshot(ctx, svc3); !errors.Is(err, writerlease.ErrHandoverCorrupt) || gen != 0 {
		t.Fatalf("corrupt-both = (%d, %v), want (0, ErrHandoverCorrupt)", gen, err)
	}

	// ConfirmHandoverSnapshot drops previous generation and prevents replay on a later restart ([B-P0-3]).
	gen4, err := assistant.CaptureHandoverSnapshot(ctx, svc2)
	if err != nil || gen4 != 4 {
		t.Fatalf("capture gen 4: gen=%d err=%v", gen4, err)
	}
	if err := assistant.ConfirmHandoverSnapshot(ctx, svc2, gen4); err != nil {
		t.Fatalf("ConfirmHandoverSnapshot: %v", err)
	}
	rawEnv = nil
	_, _ = d.Setting(ctx, writerlease.HandoverSettingKey, &rawEnv)
	if rawEnv["previous"] != nil {
		t.Fatalf("expected previous dropped after confirm, got %v", rawEnv["previous"])
	}
	svc4 := assistant.New(assistant.Options{Store: func() assistant.Store { return d }, Build: "build-v4"})
	if gen, err := assistant.RestoreHandoverSnapshot(ctx, svc4); err != nil || gen != 0 {
		t.Fatalf("confirmed snapshot replayed on restart: gen=%d err=%v, want (0, nil)", gen, err)
	}

	// Concurrent Capture + Restore under -race.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = assistant.CaptureHandoverSnapshot(ctx, svc2)
		}()
		go func() {
			defer wg.Done()
			_, _ = assistant.RestoreHandoverSnapshot(ctx, svc2)
		}()
	}
	wg.Wait()
}

type rawHandoverPart struct {
	Version int    `json:"version"`
	Payload []byte `json:"payload"`
}

type rawHandoverGen struct {
	Format       int                        `json:"format"`
	Generation   int64                      `json:"generation"`
	Digest       string                     `json:"digest"`
	Participants map[string]rawHandoverPart `json:"participants"`
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// seedHandoverEnvStore serves a single valid SHA-256 verified generation computed via a temporary HandoverRegistry.
type seedHandoverEnvStore struct {
	pay map[string][]byte
}

func (s *seedHandoverEnvStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key != writerlease.HandoverSettingKey {
		return false, nil
	}
	var w writerlease.Watch
	reg := w.Handover()
	for name, raw := range s.pay {
		rawCopy := bytes.Clone(raw)
		reg.Register(writerlease.NewParticipant(name, func(context.Context) (int, []byte, error) {
			return 1, rawCopy, nil
		}, nil))
	}
	mem := &inMemStore{}
	if _, err := reg.CaptureAndSave(ctx, mem, 1, "seed", nil); err != nil {
		return false, err
	}
	return mem.Setting(ctx, key, out)
}

func (s *seedHandoverEnvStore) PutSetting(context.Context, string, any) error { return nil }

type inMemStore struct {
	raw []byte
}

func (m *inMemStore) Setting(_ context.Context, _ string, out any) (bool, error) {
	if len(m.raw) == 0 {
		return false, nil
	}
	return true, json.Unmarshal(m.raw, out)
}

func (m *inMemStore) PutSetting(_ context.Context, _ string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m.raw = b
	return nil
}
