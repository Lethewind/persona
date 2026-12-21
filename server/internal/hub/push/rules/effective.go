// Package rules holds the pure per-manager push-grading resolution rules: manager
// identity normalization and the base/extension-layer selection that produces the
// effective configuration for one manager. It has no Store, clock, goroutine or I/O
// dependency; the concurrent TTL cache engine lives in hub/push/app and the
// persistence/read path stays in the hub root.
//
// The persisted layer and snapshot shapes are unexported structs exposed through
// exported aliases, so the library adds no app-exported-record while hub-root and
// application callers keep reading the same fields and JSON tags.
//
//persona:layer library
package rules

import (
	"cmp"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

// Layer is the persisted singleton extension layer. Manager stays internal:
// extension IDs are unique only within one manager's registry. Source remains the
// public extension:<id> attribution used by GET and preview.
type layer struct {
	Source    string                  `json:"source"`
	Manager   string                  `json:"manager"`
	UpdatedAt time.Time               `json:"updated_at"`
	Revision  int64                   `json:"revision"`
	Config    pushburst.GradingConfig `json:"config"`
}

// Layer names the persisted extension-layer shape without exporting a record type.
type Layer = layer

// Snapshot is one consistent base/layer pair read from the settings store.
type snapshot struct {
	Base      *pushburst.GradingConfig
	Layer     *Layer
	Effective pushburst.GradingEffective
}

// Snapshot names the consistent base/layer snapshot without exporting a record type.
type Snapshot = snapshot

// NormalizeManager canonicalizes a manager identity: surrounding whitespace is
// trimmed and an empty manager means the assistant itself.
func NormalizeManager(manager string) string {
	return cmp.Or(strings.TrimSpace(manager), assistantwire.AssistantID)
}

// ResolveForManager resolves a manager-specific effective configuration. The
// cached extension layer is applied only when its owner matches the manager.
func (s Snapshot) ResolveForManager(manager string) pushburst.GradingEffective {
	if s.Layer != nil && NormalizeManager(s.Layer.Manager) == NormalizeManager(manager) {
		return pushburst.Resolve(s.Base, &s.Layer.Config, s.Layer.Source)
	}
	return pushburst.Resolve(s.Base, nil, "")
}
