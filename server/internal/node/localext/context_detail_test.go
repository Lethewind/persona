package localext

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func contextFixture(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestContextDetailAgy(t *testing.T) {
	home := t.TempDir()
	src := ContextSources{
		Home:         home,
		Profile:      filepath.Join(home, ".gemini", "antigravity-cli"),
		AssistantDir: filepath.Join(home, ".persona", "assistant"),
		MemoryDir:    filepath.Join(home, ".claude", "memory"),
	}
	row := proto.Session{SessionID: "agy-abcd1234", Agent: "agy", Cwd: t.TempDir(), Assistant: true}
	contextFixture(t, src.Home, ".gemini/GEMINI.md", "global rules\nAPI_KEY=hidden\n"+src.Home+"/docs\n"+strings.Repeat("a", 18000))
	contextFixture(t, src.AssistantDir, "AGENTS.md", "assistant")
	contextFixture(t, src.MemoryDir, "MEMORY.md", "index\nsecret: hidden")
	contextFixture(t, src.Profile, "persona-supervision/abcd1234/AGENTS.md", "policy")
	contextFixture(t, row.Cwd, "GEMINI.md", "workspace\n\"env\": {\n\"foo\":\"hidden\"\n}")
	contextFixture(t, src.Profile, "mcp/docs/z.json", "hidden")
	contextFixture(t, src.Profile, "mcp/docs/a.json", "hidden")
	contextFixture(t, src.Profile, "mcp/docs/sk-hidden.json", "hidden")
	contextFixture(t, src.Profile, "builtin/skills/test/SKILL.md", "---\nname: plan\ndescription: >-\n  Workflow\n  notes\n---\nRead me\ntoken: hidden")
	if err := os.Symlink(filepath.Join(src.Home, ".gemini/GEMINI.md"), filepath.Join(row.Cwd, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	d, err := src.Collect(t.Context(), &row)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Rules) != 4 || !d.Rules[0].Truncated || len(d.Rules[0].Preview) > 16<<10 || d.Rules[2].Scope != "supervision" || d.MemoryIndex == nil {
		t.Fatalf("unexpected rules or memory: %d", len(d.Rules))
	}
	if len(d.Skills) != 1 || d.Skills[0].Name != "plan" || d.Skills[0].Description != "Workflow notes" || !strings.Contains(d.Skills[0].Preview, "Read me") || strings.HasPrefix(d.Skills[0].Preview, "---") {
		t.Fatal(d.Skills)
	}
	if len(d.MCPServers) != 1 || !slices.Equal(d.MCPServers[0].Lazy, []string{"a", "z"}) {
		t.Fatal(d.MCPServers)
	}
	b, _ := json.Marshal(d)
	if strings.Contains(string(b), "hidden") || strings.Contains(string(b), src.Home) {
		t.Fatal("unsanitized response")
	}
}

func TestContextDetailHomeSymlinksAndDedup(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	src := ContextSources{
		Home:         home,
		Profile:      filepath.Join(home, ".gemini", "antigravity-cli"),
		AssistantDir: filepath.Join(home, ".persona", "assistant"),
	}
	row := proto.Session{SessionID: "agy-sym", Agent: "agy", Cwd: src.AssistantDir, Assistant: true}
	contextFixture(t, home, "config/GEMINI.md", "linked global rules")
	contextFixture(t, home, "packs/my-skill/SKILL.md", "---\nname: my-skill\ndescription: Linked skill\n---\nBody")
	contextFixture(t, src.AssistantDir, ".claude/skills/persona-work/SKILL.md", "---\nname: persona-work\ndescription: Work skill\n---\nBody")
	contextFixture(t, outside, "escape/SKILL.md", "---\nname: escape\ndescription: Outside home\n---\nsecret")
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "skills"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src.AssistantDir, ".agents", "skills"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "config", "GEMINI.md"), filepath.Join(home, ".gemini", "GEMINI.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "packs", "my-skill"), filepath.Join(home, ".gemini", "skills", "my-skill")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "escape"), filepath.Join(home, ".gemini", "skills", "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(src.AssistantDir, ".claude", "skills", "persona-work"), filepath.Join(src.AssistantDir, ".agents", "skills", "persona-work")); err != nil {
		t.Fatal(err)
	}
	d, err := src.Collect(t.Context(), &row)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Rules) != 1 || !strings.Contains(d.Rules[0].Preview, "linked global rules") {
		t.Fatalf("expected symlinked global GEMINI.md, got %+v", d.Rules)
	}
	var names []string
	for _, s := range d.Skills {
		names = append(names, s.Scope+":"+s.Name)
	}
	if !slices.Equal(names, []string{"user:my-skill", "assistant:persona-work"}) {
		t.Fatalf("expected symlinked home skill + deduplicated assistant skill without outside escape, got %v", names)
	}
}

