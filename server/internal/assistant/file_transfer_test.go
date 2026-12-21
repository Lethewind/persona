package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// newFileTransferTest is a manager carrying "mac" (the caller's), "box", and "lab" (legacy trust="work"), all online.
func newFileTransferTest(t *testing.T) *fleetTest {
	t.Helper()
	ft := newFleetTest(t)
	ft.d.add("box", "Box")
	ft.d.add("lab", "Lab").trust = "work"
	ft.f.devices = []Device{{ID: "mac", Name: "Mac", Online: true}, {ID: "box", Name: "Box", Online: true}, {ID: "lab", Name: "Lab", Online: true}}
	ft.f.hello.Assistant.MachineID = "mac"
	return ft
}

func (ft *fleetTest) fileTransfer(machine, session, args string, assistant bool) proto.ToolResult {
	return ft.s.mcpCall(context.Background(), machine, session, fileTransferTool, json.RawMessage(args), assistant)
}

func (ft *fleetTest) transfersAsked() []devices.AgentTransfer {
	ft.d.mu.Lock()
	defer ft.d.mu.Unlock()
	return append([]devices.AgentTransfer(nil), ft.d.transfers...)
}

func TestFileTransferIsListedForAgentsAndTheAssistant(t *testing.T) {
	ft := newFileTransferTest(t)
	for _, assistant := range []bool{false, true} {
		if !toolListed(ft.s.mcpTools(context.Background(), assistant), fileTransferTool) {
			t.Fatalf("file_transfer not listed (assistant %v)", assistant)
		}
	}
	off := false
	ft.f.hello.Agents.FileTransfer.Enabled = &off
	for _, assistant := range []bool{false, true} {
		if toolListed(ft.s.mcpTools(context.Background(), assistant), fileTransferTool) {
			t.Fatalf("file_transfer listed while off (assistant %v)", assistant)
		}
	}
	r := ft.fileTransfer("mac", "agent-1", `{"direction":"send","machine":"box","path":"~/a.txt"}`, false)
	if !r.IsError || !strings.Contains(resultText(r), "switched off") {
		t.Fatalf("disabled call: %+v", r)
	}
	if len(ft.transfersAsked()) != 0 {
		t.Fatalf("disabled call moved files")
	}
}

func TestFileTransferSendsAndFetches(t *testing.T) {
	ft := newFileTransferTest(t)
	out := resultText(ft.fileTransfer("mac", "agent-1", `{"direction":"send","machine":"Box","path":"~/out.pdf","dest":"/tmp/in.pdf","overwrite":true}`, false))
	if !strings.Contains(out, "from Mac:~/out.pdf to Box:/home/me/Downloads/Persona/report.pdf") {
		t.Errorf("send answer: %q", out)
	}
	out = resultText(ft.fileTransfer("mac", "chat-1", `{"direction":"fetch","machine":"box","path":"/var/log/a.log"}`, true))
	if !strings.Contains(out, "from Box:/var/log/a.log to Mac:/home/me/Downloads/Persona/report.pdf") {
		t.Errorf("fetch answer: %q", out)
	}
	got := ft.transfersAsked()
	if len(got) != 2 || got[0].From != "mac" || got[0].To != "box" || !got[0].Overwrite || got[1].From != "box" || got[1].To != "mac" || !got[1].Assistant {
		t.Fatalf("transfers = %+v", got)
	}
	ft.d.transfer = func(t devices.AgentTransfer) (devices.AgentTransferResult, error) {
		return devices.AgentTransferResult{Kind: proto.FilePackDir, Name: "proj", Source: t.Path, ResultPath: "/home/u/proj", Files: 12,
			Bytes: 40 << 10, Size: 9 << 10, Skipped: 2, SkippedNames: []string{".env", "keys/server.pem"}, SHA256: "cd"}, nil
	}
	out = resultText(ft.fileTransfer("mac", "agent-1", `{"direction":"send","machine":"box","path":"~/proj"}`, false))
	for _, want := range []string{"the folder proj (12 files, 40.0 KB)", "Left out 2 entries", ".env, keys/server.pem", "9.0 KB zip with SHA-256 cd"} {
		if !strings.Contains(out, want) {
			t.Errorf("folder answer %q lacks %q", out, want)
		}
	}
}

