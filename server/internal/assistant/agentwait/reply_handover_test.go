package agentwait

import (
	"encoding/json"
	"testing"
	"time"
)

func TestReplyWakeModeJSONKeepsLegacyAndUnknownDistinct(t *testing.T) {
	type envelope struct {
		Mode ReplyWakeMode `json:"mode,omitzero"`
	}
	raw, err := json.Marshal(envelope{Mode: ReplyWakeImmediate})
	if err != nil || string(raw) != `{}` {
		t.Fatalf("immediate mode changed the legacy wire shape: %s, %v", raw, err)
	}
	var deferred envelope
	if err := json.Unmarshal([]byte(`{"mode":"deferred"}`), &deferred); err != nil || deferred.Mode != ReplyWakeDeferred {
		t.Fatalf("deferred mode did not round-trip: %+v, %v", deferred, err)
	}
	var unknown envelope
	if err := json.Unmarshal([]byte(`{"mode":"future"}`), &unknown); err != nil {
		t.Fatal(err)
	}
	if unknown.Mode == ReplyWakeImmediate || unknown.Mode == ReplyWakeDeferred || unknown.Mode == ReplyWakeNone || unknown.Mode.String() != "unknown" {
		t.Fatalf("an unknown mode became a real policy: %+v", unknown.Mode)
	}
}

func TestReplyWakeHandoverJSONRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 123456789, time.UTC)
	target := NewReplyWakeHandoverTarget(now.Add(-time.Minute), now.Add(-2*time.Minute), now, "input-1", "Worker", "replied", 4, true, true, "wake-1")
	batch := NewReplyWakeHandoverBatch(map[string]ReplyWakeHandoverTarget{"m1\x00s1": target}, now, 7, "wake-1", ReplyWakeDeferred, 10*time.Minute, now.Add(10*time.Minute))
	original := NewReplyWakeHandover(map[string]ReplyWakeHandoverBatch{"lead-1\x00todo-1\x00deferred": batch}, []byte(`{"epoch":7}`))
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var restored ReplyWakeHandover
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	got := restored.Batches()["lead-1\x00todo-1\x00deferred"]
	if got.ReplyWake() != ReplyWakeDeferred || got.ReplyWakeInterval() != 10*time.Minute || !got.ReplyWakeDue().Equal(now.Add(10*time.Minute)) || got.WakeKey() != "wake-1" {
		t.Fatalf("handover lost its policy or deadline: %+v", got)
	}
	gotTarget := got.Targets()["m1\x00s1"]
	if gotTarget.Input() != "input-1" || gotTarget.BaseRev() != 4 || !gotTarget.Saw() || !gotTarget.Set() || !gotTarget.SetAt().Equal(now) || gotTarget.WakeKey() != "wake-1" {
		t.Fatalf("handover lost its target: %+v", gotTarget)
	}
	if string(restored.Handled()) != `{"epoch":7}` {
		t.Fatalf("handled history changed: %s", restored.Handled())
	}
}

func TestReplyWakeHandoverMirrorClonesTargets(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	deferred := NewReplyWakeHandoverBatch(map[string]ReplyWakeHandoverTarget{"m\x00deferred": {}}, start, 1, "wake-deferred", ReplyWakeDeferred, 15*time.Minute, start.Add(15*time.Minute))
	none := NewReplyWakeHandoverBatch(map[string]ReplyWakeHandoverTarget{"m\x00none": {}}, start, 2, "wake-none", ReplyWakeNone, 0, time.Time{})
	var combined ReplyWakeHandoverBatch
	combined = combined.WithPolicyBatch(deferred).WithPolicyBatch(none)
	batches := combined.AllBatches()
	if len(batches) != 2 {
		t.Fatalf("expected two exact policy batches: %+v", batches)
	}
	for i, batch := range batches {
		if len(batch.Targets()) != 1 {
			t.Fatalf("policy %d was polluted by another policy's targets: %+v", i, batch.Targets())
		}
	}
	if _, ok := batches[0].Targets()["m\x00none"]; ok {
		t.Fatal("deferred mirror aliases the later none target map")
	}
	if _, ok := batches[1].Targets()["m\x00deferred"]; ok {
		t.Fatal("none policy inherited the deferred target")
	}
}

func TestReplyWakeHandoverMirrorInitializesNilTargets(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	first := NewReplyWakeHandoverBatch(nil, start, 1, "wake-empty", ReplyWakeDeferred, 15*time.Minute, start.Add(15*time.Minute))
	second := NewReplyWakeHandoverBatch(map[string]ReplyWakeHandoverTarget{"m\x00second": {}}, start, 2, "wake-second", ReplyWakeNone, 0, time.Time{})
	var combined ReplyWakeHandoverBatch
	combined = combined.WithPolicyBatch(first).WithPolicyBatch(second)
	if len(combined.Targets()) != 1 {
		t.Fatalf("nil mirror targets were not initialized: %+v", combined.Targets())
	}
	batches := combined.AllBatches()
	if len(batches) != 2 || len(batches[0].Targets()) != 0 || len(batches[1].Targets()) != 1 {
		t.Fatalf("nil mirror was not isolated from the appended policy: %+v", batches)
	}
}
