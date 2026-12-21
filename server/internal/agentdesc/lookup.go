package agentdesc

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// defaultRegistry is the assembly-time table of the four built-in descriptors.
// It is built once and read-only afterwards; every lookup returns a deep copy
// via the registry/descriptor boundary.
var defaultRegistry = newDefaultRegistry()

func newDefaultRegistry() *agentexec.Registry {
	r := &agentexec.Registry{}
	if err := Register(r); err != nil {
		panic("agentdesc: " + err.Error())
	}
	return r
}

// DescriptorForFamily resolves a canonical family id or one of its declared
// aliases to the built-in descriptor. A miss (an extension or a family this
// build does not ship) returns false; callers render it generically or fall
// back to the legacy vocabulary rather than failing identification.
func DescriptorForFamily(family string) (agentexec.DriverDescriptor, bool) {
	return defaultRegistry.DescriptorByFamily(family)
}

// WireForFamily projects the matching built-in descriptor onto the additive
// client wire DTO. It returns nil for an unmatched family so callers can leave
// Launcher.Driver empty without an error.
func WireForFamily(family string) *proto.DriverDescriptorWire {
	d, ok := DescriptorForFamily(family)
	if !ok {
		return nil
	}
	w := d.ToWire()
	return &w
}

// WireForLauncher projects the family descriptor for one launcher and refines
// the family-level first-message affordance with that launcher's own fact. The
// Codex family descriptor advertises FirstMessageDirectStart (the driver can
// start with no first prompt), but a Codex launcher that does not declare
// PromptOptional cannot necessarily do so: codex-app seeds a Codex App chat
// only once it has a first message and newCodexAppChat rejects an empty prompt
// with codex_needs_prompt. Clients trust this behavior bit when prompt_optional
// is absent, so the projection must not contradict the node's start validation.
// WireForFamily returns a fresh deep copy, so clearing the bit here never
// reaches the shared read-only descriptor or another launcher's projection.
func WireForLauncher(l proto.Launcher) *proto.DriverDescriptorWire {
	w := WireForFamily(cmp.Or(l.Agent, l.Name))
	if w == nil || w.Behaviors == nil || w.Family != proto.DriverFamilyCodex || l.PromptOptional {
		return w
	}
	w.Behaviors.FirstMessageDirectStart = false
	return w
}

// EffortSupported reports whether family accepts effort. The descriptor is the
// fact source for the four built-in families; a family without a descriptor
// (for example cursor) keeps the retained proto compatibility vocabulary so
// its historical effort rule is unchanged until it gains a descriptor.
func EffortSupported(family, effort string) bool {
	if d, ok := DescriptorForFamily(family); ok {
		return d.AcceptsEffort(effort)
	}
	return proto.ValidModelRunEffort(family, effort)
}
