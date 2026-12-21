//go:build !node_shard || node_assistant

package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestAssistantPreparePinnedSkillInstructions(t *testing.T) {
	n, _ := testNode(t)
	root := t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", root)
	path := filepath.Join(root, "review", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nname: review\ndescription: Check the change's behavior.\n---\nPRIVATE BODY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const claude = "# Owner instructions\n\nText.\n"
	const agents = "# Other runtimes\n\nText.\n"
	params := map[string]any{"dir": ".persona/assistant", "claude_md": claude,
		"non_claude_instructions": nodeproto.AssistantInstructionVariants{Full: agents}}
	prepare := func() string {
		t.Helper()
		out, err := n.handle(t.Context(), "assistant.prepare", mustJSON(params))
		if err != nil {
			t.Fatal(err)
		}
		return out.(map[string]any)["cwd"].(string)
	}
	read := func(dir, name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cwd := prepare()
	if read(cwd, "CLAUDE.md") != claude || read(cwd, "AGENTS.md") != agents {
		t.Fatal("the default prepare changed instruction bytes")
	}
	pins := assistantwire.PinnedSkillSelection{Names: []string{"review", "persona-settings"}, Language: "en"} // settings_v2 omitted: provisioned
	params["pinned_skills"] = pins
	prepare()
	actual := strings.TrimPrefix(read(cwd, "CLAUDE.md"), claude)
	report := n.cliCapabilities(assistantwire.CLICapabilitiesRequest{Launcher: "codex", PinnedSkills: pins}).SkillSummaries
	if report == nil || len(actual) != report.Bytes || !strings.Contains(actual, "Check the change's behavior.") || !strings.Contains(actual, "reset any Persona setting.") ||
		strings.Contains(actual, "PRIVATE BODY") || read(cwd, "AGENTS.md") != agents+actual {
		t.Fatal("prepared instructions disagree with the redacted byte report")
	}
	delete(params, "pinned_skills")
	prepare()
	if read(cwd, "CLAUDE.md") != claude || read(cwd, "AGENTS.md") != agents {
		t.Fatal("unpinning did not restore the original instruction bytes")
	}
}
