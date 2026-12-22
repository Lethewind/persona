package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

type memoryStore struct {
	mu      sync.Mutex
	payload []byte
	version uint64
	loadErr error
	saveErr error
}

func (store *memoryStore) Load() ([]byte, uint64, bool, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return bytes.Clone(store.payload), store.version, store.payload != nil, store.loadErr
}

func (store *memoryStore) Save(expectedVersion uint64, payload []byte) (uint64, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if expectedVersion != store.version {
		return 0, ErrConflict
	}
	if store.saveErr != nil {
		return 0, store.saveErr
	}
	store.payload = bytes.Clone(payload)
	store.version++
	return store.version, nil
}

func save(testingT *testing.T, service *Service, version uint64, change Change) uint64 {
	testingT.Helper()
	next, err := service.Save(ActorOwnerUI, version, change)
	if err != nil || next != version+1 {
		testingT.Fatalf("save at %d: got %d, %v", version, next, err)
	}
	return next
}

func populated(testingT *testing.T) (*Service, *memoryStore, uint64) {
	testingT.Helper()
	store := &memoryStore{}
	service := NewService(store)
	version := save(testingT, service, 0, Change{Subject: &Subject{"self", Person, "Example"}})
	records, profile := delivery()
	for id, record := range records {
		record.SubjectID, record.Title = "self", "Test "+id
		version = save(testingT, service, version, Change{Record: &record})
	}
	profile.Tags, profile.Alias, profile.Pinned = []string{"favorite"}, "Weekend", true
	version = save(testingT, service, version, Change{Profile: &profile})
	return service, store, version
}

var ownerView = View{Channel: ChannelOwnerUI, Reveal: true, ViewerDeviceID: device}

func TestProfileReadsCurrentValueAndPolicy(t *testing.T) {
	service, store, version := populated(t)
	_, second := delivery()
	second.ID = "other"
	version = save(t, service, version, Change{Profile: &second})
	change := SensitivityChange{RecordID: "phone", FieldKey: "phone", Level: L1, ConfirmedChatDisclosure: true}
	version, err := service.SetSensitivity(ActorOwnerUI, version, change)
	if err != nil {
		t.Fatal(err)
	}
	var before snapshot
	if err := json.Unmarshal(store.payload, &before); err != nil {
		t.Fatal(err)
	}
	service = NewService(store)
	service.now = func() time.Time { return before.Records["phone"].CreatedAt.Add(time.Hour) }
	record := Record{ID: "phone", SubjectID: "self", Title: "New", TemplateID: "contact", Fields: map[string]string{"phone": "00011119999"}}
	version = save(t, service, version, Change{Record: &record})
	for _, id := range []string{"delivery", "other"} {
		selection := Selection{ProfileID: id, RecipeID: "phone_only"}
		got, err := service.Project(selection, View{Channel: ChannelChat})
		if err != nil || got.Text != "00011119999" || got.Sensitivity != L1 {
			t.Fatalf("stale value or lost override: %+v, %v", got, err)
		}
		selection.RecipeID = "delivery_full"
		got, err = service.Project(selection, View{Channel: ChannelChat})
		if err != nil || got.Text != "" || got.Sensitivity != L2 || !bytes.Contains([]byte(got.Summary), []byte("000****9999")) {
			t.Fatalf("mixed output: %+v, %v", got, err)
		}
	}
	change.Level = L3
	if _, err := service.SetSensitivity(ActorOwnerUI, version, change); err != nil {
		t.Fatal(err)
	}
	selection := Selection{ProfileID: "other", RecipeID: "delivery_full"}
	if got, err := service.Project(selection, View{Channel: ChannelChat}); !errors.Is(err, ErrForbidden) || got != (Projection{}) {
		t.Fatal("L3 projection escaped", err)
	}
	if got, err := service.Project(selection, ownerView); err != nil || got.Text != "Sample 00011119999 甲省乙市丙区示例路42号" || got.Sensitivity != L3 {
		t.Fatalf("owner: %+v, %v", got, err)
	}
	var after snapshot
	if err := json.Unmarshal(store.payload, &after); err != nil {
		t.Fatal(err)
	}
	updated := after.Records["phone"]
	if updated.CreatedAt.IsZero() || !updated.CreatedAt.Equal(before.Records["phone"].CreatedAt) || !updated.UpdatedAt.Equal(service.now()) {
		t.Fatal("incorrect record timestamps")
	}
	audit, err := json.Marshal(after.Audit)
	if err != nil || len(after.Audit) != int(store.version) || bytes.Contains(audit, []byte("00011119999")) || bytes.Contains(audit, []byte("示例路")) || bytes.Contains(audit, []byte("Weekend")) {
		t.Fatalf("invalid audit: %s, %v", audit, err)
	}
}

