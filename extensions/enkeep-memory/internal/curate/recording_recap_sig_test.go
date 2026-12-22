package curate

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRecordingVersionSigIncludesRecapVersion(t *testing.T) {
	detail := wire.KBDetail{
		Meta: json.RawMessage(`{"revision":7,"minutes_version":2,"writer_sum":"sum-synthetic","updated":"2026-12-13T10:00:00Z"}`),
	}
	const legacySig = "7|2|sum-synthetic|2026-12-13T10:00:00Z"

	if sig, minutes := RecordingVersionSig(detail); sig != legacySig || minutes != 2 {
		t.Fatalf("signature without recap = %q (minutes %d), want %q (2)", sig, minutes, legacySig)
	}
	for name, recap := range map[string]string{
		"empty object":         `{}`,
		"legacy recap content": `{"summary":"A synthetic recap without version markers."}`,
		"null recap":           `null`,
		"malformed recap JSON": `{"summary":`,
	} {
		d := detail
		d.Recap = json.RawMessage(recap)
		if sig, _ := RecordingVersionSig(d); sig != legacySig {
			t.Errorf("%s changed the legacy signature: got %q, want %q", name, sig, legacySig)
		}
	}

	recapAt := func(raw string) string {
		t.Helper()
		d := detail
		d.Recap = json.RawMessage(raw)
		sig, minutes := RecordingVersionSig(d)
		if minutes != 2 {
			t.Fatalf("minutes version = %d, want 2", minutes)
		}
		return sig
	}

	const pending = `{"version":3,"revision":41,"generated_at":"2026-12-13T13:59:59Z","final":false}`
	pendingSig := recapAt(pending)
	if pendingSig == legacySig {
		t.Fatal("recap version markers must extend the signature even when meta and minutes are unchanged")
	}
	if again := recapAt(pending); again != pendingSig {
		t.Fatalf("identical recap version fields are unstable: %q != %q", again, pendingSig)
	}

	for name, raw := range map[string]string{
		"final flips":       `{"version":3,"revision":41,"generated_at":"2026-12-13T13:59:59Z","final":true}`,
		"revision changes":  `{"version":3,"revision":42,"generated_at":"2026-12-13T13:59:59Z","final":false}`,
		"generated changes": `{"version":3,"revision":41,"generated_at":"2026-12-13T14:00:01Z","final":false}`,
		"version changes":   `{"version":4,"revision":41,"generated_at":"2026-12-13T13:59:59Z","final":false}`,
		"final reason":      `{"version":3,"revision":41,"generated_at":"2026-12-13T13:59:59Z","final":true,"final_reason":"complete"}`,
	} {
		if got := recapAt(raw); got == pendingSig {
			t.Errorf("%s did not change the recap signature", name)
		}
	}

	// The same instant in another offset is the same version timestamp.
	const equivalentOffset = `{"version":3,"revision":41,"generated_at":"2026-12-13T05:59:59-08:00","final":false}`
	if got := recapAt(equivalentOffset); got != pendingSig {
		t.Errorf("equivalent generated_at offsets differ: %q != %q", got, pendingSig)
	}

	recapOnly := wire.KBDetail{Recap: json.RawMessage(pending)}
	if sig, _ := RecordingVersionSig(recapOnly); sig == "" {
		t.Error("recap version markers alone must produce a non-empty signature")
	}
	if sig, _ := RecordingVersionSig(wire.KBDetail{}); sig != "" {
		t.Errorf("empty recording signature = %q, want empty", sig)
	}
}
