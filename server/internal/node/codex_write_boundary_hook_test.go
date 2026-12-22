//go:build !node_shard || node_codex

package node

import (
	"bufio"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

func TestCodexWriteBoundaryNativeTrust(t *testing.T) {
	for _, tc := range []struct {
		name, trust string
		mode        proto.AssistantWriteMode
		wantError   bool
	}{
		{"default off", "", proto.AssistantWriteOff, false},
		{"missing", "", proto.AssistantWriteEnforce, true},
		{"untrusted", "untrusted", proto.AssistantWriteEnforce, true},
		{"untrusted digest", "changed", proto.AssistantWriteEnforce, true},
		{"user config at startup", "user-start", proto.AssistantWriteEnforce, true},
		{"user config in thread", "user-thread", proto.AssistantWriteEnforce, true},
		{"conflicting input rewriter", "overlap", proto.AssistantWriteEnforce, true},
		{"trusted", "trusted", proto.AssistantWriteEnforce, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _, cwd, _ := newMainWriteBoundaryNode(t, tc.mode)
			p, c, f := newFakeCodex(t, n, cwd)
			p.model.IsMain = true
			hook := map[string]any{"key": "here", "eventName": "preToolUse", "matcher": codexBoundaryMatcher,
				"handlerType": "command", "command": n.codexBoundaryCommand(c.key), "currentHash": "sha256:sample",
				"enabled": true, "timeoutSec": nodeclient.CodexBoundaryTimeoutSeconds, "source": "sessionFlags"}
			f.onCall = func(method string, raw json.RawMessage) (any, *codexError, bool) {
				switch method {
				case "hooks/list":
					if tc.trust == "" {
						return map[string]any{}, nil, true
					}
					meta := map[string]any{}
					for name, value := range hook {
						meta[name] = value
					}
					meta["trustStatus"] = "untrusted"
					if strings.Contains(string(raw), "threadId") {
						meta["trustStatus"] = tc.trust
						if tc.trust == "user-thread" {
							meta["source"], meta["trustStatus"] = "user", "trusted"
						}
						if tc.trust == "changed" {
							meta["trustStatus"], meta["currentHash"] = "trusted", "sha256:changed"
						}
					} else if tc.trust == "user-start" {
						meta["source"] = "user"
					}
					var additions []any
					if tc.trust == "overlap" {
						meta["trustStatus"] = "trusted"
						additions = append(additions, map[string]any{"command": "other", "enabled": true, "eventName": "preToolUse",
							"matcher": "^(Bash|Write)$", "trustStatus": "trusted"})
					} else {
						additions = append(additions, map[string]any{"command": "observer", "enabled": true, "eventName": "preToolUse",
							"matcher": "", "async": true, "trustStatus": "trusted"})
					}
					return map[string]any{"data": []any{map[string]any{"hooks": append([]any{meta}, additions...)}}}, nil, true
				case "thread/start":
					return map[string]any{"thread": map[string]any{"id": testThread}, "approvalPolicy": "on-request"}, nil, true
				}
				return nil, nil, false
			}
			err := c.start(t.Context(), testThread, cwd, false, codexThreadOptions{compactLimit: 400000})
			if (err != nil) != tc.wantError {
				t.Fatalf("start: %v", err)
			}
			calls := f.sent("hooks/list")
			threads := f.sent("thread/start")
			switch tc.mode {
			case proto.AssistantWriteOff:
				if len(calls) != 0 || len(threads) != 1 || strings.Contains(string(threads[0].Params), "hooks.state") {
					t.Fatalf("off attached a guard: %v %v", calls, threads)
				}
			case proto.AssistantWriteEnforce:
				if tc.trust == "trusted" && (len(calls) != 2 || len(threads) != 1 ||
					!strings.Contains(string(threads[0].Params), `"model_auto_compact_token_limit":400000`) ||
					!strings.Contains(string(threads[0].Params), `"mcp_servers.persona.command"`) ||
					!strings.Contains(string(threads[0].Params), `"hooks.state":{"here":{"trusted_hash":"sha256:sample"}}`)) {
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
	p.id, p.model.IsMain = testThread, true
	c.threadID, c.turnID = testThread, "active-turn"
	n.mu.Lock()
	n.processes.Register("", c.key, p)
	n.mu.Unlock()
	call := func(thread, tool, use, command string) nodeclient.CodexBoundaryReply {
		t.Helper()
		body, err := json.Marshal(codexBoundaryInput{
			Session: thread, Turn: "active-turn", Cwd: cwd, Tool: tool, ToolUse: use,
			Input: json.RawMessage(encodeCodexHookCommand(t, command)),
		})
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
		if err != nil {
			t.Fatal(err)
		}
		var reply nodeclient.CodexBoundaryReply
		if err := json.Unmarshal(line, &reply); err != nil {
			t.Fatal(err)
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
	if got := call(testThread, "Bash", "Bash-unconfined", "git clone https://example.com/repo"); !got.Known() || got.Allowed() || !strings.Contains(got.Reason(), "task_plan") {
		t.Errorf("unconfined Bash enforce reply: %+v", got)
	}
	if got := fh.interactions(); len(got) != 0 {
		t.Fatalf("enforce issued a card: %v", got)
	}
	defer ossandbox.SetSupportedForTest(func() bool { return true })()
	p.writeLaunchPolicy = proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true}
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.OSSandbox = true })
	if got := call(testThread, "Bash", "Bash-confined", "git status"); !got.Known() || !got.Allowed() {
		t.Fatalf("OS-confined Bash was blocked: %+v", got)
	}
	p.writeLaunchPolicy.OSSandbox = false
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.OSSandbox = false })
	if got := call(testThread, "apply_patch", "notes", edit("memory/notes.md")); !got.Known() || !got.Allowed() {
		t.Fatalf("notes were blocked: %+v", got)
	}
	if got := call("another-thread", "Bash", "foreign", "git status"); !got.Known() || got.Allowed() {
		t.Fatalf("another thread used the main write hook: %+v", got)
	}
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteConfirm })
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: proto.Bool(true)} }
	fh.mu.Unlock()
	if got := call(testThread, "apply_patch", "confirm-edit", edit(outside)); !got.Known() || !got.Allowed() {
		t.Fatalf("phone confirmation did not allow file write: %+v", got)
	}
	c.mu.Lock()
	c.files["confirm-edit"] = []string{outside}
	c.mu.Unlock()
	if reply := f.request(6, "item/fileChange/requestApproval", map[string]any{
		"threadId": testThread, "turnId": "active-turn", "itemId": "confirm-edit", "cwd": cwd,
	}); reply["decision"] != "accept" {
		t.Fatalf("continuing the confirmed file write: %v", reply)
	}
	if cards := fh.interactions(); len(cards) != 1 || len(cards[0].AlwaysKeys) != 0 {
		t.Fatalf("wanted one one-time card for original file request: %+v", cards)
	}
	n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteOff })
	if got := call(testThread, "apply_patch", "after-rollback", edit(outside)); !got.Known() || !got.Allowed() {
		t.Fatalf("old hook did not pass through after rollback: %+v", got)
	}
}

func encodeCodexHookCommand(t *testing.T, command string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