func TestClearingFieldsPrunesOnlyTheirSensitivityOverrides(test *testing.T) {
	service, _, version := populated(test)
	record := Record{ID: "extra", SubjectID: "self", Title: "Work", TemplateID: "contact",
		Fields: map[string]string{"purpose": "Work", "phone": "00011119999", "email": "work@example.com"}}
	version = save(test, service, version, Change{Record: &record})
	for _, field := range []string{"phone", "email"} {
		var err error
		version, err = service.SetSensitivity(ActorOwnerUI, version, SensitivityChange{RecordID: record.ID, FieldKey: field, Level: L3})
		if err != nil {
			test.Fatal(err)
		}
	}
	delete(record.Fields, "phone")
	version = save(test, service, version, Change{Record: &record})
	state, err := service.loadAt(version)
	if err != nil {
		test.Fatal(err)
	}
	if levels := state.Records[record.ID].FieldSensitivity; len(levels) != 1 || levels["email"] != L3 {
		test.Fatalf("wrong overrides after clearing phone: %v", levels)
	}
	delete(record.Fields, "email")
	version = save(test, service, version, Change{Record: &record})
	state, err = service.loadAt(version)
	if err != nil || state.Records[record.ID].FieldSensitivity != nil {
		test.Fatalf("clearing the last override did not restore inheritance: %v", err)
	}
}

func TestWritesCannotBypassPolicyOrBreakReferences(t *testing.T) {
	service, store, version := populated(t)
	original := bytes.Clone(store.payload)
	change := SensitivityChange{RecordID: "phone", Level: L1}
	if _, err := service.SetSensitivity(ActorOwnerUI, version, change); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatal(err)
	}
	change.ConfirmedChatDisclosure = true
	if _, err := service.SetSensitivity(ActorAssistant, version, change); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := service.SetSensitivity(ActorOwnerUI, version-1, change); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := service.Save(ActorAssistant, version, Change{Subject: &Subject{"other", Person, "Other"}}); !errors.Is(err, ErrForbidden) {
		t.Fatal("direct assistant write", err)
	}
	for _, input := range []Change{
		{}, {Subject: &Subject{}, Record: &Record{}}, {Subject: &Subject{"bad", "other", "Test"}},
		{Record: &Record{ID: "new", SubjectID: "missing", Title: "new", TemplateID: "identity", Fields: map[string]string{"name": "Sample"}}},
		{Record: &Record{ID: "phone", SubjectID: "self", Title: "new", TemplateID: "contact", Fields: map[string]string{"email": "me@example.com"}}},
		{Record: &Record{ID: "phone", SubjectID: "self", Title: "new", TemplateID: "invoice", Fields: map[string]string{"title": "Sample"}}},
		{Profile: &Profile{ID: "other", Title: "Other", Slots: map[string]Binding{"phone": {"missing", "phone"}}}},
	} {
		if _, err := service.Save(ActorOwnerUI, version, input); !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid mutation: %v", err)
		}
	}
	for _, record := range []Record{
		{ID: "phone", SubjectID: "self", Title: "new", TemplateID: "contact", Fields: map[string]string{"phone": "123"}, Sensitivity: L1},
		{ID: "new", SubjectID: "self", Title: "new", TemplateID: "identity", Fields: map[string]string{"name": "Example"}, FieldSensitivity: map[string]Sensitivity{"name": L1}},
	} {
		if _, err := service.Save(ActorOwnerUI, version, Change{Record: &record}); !errors.Is(err, ErrForbidden) {
			t.Fatalf("inline override accepted: %v", err)
		}
	}
	if !bytes.Equal(store.payload, original) || store.version != version {
		t.Fatal("rejected write changed snapshot")
	}
}

