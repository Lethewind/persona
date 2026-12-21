package nodeproto

// MachineCapabilityManifest announces the read-only machine.capability_manifest node RPC.
// Older nodes omit the capability and remain unaffected for unconstrained scheduling.
const MachineCapabilityManifest = "machine.capability_manifest"

func init() { Announced = append(Announced, MachineCapabilityManifest) }
