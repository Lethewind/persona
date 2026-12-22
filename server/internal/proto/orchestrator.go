package proto

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// CodeOrchestratorOverrideUnsupported indicates that the session cannot apply the requested role models.
const CodeOrchestratorOverrideUnsupported = "orchestrator_override_unsupported"

// OrchestratorSpec describes default planner and executor model IDs for an Antigravity Orchestrator model.
type OrchestratorSpec struct {
	DefaultPlanner  string `json:"default_planner,omitempty"`
	DefaultExecutor string `json:"default_executor,omitempty"`
}

// OrchestratorConfig holds caller- or profile-configured planner and executor model IDs for Orchestrator models.
type OrchestratorConfig struct {
	Planner  string `json:"planner,omitempty"`
	Executor string `json:"executor,omitempty"`
}

var orchestratorModelPattern = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)^gemini-(?:pro-)?orchestrator(?:-[a-z0-9-]+)?$`)
})

// IsOrchestratorModelID reports whether id names an Antigravity Orchestrator meta-model.
func IsOrchestratorModelID(id string) bool {
	s := TrimModelWindow(id)
	return s != "" && orchestratorModelPattern().MatchString(s)
}

// Normalized returns a trimmed copy or nil if nil.
func (c *OrchestratorConfig) Normalized() *OrchestratorConfig {
	if c == nil {
		return nil
	}
	n := &OrchestratorConfig{
		Planner:  strings.TrimSpace(c.Planner),
		Executor: strings.TrimSpace(c.Executor),
	}
	if n.Planner == "" && n.Executor == "" {
		return nil
	}
	return n
}

// Value returns a trimmed value copy (zero value when nil or empty).
func (c OrchestratorConfig) Value() OrchestratorConfig {
	if n := (&c).Normalized(); n != nil {
		return *n
	}
	return OrchestratorConfig{}
}

// Ptr returns a trimmed pointer copy or nil when empty.
func (c OrchestratorConfig) Ptr() *OrchestratorConfig {
	return (&c).Normalized()
}

// Empty reports whether neither planner nor executor is set.
func (c *OrchestratorConfig) Empty() bool {
	return c == nil || (strings.TrimSpace(c.Planner) == "" && strings.TrimSpace(c.Executor) == "")
}

// Equal reports whether c and other configure the same normalized planner and executor models.
func (c *OrchestratorConfig) Equal(other *OrchestratorConfig) bool {
	a, b := c.Normalized(), other.Normalized()
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Planner == b.Planner && a.Executor == b.Executor
}

// Validate enforces ValidModelID and rejects recursive Orchestrator model IDs for planner and executor.
func (c *OrchestratorConfig) Validate() error {
	if c == nil {
		return nil
	}
	n := c.Normalized()
	if n == nil {
		return nil
	}
	for _, role := range []struct{ key, val string }{
		{"planner", n.Planner},
		{"executor", n.Executor},
	} {
		if role.val == "" {
			continue
		}
		if !ValidModelID(role.val) {
			return fmt.Errorf("invalid orchestrator %s model %q (%s)", role.key, role.val, ModelIDRule)
		}
		if IsOrchestratorModelID(role.val) {
			return fmt.Errorf("orchestrator %s cannot be an Orchestrator model (%q)", role.key, role.val)
		}
	}
	return nil
}

// IsZero reports whether c is empty so encoding/json `omitzero` drops empty value fields on wire.
func (c OrchestratorConfig) IsZero() bool {
	return (&c).Empty()
}
