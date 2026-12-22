package githubdiag

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Stable, non-sensitive reason codes for assistantwire.GitHubAuthStatus.
const (
	ReasonExtensionConnected   = "extension_connected"
	ReasonEnvToken             = "env_token"
	ReasonTokenFile            = "token_file"
	ReasonCLIAuthenticated     = "cli_authenticated"
	ReasonCLINotFound          = "cli_not_found"
	ReasonCLIShadowed          = "cli_shadowed"
	ReasonCLINotAuthenticated  = "cli_not_authenticated"
	ReasonCLIOverrideMissing   = "cli_override_missing"
	ReasonCLIOverrideNotGitHub = "cli_override_not_github_cli"
	ReasonTokenFileUnreadable  = "token_file_unreadable"
	ReasonCLIProbeTimeout      = "cli_probe_timeout"
	ReasonCLIProbeFailed       = "cli_probe_failed"
	ReasonCustomBase           = "custom_base"
	ReasonForgeOverride        = "forge_override"
)

// DefaultStatusTTL bounds how often read-only health/settings requests fork CLI probes.
const DefaultStatusTTL = 30 * time.Second

// ProbeAuthStatus checks read-only GitHub authentication readiness without making remote API calls or returning secrets.
func ProbeAuthStatus(ctx context.Context, extensionConnected bool, configPath string) assistantwire.GitHubAuthStatus {
	return probeAuthStatusAt(ctx, extensionConnected, configPath, time.Now)
}

func probeAuthStatusAt(ctx context.Context, extensionConnected bool, configPath string, now func() time.Time) assistantwire.GitHubAuthStatus {
	checked := now().UTC().Truncate(time.Second)
	if extensionConnected {
		return assistantwire.GitHubAuthStatus{
			State:     assistantwire.GitHubAuthReady,
			Reason:    ReasonExtensionConnected,
			CheckedAt: checked,
		}
	}
	if ctx.Err() != nil {
		return assistantwire.GitHubAuthStatus{
			State:     assistantwire.GitHubAuthError,
			Reason:    ReasonCLIProbeFailed,
			CheckedAt: checked,
		}
	}
	cliPath, cliReason, err := resolveCLI(ctx, configPath)
	if err != nil {
		return assistantwire.GitHubAuthStatus{
			State:     assistantwire.GitHubAuthError,
			Reason:    ReasonCLIProbeFailed,
			CheckedAt: checked,
		}
	}
	if cliPath != "" {
		state, reason := cliAuthStatus(ctx, cliPath)
		return assistantwire.GitHubAuthStatus{State: state, Reason: reason, CheckedAt: checked}
	}
	if envToken() != "" {
		return assistantwire.GitHubAuthStatus{
			State:     assistantwire.GitHubAuthReady,
			Reason:    ReasonEnvToken,
			CheckedAt: checked,
		}
	}
	tok, tokenConfigured, tokErr := readTokenFile(configPath)
	if tokenConfigured && tokErr == nil && tok != "" {
		return assistantwire.GitHubAuthStatus{
			State:     assistantwire.GitHubAuthReady,
			Reason:    ReasonTokenFile,
			CheckedAt: checked,
		}
	}
	if tokenConfigured && tokErr != nil {
		return assistantwire.GitHubAuthStatus{
			State:     assistantwire.GitHubAuthError,
			Reason:    ReasonTokenFileUnreadable,
			CheckedAt: checked,
		}
	}
	if cliReason == ReasonCLIProbeTimeout {
		return assistantwire.GitHubAuthStatus{
			State:     assistantwire.GitHubAuthError,
			Reason:    ReasonCLIProbeTimeout,
			CheckedAt: checked,
		}
	}
	return assistantwire.GitHubAuthStatus{
		State:     assistantwire.GitHubAuthMissing,
		Reason:    cliReason,
		CheckedAt: checked,
	}
}

// StatusCache caches GitHubAuthStatus for a short TTL to avoid repeated CLI forks on read-only endpoints.
// Its zero value is ready for use with DefaultStatusTTL and time.Now.
type StatusCache struct {
	probeMu   sync.Mutex
	mu        sync.Mutex
	ttl       time.Duration
	now       func() time.Time
	probe     func(context.Context, bool, string) assistantwire.GitHubAuthStatus
	cached    assistantwire.GitHubAuthStatus
	cachedKey string
	cachedAt  time.Time
	hasCached bool
	lastState assistantwire.GitHubAuthState
}

// NewStatusCache creates a StatusCache with an explicit TTL, clock, and optional probe function (nil uses ProbeAuthStatus).
func NewStatusCache(ttl time.Duration, now func() time.Time, probe func(context.Context, bool, string) assistantwire.GitHubAuthStatus) *StatusCache {
	return &StatusCache{ttl: ttl, now: now, probe: probe}
}

