package extmgr

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// inspectFakeMac creates a Mac node that optionally announces nodeproto.ComputerInspect and lets tests customize
// computer.inspect replies and inspect every computer.call / computer.inspect RPC received.
func inspectFakeMac(
	t *testing.T,
	h *Manager,
	id string,
	announceInspect bool,
	onInspect func(req proto.ComputerInspectRequest) (proto.ComputerResult, error),
) (*Machine, func() ([]proto.ComputerInspectRequest, []computerCallSeen)) {
	t.Helper()
	builtin := fakeNodesBuiltin
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)

	var mu sync.Mutex
	var inspects []proto.ComputerInspectRequest
	var calls []computerCallSeen

	nodeSide.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		method, params = fakeBuiltinRoute(t, builtin, method, params)
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "computer.inspect":
			var req proto.ComputerInspectRequest
			_ = json.Unmarshal(params, &req)
			inspects = append(inspects, req)
			if onInspect != nil {
				return onInspect(req)
			}
			return proto.ComputerResult{
				Output:   json.RawMessage(`{"snapshot_id": "s9", "tree_markdown": "- [1] AXButton (OK)"}`),
				Image:    &proto.Image{Mime: "image/jpeg", Data: "SU5TUEVDVA==", Width: 800, Height: 600},
				PID:      63,
				WindowID: 2318,
			}, nil
		case "computer.call":
			var raw map[string]any
			_ = json.Unmarshal(params, &raw)
			var c computerCallSeen
			_ = json.Unmarshal(params, &c)
			// Capture top-level diff / zoom_region into Args copy under reserved debug keys so assertions can inspect them.
			if c.Args == nil {
				c.Args = map[string]any{}
			}
			if d, ok := raw["diff"]; ok {
				c.Args["__top_diff"] = d
			}
			if zr, ok := raw["zoom_region"]; ok {
				c.Args["__top_zoom_region"] = zr
			}
			calls = append(calls, c)
			switch c.Tool {
			case "list_apps":
				return proto.ComputerResult{Output: json.RawMessage(`{"apps": [{"name": "Calculator", "bundle_id": "com.apple.calculator", "pid": 63, "running": true, "active": false}, {"name": "Notes", "bundle_id": "com.apple.Notes", "pid": 656, "running": true, "active": true}]}`)}, nil
			case "list_windows":
				return proto.ComputerResult{Output: json.RawMessage(`{"windows": [{"window_id": 159, "pid": 656, "app_name": "Notes", "title": "Draft", "layer": 0, "z_index": 5, "is_on_screen": true, "on_current_space": true, "bounds": {"x": 0, "y": 0, "width": 800, "height": 600}}]}`)}, nil
			case "run_script":
				return proto.ComputerResult{Output: json.RawMessage(`{"ok": true, "value": {"pid": 63, "window_id": 2318}}`)}, nil
			case "get_window_state", "get_desktop_state":
				if raw["diff"] == true {
					return proto.ComputerResult{
						Output:     json.RawMessage(`{"snapshot_id": "s2", "tree_markdown": "- [2] AXButton (Go)"}`),
						Unchanged:  true,
						FullWidth:  1920,
						FullHeight: 1080,
					}, nil
				}
				return proto.ComputerResult{
					Output: json.RawMessage(`{"snapshot_id": "s2", "tree_markdown": "- [2] AXButton (Go)"}`),
					Image:  &proto.Image{Mime: "image/jpeg", Data: "RkFMTEJBQ0s=", Width: 640, Height: 480},
				}, nil
			case "get_accessibility_tree":
				return proto.ComputerResult{Output: json.RawMessage(`{"windows": [{"window_id": 159, "app_name": "Notes"}]}`)}, nil
			case "start_session":
				return proto.ComputerResult{Output: json.RawMessage(`{"active": true}`)}, nil
			case "run_steps":
				if raw["diff"] == true {
					return proto.ComputerResult{
						Output:     json.RawMessage(`{"ok": true, "executed": 1}`),
						Image:      &proto.Image{Mime: "image/jpeg", Data: "Uk9J", Width: 200, Height: 120},
						DirtyRect:  &proto.ImageRect{X: 10, Y: 20, Width: 200, Height: 120},
						FullWidth:  1920,
						FullHeight: 1080,
					}, nil
				}
				return proto.ComputerResult{Output: json.RawMessage(`{"ok": true, "executed": 1}`)}, nil
			}
			return proto.ComputerResult{Output: json.RawMessage(`{"ok": true}`)}, nil
		}
		return nil, &rpc.Error{Message: "unknown method " + method}
	}

	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })

	caps := []string{nodeproto.MCPWait}
	if announceInspect {
		caps = append(caps, nodeproto.ComputerInspect)
	}
	m := newMachine(h, MachineConfig{ID: id, Name: id})
	m.peer, m.online = hubSide, true
	m.info = proto.NodeInfo{Protocol: nodeproto.Version, Capabilities: caps, OS: "darwin", BuiltinPrograms: fakeBuiltinPrograms(builtin)}
	h.fleetMu.Lock()
	h.machines, h.byID[id] = append(h.machines, m), m
	h.fleetMu.Unlock()

	return m, func() ([]proto.ComputerInspectRequest, []computerCallSeen) {
		mu.Lock()
		defer mu.Unlock()
		return append([]proto.ComputerInspectRequest(nil), inspects...), append([]computerCallSeen(nil), calls...)
	}
}

