package herdr

import (
	"strings"
	"testing"
)

// testClaudeLine is spec's start line on a computer with Persona's plugins, tools and servers of the owner.
func testClaudeLine(spec Launch, args string) string {
	line := NewClaudeLine(Dquote(spec.Launcher), args).WithPlugins("/home/owner/.persona/skills-plugin", "/home/owner/.persona/ro-hooks")
	tools := "mcp__persona__task_get,Bash(sh /script *)"
	if spec.Visitor {
		tools = "mcp__persona"
	}
	return line.WithMCP("/home/owner/.persona/mcp.json", tools, " --mcp-config /home/owner/custom-mcp.json").Command(spec, Dquote)
}

func TestVisitorClaudeCommandLineAndResumeArgv(t *testing.T) {
	const sid = "11111111-1111-4111-8111-111111111111"

	visitorSpec := Launch{
		Launcher:       "claude",
		Settings:       "/home/owner/.persona/assistant-visitor-" + sid + ".json",
		Hooks:          "/home/owner/.persona/claude-hooks",
		AdditionalDirs: []string{"/home/owner/secret-repo"},
		Plugins:        true,
		Visitor:        true,
		Mode:           "default",
	}
	cmd := testClaudeLine(visitorSpec, "--session-id "+sid)
	for _, want := range []string{
		`--setting-sources ""`,
		`--tools ""`,
		`--allowedTools mcp__persona`,
		`--strict-mcp-config`,
		`--mcp-config /home/owner/.persona/mcp.json`,
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("visitor ClaudeCommandLine missing %q in:\n%s", want, cmd)
		}
	}
	for _, forbid := range []string{
		"--add-dir",
		"skills-plugin",
		"Bash(",
		"custom-mcp.json",
	} {
		if strings.Contains(cmd, forbid) {
			t.Errorf("visitor ClaudeCommandLine leaked %q in:\n%s", forbid, cmd)
		}
	}

	argv, ok := EvalResumeArgv(WithVisitorEnv(testClaudeLine(visitorSpec, "--resume "+sid), true))
	if !ok || len(argv) < 2 {
		t.Fatalf("visitor ClaudeResumeArgv failed: ok=%v argv=%v", ok, argv)
	}
	joined := strings.Join(argv, " ")
	for _, want := range []string{
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1",
		"ENABLE_TOOL_SEARCH=false",
		`--tools ""`,
		`--setting-sources ""`,
		`--strict-mcp-config`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("visitor ClaudeResumeArgv missing %q in:\n%s", want, joined)
		}
	}

	// Owner parity: owner command keeps --add-dir, skills plugin, Bash no-ask rules, custom MCP, and no --tools "".
	ownerSpec := visitorSpec
	ownerSpec.Visitor = false
	ownerCmd := testClaudeLine(ownerSpec, "--session-id "+sid)
	for _, want := range []string{"--add-dir", "skills-plugin", "Bash(", "custom-mcp.json"} {
		if !strings.Contains(ownerCmd, want) {
			t.Errorf("owner ClaudeCommandLine missing %q in:\n%s", want, ownerCmd)
		}
	}
	if strings.Contains(ownerCmd, "--tools") || strings.Contains(ownerCmd, "--setting-sources") {
		t.Errorf("owner ClaudeCommandLine unexpectedly restricted tools/settings:\n%s", ownerCmd)
	}
}