func (c *StatusCache) effectiveTTL() time.Duration {
	if c.ttl > 0 {
		return c.ttl
	}
	return DefaultStatusTTL
}

func (c *StatusCache) currentTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// Status returns a cached GitHubAuthStatus while inputs remain unchanged within TTL, otherwise probes fresh state.
func (c *StatusCache) Status(ctx context.Context, extensionConnected bool, configPath string) assistantwire.GitHubAuthStatus {
	key := statusCacheKey(extensionConnected, configPath)
	ttl := c.effectiveTTL()
	now := c.currentTime()

	c.mu.Lock()
	if c.hasCached && c.cachedKey == key && now.Sub(c.cachedAt) < ttl {
		got := c.cached
		c.mu.Unlock()
		return got
	}
	c.mu.Unlock()

	if ctx.Err() != nil {
		return assistantwire.GitHubAuthStatus{
			State:     assistantwire.GitHubAuthError,
			Reason:    ReasonCLIProbeFailed,
			CheckedAt: now.UTC().Truncate(time.Second),
		}
	}

	c.probeMu.Lock()
	defer c.probeMu.Unlock()

	now = c.currentTime()
	c.mu.Lock()
	if c.hasCached && c.cachedKey == key && now.Sub(c.cachedAt) < ttl {
		got := c.cached
		c.mu.Unlock()
		return got
	}
	c.mu.Unlock()

	var st assistantwire.GitHubAuthStatus
	if c.probe != nil {
		st = c.probe(ctx, extensionConnected, configPath)
		if st.CheckedAt.IsZero() {
			st.CheckedAt = c.currentTime().UTC().Truncate(time.Second)
		}
	} else {
		st = probeAuthStatusAt(ctx, extensionConnected, configPath, c.currentTime)
	}
	if ctx.Err() == nil {
		c.mu.Lock()
		c.cached = st
		c.cachedKey = key
		c.cachedAt = c.currentTime()
		c.hasCached = true
		c.mu.Unlock()
	}
	return st
}

// Invalidate drops any cached probe result so the next Status call re-probes immediately.
func (c *StatusCache) Invalidate() {
	c.mu.Lock()
	c.hasCached = false
	c.mu.Unlock()
}

// StaticReady caches a synthetic ready state (for custom bases or test forge overrides) using the same TTL window.
func (c *StatusCache) StaticReady(reason string) assistantwire.GitHubAuthStatus {
	key := "static\x00" + reason
	ttl := c.effectiveTTL()
	now := c.currentTime()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasCached && c.cachedKey == key && now.Sub(c.cachedAt) < ttl {
		return c.cached
	}
	st := assistantwire.GitHubAuthStatus{
		State:     assistantwire.GitHubAuthReady,
		Reason:    reason,
		CheckedAt: now.UTC().Truncate(time.Second),
	}
	c.cached, c.cachedKey, c.cachedAt, c.hasCached = st, key, now, true
	return st
}

// CheckRecovered records st.State and returns true once when GitHub auth transitions from missing/error to ready.
func (c *StatusCache) CheckRecovered(st assistantwire.GitHubAuthStatus) bool {
	c.mu.Lock()
	prev := c.lastState
	c.lastState = st.State
	c.mu.Unlock()
	return prev != "" && prev != assistantwire.GitHubAuthReady && st.State == assistantwire.GitHubAuthReady
}

// statusCacheKey captures non-secret environment/config fingerprints so changes invalidate the TTL cache immediately.
func statusCacheKey(extensionConnected bool, configPath string) string {
	extBit := "0"
	if extensionConnected {
		extBit = "1"
	}
	envBit := "0"
	if envToken() != "" {
		envBit = "1"
	}
	cfgSig := fileStatSignature(configPath)
	tokenFileSig := ""
	if cfg, err := readManagerGitHubConfig(configPath); err == nil && cfg.tokenFile != "" {
		tokenFileSig = fileStatSignature(expandHomePath(cfg.tokenFile))
	}
	return strings.Join([]string{
		extBit,
		envBit,
		strings.TrimSpace(os.Getenv(CLIPathEnv)),
		os.Getenv("PATH"),
		strings.TrimSpace(configPath),
		cfgSig,
		tokenFileSig,
		ghHostsFileSignature(),
	}, "\x00")
}

func ghHostsFileSignature() string {
	if dir := strings.TrimSpace(os.Getenv("GH_CONFIG_DIR")); dir != "" {
		return fileStatSignature(filepath.Join(dir, "hosts.yml"))
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return fileStatSignature(filepath.Join(xdg, "gh", "hosts.yml"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return fileStatSignature(filepath.Join(home, ".config", "gh", "hosts.yml"))
	}
	return ""
}

func fileStatSignature(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	st, err := os.Stat(path)
	if err != nil {
		return "missing"
	}
	return fmt.Sprintf("%d:%d:%t", st.ModTime().UnixNano(), st.Size(), st.IsDir())
}
