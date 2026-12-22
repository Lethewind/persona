package localext

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"gopkg.in/yaml.v3"
)

// ContextSources stays on the node. Only ContextDetail crosses the wire.
type ContextSources struct {
	Home, Profile, AssistantDir, MemoryDir string
	Tools, Deferred                        []string
}

type ContextDetail struct {
	Rules       []contextDocument `json:"rules"`
	Skills      []contextDocument `json:"skills"`
	MCPServers  []contextServer   `json:"mcp_servers"`
	MemoryIndex *contextDocument  `json:"memory_index,omitempty"`
	Truncated   bool              `json:"truncated,omitempty"`
}

type contextDocument struct {
	ID              string `json:"id"`
	Label           string `json:"label"`
	Scope           string `json:"scope"`
	Name            string `json:"name,omitempty"`
	Description     string `json:"description,omitempty"`
	EstimatedTokens int    `json:"estimated_tokens"`
	Preview         string `json:"preview"`
	Truncated       bool   `json:"truncated"`
}

type contextServer struct {
	proto.ContextMCPServer
	Eager []string `json:"eager_tool_names"`
	Lazy  []string `json:"lazy_tool_names"`
}

// The shared sanitizer masks credentials in prose and URLs. Also remove
// environment assignments and local paths, including those in Markdown links.
var privatePath = lazyre.New(`(?m)(^|[^\pL\pN_./-])(?:[A-Za-z]:[\\/]|/)[^\s"'<>\x60)\]]+`)
var envBlock = lazyre.New(`(?im)["']?\b(?:env|environment)\b["']?[ \t]*[:=][ \t]*(?:\{[^}]*\}?|\n(?:[ \t]+[^\n]*\n?)*)`)
var privateSetting = lazyre.New(`(?i)(?:\b(?:env|environment|token|secret|password|api[_-]?key|authorization|cookie)\b["']?\s*[:=]|\b[A-Z_][A-Z0-9_]*_(?:TOKEN|KEY|SECRET|PASSWORD)\s*[:=]|\bexport\s+\w+=|\b(?:gh[pousr]_|sk-|github_pat_)\w+)|\b[A-Z_][A-Z_0-9]+=`)

func cleanPreview(text string) string {
	text, err := transcript.SanitizeShareText(text)
	if err != nil {
		return ""
	}
	text = envBlock.ReplaceAllString(text, "…")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if privateSetting.MatchString(line) {
			lines[i] = "…"
		}
	}
	return privatePath.ReplaceAllString(strings.Join(lines, "\n"), "${1}~/…")
}

func cutPreview(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// Read only an explicitly named regular file beneath the selected directory.
// In particular a repository cannot point AGENTS.md at another file on the host.
func readDocument(root, rel, scope string, limit int) *contextDocument {
	if !filepath.IsAbs(root) {
		return nil
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer dir.Close()
	info, err := dir.Lstat(rel)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil
	}
	f, err := dir.Open(rel)
	if err != nil {
		return nil
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit+1)))
	if err != nil || slices.Contains(b, byte(0)) {
		return nil
	}
	text := strings.ToValidUTF8(string(b), "")
	clean := cleanPreview(text)
	label := filepath.Base(rel)
	return &contextDocument{
		ID: scope + "-" + label, Label: label, Scope: scope,
		EstimatedTokens: transcript.EstimateTokens(min(info.Size(), 1<<30)),
		Preview:         cutPreview(clean, limit), Truncated: len(b) > limit || len(clean) > limit,
	}
}

// Owner-managed rules and skills can be links. Resolve the destination
// before opening it and reuse the rooted regular-file checks. A link to a
// credential file is unsafe even when that file lives in the same home.
func readHomeDocument(home, root, rel, scope string, limit int) *contextDocument {
	if !filepath.IsAbs(home) || !filepath.IsAbs(root) {
		return nil
	}
	path := filepath.Join(root, rel)
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil
	}
	if target == path {
		return readDocument(root, rel, scope, limit)
	}
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil
	}
	relative, err := filepath.Rel(realHome, target)
	if err != nil || !filepath.IsLocal(relative) {
		return nil
	}
	label := filepath.Base(rel)
	if !strings.EqualFold(filepath.Base(target), label) {
		if label == "SKILL.md" || label == MemoryIndexName || !strings.EqualFold(filepath.Ext(target), ".md") {
			return nil
		}
	}
	doc := readDocument(realHome, relative, scope, limit)
	if doc != nil {
		doc.Label = label
		doc.ID = scope + "-" + label
	}
	return doc
}

