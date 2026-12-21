package devices

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only the hub's human-input submission from a device marks a message as the owner's own; a caller's own owner_input
// never survives, and everything else in the params is kept as it was.
func TestOwnerInputParams(t *testing.T) {
	human := &devicewire.Submission{ID: "s1", Kind: "human_input", OriginalText: "merge it"}
	device := &devicewire.Caller{Kind: "device", CredentialID: "d1"}
	for _, c := range []struct {
		name   string
		call   devicewire.NodeCall
		params string
		want   bool
	}{
		{"the owner's app", devicewire.NodeCall{Caller: device, Submission: human}, `{"session_id":"x","text":"merge it"}`, true},
		{"the owner's app, a claim of its own", devicewire.NodeCall{Caller: device, Submission: human}, `{"text":"merge it","owner_input":false}`, true},
		{"the assistant", devicewire.NodeCall{Caller: &devicewire.Caller{Kind: "system"}}, `{"text":"merge it","owner_input":true}`, false},
		{"no caller", devicewire.NodeCall{}, `{"text":"merge it","owner_input":true}`, false},
		{"a device, no submission", devicewire.NodeCall{Caller: device}, `{"text":"merge it"}`, false},
		{"another kind of submission", devicewire.NodeCall{Caller: device, Submission: &devicewire.Submission{ID: "s2", Kind: "relay"}}, `{"text":"merge it"}`, false},
		{"a submission without an id", devicewire.NodeCall{Caller: device, Submission: &devicewire.Submission{Kind: "human_input"}}, `{"text":"merge it"}`, false},
	} {
		out, err := ownerInputParams(c.call, json.RawMessage(c.params))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var fields map[string]any
		if err := json.Unmarshal(out, &fields); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := fields["owner_input"] == true; got != c.want {
			t.Errorf("%s: owner_input = %v in %s", c.name, fields["owner_input"], out)
		}
		if _, there := fields["owner_input"]; there && !c.want {
			t.Errorf("%s: a caller's owner_input survived: %s", c.name, out)
		}
		if fields["text"] != "merge it" {
			t.Errorf("%s: text changed: %s", c.name, out)
		}
	}
	if _, err := ownerInputParams(devicewire.NodeCall{}, json.RawMessage(`[1]`)); err == nil {
		t.Error("params that are not an object were passed on")
	}
}