func TestComputerInspectSingleHopAndVisualDelta(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()

	var nextReply func(proto.ComputerInspectRequest) (proto.ComputerResult, error)
	_, seen := inspectFakeMac(t, h, "mac-insp", true, func(req proto.ComputerInspectRequest) (proto.ComputerResult, error) {
		if nextReply != nil {
			return nextReply(req)
		}
		return proto.ComputerResult{
			Output:     json.RawMessage(`{"snapshot_id": "s9", "tree_markdown": "- [1] AXButton (OK)"}`),
			Image:      &proto.Image{Mime: "image/jpeg", Data: "Uk9J", Width: 300, Height: 200},
			DirtyRect:  &proto.ImageRect{X: 10, Y: 20, Width: 300, Height: 200},
			FullWidth:  1920,
			FullHeight: 1080,
			PID:        63,
			WindowID:   2318,
		}, nil
	})
	if err := h.extensions.reg.SetEnabled(ctx, cuaExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, cuaExtensionID, json.RawMessage(`{"machines": ["mac-insp"], "app_approval": false}`), "test"); err != nil {
		t.Fatal(err)
	}

	// 1. Single-hop computer.inspect with diff + zoom_region + DirtyRect annotation.
	res := h.callComputerTool(ctx, "conv-insp-1", "computer_state",
		json.RawMessage(`{"machine": "mac-insp", "app": "Calculator", "query": "OK", "diff": true, "zoom_region": {"x": 10, "y": 20, "width": 300, "height": 200}}`))
	if res.IsError || len(res.Content) != 2 {
		t.Fatalf("inspect dirty_rect failed: %+v", res)
	}
	if !strings.Contains(res.Content[0].Text, "[visual: dirty_rect=(10,20,300,200) full=1920x1080]") {
		t.Fatalf("missing dirty_rect hint: %q", res.Content[0].Text)
	}
	inspects, calls := seen()
	if len(inspects) != 1 || len(calls) != 0 {
		t.Fatalf("expected exactly 1 computer.inspect and 0 computer.call, got inspects=%d calls=%d", len(inspects), len(calls))
	}
	req := inspects[0]
	if req.App != "Calculator" || req.Query != "OK" || !req.Diff || !req.Screenshot || req.ZoomRegion == nil || req.ZoomRegion.Width != 300 {
		t.Fatalf("unexpected inspect request: %+v", req)
	}

	// 2. Unchanged frame: zero image payload + compact [visual: unchanged] line.
	nextReply = func(proto.ComputerInspectRequest) (proto.ComputerResult, error) {
		return proto.ComputerResult{
			Output:     json.RawMessage(`{"snapshot_id": "s9"}`),
			Image:      &proto.Image{Mime: "image/jpeg", Data: "U0hPVUxELU9NSVQ=", Width: 100, Height: 100},
			Unchanged:  true,
			FullWidth:  1920,
			FullHeight: 1080,
		}, nil
	}
	res = h.callComputerTool(ctx, "conv-insp-1", "computer_state", json.RawMessage(`{"machine": "mac-insp", "app": "Calculator", "diff": true}`))
	if res.IsError || len(res.Content) != 1 || !strings.HasSuffix(res.Content[0].Text, "\n[visual: unchanged]") {
		t.Fatalf("unchanged result must omit image and append hint: %+v", res)
	}

	// 3. Ambiguous candidates returned by computer.inspect format identically to ambiguousWindows.
	amb := &proto.ComputerInspectAmbiguous{
		Processes: 2,
		Candidates: []proto.ComputerWindowCandidate{
			{PID: 1, WindowID: 11, App: "Example Browser", Title: "Home", Width: 1920, Height: 960, CurrentSpace: true},
			{PID: 2, WindowID: 22, App: "Example Browser", Title: "Other", Width: 1200, Height: 900, CurrentSpace: true},
		},
	}
	nextReply = func(proto.ComputerInspectRequest) (proto.ComputerResult, error) {
		return proto.ComputerResult{Ambiguous: amb}, nil
	}
	res = h.callComputerTool(ctx, "conv-insp-1", "computer_state", json.RawMessage(`{"machine": "mac-insp", "app": "Example Browser"}`))
	if !res.IsError || !strings.Contains(res.Content[0].Text, `"ambiguous":true`) || !strings.Contains(res.Content[0].Text, `"title":"Home"`) || !strings.Contains(res.Content[0].Text, "computer_state") {
		t.Fatalf("ambiguous inspect result mismatch: %+v", res)
	}

	// 4. Invalid zoom_region is rejected before reaching the node.
	beforeInspects, _ := seen()
	res = h.callComputerTool(ctx, "conv-insp-1", "computer_state", json.RawMessage(`{"machine": "mac-insp", "app": "Calculator", "zoom_region": {"x": -1, "y": 0, "width": 100, "height": 100}}`))
	afterInspects, _ := seen()
	if !res.IsError || !strings.Contains(res.Content[0].Text, "bad zoom_region") || len(afterInspects) != len(beforeInspects) {
		t.Fatalf("invalid zoom_region not rejected cleanly: %+v", res)
	}

	// 5. Fallback on "unknown method": node advertises capability yet answers unknown method -> seamlessly drops to multi-hop.
	nextReply = func(proto.ComputerInspectRequest) (proto.ComputerResult, error) {
		return proto.ComputerResult{}, &rpc.Error{Message: "unknown method computer.inspect"}
	}
	res = h.callComputerTool(ctx, "conv-insp-1", "computer_state", json.RawMessage(`{"machine": "mac-insp", "app": "Calculator"}`))
	if res.IsError || len(res.Content) != 2 || !strings.Contains(res.Content[0].Text, "AXButton (Go)") {
		t.Fatalf("unknown method fallback failed: %+v", res)
	}
	_, calls = seen()
	if len(calls) != 3 || calls[0].Tool != "list_windows" || calls[1].Tool != "run_script" || calls[2].Tool != "get_window_state" {
		t.Fatalf("expected legacy 3-hop fallback sequence, got: %+v", calls)
	}
}

