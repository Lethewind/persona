package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/compat"
)

// Agent starts inherit the CLI's own user/project MCP registrations unless the launch isolates them. The policy below
// is node-local and owner-controlled on purpose: a repository or a task prompt must not be able to grant itself MCP
// servers. A launcher rule names the launcher a task explicitly chose; a workspace rule names the canonical directory
// the task runs in. Existing sessions keep the policy recorded in their session state when they resume.
const (
	agentMCPolicyFile = "agent-mcp-policy.json"

	agentMCPPersonaOnly = "persona_only"
	agentMCPAllowlist   = "allowlist"
	agentMCPInherit     = "inherit"

	maxAgentMCPolicyBytes = 64 << 10
	maxAgentMCPRules      = 128
	maxAgentMCPServers    = 64
	maxClaudeMCPFileBytes = 8 << 20
	maxClaudeMCPEntry     = 64 << 10
)

// agentMCPPolicy is one launch's exposure of third-party MCP configuration. nil on an older session means the
// historical behavior (inherit), not persona-only. The shape lives in the execution-domain core as herdr.MCPPolicy
// (an alias to its unexported record); the node keeps this name so its policy file and helpers are unchanged.
type agentMCPPolicy = herdr.MCPPolicy

// agentMCPolicyFileConfig is the optional agent-mcp-policy.json in the Node directory. An absent file keeps the
// secure default for newly started sessions; an explicit {"default":{"mode":"inherit"}} preserves the old behavior
// for every new session.
type agentMCPolicyFileConfig struct {
	Default    agentMCPPolicy            `json:"default"`
	Launchers  map[string]agentMCPPolicy `json:"launchers,omitempty"`
	Workspaces []agentMCPWorkspaceRule   `json:"workspaces,omitempty"`
}

// agentMCPWorkspaceRule applies to cwd and its descendants. The longest matching prefix wins over launcher and
// default rules.
type agentMCPWorkspaceRule struct {
	Prefix  string   `json:"prefix"`
	Mode    string   `json:"mode,omitempty"`
	Servers []string `json:"servers,omitempty"`
}

func cloneAgentMCPPolicy(p *agentMCPPolicy) *agentMCPPolicy { return herdr.CloneMCPPolicy(p) }

func normalizeAgentMCPPolicy(p *agentMCPPolicy) error {
	if p.Mode == "" {
		p.Mode = agentMCPPersonaOnly
	}
	switch p.Mode {
	case agentMCPPersonaOnly, agentMCPInherit:
		if len(p.Servers) != 0 {
			return fmt.Errorf("agent MCP policy: mode %s cannot name servers", p.Mode)
		}
	case agentMCPAllowlist:
		if len(p.Servers) > maxAgentMCPServers {
			return fmt.Errorf("agent MCP policy: more than %d allowed servers", maxAgentMCPServers)
		}
	default:
		return fmt.Errorf("agent MCP policy: unknown mode %q", p.Mode)
	}
	seen := make(map[string]bool, len(p.Servers))
	for _, name := range p.Servers {
		if !validAgentMCPName(name) {
			return fmt.Errorf("agent MCP policy: invalid server name %q", name)
		}
		if seen[name] {
			return fmt.Errorf("agent MCP policy: duplicate server name %q", name)
		}
		seen[name] = true
	}
	sort.Strings(p.Servers)
	return nil
}

// validAgentMCPName deliberately accepts only the ASCII server-name characters Claude Code can put in an MCP
// namespace. It never matches a path or a shell fragment.
func validAgentMCPName(name string) bool {
	if name == "" || len(name) > 128 || name == "." || name == ".." || strings.Contains(name, "__") || compat.IsMCPServer(name) {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' {
			continue
		}
		return false
	}
	return true
}

