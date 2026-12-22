package runtimeextras

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

// AgyAgentMCPServerName is the scoped MCP server key written to ~/.gemini/config/plugins/persona-agy/mcp_config.json.
// Distinct from "persona" (ACP agy sessions) and "persona-desktop" (Antigravity Desktop) so it never collides.
const (
	AgyAgentMCPServerName = "persona-agy"
	AgyHooksGroup         = "persona-agy"
	AgyPluginManifest     = `{"name":"persona-agy","version":"1.0.0"}`
)

// AgyPluginFile returns a file path inside the persona-agy native plugin beside hooksPath.
func AgyPluginFile(hooksPath, name string) string {
	return filepath.Join(filepath.Dir(hooksPath), "plugins", AgyHooksGroup, name)
}

// AgyHooksWanted builds the native matcher-group hooks payload for persona-agy.
func AgyHooksWanted(cmdForEvent func(event string) string, timeout int) (json.RawMessage, error) {
	type entry struct {
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
		Type    string `json:"type"`
	}
	type matcherGroup struct {
		Matcher string  `json:"matcher"`
		Hooks   []entry `json:"hooks"`
	}
	g := map[string]any{}
	for _, ev := range nodeclient.AgyEvents {
		hooks := []entry{{Command: cmdForEvent(ev), Timeout: timeout, Type: "command"}}
		if ev == "PostToolUse" {
			g[ev] = []matcherGroup{{Matcher: "*", Hooks: hooks}}
		} else {
			g[ev] = hooks
		}
	}
	b, err := marshalNoEscape(g)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

// InstallAgyHooks reconciles plugins/persona-agy/{plugin.json,hooks.json} and removes any legacy "persona" group.
func InstallAgyHooks(hooksPath string, want json.RawMessage) (bool, error) {
	plugin := AgyPluginFile(hooksPath, "hooks.json")
	if err := os.MkdirAll(filepath.Dir(plugin), 0o755); err != nil {
		return false, err
	}
	manifest := AgyPluginFile(hooksPath, "plugin.json")
	changed := false
	if cur, _ := os.ReadFile(manifest); !sameJSONValue(cur, json.RawMessage(AgyPluginManifest)) {
		if err := writeFileAtomic(manifest, []byte(AgyPluginManifest+"\n"), 0o600); err != nil {
			return false, err
		}
		changed = true
	}
	written, err := editJSONObjectFile(plugin, true, func(top map[string]json.RawMessage) (bool, error) {
		if cur, ok := top[AgyHooksGroup]; ok && sameJSONValue(cur, want) {
			return false, nil
		}
		top[AgyHooksGroup] = want
		return true, nil
	})
	if err != nil {
		return changed, err
	}
	cleaned, err := RemoveLegacyAgyHooks(hooksPath)
	return changed || written || cleaned, err
}

// RemoveLegacyAgyHooks removes the pre-plugin "persona" hook group from global hooks.json without touching other keys.
func RemoveLegacyAgyHooks(hooksPath string) (bool, error) {
	target := hooksPath
	if real, err := filepath.EvalSymlinks(hooksPath); err == nil {
		target = real
	}
	return editJSONObjectFile(target, false, func(top map[string]json.RawMessage) (bool, error) {
		if _, ok := top["persona"]; !ok {
			return false, nil
		}
		delete(top, "persona")
		return true, nil
	})
}

// UninstallAgyHooks removes both the persona-agy plugin directory and any legacy hook group.
func UninstallAgyHooks(hooksPath string) (bool, error) {
	changed, err := RemoveLegacyAgyHooks(hooksPath)
	plugin := filepath.Dir(AgyPluginFile(hooksPath, "hooks.json"))
	_, statErr := os.Lstat(plugin)
	removeErr := os.RemoveAll(plugin)
	return changed || (statErr == nil && removeErr == nil), errors.Join(err, removeErr)
}

// AgyHooksState reports "installed", "missing", or "stale" for plugins/persona-agy/{plugin.json,hooks.json}.
func AgyHooksState(hooksPath string, want json.RawMessage) (string, error) {
	b, err := os.ReadFile(AgyPluginFile(hooksPath, "hooks.json"))
	if errors.Is(err, os.ErrNotExist) {
		return "missing", nil
	}
	if err != nil {
		return "", err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return "", fmt.Errorf("not a JSON object: %w", err)
	}
	cur, ok := top[AgyHooksGroup]
	switch {
	case !ok:
		return "missing", nil
	case sameJSONValue(cur, want):
		manifest, err := os.ReadFile(AgyPluginFile(hooksPath, "plugin.json"))
		if err == nil && sameJSONValue(manifest, json.RawMessage(AgyPluginManifest)) {
			return "installed", nil
		}
	}
	return "stale", nil
}

func editJSONObjectFile(path string, create bool, fn func(map[string]json.RawMessage) (bool, error)) (bool, error) {
	top := map[string]json.RawMessage{}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if !create {
			return false, nil
		}
	} else if err != nil {
		return false, err
	} else if len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &top); err != nil {
			return false, fmt.Errorf("not a JSON object, left alone: %w", err)
		}
	}
	changed, err := fn(top)
	if err != nil || !changed {
		return false, err
	}
	out, err := marshalIndentNoEscape(top)
	if err != nil {
		return false, err
	}
	return true, writeFileAtomic(path, append(out, '\n'), 0o600)
}