func (src ContextSources) Collect(ctx context.Context, s *proto.Session) (*ContextDetail, error) {
	d := &ContextDetail{Rules: []contextDocument{}, Skills: []contextDocument{}, MCPServers: []contextServer{}}
	if !filepath.IsAbs(src.Home) {
		return d, nil
	}
	cwd := s.Cwd
	isAssistant := s.Assistant || (src.AssistantDir != "" && cwd != "" && filepath.Clean(cwd) == filepath.Clean(src.AssistantDir))
	scope := "workspace"
	if isAssistant {
		scope = "assistant"
	}
	rule := func(root, rel, scope string) {
		var doc *contextDocument
		if scope == "workspace" {
			doc = readDocument(root, rel, scope, 16<<10)
		} else {
			doc = readHomeDocument(src.Home, root, rel, scope, 16<<10)
		}
		if doc != nil {
			d.Rules = append(d.Rules, *doc)
		}
	}
	seenSkills := map[string]bool{}
	addSkills := func(root, rel, scope string) {
		d.skills(ctx, src.Home, root, rel, scope, seenSkills)
	}
	var configs []string
	switch s.Agent {
	case "agy":
		global := filepath.Join(src.Home, ".gemini")
		rule(global, "GEMINI.md", "global")
		if isAssistant && src.AssistantDir != cwd {
			rule(src.AssistantDir, "AGENTS.md", "assistant")
			addSkills(src.AssistantDir, ".agents/skills", "assistant")
			addSkills(src.AssistantDir, ".claude/skills", "assistant")
		}
		if isAssistant && cwd != src.AssistantDir {
			scope = "workspace"
		}
		if conv, _, ok := agyswarm.ExtractConversationID(s.SessionID, s.SourceInstanceID); ok && isAssistant {
			policies := filepath.Join(src.Profile, "persona-supervision")
			if filepath.Join(policies, conv) == cwd {
				scope = "supervision"
			} else {
				rule(policies, filepath.Join(conv, "AGENTS.md"), "supervision")
			}
		}
		rule(cwd, "AGENTS.md", scope)
		if cwd != global {
			rule(cwd, "GEMINI.md", scope)
		}
		addSkills(global, "skills", "user")
		addSkills(src.Profile, "builtin/skills", "builtin")
		addSkills(cwd, ".agents/skills", scope)
		addSkills(cwd, ".claude/skills", scope)
	case "codex":
		rule(src.Profile, "AGENTS.md", "global")
		if cwd != src.Profile {
			rule(cwd, "AGENTS.md", scope)
		}
		addSkills(src.Profile, "skills", "user")
		addSkills(src.Profile, "skills/.system", "builtin")
		addSkills(cwd, ".agents/skills", scope)
		configs = []string{filepath.Join(src.Profile, "config.toml")}
	case "claude":
		global := cmp.Or(src.Profile, filepath.Join(src.Home, ".claude"))
		rule(global, "CLAUDE.md", "global")
		if cwd != global {
			rule(cwd, "CLAUDE.md", scope)
		}
		addSkills(global, "skills", "user")
		addSkills(cwd, ".claude/skills", scope)
		configs = []string{usagequota.ClaudeGlobalConfigPath(src.Home, src.Profile), filepath.Join(cwd, ".mcp.json")}
	default:
		return d, nil
	}
	if isAssistant {
		d.MemoryIndex = readHomeDocument(src.Home, src.MemoryDir, MemoryIndexName, "assistant", 8<<10)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.servers(src, s, configs)
	d.limitResponse()
	return d, ctx.Err()
}

// Charge JSON escaping as well as text bytes. Keep the index searchable
// when bodies do not fit, leaving room for the response truncation marker.
func (d *ContextDetail) limitResponse() {
	raw, _ := json.Marshal(d)
	if over := len(raw) - proto.ContextDetailLimit; over > 0 {
		d.Truncated = true
		over += 32
		trim := func(doc *contextDocument) {
			if over <= 0 || doc == nil {
				return
			}
			encoded, _ := json.Marshal(doc.Preview)
			over -= len(encoded) - 2
			doc.Preview = ""
			doc.Truncated = true
		}
		for i := len(d.Skills) - 1; i >= 0 && over > 0; i-- {
			trim(&d.Skills[i])
		}
		for i := len(d.Skills) - 1; i >= 0 && over > 0; i-- {
			encoded, _ := json.Marshal(d.Skills[i].Description)
			over -= len(encoded) - 2
			d.Skills[i].Description = ""
		}
		trim(d.MemoryIndex)
		for i := len(d.Rules) - 1; i >= 0 && over > 0; i-- {
			trim(&d.Rules[i])
		}
	}
}

func (d *ContextDetail) skills(ctx context.Context, home, root, rel, scope string, seen map[string]bool) {
	if !filepath.IsAbs(root) {
		return
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer dir.Close()
	f, err := dir.Open(filepath.FromSlash(rel))
	if err != nil {
		return
	}
	defer f.Close()
	entries, _ := f.ReadDir(256)
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	allowSymlink := scope != "workspace"
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		if len(d.Skills) >= 128 {
			d.Truncated = true
			return
		}
		isLink := allowSymlink && entry.Type()&os.ModeSymlink != 0
		if (!entry.IsDir() && !isLink) || !proto.ValidContextIdentifier(entry.Name()) || privateSetting.MatchString(entry.Name()) {
			continue
		}
		var doc *contextDocument
		if allowSymlink {
			doc = readHomeDocument(home, root, filepath.Join(rel, entry.Name(), "SKILL.md"), scope, 4<<10)
		} else {
			doc = readDocument(root, filepath.Join(rel, entry.Name(), "SKILL.md"), scope, 4<<10)
		}
		if doc == nil {
			continue
		}
		var meta struct{ Name, Description string }
		if rest, ok := strings.CutPrefix(doc.Preview, "---\n"); ok {
			if front, body, ok := strings.Cut(rest, "\n---"); ok {
				_ = yaml.Unmarshal([]byte(front), &meta)
				doc.Preview = strings.TrimLeft(body, "\r\n")
			}
		}
		doc.Name = entry.Name()
		if proto.ValidContextIdentifier(meta.Name) && !privateSetting.MatchString(meta.Name) {
			doc.Name = meta.Name
		}
		key := scope + "\x00" + doc.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		doc.Label = doc.Name
		doc.ID = scope + "-" + strings.ReplaceAll(rel, "/", "-") + "-" + entry.Name()
		doc.Description = cutPreview(cleanPreview(strings.TrimSpace(meta.Description)), 512)
		// The catalog injects metadata. The body is read only when invoked.
		doc.EstimatedTokens = transcript.EstimateTokens(int64(len(doc.Name) + len(doc.Description)))
		d.Skills = append(d.Skills, *doc)
	}
}

func (d *ContextDetail) servers(src ContextSources, s *proto.Session, configs []string) {
	byName := map[string]*contextServer{}
	server := func(name string) *contextServer {
		if !proto.ValidContextIdentifier(name) || privateSetting.MatchString(name) {
			return nil
		}
		if byName[name] == nil {
			if len(byName) >= proto.ContextInventoryLimit {
				d.Truncated = true
				return nil
			}
			byName[name] = &contextServer{ContextMCPServer: proto.ContextMCPServer{Name: name}, Eager: []string{}, Lazy: []string{}}
		}
		return byName[name]
	}
	if s.Agent == "agy" && filepath.IsAbs(src.Profile) {
		visitSchemas(src.Profile, func(summary proto.ContextMCPServer, names []string) {
			if m := server(summary.Name); m != nil {
				m.Lazy = names
			}
		}, true)
	}
	for i, tools := range [][]string{src.Tools, src.Deferred} {
		for _, name := range tools[:min(1024, len(tools))] {
			rest, ok := strings.CutPrefix(name, "mcp__")
			host, tool, found := strings.Cut(rest, "__")
			if !ok || !found || !proto.ValidContextIdentifier(tool) {
				continue
			}
			if m := server(host); m != nil {
				if i == 0 {
					m.Eager = append(m.Eager, tool)
				} else {
					m.Lazy = append(m.Lazy, tool)
				}
			}
		}
	}
	var inv ContextInventory
	for _, path := range configs {
		if !filepath.IsAbs(path) {
			continue
		}
		if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		inv.visitConfigured(path, s.Cwd, func(name string, c inventoryEntry) {
			m := server(name)
			if m == nil || len(m.Eager)+len(m.Lazy) > 0 {
				return
			}
			m.ConfiguredOnly = true
			enabled := c.EnabledTools
			if len(enabled) == 0 {
				enabled = c.Tools
			}
			for _, tool := range enabled[:min(256, len(enabled))] {
				if !slices.Contains(c.DisabledTools, tool) {
					m.Eager = append(m.Eager, tool)
				}
			}
			m.Lazy = c.LazyTools[:min(len(c.LazyTools), 256)]
		})
	}
	budget := 128 << 10
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		m := byName[name]
		catalog := func(tools, exclude []string) []string {
			slices.Sort(tools)
			names := []string{}
			for _, tool := range slices.Compact(tools) {
				if !proto.ValidContextIdentifier(tool) || privateSetting.MatchString(tool) || slices.Contains(exclude, tool) {
					continue
				}
				if budget < len(tool)+3 {
					d.Truncated = true
					break
				}
				budget -= len(tool) + 3
				names = append(names, tool)
				if !m.ConfiguredOnly {
					m.EstimatedTokens += transcript.EstimateTokens(int64(len(tool) + 1))
				}
			}
			return names
		}
		m.Lazy = catalog(m.Lazy, nil)
		m.Eager = catalog(m.Eager, m.Lazy)
		m.EagerTools, m.LazyTools = len(m.Eager), len(m.Lazy)
		d.MCPServers = append(d.MCPServers, *m)
	}
}

// ContextSession only accepts a live, local, explicitly listed session.
func ContextSession(rows []proto.Session, id, remote string) *proto.Session {
	for i := range rows {
		s := &rows[i]
		if id != "" && s.SessionID == id && s.Status != proto.StatusOffline && s.SourceInstanceID != remote {
			return s
		}
	}
	return nil
}
