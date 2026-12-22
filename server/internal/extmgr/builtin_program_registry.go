package extmgr

// builtin_program_registry.go is the Core side of the generic seam between built-in node programs and the optional
// modules that provide them. The programID -> moduleID ownership table itself lives in the neutral builtinext
// package (builtinext.RegisterBuiltinProgramModule / BuiltinProgramModule) so module composition roots can register
// without importing extmgr; extmgr only reads it here. Core never names a concrete feature module id beyond the two
// legacy defaults held by builtinext (extmgr/AGENTS.md "Must Not": never add extension-specific glue to Core).
//
// switchedInfo uses builtinProgramModule to filter switched-off modules from node.info, and the per-node surface
// gates (browser.go / computer.go) use the Manager methods below.

import (
	"slices"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/proto"
)

// builtinProgramModule returns the module owning programID and whether one is registered.
func builtinProgramModule(programID string) (string, bool) {
	return builtinext.BuiltinProgramModule(programID)
}

// programModuleEnabled is the pure decision behind programModuleOn, split out so the three facts can be asserted in
// isolation: owned=false is the legacy core-provided default (not switch-gated); an owned module whose provider is
// absent from this build (persona_core_only / persona_without_computer_use) is off even when the runtime switch set
// defaults to on; otherwise the switch decides.
func programModuleEnabled(owned, present, switchedOn bool) bool {
	if !owned {
		return true
	}
	if !present {
		return false
	}
	return switchedOn
}

// programModuleOn reports whether the module owning programID is available in this build and switched on in the
// hub's current switch set. A program with no registered owner is core-provided and is not switch-gated through this
// seam.
func (h *Manager) programModuleOn(programID string) bool {
	mod, ok := builtinProgramModule(programID)
	if !ok {
		return true // no owner registered: core-provided, not switch- or build-gated
	}
	return programModuleEnabled(true, builtinext.BuiltinProgramModulePresent(mod), h.modules().On(mod))
}

// modernBuiltinProgramInfo reports whether info comes from a node new enough that an empty builtin_programs list is
// an authoritative "no programs built" answer. Modern nodes always advertise builtin_handoffs: the node's
// builtinHandoffsInfo returns the constant imessage id on every build, persona_core_only and
// persona_without_computer_use included. A node from before that field leaves it out; its omitted builtin_programs is
// then the legacy "unknown" path rather than a trimmed empty list.
func modernBuiltinProgramInfo(info proto.NodeInfo) bool {
	return len(info.BuiltinHandoffs) > 0
}

// nodeAdvertisesBuiltin reports whether m's node.info announces programID in builtin_programs.
//
// The wire field has omitempty, so a zero-length list is ambiguous: an old node that never reported programs and a
// modern trimmed node whose providers are all absent both decode to an empty slice. The builtin_handoffs marker
// separates them: a legacy node's empty list means "unknown" and keeps the call-based availability path (return
// true); a modern node's empty list is authoritative and means the program is absent from its build (return false).
// A non-empty list is authoritative for every generation: a trimmed node omits the programs its build lacks even when
// the hub is full and its own switch is on.
func (h *Manager) nodeAdvertisesBuiltin(m *Machine, programID string) bool {
	m.mu.Lock()
	programs := m.info.BuiltinPrograms
	modern := modernBuiltinProgramInfo(m.info)
	m.mu.Unlock()
	if len(programs) == 0 {
		return !modern
	}
	return slices.Contains(programs, programID)
}

// builtinProgramSupportsOS reports whether goos is an eligible platform for programID according to its registered
// extension manifest's machine-picker schema (node.machines -> x-os). When no extension registry or OS declaration is
// present (such as unit tests without started extensions or legacy manifests), it falls back to darwin-only so
// single-platform built-ins never match unsupported machines by accident.
func (h *Manager) builtinProgramSupportsOS(programID, goos string) bool {
	if h.extensions != nil {
		h.extensions.mu.Lock()
		reg := h.extensions.reg
		h.extensions.mu.Unlock()
		if reg != nil {
			if p := reg.Snapshot(programID); p != nil && p.Schema != nil && p.Manifest != nil && p.Manifest.Node != nil {
				fieldName := p.Manifest.Node.Machines
				for _, f := range p.Schema.Fields {
					if f.Name != fieldName {
						continue
					}
					var allowed []string
					if f.Items != nil && len(f.Items.OS) > 0 {
						allowed = f.Items.OS
					} else if len(f.OS) > 0 {
						allowed = f.OS
					}
					if len(allowed) > 0 {
						return slices.Contains(allowed, goos)
					}
					break
				}
			}
		}
	}
	return goos == "darwin"
}

// builtinProgramAvailableOnConfigured reports whether one of the configured machine ids can serve programID. The
// assistant tool surface is hub-global, so one capable or not-yet-known machine on a supported platform keeps the
// tools; the surface is hidden only when every configured machine on a supported platform is a confirmed trimmed node
// that omits the program.
//
// A configured machine whose record is missing or whose node.info / OS has not arrived (a hub restart with an offline
// machine) gives no evidence it lacks the program, so it is treated as available rather than as a trim. A known
// machine whose OS is not among the program's supported platforms (declared on its extension manifest) is ignored. A
// known supported-platform machine with an empty list is judged by the modern marker: legacy unknown keeps
// availability, a modern authoritative empty list trims it.
func (h *Manager) builtinProgramAvailableOnConfigured(programID string, machineIDs []string) bool {
	for _, id := range machineIDs {
		m := h.machineByID(id)
		if m == nil {
			// Configured but not loaded yet: capability unknown, preserve the surface.
			return true
		}
		m.mu.Lock()
		goos := m.info.OS
		programs := m.info.BuiltinPrograms
		modern := modernBuiltinProgramInfo(m.info)
		m.mu.Unlock()
		if goos == "" {
			// node.info has not been reported yet (e.g. after a restart): capability unknown.
			return true
		}
		if !h.builtinProgramSupportsOS(programID, goos) {
			continue
		}
		if len(programs) == 0 {
			if !modern {
				return true // legacy node: the empty list means unknown
			}
			continue // modern trimmed node: authoritative absence; check the next machine
		}
		if slices.Contains(programs, programID) {
			return true
		}
		// Known supported-platform machine with a non-empty list omitting the program: trimmed; keep checking other machines.
	}
	return false
}
