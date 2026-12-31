package logicalhistory

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/proto"
)

type deliveryWakePort struct {
	DeliveryServices
	ScheduleServices
	wakes, relays int
}

func (p *deliveryWakePort) WakeSchedule()                { p.wakes++ }
func (p *deliveryWakePort) WakeRelaysFor(string, string) { p.relays++ }

func TestResumeDirectionClearDeliveriesWakesScheduleAndRelays(t *testing.T) {
	port := &deliveryWakePort{}
	New(nil, WithDeliveryServices(port), WithScheduleServices(port)).ResumeDirectionClearDeliveries("mac-1", "sess-1")
	if port.wakes != 1 || port.relays != 1 {
		t.Fatalf("wakes=%d relays=%d, want 1 and 1", port.wakes, port.relays)
	}
}

func TestApplyPreparedLeadPolicyReturnsDecodeError(t *testing.T) {
	params := map[string]any{"supervision_instructions": "current"}
	applied, err := ApplyPreparedLeadPolicy(json.RawMessage(`{"prepared_supervision":123}`), params, true)
	if err == nil || applied {
		t.Fatalf("malformed prepared_supervision: applied=%v err=%v, want false and decode error", applied, err)
	}
	if params["supervision_instructions"] != "current" {
		t.Fatalf("params mutated on decode error: %v", params["supervision_instructions"])
	}
	applied, err = ApplyPreparedLeadPolicy(json.RawMessage(`{"prepared_supervision":"prepared"}`), params, true)
	if err != nil || !applied || params["supervision_instructions"] != "prepared" {
		t.Fatalf("valid prepared_supervision: applied=%v err=%v policy=%v", applied, err, params["supervision_instructions"])
	}
}

type authPendingPort struct {
	DeviceServices
	SupervisionServices
	devs  ports.Devices
	items []proto.Interaction
	alias map[string]string
}

func (p authPendingPort) DeviceLayer() ports.Devices { return p.devs }
func (p authPendingPort) PhysicalSameMachine(a, b string) bool {
	ca, cb := a, b
	if to, ok := p.alias[a]; ok {
		ca = to
	}
	if to, ok := p.alias[b]; ok {
		cb = to
	}
	return ca == cb
}
func (p authPendingPort) PendingInteractions() []proto.Interaction { return p.items }

func TestClearHasInteractionMatchesAuthoritativeRootPhysicalAndAlias(t *testing.T) {
	devs := &deltaFakeDevices{}
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
		want bool
	}{
		{"root exact", proto.Interaction{MachineID: "root-m", SessionID: "root-s"}, true},
		{"root alias", proto.Interaction{MachineID: "old-root", SessionID: "root-s"}, true},
		{"physical exact", proto.Interaction{MachineID: "phys-m", SessionID: "phys-s"}, true},
		{"physical alias", proto.Interaction{MachineID: "old-phys", SessionID: "phys-s"}, true},
		{"unrelated", proto.Interaction{MachineID: "other", SessionID: "other-s"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := authPendingPort{
				devs:  devs,
				items: []proto.Interaction{tc.ix},
				alias: map[string]string{"old-root": "root-m", "old-phys": "phys-m"},
			}
			c := New(nil, WithDeviceServices(p), WithSupervisionServices(p))
			if got := c.ClearHasInteraction("root-m", "root-s", "phys-m", "phys-s"); got != tc.want {
				t.Fatalf("ClearHasInteraction = %v, want %v", got, tc.want)
			}
		})
	}
}
