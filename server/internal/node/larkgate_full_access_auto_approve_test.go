//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// #25228: an owner's local Full access Assistant conversation never asks, while refusals stay refusals and every
// other kind of conversation keeps its cards. The reconciled red line: an owner-identity message send still asks
// per use even in Full access; only the documented --as bot shortcut and non-message writes stay auto-approved.

func TestFullAccessAutoApproveLetsCardsThrough(t *testing.T) {
	needsLarkGate(t)
	cases := []struct {
		name      string
		cmd       string
		authProxy bool
		hardSend  bool // owner-identity outward message: stays a per-use card in Full access
	}{
		{"send_message_as_user", `ol POST /conversations/c1/messages '{"text":"hi"}'`, false, true},
		{"proxied_send_message", `ol POST /conversations/c1/messages '{"text":"hi"}'`, true, true},
		{"lark_cli_send", `lark-cli im +messages-send --chat-id oc_1 --text hi`, false, true},
		{"lark_cli_bot_send", `lark-cli im +messages-send --as bot --chat-id oc_1 --text hi`, false, false},
		// A trailing common bool flag the module's small bool set does not list must not erase the bot identity.
		{"lark_cli_bot_send_trailing_json", `lark-cli im +messages-send --as bot --chat-id oc_1 --text hi --json`, false, false},
		{"script_naming_cli", "cat <<'EOF' > /tmp/s.sh\nlark-cli im +messages-send --text hi\nEOF\nbash /tmp/s.sh", false, false},
		{"variable_command", `$ADMIN POST /api/items /tmp/item.json | jq .`, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The same command asks in default mode: Full access is what lets non-send calls through.
			n, fh, _, work := newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeDefault, tc.authProxy)
			if res := autoApproveCheck(t, n, work, tc.cmd); len(fh.interactions()) != 1 {
				t.Fatalf("default mode: decision=%q reason=%q cards=%d, want 1 card", res.decision, res.reason, len(fh.interactions()))
			}
			n, fh, _, work = newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, tc.authProxy)
			res := autoApproveCheck(t, n, work, tc.cmd)
			if tc.hardSend {
				if len(fh.interactions()) != 1 || res.decision == "allow" {
					t.Fatalf("full access hard send: decision=%q reason=%q cards=%d, want one denied card", res.decision, res.reason, len(fh.interactions()))
				}
				for _, card := range fh.interactions() {
					if len(card.FamilyKeys) != 0 || len(card.AlwaysKeys) != 0 {
						t.Fatalf("hard send card must not offer Always/family: always=%v family=%v", card.AlwaysKeys, card.FamilyKeys)
					}
				}
				return
			}
			if len(fh.interactions()) != 0 || res.decision != "allow" {
				t.Fatalf("full access: decision=%q reason=%q cards=%d, want allow without card", res.decision, res.reason, len(fh.interactions()))
			}
		})
	}
}

func TestFullAccessUnknownSendSuffixWithWriteRiskStillConfirms(t *testing.T) {
	needsLarkGate(t)
	// A send-like shortcut the exact action table does not name can still be labeled Risk: write by the CLI.
	// The broad send-suffix boundary must keep it on the per-use card even though risk=write is bypass-safe.
	n, fh, _, work := newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, false)
	n.mu.Lock()
	n.larkRisks["\x00im +invented-send"] = "write"
	n.mu.Unlock()
	res := autoApproveCheck(t, n, work, `lark-cli im +invented-send --text hello`)
	if len(fh.interactions()) != 1 || res.decision == "allow" {
		t.Fatalf("send-like write-risk shortcut: decision=%q cards=%d, want one confirmed card", res.decision, len(fh.interactions()))
	}
}

func TestFullAccessAutoApproveKeepsRefusals(t *testing.T) {
	needsLarkGate(t)
	deny := proto.LarkRule{Method: "DELETE", Path: "/messages/*", Action: "deny"}
	n, fh, _, work := newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, false, deny)
	if res := autoApproveCheck(t, n, work, `ol DELETE /messages/m1`); res.decision != "deny" || len(fh.interactions()) != 0 {
		t.Fatalf("deny rule: decision=%q cards=%d, want deny", res.decision, len(fh.interactions()))
	}
	n, fh, _, work = newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, true)
	loop := `for c in c1 c2; do ol POST /conversations/$c/messages '{"text":"hi"}'; done`
	if res := autoApproveCheck(t, n, work, loop); res.decision != "deny" || len(fh.interactions()) != 0 {
		t.Fatalf("proxied write in a loop: decision=%q cards=%d, want deny", res.decision, len(fh.interactions()))
	}
}

