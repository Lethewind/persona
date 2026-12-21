package proto

// FeatureMachineCapabilityManifest advertises read-only node capability manifests,
// fleet capability drift reporting, and opt-in manifest placement constraints.
const FeatureMachineCapabilityManifest = "machine.capability_manifest"

func init() { Features = append(Features, FeatureMachineCapabilityManifest) }
