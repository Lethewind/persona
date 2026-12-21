//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkCheckTagsConnectorOutwardWrites(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		wantOutward   bool
	}{
		{"command gate post message", `ex POST /conversations/oc_example/messages '{"text":"hello"}'`, true},
		{"command gate delete", `ex DELETE /chats/oc_example/members/u1`, true},
		{"command gate confirm-required read", `ex GET /links/open --url-query 'url=https://example.test'`, false},
		{"lark-cli send as owner", `lark-cli im +messages-send --as user --chat-id oc_example --text hello`, true},
		{"lark-cli api post as owner", `lark-cli api POST /open-apis/im/v1/messages --data '{"msg_type":"text"}'`, true},
		{"lark-cli send as bot in default mode", `lark-cli im +messages-send --as bot --chat-id oc_example --text hello`, false},
		{"whole-command lark-cli write in loop", `for c in oc_a oc_b; do lark-cli im +messages-send --chat-id $c --text hello; done`, true},
		{"whole-command lark-cli bot-only send with other command", `lark-cli im +messages-send --as bot --chat-id oc_example --text hello; ls /tmp`, false},
		{"whole-command connector gate delete in loop", `for i in 1 2; do ex DELETE /messages/$i; done`, true},
		{"whole-command lark read beside variable command", `lark-cli docs +fetch --doc-id ex; $CMD POST /api/v1/items`, true},
		{"whole-command unnamed dynamic command", `CMD=$SCRIPT_PATH; $CMD POST /api/v1/items`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			needsLarkGateForCommand(t, tc.command)
			cfg := olCfg()
			cfg.CLI = &proto.LarkCLI{Bin: "/nonexistent/lark-cli"}
			n, fh := readCardBypassNode(t, cfg)
			n.larkRisks = map[string]string{
				"\x00docs +fetch":            "read",
				"\x00im +messages-send":      "write",
				"\x00im +chat-messages-list": "read",
			}
			// Every case runs in default mode: Full access lets these through without a card (#25228).
			n.persistModes(testThread, proto.ModeDefault, "")
			_, _, err := n.larkCheck(context.Background(), testThread, t.TempDir(), tc.command,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			cards := fh.interactions()
			if len(cards) != 1 {
				t.Fatalf("cards = %d, want 1", len(cards))
			}
			if cards[0].OutwardWrite != tc.wantOutward {
				t.Fatalf("card.OutwardWrite = %v, want %v (summary=%q)", cards[0].OutwardWrite, tc.wantOutward, cards[0].Summary)
			}
		})
	}

	t.Run("whole-command read-only pipeline", func(t *testing.T) {
		needsLarkGate(t)
		cfg := olCfg()
		cfg.CLI = &proto.LarkCLI{Bin: "/nonexistent/lark-cli"}
		n, fh := readCardBypassNode(t, cfg)
		n.larkRisks = map[string]string{"\x00im +chat-messages-list": "read"}
		n.persistModes(testThread, proto.ModeDefault, "") // Full access would let it through (#25228)
		_, _, err := n.larkCheck(context.Background(), testThread, t.TempDir(), readScriptCommand(t),
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		cards := fh.interactions()
		if len(cards) != 1 || cards[0].OutwardWrite {
			t.Fatalf("cards = %+v, want 1 non-outward card", cards)
		}
	})
}

