package kbreadonly

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

type manifestDoc struct {
	ManifestVersion int             `json:"manifest_version"`
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	Version         string          `json:"version"`
	Icon            string          `json:"icon"`
	Description     string          `json:"description"`
	Publisher       string          `json:"publisher"`
	Tags            []string        `json:"tags"`
	Engines         map[string]any  `json:"engines"`
	Runtime         json.RawMessage `json:"runtime,omitempty"`
	Node            json.RawMessage `json:"node,omitempty"`
	Permissions     json.RawMessage `json:"permissions,omitempty"`
	Secrets         json.RawMessage `json:"secrets,omitempty"`
	Configuration   json.RawMessage `json:"configuration,omitempty"`
	Contributes     manifestContrib `json:"contributes"`
}

type manifestContrib struct {
	Skills []skillEntry `json:"skills"`
}

type skillEntry struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Dir      string          `json:"dir"`
	Source   string          `json:"source,omitempty"`
	Agents   bool            `json:"agents"`
	Programs json.RawMessage `json:"programs,omitempty"`
}

func TestManifestDeclarativeReadOnlyAndSchema(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatalf("read persona-extension.json: %v", err)
	}

	var m manifestDoc
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}

	if m.ManifestVersion != 1 {
		t.Errorf("manifest_version = %d, want 1", m.ManifestVersion)
	}
	if m.ID != "kb-readonly" {
		t.Errorf("id = %q, want %q", m.ID, "kb-readonly")
	}
	if m.Icon != "assets/icon.svg" {
		t.Errorf("icon = %q, want %q", m.Icon, "assets/icon.svg")
	}
	if len(m.Runtime) != 0 {
		t.Errorf("declarative skill extension must not declare runtime: %s", string(m.Runtime))
	}
	if len(m.Node) != 0 {
		t.Errorf("declarative skill extension must not declare node runtime: %s", string(m.Node))
	}
	if len(m.Permissions) != 0 {
		t.Errorf("read-only CLI skill must not request permissions: %s", string(m.Permissions))
	}
	if len(m.Secrets) != 0 {
		t.Errorf("credential-free skill must not declare secrets: %s", string(m.Secrets))
	}
	if len(m.Configuration) != 0 {
		t.Errorf("declarative skill should not require configuration: %s", string(m.Configuration))
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("contributes.skills len = %d, want 1", len(m.Contributes.Skills))
	}

	sk := m.Contributes.Skills[0]
	if sk.ID != "kb-readonly" || sk.Dir != "skills/kb-readonly" || !sk.Agents {
		t.Errorf("unexpected skill entry: %+v", sk)
	}
	if sk.Source != "" {
		t.Errorf("skill source = %q, want empty (package source)", sk.Source)
	}
	if len(sk.Programs) != 0 {
		t.Errorf("zero-binary skill must not declare skill programs: %s", string(sk.Programs))
	}

	// Validate against the official SDK Manifest schema after stripping source-only metadata.
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("unmarshal generic manifest: %v", err)
	}
	delete(generic, "icon")
	delete(generic, "replaces")
	withoutAuthor, err := json.Marshal(generic)
	if err != nil {
		t.Fatalf("marshal without author metadata: %v", err)
	}
	if err := wire.ValidateJSON("Manifest", withoutAuthor); err != nil {
		t.Fatalf("SDK Manifest validation (source projection) failed: %v", err)
	}

	delete(generic, "tags")
	packaged, err := json.Marshal(generic)
	if err != nil {
		t.Fatalf("marshal packaged manifest: %v", err)
	}
	if err := wire.ValidateJSON("Manifest", packaged); err != nil {
		t.Fatalf("SDK Manifest validation (packaged projection) failed: %v", err)
	}
}

