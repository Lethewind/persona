//go:build !node_shard || node_assistant

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit"

	"github.com/nwverse/persona/server/internal/compat"
)

// Exercise the actual launch boundary, including guest restrictions. The fake runtimes never call a model or read a real home.
func TestAssistantMCPRegistrationAtStart(t *testing.T) {
	testkit.Slow(t, "starts real assistant processes for each case (about 11 s)")
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	for _, runtime := range []string{"cli", "guest", "windows-cli", "windows-guest"} {
		for _, tc := range []struct {
			name    string
			persona bool
			resume  bool
		}{
			{name: "unknown-or-old-hub"},
			{name: "negotiated-new", persona: true},
			{name: "negotiated-resume", persona: true, resume: true},
			{name: "old-hub-resume", resume: true},
		} {
			t.Run(runtime+"/"+tc.name, func(t *testing.T) {
				f := cliTest(t)
				assistantMCPTestCache(t)
				engine := strings.TrimPrefix(runtime, "windows-")
				fileConfig := engine != runtime
				if fileConfig {
					windowsAssistantMCPTest(t)
				}
				n := f.n
				n.hubPersonaContracts.Store(tc.persona)
				const id = "11111111-2222-3333-4444-555555555555"
				cwd := filepath.Join(n.home, ".persona", "assistant")
				if err := n.syncAssistantSkills(cwd); err != nil {
					t.Fatal(err)
				}
				if engine == "guest" {
					// A guest runs in a guest's directory, never the owner's assistant workspace (checkGuestCwd, #24466).
					cwd = filepath.Join(n.home, ".persona", "guest", "lark")
					if err := os.MkdirAll(cwd, 0o700); err != nil {
						t.Fatal(err)
					}
					n.state.put(id, sessionState{Guest: []string{"lark_agent_reply"}, Cwd: cwd})
				}
				p, err := n.spawnClaude(id, cwd, "claude", tc.resume, false)
				if err != nil {
					t.Fatal(err)
				}
				select {
				case <-p.ready:
				case <-p.exited:
					t.Fatal("fake runtime exited before initialization")
				case <-time.After(5 * time.Second):
					t.Fatal("fake runtime did not initialize")
				}

				var servers map[string]any
				var allowed, builtin []string
				flags := p.cmd.Args
				var config struct {
					Servers map[string]any `json:"mcpServers"`
				}
				raw := []byte(mcpFlag(t, flags, "--mcp-config"))
				if fileConfig {
					path := string(raw)
					if !filepath.IsAbs(path) || strings.Contains(path, `\`) {
						t.Fatalf("not an absolute slash path: %q", path)
					}
					var err error
					raw, err = os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := json.Unmarshal(raw, &config); err != nil {
					t.Fatal(err)
				}
				servers, allowed = config.Servers, strings.Split(mcpFlag(t, flags, "--allowedTools"), ",")
				if engine != "guest" {
					builtin = strings.Split(mcpFlag(t, flags, "--tools"), ",")
				}
				sessionFlag := "--session-id"
				if tc.resume {
					sessionFlag = "--resume"
				}
				if mcpFlag(t, flags, sessionFlag) != id {
					t.Fatalf("wrong session flag: %v", flags)
				}
				if engine == "guest" && (mcpFlag(t, flags, "--tools") != "" || !slices.Contains(flags, "--strict-mcp-config")) {
					t.Fatalf("guest restrictions lost: %v", flags)
				}
				legacy := !tc.persona
				wantCount := 1
				if legacy {
					wantCount++
				}
				if len(servers) != wantCount || servers["persona"] == nil || (servers[compat.MCPServer] != nil) != legacy {
					t.Fatalf("servers = %v, legacy = %v", servers, legacy)
				}
				// Since #19442, the Office no-ask rule requires a node-written copy, so the setup syncs skills as prepare does.
				if engine == "guest" {
					if want := compat.MCPAllowedToolNames([]string{"lark_agent_reply"}, legacy); !slices.Equal(allowed, want) {
						t.Fatalf("guest allowed %v, want %v", allowed, want)
					}
				} else if !slices.Contains(allowed, "mcp__persona") || slices.Contains(allowed, "mcp__"+compat.MCPServer) != legacy || !slices.Contains(allowed, noAskRule(filepath.Join(n.assistantSkillsDir(), "persona-office", "scripts", "office.sh"))) {
					t.Fatalf("allowed = %v, legacy = %v", allowed, legacy)
				}
				wantBuiltin := []string{"Bash", "Read", "Write", "Edit", "Monitor", "Skill", "Agent", "ListAgents", "SendMessage", "TaskStop", "WebFetch", "WebSearch", "ToolSearch"}
				if engine != "guest" && !slices.Equal(builtin, wantBuiltin) {
					t.Fatalf("built-in tools = %v, want %v", builtin, wantBuiltin)
				}
			})
		}
	}
}

func TestAssistantCodexThreadConfig(t *testing.T) {
	n := codexTestNode(t)
	n.bin = "/example/path with spaces/personad"
	for _, tc := range []struct {
		name    string
		persona bool
	}{
		{name: "unknown-or-old-hub"},
		{name: "negotiated", persona: true},
	} {
		for _, method := range []string{"thread/start", "thread/resume"} {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				n.hubPersonaContracts.Store(tc.persona)
				proc, conn, fake := newFakeCodex(t, n, t.TempDir())
				proc.personaMCPOnly = n.hubSupportsPersonaContracts()
				n.hubPersonaContracts.Store(!tc.persona)
				fake.results[method] = map[string]any{"thread": map[string]any{"id": testThread}}
				var opts codexThreadOptions
				if tc.persona {
					opts = codexThreadOptions{compactLimit: 400000, compactPrompt: "Retain \"details\".\nNext steps."}
				}
				if err := conn.start(t.Context(), testThread, proc.cwd, method == "thread/resume", opts); err != nil {
					t.Fatal(err)
				}
				var got struct{ Config map[string]any }
				if err := json.Unmarshal(fake.sent(method)[0].Params, &got); err != nil {
					t.Fatal(err)
				}
				want := map[string]any{"shell_environment_policy.inherit": "all", "shell_environment_policy.ignore_default_excludes": true}
				servers := []string{"persona"}
				if !tc.persona {
					servers = append(servers, compat.MCPServer)
				} else {
					want["model_auto_compact_token_limit"] = float64(opts.compactLimit)
					want["compact_prompt"] = opts.compactPrompt
				}
				for _, server := range servers {
					prefix := "mcp_servers." + server + "."
					want[prefix+"command"] = n.bin
					want[prefix+"args"] = []any{"mcp"}
					want[prefix+"env"] = map[string]any{"PERSONA_ASSISTANT": "1", "PERSONA_HOME": n.dir, "PERSONA_SESSION_ID": conn.key}
					want[prefix+"tool_timeout_sec"] = float64(86400)
					want[prefix+"startup_timeout_sec"] = float64(30)
				}
				if !reflect.DeepEqual(got.Config, want) {
					t.Fatalf("%s config = %#v, want %#v", method, got.Config, want)
				}
			})
		}
	}
}

// The shared Agent mcp.json follows the same hub-capability snapshot as the Agent --allowedTools list and the
// in-node doctor check: a hub that announced persona_contracts_v1 yields the single persona namespace, while an
// old or unknown hub keeps both persona and compat.MCPServer. The doctor's expected file uses the same policy
// (DoctorOptions.MCPContracts, wired from the live snapshot in Node.doctorOptions) for both checking and fixing.
func TestDoctorMCPRegistrationFollowsContractsSnapshot(t *testing.T) {
	for _, contracts := range []bool{false, true} {
		name := "legacy-dual"
		if contracts {
			name = "negotiated-single"
		}
		t.Run(name, func(t *testing.T) {
			e := newDoctorEnv(t)
			e.n.hubPersonaContracts.Store(contracts)
			e.healthy(t)
			e.opts.MCPContracts = e.n.doctorOptions().MCPContracts
			mcp := filepath.Join(e.opts.Dir, "mcp.json")
			raw := mustRead(t, mcp)
			var config struct {
				Servers map[string]any `json:"mcpServers"`
			}
			if err := json.Unmarshal(raw, &config); err != nil {
				t.Fatal(err)
			}
			if config.Servers["persona"] == nil {
				t.Fatalf("mcp.json lost the canonical persona server: %s", raw)
			}
			if gotLegacy := config.Servers[compat.MCPServer] != nil; gotLegacy == contracts {
				t.Fatalf("legacy alias presence = %v, contracts = %v; servers: %s", gotLegacy, contracts, raw)
			}
			wantCount := 1
			if !contracts {
				wantCount = 2
			}
			if len(config.Servers) != wantCount {
				t.Fatalf("server count = %d, want %d: %s", len(config.Servers), wantCount, raw)
			}
			ctx := context.Background()
			wantStatus(t, RunDoctor(ctx, e.opts), "mcp.json", DoctorOK, "current")

			other, err := agentMCPGeneratedFile(e.opts.Bin, e.opts.Dir, contracts)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(mcp, other.Content, 0o600); err != nil {
				t.Fatal(err)
			}
			wantStatus(t, RunDoctor(ctx, e.opts), "mcp.json", DoctorWarn, "stale")
			e.opts.Fix = true
			rep := RunDoctor(ctx, e.opts)
			wantStatus(t, rep, "mcp.json", DoctorOK, "current")
			if !slices.Equal(rep.Fixed, []string{"mcp.json"}) {
				t.Errorf("fixed %v, want [mcp.json]", rep.Fixed)
			}
			if got := mustRead(t, mcp); !bytes.Equal(got, raw) {
				t.Errorf("mcp.json after fix = %s, want %s", got, raw)
			}
		})
	}
}
