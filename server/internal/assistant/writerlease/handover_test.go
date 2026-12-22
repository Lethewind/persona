package writerlease_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/writerlease"
)

type memHandoverStore struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newMemHandoverStore() *memHandoverStore { return &memHandoverStore{data: map[string][]byte{}} }

func (m *memHandoverStore) Setting(_ context.Context, key string, out any) (bool, error) {
	m.mu.Lock()
	raw, ok := m.data[key]
	m.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *memHandoverStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.data[key] = raw
	m.mu.Unlock()
	return nil
}

func TestHotHandoverDefaultOff(t *testing.T) {
	t.Setenv(writerlease.EnvHotHandover, "")
	if writerlease.HotHandoverEnabled() {
		t.Fatal("expected PERSONA_MANAGER_HOT_HANDOVER default off")
	}
	t.Setenv(writerlease.EnvHotHandover, "off")
	if writerlease.HotHandoverEnabled() {
		t.Fatal("expected off -> false")
	}
	t.Setenv(writerlease.EnvHotHandover, "on")
	if !writerlease.HotHandoverEnabled() {
		t.Fatal("expected on -> true")
	}
}

func TestHandoverRegistryChecksumRetentionFallbackAndRace(t *testing.T) {
	ctx := t.Context()
	st := newMemHandoverStore()
	var w writerlease.Watch
	reg := w.Handover()

	var valMu sync.Mutex
	valA, valB := "alpha-1", "beta-1"
	reg.Register(writerlease.NewParticipant("b_part", func(context.Context) (int, []byte, error) {
		valMu.Lock()
		defer valMu.Unlock()
		return 1, []byte(`{"v":"` + valB + `"}`), nil
	}, func(_ context.Context, ver int, raw []byte) error {
		var obj struct{ V string }
		if err := writerlease.UnmarshalHandoverJSON(ver, 1, raw, &obj); err != nil {
			return err
		}
		valMu.Lock()
		valB = obj.V
		valMu.Unlock()
		return nil
	}))
	reg.Register(writerlease.NewParticipant("a_part", func(context.Context) (int, []byte, error) {
		valMu.Lock()
		defer valMu.Unlock()
		return 1, []byte(`{"v":"` + valA + `"}`), nil
	}, func(_ context.Context, ver int, raw []byte) error {
		var obj struct{ V string }
		if err := writerlease.UnmarshalHandoverJSON(ver, 1, raw, &obj); err != nil {
			return err
		}
		valMu.Lock()
		valA = obj.V
		valMu.Unlock()
		return nil
	}))
	if got := reg.Names(); !slices.Equal(got, []string{"a_part", "b_part"}) {
		t.Fatalf("Names() = %v", got)
	}

	// Capture gen 1 and gen 2 (gen 1 retained as previous).
	gen1, err := reg.CaptureAndSave(ctx, st, 1, "build-1", nil)
	if err != nil || gen1 != 1 {
		t.Fatalf("Capture gen 1: gen=%d err=%v", gen1, err)
	}
	valMu.Lock()
	valA, valB = "alpha-2", "beta-2"
	valMu.Unlock()
	gen2, err := reg.CaptureAndSave(ctx, st, 2, "build-2", nil)
	if err != nil || gen2 != 2 {
		t.Fatalf("Capture gen 2: gen=%d err=%v", gen2, err)
	}

	// Corrupt current digest -> RestoreLatest must reject current and automatically fall back to verified previous (gen 1).
	var env map[string]map[string]any
	if ok, err := st.Setting(ctx, writerlease.HandoverSettingKey, &env); err != nil || !ok {
		t.Fatalf("read raw envelope: ok=%v err=%v", ok, err)
	}
	if env["previous"] == nil {
		t.Fatal("expected previous generation retained")
	}
	env["current"]["digest"] = "0000000000000000000000000000000000000000000000000000000000000000"
	if err := st.PutSetting(ctx, writerlease.HandoverSettingKey, env); err != nil {
		t.Fatal(err)
	}

	valMu.Lock()
	valA, valB = "", ""
	valMu.Unlock()
	restoredGen, err := reg.RestoreLatest(ctx, st, nil)
	if err != nil || restoredGen != 1 {
		t.Fatalf("fallback RestoreLatest = (%d, %v), want (1, nil)", restoredGen, err)
	}
	if valA != "alpha-1" || valB != "beta-1" {
		t.Fatalf("restored values = (%q, %q), want (alpha-1, beta-1)", valA, valB)
	}

	// Corrupt BOTH generations -> RestoreLatest fails closed with ErrHandoverCorrupt.
	env["previous"]["digest"] = "bad"
	if err := st.PutSetting(ctx, writerlease.HandoverSettingKey, env); err != nil {
		t.Fatal(err)
	}
	if gen, err := reg.RestoreLatest(ctx, st, nil); !errors.Is(err, writerlease.ErrHandoverCorrupt) || gen != 0 {
		t.Fatalf("corrupt both = (%d, %v), want (0, ErrHandoverCorrupt)", gen, err)
	}

	// Capture fresh gen 3 and confirm -> drops previous generation.
	gen3, err := reg.CaptureAndSave(ctx, st, 3, "build-3", nil)
	if err != nil || gen3 != 3 {
		t.Fatalf("Capture gen 3: gen=%d err=%v", gen3, err)
	}
	// ConfirmGeneration drops previous generation AND prevents replaying confirmed snapshot on subsequent restarts.
	if err := reg.ConfirmGeneration(ctx, st, gen3); err != nil {
		t.Fatalf("ConfirmGeneration: %v", err)
	}
	env = nil
	_, _ = st.Setting(ctx, writerlease.HandoverSettingKey, &env)
	if env["previous"] != nil {
		t.Fatalf("expected previous dropped after ConfirmGeneration, got %v", env["previous"])
	}
	if gen, err := reg.RestoreLatest(ctx, st, nil); err != nil || gen != 0 {
		t.Fatalf("confirmed snapshot must not replay: got (%d, %v), want (0, nil)", gen, err)
	}

	// Stale snapshot (> 24h CreatedAt) is skipped cleanly without error.
	genStale, err := reg.CaptureAndSave(ctx, st, 4, "build-4", nil)
	if err != nil || genStale == 0 {
		t.Fatalf("capture stale candidate: gen=%d err=%v", genStale, err)
	}
	env = nil
	_, _ = st.Setting(ctx, writerlease.HandoverSettingKey, &env)
	env["current"]["created_at"] = time.Now().Add(-25 * time.Hour).UTC().Format(time.RFC3339)
	_ = st.PutSetting(ctx, writerlease.HandoverSettingKey, env)
	if gen, err := reg.RestoreLatest(ctx, st, nil); err != nil || gen != 0 {
		t.Fatalf("expired >24h snapshot must skip cleanly: got (%d, %v), want (0, nil)", gen, err)
	}

	// Corrupt JSON envelope self-heals on CaptureAndSave (instead of bricking clean stop), and
	// corrupt current is never retained as previous.
	st.mu.Lock()
	st.data[writerlease.HandoverSettingKey] = []byte(`{corrupt-json`)
	st.mu.Unlock()
	if gen, err := reg.RestoreLatest(ctx, st, nil); !errors.Is(err, writerlease.ErrHandoverCorrupt) || gen != 0 {
		t.Fatalf("corrupt JSON RestoreLatest = (%d, %v), want ErrHandoverCorrupt", gen, err)
	}
	if gen, err := reg.CaptureAndSave(ctx, st, 5, "build-5", nil); err != nil || gen != 1 {
		t.Fatalf("CaptureAndSave self-heal corrupt JSON = (%d, %v), want (1, nil)", gen, err)
	}

	// Oversized participant payload is rejected with ErrHandoverOversized.
	var bigW writerlease.Watch
	bigReg := bigW.Handover()
	bigPayload := make([]byte, writerlease.HandoverMaxEnvelopeBytes+64)
	for i := range bigPayload {
		bigPayload[i] = 'a'
	}
	bigReg.Register(writerlease.NewParticipant("huge", func(context.Context) (int, []byte, error) {
		return 1, bigPayload, nil
	}, nil))
	if _, err := bigReg.CaptureAndSave(ctx, newMemHandoverStore(), 1, "big", nil); !errors.Is(err, writerlease.ErrHandoverOversized) {
		t.Fatalf("oversized CaptureAndSave = %v, want ErrHandoverOversized", err)
	}

	// Concurrent Capture/Restore + deferred reminder/supervise metadata under -race.
	now := time.Now()
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = reg.CaptureAndSave(ctx, st, 4, "race", nil)
			reg.StoreCardReminder("c1", false, now.Add(time.Minute), now)
			reg.StoreSuperviseMeta("t1|idle", "lead", now.Add(time.Minute), "routine", now)
		}()
		go func() {
			defer wg.Done()
			_, _ = reg.RestoreLatest(ctx, st, nil)
			_, _, _ = reg.ConsumeCardReminder("c1", now)
			_, _, _, _ = reg.ConsumeSuperviseMeta("t1|idle", now)
		}()
	}
	wg.Wait()
}

