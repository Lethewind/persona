//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkFileBodyAuthlessCannotAuthorizeStaleContent(t *testing.T) {
	cwd := t.TempDir()
	writeBody := func(name, content string) string {
		t.Helper()
		p := filepath.Join(cwd, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	writeBody("p2p.json", `{"type":"p2p"}`)
	writeBody("group.json", `{"type":"group"}`)
	absBody := writeBody("abs.json", `{"type":"p2p"}`)
	changedBody := writeBody("changed.json", `{"type":"p2p"}`)

	authlessCfg := olCfg()
	proxiedCfg := olCfg()
	proxiedCfg.Gates[0] = proxiedGate("http://127.0.0.1:1")

	bodyIndependentCfg := olCfg(proto.LarkRule{Method: "POST", Path: "/conversations", Action: "allow"})
	denyBeforeAllowCfg := proto.AssistantLark{Gates: []proto.CommandGate{func() proto.CommandGate {
		g := exampleGate("")
		g.Rules = []proto.LarkRule{
			{Method: "POST", Path: "/conversations", Body: map[string]any{"type": "group"}, Action: "deny"},
			{Method: "POST", Path: "/conversations", Action: "allow"},
		}
		return g
	}()}}
	allowBeforeDenyCfg := proto.AssistantLark{Gates: []proto.CommandGate{func() proto.CommandGate {
		g := exampleGate("")
		g.Rules = []proto.LarkRule{
			{Method: "POST", Path: "/conversations", Body: map[string]any{"type": "p2p"}, Action: "allow"},
			{Method: "POST", Path: "/conversations", Action: "deny"},
		}
		return g
	}()}}

	tests := []struct {
		name         string
		cfg          proto.AssistantLark
		command      string
		wantDecision string
		wantCards    int
		after        func()
	}{
		{
			name:         "lone relative @file on authless gate requires confirmation",
			cfg:          authlessCfg,
			command:      `ex POST /conversations @p2p.json`,
			wantDecision: "deny",
			wantCards:    1,
		},
		{
			name:         "absolute @file rewritten earlier in same command requires confirmation",
			cfg:          authlessCfg,
			command:      `echo '{"type":"group"}' > ` + absBody + `; ex POST /conversations @` + absBody,
			wantDecision: "deny",
			wantCards:    1,
		},
		{
			name:         "external mutation after check still requires confirmation",
			cfg:          authlessCfg,
			command:      `ex POST /conversations @changed.json`,
			wantDecision: "deny",
			wantCards:    1,
			after: func() {
				if err := os.WriteFile(changedBody, []byte(`{"type":"group"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:         "inline JSON body keeps body-scoped allow",
			cfg:          authlessCfg,
			command:      `ex POST /conversations '{"type":"p2p"}'`,
			wantDecision: "allow",
			wantCards:    0,
		},
		{
			name:         "inline JSON plus -d @file cannot silently allow on authless gate",
			cfg:          authlessCfg,
			command:      `ex POST /conversations '{"type":"p2p"}' -d @group.json`,
			wantDecision: "deny",
			wantCards:    1,
		},
		{
			name:         "inline JSON plus -d @- cannot silently allow on authless gate",
			cfg:          authlessCfg,
			command:      `ex POST /conversations '{"type":"p2p"}' -d @-`,
			wantDecision: "deny",
			wantCards:    1,
		},
		{
			name:         "inline JSON plus --data-urlencode name@file cannot silently allow on authless gate",
			cfg:          authlessCfg,
			command:      `ex POST /conversations '{"type":"p2p"}' --data-urlencode payload@group.json`,
			wantDecision: "deny",
			wantCards:    1,
		},
		{
			name:         "inline JSON plus --data-urlencode a=b@c stays inline",
			cfg:          authlessCfg,
			command:      `ex POST /conversations '{"type":"p2p"}' --data-urlencode a=b@c`,
			wantDecision: "allow",
			wantCards:    0,
		},
		{
			name:         "authless @file with -G and body-independent allow stays allowed",
			cfg:          bodyIndependentCfg,
			command:      `ex POST /conversations @p2p.json -G`,
			wantDecision: "allow",
			wantCards:    0,
		},
		{
			name:         "authless @file with -G and body-scoped allow only is denied as unknown query",
			cfg:          authlessCfg,
			command:      `ex POST /conversations @p2p.json -G`,
			wantDecision: "deny",
			wantCards:    0,
		},
		{
			name:         "authenticated proxy gate keeps @file allow for proxy enforcement",
			cfg:          proxiedCfg,
			command:      `ex POST /conversations @p2p.json`,
			wantDecision: "allow",
			wantCards:    0,
		},
		{
			name:         "body-independent allow rule still allows @file on authless gate",
			cfg:          bodyIndependentCfg,
			command:      `ex POST /conversations @p2p.json`,
			wantDecision: "allow",
			wantCards:    0,
		},
		{
			name:         "body-scoped deny matched at check time still denies",
			cfg:          denyBeforeAllowCfg,
			command:      `ex POST /conversations @group.json`,
			wantDecision: "deny",
			wantCards:    0,
		},
		{
			name:         "body-scoped deny before body-independent allow confirms @file",
			cfg:          denyBeforeAllowCfg,
			command:      `ex POST /conversations @p2p.json`,
			wantDecision: "deny",
			wantCards:    1,
		},
		{
			name:         "body-scoped deny before body-independent allow still allows inline body",
			cfg:          denyBeforeAllowCfg,
			command:      `ex POST /conversations '{"type":"p2p"}'`,
			wantDecision: "allow",
			wantCards:    0,
		},
		{
			name:         "body-scoped allow before unconditional deny denies @file on authless gate",
			cfg:          allowBeforeDenyCfg,
			command:      `ex POST /conversations @p2p.json`,
			wantDecision: "deny",
			wantCards:    0,
		},
		{
			name:         "body-scoped allow before unconditional deny allows inline body",
			cfg:          allowBeforeDenyCfg,
			command:      `ex POST /conversations '{"type":"p2p"}'`,
			wantDecision: "allow",
			wantCards:    0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			fh := withFakeHub(t, n)
			p, c, _ := newFakeCodex(t, n, cwd)
			p.id, c.threadID = testThread, testThread
			n.processes.Register(testThread, "", p)
			n.setPolicy(tc.cfg, time.Now().Add(time.Hour))
			n.noteModes(testThread, proto.ModeDefault, "")
			fh.answer = func(proto.Interaction) proto.Resolution {
				no := false
				return proto.Resolution{Allow: &no}
			}
			decision, _, err := n.larkCheck(context.Background(), testThread, cwd, tc.command, proto.Interaction{
				SessionID: testThread,
				ExpiresAt: time.Now().Add(time.Minute),
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.after != nil {
				tc.after()
			}
			if decision != tc.wantDecision || len(fh.interactions()) != tc.wantCards {
				t.Fatalf("decision=%q cards=%d, want decision=%q cards=%d", decision, len(fh.interactions()), tc.wantDecision, tc.wantCards)
			}
		})
	}
}

func TestLarkFileBodyBypassModeUnchanged(t *testing.T) {
	cwd := t.TempDir()
	absBody := filepath.Join(cwd, "abs.json")
	if err := os.WriteFile(filepath.Join(cwd, "p2p.json"), []byte(`{"type":"p2p"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(absBody, []byte(`{"type":"p2p"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "msg.json"), []byte(`{"text":"hi"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name         string
		command      string
		wantDecision string
		wantCards    int
	}{
		{
			name:         "non-outbound relative file body stays allowed in bypass",
			command:      `ex POST /conversations @p2p.json`,
			wantDecision: "allow",
			wantCards:    0,
		},
		{
			name:         "non-outbound absolute file body after echo stays allowed in bypass",
			command:      `echo '{"type":"group"}' > ` + absBody + `; ex POST /conversations @` + absBody,
			wantDecision: "allow",
			wantCards:    0,
		},
		{
			name:         "outbound file body stays confirmed in Full access", // reconciled owner-send red line
			command:      `ex POST /conversations/7/messages @msg.json`,
			wantDecision: "deny",
			wantCards:    1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			fh := withFakeHub(t, n)
			p, c, _ := newFakeCodex(t, n, cwd)
			p.id, c.threadID = testThread, testThread
			n.processes.Register(testThread, "", p)
			n.setPolicy(olCfg(), time.Now().Add(time.Hour))
			n.noteModes(testThread, proto.ModeBypass, "")
			fh.answer = func(proto.Interaction) proto.Resolution {
				no := false
				return proto.Resolution{Allow: &no}
			}
			decision, _, err := n.larkCheck(context.Background(), testThread, cwd, tc.command, proto.Interaction{
				SessionID: testThread,
				ExpiresAt: time.Now().Add(time.Minute),
			})
			if err != nil {
				t.Fatal(err)
			}
			if decision != tc.wantDecision || len(fh.interactions()) != tc.wantCards {
				t.Fatalf("decision=%q cards=%d, want decision=%q cards=%d", decision, len(fh.interactions()), tc.wantDecision, tc.wantCards)
			}
		})
	}
}