// A caller cannot claim the owner mark in another letter case either: a node decodes owner_input into a struct field,
// whose match ignores case (#9607). Every variant is dropped, and the mark is written back only for the owner's own
// typed message, once, as owner_input.
func TestOwnerInputParamsDropsEveryCase(t *testing.T) {
	human := devicewire.NodeCall{Caller: &devicewire.Caller{Kind: "device"}, Submission: &devicewire.Submission{ID: "h1", Kind: "human_input"}}
	for _, key := range []string{"owner_input", "OWNER_INPUT", "Owner_Input", "owner_Input"} {
		for name, p := range map[string]devicewire.NodeCall{
			"no caller":                 {},
			"system":                    {Caller: &devicewire.Caller{Kind: "system"}},
			"device, no human input":    {Caller: &devicewire.Caller{Kind: "device"}},
			"the owner's typed message": human,
		} {
			raw, _ := json.Marshal(map[string]any{"session_id": "x", "text": "hi", key: true, "OWNER_input": true})
			out, err := ownerInputParams(p, raw)
			if err != nil {
				t.Fatal(err)
			}
			var asNode struct {
				OwnerInput bool `json:"owner_input"`
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(out, &asNode) != nil || json.Unmarshal(out, &fields) != nil {
				t.Fatalf("%s %s: %s", name, key, out)
			}
			marks := 0
			for k := range fields {
				if strings.EqualFold(k, "owner_input") {
					marks++
				}
			}
			want := name == "the owner's typed message"
			if asNode.OwnerInput != want || (want && (marks != 1 || string(fields["owner_input"]) != "true")) || (!want && marks != 0) {
				t.Errorf("%s with %s: %s", name, key, out)
			}
		}
	}
}

func TestOwnerInputOnControlCalls(t *testing.T) {
	d := newTestDevices(t)
	n := &testNode{info: &proto.NodeInfo{Version: "test", Protocol: nodeproto.Version, Capabilities: nodeproto.Announced}}
	connectedMachine(t, d, "box", n)
	old := &testNode{}
	connectedMachine(t, d, "old", old)
	ctx := context.Background()
	params := json.RawMessage(`{"session_id":"s","OWNER_INPUT":true,"owner_input":true}`)
	stop := devicewire.NodeCall{MachineID: "box", Method: "session.interrupt", Params: params}
	if _, err := d.Call(ctx, stop); err != nil {
		t.Fatal(err)
	}
	stop.Caller = &devicewire.Caller{Kind: "device"}
	stop.Submission = &devicewire.Submission{ID: "submission", Kind: "human_input"}
	if _, err := d.Call(ctx, stop); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"session.send", "session.interrupt", "codex.answer"} {
		if _, err := d.CallNode(ctx, "box", method, params); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.CallNode(devicewire.WithOwnerAnswer(ctx), "box", "codex.answer", params); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{nodeproto.OwnerInterrupt, nodeproto.OwnerCardAnswer} {
		if _, err := d.Call(ctx, devicewire.NodeCall{MachineID: "box", Method: method, Params: params}); err != errReservedOwnerControl {
			t.Errorf("forwarded reserved RPC %s: %v", method, err)
		}
		if _, err := d.CallNode(ctx, "box", method, params); err != errReservedOwnerControl {
			t.Errorf("direct reserved RPC %s: %v", method, err)
		}
	}
	stop.MachineID = "old"
	if _, err := d.Call(ctx, stop); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CallNode(devicewire.WithOwnerAnswer(ctx), "old", "codex.answer", params); err != nil {
		t.Fatal(err)
	}
	if len(old.seen("session.interrupt")) != 1 || len(old.seen("codex.answer")) != 1 ||
		len(old.seen(nodeproto.OwnerInterrupt)) != 0 || len(old.seen(nodeproto.OwnerCardAnswer)) != 0 {
		t.Error("older node did not receive legacy methods")
	}
	var got []string
	n.mu.Lock()
	for _, call := range n.calls {
		if strings.HasPrefix(call, "session.send ") || strings.HasPrefix(call, "session.interrupt ") || strings.HasPrefix(call, "codex.answer ") ||
			strings.HasPrefix(call, nodeproto.OwnerInterrupt+" ") || strings.HasPrefix(call, nodeproto.OwnerCardAnswer+" ") {
			got = append(got, call)
		}
	}
	n.mu.Unlock()
	want := []string{
		`session.interrupt {"session_id":"s"}`,
		`session.owner_interrupt {"session_id":"s"}`,
		`session.send {"session_id":"s"}`,
		`session.interrupt {"session_id":"s"}`,
		`codex.answer {"session_id":"s"}`,
		`codex.owner_answer {"session_id":"s"}`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("node received %q, want %q", got, want)
	}
}

func TestWorkCardOwnerInputRebuiltFromContext(t *testing.T) {
	d := newTestDevices(t)
	n := &testNode{info: &proto.NodeInfo{Version: "test", Protocol: nodeproto.Version, Capabilities: nodeproto.Announced}}
	connectedMachine(t, d, "box", n)
	for _, owner := range []bool{true, false} {
		ctx := context.Background()
		if owner {
			ctx = devicewire.WithOwnerAnswer(ctx)
		}
		_, err := d.CallNode(ctx, "box", "session.send", json.RawMessage(`{"session_id":"s","text":"Blue","client_msg_id":"work-answer:card","owner_input":false,"OWNER_INPUT":true}`))
		if err != nil {
			t.Fatal(err)
		}
	}
	calls := n.seen("session.send ")
	if len(calls) != 2 {
		t.Fatalf("calls: %v", calls)
	}
	for i, call := range calls {
		var p map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(call, "session.send ")), &p); err != nil {
			t.Fatal(err)
		}
		if (p["owner_input"] == true) != (i == 0) || p["OWNER_INPUT"] != nil {
			t.Fatalf("owner=%t: %s", i == 0, call)
		}
	}
}

