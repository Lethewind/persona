package reworkescalation

import (
	"encoding/json"
	"testing"
)

func TestSignalInputMapsDetectorKinds(t *testing.T) {
	for _, kind := range []string{"no_progress", "stalled"} {
		in := NewSignalInput().WithTodo("t").WithKind(kind).WithStretchKey("sess@10:00").
			WithFailure("f1").WithConfirmed(true)
		e := EvaluateSignal(in)
		if e.Signal() != SignalStalled || e.Reason() != ReasonStallObservationTrial {
			t.Fatalf("%s mapped to %s/%s", kind, e.Signal(), e.Reason())
		}
		fields := ExecutionFields(in.ToObservation())
		if fields["phase"] != "execution" || fields["signal"] != "stalled" || fields["trigger_id"] != "sess@10:00" {
			t.Fatalf("execution fields wrong: %#v", fields)
		}
		if _, ok := fields["quality_failures"]; ok {
			t.Fatal("missing quality count must be omitted, not zero-filled")
		}
	}
}

func TestSignalInputQualityPrecedenceSingleCount(t *testing.T) {
	n := 2
	in := NewSignalInput().WithKind("no_progress").WithStretchKey("k").WithFailure("f").
		WithConfirmed(true).WithQualityCount(n)
	e := EvaluateSignal(in)
	if e.Signal() != SignalQuality || e.Action() != ActionHandoff {
		t.Fatalf("reclassified signal = %s/%s, want quality handoff", e.Signal(), e.Action())
	}
	fields := ExecutionFields(in.ToObservation())
	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["quality_failures"].(float64) != 2 || wire["stall_confirmed"] != true {
		t.Fatalf("wire shape wrong: %s", b)
	}
}

func TestExecutionFieldsZeroIsDistinctFromMissing(t *testing.T) {
	zero := NewObservation().WithSignal(SignalQuality).WithQualityFailures(0)
	fields := ExecutionFields(zero)
	if fields["quality_failures"].(int) != 0 {
		t.Fatalf("explicit zero must serialize as 0: %#v", fields)
	}
	missing := NewObservation().WithSignal(SignalQuality).WithQualityCountMissing()
	if _, ok := ExecutionFields(missing)["quality_failures"]; ok {
		t.Fatal("missing must be absent")
	}
}
