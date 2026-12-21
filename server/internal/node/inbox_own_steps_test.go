//go:build !node_shard || node_session

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// #24923: agy cuts a long tool output short, writes all of it to
// <its data dir>/brain/<conversation>/.system_generated/steps/<N>/output.txt and tells the model to read that file. An
// Inbox conversation's agy runs on <agy data>/persona-inbox-policy/inbox-<id>/gemini/antigravity-cli, where brain is a
// link to the real brain, so the path the model asks for is inside the folder the hard deny closes. The conversation
// reads its own steps and nothing else there.
func TestAgyInboxReadsOwnStepOutputs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture links directories")
	}
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	_, conn := dialBuiltinAgyForInbox(t, n, "builtin-own-steps", nil)
	const (
		conversation = "11111111-2222-4333-8444-555555555555"
		other        = "99999999-8888-4777-8666-555555555555"
		sid          = agyAgent + "-" + conversation
		otherSid     = agyAgent + "-" + other
	)
	cwd := filepath.Join(n.home, ".persona", "assistant")
	agyDir := filepath.Join(n.home, ".gemini", "antigravity-cli")
	policy := filepath.Join(agyDir, "persona-inbox-policy")
	mkdir := func(parts ...string) string {
		t.Helper()
		dir := filepath.Join(parts...)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	write := func(path string) string {
		t.Helper()
		mkdir(filepath.Dir(path))
		if err := os.WriteFile(path, []byte("synthetic"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	link := func(target, path string) string {
		t.Helper()
		mkdir(filepath.Dir(path))
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	mkdir(cwd)
	realBrain := mkdir(agyDir, "brain")
	mkdir(agyDir, "conversations")
	mkdir(agyDir, "persona-supervision", "s1")
	token := write(filepath.Join(agyDir, "antigravity-oauth-token"))
	outside := write(filepath.Join(n.home, "outside.txt"))
	// One policy folder per Inbox conversation, as the companion lays it out.
	policyDir := func(name string) string {
		t.Helper()
		cfg := mkdir(policy, name, "gemini", "antigravity-cli")
		write(filepath.Join(cfg, "settings.json"))
		write(filepath.Join(policy, name, "gemini", "config", "hooks.json"))
		link(realBrain, filepath.Join(cfg, "brain"))
		link(filepath.Join(agyDir, "conversations"), filepath.Join(cfg, "conversations"))
		return cfg
	}
	cfg := policyDir("inbox-start-aaaa1111bbbb2222")
	otherCfg := policyDir("inbox-" + other + "-cccc3333")
	steps := func(cfg, conversation string, rest ...string) string {
		return filepath.Join(append([]string{cfg, "brain", conversation, ".system_generated", "steps"}, rest...)...)
	}
	for _, id := range []string{conversation, other} {
		write(filepath.Join(realBrain, id, ".system_generated", "steps", "2", "output.txt"))
		write(filepath.Join(realBrain, id, ".system_generated", "logs", "transcript.jsonl"))
	}
	// Links inside the conversation's own steps directory that leave it.
	link(outside, filepath.Join(realBrain, conversation, ".system_generated", "steps", "3", "output.txt"))
	link(token, filepath.Join(realBrain, conversation, ".system_generated", "steps", "4", "output.txt"))
	link(filepath.Join(realBrain, other, ".system_generated", "steps"), filepath.Join(realBrain, conversation, ".system_generated", "steps", "5"))
	// A policy folder whose brain link does not lead to the real brain, and one that is not an Inbox conversation's.
	rogueBrain := mkdir(n.home, "rogue-brain")
	write(filepath.Join(rogueBrain, conversation, ".system_generated", "steps", "2", "output.txt"))
	rogueCfg := mkdir(policy, "inbox-rogue-dddd4444", "gemini", "antigravity-cli")
	link(rogueBrain, filepath.Join(rogueCfg, "brain"))
	guestCfg := mkdir(policy, "guest-start-eeee5555", "gemini", "antigravity-cli")
	link(realBrain, filepath.Join(guestCfg, "brain"))

	for _, id := range []string{sid, otherSid} {
		n.state.put(id, sessionState{
			Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeBypass,
			Origin: originInbox, OriginKnown: true, RuntimeAssistant: true,
		})
	}
	n.runtimes.setSessions(conn, []proto.Session{
		{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking, PermissionMode: proto.ModeBypass},
		{SessionID: otherSid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking, PermissionMode: proto.ModeBypass},
	})
	allow := true
	hub.mu.Lock()
	hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &allow} }
	hub.mu.Unlock()

	input := func(v any) json.RawMessage {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	read := func(path string) json.RawMessage { return input(map[string]any{"file_path": path}) }
	ask := func(session, tool string, in json.RawMessage) proto.Resolution {
		t.Helper()
		params, _ := json.Marshal(map[string]any{"interaction": proto.Interaction{
			SessionID: session, Kind: proto.IxPermission, ToolName: tool, ToolInput: in, ToolUseID: newUUID(),
		}})
		resAny, err := n.runtimeAsk(context.Background(), conn, params)
		if err != nil {
			t.Fatalf("runtimeAsk(%s): %v", tool, err)
		}
		res, ok := resAny.(proto.Resolution)
		if !ok {
			t.Fatalf("runtimeAsk(%s) returned %T", tool, resAny)
		}
		return res
	}
	own := steps(cfg, conversation, "2", "output.txt")

	// The hard deny lets these through: each goes on to the hub as any other read does.
	for _, tc := range []struct {
		name, session, tool string
		input               json.RawMessage
	}{
		{"own step output", sid, "Read", read(own)},
		{"own step output by agy's tool name", sid, "read_file", input(map[string]any{"Path": own})},
		{"own step output as a file URI", sid, "Read", read("file://" + own)},
		{"a step not written yet", sid, "Read", read(steps(cfg, conversation, "7", "output.txt"))},
		{"a search inside the own step output", sid, "Grep", input(map[string]any{"pattern": "needle", "path": own})},
		{"the resolved path, never denied", sid, "Read", read(filepath.Join(realBrain, conversation, ".system_generated", "steps", "2", "output.txt"))},
		// The node does not know the folder name the companion picked, which carries a random token; it holds the
		// conversation and the resolved file instead, and this is the same file. The companion, which does know its
		// own folder, refuses this one.
		{"the same file through another conversation's folder", sid, "Read", read(steps(otherCfg, conversation, "2", "output.txt"))},
		{"the other conversation reads its own", otherSid, "Read", read(steps(otherCfg, other, "2", "output.txt"))},
	} {
		t.Run("allowed/"+tc.name, func(t *testing.T) {
			hub.mu.Lock()
			before := len(hub.asked)
			hub.mu.Unlock()
			res := ask(tc.session, tc.tool, tc.input)
			if res.Allow == nil || !*res.Allow {
				t.Fatalf("got %#v, want the hub's allow", res)
			}
			hub.mu.Lock()
			after := len(hub.asked)
			hub.mu.Unlock()
			if after != before+1 {
				t.Fatalf("the hub was asked %d times, want 1", after-before)
			}
		})
	}

	for _, tc := range []struct {
		name, session, tool string
		input               json.RawMessage
	}{
		{"another conversation's steps through the own folder", sid, "Read", read(steps(cfg, other, "2", "output.txt"))},
		{"another conversation's steps through its folder", sid, "Read", read(steps(otherCfg, other, "2", "output.txt"))},
		{"this conversation's steps asked by another", otherSid, "Read", read(own)},
		{"the policy settings.json", sid, "Read", read(filepath.Join(cfg, "settings.json"))},
		{"another folder's settings.json", sid, "Read", read(filepath.Join(otherCfg, "settings.json"))},
		{"the isolated config", sid, "Read", read(filepath.Join(filepath.Dir(cfg), "config", "hooks.json"))},
		{"conversations through the folder", sid, "Read", read(filepath.Join(cfg, "conversations", "x.pb"))},
		{"persona-supervision", sid, "Read", read(filepath.Join(agyDir, "persona-supervision", "s1", "AGENTS.md"))},
		{"the transcript beside steps", sid, "Read", read(filepath.Join(cfg, "brain", conversation, ".system_generated", "logs", "transcript.jsonl"))},
		{"the steps directory itself", sid, "Read", read(steps(cfg, conversation))},
		{"dot-dot out of steps", sid, "Read", read(steps(cfg, conversation) + "/2/../../../../../settings.json")},
		{"dot-dot into another conversation", sid, "Read", read(steps(cfg, conversation) + "/../../../" + other + "/.system_generated/steps/2/output.txt")},
		{"a link in steps to a file outside", sid, "Read", read(steps(cfg, conversation, "3", "output.txt"))},
		{"a link in steps to a credential", sid, "Read", read(steps(cfg, conversation, "4", "output.txt"))},
		{"a link in steps to another conversation", sid, "Read", read(steps(cfg, conversation, "5", "2", "output.txt"))},
		{"a brain link that leaves the real brain", sid, "Read", read(steps(rogueCfg, conversation, "2", "output.txt"))},
		{"a folder that is not an Inbox conversation's", sid, "Read", read(steps(guestCfg, conversation, "2", "output.txt"))},
		{"a write to the own step output", sid, "Write", input(map[string]any{"file_path": own, "content": "x"})},
		{"an edit of the own step output", sid, "Edit", input(map[string]any{"file_path": own, "old_string": "a", "new_string": "b"})},
		{"agy's write tool on the own step output", sid, "write_to_file", input(map[string]any{"TargetFile": own, "CodeContent": "x"})},
		{"a listing of the own steps", sid, "list_dir", input(map[string]any{"path": steps(cfg, conversation)})},
		{"a search rooted above steps", sid, "Grep", input(map[string]any{"pattern": "x", "path": filepath.Join(cfg, "brain")})},
	} {
		t.Run("denied/"+tc.name, func(t *testing.T) {
			res := ask(tc.session, tc.tool, tc.input)
			if res.Allow == nil || *res.Allow || res.Reason != "inbox_secret_deny" {
				t.Fatalf("got %#v, want Allow=false Reason=inbox_secret_deny", res)
			}
		})
	}
}
