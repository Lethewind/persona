package integration_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTerminalReclaimFailsClosedOnLogicalIndexError(t *testing.T) {
	st := &failingLogicalStore{handoffTestStore: newHandoffTestStore()}
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{"herdr_terminal_reclaim": true}); err != nil {
		t.Fatal(err)
	}
	devs := &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{"box": []proto.Session{}}}
	svc := assistant.New(assistant.Options{
		ID: "assistant", Hub: &lookupTestHub{}, Devices: devs,
		Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
	})

	dbErr := errors.New("settings table lock timeout")
	st.failErr.Store(&dbErr)
	params, _ := json.Marshal(assistantwire.TerminalReclaimQuery{SessionID: "s1", GraceSeconds: 60})
	call := func() assistantwire.TerminalReclaimReply {
		t.Helper()
		out, handled, err := svc.NodeRequest(t.Context(), "box", assistantwire.NodeTerminalReclaim, params)
		if err != nil || !handled {
			t.Fatalf("NodeRequest(terminal_reclaim) handled=%v err=%v", handled, err)
		}
		reply, ok := out.(assistantwire.TerminalReclaimReply)
		if !ok {
			t.Fatalf("terminal reclaim reply type %T", out)
		}
		return reply
	}
	if reply := call(); reply.Allowed {
		t.Fatal("terminal reclaim was allowed while the logical index was unreadable")
	}

	var nilErr error
	st.failErr.Store(&nilErr)
	if reply := call(); !reply.Allowed {
		t.Fatal("genuinely absent session on a readable index was not reclaim-eligible")
	}
}
