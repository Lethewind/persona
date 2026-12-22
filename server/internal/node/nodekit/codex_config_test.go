package nodekit

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCodexAssistantConfig(t *testing.T) {
	env := map[string]string{"PERSONA_SESSION_ID": "thread"}
	config := CodexThreadConfig(8192, "compact")
	got := CodexAssistantConfig(config, []string{"persona", "compatible"}, "/example/personad", env, 86400, "")
	want := map[string]any{
		"shell_environment_policy.inherit":                 "all",
		"shell_environment_policy.ignore_default_excludes": true,
		"model_auto_compact_token_limit":                   8192,
		"compact_prompt":                                   "compact",
	}
	for _, server := range []string{"persona", "compatible"} {
		prefix := "mcp_servers." + server + "."
		want[prefix+"command"], want[prefix+"args"], want[prefix+"env"] = "/example/personad", []string{"mcp"}, env
		want[prefix+"tool_timeout_sec"], want[prefix+"startup_timeout_sec"] = 86400, 30
	}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(config, want) {
		t.Fatalf("assistant config = %#v, want %#v", got, want)
	}
	if empty := CodexAssistantConfig(CodexThreadConfig(0, ""), nil, "", nil, 0, ""); len(empty) != 2 {
		t.Fatalf("empty server list changed defaults: %#v", empty)
	}
}

func TestCodexMainToolOutputBudget(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		want        bool
	}{
		{"unset", `{"config":{}}`, true},
		{"configured", `{"config":{"tool_output_token_limit":900}}`, false},
		{"missing", `{}`, false},
		{"unsupported", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := CodexThreadConfig(8192, "compact")
			cwd := t.TempDir()
			DefaultMainToolOutput(t.Context(), cwd, config, func(ctx context.Context, method string, params, out any) error {
				if _, ok := ctx.Deadline(); !ok || method != "config/read" || params.(map[string]any)["cwd"] != cwd {
					t.Fatalf("expected a time-limited config read for %q, got %s %v", cwd, method, params)
				}
				if tc.reply == "" {
					return errors.New("unsupported")
				}
				return json.Unmarshal([]byte(tc.reply), out)
			})
			if got, set := config["tool_output_token_limit"]; set != tc.want || set && got != 4096 {
				t.Fatalf("tool output override = %v, expected default = %t", got, tc.want)
			}
			if config["model_auto_compact_token_limit"] != 8192 || config["compact_prompt"] != "compact" {
				t.Fatal("lost compaction settings")
			}
		})
	}
}

func TestPrepareScheduledCodex(t *testing.T) {
	list := errors.New("list_turns is not supported yet")
	for _, tc := range []struct {
		name                string
		saved, writes       bool
		readErr, updateErr  error
		wantUpdate, wantErr bool
	}{
		{name: "existing rollout including a manually named thread", saved: true},
		{name: "paginated", writes: true},
		{name: "read acknowledged without a rollout", wantErr: true},
		{name: "legacy read refused", readErr: errors.New("not materialized"), wantErr: true},
		{name: "listing unavailable after save", writes: true, readErr: list, wantUpdate: true},
		{name: "listing unavailable without save", readErr: list, wantErr: true},
		{name: "settings refused", writes: true, readErr: list, wantUpdate: true, updateErr: errors.New("refused"), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved, read, updated := tc.saved, false, false
			call := func(ctx context.Context, method string, params, out any) error {
				p := params.(map[string]any)
				if _, bounded := ctx.Deadline(); !bounded || p["threadId"] != "native" {
					t.Fatalf("unexpected target or deadline: %v", p)
				}
				switch method {
				case "thread/read":
					if saved || read || p["includeTurns"] != true {
						t.Fatalf("unexpected read: %v", p)
					}
					read, saved = true, tc.writes
					return tc.readErr
				case "thread/settings/update":
					if !saved || updated || len(p) != 2 || p["model"] != "active" {
						t.Fatalf("unexpected settings: %v", p)
					}
					updated = true
					return tc.updateErr
				default:
					t.Fatalf("unexpected request: %s", method)
					return nil
				}
			}
			err := PrepareScheduledCodex(t.Context(), "native", "active", call, func(err error) bool { return err == list }, func() bool { return saved })
			if (err != nil) != tc.wantErr || updated != tc.wantUpdate || read == tc.saved {
				t.Fatalf("read=%v updated=%v error=%v", read, updated, err)
			}
		})
	}
}

func TestCodexRoutineScopeAndToolPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, role, id         string
		readOnly, strict, want bool
	}{
		{"scheduled", "routine", "job", true, true, true},
		{"missing id", "routine", "", true, true, false},
		{"not a routine", "", "job", true, true, false},
		{"writable", "routine", "job", false, true, false},
		{"manual follow-up", "routine", "job", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := CodexRoutineScope(tc.readOnly, tc.strict, tc.role, tc.id)
			if (scope != "") != tc.want {
				t.Fatalf("scope=%q", scope)
			}
			env := AssistantMCPEnv("thread", "home")
			servers := CodexAssistantServers(false)
			config := CodexAssistantConfig(CodexThreadConfig(0, ""), servers, "/example/personad", env, 86400, scope)
			for _, server := range servers {
				e := config["mcp_servers."+server+".env"].(map[string]string)
				if (e[assistantwire.CodexReadonlyRoutineEnv] == "1") != (tc.want && server == "persona") || e["PERSONA_SESSION_ID"] != "thread" || e["PERSONA_HOME"] != "home" {
					t.Fatalf("unexpected scope for %s", server)
				}
			}
			if env[assistantwire.CodexReadonlyRoutineEnv] != "" {
				t.Fatal("changed the shared transport environment")
			}
			want, got := map[string]any{}, map[string]any{}
			if tc.want {
				for _, name := range []string{"persona_tools_search", "kb_get", "kb_list", "kb_search", "kb_update", "inbox_post", "schedule_run_quiet", "schedule_state_set"} {
					want["mcp_servers.persona.tools."+name+".approval_mode"] = "approve"
				}
			}
			for key, value := range config {
				if strings.HasSuffix(key, "approval_mode") {
					got[key] = value
				}
			}
			if !reflect.DeepEqual(want, got) {
				t.Fatalf("tool approvals = %v, want %v", got, want)
			}
		})
	}
}
