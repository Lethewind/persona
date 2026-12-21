package machinesexec_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/machineops/machinesexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestValidateRefusesOutOfBoundsParams(t *testing.T) {
	tooManyArgs := make([]string, 65)
	for i := range tooManyArgs {
		tooManyArgs[i] = "a"
	}
	cases := []struct {
		name string
		p    wire.MachinesExecParams
	}{
		{"missing machine_id", wire.MachinesExecParams{Command: "echo hi"}},
		{"neither argv nor command", wire.MachinesExecParams{MachineID: "m1"}},
		{"both argv and command", wire.MachinesExecParams{MachineID: "m1", Argv: []string{"echo"}, Command: "echo"}},
		{"empty argv[0]", wire.MachinesExecParams{MachineID: "m1", Argv: []string{""}}},
		{"argv > 64", wire.MachinesExecParams{MachineID: "m1", Argv: tooManyArgs}},
		{"argv > 4096 bytes", wire.MachinesExecParams{MachineID: "m1", Argv: []string{"echo", strings.Repeat("x", 4096)}}},
		{"argv NUL", wire.MachinesExecParams{MachineID: "m1", Argv: []string{"echo", "a\x00b"}}},
		{"command > 1024", wire.MachinesExecParams{MachineID: "m1", Command: strings.Repeat("a", 1025)}},
		{"command NUL", wire.MachinesExecParams{MachineID: "m1", Command: "echo \x00"}},
		{"timeout > 60000", wire.MachinesExecParams{MachineID: "m1", Command: "echo hi", TimeoutMs: 60001}},
		{"max_output > 65536", wire.MachinesExecParams{MachineID: "m1", Command: "echo hi", MaxOutputBytes: 65537}},
		{"reason > 200", wire.MachinesExecParams{MachineID: "m1", Command: "echo hi", Reason: strings.Repeat("r", 201)}},
	}
	for _, tc := range cases {
		raw, _ := json.Marshal(tc.p)
		_, err := machinesexec.Run(context.Background(), raw, "", "")
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "invalid_params" {
			t.Errorf("%s: got %v, want invalid_params", tc.name, err)
		}
		p := tc.p
		if extwire.ValidateMachinesExecParams(&p) == nil {
			t.Errorf("%s: the shared check accepted it", tc.name)
		}
	}
}