func TestFileTransferAllowsLegacyWorkAndRefusesInboxTurns(t *testing.T) {
	ft := newFileTransferTest(t)
	if r := ft.fileTransfer("lab", "agent-9", `{"direction":"send","machine":"box","path":"~/a"}`, false); r.IsError {
		t.Fatalf("legacy work send: %q", resultText(r))
	}
	if r := ft.fileTransfer("mac", "agent-1", `{"direction":"fetch","machine":"lab","path":"~/b"}`, false); r.IsError {
		t.Fatalf("legacy work fetch: %q", resultText(r))
	}
	r := ft.s.mcpCallWithOrigin(context.Background(), "mac", "inbox-1", fileTransferTool,
		json.RawMessage(`{"direction":"send","machine":"box","path":"~/a"}`), true, OriginInbox)
	if !r.IsError || !strings.Contains(resultText(r), "Inbox conversations cannot call file_transfer") {
		t.Fatalf("inbox turn: %q", resultText(r))
	}
}

func TestFileTransferLogicalConversationNodeRequest(t *testing.T) {
	ft := newFleetTest(t)
	ft.f.hello.Assistant.MachineID = "mac"
	ft.d.add("peer", "PeerBox")
	ft.d.machines["mac"].name = "Workstation"
	conv := db.LogicalConversation{
		MachineID: "retired-root", SessionID: "logical-chat", Epoch: 2, History: "logical:1",
		Segments: []logwire.Segment{
			placeholderSegment("seg-1", 1, "retired-root", "logical-chat", "", "retired"),
			placeholderSegment("seg-2", 2, "mac", "active-seg", "", "active"),
		},
	}
	st := &logicalRouteMemStore{fleetMem: ft.st, logical: newLogicalHistoryMemStore(conv), routes: map[string]*logicalRouteRecord{}}
	ft.s.setStore(func() Store { return st })
	ft.s.devs = logicalTestDevices(ft.d, ft.s)
	ft.s.originSet(t.Context(), "retired-root", "logical-chat", OriginUser, "", "")
	ft.s.logicalChanged()
	ft.f.devices = []Device{
		{ID: "retired-root", Name: "Workstation", Online: true},
		{ID: "mac", Name: "Workstation", Online: true},
		{ID: "peer", Name: "PeerBox", Online: true},
	}
	nodeCall := func(args string) proto.ToolResult {
		out := privacyRequest(t, ft.s, "mac", "mcp.call", map[string]any{"session_id": "active-seg", "name": fileTransferTool, "assistant": true, "args": json.RawMessage(args)})
		res, ok := out.(proto.ToolResult)
		if !ok {
			t.Fatalf("unexpected result %T", out)
		}
		return res
	}
	if r := nodeCall(`{"direction":"send","machine":"peer","path":"~/a.txt"}`); r.IsError {
		t.Fatalf("logical send: %s", resultText(r))
	}
	if r := nodeCall(`{"direction":"fetch","machine":"peer","path":"~/b.txt"}`); r.IsError {
		t.Fatalf("logical fetch: %s", resultText(r))
	}
	if r := ft.fileTransfer("retired-root", "logical-chat", `{"direction":"send","machine":"peer","path":"~/c.txt"}`, true); r.IsError {
		t.Fatalf("fallback send: %s", resultText(r))
	}
	closedLive := make(chan struct{})
	close(closedLive)
	expiredCtx := context.WithValue(t.Context(), logicalAuthenticatedKey{}, logicalAuthenticated{Machine: "retired-root", Session: "logical-chat", PhysicalMachine: "stale-box", Live: closedLive})
	if r := ft.s.mcpCall(expiredCtx, "retired-root", "logical-chat", fileTransferTool, json.RawMessage(`{"direction":"fetch","machine":"peer","path":"~/d.txt"}`), true); r.IsError {
		t.Fatalf("expired auth fallback: %s", resultText(r))
	}
	ft.d.add("retired-root", "OldRoot")
	ft.f.devices[0] = Device{ID: "retired-root", Name: "OldRoot", Online: true}
	if r := nodeCall(`{"direction":"send","machine":"retired-root","path":"~/e.txt"}`); r.IsError {
		t.Fatalf("live root transfer: %s", resultText(r))
	}
	got := ft.transfersAsked()
	if len(got) != 5 || got[0].From != "mac" || got[0].To != "peer" || got[1].From != "peer" || got[1].To != "mac" ||
		got[2].From != "mac" || got[3].From != "peer" || got[3].To != "mac" || got[4].From != "mac" || got[4].To != "retired-root" {
		t.Fatalf("transfers = %+v", got)
	}
}