func TestContextDetailRejectsHomeLinksToNonDocuments(t *testing.T) {
	home := t.TempDir()
	profile := filepath.Join(home, ".codex")
	contextFixture(t, home, "private/config.json", "private data")
	for _, name := range []string{"AGENTS.md", "skills/example/SKILL.md", "memory/MEMORY.md"} {
		link := filepath.Join(profile, name)
		if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(home, "private", "config.json"), link); err != nil {
			t.Fatal(err)
		}
	}
	src := ContextSources{Home: home, Profile: profile, MemoryDir: filepath.Join(profile, "memory")}
	d, err := src.Collect(t.Context(), &proto.Session{Agent: "codex", Assistant: true})
	if err != nil || len(d.Rules) != 0 || len(d.Skills) != 0 || d.MemoryIndex != nil {
		t.Fatal("a link exposed a non-document file")
	}
}

func TestContextDetailProfiles(t *testing.T) {
	home := t.TempDir()
	src := ContextSources{Home: home, Profile: filepath.Join(home, ".codex")}
	row := proto.Session{SessionID: "s", Agent: "codex", Cwd: t.TempDir()}
	contextFixture(t, src.Profile, "config.toml", `[mcp_servers.notes]
enabled_tools = ["write","read"]
disabled_tools = ["write"]
[mcp_servers.notes.env]
PRIVATE="hidden"
[mcp_servers.off]
enabled=false`)
	contextFixture(t, src.Profile, "AGENTS.md", "rules")
	contextFixture(t, row.Cwd, ".agents/skills/docs/SKILL.md", "help")
	d, err := src.Collect(t.Context(), &row)
	if err != nil || len(d.Rules) != 1 || len(d.Skills) != 1 || len(d.MCPServers) != 1 || !d.MCPServers[0].ConfiguredOnly || !slices.Equal(d.MCPServers[0].Eager, []string{"read"}) {
		t.Fatal(d, err)
	}
	row.Agent = "claude"
	contextFixture(t, src.Profile, "CLAUDE.md", "profile rules")
	contextFixture(t, src.Profile, ".claude.json", `{"mcpServers":{"notes":{"tools":["configured"],"env":{"TOKEN":"hidden"}}}}`)
	src.Tools = []string{"mcp__docs__find", "mcp__docs__open", "mcp__docs__find"}
	src.Deferred = []string{"mcp__docs__open"}
	d, err = src.Collect(t.Context(), &row)
	if err != nil || len(d.Rules) != 1 || len(d.MCPServers) != 2 || !slices.Equal(d.MCPServers[0].Eager, []string{"find"}) || !slices.Equal(d.MCPServers[0].Lazy, []string{"open"}) || !slices.Equal(d.MCPServers[1].Eager, []string{"configured"}) {
		t.Fatal(d, err)
	}
}

func TestContextDetailEscapedBudget(t *testing.T) {
	home := t.TempDir()
	src := ContextSources{Home: home, Profile: filepath.Join(home, ".codex")}
	for i := range 130 {
		contextFixture(t, src.Profile, fmt.Sprintf("skills/skill%d/SKILL.md", i), "---\ndescription: '"+strings.Repeat("<", 512)+"'\n---\n"+strings.Repeat("&", 5000))
	}
	d, err := src.Collect(t.Context(), &proto.Session{Agent: "codex"})
	b, _ := json.Marshal(d)
	if err != nil || len(b) > 512<<10 || len(d.Skills) != 128 || !d.Truncated {
		t.Fatalf("response %d skills %d err %v", len(b), len(d.Skills), err)
	}
}

func TestContextDetailPrivacy(t *testing.T) {
	text := "Ordinary instructions\n[notes](/private/example/docs)\nC:\\Users\\example\\notes\nAPI_KEY=hidden\nenv:\n  project: hidden\n  child: hidden\n\n\"apiKey\": \"hidden\"\nBearer hidden\nEXAMPLE_VAR=hidden"
	got := cleanPreview(text)
	if !strings.Contains(got, "Ordinary instructions") || strings.Contains(got, "hidden") || strings.Contains(got, "example") {
		t.Fatal("private preview content")
	}
	rows := []proto.Session{{SessionID: "remote", SourceInstanceID: "remote"}, {SessionID: "old", Status: proto.StatusOffline}, {SessionID: "local"}}
	for _, id := range []string{"remote", "old", "missing", "", "local"} {
		if (ContextSession(rows, id, "remote") != nil) != (id == "local") {
			t.Fatal(id)
		}
	}
}
