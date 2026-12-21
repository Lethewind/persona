package panebind

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// GeminiProvider is the Antigravity model-provider name that selects the
// gemini API-key auth mode.
const GeminiProvider = "gemini"

// ChannelSpec carries per-session / per-probe channel routing and credentials
// to the Antigravity companion over the local runtime socket. Credentials stay
// in memory and are never placed in process env, arguments, files or logs.
type ChannelSpec = channelSpec

type channelSpec struct {
	ID       string            `json:"id"`
	AuthMode string            `json:"auth_mode"`
	Rev      string            `json:"rev,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
}

// NewChannelSpec builds a channel spec from launcher id, revision and env.
// When no key/base-url/provider selects an auth mode and the env is empty the
// native OAuth pool is used and nil is returned. The env map is mutated to set
// the default provider exactly as the node builder did.
func NewChannelSpec(id, rev string, envMap map[string]string) *ChannelSpec {
	hasKey := strings.TrimSpace(envMap["GEMINI_API_KEY"]) != ""
	hasBaseURL := strings.TrimSpace(envMap["GOOGLE_GEMINI_BASE_URL"]) != ""
	provider := strings.TrimSpace(envMap["PERSONA_AGY_MODEL_PROVIDER"])
	if (hasKey || hasBaseURL) && provider == "" {
		envMap["PERSONA_AGY_MODEL_PROVIDER"] = GeminiProvider
		provider = GeminiProvider
	}
	authMode := "oauth"
	if strings.EqualFold(provider, GeminiProvider) || hasKey {
		authMode = "gemini-api-key"
	}
	if authMode == "oauth" && len(envMap) == 0 {
		return nil
	}
	rev = strings.TrimSpace(rev)
	if rev == "" {
		rev = ChannelEnvHash(envMap)
	}
	return &ChannelSpec{ID: id, AuthMode: authMode, Rev: rev, Env: envMap}
}

// ChannelEnvHash is the stable 12-hex digest of an env map's sorted keys and
// values.
func ChannelEnvHash(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		_, _ = h.Write([]byte(k))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(env[k]))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// ProxyChange follows a proxy signature across probes. A signature equal to
// the initial one clears the pending change; a new signature must repeat on a
// second probe before it counts (so a transient installer state restarts
// nothing).
type ProxyChange = proxyChange

type proxyChange struct {
	Seen    string
	Pending bool
}

// See records a probe signature against the initial signature and reports a
// confirmed change.
func (c *ProxyChange) See(initial, now string) bool {
	if now == initial {
		*c = ProxyChange{}
		return false
	}
	if !c.Pending || c.Seen != now {
		c.Seen, c.Pending = now, true
		return false
	}
	return true
}

// FiniteBackground reports whether a runtime session lists background work
// the companion identified and that ends by itself, which a companion restart
// would stop. Only identified work counts so a misread row can never hold an
// upgrade forever; schedules are left out.
func FiniteBackground(s proto.Session) bool {
	for _, task := range s.Background {
		if IdentifiedFiniteTask(task) {
			return true
		}
	}
	for _, sub := range s.Subagents {
		if sub.Running {
			return true
		}
	}
	for _, wf := range s.Workflows {
		if wf.Running {
			return true
		}
	}
	return false
}

// IdentifiedFiniteTask reports whether task is finite background work matched
// to its tool call: a run_command shell with its command line, a workflow or
// an invoke_subagent.
func IdentifiedFiniteTask(task proto.BackgroundTask) bool {
	switch task.Kind {
	case proto.BackgroundTaskKindWorkflow, proto.BackgroundTaskKindAgent:
		return true
	case proto.BackgroundTaskKindShell:
		return task.Command != ""
	}
	return false
}
