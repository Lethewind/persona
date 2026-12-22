package localext

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ContextInventory shares bounded reads across sessions in a single list pass.
// Its zero value starts a fresh pass.
type ContextInventory struct {
	configs map[string]*localMCPConfig
	schemas map[string][]proto.ContextMCPServer
}

// Add fills missing inventory from the session's local profile, leaving runtime
// measurements and the original category totals intact.
func (p *ContextInventory) Add(s *proto.Session, home, profile string, tools []string, stat func(string) (os.FileInfo, error)) {
	b := s.ContextBreakdown()
	if b == nil {
		return
	}
	out := *b
	var rule, global, config string
	switch s.Agent {
	case "codex":
		rule, global = "AGENTS.md", profile
		if filepath.IsAbs(profile) {
			config = filepath.Join(profile, "config.toml")
		}
	case "claude":
		rule, global = "CLAUDE.md", profile
		if !s.Assistant && (profile == "" || filepath.IsAbs(profile)) {
			if profile == "" {
				global = filepath.Join(home, ".claude")
			}
			config = usagequota.ClaudeGlobalConfigPath(home, profile)
		}
		if len(out.MCPServers) == 0 && len(tools) > 0 {
			out.MCPServers = transcript.ContextMCPServers(tools, false)
		}
	case "agy":
		if len(out.MCPServers) == 0 && filepath.IsAbs(profile) {
			out.MCPServers = p.agySchemas(profile)
		}
		global = filepath.Join(home, ".gemini")
		rule = "GEMINI.md"
	default:
		return
	}
	if len(out.RuleSources) == 0 {
		for i, dir := range []string{s.Cwd, global} {
			if !filepath.IsAbs(dir) || i == 0 && dir == global {
				continue
			}
			info, err := stat(filepath.Join(dir, rule))
			if err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= 1<<20 {
				label := rule
				if dir == global {
					label = "global " + rule
				}
				out.RuleSources = append(out.RuleSources, proto.ContextRuleSource{Label: label, EstimatedTokens: transcript.EstimateTokens(info.Size())})
			}
		}
	}
	if len(out.MCPServers) == 0 && config != "" {
		out.MCPServers = p.configuredServers(config, s.Cwd)
	}
	if !out.Equal(b) {
		s.SetContextBreakdown(out.Sanitized())
	}
}

// Share the bounded config read across live sessions in the same list pass.
// A configured name alone provides no evidence of a tool count or token cost.
func (p *ContextInventory) configuredServers(path, cwd string) []proto.ContextMCPServer {
	cfg, ok := p.configs[path]
	if !ok {
		if p.configs == nil {
			p.configs = make(map[string]*localMCPConfig)
		}
		cfg, _ = readCLIConfig(path, 256<<10)
		p.configs[path] = cfg
	}
	if cfg == nil {
		return nil
	}
	project := cfg.Projects[filepath.Clean(cwd)]
	entries := cfg.Servers
	if len(project.Servers) > 0 {
		entries = make(map[string]localMCPConfigEntry)
		maps.Copy(entries, cfg.Servers)
		maps.Copy(entries, project.Servers)
	}
	var servers []proto.ContextMCPServer
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		if entry, valid := localMCPEntry(name, path, entries[name], project.Disabled); valid && entry.Enabled {
			servers = append(servers, proto.ContextMCPServer{Name: name, ConfiguredOnly: true})
			if len(servers) == proto.ContextInventoryLimit {
				break
			}
		}
	}
	return servers
}

// AGY lists lazy tool names in the prompt. The on-disk schemas themselves
// aren't resident. Read directory entries only, once per root per list pass.
func (p *ContextInventory) agySchemas(root string) []proto.ContextMCPServer {
	if cached, ok := p.schemas[root]; ok {
		return cached
	}
	if p.schemas == nil {
		p.schemas = make(map[string][]proto.ContextMCPServer)
	}
	dir := filepath.Join(root, "mcp")
	var servers []proto.ContextMCPServer
	for _, entry := range contextEntries(dir, proto.ContextInventoryLimit) {
		if !entry.IsDir() {
			continue
		}
		server := proto.ContextMCPServer{Name: entry.Name()}
		for _, tool := range contextEntries(filepath.Join(dir, entry.Name()), 256) {
			if name, ok := strings.CutSuffix(tool.Name(), ".json"); ok && tool.Type().IsRegular() && name != "" {
				server.LazyTools++
				server.EstimatedTokens += transcript.EstimateTokens(int64(len(name) + 1))
			}
		}
		if server.LazyTools > 0 {
			servers = append(servers, server)
		}
	}
	slices.SortFunc(servers, func(a, b proto.ContextMCPServer) int { return strings.Compare(a.Name, b.Name) })
	p.schemas[root] = servers
	return servers
}

func contextEntries(dir string, limit int) []os.DirEntry {
	f, err := os.Open(dir)
	if err != nil {
		return nil
	}
	defer f.Close()
	entries, _ := f.ReadDir(limit)
	return entries
}
