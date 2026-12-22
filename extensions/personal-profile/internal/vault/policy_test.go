package vault

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestSensitivityMatrix(t *testing.T) {
	for _, template := range BuiltinTemplates() {
		for _, spec := range template.Fields {
			original := sampleRecord(template.ID, spec.Key)
			if spec.DefaultSensitivity > L1 {
				for _, key := range []string{"", spec.Key} {
					change := SensitivityChange{FieldKey: key, Level: L1}
					if _, err := original.withSensitivity(nil, ActorOwnerUI, change); !errors.Is(err, ErrConfirmationRequired) {
						t.Fatalf("%s.%s: unconfirmed downgrade %q: %v", template.ID, spec.Key, key, err)
					}
					change.ConfirmedChatDisclosure = true
					if _, err := original.withSensitivity(nil, ActorAssistant, change); !errors.Is(err, ErrForbidden) {
						t.Fatalf("%s.%s: assistant downgrade %q: %v", template.ID, spec.Key, key, err)
					}
				}
			}
			for base := Inherit; base <= L3; base++ {
				record, err := original.withSensitivity(nil, ActorOwnerUI, SensitivityChange{Level: base, ConfirmedChatDisclosure: true})
				if err != nil {
					t.Fatal(err)
				}
				for level := Inherit; level <= L3; level++ {
					changed, err := record.withSensitivity(nil, ActorOwnerUI, SensitivityChange{FieldKey: spec.Key, Level: level, ConfirmedChatDisclosure: true})
					if err != nil {
						t.Fatal(err)
					}
					want := spec.DefaultSensitivity
					if base != Inherit {
						want = base
					}
					if level != Inherit {
						want = level
					}
					if got := changed.effective(spec); got != want {
						t.Fatalf("%s: record=%d field=%d got %d, want %d", spec.Key, base, level, got, want)
					}
				}
			}
		}
	}
}

func TestOneTimeRevealIsScopedToTheSelectedChatFields(t *testing.T) {
	service, store, version := populated(t)
	record := Record{ID: "mixed", TemplateID: "identity", SubjectID: "self", Fields: map[string]string{
		"name": "欧阳晓明", "gender": "male", "display_name": "小欧",
	}}
	version = save(t, service, version, Change{Record: &record})
	for _, change := range []SensitivityChange{
		{RecordID: "mixed", Level: L3},
		{RecordID: "mixed", FieldKey: "name", Level: L2},
		{RecordID: "mixed", FieldKey: "display_name", Level: L1, ConfirmedChatDisclosure: true},
		{RecordID: "home", FieldKey: "detail", Level: L3},
	} {
		var err error
		version, err = service.SetSensitivity(ActorOwnerUI, version, change)
		if err != nil {
			t.Fatal(err)
		}
	}
	before := bytes.Clone(store.payload)
	once := View{Channel: ChannelChat, OneTimeReveal: true}
	for _, test := range []struct {
		selection Selection
		level     Sensitivity
		want      string
	}{
		{Selection{RecordID: "mixed", Fields: []string{"display_name"}}, L1, "小欧"},
		{Selection{RecordID: "mixed", Fields: []string{"name"}}, L2, "欧阳晓明"},
		{Selection{ProfileID: "delivery", Fields: []string{"name", "phone"}}, L2, "Sample 00012345678"},
	} {
		got, err := service.Project(test.selection, once)
		if err != nil || got.Sensitivity != test.level || got.Text != test.want || got.Summary != "" {
			t.Fatalf("%+v: %+v, %v", test.selection, got, err)
		}
		if test.level == L2 {
			for _, view := range []View{{Channel: ChannelChat, Reveal: true}, {Channel: ChannelOwnerUI, OneTimeReveal: true}} {
				masked, err := service.Project(test.selection, view)
				if err != nil || masked.Sensitivity != L2 || masked.Text != "" || masked.Summary == "" {
					t.Fatalf("reveal persisted or crossed channels: %+v, %v", masked, err)
				}
			}
		}
	}
	for _, selection := range []Selection{
		{RecordID: "mixed", Fields: []string{"gender"}},
		{RecordID: "mixed", Fields: []string{"display_name", "gender", "name"}},
		{ProfileID: "delivery", RecipeID: "delivery_full"},
	} {
		if got, err := service.Project(selection, once); !errors.Is(err, ErrForbidden) || got != (Projection{}) {
			t.Fatalf("L3 escaped: %+v, %v", got, err)
		}
	}
	if store.version != version || !bytes.Equal(before, store.payload) {
		t.Fatal("one-time projection changed the vault")
	}
}

func TestOnlyOwnerMayChangeSensitivity(t *testing.T) {
	record := Record{TemplateID: "identity", Fields: map[string]string{"name": "sample"}}
	for _, actor := range []Actor{ActorAssistant, "", "unknown"} {
		for _, key := range []string{"", "name", "missing"} {
			for level := Inherit; level <= L3+1; level++ {
				change := SensitivityChange{FieldKey: key, Level: level, ConfirmedChatDisclosure: true}
				if _, err := record.withSensitivity(nil, actor, change); !errors.Is(err, ErrForbidden) {
					t.Fatalf("actor %q, change %+v: %v", actor, change, err)
				}
			}
		}
	}
	for _, change := range []SensitivityChange{{FieldKey: "alias", Level: L1}, {Level: 4}} {
		if _, err := record.withSensitivity(nil, ActorOwnerUI, change); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted invalid change %+v", change)
		}
	}
}