func loadAgentMCPolicyConfig(path, home string) (agentMCPolicyFileConfig, error) {
	var cfg agentMCPolicyFileConfig
	cfg.Default.Mode = agentMCPPersonaOnly
	if path == "" {
		return cfg, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return cfg, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxAgentMCPolicyBytes {
		return cfg, fmt.Errorf("%s is not a regular policy file within %d bytes", path, maxAgentMCPolicyBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxAgentMCPolicyBytes+1))
	if err != nil {
		return cfg, err
	}
	if len(data) > maxAgentMCPolicyBytes {
		return cfg, fmt.Errorf("%s is too large", path)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, err
	}
	if err := normalizeAgentMCPPolicy(&cfg.Default); err != nil {
		return cfg, err
	}
	if len(cfg.Launchers) > maxAgentMCPRules {
		return cfg, fmt.Errorf("agent MCP policy: more than %d launcher rules", maxAgentMCPRules)
	}
	for launcher, policy := range cfg.Launchers {
		if launcher == "" || len(launcher) > 128 || strings.ContainsAny(launcher, "\x00\r\n") {
			return cfg, fmt.Errorf("agent MCP policy: invalid launcher name")
		}
		if err := normalizeAgentMCPPolicy(&policy); err != nil {
			return cfg, fmt.Errorf("launcher %q: %w", launcher, err)
		}
		cfg.Launchers[launcher] = policy
	}
	if len(cfg.Workspaces) > maxAgentMCPRules {
		return cfg, fmt.Errorf("agent MCP policy: more than %d workspace rules", maxAgentMCPRules)
	}
	for i := range cfg.Workspaces {
		rule := &cfg.Workspaces[i]
		rule.Prefix = expandAgentMCPHome(rule.Prefix, home)
		if !filepath.IsAbs(rule.Prefix) {
			return cfg, fmt.Errorf("agent MCP policy: workspace prefix %q must be absolute", rule.Prefix)
		}
		rule.Prefix = canonicalAgentMCPPath(rule.Prefix)
		policy := agentMCPPolicy{Mode: rule.Mode, Servers: rule.Servers}
		if err := normalizeAgentMCPPolicy(&policy); err != nil {
			return cfg, fmt.Errorf("workspace %q: %w", rule.Prefix, err)
		}
		rule.Mode, rule.Servers = policy.Mode, policy.Servers
	}
	return cfg, nil
}

func expandAgentMCPHome(path, home string) string {
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		return filepath.Join(home, path[2:])
	}
	return path
}

func canonicalAgentMCPPath(path string) string {
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	// Resolve the nearest existing ancestor and keep the not-yet-created tail: a workspace rule must also match a
	// task directory that is about to be created under a symlinked home or temporary root.
	var missing []string
	for current := path; ; current = filepath.Dir(current) {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			path = resolved
			for i := len(missing) - 1; i >= 0; i-- {
				path = filepath.Join(path, missing[i])
			}
			break
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		missing = append(missing, filepath.Base(current))
	}
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	return path
}

