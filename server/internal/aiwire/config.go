// Package aiwire is the model configuration as the contract carries it (docs/server/architecture.md "Contract packages"):
// the manager's model settings travel over the bus in it. Types and pure helpers only; internal/ai, which calls the
// models, aliases it.
package aiwire

import (
	"net/url"
	"strings"
)

// ModelLimit is an opt-in manager budget for a provider and a resolved model.
// A non-positive value leaves that dimension unrestricted.
type ModelLimit struct {
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	MaxConcurrent int    `json:"max_concurrent,omitempty"`
	RPM           int    `json:"rpm,omitempty"`
}

// Config is a model to call: the gateway, its API, the key and the model (manager.json's "ai" and the per-task models).
type Config struct {
	// API is "messages" (Anthropic Messages, the default), "responses" (OpenAI Responses), "chat" (OpenAI Chat Completions), or "gemini" (Google Gemini generateContent).
	API        string `json:"api"`
	BaseURL    string `json:"base_url"`
	APIKeyFile string `json:"api_key_file"`
	// APIKey is an in-memory credential supplied by the hub's encrypted provider store.
	APIKey string `json:"-"`
	// Headers contains provider-specific HTTP fields in memory. Values are credentials too: never serialize them, and
	// drop them on any redirect chain that leaves the original origin.
	Headers map[string]string `json:"-"`
	// Proxy and NoProxy are the provider's outbound routing settings in memory. A proxy URL may contain credentials,
	// and a bypass list can describe network topology, so neither is serialized with the model configuration.
	Proxy   string `json:"-"`
	NoProxy string `json:"-"`
	// UserAgent overrides the HTTP default when non-nil, including when it points to an empty string.
	UserAgent *string `json:"-"`
	Model     string  `json:"model"`
	// ReasoningEffort is sent to Chat Completions as reasoning_effort, Responses as reasoning.effort and Messages as
	// output_config.effort. "off" maps to Chat/Responses "none" and the model's supported Messages no-thinking mode,
	// or low effort when it cannot disable it.
	ReasoningEffort string `json:"reasoning_effort"`
	// ModelLimit is resolved locally after selecting the concrete provider and model.
	ModelLimit ModelLimit `json:"-"`
	// ModelEfforts holds the model's declared supported thinking levels from the provider catalog (AllEfforts when set,
	// else Efforts); empty means unknown. Used at request time when Request.DisableThinking overrides ReasoningEffort.
	ModelEfforts []string `json:"-"`
	// ModelNoEffort reports that the provider catalog explicitly declared this model takes no thinking level.
	ModelNoEffort bool `json:"-"`
	// ModelMaxOutputTokens holds the model's declared maximum output token limit from the provider catalog;
	// 0 means unknown so callers fall back to their own safe default.
	ModelMaxOutputTokens int `json:"-"`
	// ModelNoImageInput reports that the provider catalog explicitly declared this model does not accept image input.
	ModelNoImageInput bool `json:"-"`
	// Bearer sends the key to the Messages API as Authorization: Bearer instead of x-api-key, for gateways that take
	// only that (what Claude Code does with ANTHROPIC_AUTH_TOKEN). Responses and Chat Completions always use Bearer.
	Bearer bool `json:"bearer,omitempty"`
	// ViaMachine is the computer whose node sends the requests (an API connection's "Send through"); empty: the
	// manager sends them itself. The manager's client is built for it (assistant/models/models_via.go).
	ViaMachine string `json:"-"`
	// RunLauncher is a launcher on ViaMachine whose CLI answers each request headless there instead of an HTTP API: no
	// address or key here (assistant/models/models_run.go, docs/assistant/model-config.md "Running API purposes on a launcher").
	RunLauncher          string `json:"-"`
	OrchestratorPlanner  string `json:"-"`
	OrchestratorExecutor string `json:"-"`
}

// Over is c with its empty fields taken from base: a task that uses another model names only what differs.
func (c Config) Over(base Config) Config {
	if c.API == "" {
		c.API = base.API
	}
	if c.BaseURL == "" { // the gateway, and how it takes the key
		c.BaseURL, c.Bearer = base.BaseURL, base.Bearer
		c.Proxy, c.NoProxy = base.Proxy, base.NoProxy
	}
	if c.APIKeyFile == "" {
		c.APIKeyFile = base.APIKeyFile
	}
	if c.Model == "" {
		c.Model = base.Model
	}
	if c.ReasoningEffort == "" {
		c.ReasoningEffort = base.ReasoningEffort
	}
	return c
}

// KeylessLoopback allows only explicit local HTTP gateways. The broader set of
// names withheld from remote machines is not an authentication policy.
func KeylessLoopback(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// Configured says whether there is a model to call. A local gateway may own its credentials.
func (c Config) Configured() bool {
	if c.RunLauncher != "" {
		return c.ViaMachine != ""
	}
	return c.BaseURL != "" && c.Model != "" && (c.APIKeyFile != "" || strings.TrimSpace(c.APIKey) != "" || KeylessLoopback(c.BaseURL))
}