func TestDisclosureConfirmationIncludesClearingOverrides(t *testing.T) {
	for _, level := range []Sensitivity{L2, L3} {
		for _, key := range []string{"", "alias"} {
			for _, target := range []Sensitivity{L1, Inherit} {
				record := Record{TemplateID: "identity", Fields: map[string]string{"alias": "sample"}}
				if key == "" {
					record.Sensitivity = level
				} else {
					record.FieldSensitivity = map[string]Sensitivity{key: level}
				}
				change := SensitivityChange{FieldKey: key, Level: target}
				if _, err := record.withSensitivity(nil, ActorOwnerUI, change); !errors.Is(err, ErrConfirmationRequired) {
					t.Fatalf("missing confirmation for %d -> %+v: %v", level, change, err)
				}
				change.ConfirmedChatDisclosure = true
				changed, err := record.withSensitivity(nil, ActorOwnerUI, change)
				spec := spec("alias", "别名", Text, Hidden)
				if err != nil || changed.effective(spec) != L1 || record.effective(spec) != level {
					t.Fatal("confirmed disclosure or source immutability failed", err)
				}
			}
		}
	}
	record := Record{TemplateID: "invoice", Fields: map[string]string{"title": "sample", "bank_account": "sample"}}
	if _, err := record.withSensitivity(nil, ActorOwnerUI, SensitivityChange{Level: L1}); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatal("inherited L3 must require confirmation")
	}
	if _, err := record.withSensitivity(nil, ActorOwnerUI, SensitivityChange{Level: L2}); err != nil {
		t.Fatalf("L3 to L2 should not require chat confirmation: %v", err)
	}
}

const device = "dev_0123456789ab"

func TestProjectionMatrix(t *testing.T) {
	for _, level := range []Sensitivity{L1, L2, L3} {
		for _, other := range []Sensitivity{L1, L2, L3} {
			fields := []field{{spec: spec("name", "姓名", Text, Hidden), value: "Sample", level: other}, {spec: spec("phone", "电话", Phone, PhoneMask), value: "00012345678", level: level}}
			want := max(level, other)
			for _, reveal := range []bool{false, true} {
				got, err := project(fields, View{Channel: ChannelChat, Reveal: reveal, ViewerDeviceID: device})
				switch want {
				case L1:
					if err != nil || got.Text != "Sample 00012345678" || got.Sensitivity != L1 {
						t.Fatalf("public chat: %+v, %v", got, err)
					}
				case L2:
					if err != nil || got.Sensitivity != L2 || got.Text != "" || got.Summary != "姓名：**** 电话：000****5678" {
						t.Fatalf("private chat: %+v, %v", got, err)
					}
				case L3:
					if !errors.Is(err, ErrForbidden) || got != (Projection{}) {
						t.Fatalf("secret chat: %+v, %v", got, err)
					}
				}
				got, err = project(fields, View{Channel: ChannelOwnerUI, Reveal: reveal, ViewerDeviceID: device})
				if err != nil || got.Sensitivity != want || reveal && got.Text != "Sample 00012345678" || !reveal && (got.Text != "" || !strings.Contains(got.Summary, "000****5678")) {
					t.Fatalf("owner view reveal=%t: %+v, %v", reveal, got, err)
				}
			}
			for _, id := range []string{"", "0123456789ab", "dev_0123456789a", "dev_0123456789abc", "dev_0123456789ag", "dev_0123456789ab\n"} {
				got, err := project(fields, View{Channel: ChannelOwnerUI, Reveal: true, ViewerDeviceID: id})
				if !errors.Is(err, ErrForbidden) || got != (Projection{}) {
					t.Fatalf("untrusted device %q: %+v, %v", id, got, err)
				}
			}
		}
	}
}

func TestMasksAndInvalidChannel(t *testing.T) {
	for _, test := range []struct {
		mask  Mask
		value string
		want  string
	}{
		{Hidden, "Example St 1234", "****"}, {PhoneMask, "00012345678", "000****5678"},
		{PhoneMask, "1234", "****"}, {PhoneMask, "say hello!!", "****"},
		{LastFour, "ABC123456", "****3456"}, {LastFour, "1234", "****"}, {LastFour, "示例数据不应泄露", "****"},
	} {
		item := field{spec: FieldSpec{Mask: test.mask}, value: test.value, level: L1}
		if got := item.masked(); got != test.want {
			t.Errorf("mask %s: got %q, want %q", test.mask, got, test.want)
		}
		if got, err := project([]field{item}, View{Reveal: true, ViewerDeviceID: device}); !errors.Is(err, ErrForbidden) || got != (Projection{}) {
			t.Fatal("unknown channel must not reveal")
		}
	}
}