const mcpServersFieldName = "mcpServers"

// ReconcileAgyPlugin installs/updates both hooks.json and mcp_config.json inside plugins/persona-agy.
func ReconcileAgyPlugin(hooksPath string, wantHooks, wantMCP json.RawMessage) (hooksChanged, mcpChanged bool, hooksErr, mcpErr error) {
	hooksChanged, hooksErr = InstallAgyHooks(hooksPath, wantHooks)
	if len(wantMCP) > 0 {
		mcpChanged, mcpErr = InstallAgyAgentMCP(AgyPluginFile(hooksPath, "mcp_config.json"), wantMCP)
	}
	return hooksChanged, mcpChanged, hooksErr, mcpErr
}

// AgyPluginState reports the combined state ("installed", "missing", or "stale") of hooks.json and mcp_config.json.
func AgyPluginState(hooksPath string, wantHooks, wantMCP json.RawMessage) (string, error) {
	st, err := AgyHooksState(hooksPath, wantHooks)
	if err != nil || st != "installed" || len(wantMCP) == 0 {
		return st, err
	}
	mcpSt, err := AgyAgentMCPState(AgyPluginFile(hooksPath, "mcp_config.json"), wantMCP)
	if err != nil || mcpSt != "installed" {
		return "stale", nil
	}
	return "installed", nil
}

// AgyAgentMCPWanted builds the JSON object for the "persona-agy" entry in the native plugin's mcp_config.json.
func AgyAgentMCPWanted(bin, dir, defaultDir string) (json.RawMessage, error) {
	if strings.TrimSpace(bin) == "" {
		return nil, errors.New("persona binary path is empty")
	}
	env := map[string]string{
		"PERSONA_MCP_SCOPE": nodeclient.MCPScopeAgyAgent,
	}
	if dir != "" && dir != defaultDir {
		env["PERSONA_HOME"] = dir
	}
	entry := struct {
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
	}{
		Command: bin,
		Args:    []string{"mcp"},
		Env:     env,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(entry); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

// InstallAgyAgentMCP idempotently reconciles the "persona-agy" entry in mcpPath.
// Missing or empty files are initialized; other top-level keys and mcpServers entries are preserved.
func InstallAgyAgentMCP(mcpPath string, want json.RawMessage) (bool, error) {
	if strings.TrimSpace(mcpPath) == "" {
		return false, errors.New("mcp_config.json path is empty")
	}
	target := mcpPath
	if info, err := os.Lstat(mcpPath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		real, err := filepath.EvalSymlinks(mcpPath)
		if err != nil {
			return false, fmt.Errorf("symlink target unreadable, left alone: %w", err)
		}
		target = real
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return false, err
	}
	top := map[string]json.RawMessage{}
	b, err := os.ReadFile(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &top); err != nil {
			return false, fmt.Errorf("not a JSON object, left alone: %w", err)
		}
	}
	servers := map[string]json.RawMessage{}
	if raw, ok := top[mcpServersFieldName]; ok && len(bytes.TrimSpace(raw)) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if err := json.Unmarshal(raw, &servers); err != nil {
			return false, fmt.Errorf("mcpServers is not a JSON object, left alone: %w", err)
		}
	}
	if cur, ok := servers[AgyAgentMCPServerName]; ok && sameJSONValue(cur, want) {
		return false, nil
	}
	servers[AgyAgentMCPServerName] = want
	rawServers, err := marshalNoEscape(servers)
	if err != nil {
		return false, err
	}
	top[mcpServersFieldName] = rawServers
	out, err := marshalIndentNoEscape(top)
	if err != nil {
		return false, err
	}
	return true, writeFileAtomic(target, append(out, '\n'), 0o600)
}