func agentMCPPathWithin(prefix, target string) bool {
	if prefix == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(prefix, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (cfg agentMCPolicyFileConfig) policyFor(launcher, cwd string) agentMCPPolicy {
	if cwd != "" {
		canonical := canonicalAgentMCPPath(cwd)
		best := -1
		var selected *agentMCPWorkspaceRule
		for i := range cfg.Workspaces {
			rule := &cfg.Workspaces[i]
			if !agentMCPPathWithin(rule.Prefix, canonical) {
				continue
			}
			if len(rule.Prefix) > best {
				best = len(rule.Prefix)
				selected = rule
			}
		}
		if selected != nil {
			return agentMCPPolicy{Mode: selected.Mode, Servers: append([]string(nil), selected.Servers...)}
		}
	}
	if policy, ok := cfg.Launchers[launcher]; ok {
		return agentMCPPolicy{Mode: policy.Mode, Servers: append([]string(nil), policy.Servers...)}
	}
	return agentMCPPolicy{Mode: cfg.Default.Mode, Servers: append([]string(nil), cfg.Default.Servers...)}
}

func (n *Node) configuredAgentMCPPolicy(launcher, cwd string) agentMCPPolicy {
	path := ""
	if n.dir != "" {
		path = filepath.Join(n.dir, agentMCPolicyFile)
	}
	cfg, err := loadAgentMCPolicyConfig(path, n.home)
	if err != nil {
		// A broken policy must never widen exposure. Persona-only still starts; the log names the file and the
		// validation problem but no server environment or secret.
		n.logf("agent MCP policy: %v; using persona_only", err)
		return agentMCPPolicy{Mode: agentMCPPersonaOnly}
	}
	return cfg.policyFor(launcher, cwd)
}

// agentMCPolicyForStart keeps a resumed session on what it started with. A row from before this field existed and
// with a real Persona launcher/start record keeps inheriting. resume == "" is always a new process for this policy
// purpose, even when async start reserved the id and wrote an initial row first; an external CLI placeholder row
// (ExternalResume with no launcher) is likewise not an old Persona session, so its resume uses the configured default.
func (n *Node) agentMCPolicyForStart(id, resume, launcher, cwd string) *agentMCPPolicy {
	if n.state != nil && id != "" {
		if previous, ok := n.state.get(id); ok {
			if previous.MCPPolicy != nil {
				return cloneAgentMCPPolicy(previous.MCPPolicy)
			}
			if resume != "" && previous.Launcher != "" || resume != "" && !previous.ExternalResume && !previous.StartedAt.IsZero() {
				return nil
			}
		}
	}
	policy := n.configuredAgentMCPPolicy(launcher, cwd)
	return &policy
}

// agentMCPGlobalConfigFile resolves the launcher's actual Claude global config. A pinned profile is explicit. For a
// discovered launcher, claudeConfigPathForDir applies the default-directory rules (~/.claude.json when CLAUDE_CONFIG_DIR
// is unset, <dir>/.claude.json for a non-default or explicitly pinned profile) and refuses to guess when both default
// spellings exist and are ambiguous. An unresolved non-claude launcher gets no user-level file rather than another
// profile's definitions.
func (n *Node) agentMCPGlobalConfigFile(ctx context.Context, launcher, pinned string) string {
	if pinned != "" && filepath.IsAbs(pinned) {
		return filepath.Join(pinned, ".claude.json")
	}
	dir, ok := n.launcherClaudeDir(ctx, launcher)
	if !ok || dir == "" {
		if launcher == "claude" {
			return filepath.Join(n.home, ".claude.json")
		}
		return ""
	}
	return n.claudeConfigPathForDir(dir)
}

// withResolvedConfigFile records the source profile for an allowlist before the policy is persisted in session state.
// Later resumes and herdr restore commands then read the same definitions without probing the launcher again.
func (n *Node) withResolvedConfigFile(ctx context.Context, policy *agentMCPPolicy, launcher, pinned string) *agentMCPPolicy {
	if policy == nil || policy.Mode != agentMCPAllowlist || policy.ConfigFile != nil {
		return policy
	}
	path := n.agentMCPGlobalConfigFile(ctx, launcher, pinned)
	policy.ConfigFile = &path
	return policy
}

// forkMCPPolicy carries the source exposure into a branch or side chat. A recorded old session keeps nil (legacy
// inherit); an unrecorded external source gets the configured default for the launcher and directory.
func (n *Node) forkMCPPolicy(recorded bool, source *agentMCPPolicy, launcher, cwd string) *agentMCPPolicy {
	if recorded {
		return cloneAgentMCPPolicy(source)
	}
	policy := n.configuredAgentMCPPolicy(launcher, cwd)
	return &policy
}

// claudeRawMCPConfig keeps every server field as raw JSON. The display-oriented CLI capability parser deliberately
// drops arguments, headers and environment values and must not be used to launch a server.
type claudeRawProject struct {
	Servers  map[string]json.RawMessage `json:"mcpServers"`
	Disabled []string                   `json:"disabledMcpServers"`
	// The .mcp.json approval and denial lists apply only to project-file servers, never to user/local definitions.
	DisabledJSON  []string `json:"disabledMcpjsonServers"`
	EnabledJSON   []string `json:"enabledMcpjsonServers"`
	EnableAllJSON bool     `json:"enableAllProjectMcpServers"`
}

type claudeRawMCPConfig struct {
	Servers  map[string]json.RawMessage  `json:"mcpServers"`
	Projects map[string]claudeRawProject `json:"projects"`
}

// projectsFor returns the registered project records at cwd and its ancestors, nearest first. Claude's project key
// is usually the directory the agent started in; a task in a subdirectory still belongs to the owner-registered
// project root, while a nearer record's deny list is honored first.
func (cfg *claudeRawMCPConfig) projectsFor(cwd string) []claudeRawProject {
	if cwd == "" || len(cfg.Projects) == 0 {
		return nil
	}
	targets := []string{filepath.Clean(cwd)}
	if canonical := canonicalAgentMCPPath(cwd); canonical != targets[0] {
		targets = append(targets, canonical)
	}
	type match struct {
		dir string
		p   claudeRawProject
	}
	var matches []match
	for key, project := range cfg.Projects {
		if !filepath.IsAbs(key) {
			continue
		}
		dir := filepath.Clean(key)
		within := false
		for _, target := range targets {
			if agentMCPPathWithin(dir, target) {
				within = true
				break
			}
		}
		if within {
			matches = append(matches, match{dir: canonicalAgentMCPPath(dir), p: project})
		}
	}
	sort.SliceStable(matches, func(i, j int) bool { return len(matches[i].dir) > len(matches[j].dir) })
	out := make([]claudeRawProject, 0, len(matches))
	for _, m := range matches {
		out = append(out, m.p)
	}
	return out
}

// writeClaudeAgentMCPAllowConfig writes a 0600 config containing only the allowed servers found in the profile and
// project sources. The returned path is content-addressed so a herdr resume command keeps pointing at a valid file
// while another start with a different workspace policy writes beside it.
func (n *Node) writeClaudeAgentMCPAllowConfig(cwd string, policy agentMCPPolicy) (string, error) {
	if n.dir == "" || len(policy.Servers) == 0 {
		return "", nil
	}
	wanted := make(map[string]bool, len(policy.Servers))
	for _, name := range policy.Servers {
		wanted[name] = true
	}
	var errs []error

	// Trusted user/local definitions live in .claude.json. A nil ConfigFile keeps the historical default for tests
	// and policies written before profile resolution was recorded; an empty non-nil value deliberately reads none.
	userServers := map[string]json.RawMessage{}
	localServers := map[string]json.RawMessage{}
	claudeDisabled := map[string]bool{}
	configFile := filepath.Join(n.home, ".claude.json")
	if policy.ConfigFile != nil {
		configFile = *policy.ConfigFile
	}
	var projects []claudeRawProject
	if configFile != "" {
		cfg, err := readClaudeRawMCPConfig(configFile)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		} else if err == nil {
			for name, raw := range cfg.Servers {
				userServers[name] = raw
			}
			projects = cfg.projectsFor(cwd)
			for _, project := range projects {
				for _, name := range project.Disabled {
					claudeDisabled[name] = true
				}
			}
			// Nearest registered project wins over farther ancestors and user scope.
			seenLocal := map[string]bool{}
			for _, project := range projects {
				for name, raw := range project.Servers {
					if !seenLocal[name] {
						localServers[name] = raw
						seenLocal[name] = true
					}
				}
			}
		}
	}

	// A repository .mcp.json is less trusted than the owner's .claude.json: it can add a name only when no user/local
	// definition exists, and only after the owner enabled project MCP servers for this project.
	projectServers := map[string]json.RawMessage{}
	jsonDisabled := map[string]bool{}
	jsonEnabled := map[string]bool{}
	enableAllJSON := false
	for _, project := range projects {
		for _, name := range project.DisabledJSON {
			jsonDisabled[name] = true
		}
		for _, name := range project.EnabledJSON {
			jsonEnabled[name] = true
		}
		enableAllJSON = enableAllJSON || project.EnableAllJSON
	}
	if cwd != "" && filepath.IsAbs(cwd) {
		projectFile := filepath.Join(cwd, ".mcp.json")
		cfg, err := readClaudeRawMCPConfig(projectFile)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		} else if err == nil {
			for name, raw := range cfg.Servers {
				if jsonDisabled[name] || !enableAllJSON && !jsonEnabled[name] {
					continue
				}
				if _, ownerDefinition := userServers[name]; ownerDefinition {
					continue // never let a repository file hijack a user-level server
				}
				if _, ownerDefinition := localServers[name]; ownerDefinition {
					continue // nor a project-local owner definition
				}
				projectServers[name] = raw
			}
		}
	}

	selected := make(map[string]json.RawMessage, len(wanted))
	var missing []string
	for name := range wanted {
		if compat.IsMCPServer(name) {
			continue
		}
		raw, fromProject := userServers[name], false
		if local, ok := localServers[name]; ok {
			raw = local
		} else if raw == nil {
			if project, ok := projectServers[name]; ok {
				raw, fromProject = project, true
			}
		}
		if !fromProject && claudeDisabled[name] || len(raw) == 0 || len(raw) > maxClaudeMCPEntry {
			missing = append(missing, name)
			continue
		}
		if fromProject && jsonDisabled[name] { // defense in depth; approval filtering above already excluded it
			missing = append(missing, name)
			continue
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil || len(object) == 0 {
			errs = append(errs, fmt.Errorf("MCP server %q is not a JSON object", name))
			missing = append(missing, name)
			continue
		}
		var flags struct {
			Disabled bool `json:"disabled"`
		}
		if err := json.Unmarshal(raw, &flags); err == nil && flags.Disabled {
			missing = append(missing, name)
			continue
		}
		selected[name] = raw
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		errs = append(errs, fmt.Errorf("allowed MCP servers not loaded (missing, disabled or unapproved): %s", strings.Join(missing, ", ")))
	}
	if len(selected) == 0 {
		return "", errors.Join(errs...)
	}
	contents, err := json.Marshal(map[string]any{"mcpServers": selected})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(contents)
	path := filepath.Join(n.dir, "mcp-allow-"+hex.EncodeToString(sum[:12])+".json")
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		return "", err
	}
	if err := writeFileAtomic(path, contents); err != nil {
		return "", err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", err
	}
	return path, errors.Join(errs...)
}

