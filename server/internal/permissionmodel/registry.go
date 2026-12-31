package permissionmodel

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// CapabilityRegistry is the declarative registry of actions and tools. Its zero value holds no
// actions; build one with NewCapabilityRegistry or Register, then pass it to Evaluate. Evaluate
// never mutates the registry.
type CapabilityRegistry struct {
	actions map[string]ActionDescriptor
}

// NewCapabilityRegistry builds a registry from descriptors, validating each one. An invalid
// descriptor fails construction rather than registering a partial action.
func NewCapabilityRegistry(descriptors ...ActionDescriptor) (*CapabilityRegistry, error) {
	r := &CapabilityRegistry{actions: make(map[string]ActionDescriptor, len(descriptors))}
	for _, d := range descriptors {
		if err := r.Register(d); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Register validates and adds one action descriptor. Registering the same name again replaces it
// with the newly validated descriptor.
func (r *CapabilityRegistry) Register(d ActionDescriptor) error {
	if r == nil {
		return errors.New("permissionmodel: nil capability registry")
	}
	if err := ValidateActionDescriptor(d); err != nil {
		return err
	}
	if r.actions == nil {
		r.actions = make(map[string]ActionDescriptor)
	}
	r.actions[d.Name] = cloneDescriptor(d)
	return nil
}

// Lookup returns a copy of the descriptor for name and whether it is registered.
func (r *CapabilityRegistry) Lookup(name string) (ActionDescriptor, bool) {
	if r == nil || r.actions == nil {
		return ActionDescriptor{}, false
	}
	d, ok := r.actions[name]
	if !ok {
		return ActionDescriptor{}, false
	}
	return cloneDescriptor(d), true
}

// AssertAllRegistered reports whether every name is registered, for the CI completeness gate.
// The error names every missing action in sorted order; a nil registry misses every name.
func (r *CapabilityRegistry) AssertAllRegistered(names []string) error {
	if len(names) == 0 {
		return nil
	}
	missing := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		if _, ok := r.Lookup(name); !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return fmt.Errorf("permissionmodel: %d action(s) missing a capability registration: %s",
		len(missing), strings.Join(missing, ", "))
}

// ValidateActionDescriptor checks the closed sets and required fields of one descriptor.
func ValidateActionDescriptor(d ActionDescriptor) error {
	if strings.TrimSpace(d.Name) == "" {
		return errors.New("permissionmodel: action descriptor name must not be empty")
	}
	if len(d.Tracks) == 0 {
		return fmt.Errorf("permissionmodel: action %q must declare at least one capability track", d.Name)
	}
	tracks := make(map[CapabilityTrack]bool, len(d.Tracks))
	for _, track := range d.Tracks {
		if !validCapabilityTrack(track) {
			return fmt.Errorf("permissionmodel: action %q has invalid capability track %q", d.Name, track)
		}
		tracks[track] = true
	}
	for _, sub := range d.SubDomains {
		track, ok := trackOfSubDomain(sub)
		if !ok {
			return fmt.Errorf("permissionmodel: action %q has invalid sub-domain %q", d.Name, sub)
		}
		if !tracks[track] {
			return fmt.Errorf("permissionmodel: action %q names sub-domain %q without its track %q",
				d.Name, sub, track)
		}
	}
	if !validSideEffect(d.SideEffect) {
		return fmt.Errorf("permissionmodel: action %q has invalid side-effect class %q", d.Name, d.SideEffect)
	}
	if !validHighRiskKind(d.HighRiskKind) {
		return fmt.Errorf("permissionmodel: action %q has invalid high-risk kind %q", d.Name, d.HighRiskKind)
	}
	if !validTargetKind(d.TargetKind) {
		return fmt.Errorf("permissionmodel: action %q has invalid target kind %q", d.Name, d.TargetKind)
	}
	return nil
}

func cloneDescriptor(d ActionDescriptor) ActionDescriptor {
	if d.Tracks != nil {
		d.Tracks = append([]CapabilityTrack(nil), d.Tracks...)
	}
	if d.SubDomains != nil {
		d.SubDomains = append([]SubDomain(nil), d.SubDomains...)
	}
	return d
}

func validCapabilityTrack(t CapabilityTrack) bool {
	switch t {
	case TrackWorkspaceDevice, TrackOutwardPersonal, TrackCredentialsSovereignty:
		return true
	}
	return false
}

func trackOfSubDomain(s SubDomain) (CapabilityTrack, bool) {
	switch s {
	case SubMoneySpending, SubHealthPrivacy, SubSpeakingAsOwner:
		return TrackOutwardPersonal, true
	case SubPasswordsLogin, SubSecondFactor, SubDevicePhysicalLock, SubPolicySettingsMutation:
		return TrackCredentialsSovereignty, true
	}
	return "", false
}

func validSideEffect(s SideEffectClass) bool {
	switch s {
	case SideEffectRead, SideEffectWrite, SideEffectHighRisk, SideEffectMoney,
		SideEffectOutward, SideEffectCredential, SideEffectPolicyMutation:
		return true
	}
	return false
}

func validHighRiskKind(k HighRiskKind) bool {
	switch k {
	case HighRiskNone, HighRiskForcePush, HighRiskProtectedMainMerge,
		HighRiskProductionDeploy, HighRiskIrreversibleDelete:
		return true
	}
	return false
}

func validTargetKind(k TargetKind) bool {
	switch k {
	case TargetKindNone, TargetKindWorkspacePath, TargetKindRepository, TargetKindMessage,
		TargetKindPayment, TargetKindCredential, TargetKindSettings, TargetKindGeneric:
		return true
	}
	return false
}
