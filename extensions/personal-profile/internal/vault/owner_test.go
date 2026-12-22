package vault

import (
	"bytes"
	"errors"
	"testing"
)

func TestInspectOwnerMasksByDefaultAndGatesReveal(t *testing.T) {
	service, _, version := populated(t)

	// Assistant or chat channel must be rejected.
	for _, tc := range []struct {
		actor Actor
		view  View
	}{
		{ActorAssistant, View{Channel: ChannelOwnerUI}},
		{ActorOwnerUI, View{Channel: ChannelChat}},
		{ActorOwnerUI, View{Channel: ChannelOwnerUI, Reveal: true, ViewerDeviceID: ""}},
		{ActorOwnerUI, View{Channel: ChannelOwnerUI, Reveal: true, ViewerDeviceID: "dev_invalid"}},
	} {
		if _, err := service.InspectOwner(tc.actor, tc.view); !errors.Is(err, ErrForbidden) {
			t.Fatalf("InspectOwner(%q, %+v): got %v, want ErrForbidden", tc.actor, tc.view, err)
		}
	}

	// Default owner view masks all fields and leaves PlainValue empty.
	masked, err := service.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	if masked.Version != version || len(masked.Subjects) != 1 || len(masked.Records) != 3 || len(masked.Profiles) != 1 {
		t.Fatalf("unexpected masked snapshot counts: %+v", masked)
	}
	for _, rec := range masked.Records {
		for _, f := range rec.Fields {
			if f.PlainValue != "" {
				t.Fatalf("record %s field %s leaked plaintext without Reveal", rec.ID, f.Key)
			}
			if f.MaskedValue == "" {
				t.Fatalf("record %s field %s missing masked value", rec.ID, f.Key)
			}
		}
	}
	if len(masked.Profiles[0].AvailableRecipes) < 4 {
		t.Fatalf("expected delivery recipes on profile, got %+v", masked.Profiles[0].AvailableRecipes)
	}

	// Reveal on trusted device exposes PlainValue.
	revealed, err := service.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI, Reveal: true, ViewerDeviceID: device})
	if err != nil {
		t.Fatal(err)
	}
	foundPhone := false
	for _, rec := range revealed.Records {
		if rec.ID == "phone" {
			for _, f := range rec.Fields {
				if f.Key == "phone" && f.PlainValue == "00012345678" && f.MaskedValue == "000****5678" {
					foundPhone = true
				}
			}
		}
	}
	if !foundPhone {
		t.Fatalf("expected revealed phone plaintext in %+v", revealed.Records)
	}
}