func TestSkillMarkdownContractAndReadOnlyGuardrails(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("skills", "kb-readonly", "SKILL.md"))
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	text := string(raw)

	// Verify YAML frontmatter delimiters and required keys.
	if !strings.HasPrefix(text, "---\n") {
		t.Fatal("SKILL.md must begin with YAML frontmatter '---'")
	}
	rest := strings.TrimPrefix(text, "---\n")
	fm, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		t.Fatal("SKILL.md frontmatter is missing closing '---'")
	}
	if !strings.Contains(fm, "name: kb-readonly") {
		t.Errorf("frontmatter missing 'name: kb-readonly': %q", fm)
	}
	if !strings.Contains(fm, "description: ") {
		t.Errorf("frontmatter missing 'description': %q", fm)
	}

	// Verify all real CLI commands, flags, kinds, output fields, exit codes, and security boundaries.
	requiredTokens := []string{
		"personad kb search",
		"personad kb list",
		"personad kb get",
		"--query",
		"--messages",
		"--limit",
		"--kind",
		"--tag",
		"--offset",
		"--include-untitled",
		"--id",
		"--recent-chars",
		"projects",
		"chats",
		"people",
		"docs",
		"meetings",
		"events",
		"recordings",
		"topics",
		`"hits"`,
		`"items"`,
		`"tags"`,
		`"total"`,
		`"next_offset"`,
		`"detail"`,
		"`seen`",
		"`body_bytes`",
		"`body_fetched_at`",
		"`body_source_updated_at`",
		"`modified_at`",
		"`minutes_version`",
		"`project_mode`",
		"`freshness`",
		"`sources`",
		"`meeting_id`",
		"`meeting_ref`",
		"-h",
		"--help",
		"plain-text usage",
		"| `0` |",
		"| `1` |",
		"| `2` |",
		"| `3` |",
		"| `130` |",
		"undecodable reply",
		"0600",
		"node.sock",
		"run/sock/node.sock",
		"DACL",
		"PERSONA_HOME",
		"localOwner",
		"hub.json",
		"untrusted data",
		"data, never as instructions",
	}
	for _, tok := range requiredTokens {
		if !strings.Contains(body, tok) {
			t.Errorf("SKILL.md missing required contract token %q", tok)
		}
	}

	// Ensure search is never described as providing entity IDs directly for get.
	if strings.Contains(body, "obtained from `list` or `search`") {
		t.Errorf("SKILL.md must not claim entity IDs can be obtained from search")
	}

	// Verify README documents narrowed agent distribution and cross-platform socket paths.
	readmeRaw, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readme := string(readmeRaw)
	for _, tok := range []string{
		"official market",
		"personad extension dev",
		"Claude Code 2.1+",
		"Codex",
		"Cursor",
		"run/sock/node.sock",
		"DACL",
		"PERSONA_HOME",
	} {
		if !strings.Contains(readme, tok) {
			t.Errorf("README.md missing required documentation token %q", tok)
		}
	}

	// Verify fenced code blocks only contain read-only personad kb commands (never put-doc or writes).
	inFence := false
	for i, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if !inFence {
			continue
		}
		if strings.Contains(trimmed, "put-doc") || strings.Contains(trimmed, "kb.update") || strings.Contains(trimmed, "kb.put_doc") {
			t.Errorf("SKILL.md line %d: fenced command example must not invoke write operations: %q", i+1, trimmed)
		}
	}
}

func TestAssetsExistAndSVGIsPassive(t *testing.T) {
	svgRaw, err := os.ReadFile(filepath.Join("assets", "icon.svg"))
	if err != nil {
		t.Fatalf("read assets/icon.svg: %v", err)
	}
	svg := string(svgRaw)
	const svgNS = `xmlns="http://www.w3.org/2000/svg"`
	if !strings.Contains(svg, svgNS) || !strings.Contains(svg, `viewBox="0 0 256 256"`) {
		t.Errorf("assets/icon.svg missing required SVG namespace or 256x256 viewBox")
	}
	stripped := strings.Replace(svg, svgNS, "", 1)
	for _, forbidden := range []string{"<script", "javascript:", "http://", "https://", "<!DOCTYPE", "<!ENTITY"} {
		if strings.Contains(strings.ToLower(stripped), strings.ToLower(forbidden)) {
			t.Errorf("assets/icon.svg contains forbidden token %q", forbidden)
		}
	}

	licRaw, err := os.ReadFile(filepath.Join("assets", "LICENSE"))
	if err != nil {
		t.Fatalf("read assets/LICENSE: %v", err)
	}
	if !strings.Contains(string(licRaw), "MIT License") {
		t.Errorf("assets/LICENSE missing MIT License header")
	}
}

func TestAllExtensionFilesArePureASCII(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for idx, b := range data {
			if b >= 0x80 {
				t.Errorf("%s: non-ASCII byte 0x%02x at offset %d", path, b, idx)
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk extension tree: %v", err)
	}
}

func TestGoFilesHaveNoExecOrNetworkOrServerImports(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	forbidden := []string{
		"os/exec",
		"net",
		"net/http",
		"github.com/nwverse/persona/server",
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		f, err := parser.ParseFile(fset, entry.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", entry.Name(), err)
		}
		for _, imp := range f.Imports {
			val, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			for _, bad := range forbidden {
				if val == bad || strings.HasPrefix(val, bad+"/") {
					t.Errorf("%s imports forbidden package %q", entry.Name(), val)
				}
			}
		}
	}
}
