//go:build !node_shard || node_codex

package node

import (
	"bufio"
	"context"
	"encoding/json"
	"maps"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

func TestCodexWriteBoundaryNativeTrust(t *testing.T) {
	for _, tc := range []struct {
		name, trust string
		mode        proto.AssistantWriteMode
		wantError   bool
	}{
		{"default off", "", proto.AssistantWriteOff, false}, {"missing", "", proto.AssistantWriteEnforce, true},
		{"untrusted", "untrusted", proto.AssistantWriteEnforce, true}, {"untrusted digest", "changed", proto.AssistantWriteEnforce, true},
		{"user config at startup", "user-start", proto.AssistantWriteEnforce, true}, {"user config in thread", "user-thread", proto.AssistantWriteEnforce, true},
		{"conflicting input rewriter", "overlap", proto.AssistantWriteEnforce, true}, {"trusted", "trusted", proto.AssistantWriteEnforce, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _, cwd, _ := newMainWriteBoundaryNode(t, tc.mode)
			p, c, f := newFakeCodex(t, n, cwd)
			p.model.IsMain = true
			hook := map[string]any{"key": "here", "eventName": "preToolUse", "matcher": codexBoundaryMatcher, "handlerType": "command", "command": n.codexBoundaryCommand(c.key), "currentHash": "sha256:sample", "enabled": true, "timeoutSec": nodeclient.CodexBoundaryTimeoutSeconds, "source": "sessionFlags"}
			f.onCall = func(method string, raw json.RawMessage) (any, *codexError, bool) {
				switch method {
				case "hooks/list":
					if tc.trust == "" {
						return map[string]any{}, nil, true
					}
					meta := maps.Clone(hook)
					meta["trustStatus"] = "untrusted"
					if strings.Contains(string(raw), "threadId") {
						meta["trustStatus"] = tc.trust
						if tc.trust == "user-thread" {
							meta["source"], meta["trustStatus"] = "user", "trusted"
						} else if tc.trust == "changed" {
							meta["trustStatus"], meta["currentHash"] = "trusted", "sha256:changed"
						}
					} else if tc.trust == "user-start" {
						meta["source"] = "user"
					}
					addition := map[string]any{"command": "observer", "enabled": true, "eventName": "preToolUse", "matcher": "", "async": true, "trustStatus": "trusted"}
					if tc.trust == "overlap" {
						meta["trustStatus"] = "trusted"
						addition = map[string]any{"command": "other", "enabled": true, "eventName": "preToolUse", "matcher": "^(Bash|Write)$", "trustStatus": "trusted"}
					}
					return map[string]any{"data": []any{map[string]any{"hooks": []any{meta, addition}}}}, nil, true
				case "thread/start":
					return map[string]any{"thread": map[string]any{"id": testThread}, "approvalPolicy": "on-request"}, nil, true
				}
				return nil, nil, false
			}
			if err := c.start(t.Context(), testThread, cwd, false, codexThreadOptions{compactLimit: 400000}); (err != nil) != tc.wantError {
				t.Fatalf("start: %v", err)
			}
			calls, threads := f.sent("hooks/list"), f.sent("thread/start")
			switch tc.mode {
			case proto.AssistantWriteOff:
				if len(calls) != 0 || len(threads) != 1 || strings.Contains(string(threads[0].Params), "hooks.state") {
					t.Fatalf("off attached a guard: %v %v", calls, threads)
				}
			case proto.AssistantWriteEnforce:
				if tc.trust == "trusted" && (len(calls) != 2 || len(threads) != 1 || !strings.Contains(string(threads[0].Params), `"model_auto_compact_token_limit":400000`) || !strings.Contains(string(threads[0].Params), `"mcp_servers.persona.command"`) || !strings.Contains(string(threads[0].Params), `"hooks.state":{"here":{"trusted_hash":"sha256:sample"}}`)) {
					t.Fatalf("trusted wrong startup traffic: %#v %#v", calls, threads)
				}
				if (tc.trust == "" || tc.trust == "user-start") && len(threads) != 0 {
					t.Fatal("started a thread without the write hook")
				}
			}
		})
	}
}