// AgyAgentMCPState reports whether mcpPath's "persona-agy" entry is "installed", "missing", or "stale".
func AgyAgentMCPState(mcpPath string, want json.RawMessage) (string, error) {
	b, err := os.ReadFile(mcpPath)
	if errors.Is(err, os.ErrNotExist) {
		return "missing", nil
	}
	if err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return "missing", nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return "", fmt.Errorf("not a JSON object: %w", err)
	}
	raw, ok := top[mcpServersFieldName]
	if !ok || len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "missing", nil
	}
	var servers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &servers); err != nil {
		return "", fmt.Errorf("mcpServers is not a JSON object: %w", err)
	}
	cur, ok := servers[AgyAgentMCPServerName]
	if !ok {
		return "missing", nil
	}
	if sameJSONValue(cur, want) {
		return "installed", nil
	}
	return "stale", nil
}

// AgyAgentAuth holds the process-lineage and node-state inputs for AuthorizeAgyAgentMCP.
type AgyAgentAuth struct {
	isDesktop         bool
	assistant         bool
	guest             bool
	inRuntime         bool
	isAssistantCaller bool
	pane              string
	peerLine          []int
	envOfPID          func(int) map[string]string
	paneRefsOf        func(map[string]string) []string
	ownedPane         func(string) bool
}

// NewAgyAgentAuth constructs an AgyAgentAuth with the caller's pane and scope flags.
func NewAgyAgentAuth(pane string, isDesktop, assistant, guest, inRuntime, isAssistantCaller bool) AgyAgentAuth {
	return AgyAgentAuth{
		pane:              pane,
		isDesktop:         isDesktop,
		assistant:         assistant,
		guest:             guest,
		inRuntime:         inRuntime,
		isAssistantCaller: isAssistantCaller,
	}
}

// WithLineage attaches the socket peer's process lineage and pane-ref extractors.
func (a AgyAgentAuth) WithLineage(peerLine []int, envOfPID func(int) map[string]string, paneRefsOf func(map[string]string) []string) AgyAgentAuth {
	a.peerLine = peerLine
	a.envOfPID = envOfPID
	a.paneRefsOf = paneRefsOf
	return a
}

// WithOwnedPane attaches the node-side Persona-owned pane predicate.
func (a AgyAgentAuth) WithOwnedPane(ownedPane func(string) bool) AgyAgentAuth {
	a.ownedPane = ownedPane
	return a
}

// AgyLivePaneProbeTimeout bounds the fallback host query used when cached node state does not yet list a pane.
const AgyLivePaneProbeTimeout = 1500 * time.Millisecond

// AgyStartPanes tracks Persona-started interactive agy panes while startWorkAgent is in flight so agy's
// immediate MCP initialize/tools/list requests pass fail-closed authorization before waitWorkAgent's first poll.
type AgyStartPanes struct {
	mu     sync.Mutex
	counts map[string]int
}

