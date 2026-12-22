//go:build !node_shard || node_codex

package node

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

// codexBoundaryTestCall sends one Codex write hook call for the process with key over the node socket, as
// nodeclient.RunCodexBoundary does, and returns the node's reply.
func codexBoundaryTestCall(t *testing.T, n *Node, key, cwd, thread, turn, tool, use, command string) nodeclient.CodexBoundaryReply {
	t.Helper()
	body, err := json.Marshal(codexBoundaryInput{
		Session: thread, Turn: turn, Cwd: cwd, Tool: tool, ToolUse: use,
		Input: json.RawMessage(encodeCodexHookCommand(t, command)),
	})
	if err != nil {
		t.Fatal(err)
	}
	peer, client := net.Pipe()
	defer client.Close()
	go n.serveHookConn(t.Context(), peer, nil)
	if err := json.NewEncoder(client).Encode(nodeclient.Request{Kind: nodeclient.CodexBoundaryKind, SessionID: key, Input: body}); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(client).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var reply nodeclient.CodexBoundaryReply
	if err := json.Unmarshal(line, &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

// A Codex main conversation started with the write boundary stays checked while the node has no policy to go by: its
// writes are refused as unverifiable and its reads still run, and an approval Codex asks for afterwards is checked the
// same way. A process started without the boundary, and a policy fetched with it off, let writes through as before.
func TestCodexWriteBoundaryWithoutAPolicy(t *testing.T) {
	n, fh, cwd, repo := newMainWriteBoundaryNode(t, proto.AssistantWriteEnforce)
	p, c, f := newFakeCodex(t, n, cwd)
	p.id, p.model.IsMain = testThread, true
	p.writeLaunchPolicy = proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	c.threadID, c.turnID = testThread, "active-turn"
	n.mu.Lock()
	n.processes.Register("", c.key, p)
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary = proto.AssistantWriteBoundary{} })
	n.setPolicy(n.policyConfig(), time.Time{}) // nothing fetched yet
	n.mu.Unlock()
	fh.mu.Lock()
	fh.larkErr = errors.New("the manager cannot answer now")
	fh.mu.Unlock()
	call := func(tool, use, command string) nodeclient.CodexBoundaryReply {
		t.Helper()
		return codexBoundaryTestCall(t, n, c.key, cwd, testThread, "active-turn", tool, use, command)
	}
	outside := filepath.Join(repo, "source.cc")
	patch := "*** Begin Patch\n*** Add File: " + outside + "\n+content\n*** End Patch"
	for _, tc := range []struct{ tool, input string }{
		{"Bash", "git clone https://example.com/repo"},
		{"apply_patch", patch},
	} {
		if got := call(tc.tool, "w-"+tc.tool, tc.input); !got.Known() || got.Allowed() || got.Reason() != unknownPolicyReason(context.Background()) {
			t.Errorf("%s without a policy: %+v, want refused as unverifiable", tc.tool, got)
		}
	}
	c.mu.Lock()
	c.files["approval-edit"] = []string{outside}
	c.mu.Unlock()
	if reply := f.request(7, "item/fileChange/requestApproval", map[string]any{
		"threadId": testThread, "turnId": "active-turn", "itemId": "approval-edit", "cwd": cwd,
	}); reply["decision"] != "decline" {
		t.Fatalf("a file change approval without a policy: %v, want decline", reply)
	}

	asked := len(fh.interactions())
	reply := f.request(8, "item/permissions/requestApproval", map[string]any{
		"threadId": testThread, "turnId": "active-turn", "itemId": "approval-permissions", "cwd": cwd,
		"permissions": map[string]any{"fileSystem": map[string]any{"write": []string{repo}}},
	})
	if granted, _ := reply["permissions"].(map[string]any); len(granted) != 0 || len(fh.interactions()) != asked {
		t.Fatalf("a permission request without a policy: %v (cards %d → %d), want refused unasked", reply, asked, len(fh.interactions()))
	}

	p.writeLaunchPolicy = proto.AssistantWriteBoundary{} // started without the boundary: as before
	if got := call("Bash", "unprotected", "git clone https://example.com/repo"); !got.Known() || !got.Allowed() {
		t.Fatalf("a process started without the boundary was checked: %+v", got)
	}
	p.writeLaunchPolicy = proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	n.setPolicy(n.policyConfig(), time.Now()) // a policy fetched with the boundary off
	if got := call("Bash", "off", "git clone https://example.com/repo"); !got.Known() || !got.Allowed() {
		t.Fatalf("a fetched policy with the boundary off still refused: %+v", got)
	}
}

