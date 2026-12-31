package permissionmodel_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/permissionmodel"
)

func TestRegistryRegistersValidatedCompoundAction(t *testing.T) {
	t.Parallel()
	extractor := func(req permissionmodel.EvalRequest) permissionmodel.TargetInfo {
		return permissionmodel.TargetInfo{Target: req.Target, Merchant: req.Merchant}
	}
	compound := permissionmodel.ActionDescriptor{
		Name: "login_and_purchase",
		Tracks: []permissionmodel.CapabilityTrack{
			permissionmodel.TrackCredentialsSovereignty,
			permissionmodel.TrackOutwardPersonal,
		},
		SubDomains: []permissionmodel.SubDomain{
			permissionmodel.SubPasswordsLogin,
			permissionmodel.SubMoneySpending,
		},
		SideEffect:      permissionmodel.SideEffectMoney,
		TargetKind:      permissionmodel.TargetKindPayment,
		TargetMetadata:  "merchant and login target",
		TargetExtractor: extractor,
	}
	registry := mustRegistry(t, compound)
	got, ok := registry.Lookup("login_and_purchase")
	if !ok {
		t.Fatal("compound action not found")
	}
	if !reflect.DeepEqual(got.Tracks, compound.Tracks) || !reflect.DeepEqual(got.SubDomains, compound.SubDomains) {
		t.Fatalf("lookup = %+v, want %+v", got, compound)
	}
	if got.TargetKind != permissionmodel.TargetKindPayment || got.TargetMetadata == "" || got.TargetExtractor == nil {
		t.Fatalf("target metadata not preserved: %+v", got)
	}
}

func TestRegistryRejectsInvalidDescriptors(t *testing.T) {
	t.Parallel()
	base := readAction("valid")
	cases := []struct {
		name   string
		mutate func(*permissionmodel.ActionDescriptor)
		want   string
	}{
		{"empty name", func(d *permissionmodel.ActionDescriptor) { d.Name = "  " }, "name"},
		{"empty tracks", func(d *permissionmodel.ActionDescriptor) { d.Tracks = nil }, "capability track"},
		{"unknown track", func(d *permissionmodel.ActionDescriptor) { d.Tracks = []permissionmodel.CapabilityTrack{"unknown"} }, "invalid capability track"},
		{"unknown subdomain", func(d *permissionmodel.ActionDescriptor) {
			d.Tracks = append(d.Tracks, permissionmodel.TrackOutwardPersonal)
			d.SubDomains = []permissionmodel.SubDomain{"unknown"}
		}, "invalid sub-domain"},
		{"subdomain missing track", func(d *permissionmodel.ActionDescriptor) {
			d.SubDomains = []permissionmodel.SubDomain{permissionmodel.SubMoneySpending}
		}, "without its track"},
		{"invalid side effect", func(d *permissionmodel.ActionDescriptor) { d.SideEffect = "unknown" }, "side-effect"},
		{"empty side effect", func(d *permissionmodel.ActionDescriptor) { d.SideEffect = "" }, "side-effect"},
		{"invalid high risk", func(d *permissionmodel.ActionDescriptor) { d.HighRiskKind = "unknown" }, "high-risk"},
		{"invalid target kind", func(d *permissionmodel.ActionDescriptor) { d.TargetKind = "unknown" }, "target kind"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := base
			d.Tracks = append([]permissionmodel.CapabilityTrack(nil), base.Tracks...)
			d.SubDomains = append([]permissionmodel.SubDomain(nil), base.SubDomains...)
			tc.mutate(&d)
			err := permissionmodel.ValidateActionDescriptor(d)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateActionDescriptor error = %v, want substring %q", err, tc.want)
			}
			if _, regErr := permissionmodel.NewCapabilityRegistry(d); regErr == nil {
				t.Fatalf("NewCapabilityRegistry accepted invalid descriptor %+v", d)
			}
			var nilRegistry *permissionmodel.CapabilityRegistry
			if err := nilRegistry.Register(d); err == nil {
				t.Fatal("nil registry accepted Register")
			}
		})
	}
}

func TestAssertAllRegistered(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t, readAction("alpha"), writeAction("beta"))
	if err := registry.AssertAllRegistered([]string{"beta", "alpha", "beta"}); err != nil {
		t.Fatalf("AssertAllRegistered existing: %v", err)
	}
	if err := registry.AssertAllRegistered(nil); err != nil {
		t.Fatalf("AssertAllRegistered empty: %v", err)
	}
	err := registry.AssertAllRegistered([]string{"zeta", "alpha", "missing", "zeta"})
	if err == nil {
		t.Fatal("AssertAllRegistered must report missing actions")
	}
	if !strings.Contains(err.Error(), "missing, zeta") {
		t.Fatalf("missing names must be sorted in error: %v", err)
	}
	if strings.Count(err.Error(), "zeta") != 1 {
		t.Fatalf("duplicate name must be reported once: %v", err)
	}
	var nilRegistry *permissionmodel.CapabilityRegistry
	err = nilRegistry.AssertAllRegistered([]string{"alpha", "beta"})
	if err == nil || !strings.Contains(err.Error(), "alpha, beta") {
		t.Fatalf("nil registry error = %v, want both names", err)
	}
	if err := nilRegistry.AssertAllRegistered(nil); err != nil {
		t.Fatalf("nil registry with no names: %v", err)
	}
}

func TestRegistryDefensivelyCopiesDescriptors(t *testing.T) {
	t.Parallel()
	d := readAction("copy")
	d.Tracks = []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice}
	registry := mustRegistry(t, d)
	d.Tracks[0] = permissionmodel.TrackOutwardPersonal
	got, ok := registry.Lookup("copy")
	if !ok || got.Tracks[0] != permissionmodel.TrackWorkspaceDevice {
		t.Fatalf("registry mutated through caller slice: %+v", got)
	}
	got.Tracks[0] = permissionmodel.TrackCredentialsSovereignty
	again, _ := registry.Lookup("copy")
	if again.Tracks[0] != permissionmodel.TrackWorkspaceDevice {
		t.Fatalf("registry mutated through lookup slice: %+v", again)
	}
}

func TestRegistryReplaceAndZeroValue(t *testing.T) {
	t.Parallel()
	var zero permissionmodel.CapabilityRegistry
	if _, ok := zero.Lookup("anything"); ok {
		t.Fatal("zero registry must look up nothing")
	}
	zeroRegistry := &zero
	if err := zeroRegistry.Register(readAction("a")); err != nil {
		t.Fatalf("zero registry Register: %v", err)
	}
	if err := zeroRegistry.Register(writeAction("a")); err != nil {
		t.Fatalf("replace Register: %v", err)
	}
	got, ok := zeroRegistry.Lookup("a")
	if !ok || got.SideEffect != permissionmodel.SideEffectWrite {
		t.Fatalf("replacement descriptor not stored: %+v", got)
	}
}