func TestDeleteEnforcesOwnerConcurrencyAndReferences(t *testing.T) {
	service, store, version := populated(t)
	original := bytes.Clone(store.payload)

	// Assistant cannot delete.
	if _, err := service.Delete(ActorAssistant, version, DeleteTarget{ProfileID: "delivery"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("assistant delete: got %v, want ErrForbidden", err)
	}
	// Invalid target combinations.
	for _, target := range []DeleteTarget{{}, {RecordID: "phone", ProfileID: "delivery"}} {
		if _, err := service.Delete(ActorOwnerUI, version, target); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid target %+v: got %v, want ErrInvalid", target, err)
		}
	}
	// Stale version conflict.
	if _, err := service.Delete(ActorOwnerUI, version-1, DeleteTarget{ProfileID: "delivery"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale delete: got %v, want ErrConflict", err)
	}
	// Missing item.
	if _, err := service.Delete(ActorOwnerUI, version, DeleteTarget{ProfileID: "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing delete: got %v, want ErrNotFound", err)
	}
	// Cannot delete record still referenced by profile.
	if _, err := service.Delete(ActorOwnerUI, version, DeleteTarget{RecordID: "phone"}); !errors.Is(err, ErrInUse) {
		t.Fatalf("in-use record delete: got %v, want ErrInUse", err)
	}
	// Cannot delete subject still referenced by records.
	if _, err := service.Delete(ActorOwnerUI, version, DeleteTarget{SubjectID: "self"}); !errors.Is(err, ErrInUse) {
		t.Fatalf("in-use subject delete: got %v, want ErrInUse", err)
	}
	if !bytes.Equal(store.payload, original) {
		t.Fatal("rejected deletes mutated store")
	}

	// Delete profile, then records, then subject.
	var err error
	version, err = service.Delete(ActorOwnerUI, version, DeleteTarget{ProfileID: "delivery"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"person", "phone", "home"} {
		version, err = service.Delete(ActorOwnerUI, version, DeleteTarget{RecordID: id})
		if err != nil {
			t.Fatalf("delete record %s: %v", id, err)
		}
	}
	version, err = service.Delete(ActorOwnerUI, version, DeleteTarget{SubjectID: "self"})
	if err != nil {
		t.Fatalf("delete subject: %v", err)
	}
	state, err := service.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	if state.Version != version || len(state.Subjects) != 0 || len(state.Records) != 0 || len(state.Profiles) != 0 {
		t.Fatalf("expected empty vault after deletes: %+v", state)
	}
}

func TestNeedsChatDisclosureConfirmationMatchesPolicy(t *testing.T) {
	service, _, version := populated(t)
	invoice := Record{ID: "inv", SubjectID: "self", Title: "Company Invoice", TemplateID: "invoice", Fields: map[string]string{
		"title":        "Example Corp",
		"tax_id":       "TEST00001234",
		"bank_account": "000000009999",
	}}
	version = save(t, service, version, Change{Record: &invoice})
	// Raise title (default L1) to L2 to verify clearing back to Inherit requires confirmation.
	var err error
	version, err = service.SetSensitivity(ActorOwnerUI, version, SensitivityChange{
		RecordID: "inv", FieldKey: "title", Level: L2,
	})
	if err != nil {
		t.Fatal(err)
	}

	state, err := service.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	var invInfo RecordInfo
	for _, r := range state.Records {
		if r.ID == "inv" {
			invInfo = r
		}
	}
	if !invInfo.NeedsChatDisclosureConfirmation("", L1) {
		t.Error("lowering record with L2/L3 fields to L1 must require confirmation")
	}
	if invInfo.NeedsChatDisclosureConfirmation("", L2) {
		t.Error("lowering record to L2 must not require chat disclosure confirmation")
	}
	if !invInfo.NeedsChatDisclosureConfirmation("tax_id", L1) {
		t.Error("lowering tax_id from L2 to L1 must require confirmation")
	}
	if invInfo.NeedsChatDisclosureConfirmation("tax_id", L3) {
		t.Error("raising tax_id from L2 to L3 must not require confirmation")
	}
	if !invInfo.NeedsChatDisclosureConfirmation("title", Inherit) {
		t.Error("clearing L2 override on default-L1 title must require confirmation")
	}
	if !invInfo.NeedsChatDisclosureConfirmation("bank_account", L1) {
		t.Error("lowering bank_account from L3 to L1 must require confirmation")
	}
	if invInfo.NeedsChatDisclosureConfirmation("bank_account", L2) {
		t.Error("lowering bank_account from L3 to L2 must not require chat disclosure confirmation")
	}
}

func TestTogglePinEnforcesOwnerAndConcurrency(t *testing.T) {
	service, _, version := populated(t)
	if _, _, err := service.TogglePin(ActorAssistant, version, PinTarget{ProfileID: "delivery"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("assistant toggle pin: got %v, want ErrForbidden", err)
	}
	if _, _, err := service.TogglePin(ActorOwnerUI, version-1, PinTarget{ProfileID: "delivery"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale toggle pin: got %v, want ErrConflict", err)
	}
	ver, pinned, err := service.TogglePin(ActorOwnerUI, version, PinTarget{ProfileID: "delivery"})
	if err != nil || pinned || ver != version+1 {
		t.Fatalf("unpin profile: ver=%d pinned=%v err=%v", ver, pinned, err)
	}
	ver, pinned, err = service.TogglePin(ActorOwnerUI, ver, PinTarget{RecordID: "phone"})
	if err != nil || !pinned || ver != version+2 {
		t.Fatalf("pin record: ver=%d pinned=%v err=%v", ver, pinned, err)
	}
}
