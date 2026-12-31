package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"testing"
)

// refusingPort answers for a session that is a retired segment of a logical conversation, and remembers the request it is given.
type refusingPort struct {
	DeviceServices
	machine, method string
	got             assistantwire.HeldRefused
}

func (*refusingPort) LogicalCaller(context.Context, string, string) (string, string, *db.LogicalConversation, error) {
	c := &db.LogicalConversation{}
	c.MachineID, c.SessionID = "server", "root"
	return "", "", c, errors.New("retired")
}

func (p *refusingPort) NodeRequest(_ context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	p.machine, p.method = machine, method
	return struct{}{}, true, json.Unmarshal(params, &p.got)
}

// A message that a retired segment refused is kept with the conversation the owner sees, not dropped with the segment.
func TestHeldRefusedByARetiredSegmentGoesToItsConversation(t *testing.T) {
	p := &refusingPort{}
	c := New(fakeHost{platformtest.NewBase(t)}, WithDeviceServices(p))
	raw, err := json.Marshal(assistantwire.HeldRefused{SessionID: "old-segment", Message: assistantwire.RewindHeld{Text: "hello"}, Reason: "retired"})
	if err != nil {
		t.Fatal(err)
	}
	if _, handled, err := c.NodeRequest(t.Context(), "laptop", assistantwire.NodeHeldRefused, raw); !handled || err != nil {
		t.Fatalf("handled %v, %v", handled, err)
	}
	if p.machine != "server" || p.method != assistantwire.NodeHeldRefused || p.got.SessionID != "root" || p.got.Message.Text != "hello" {
		t.Fatalf("passed on %s to %s: %+v", p.method, p.machine, p.got)
	}
}