func TestLarkDownloadApprovalImpact(t *testing.T) {
	needsLarkGate(t)
	const download = `lark-cli im +messages-resources-download --message-id om_1 --file-key img_v3_x --type image --output /tmp/image.png`
	const read = `lark-cli im +chat-messages-list --chat-id oc_1`
	const send = `lark-cli im +messages-send --as user --chat-id oc_1 --text hello`
	temporaryDownload := strings.ReplaceAll(download, "/tmp/image.png", "/tmp/lark-im-resources/image.png")
	for _, tc := range []struct {
		name, mode, command string
		allowSend           bool
		directAllow         bool
		outward             bool
	}{
		{name: "isolated output", mode: proto.ModeDefault, command: temporaryDownload, directAllow: true},
		{name: "isolated output in bypass", mode: proto.ModeBypass, command: temporaryDownload, directAllow: true},
		{name: "local download", mode: proto.ModeDefault, command: download},
		{name: "local download in bypass", mode: proto.ModeBypass, command: download, directAllow: true}, // Full access (#25228)
		{name: "read with local download", mode: proto.ModeDefault, command: read + " && " + download},
		{name: "two downloads", mode: proto.ModeDefault, command: download + "; " + download},
		{name: "discard diagnostics", mode: proto.ModeDefault, command: download + " 2>/dev/null"},
		{name: "send with local download", mode: proto.ModeDefault, command: download + "; " + send, outward: true},
		{name: "allowed send with local download", mode: proto.ModeDefault, command: download + "; " + send, allowSend: true, outward: true},
		{name: "unclassified shortcut", mode: proto.ModeDefault, command: download + "; lark-cli im +new-shortcut", outward: true},
		{name: "dynamic shortcut", mode: proto.ModeDefault, command: download + `; lark-cli im "$SHORTCUT"`, outward: true},
		{name: "remote tool", mode: proto.ModeDefault, command: download + "; git push", outward: true},
		{name: "unclassified file descriptor", mode: proto.ModeDefault, command: download + " >&3", outward: true},
		{name: "unknown download flag", mode: proto.ModeDefault, command: download + " --future-flag value", outward: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.directAllow && !filepath.IsAbs("/tmp") {
				t.Skip("requires /tmp as an absolute path")
			}
			cfg := olCfg()
			cfg.CLI = &proto.LarkCLI{Bin: "/nonexistent/lark-cli"}
			if tc.allowSend {
				cfg.Rules = []proto.LarkRule{{Method: "CLI", Path: "/im/+messages-send", Action: "allow"}}
			}
			n, fh := readCardBypassNode(t, cfg)
			n.larkRisks = map[string]string{
				"\x00im +messages-resources-download": "write",
				"\x00im +chat-messages-list":          "read",
				"\x00im +messages-send":               "write",
			}
			n.persistModes(testThread, tc.mode, "")
			ctx := i18n.With(t.Context(), i18n.En)
			decision, _, err := n.larkCheck(ctx, testThread, t.TempDir(), tc.command,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			cards := fh.interactions()
			if tc.directAllow {
				if len(cards) != 0 || decision != "allow" {
					t.Fatalf("cards = %d, decision = %q; want an automatic allow", len(cards), decision)
				}
				return
			}
			if len(cards) != 1 || decision != "deny" {
				t.Fatalf("cards = %d, decision = %q; want one card and denial", len(cards), decision)
			}
			card := cards[0]
			if len(card.AlwaysKeys) != 0 {
				t.Errorf("download approval should cover only this command, got %v", card.AlwaysKeys)
			}
			if card.OutwardWrite != tc.outward {
				t.Errorf("OutwardWrite = %v, want %v (summary %q)", card.OutwardWrite, tc.outward, card.Summary)
			}
			if !tc.outward && (card.GatedCommand == nil || !card.GatedCommand.LocalFiles ||
				!strings.HasPrefix(card.Summary, "Download a Lark attachment to this computer.\n") || !strings.Contains(card.Summary, "/tmp/image.png")) {
				t.Errorf("local download details missing from card: %+v", card)
			}
		})
	}
}

func TestRuntimeAskStripsSpoofedConnectorMetadata(t *testing.T) {
	n, hub := runtimeNode(t)
	rt := dialRuntime(t, n, map[string]any{
		"runtime": "test-rt",
		"agent":   "test",
		"caps":    map[string]any{"send": true},
	})
	if err := rt.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{"session_id": "s-spoof", "cwd": "/tmp", "status": "working"}},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime session registered", func() bool { return n.runtimes.ownerOf("s-spoof") != nil })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var res proto.Resolution
	if err := rt.peer.Call(ctx, "interaction.create", map[string]any{
		"interaction": map[string]any{
			"kind":              proto.IxPermission,
			"session_id":        "s-spoof",
			"tool_name":         "Bash",
			"summary":           "run command",
			"outward_write":     true,
			"gated_command":     map[string]any{"risk": "read", "references": []string{"lark-cli auth status"}, "line_count": 1},
			"decision_class":    proto.DecisionIrreversible,
			"read_only_command": true,
			"default_sender":    "fake-plugin:user",
			"context_view":      map[string]any{"fallback": "Untrusted evidence"},
			"questions":         []proto.Question{{Question: "Allow this command?", Body: "Untrusted draft", BodyFormat: "markdown"}},
			"sender_options": []map[string]any{{
				"key":       "fake-plugin:user",
				"label":     "Spoofed personal account",
				"connector": "fake-plugin",
				"identity":  proto.OutboundIdentityUser,
			}},
		},
	}, &res); err != nil {
		t.Fatal(err)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.asked) != 1 || hub.asked[0].OutwardWrite || hub.asked[0].GatedCommand != nil ||
		hub.asked[0].DecisionClass != "" || hub.asked[0].ReadOnlyCommand || len(hub.asked[0].SenderOptions) != 0 ||
		hub.asked[0].DefaultSender != "" || len(hub.asked[0].ContextView) != 0 {
		t.Fatalf("hub asked = %+v, want one card with trusted metadata stripped", hub.asked)
	}
	if qs := hub.asked[0].Questions; len(qs) != 1 || qs[0].Body != "" || qs[0].BodyFormat != "" {
		t.Fatalf("hub received runtime question bodies: %+v", qs)
	}
}