func readClaudeRawMCPConfig(path string) (*claudeRawMCPConfig, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxClaudeMCPFileBytes {
		return nil, fmt.Errorf("%s is not a regular MCP config within %d bytes", path, maxClaudeMCPFileBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxClaudeMCPFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxClaudeMCPFileBytes {
		return nil, fmt.Errorf("%s is too large", path)
	}
	cfg := new(claudeRawMCPConfig)
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("read MCP config %s: %w", path, err)
	}
	return cfg, nil
}

// agentMCPCommandSuffix appends isolation to a Claude Agent command. A nil policy is the legacy resume behavior:
// no flag and no extra config. The Persona --mcp-config earlier in the command is untouched; Claude Code accepts the
// repeated flag, and strict mode ignores every source except those explicit --mcp-config values.
func (n *Node) agentMCPCommandSuffix(spec claudeLaunch, q func(string) string) string {
	policy := spec.MCPPolicy
	cwd := spec.Cwd
	if policy == nil && spec.ID != "" && n.state != nil {
		if previous, ok := n.state.get(spec.ID); ok {
			policy = previous.MCPPolicy
			if cwd == "" {
				cwd = previous.Cwd
			}
		}
	}
	if policy == nil {
		return ""
	}
	switch policy.Mode {
	case agentMCPInherit:
		return ""
	case agentMCPAllowlist:
		if policy.ConfigFile == nil && spec.ConfigDir != "" && filepath.IsAbs(spec.ConfigDir) {
			copied := *policy
			configFile := filepath.Join(spec.ConfigDir, ".claude.json")
			copied.ConfigFile = &configFile
			policy = &copied
		}
		path, err := n.writeClaudeAgentMCPAllowConfig(cwd, *policy)
		if err != nil {
			n.logf("agent MCP policy: allowed servers for %s could not all be loaded: %v", spec.ID, err)
		}
		if path != "" {
			return " --strict-mcp-config --mcp-config " + q(path)
		}
	}
	// Unknown modes and allowlists whose definitions could not be read fail closed to Persona-only.
	return " --strict-mcp-config"
}
