package noderecovery

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestStillAtWork(t *testing.T) {
	over := &rpc.Error{Code: proto.CodeTurnOverBackground, Message: "the turn had already ended"}
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"frozen", nil, false},
		{"a failed call", errors.New("interrupt rpc timeout"), false},
		{"another refusal", &rpc.Error{Code: proto.CodeAgentStopped, Message: "stopped"}, false},
		{"turn over, background work running", over, true},
		{"the same answer, wrapped", fmt.Errorf("session.interrupt: %w", over), true},
	} {
		if got := StillAtWork(c.err); got != c.want {
			t.Errorf("%s: StillAtWork(%v) = %v, want %v", c.name, c.err, got, c.want)
		}
	}
}
