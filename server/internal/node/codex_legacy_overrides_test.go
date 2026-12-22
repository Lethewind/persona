//go:build !node_shard || node_codex

package node

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modelhttp"
)

// openai/codex#65357 and #67348 freeze explicit -c keys, including fields inside
// inline tables and arrays of tables. Pin only Persona's subset, not user flags.
func TestCodexLegacyOverrides(t *testing.T) {
	n := &Node{bin: "/example/personad", dir: t.TempDir()}
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	home, cwd, env := sourceCodexFixture(t, sourceCodexProvider)
	sourced, _ := codexModelSource([]string{"codex", "app-server"}, env, cwd, home)
	managed := []string{"OPENAI_BASE_URL=https://models.example/v1", "OPENAI_API_KEY=example", codexHeaderBindingsEnv + "=X-Team\tEXAMPLE_TEAM"}
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"assistant", n.codexAssistantArgs("proc-test", false), ""},
		{"boundary", n.codexAssistantArgs("proc-test", true), `
			hooks.PreToolUse.matcher hooks.PreToolUse.hooks.type hooks.PreToolUse.hooks.command
			hooks.PreToolUse.hooks.onFailure hooks.PreToolUse.hooks.timeout`},
		{"reports", readonlyReportArgs(n.bin), `
			mcp_servers.persona_reports.command mcp_servers.persona_reports.args mcp_servers.persona_reports.env
			mcp_servers.persona_reports.env_vars mcp_servers.persona_reports.enabled_tools
			shell_environment_policy.set.PERSONA_READONLY_REPORT_TOKEN`},
		{"managed", launchArgv("codex", nil, nil, "", "", managed, "https://models.example/v1/models"), `
			model_provider model_providers.persona-launcher.name model_providers.persona-launcher.base_url
			model_providers.persona-launcher.wire_api model_providers.persona-launcher.env_key
			model_providers.persona-launcher.model_catalog_url model_providers.persona-launcher.env_http_headers`},
		{"source", sourced, `model_providers.custom.http_headers model_providers.custom.env_http_headers`},
		{"read-only", codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs(), `
			sandbox_mode default_permissions permissions.persona_readonly_network.extends
			permissions.persona_readonly_network.network.enabled`},
		{"task", codexTaskArgs([]string{"codex"}, "Keep scope."), "developer_instructions"},
		{"resume", strings.Fields(codexTaskFlags("scope", func(text string) string { return text })), "developer_instructions"},
		{"terminal", codexExecutionArgs([]string{"codex"}, modelExecution{Effort: "low", ServiceTier: "priority"}),
			"model_reasoning_effort service_tier"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var got []string
			for index := 0; index < len(test.args); index++ {
				arg := test.args[index]
				if arg != "-c" && arg != "--config" {
					if strings.HasPrefix(arg, "-c") || strings.HasPrefix(arg, "--config=") {
						t.Fatalf("unexpected attached override: %s", arg)
					}
					continue
				}
				index++
				config := map[string]any{}
				if index == len(test.args) || setSourceOverride(config, test.args[index]) != nil {
					t.Fatalf("invalid override after %s", arg)
				}
				for key, value := range config {
					got = append(got, codexOverrideFields(key, value)...)
				}
			}
			want := strings.Fields(test.want)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("Codex overrides = %v, want verified legacy fields %v", got, want)
			}
		})
	}
}

func codexOverrideFields(key string, value any) []string {
	var fields []string
	switch value := value.(type) {
	case map[string]any:
		if strings.HasSuffix(key, ".env") || strings.HasSuffix(key, ".env_http_headers") {
			break
		}
		for name, child := range value {
			fields = append(fields, codexOverrideFields(key+"."+name, child)...)
		}
	case []any:
		for _, child := range value {
			if table, ok := child.(map[string]any); ok {
				fields = append(fields, codexOverrideFields(key, table)...)
			}
		}
	}
	if len(fields) == 0 {
		return []string{key}
	}
	return fields
}