func TestFullAccessAutoApproveOnlyInLocalFullAccess(t *testing.T) {
	needsLarkGate(t)
	const cmd = `ol POST /conversations/c1/messages '{"text":"hi"}'`
	wantCard := func(t *testing.T, what string, n *Node, fh *fakeHub, cwd string) {
		t.Helper()
		if res := autoApproveCheck(t, n, cwd, cmd); res.decision == "allow" || (res.decision != "deny" && len(fh.interactions()) != 1) {
			t.Fatalf("%s: decision=%q cards=%d, want a card or a refusal", what, res.decision, len(fh.interactions()))
		}
	}

	n, fh, _, work := newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeDefault, false)
	wantCard(t, "default mode", n, fh, work)

	n, fh, home, _ := newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, false)
	space := filepath.Join(home, ".persona", "health")
	if err := os.MkdirAll(space, 0o700); err != nil {
		t.Fatal(err)
	}
	wantCard(t, "space", n, fh, space)

	n, fh, _, work = newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, false)
	n.gates().markRemote(testThread)
	wantCard(t, "remote runtime", n, fh, work)

	n, fh, _, work = newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, false)
	st, _ := n.state.get(testThread)
	st.Guest = []string{"kb_search"}
	n.state.put(testThread, st)
	wantCard(t, "guest", n, fh, work)

	n, fh, _, work = newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, false)
	n.processes.Session(testThread).origin = originInbox
	wantCard(t, "inbox", n, fh, work)
}

func TestFullAccessSpaceReadHook(t *testing.T) {
	needsLarkGate(t)
	for _, optIn := range []bool{false, true} {
		name := "full_access_only"
		if optIn {
			name = "explicit_unattended"
		}
		t.Run(name, func(t *testing.T) {
			n, fh, home, _ := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{UnattendedFullAccess: optIn}, proto.ModeBypass, false)
			cwd := filepath.Join(home, ".persona", "health")
			if err := os.MkdirAll(cwd, 0700); err != nil {
				t.Fatal(err)
			}
			for _, sub := range []string{"+cells-get", "+csv-get"} {
				cmd := "python3 - <<'PY'\nimport subprocess\nsubprocess.run(['lark-cli', 'sheets', '" + sub + "', '--range', 'A1:B3'])\nPY"
				in := hookInput{HookEventName: "PreToolUse", SessionID: testThread, ToolName: "Bash", PermissionMode: proto.ModeBypass, Cwd: cwd, ToolInput: hookwire.Payload(mustRaw(map[string]string{"command": cmd}))}
				out, err := n.larkGateWithEdit(context.Background(), in, proto.Interaction{SessionID: testThread})
				if err != nil || len(fh.interactions()) != 0 {
					t.Fatalf("%s unexpected card or error: %d, %v", sub, len(fh.interactions()), err)
				}
				if !optIn {
					if out != nil {
						t.Fatalf("%s expected the usual runtime permission flow, got %#v", sub, out)
					}
					continue
				}
				payload, ok := out.(map[string]any)
				if !ok {
					t.Fatalf("%s missing hook output", sub)
				}
				result, ok := payload["hookSpecificOutput"].(map[string]any)
				if !ok || result["permissionDecision"] != "allow" {
					t.Fatalf("%s expected an explicit allow, got %#v", sub, out)
				}
			}
		})
	}
}

func TestUnattendedOwnerGateHonorsModeAndDenials(t *testing.T) {
	needsLarkGate(t)
	const send = "lark-cli im +messages-send --chat-id oc_example --text sample"
	policy := proto.CommandGatePolicy{UnattendedFullAccess: true}
	for _, tc := range []struct {
		name, mode    string
		remote, allow bool
	}{
		{"local opt-in", proto.ModeBypass, false, true},
		{"remote", proto.ModeBypass, true, false},
		{"ordinary mode", proto.ModeDefault, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, fh, _, cwd := newBypassScriptPolicyTestNode(t, policy, tc.mode, false)
			if tc.remote {
				n.gates().markRemote(testThread)
			}
			res := autoApproveCheck(t, n, cwd, send)
			cards := len(fh.interactions())
			if tc.allow && (res.decision != "allow" || cards != 0) || !tc.allow && (res.decision == "allow" || cards != 1) {
				t.Fatalf("decision=%q cards=%d want allow=%t", res.decision, cards, tc.allow)
			}
		})
	}
	deny := proto.LarkRule{Method: "DELETE", Path: "/messages/*", Action: "deny"}
	n, fh, _, cwd := newBypassScriptPolicyTestNode(t, policy, proto.ModeBypass, false, deny)
	if res := autoApproveCheck(t, n, cwd, "ol DELETE /messages/m1"); res.decision != "deny" || len(fh.interactions()) != 0 {
		t.Fatalf("operator denial must prevail, got %q and %d cards", res.decision, len(fh.interactions()))
	}
}
