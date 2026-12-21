package agentdesc_test

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/agentexec"
)

// tamperNested writes through every non-empty nested slice of d and appends to
// the optional ones. It models a caller that treats a returned descriptor as
// mutable.
func tamperNested(d *agentexec.DriverDescriptor) {
	d.Presentation.Aliases[0] = "TAMPERED-ALIAS"
	d.Presentation.Aliases = append(d.Presentation.Aliases, "TAMPERED-ALIAS-APPEND")
	d.Presentation.SearchTerms = append(d.Presentation.SearchTerms, "TAMPERED-TERM")

	if len(d.Vocabulary.PermissionModes) > 0 {
		d.Vocabulary.PermissionModes[0] = agentexec.PermissionModeBypass
	}
	d.Vocabulary.PermissionModes = append(d.Vocabulary.PermissionModes, agentexec.PermissionModeAuto)
	if len(d.Vocabulary.ChatPermissionModes) > 0 {
		d.Vocabulary.ChatPermissionModes[0] = agentexec.PermissionModeBypass
	}
	if len(d.Vocabulary.InboxPermissionModes) > 0 {
		d.Vocabulary.InboxPermissionModes[0] = agentexec.PermissionModePlan
	}
	if len(d.Vocabulary.EffortLevels) > 0 {
		d.Vocabulary.EffortLevels[0] = agentexec.EffortLevelUltra
	}

	if len(d.Runtime.WireProtocols) > 0 {
		d.Runtime.WireProtocols[0] = "tampered_protocol"
	}
	if len(d.Runtime.LiveSwitch) > 0 {
		d.Runtime.LiveSwitch[0] = "tampered-switch"
	}
	d.Runtime.LiveSwitch = append(d.Runtime.LiveSwitch, "tampered-switch-append")
	if len(d.Runtime.ModelFamilies) > 0 {
		d.Runtime.ModelFamilies[0] = "tampered-family"
	}
	if len(d.Behaviors.TranscriptKinds) > 0 {
		d.Behaviors.TranscriptKinds[0] = agentexec.TranscriptNone
	}
}

func keyFor(d agentexec.DriverDescriptor) agentexec.AdapterKey {
	return agentexec.AdapterKey{Family: d.Identity.Family, Protocol: d.Identity.Protocol}
}

// TestBuiltinDescriptorAccessorsAreTamperIsolated pins the P3 deep-copy fix:
// mutating a descriptor returned by Descriptors, Lookup or
// DescriptorByFamily must not change the package globals, the registry's
// stored copies, or any later read through those same accessors.
func TestBuiltinDescriptorAccessorsAreTamperIsolated(t *testing.T) {
	pristine := agentdesc.Descriptors()
	if len(pristine) != 4 {
		t.Fatalf("Descriptors() length = %d, want 4", len(pristine))
	}

	r := &agentexec.Registry{}
	if err := agentdesc.Register(r); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Tamper every descriptor handed out by Descriptors.
	fromDescriptors := agentdesc.Descriptors()
	for i := range fromDescriptors {
		tamperNested(&fromDescriptors[i])
	}

	// Tamper every descriptor handed out by direct table Lookup.
	for _, want := range pristine {
		got, ok := r.Descriptors.Lookup(keyFor(want))
		if !ok {
			t.Fatalf("Lookup(%s) missing", want.Identity.Family)
		}
		tamperNested(&got)
	}

	// Tamper every descriptor handed out by family resolution.
	for _, want := range pristine {
		got, ok := r.DescriptorByFamily(string(want.Identity.Family))
		if !ok {
			t.Fatalf("DescriptorByFamily(%s) missing", want.Identity.Family)
		}
		tamperNested(&got)
	}

	// All three read paths must still return the pristine canonical values.
	if again := agentdesc.Descriptors(); !reflect.DeepEqual(again, pristine) {
		t.Errorf("Descriptors() changed after caller tampering:\n got %+v\nwant %+v", again, pristine)
	}
	for _, want := range pristine {
		got, ok := r.Descriptors.Lookup(keyFor(want))
		if !ok {
			t.Errorf("Lookup(%s) missing after tampering", want.Identity.Family)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("Lookup(%s) changed after caller tampering:\n got %+v\nwant %+v",
				want.Identity.Family, got, want)
		}
		family, ok := r.DescriptorByFamily(string(want.Identity.Family))
		if !ok {
			t.Errorf("DescriptorByFamily(%s) missing after tampering", want.Identity.Family)
			continue
		}
		if !reflect.DeepEqual(family, want) {
			t.Errorf("DescriptorByFamily(%s) changed after caller tampering:\n got %+v\nwant %+v",
				want.Identity.Family, family, want)
		}
	}
}