func TestComputerInspectLegacyNodeAndObserveDiff(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()

	_, seen := inspectFakeMac(t, h, "mac-legacy", false, nil)
	if err := h.extensions.reg.SetEnabled(ctx, cuaExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, cuaExtensionID, json.RawMessage(`{"machines": ["mac-legacy"], "app_approval": false}`), "test"); err != nil {
		t.Fatal(err)
	}

	// Legacy node without ComputerInspect capability never receives computer.inspect; uses multi-hop computer.call.
	res := h.callComputerTool(ctx, "conv-leg-1", "computer_state", json.RawMessage(`{"machine": "mac-legacy", "diff": true}`))
	if res.IsError || len(res.Content) != 1 || !strings.Contains(res.Content[0].Text, "[visual: unchanged]") {
		t.Fatalf("legacy full-screen diff fallback failed: %+v", res)
	}
	inspects, calls := seen()
	if len(inspects) != 0 || len(calls) != 2 || calls[0].Tool != "get_accessibility_tree" || calls[1].Tool != "get_desktop_state" || calls[1].Args["__top_diff"] != true {
		t.Fatalf("unexpected legacy calls: inspects=%d calls=%+v", len(inspects), calls)
	}

	// computer_run with observe_diff forwards top-level diff:true and attaches dirty_rect metadata.
	res = h.callComputerTool(ctx, "conv-leg-1", "computer_run",
		json.RawMessage(`{"machine": "mac-legacy", "app": "Notes", "steps": [{"click": {"role": "button", "name": "New"}}], "observe": {}, "observe_diff": true}`))
	if res.IsError || len(res.Content) != 2 || !strings.Contains(res.Content[0].Text, "[visual: dirty_rect=(10,20,200,120) full=1920x1080]") {
		t.Fatalf("observe_diff failed: %+v", res)
	}
	_, calls = seen()
	last := calls[len(calls)-1]
	if last.Tool != "run_steps" || last.Args["__top_diff"] != true {
		t.Fatalf("observe_diff did not forward diff=true: %+v", last)
	}

	// Byte-for-byte compatibility when no visual delta fields are set.
	plain := computerResult(&proto.ComputerResult{
		Output: json.RawMessage(`{"ok":true}`),
		Image:  &proto.Image{Mime: "image/jpeg", Data: "AAAA"},
	})
	if plain.Content[0].Text != `{"ok":true}` || len(plain.Content) != 2 {
		t.Fatalf("plain computerResult changed: %+v", plain)
	}
}
