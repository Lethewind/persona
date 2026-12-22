package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func idleNodeInfo() proto.NodeInfo {
	return proto.NodeInfo{MachineUID: "node", Capabilities: []string{nodeproto.NativeIdle}}
}

type switchProbePeer struct {
	check func(map[string]string) map[string]any
}

func (p *switchProbePeer) Done() <-chan struct{} { return nil }
func (p *switchProbePeer) Call(_ context.Context, method string, params, out any) error {
	if method != nodeproto.MethodUpdateCheckIdle {
		return errors.New("unexpected RPC")
	}
	result := p.check(params.(map[string]string))
	if result == nil {
		return errors.New("timed out")
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}
func TestPlannedSwitchRequiresSameFleetAndNativeProof(t *testing.T) {
	for _, mode := range []string{"offline", "warm", "unknown", "missing", "timeout", "native-work", "reconnected", "new-machine", "late-work", "late-timeout", "quiet"} {
		t.Run(mode, func(t *testing.T) {
			roster := []string{"box"}
			connected := time.Now()
			rows := []proto.Session{{SessionID: "s", Status: proto.StatusDone}}
			if mode == "unknown" {
				rows[0].State = proto.StateUnknown
			}
			peer := &switchProbePeer{check: func(p map[string]string) map[string]any {
				if p["machine_uid"] != "node" {
					return nil
				}
				if p["confirm"] == "" {
					switch mode {
					case "missing":
						return map[string]any{}
					case "timeout":
						return nil
					case "native-work":
						return map[string]any{"proof": ""}
					case "reconnected":
						connected = connected.Add(time.Second)
					case "new-machine":
						roster = append(roster, "other")
					}
					return map[string]any{"proof": "one-shot"}
				}
				if mode == "late-timeout" {
					return nil
				}
				if mode == "late-work" {
					rows[0].Status = proto.StatusWorking
				}
				return map[string]any{"held": p["confirm"] == "one-shot"}
			}}
			source := func(string) IdleSource {
				return NewIdleSource(peer, connected, idleNodeInfo(), "owner", "box", rows, nil, mode != "offline", mode != "warm")
			}
			if err := CheckIdleRoster(func() ([]string, error) { return roster, nil }, source, func() error { return nil }, true); (err == nil) != (mode == "quiet") {
				t.Fatalf("%s refusal=%v", mode, err)
			}
		})
	}
}

func TestPlannedSwitchPrecheckDoesNotHoldAdmission(t *testing.T) {
	checks := 0
	peer := &switchProbePeer{check: func(p map[string]string) map[string]any {
		checks++
		if p["confirm"] != "" {
			return nil
		}
		return map[string]any{"proof": "not-redeemed"}
	}}
	t0 := time.Now()
	source := func(string) IdleSource {
		return NewIdleSource(peer, t0, idleNodeInfo(), "owner", "box", []proto.Session{}, nil, true, true)
	}
	if err := CheckIdleRoster(func() ([]string, error) { return []string{"box"}, nil }, source, func() error { return nil }, false); err != nil || checks != 1 {
		t.Fatalf("speculative precheck did %d reads with refusal %v", checks, err)
	}
}

func TestPlannedSwitchSeparatesUnknownAndEmptyFleet(t *testing.T) {
	for _, mode := range []string{"unreported", "disappeared", "joined", "busy", "empty"} {
		t.Run(mode, func(t *testing.T) {
			reads := 0
			roster := func() ([]string, error) {
				reads++
				if mode == "unreported" || reads > 1 && mode == "disappeared" {
					return nil, IdleRefusal("", "device_roster_unavailable")
				}
				if mode == "joined" && reads > 1 {
					return []string{"new"}, nil
				}
				return []string{}, nil
			}
			busy := func() error {
				if mode == "busy" {
					return IdleRefusal("box", "conversation_turn")
				}
				return nil
			}
			err := CheckIdleRoster(roster, func(string) IdleSource { return IdleSource{} }, busy, true)
			if (err == nil) != (mode == "empty") {
				t.Errorf("refusal=%v", err)
			}
		})
	}
}

func TestPlannedSwitchRequiresAdvertisedIdleProbe(t *testing.T) {
	info := idleNodeInfo()
	info.Capabilities = []string{nodeproto.NodeUpdateIdle, nodeproto.SessionHost}
	peer := &switchProbePeer{check: func(map[string]string) map[string]any {
		t.Error("sent a new RPC to an older node")
		return nil
	}}
	source := func(string) IdleSource {
		return NewIdleSource(peer, time.Time{}, info, "owner", "box", []proto.Session{}, nil, true, true)
	}
	if err := CheckIdleRoster(func() ([]string, error) { return []string{"box"}, nil }, source, func() error { return nil }, true); err == nil ||
		err.Error() != "device \"box\": native_idle_unsupported" {
		t.Errorf("legacy readiness refusal=%v", err)
	}
}