func TestSanitizeContentTaintParamsAntiSpoofing(t *testing.T) {
	taintObj := `{"source_class":"inbox","origin":"inbox:1","hops":1,"session_scoped":true}`
	cases := []struct {
		name      string
		caller    *devicewire.Caller
		attested  bool
		method    string
		params    string
		wantTaint bool
		wantClear bool
	}{
		{
			name:      "unattested device caller cannot spoof clear_content_taint or case variant",
			caller:    &devicewire.Caller{Kind: devicewire.CallerKindDevice},
			attested:  false,
			method:    "session.send",
			params:    `{"session_id":"s","text":"hi","clear_content_taint":true,"CLEAR_CONTENT_TAINT":true,"CONTENT_TAINT":` + taintObj + `}`,
			wantTaint: false,
			wantClear: false,
		},
		{
			name:      "unattested CallerKindSystem (e.g. roleExtension/roleScoped) stripped of all taint and clear keys",
			caller:    &devicewire.Caller{Kind: devicewire.CallerKindSystem},
			attested:  false,
			method:    "session.send",
			params:    `{"session_id":"s","text":"hi","clear_content_taint":true,"content_taint":` + taintObj + `}`,
			wantTaint: false,
			wantClear: false,
		},
		{
			name:      "anonymous or nil caller stripped of all taint and clear keys",
			caller:    nil,
			attested:  false,
			method:    "session.start",
			params:    `{"cwd":"/tmp","Clear_Content_Taint":true,"content_taint":` + taintObj + `}`,
			wantTaint: false,
			wantClear: false,
		},
		{
			name:      "attested device caller (human sending to Main with carried tainted relay) preserves canonical content_taint",
			caller:    &devicewire.Caller{Kind: devicewire.CallerKindDevice},
			attested:  true,
			method:    "session.send",
			params:    `{"session_id":"main","text":"ok","content_taint":` + taintObj + `,"CONTENT_TAINT":` + taintObj + `,"CLEAR_CONTENT_TAINT":true}`,
			wantTaint: true,
			wantClear: false,
		},
		{
			name:      "attested manager caller preserves canonical clear_content_taint while stripping case variants",
			caller:    &devicewire.Caller{Kind: devicewire.CallerKindSystem},
			attested:  true,
			method:    "session.send",
			params:    `{"session_id":"s","text":"hi","clear_content_taint":true,"Clear_Content_Taint":false}`,
			wantTaint: false,
			wantClear: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := sanitizeContentTaintParams(devicewire.NodeCall{Method: tc.method, Caller: tc.caller, ContentTaintAttested: tc.attested}, json.RawMessage(tc.params))
			if err != nil {
				t.Fatalf("sanitizeContentTaintParams: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(out, &fields); err != nil {
				t.Fatalf("unmarshal %s: %v", out, err)
			}
			for k := range fields {
				if (strings.EqualFold(k, "content_taint") && k != "content_taint") ||
					(strings.EqualFold(k, "clear_content_taint") && k != "clear_content_taint") {
					t.Fatalf("non-canonical case variant %q survived: %s", k, out)
				}
			}
			_, hasTaint := fields["content_taint"]
			_, hasClear := fields["clear_content_taint"]
			if hasTaint != tc.wantTaint || hasClear != tc.wantClear {
				t.Fatalf("got (taint=%v, clear=%v), want (%v, %v) in %s", hasTaint, hasClear, tc.wantTaint, tc.wantClear, out)
			}
		})
	}
}

func TestDevicesCallAttestedDevicePreservesContentTaintAndRejectsUnattestedSystem(t *testing.T) {
	d := newTestDevices(t)
	n := &testNode{info: &proto.NodeInfo{Version: "test", Protocol: nodeproto.Version, Capabilities: nodeproto.Announced}}
	connectedMachine(t, d, "box", n)
	taintObj := `{"source_class":"inbox","origin":"inbox:7","hops":2,"session_scoped":true}`

	// 1. Human owner on paired full-share device sending to Main after assistant.send_params attached content_taint:
	// ContentTaintAttested=true must preserve BOTH owner_input=true and content_taint across devices.Call.
	if _, err := d.Call(t.Context(), devicewire.NodeCall{
		MachineID:            "box",
		Method:               "session.send",
		Caller:               &devicewire.Caller{Kind: devicewire.CallerKindDevice},
		Submission:           &devicewire.Submission{ID: "sub-1", Kind: devicewire.SubmissionKindHumanInput},
		ContentTaintAttested: true,
		Params:               json.RawMessage(`{"session_id":"main","text":"clean owner text","content_taint":` + taintObj + `,"CLEAR_CONTENT_TAINT":true}`),
	}); err != nil {
		t.Fatalf("attested device Call: %v", err)
	}

	// 2. Unattested CallerKindSystem (e.g. roleExtension/roleScoped) cannot inject clear_content_taint or content_taint.
	if _, err := d.Call(t.Context(), devicewire.NodeCall{
		MachineID:            "box",
		Method:               "session.send",
		Caller:               &devicewire.Caller{Kind: devicewire.CallerKindSystem},
		ContentTaintAttested: false,
		Params:               json.RawMessage(`{"session_id":"worker","text":"spoof","clear_content_taint":true,"content_taint":` + taintObj + `}`),
	}); err != nil {
		t.Fatalf("unattested system Call: %v", err)
	}

	calls := n.seen("session.send ")
	if len(calls) != 2 {
		t.Fatalf("expected 2 session.send calls, got %d: %v", len(calls), calls)
	}
	var first, second map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(calls[0], "session.send ")), &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(calls[1], "session.send ")), &second); err != nil {
		t.Fatal(err)
	}
	if first["owner_input"] != true || first["content_taint"] == nil || first["CLEAR_CONTENT_TAINT"] != nil {
		t.Fatalf("attested device send must keep owner_input=true and content_taint while stripping case-variant clear: %s", calls[0])
	}
	if second["clear_content_taint"] != nil || second["content_taint"] != nil {
		t.Fatalf("unattested CallerKindSystem must not inject clear_content_taint or content_taint: %s", calls[1])
	}
}