// Begin marks pane as an active Persona-owned agy launch and returns an idempotent release function.
func (p *AgyStartPanes) Begin(pane string) func() {
	pane = strings.TrimSpace(pane)
	if p == nil || pane == "" {
		return func() {}
	}
	p.mu.Lock()
	if p.counts == nil {
		p.counts = map[string]int{}
	}
	p.counts[pane]++
	p.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			if n := p.counts[pane]; n <= 1 {
				delete(p.counts, pane)
			} else {
				p.counts[pane] = n - 1
			}
			p.mu.Unlock()
		})
	}
}

// Has reports whether pane currently has an in-flight Persona-owned agy start.
func (p *AgyStartPanes) Has(pane string) bool {
	if p == nil || pane == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.counts[pane] > 0
}

// ProbeOwnedAgyPane runs liveCheck with a short bounded timeout when cached ownership checks miss.
func ProbeOwnedAgyPane(ctx context.Context, timeout time.Duration, liveCheck func(context.Context) bool) bool {
	if liveCheck == nil {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = AgyLivePaneProbeTimeout
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return liveCheck(pctx)
}

// StableAgyHookBin prefers the stable persona-node binary under baseDir/bin when it is executable and matches bin
// (or is a sibling of a daemon program when split binaries are enabled).
func StableAgyHookBin(bin, dir, home, execName string, siblingDaemon bool, isExec func(os.FileInfo) bool) string {
	baseDir := dir
	if baseDir == "" {
		baseDir = filepath.Join(home, ".persona")
	}
	stable := filepath.Join(baseDir, "bin", execName)
	st, err := os.Stat(stable)
	if err != nil || (isExec != nil && !isExec(st)) {
		return bin
	}
	if bin == "" {
		return stable
	}
	current, err := os.Stat(bin)
	if err != nil {
		return bin
	}
	if os.SameFile(st, current) {
		return stable
	}
	if siblingDaemon {
		dirA, errA := os.Stat(filepath.Dir(bin))
		dirB, errB := os.Stat(filepath.Dir(stable))
		if errA == nil && errB == nil && os.SameFile(dirA, dirB) {
			return stable
		}
	}
	return bin
}

// PathUnder reports whether path is inside dir after resolving the deepest existing ancestor symlink of each.
func PathUnder(dir, path string) bool {
	if dir == "" || path == "" {
		return false
	}
	real := func(p string) string {
		p = filepath.Clean(p)
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		cur := p
		var tail []string
		for {
			parent := filepath.Dir(cur)
			if parent == cur {
				return p
			}
			tail = append(tail, filepath.Base(cur))
			cur = parent
			if r, err := filepath.EvalSymlinks(cur); err == nil {
				slices.Reverse(tail)
				return filepath.Join(append([]string{r}, tail...)...)
			}
		}
	}
	d, p := real(dir), real(path)
	rel, err := filepath.Rel(d, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// AuthorizeAgyAgentMCP verifies fail-closed that an MCPScopeAgyAgent request belongs to a Persona-started
// interactive Antigravity CLI pane and never to Antigravity Desktop, an ACP runtime worker, or an external agy.
func AuthorizeAgyAgentMCP(in AgyAgentAuth) bool {
	if in.isDesktop || in.assistant || in.guest || in.inRuntime || in.isAssistantCaller {
		return false
	}
	pane := strings.TrimSpace(in.pane)
	if pane == "" {
		return false
	}
	var (
		sawPaneRefs bool
		paneMatched bool
	)
	if in.envOfPID != nil && in.paneRefsOf != nil {
		for _, pid := range in.peerLine {
			env := in.envOfPID(pid)
			if len(env) == 0 {
				continue
			}
			if refs := in.paneRefsOf(env); len(refs) > 0 {
				sawPaneRefs = true
				if slices.Contains(refs, pane) {
					paneMatched = true
				}
			}
		}
	}
	if sawPaneRefs && !paneMatched {
		return false
	}
	return in.ownedPane != nil && in.ownedPane(pane)
}

func sameJSONValue(a, b json.RawMessage) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	na, errA := json.Marshal(va)
	nb, errB := json.Marshal(vb)
	return errA == nil && errB == nil && bytes.Equal(na, nb)
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func marshalIndentNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}
