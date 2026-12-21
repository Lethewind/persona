//go:build !node_shard || node_larkgate

package node

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantLarkAccountEnvironment(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	n := &Node{dir: t.TempDir(), logger: log.New(io.Discard, "", 0)}
	n.setPolicy(proto.AssistantLark{
		CLI: &proto.LarkCLI{Bin: filepath.Join(t.TempDir(), "lark-cli"), Profile: "work"},
		Gates: []proto.CommandGate{func() proto.CommandGate {
			g := exampleGate("http://127.0.0.1:18000")
			g.Env["EXAMPLE_ACCOUNT"] = "2"
			return g
		}()},
	}, time.Now())
	cwd := t.TempDir()
	skill := filepath.Join(cwd, ".claude", "skills", "example", "scripts")
	_ = os.MkdirAll(skill, 0o755)
	_ = os.WriteFile(filepath.Join(skill, "ex.sh"), []byte("#!/bin/bash\n"), 0o755)
	env, _ := n.assistantLarkEnv(cwd, "")
	if envValue(env, "EXAMPLE_ACCOUNT") != "2" || envValue(env, larkProfileEnvName) != "work" {
		t.Fatal("assistant did not inherit both the gated account and the default CLI profile")
	}
}

// ex is on the assistant's PATH only when the example skill is in the user's space (~/.persona/skills, linked into
// the assistant's directory): skills are no longer inside personad (docs/operations/hub-update.md).
func TestGatedCommandOnlyWithTheSkill(t *testing.T) {
	user := t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", user)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir = t.TempDir()
	n.logger = log.New(io.Discard, "", 0)
	n.setPolicy(olCfg(), time.Now())
	cwd := prepareAssistantForTest(t, n, ".persona/assistant", nil, nil)
	ex := filepath.Join(n.assistantBin(cwd), "ex")
	n.assistantLarkEnv(cwd, "")
	if _, err := os.Stat(ex); !os.IsNotExist(err) {
		t.Fatalf("ex without the example skill: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(user, "example", "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(user, "example", "SKILL.md"), []byte("---\nname: example\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(user, "example", "scripts", "ex.sh"), []byte("#!/bin/bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	n.assistantLarkEnv(cwd, "")
	if _, err := os.Stat(ex); err != nil {
		t.Fatalf("no ex with the skill: %v", err)
	}
	if st, err := os.Lstat(filepath.Join(cwd, ".claude", "skills", "example")); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the skill is not linked into the assistant's directory: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(user, "example")); err != nil {
		t.Fatal(err)
	}
	n.assistantLarkEnv(cwd, "")
	if _, err := os.Stat(ex); !os.IsNotExist(err) {
		t.Fatal("ex stayed after the skill was removed")
	}
	// The wrapper an older node wrote for its one gated command goes as well; a file of the user's stays.
	old, mine := filepath.Join(n.assistantBin(cwd), "ol"), filepath.Join(n.assistantBin(cwd), "mine")
	_ = os.WriteFile(old, []byte("#!/bin/sh\n# The helper (the skill), on the assistant's PATH (node/larkgate.go).\nexec bash x \"$@\"\n"), 0o755)
	_ = os.WriteFile(mine, []byte("#!/bin/sh\necho hi\n"), 0o755)
	n.assistantLarkEnv(cwd, "")
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("the older node's wrapper stayed")
	}
	if _, err := os.Stat(mine); err != nil {
		t.Fatalf("a file of the user's went: %v", err)
	}
}

// zsh precommand modifiers must not hide a gated call, and emulate -c is opaque when its code names a gate.

// Every ex write is confirmed: followed ones by their calls, the rest whole through olWriteRe.

// Every assistant process learns its conversation's space from its trusted directory, so a command meant for the
// health space alone need not trust its working directory, which a `cd` changes (#6003).
func TestAssistantProcessKnowsItsSpace(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	n := &Node{dir: t.TempDir(), logger: log.New(io.Discard, "", 0)}
	n.setPolicy(olCfg(), time.Now())
	state := filepath.Join(t.TempDir(), ".persona")
	for dir, want := range map[string]string{
		filepath.Join(state, identity.SpaceHealth):                "health",
		filepath.Join(state, identity.HealthDirName("m-1a2b")):    "health", // another manager's health space
		filepath.Join(state, identity.AssistantDirName("")):       "main",
		filepath.Join(state, identity.AssistantDirName("m-1a2b")): "main",
		filepath.Join(t.TempDir(), identity.SpaceHealth):          "main", // named health, not in the state directory
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		env, release := n.assistantLarkEnv(dir, "")
		release()
		if !slices.Contains(env, "PERSONA_SPACE="+want) {
			t.Fatalf("%s: want PERSONA_SPACE=%s in %v", dir, want, env)
		}
	}
}

// Full access can approve classified calls. Mixed scripts still cannot obtain
// proxy grants, and explicit denials and credential protection take precedence.
func TestLarkGateFullAccessBoundaries(t *testing.T) {
	n, fh, _, cwd := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{}, proto.ModeBypass, true,
		proto.LarkRule{Method: "GET", Path: "/denied", Action: "deny"},
		proto.LarkRule{Method: "DELETE", Path: "/tasks/*", Action: "deny"})
	for want, commands := range map[string][]string{
		"allow": {`ol --help; ls`},
		"deny": {
			`ol DELETE /tasks/42`, `ol --help > /tmp/x; ol GET /denied`,
			`ol --help > /tmp/x; cat /proc/1/environ`, `ol --help; cat ~/.lark-cli/config`,
			`ls; ol POST /messages '{"text":"PRIVATE_BODY"}'`,
			`ls; ol POST /messages/PRIVATE_BODY`,
			`curl -H "Authorization: Bearer PRIVATE_BODY" http://127.0.0.1:18000/api/v1/me`,
		},
	} {
		for _, cmd := range commands {
			decision, reason, err := n.larkCheck(t.Context(), testThread, cwd, cmd, proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil || decision != want || len(fh.interactions()) != 0 || strings.Contains(reason, "PRIVATE_BODY") {
				t.Errorf("%q: decision %q, reason %q, err %v, cards %d; want %s without a card or payload", cmd, decision, reason, err, len(fh.interactions()), want)
			}
		}
	}
}

func TestLarkGateScriptedReadsNeverCreateCards(t *testing.T) {
	n, fh, _, work := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{}, proto.ModeDefault, false)
	for want, commands := range map[string][]string{
		"deny": {
			`$OL GET "/items/$(python3 date_part.py)"`, `ol HEAD "/items/$id"`,
			`bash -c 'ol GET /me'`, `env bash -c 'ol GET "/items/$id"'`, `env -S 'ol GET /me'`,
		},
		"allow": {
			`ol GET /me | sed -n '1,20p'`, `ol GET /me | awk '{print $1}'`,
			`ol GET /me | cat`, `ol GET /me | yq '.items'`, `ol HEAD /me | nl`,
		},
	} {
		for _, command := range commands {
			res := autoApproveCheck(t, n, work, command)
			if res.decision != want || len(fh.interactions()) != 0 || want == "deny" && !strings.Contains(res.reason, "ol GET <") {
				t.Errorf("%s: decision %q, reason %q, cards %d", command, res.decision, res.reason, len(fh.interactions()))
			}
		}
	}
}

func TestAssistantLarkSpaceRuntimeSkillPath(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	n, _, _, _ := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{}, proto.ModeDefault, false)
	cwd := filepath.Join(n.dir, identity.SpaceHealth)
	writeFile(t, filepath.Join(cwd, ".agents", "skills", "example", "scripts", "ol.sh"), "echo example\n")
	env, release := n.assistantLarkEnv(cwd, testThread)
	defer release()
	bin := n.assistantBin(cwd)
	if envValue(env, "PERSONA_ASSISTANT_BIN") != bin || !strings.HasPrefix(envValue(env, "PATH"), bin+string(os.PathListSeparator)) {
		t.Fatal("Space process did not inherit the managed bin first")
	}
	if !n.hasGateUsageWrapper(cwd, n.assistantLark(t.Context()).Gates[0]) {
		t.Fatal("Space runtime skill did not produce a usable ol wrapper")
	}
}
