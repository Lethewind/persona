package devicewire

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/wireids"
)

func TestRevokeMachineWireRoundTrip(t *testing.T) {
	req := RevokeMachineRequest{
		MachineID:  wireids.MachineID("mac-compromised"),
		MachineUID: NodeUID("uid-abc-123"),
		Reason:     "laptop stolen",
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	var gotReq RevokeMachineRequest
	if err := json.Unmarshal(raw, &gotReq); err != nil {
		t.Fatalf("unmarshal request: %v", err)
	}
	if gotReq != req {
		t.Fatalf("request mismatch: got %+v, want %+v", gotReq, req)
	}
	if RevokeMachineMethod.Name != MethodRevokeMachine {
		t.Fatalf("method descriptor name = %q, want %q", RevokeMachineMethod.Name, MethodRevokeMachine)
	}

	cfg := Config{
		HubID:           "hub-1",
		RevokedMachines: []wireids.MachineID{"mac-1", "mac-2"},
		RevokedNodeUIDs: []NodeUID{"uid-1", "uid-2"},
	}
	cfgRaw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	var gotCfg Config
	if err := json.Unmarshal(cfgRaw, &gotCfg); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	if len(gotCfg.RevokedMachines) != 2 || gotCfg.RevokedMachines[0] != "mac-1" || gotCfg.RevokedMachines[1] != "mac-2" {
		t.Fatalf("revoked machines mismatch: %+v", gotCfg.RevokedMachines)
	}
	if len(gotCfg.RevokedNodeUIDs) != 2 || gotCfg.RevokedNodeUIDs[0] != "uid-1" || gotCfg.RevokedNodeUIDs[1] != "uid-2" {
		t.Fatalf("revoked node uids mismatch: %+v", gotCfg.RevokedNodeUIDs)
	}
}
