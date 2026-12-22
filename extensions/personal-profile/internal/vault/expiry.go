package vault

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

type ExpiryAlert struct {
	RecordID   string      `json:"record_id"`
	SubjectID  string      `json:"subject_id"`
	TemplateID string      `json:"template_id"`
	Title      string      `json:"title"`
	FieldKey   string      `json:"field_key"`
	DocType    string      `json:"doc_type,omitempty"`
	ExpiryDate string      `json:"expiry_date"`
	DaysLeft   int         `json:"days_left"`
	Status     string      `json:"status"`
	Level      Sensitivity `json:"-"`
}

func (service *Service) ExpiryAlerts(now time.Time, withinDays int) ([]ExpiryAlert, error) {
	state, _, err := service.load()
	if err != nil {
		return nil, err
	}
	return state.expiryAlerts(now, withinDays), nil
}

func (state *snapshot) expiryAlerts(now time.Time, withinDays int) []ExpiryAlert {
	if withinDays <= 0 {
		withinDays = 90
	}
	year, month, day := now.Date()
	today := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	var alerts []ExpiryAlert
	for _, record := range state.Records {
		template, _ := lookupTemplate(record.TemplateID, state.CustomTypes)
		for _, spec := range template.Fields {
			value := record.Fields[spec.Key]
			level := record.effective(spec)
			if !spec.ExpiryAlert || value == "" || level == L3 {
				continue
			}
			// All populated date fields were validated when loading the snapshot.
			expiry, _ := time.Parse(time.DateOnly, value)
			days := int((expiry.Unix() - today.Unix()) / 86400)
			if days > withinDays {
				continue
			}
			alert := ExpiryAlert{
				RecordID: record.ID, SubjectID: record.SubjectID, TemplateID: record.TemplateID,
				Level: level, FieldKey: spec.Key, Title: spec.Label, ExpiryDate: value, DaysLeft: days, Status: "upcoming",
			}
			if record.TemplateID == "document" {
				alert.Title, alert.DocType = "证件到期", safeDocType(record, template)
			}
			if days < 0 {
				alert.Status = "expired"
			} else if days <= 30 {
				alert.Status = "expiring_soon"
			}
			alerts = append(alerts, alert)
		}
	}
	slices.SortFunc(alerts, func(left, right ExpiryAlert) int {
		return cmp.Or(cmp.Compare(left.DaysLeft, right.DaysLeft), cmp.Compare(left.RecordID, right.RecordID), cmp.Compare(left.FieldKey, right.FieldKey))
	})
	return alerts
}

func safeDocType(record Record, template Template) string {
	docType := record.Fields["doc_type"]
	for _, spec := range template.Fields {
		if spec.Key == "doc_type" && record.effective(spec) != L1 {
			return ""
		}
		if spec.Key != "doc_number" && record.effective(spec) != L3 {
			continue
		}
		if secret := record.Fields[spec.Key]; secret != "" && strings.Contains(docType, secret) {
			return ""
		}
	}
	return docType
}