func TestCodexWriteBoundaryPreToolSocket(t *testing.T) {
	n, fh, cwd, repo := newMainWriteBoundaryNode(t, proto.AssistantWriteEnforce)
	p, c, f := newFakeCodex(t, n, cwd)
	p.id, p.model.IsMain, c.threadID, c.turnID = testThread, true, testThread, "active-turn"
	n.mu.Lock()
	n.processes.Register("", c.key, p)
	n.mu.Unlock()
	call := func(thread, tool, use, command string) nodeclient.CodexBoundaryReply {
		t.Helper()
		body, err := json.Marshal(codexBoundaryInput{Session: thread, Turn: "active-turn", Cwd: cwd, Tool: tool, ToolUse: use, Input: json.RawMessage(encodeCodexHookCommand(t, command))})
		if err != nil {
			t.Fatal(err)
		}
		peer, client := net.Pipe()
		defer client.Close()
		go n.serveHookConn(t.Context(), peer, nil)
		if err := json.NewEncoder(client).Encode(nodeclient.Request{Kind: nodeclient.CodexBoundaryKind, SessionID: c.key, Input: body}); err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(client).ReadBytes('\n')
		var reply nodeclient.CodexBoundaryReply
		if err != nil || json.Unmarshal(line, &reply) != nil {
			t.Fatalf("read/decode reply: %v / %s", err, line)
		}
		return reply
	}
	edit := func(path string) string {
		return "*** Begin Patch\n*** Add File: " + path + "\n+content\n*** End Patch"
	}
	outside := filepath.Join(repo, "source.cc")
	if got := call(testThread, "apply_patch", "apply_patch", edit(outside)); !got.Known() || got.Allowed() || !strings.Contains(got.Reason(), "task_plan") {
		t.Errorf("apply_patch enforce reply: %+v", got)
	}
	if got := call(testThread, "Bash", "Bash-unconfined", "git clone https://example.com/repo"); !got.Known() || got.Allowed() || !strings.Contains(got.Reason(), "task_plan") || len(fh.interactions()) != 0 {
		t.Fatalf("unconfined Bash enforce reply: %+v cards=%v", got, fh.interactions())
	}
	defer ossandbox.SetSupportedForTest(func() bool { return true })()
	extraA, extraB := t.TempDir(), t.TempDir()
	p.writeLaunchPolicy = proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true, WritableRoots: []string{extraA, extraB}}
	setWB := func(m proto.AssistantWriteMode, sb bool, roots ...string) {
		n.editPolicy(func(c *proto.AssistantLark) {
			c.WriteBoundary = proto.AssistantWriteBoundary{Mode: m, OSSandbox: sb, WritableRoots: roots}
		})
	}
	setWB(proto.AssistantWriteEnforce, true, extraA, extraB)
	if got := call(testThread, "Bash", "Bash-confined", "git status"); !got.Known() || !got.Allowed() {
		t.Fatalf("OS-confined Bash was blocked: %+v", got)
	}
	setWB(proto.AssistantWriteEnforce, true, extraA)
	if got := call(testThread, "Bash", "Bash-stale-roots", "git status"); !got.Known() || got.Allowed() || !strings.Contains(got.Reason(), "task_plan") {
		t.Fatalf("tightened roots did not block stale Codex sandbox: %+v", got)
	}
	setWB(proto.AssistantWriteConfirm, true, extraA)
	if d := n.fileBoundaryDecision(context.WithValue(t.Context(), codexApprovalOwner{}, c), testThread, cwd, "Bash", []byte(`{"command":"git status"}`), nil); d.Action() != writeboundary.Confirm {
		t.Fatalf("tightened confirm roots: %+v", d)
	}
	p.writeLaunchPolicy.WritableRoots = []string{extraA}
	setWB(proto.AssistantWriteEnforce, true, extraA)
	if got := call(testThread, "Bash", "Bash-fresh-roots", "git status"); !got.Known() || !got.Allowed() {
		t.Fatalf("fresh tightened Codex sandbox blocked Bash: %+v", got)
	}
	p.writeLaunchPolicy.OSSandbox, p.writeLaunchPolicy.WritableRoots = false, nil
	setWB(proto.AssistantWriteEnforce, false)
	if got, other := call(testThread, "apply_patch", "notes", edit("memory/notes.md")), call("another-thread", "Bash", "foreign", "git status"); !got.Known() || !got.Allowed() || !other.Known() || other.Allowed() {
		t.Fatalf("notes or foreign hook failed: %+v / %+v", got, other)
	}
	setWB(proto.AssistantWriteConfirm, false)
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: proto.Bool(true)} }
	fh.mu.Unlock()
	if got := call(testThread, "apply_patch", "confirm-edit", edit(outside)); !got.Known() || !got.Allowed() {
		t.Fatalf("phone confirmation did not allow file write: %+v", got)
	}
	c.mu.Lock()
	c.files["confirm-edit"] = []string{outside}
	c.mu.Unlock()
	if reply, cards := f.request(6, "item/fileChange/requestApproval", map[string]any{"threadId": testThread, "turnId": "active-turn", "itemId": "confirm-edit", "cwd": cwd}), fh.interactions(); reply["decision"] != "accept" || len(cards) != 1 || len(cards[0].AlwaysKeys) != 0 {
		t.Fatalf("confirmed file write continuation: %v / %+v", reply, cards)
	}
	setWB(proto.AssistantWriteOff, false)
	if got := call(testThread, "apply_patch", "after-rollback", edit(outside)); !got.Known() || !got.Allowed() {
		t.Fatalf("old hook did not pass through after rollback: %+v", got)
	}
}

func encodeCodexHookCommand(t *testing.T, command string) string {
	raw, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