func TestRestoreLatestReturnsZeroOnParticipantRestoreError(t *testing.T) {
	ctx := t.Context()
	st := newMemHandoverStore()

	var srcWatch writerlease.Watch
	srcReg := srcWatch.Handover()
	srcReg.Register(writerlease.NewParticipant("a_ok", func(context.Context) (int, []byte, error) {
		return 1, []byte(`{"v":"good-a"}`), nil
	}, nil))
	srcReg.Register(writerlease.NewParticipant("b_bad", func(context.Context) (int, []byte, error) {
		return 1, []byte(`{"v":"good-b"}`), nil
	}, nil))

	gen, err := srcReg.CaptureAndSave(ctx, st, 1, "build-1", nil)
	if err != nil || gen != 1 {
		t.Fatalf("CaptureAndSave: gen=%d err=%v", gen, err)
	}

	// If any registered participant's Restore fails, RestoreLatest MUST return (0, err),
	// never returning the generation as restored, while leaving assistant.handover replayable.
	errBoom := errors.New("rejected participant payload")
	var badWatch writerlease.Watch
	badReg := badWatch.Handover()
	badReg.Register(writerlease.NewParticipant("a_ok", nil, func(context.Context, int, []byte) error {
		return nil
	}))
	badReg.Register(writerlease.NewParticipant("b_bad", nil, func(context.Context, int, []byte) error {
		return errBoom
	}))

	gotGen, rerr := badReg.RestoreLatest(ctx, st, nil)
	if gotGen != 0 || !errors.Is(rerr, errBoom) {
		t.Fatalf("RestoreLatest on participant error = (%d, %v), want (0, %v)", gotGen, rerr, errBoom)
	}

	// Snapshot remains unconfirmed & un-rolled-back, so a subsequent healthy restore replays all participants.
	var gotA, gotB string
	var okWatch writerlease.Watch
	okReg := okWatch.Handover()
	okReg.Register(writerlease.NewParticipant("a_ok", nil, func(_ context.Context, _ int, raw []byte) error {
		gotA = string(raw)
		return nil
	}))
	okReg.Register(writerlease.NewParticipant("b_bad", nil, func(_ context.Context, _ int, raw []byte) error {
		gotB = string(raw)
		return nil
	}))
	gotGen, rerr = okReg.RestoreLatest(ctx, st, nil)
	if rerr != nil || gotGen != 1 || gotA != `{"v":"good-a"}` || gotB != `{"v":"good-b"}` {
		t.Fatalf("subsequent replay RestoreLatest = (%d, %v, a=%q, b=%q)", gotGen, rerr, gotA, gotB)
	}
}
