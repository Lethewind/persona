// Package builtin is the compatibility forwarding shell for the four built-in
// DriverDescriptors.
//
// W10-1a0 (#33387 Wave 10) moved the plane-neutral descriptor table and lookup
// rules to internal/agentdesc so the control plane (assistant/models) and the
// device plane can share them without either depending on a package named for
// the device-execution root internal/agentexec. This package keeps every
// pre-W10 call site compiling unchanged; new code should import internal/agentdesc
// directly. The shell forwards to agentdesc and declares no descriptor state of
// its own.
//
//persona:layer contract
package builtin

import (
	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// DescriptorVersion is the schema version every built-in descriptor carries.
const DescriptorVersion = agentdesc.DescriptorVersion

// Canonical family ids.
const (
	FamilyClaude = agentdesc.FamilyClaude
	FamilyCodex  = agentdesc.FamilyCodex
	FamilyAGY    = agentdesc.FamilyAGY
	FamilyTraex  = agentdesc.FamilyTraex
)

// Claude is the Claude Code descriptor.
var Claude = agentdesc.Claude

// Codex is the Codex descriptor.
var Codex = agentdesc.Codex

// AGY is the Antigravity descriptor.
var AGY = agentdesc.AGY

// TraeX is the TRAE CLI descriptor.
var TraeX = agentdesc.TraeX

// Descriptors returns the four built-in descriptors in canonical family order.
func Descriptors() []agentexec.DriverDescriptor { return agentdesc.Descriptors() }

// Register adds every built-in descriptor to r's Descriptors table.
func Register(r *agentexec.Registry) error { return agentdesc.Register(r) }

// DescriptorForFamily resolves a canonical family id or alias.
func DescriptorForFamily(family string) (agentexec.DriverDescriptor, bool) {
	return agentdesc.DescriptorForFamily(family)
}

// WireForFamily projects the matching descriptor onto the client wire DTO.
func WireForFamily(family string) *proto.DriverDescriptorWire {
	return agentdesc.WireForFamily(family)
}

// WireForLauncher refines the family projection with a launcher's own fact.
func WireForLauncher(l proto.Launcher) *proto.DriverDescriptorWire {
	return agentdesc.WireForLauncher(l)
}

// EffortSupported reports whether a family accepts the effort.
func EffortSupported(family, effort string) bool {
	return agentdesc.EffortSupported(family, effort)
}
