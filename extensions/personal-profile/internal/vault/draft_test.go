package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func phoneEdit() Record {
	return Record{ID: "phone", Fields: map[string]string{"phone": "00044449999"}}
}

func TestDraftFreezesContentAndExposesOnlyApprovalMetadata(t *testing.T) {
	service, store, version := populated(t)
	original := bytes.Clone(store.payload)
	change := phoneEdit()
	draft, err := service.PrepareDraft(change)
	if err != nil || draft.DraftID == "" || draft.ExpectedVersion != version || !draft.ExpiresAt.After(service.now()) {
		t.Fatalf("invalid draft: %+v, %v", draft, err)
	}
	change.Fields["phone"] = "mutated"
	change.Sensitivity = L1
	preview, err := service.ValidateDraft(draft.DraftID, version)
	if err != nil || preview != draft || !bytes.Equal(original, store.payload) {
		t.Fatal("preview changed draft or persisted data", err)
	}
	encoded, err := json.Marshal(preview)
	if err != nil || bytes.Contains(encoded, []byte("00044449999")) || bytes.Contains(encoded, []byte("Work")) {
		t.Fatalf("approval contains record: %s, %v", encoded, err)
	}
	if _, err := NewService(store).ValidateDraft(draft.DraftID, version); !errors.Is(err, ErrInvalid) {
		t.Fatal("draft survived restart", err)
	}
	if _, err := service.CommitDraft(draft.DraftID, version+1, "substituted"); !errors.Is(err, ErrConflict) {
		t.Fatal("accepted substituted version", err)
	}
	if next, err := service.CommitDraft(draft.DraftID, version, "approved"); err != nil || next.Version != version+1 || next.RecordID != "phone" {
		t.Fatal("approved draft not saved", err)
	}
	got, err := service.Project(Selection{RecordID: "phone", RecipeID: "phone_only"}, ownerView)
	if err != nil || got.Text != "00044449999" || got.Sensitivity != L2 {
		t.Fatalf("approval did not bind content: %+v, %v", got, err)
	}
	if _, err := service.CommitDraft(draft.DraftID, version, "approved"); err == nil {
		t.Fatal("draft replayed")
	}
	var state snapshot
	if err := json.Unmarshal(store.payload, &state); err != nil || state.Audit[len(state.Audit)-1].Actor != ActorAssistant {
		t.Fatal("assistant write audit missing")
	}
}

func TestDraftExpiryAndStaleApproval(t *testing.T) {
	service, store, version := populated(t)
	draft, err := service.PrepareDraft(phoneEdit())
	if err != nil {
		t.Fatal(err)
	}
	service.now = func() time.Time { return draft.ExpiresAt }
	if _, err := service.CommitDraft(draft.DraftID, version, "expired"); !errors.Is(err, ErrExpired) || store.version != version {
		t.Fatal("expired approval accepted", err)
	}
	stale, err := service.PrepareDraft(phoneEdit())
	if err != nil {
		t.Fatal(err)
	}
	next := save(t, NewService(store), version, Change{Subject: &Subject{"company", Organization, "Example"}})
	if _, err := service.ValidateDraft(stale.DraftID, version); !errors.Is(err, ErrConflict) {
		t.Fatal("stale preview accepted", err)
	}
	for _, expected := range []uint64{version, next} {
		if _, err := service.CommitDraft(stale.DraftID, expected, "stale"); !errors.Is(err, ErrConflict) || store.version != next {
			t.Fatal("stale approval accepted", err)
		}
	}
}

func TestAssistantDraftCannotSetPolicyOrCarrySecrets(t *testing.T) {
	service, store, version := populated(t)
	inline := phoneEdit()
	inline.Sensitivity = L1
	field := phoneEdit()
	field.FieldSensitivity = map[string]Sensitivity{"phone": L3}
	secret := Record{TemplateID: "invoice", Title: "Example", Fields: map[string]string{"bank_account": "000000000000"}}
	for _, input := range []Record{inline, field, secret} {
		if _, err := service.PrepareDraft(input); !errors.Is(err, ErrForbidden) {
			t.Fatalf("accepted forbidden input: %v", err)
		}
	}
	version, err := service.SetSensitivity(ActorOwnerUI, version, SensitivityChange{RecordID: "phone", Level: L3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.PrepareDraft(phoneEdit()); !errors.Is(err, ErrForbidden) || store.version != version {
		t.Fatal("assistant overwrote secret", err)
	}
}

func TestDraftRejectsSensitiveTemplatesEvenWithoutSecretFields(t *testing.T) {
	service, store, version := populated(t)
	for template, key := range map[string]string{"bank_card": "account_alias", "document": "doc_type", "emergency_health": "emergency_relation", "vehicle": "model", "insurance": "insurer"} {
		record := Record{ID: template, SubjectID: "self", Title: "Test", TemplateID: template, Fields: map[string]string{key: "sample"}}
		version = save(t, service, version, Change{Record: &record})
		for _, input := range []Record{
			{Title: record.Title, TemplateID: template, Fields: record.Fields},
			{ID: record.ID, Fields: map[string]string{key: "changed"}},
		} {
			if draft, err := service.PrepareDraft(input); !errors.Is(err, ErrForbidden) || draft != (Draft{}) || store.version != version {
				t.Fatalf("%s draft allowed: %v", template, err)
			}
		}
	}
	for template, key := range map[string]string{"identity": "name", "contact": "phone", "address": "city", "invoice": "title", "utility_account": "provider", "key_contact": "name", "custom": "label_1", "membership": "program"} {
		input := Record{Title: "Test", TemplateID: template, Fields: map[string]string{key: "sample"}}
		if _, err := service.PrepareDraft(input); err != nil {
			t.Fatalf("safe draft %s: %v", template, err)
		}
	}
}

func TestDraftNeverRetriesUncertainSave(t *testing.T) {
	service, store, version := populated(t)
	draft, err := service.PrepareDraft(phoneEdit())
	if err != nil {
		t.Fatal(err)
	}
	store.saveErr = errors.New("outcome uncertain")
	if _, err := service.CommitDraft(draft.DraftID, version, "uncertain"); !errors.Is(err, store.saveErr) || !errors.Is(err, ErrUncertain) {
		t.Fatal("lost ambiguous store error", err)
	}
	store.saveErr = nil
	if _, err := service.CommitDraft(draft.DraftID, version, "another"); !errors.Is(err, ErrInvalid) || store.version != version {
		t.Fatal("uncertain save allowed automatic replay", err)
	}
	other, err := service.PrepareDraft(phoneEdit())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.CommitDraft(other.DraftID, version, "uncertain"); !errors.Is(err, ErrReplay) || store.version != version {
		t.Fatal("uncertain request reused with another draft", err)
	}
}

func TestConcurrentDraftConsumption(t *testing.T) {
	service, store, version := populated(t)
	draft, err := service.PrepareDraft(phoneEdit())
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			_, err := service.CommitDraft(draft.DraftID, version, "concurrent")
			results <- err
		}()
	}
	var saved int
	for range cap(results) {
		if err := <-results; err == nil {
			saved++
		} else if !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
	}
	if saved != 1 || store.version != version+1 {
		t.Fatalf("one approval produced %d saves at version %d", saved, store.version)
	}
}
