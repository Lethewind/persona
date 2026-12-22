package vault

import (
	"crypto/rand"
	"maps"
	"time"
)

const selfID = "subj_self"

type MyCard struct {
	IdentityID    string `json:"-"`
	ContactID     string `json:"-"`
	AddressID     string `json:"-"`
	Version       uint64 `json:"version"`
	Name          string `json:"-"`
	Gender        string `json:"-"`
	DisplayName   string `json:"-"`
	Phone         string `json:"-"`
	Email         string `json:"-"`
	DefaultCity   string `json:"-"`
	PublicName    string `json:"-"`
	PublicSummary string `json:"public_summary"`
}

func (state *snapshot) primaryRecord(template string) Record {
	var primary Record
	for _, record := range state.Records {
		if record.SubjectID != selfID || record.TemplateID != template {
			continue
		}
		if template == "address" && record.Fields["city"] == "" && !directCity(record.Fields["province"]) {
			continue
		}
		if primary.ID == "" || (record.Pinned && !primary.Pinned) || (record.Pinned == primary.Pinned && record.ID < primary.ID) {
			primary = record
		}
	}
	return primary
}

// PrimaryCardIDs returns the backing identity and contact record IDs for My Card
// using the same selection precedence as MyCard().
func (owner OwnerState) PrimaryCardIDs() (identityID, contactID string) {
	pick := func(template string) string {
		var best RecordInfo
		for _, record := range owner.Records {
			if record.SubjectID != selfID || record.TemplateID != template {
				continue
			}
			if best.ID == "" || (record.Pinned && !best.Pinned) || (record.Pinned == best.Pinned && record.ID < best.ID) {
				best = record
			}
		}
		return best.ID
	}
	return pick("identity"), pick("contact")
}

func (service *Service) MyCard() (MyCard, error) {
	state, version, err := service.load()
	if err != nil {
		return MyCard{}, err
	}
	return state.myCard(version)
}

func (state *snapshot) myCard(version uint64) (MyCard, error) {
	identity := state.primaryRecord("identity")
	contact := state.primaryRecord("contact")
	address := state.primaryRecord("address")
	card := MyCard{
		Version:     version,
		IdentityID:  identity.ID,
		ContactID:   contact.ID,
		AddressID:   address.ID,
		Name:        identity.Fields["name"],
		Gender:      identity.Fields["gender"],
		DisplayName: identity.Fields["display_name"],
		Phone:       contact.Fields["phone"],
		Email:       contact.Fields["email"],
		DefaultCity: address.visibleValue("city", L2),
	}
	if directCity(address.Fields["province"]) {
		card.DefaultCity = address.visibleValue("province", L2)
	}
	card.PublicName = identity.visibleValue("display_name", L1)
	if name := identity.visibleValue("name", L2); name != "" {
		card.PublicName = identity.publicName(name)
	}
	var summary []field
	for _, record := range []Record{identity, contact, address} {
		if record.ID == "" {
			continue
		}
		fields, err := record.fields(state.CustomTypes)
		if err != nil {
			return MyCard{}, err
		}
		for _, item := range fields {
			if item.level == L3 || item.spec.Key == "purpose" {
				continue
			}
			if record.TemplateID == "address" && item.spec.Key != "province" && item.spec.Key != "city" {
				continue
			}
			summary = append(summary, item)
		}
	}
	card.PublicSummary = maskedSummary(summary)
	return card, nil
}

func (service *Service) SaveMyCard(actor Actor, expectedVersion uint64, card MyCard) (uint64, error) {
	if actor != ActorOwnerUI {
		return 0, ErrForbidden
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return 0, err
	}
	state.ensureSelf()
	now := service.now().UTC()
	identity := map[string]string{"name": card.Name, "gender": card.Gender, "display_name": card.DisplayName}
	contact := map[string]string{"phone": card.Phone, "email": card.Email}
	if err := state.updateCardRecord("identity", identity, now); err != nil {
		return 0, err
	}
	if err := state.updateCardRecord("contact", contact, now); err != nil {
		return 0, err
	}
	if err := state.validate(); err != nil {
		return 0, err
	}
	return service.commit(state, expectedVersion, actor, "save_my_card")
}

func (state *snapshot) ensureSelf() {
	if _, exists := state.Subjects[selfID]; !exists {
		state.Subjects[selfID] = Subject{ID: selfID, Kind: Person, Title: "本人"}
	}
}

func (state *snapshot) updateCardRecord(template string, values map[string]string, now time.Time) error {
	record := state.primaryRecord(template)
	fields := make(map[string]string, len(values))
	maps.Copy(fields, record.Fields)
	for key, value := range values {
		if value == "" {
			delete(fields, key)
		} else {
			fields[key] = value
		}
	}
	if maps.Equal(fields, record.Fields) {
		return nil
	}
	if len(fields) == 0 {
		delete(state.Records, record.ID)
		return nil
	}
	if record.ID == "" {
		record = Record{ID: "rec_" + rand.Text(), SubjectID: selfID, TemplateID: template}
	}
	record.Fields = fields
	return state.putRecord(ActorOwnerUI, record, now)
}
