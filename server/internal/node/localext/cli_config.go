package localext

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/pelletier/go-toml/v2"
)

type localMCPConfig struct {
	Servers  map[string]localMCPConfigEntry `json:"mcpServers" toml:"mcp_servers"`
	Projects map[string]struct {
		Servers  map[string]localMCPConfigEntry `json:"mcpServers"`
		Disabled []string                       `json:"disabledMcpServers"`
	} `json:"projects" toml:"-"`
}

type localMCPConfigEntry struct {
	Command   string         `json:"command" toml:"command"`
	URL       string         `json:"url" toml:"url"`
	ServerURL string         `json:"serverUrl" toml:"-"`
	HTTPURL   string         `json:"httpUrl" toml:"-"`
	Env       map[string]any `json:"env" toml:"env"`
	EnvVars   []any          `json:"-" toml:"env_vars"`
	Enabled   *bool          `json:"enabled" toml:"enabled"`
	Disabled  bool           `json:"disabled" toml:"-"`
}

// ReadCLIServers appends redacted settings entries, carrying project exclusions
// from the user config into the workspace config.
func ReadCLIServers(out *assistantwire.CLICapabilities, files []string, cwd string) {
	var disabled []string
	for _, file := range files {
		config, status := readCLIConfig[localMCPConfig](file, 8<<20)
		if status == assistantwire.CLIConfigRead {
			project := config.Projects[filepath.Clean(cwd)]
			disabled = append(disabled, project.Disabled...)
			servers := config.Servers
			if servers == nil {
				servers = make(map[string]localMCPConfigEntry, len(project.Servers))
			}
			for name, entry := range project.Servers {
				servers[name] = entry
			}
			for _, name := range slices.Sorted(maps.Keys(servers)) {
				server, ok := localMCPEntry(name, file, servers[name], disabled)
				if !ok {
					status = assistantwire.CLIConfigInvalid
					continue
				}
				out.Servers = append(out.Servers, server)
			}
		}
		switch status {
		case assistantwire.CLIConfigRead:
			if out.Status == assistantwire.CLICapabilitiesNoConfig {
				out.Status = assistantwire.CLICapabilitiesReady
			}
		case assistantwire.CLIConfigInvalid, assistantwire.CLIConfigUnreadable:
			out.Status = assistantwire.CLICapabilitiesPartial
		}
		out.Files = append(out.Files, assistantwire.CLIConfigFile{Path: file, Status: status})
	}
}

func readCLIConfig[T any](file string, maxConfigBytes int64) (*T, assistantwire.CLIConfigStatus) {
	info, err := os.Stat(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, assistantwire.CLIConfigMissing
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxConfigBytes {
		return nil, assistantwire.CLIConfigUnreadable
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, assistantwire.CLIConfigUnreadable
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil || int64(len(data)) > maxConfigBytes {
		return nil, assistantwire.CLIConfigUnreadable
	}
	config := new(T)
	if filepath.Ext(file) == ".toml" {
		err = toml.Unmarshal(data, config)
	} else {
		err = json.Unmarshal(data, &config)
	}
	if err != nil || config == nil {
		return nil, assistantwire.CLIConfigInvalid
	}
	return config, assistantwire.CLIConfigRead
}

func localMCPEntry(name, file string, entry localMCPConfigEntry, disabled []string) (assistantwire.LocalMCPServer, bool) {
	server := assistantwire.LocalMCPServer{Name: name, SourcePath: file, EnvKeys: []string{},
		Enabled: (entry.Enabled == nil || *entry.Enabled) && !entry.Disabled && !slices.Contains(disabled, name)}
	endpoint := cmp.Or(entry.URL, entry.ServerURL, entry.HTTPURL)
	switch {
	case endpoint != "" && entry.Command == "":
		server.Transport, server.URLHost = assistantwire.MCPHTTP, assistantwire.MCPURLHost(endpoint)
	case endpoint == "" && entry.Command != "":
		server.Transport, server.Command = assistantwire.MCPStdio, assistantwire.MCPCommandLabel(entry.Command)
	default:
		return server, false
	}
	for key := range entry.Env {
		if assistantwire.MCPEnvKey(key) {
			server.EnvKeys = append(server.EnvKeys, key)
		}
	}
	for _, item := range entry.EnvVars {
		key, _ := item.(string)
		if named, ok := item.(map[string]any); ok {
			// Codex accepts either an env name or a table giving its name and execution source.
			key, _ = named["name"].(string)
		}
		if assistantwire.MCPEnvKey(key) {
			server.EnvKeys = append(server.EnvKeys, key)
		}
	}
	slices.Sort(server.EnvKeys)
	server.EnvKeys = slices.Compact(server.EnvKeys)
	return server, name != ""
}

// CLICapabilities reads the settings inventory for one launcher.
func CLICapabilities(in assistantwire.CLICapabilitiesRequest, engine assistantwire.CLIEngine, home string, codexHome func() string, selection assistantskills.Selection) assistantwire.CLICapabilities {
	out := assistantwire.CLICapabilities{Launcher: in.Launcher, Engine: engine, Tools: assistantwire.CLIBuiltins(engine),
		Status: assistantwire.CLICapabilitiesNoConfig, Servers: []assistantwire.LocalMCPServer{}, Files: []assistantwire.CLIConfigFile{}}
	lang := i18n.Resolve(in.Language)
	for i, tool := range out.Tools {
		out.Tools[i].Description = i18n.T(lang, tool.DescriptionKey())
	}
	_, out.SkillSummaries = assistantskills.PinnedSection(in.PinnedSkills, selection)
	var files []string
	switch engine {
	case assistantwire.CLIClaude:
		files = append(files, filepath.Join(home, ".claude.json"))
		if filepath.IsAbs(in.Cwd) {
			files = append(files, filepath.Join(in.Cwd, ".mcp.json"))
		}
	case assistantwire.CLICodex:
		files = append(files, filepath.Join(codexHome(), "config.toml"))
	case assistantwire.CLIAgy:
		files = append(files, filepath.Join(home, ".gemini", "config", "mcp_config.json"))
	default:
		out.Status = assistantwire.CLICapabilitiesUnsupported
		out.Tools = []assistantwire.CLIBuiltinTool{}
	}
	ReadCLIServers(&out, files, in.Cwd)
	return out
}
