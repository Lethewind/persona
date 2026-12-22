package vault

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
)

func TestCopyPreferenceEncryptedRoundTrip(t *testing.T) {
	dir := t.TempDir()
	open := func() *Service {
		t.Helper()
		file, err := store.Open(dir, strings.Repeat("ab", 32))
		if err != nil {
			t.Fatal(err)
		}
		return NewService(file)
	}
	const legacy = `{"schema":1,"subjects":{"self":{"id":"self","kind":"person","title":"Sample"}},
		"records":{"home":{"id":"home","template_id":"address","subject_id":"self","title":"Home","fields":{"city":"Example"}}},
		"profiles":{},"applied_requests":{"prior":true}}`
	if _, err := open().store.Save(0, []byte(legacy)); err != nil {
		t.Fatal(err)
	}
	svc := open()
	before, err := svc.loadAt(1)
	if err != nil || before.CopyPreferences != nil {
		t.Fatalf("legacy snapshot: %+v, %v", before, err)
	}
	version, err := svc.SetCopyPreference(ActorOwnerUI, 1, "address", []string{"detail", "postal_code", "detail", "recipient"})
	if err != nil || version != 2 {
		t.Fatalf("save: v%d, %v", version, err)
	}
	svc = open()
	state, err := svc.loadAt(version)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"detail", "postal_code", "recipient"}
	if !slices.Equal(state.CopyPreferences["address"], want) || len(state.Audit) != 1 || state.Audit[0].Action != "save_copy_preference" || state.Audit[0].Actor != ActorOwnerUI {
		t.Fatalf("saved preferences: %v, audit: %v", state.CopyPreferences, state.Audit)
	}
	owner, err := state.ownerState(version, false)
	if err != nil || !slices.Equal(owner.CopyPreferences["address"], want) {
		t.Fatalf("owner preferences: %v, %v", owner.CopyPreferences, err)
	}
	owner.CopyPreferences["address"][0] = "phone"
	delete(owner.CopyPreferences, "address")
	if !slices.Equal(state.CopyPreferences["address"], want) {
		t.Fatal("owner projection aliases snapshot preferences")
	}
	if _, err := svc.SetCopyPreference(ActorOwnerUI, 1, "address", nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale reset: %v", err)
	}
	version, err = svc.SetCopyPreference(ActorOwnerUI, version, "address", []string{})
	if err != nil || version != 3 {
		t.Fatalf("reset: v%d, %v", version, err)
	}
	after, err := open().loadAt(version)
	if err != nil || len(after.Audit) != 2 || after.Audit[1].Action != "save_copy_preference" {
		t.Fatalf("reset snapshot: %+v, %v", after, err)
	}
	after.Audit = nil
	if !reflect.DeepEqual(before, after) {
		t.Fatal("reset did not restore the original schema-1 data")
	}
}

func TestCopyPreferenceResetOnlyAffectsOneTemplate(t *testing.T) {
	svc := NewService(&memoryStore{})
	identity := []string{"display_name", "gender"}
	version, err := svc.SetCopyPreference(ActorOwnerUI, 0, "identity", identity)
	if err != nil {
		t.Fatal(err)
	}
	version, err = svc.SetCopyPreference(ActorOwnerUI, version, "contact", []string{"phone"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetCopyPreference(ActorOwnerUI, version, "contact", nil); err != nil {
		t.Fatal(err)
	}
	owner, err := svc.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil || len(owner.CopyPreferences) != 1 || !slices.Equal(owner.CopyPreferences["identity"], identity) {
		t.Fatalf("preferences after reset: %v, %v", owner.CopyPreferences, err)
	}
}

func TestCopyPreferenceValidation(t *testing.T) {
	svc, backend, version := populated(t)
	before := bytes.Clone(backend.payload)
	for _, tc := range []struct {
		actor    Actor
		template string
		fields   []string
		want     error
	}{
		{ActorAssistant, "address", []string{"detail"}, ErrForbidden},
		{ActorOwnerUI, "unknown", []string{"phone"}, ErrInvalid},
		{ActorOwnerUI, "unknown", nil, ErrInvalid},
		{ActorOwnerUI, "custom", []string{"entries"}, ErrInvalid},
		{ActorOwnerUI, "custom", nil, ErrInvalid},
		{ActorOwnerUI, "address", []string{"city", "name"}, ErrInvalid},
		{ActorOwnerUI, "address", []string{"unknown"}, ErrInvalid},
		{ActorOwnerUI, "address", []string{""}, ErrInvalid},
	} {
		if _, err := svc.SetCopyPreference(tc.actor, version, tc.template, tc.fields); !errors.Is(err, tc.want) {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	if !bytes.Equal(backend.payload, before) {
		t.Fatal("rejected writes changed the snapshot")
	}
}

func TestSnapshotRejectsInvalidCopyPreferences(t *testing.T) {
	for _, pref := range []string{
		`{"unknown":["phone"]}`, `{"custom":["label_1"]}`, `{"address":["email"]}`,
		`{"address":[]}`, `{"address":[""]}`, `{"address":["city","detail","city"]}`,
	} {
		payload := `{"schema":1,"subjects":{},"records":{},"profiles":{},"copy_preferences":` + pref + "}"
		if _, _, err := NewService(&memoryStore{payload: []byte(payload)}).load(); !errors.Is(err, ErrInvalid) {
			t.Errorf("loaded %s: %v", pref, err)
		}
	}
}
