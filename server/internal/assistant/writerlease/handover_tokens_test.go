package writerlease

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type memHandoverStore struct {
	data map[string][]byte
}

func (m *memHandoverStore) Setting(_ context.Context, key string, out any) (bool, error) {
	b, ok := m.data[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, out)
}

func (m *memHandoverStore) PutSetting(_ context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if m.data == nil {
		m.data = map[string][]byte{}
	}
	m.data[key] = b
	return nil
}

func TestHandoverTokensLifecycleAndWatchD3Admission(t *testing.T) {
	store := &memHandoverStore{}
	var reg HandoverRegistry
	reg.Register(NewParticipant("p1",
		func(context.Context) (int, []byte, error) { return 1, []byte(`"ok"`), nil },
		func(context.Context, int, []byte) error { return nil },
	))

	gen, err := reg.CaptureAndSaveWithTokens(t.Context(), store, 7, "v1", "succ-secret", "tb-secret", nil)
	if err != nil || gen != 1 {
		t.Fatalf("CaptureAndSaveWithTokens = (%d, %v), want (1, nil)", gen, err)
	}
	sTok, tTok, fromEpoch, rolledBack, confirmed, found, err := reg.ReadHandoverTokens(t.Context(), store, gen)
	if err != nil || !found || sTok != "succ-secret" || tTok != "tb-secret" || fromEpoch != 7 || rolledBack || confirmed {
		t.Fatalf("ReadHandoverTokens = (%q,%q,%d,%v,%v,%v,%v)", sTok, tTok, fromEpoch, rolledBack, confirmed, found, err)
	}

	// MarkRolledBack wipes tokens and prevents RestoreLatest from replaying rolled-back generation.
	if err := reg.MarkRolledBack(t.Context(), store, gen); err != nil {
		t.Fatalf("MarkRolledBack: %v", err)
	}
	sTok, tTok, _, rolledBack, _, found, err = reg.ReadHandoverTokens(t.Context(), store, gen)
	if err != nil || !found || !rolledBack || sTok != "" || tTok != "" {
		t.Fatalf("after MarkRolledBack = (%q,%q,rolledBack=%v,found=%v,err=%v)", sTok, tTok, rolledBack, found, err)
	}
	if rGen, rErr := reg.RestoreLatest(t.Context(), store, nil); rErr != nil || rGen != 0 {
		t.Fatalf("RestoreLatest on rolled-back gen = (%d, %v), want (0, nil)", rGen, rErr)
	}

	// ConfirmGeneration also wipes tokens cleanly.
	gen2, err := reg.CaptureAndSaveWithTokens(t.Context(), store, 8, "v2", "succ-2", "tb-2", nil)
	if err != nil || gen2 != 2 {
		t.Fatalf("gen2 = (%d, %v)", gen2, err)
	}
	if err := reg.ConfirmGeneration(t.Context(), store, gen2); err != nil {
		t.Fatalf("ConfirmGeneration: %v", err)
	}
	sTok, tTok, _, _, confirmed, found, err = reg.ReadHandoverTokens(t.Context(), store, gen2)
	if err != nil || !found || !confirmed || sTok != "" || tTok != "" {
		t.Fatalf("after ConfirmGeneration = (%q,%q,confirmed=%v,found=%v,err=%v)", sTok, tTok, confirmed, found, err)
	}

	// Watch D3 audio admission gate & planned handover flag.
	var w Watch
	if w.InPlannedHandover() {
		t.Fatal("expected InPlannedHandover=false initially")
	}
	w.SetPlannedHandover(true)
	if !w.InPlannedHandover() {
		t.Fatal("expected InPlannedHandover=true")
	}
	w.SetPlannedHandover(false)

	rel1, ok := w.EnterAudioStream()
	if !ok || w.ActiveAudioStreams() != 1 {
		t.Fatalf("EnterAudioStream #1: ok=%v active=%d", ok, w.ActiveAudioStreams())
	}
	w.CloseD3Admission()
	if _, ok := w.EnterAudioStream(); ok {
		t.Fatal("EnterAudioStream succeeded while closed")
	}
	rel1()
	rel1() // idempotent release
	if w.ActiveAudioStreams() != 0 {
		t.Fatalf("ActiveAudioStreams after double release = %d, want 0", w.ActiveAudioStreams())
	}
	w.ReopenD3Admission()
	rel2, ok := w.EnterAudioStream()
	if !ok || w.ActiveAudioStreams() != 1 {
		t.Fatalf("EnterAudioStream after reopen: ok=%v active=%d", ok, w.ActiveAudioStreams())
	}
	rel2()
}

func TestHandoverTokenErasureOnPreviousAndParticipantFailure(t *testing.T) {
	store := &memHandoverStore{}
	var reg HandoverRegistry
	failNext := false
	reg.Register(NewParticipant("p1",
		func(context.Context) (int, []byte, error) {
			if failNext {
				return 0, nil, errors.New("boom")
			}
			return 1, []byte(`"ok"`), nil
		},
		func(context.Context, int, []byte) error { return nil },
	))

	// Gen 1 saves with tokens; Gen 2 moves Gen 1 into Previous -> Previous MUST have tokens stripped!
	gen1, err := reg.CaptureAndSaveWithTokens(t.Context(), store, 1, "v1", "succ-1", "tb-1", nil)
	if err != nil || gen1 != 1 {
		t.Fatalf("gen1 = (%d, %v)", gen1, err)
	}
	gen2, err := reg.CaptureAndSaveWithTokens(t.Context(), store, 2, "v2", "succ-2", "tb-2", nil)
	if err != nil || gen2 != 2 {
		t.Fatalf("gen2 = (%d, %v)", gen2, err)
	}
	sPrev, tPrev, _, _, _, foundPrev, err := reg.ReadHandoverTokens(t.Context(), store, gen1)
	if err != nil || !foundPrev || sPrev != "" || tPrev != "" {
		t.Fatalf("previous gen tokens leaked: s=%q t=%q found=%v err=%v", sPrev, tPrev, foundPrev, err)
	}

	// Participant failure while tokens are non-empty MUST refuse to persist plaintext tokens!
	failNext = true
	gen3, err := reg.CaptureAndSaveWithTokens(t.Context(), store, 3, "v3", "succ-3-leaked", "tb-3-leaked", nil)
	if err == nil || gen3 != 0 {
		t.Fatalf("failing snapshot with tokens = (%d, %v), want (0, err)", gen3, err)
	}
	// Stored envelope must still be gen2 (gen3 never written).
	sCur, _, _, _, _, foundCur, rerr := reg.ReadHandoverTokens(t.Context(), store, 3)
	if rerr != nil || foundCur || sCur != "" {
		t.Fatalf("failed gen3 leaked tokens: s=%q found=%v err=%v", sCur, foundCur, rerr)
	}
}
