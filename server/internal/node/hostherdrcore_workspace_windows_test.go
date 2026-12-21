//go:build !node_shard || node_host

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestHerdrCoreNativeBackendWorkspaceLaunch(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lostReply bool
	}{
		{name: "successful start"},
		{name: "unconfirmed start", lostReply: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _, home := herdrNode(t)
			home = resolved(t, home)
			n.home, n.dir = home, filepath.Join(home, ".persona")
			n.claudeNativeV.set("2.1.337") // this fake executable models a CLI with the required hook policy capability
			if err := n.writeClaudeConfig(); err != nil {
				t.Fatal(err)
			}
			n.readyPoll = time.Millisecond
			n.claudeStart, n.claudeReady = 2*time.Second, 2*time.Second
			hc := nativeFakeHC(t)
			n.hosts = host.NewRegistry(hcHost(hc))
			n.eng.name = proto.EngineHerdrCore
			exe := filepath.Join(t.TempDir(), "claude.exe")
			if err := os.WriteFile(exe, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", filepath.Dir(exe))

			req := taskworkspace.Request{WorkspaceID: "ws_herdr", OperationID: "op_herdr", UseID: "launch_herdr",
				Plan: workspacePlan(t, home, repository.LayoutContainer), TaskDispatch: true}
			root := req.Plan.RootPath
			if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
				t.Fatal(ready.State, ready.Error)
			}
			if acquired := workspaceCall(t, n, "acquire", req); acquired.Error != nil {
				t.Fatal(acquired.Error)
			}
			control, err := n.localWorkspace().ControlDir("task-workspaces")
			if err != nil {
				t.Fatal(err)
			}
			receipt := filepath.Join(control, taskworkspace.Hash(req.WorkspaceID), "receipt.json")
			hc.doc = appDoc(root)
			hc.setScreen("t77", screenFixture(t, "claude-2.1.312-empty-162.txt"))
			writeClaudePID(t, home, 4242, startID)
			hc.handle("terminal.run", func(p map[string]any) any {
				var journal workspaceJournal
				data, err := os.ReadFile(receipt)
				if err == nil {
					err = json.Unmarshal(data, &journal)
				}
				want := taskworkspace.Launch{UseID: req.UseID, ExpectedSessionID: startID, TaskDispatch: true}
				if launch := journal.Launch; err != nil || launch == nil || *launch != want {
					t.Errorf("terminal.run received before launch intent was persisted: %+v (%v)", launch, err)
				}
				argv, _ := p["argv"].([]any)
				if p["cwd"] != root || len(argv) != 5 || windowsShellName(argv[0].(string)) != "pwsh" || argv[3] != "-File" {
					t.Errorf("native program not launched in the task workspace: cwd=%v argv=%v", p["cwd"], argv)
				}
				if len(argv) == 5 {
					content, err := os.ReadFile(argv[4].(string))
					if err != nil || !strings.Contains(string(content), "& 'claude'") || !strings.Contains(string(content), startID) || !strings.Contains(string(content), "Set-Location -LiteralPath "+powerShellQuote(root)) {
						t.Errorf("native workspace script: %v %s", err, content)
					}
				}
				if tc.lostReply {
					return hcFail{"unavailable"}
				}
				term := hcTerminal("t77", "claude-code", "done", 4242, exe, root, "", "", "")
				term["argv"], term["labels"] = argv, p["labels"]
				hc.setTerminals(term)
				return term
			})
			start := func() map[string]any {
				t.Helper()
				out, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
					"backend_workspace": req, "cwd": root, "session_id": startID,
				})
				if err != nil {
					t.Errorf("start: %v", err)
				}
				return out
			}
			for _, out := range []map[string]any{start(), start()} {
				if tc.lostReply {
					problem, _ := out["error"].(map[string]any)
					if problem["code"] != "operation_unknown" {
						t.Errorf("unconfirmed start: want operation_unknown, got %v", out)
					}
				} else if session, _ := out["session"].(map[string]any); session["session_id"] != startID || session["cwd"] != root {
					t.Errorf("successful start or retry did not return the original session: %v", out)
				}
			}
			if calls := hc.trace("terminal.run"); len(calls) != 1 {
				t.Errorf("want one terminal.run after retry, got %d", len(calls))
			}
			if !tc.lostReply {
				recorded := workspaceCall(t, n, "inspect", req)
				if recorded.Launch == nil || recorded.Launch.SessionID != startID {
					t.Errorf("missing session receipt: %+v", recorded.Launch)
				}
				index, err := n.localWorkspace().BackendSessionIndex(startID)
				if err != nil {
					t.Fatal(err)
				}
				if data, err := os.ReadFile(index); err != nil || string(data) != `"`+req.WorkspaceID+`"` {
					t.Errorf("workspace session index: %s (%v)", data, err)
				}
			}
		})
	}
}
