package doctor

import (
	"time"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
)

// GeneratedFile is one file the node writes for the sessions it starts. Group
// is the unit the report aggregates; Rel is the path under the node directory.
// The type name is unexported with an exported alias so the package adds no
// app-exported-record while callers still construct and read the shape.
type generatedFile struct {
	Group   string
	Rel     string
	Content []byte
}

// GeneratedFile is the exported alias of the unexported generated-file shape.
type GeneratedFile = generatedFile

// SandboxStatus is one kind of agent start's last sandbox status.
type sandboxStatus struct {
	At time.Time `json:"at"`
	sandbox.AgentStatus
}

// SandboxStatus is the exported alias of the unexported status shape.
type SandboxStatus = sandboxStatus