// A Codex process started with the write boundary is checked as the main conversation when the node's state does not
// mark it main (a node that adopted it after a reconnect): a read-only command runs, a write outside is refused. Before,
// every call of such a process was refused, reads included.
func TestCodexWriteBoundaryWithoutTheMainMark(t *testing.T) {
	n, _, cwd, repo := newMainWriteBoundaryNode(t, proto.AssistantWriteEnforce)
	p, c, _ := newFakeCodex(t, n, cwd)
	p.id, p.model.IsMain = testThread, true
	p.writeLaunchPolicy = proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	c.threadID, c.turnID = testThread, "active-turn"
	st, _ := n.state.get(testThread)
	st.IsMain = false
	n.state.put(testThread, st)
	n.mu.Lock()
	n.processes.Register("", c.key, p)
	n.mu.Unlock()
	if got := codexBoundaryTestCall(t, n, c.key, cwd, testThread, "active-turn", "Bash", "unconfined", "git status"); !got.Known() || got.Allowed() {
		t.Fatalf("unconfined Bash went through: %+v", got)
	}
	defer ossandbox.SetSupportedForTest(func() bool { return true })()
	p.writeLaunchPolicy.OSSandbox = true
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.OSSandbox = true })
	if got := codexBoundaryTestCall(t, n, c.key, cwd, testThread, "active-turn", "Bash", "confined", "git status"); !got.Known() || !got.Allowed() {
		t.Fatalf("OS-confined Bash was blocked: %+v", got)
	}
	patch := "*** Begin Patch\n*** Add File: " + filepath.Join(repo, "a.cc") + "\n+content\n*** End Patch"
	if got := codexBoundaryTestCall(t, n, c.key, cwd, testThread, "active-turn", "apply_patch", "write", patch); !got.Known() || got.Allowed() {
		t.Fatalf("a file write outside went through: %+v", got)
	}
}

// A Codex thread of a process started with the write boundary still loads and trusts its write hook while the node has
// no policy to go by, so the hook keeps running for it.
func TestCodexWriteBoundaryHookTrustedWithoutAPolicy(t *testing.T) {
	n, fh, cwd, _ := newMainWriteBoundaryNode(t, proto.AssistantWriteEnforce)
	p, c, f := newFakeCodex(t, n, cwd)
	p.model.IsMain = true
	p.writeLaunchPolicy = proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	n.mu.Lock()
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary = proto.AssistantWriteBoundary{} })
	n.setPolicy(n.policyConfig(), time.Time{})
	n.mu.Unlock()
	fh.mu.Lock()
	fh.larkErr = errors.New("the manager cannot answer now")
	fh.mu.Unlock()
	hook := map[string]any{"key": "here", "eventName": "preToolUse", "matcher": codexBoundaryMatcher,
		"handlerType": "command", "command": n.codexBoundaryCommand(c.key), "currentHash": "sha256:sample",
		"enabled": true, "timeoutSec": nodeclient.CodexBoundaryTimeoutSeconds, "source": "sessionFlags", "trustStatus": "trusted"}
	f.onCall = func(method string, raw json.RawMessage) (any, *codexError, bool) {
		switch method {
		case "hooks/list":
			return map[string]any{"data": []any{map[string]any{"hooks": []any{hook}}}}, nil, true
		case "thread/start":
			return map[string]any{"thread": map[string]any{"id": testThread}, "approvalPolicy": "on-request"}, nil, true
		}
		return nil, nil, false
	}
	if err := c.start(t.Context(), testThread, cwd, false); err != nil {
		t.Fatalf("start: %v", err)
	}
	threads := f.sent("thread/start")
	if len(threads) != 1 || !strings.Contains(string(threads[0].Params), `"hooks.state":{"here":{"trusted_hash":"sha256:sample"}}`) ||
		!strings.Contains(string(threads[0].Params), `"approvalPolicy":"on-request"`) {
		t.Fatalf("thread started without trusting the write hook: %+v", threads)
	}
}

// While the node has no policy to go by, a Codex process started under the OS sandbox keeps the directories it was
// started with for its turns, rather than having every turn refused (reads go on; its hook refuses writes). One
// started without the OS sandbox gets none, as before.
func TestCodexBoundaryRootsWithoutAPolicy(t *testing.T) {
	n, fh, cwd, _ := newMainWriteBoundaryNode(t, proto.AssistantWriteEnforce)
	n.mu.Lock()
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary = proto.AssistantWriteBoundary{} })
	n.setPolicy(n.policyConfig(), time.Time{})
	n.mu.Unlock()
	fh.mu.Lock()
	fh.larkErr = errors.New("the manager cannot answer now")
	fh.mu.Unlock()
	confined := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true}
	roots, err := n.codexBoundaryRoots(t.Context(), true, cwd, confined)
	if err != nil || len(roots) == 0 {
		t.Fatalf("roots of a confined process without a policy: %v, %v; want its launch directories", roots, err)
	}
	if roots, err := n.codexBoundaryRoots(t.Context(), true, cwd, proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}); err != nil || roots != nil {
		t.Fatalf("roots of an unconfined process without a policy: %v, %v; want none", roots, err)
	}
}

// An approval the hook remembered stands only under the policy it was decided under, at that generation: a policy
// changed and changed back meanwhile has the approval Codex asks for checked afresh.
func TestCodexBoundaryApprovalStaysWithItsPolicyGeneration(t *testing.T) {
	c := &codexConn{}
	enforce := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	c.rememberBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 1)
	if c.takeBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 2) {
		t.Fatal("an approval outlived a change of the policy")
	}
	c.rememberBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 1)
	if c.takeBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, proto.AssistantWriteBoundary{Mode: proto.AssistantWriteConfirm}, 1) {
		t.Fatal("an approval stood under another policy")
	}
	c.rememberBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 1)
	if !c.takeBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 1) {
		t.Fatal("an approval under the same policy and generation was not taken")
	}
}
