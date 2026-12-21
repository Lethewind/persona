package integration_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hub/federation"
)

// TestRemoteMachineCfgTypedDecode pins the pre-#35917 MachineConfig decode
// semantics for a record received from another hub. Before the extraction the
// cfg field was the strong hub.MachineConfig, so decoding dropped fields the
// local config does not know and normalized the non-omitempty id/name/kind to
// zero values. The opaque `any` field had turned remote cfgs into
// map[string]any, which retained a newer member's unknown fields and omitted
// the zero fields on re-marshal.
func TestRemoteMachineCfgTypedDecode(t *testing.T) {
	// A newer member's cfg: an unknown top-level and nested field, and no
	// id/name/kind (the three non-omitempty MachineConfig fields).
	const remote = `{
		"hub_id":"member-1","center":"center-1","epoch":1,"rev":1,
		"machines":[{"id":"m1","kind":"ssh","cfg":{
			"ssh_host":"box.example",
			"future_top_field":42,
			"future_nested":{"keep_me":true}
		}}]
	}`

	rec, err := federation.DecodeRecord(json.RawMessage(remote), federation.DecodeMachineCfg[hub.MachineConfig])
	if err != nil {
		t.Fatalf("DecodeRecord: %v", err)
	}
	if len(rec.Machines) != 1 {
		t.Fatalf("machines = %d, want 1", len(rec.Machines))
	}
	if _, ok := rec.Machines[0].Cfg.(hub.MachineConfig); !ok {
		t.Fatalf("Cfg dynamic type = %T, want hub.MachineConfig (not map[string]any)", rec.Machines[0].Cfg)
	}

	// This is exactly devices_handover.go's json.Marshal(rm.Cfg) step.
	got, err := json.Marshal(rec.Machines[0].Cfg)
	if err != nil {
		t.Fatalf("marshal cfg: %v", err)
	}

	// The pre-#35917 reference: decode the same cfg bytes into the strong type
	// and marshal it again.
	var wantCfg hub.MachineConfig
	if err := json.Unmarshal(json.RawMessage(`{"ssh_host":"box.example","future_top_field":42,"future_nested":{"keep_me":true}}`), &wantCfg); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(wantCfg)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("normalized cfg differs from MachineConfig round-trip\n got: %s\nwant: %s", got, want)
	}

	// Explicit shape checks so the equivalence assertion is not vacuous.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(got, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["future_top_field"]; ok {
		t.Fatalf("unknown top-level field survived: %s", got)
	}
	if _, ok := fields["future_nested"]; ok {
		t.Fatalf("unknown nested field survived: %s", got)
	}
	for _, key := range []string{"id", "name", "kind"} {
		if raw, ok := fields[key]; !ok {
			t.Fatalf("non-omitempty field %q missing after normalization: %s", key, got)
		} else if string(raw) != `""` {
			t.Fatalf("omitted %q = %s, want zero string", key, raw)
		}
	}
	if string(fields["ssh_host"]) != `"box.example"` {
		t.Fatalf("known field ssh_host not preserved: %s", got)
	}
}

// TestRemoteMachineCfgMissingDecode keeps a record whose machine has no cfg
// decoding as a zero MachineConfig rather than rejecting the whole record,
// matching json.Unmarshal into the struct with the key absent.
func TestRemoteMachineCfgMissingDecode(t *testing.T) {
	rec, err := federation.DecodeRecord(json.RawMessage(`{"hub_id":"m","machines":[{"id":"m1"}]}`),
		federation.DecodeMachineCfg[hub.MachineConfig])
	if err != nil {
		t.Fatalf("DecodeRecord: %v", err)
	}
	cfg, ok := rec.Machines[0].Cfg.(hub.MachineConfig)
	if !ok {
		t.Fatalf("Cfg type = %T, want hub.MachineConfig", rec.Machines[0].Cfg)
	}
	if cfg.ID != "" || cfg.Name != "" || cfg.Kind != "" {
		t.Fatalf("missing cfg should be zero value, got %+v", cfg)
	}
}