func TestSnapshotFailuresAndConcurrentWriters(t *testing.T) {
	input := Change{Subject: &Subject{"self", Person, "Example"}}
	for _, payload := range []string{`{`, `null`, `{"schema":99,"subjects":{},"records":{},"profiles":{}}`, `{"schema":1}`} {
		store := &memoryStore{payload: []byte(payload)}
		if _, err := NewService(store).Save(ActorOwnerUI, 0, input); !errors.Is(err, ErrInvalid) || string(store.payload) != payload {
			t.Fatalf("bad snapshot overwritten: %v", err)
		}
	}
	failure := errors.New("store unavailable")
	for _, store := range []*memoryStore{{loadErr: failure}, {saveErr: failure}} {
		if _, err := NewService(store).Save(ActorOwnerUI, 0, input); !errors.Is(err, failure) || store.version != 0 {
			t.Fatal("lost store error", err)
		}
	}
	store := &memoryStore{}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := NewService(store).Save(ActorOwnerUI, 0, input)
			results <- err
		}()
	}
	first, second := <-results, <-results
	if !(first == nil && errors.Is(second, ErrConflict) || second == nil && errors.Is(first, ErrConflict)) || store.version != 1 {
		t.Fatalf("competing writers: %v, %v, version %d", first, second, store.version)
	}
}

func TestSubsetUsesOnlySelectedLevelsAndReturnsSafeLocator(t *testing.T) {
	service, _, version := populated(t)
	invoice := Record{ID: "billing", SubjectID: "self", TemplateID: "invoice", Title: "Private label", Fields: map[string]string{
		"title": "Public", "tax_id": "TEST00001234", "bank_account": "000000009999",
	}}
	version = save(t, service, version, Change{Record: &invoice})
	chat := View{Channel: ChannelChat}
	selection := Selection{RecordID: invoice.ID, Fields: []string{"title"}}
	if got, err := service.Project(selection, chat); err != nil || got.Text != "Public" || got.Sensitivity != L1 {
		t.Fatalf("unselected secret changed public selection: %+v, %v", got, err)
	}
	selection.Fields = append(selection.Fields, "tax_id")
	got, err := service.Project(selection, chat)
	if err != nil || got.RecordID != invoice.ID || got.Text != "" || got.Summary != "抬头：**** 税号：****1234" || got.Sensitivity != L2 {
		t.Fatalf("unsafe private subset: %+v, %v", got, err)
	}
	selection.Fields = append(selection.Fields, "bank_account")
	if got, err := service.Project(selection, chat); !errors.Is(err, ErrForbidden) || got != (Projection{}) {
		t.Fatalf("secret subset returned data: %+v, %v", got, err)
	}
	change := SensitivityChange{RecordID: invoice.ID, Level: L1, ConfirmedChatDisclosure: true}
	version, err = service.SetSensitivity(ActorOwnerUI, version, change)
	if err != nil {
		t.Fatal(err)
	}
	change = SensitivityChange{RecordID: invoice.ID, FieldKey: "bank_account", Level: L3}
	version, err = service.SetSensitivity(ActorOwnerUI, version, change)
	if err != nil {
		t.Fatal(err)
	}
	change.Level = Inherit
	if _, err := service.SetSensitivity(ActorOwnerUI, version, change); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatal("clearing the override disclosed an inherited L1 field", err)
	}
	if _, err := service.SetSensitivity(ActorAssistant, version-1, change); !errors.Is(err, ErrForbidden) {
		t.Fatal("authorization did not precede the stale version check", err)
	}
	if got, err := service.Project(Selection{ProfileID: "delivery", RecipeID: "address_detail"}, chat); err != nil || got.ProfileID != "delivery" || got.Summary != "详细地址：****" {
		t.Fatalf("missing masked profile locator: %+v, %v", got, err)
	}
}
