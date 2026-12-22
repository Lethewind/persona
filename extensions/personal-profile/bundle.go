package main

import (
	"bytes"
	"cmp"
	"context"
	json "encoding/json/v2"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Keep read-only DTOs separate from the owner/editor models. Queries can run
// without a gesture and never request Reveal, even on a paired device.
type bundleOverview struct {
	Status          string              `json:"status"`
	KeyMode         string              `json:"key_mode"`
	Locale          string              `json:"locale"`
	Version         uint64              `json:"version"`
	CopyPreferences map[string][]string `json:"copy_preferences,omitempty"`
	MyCard          *bundleCard         `json:"my_card,omitempty"`
	Counts          map[string]int      `json:"counts"`
	Records         []bundleSummary     `json:"records"`
	ExpiryAlerts    []vault.ExpiryAlert `json:"expiry_alerts"`
	Subjects        []vault.Subject     `json:"subjects"`
	CustomTypes     []vault.CustomType  `json:"custom_types"`
	Templates       []bundleTemplate    `json:"templates"`
}

type bundleCard struct {
	PublicSummary     string        `json:"public_summary"`
	IdentityID        string        `json:"identity_id,omitempty"`
	ContactID         string        `json:"contact_id,omitempty"`
	AddressID         string        `json:"address_id,omitempty"`
	AddressCopyFields []string      `json:"address_copy_fields,omitempty"`
	AddressSensitive  bool          `json:"address_sensitive,omitempty"`
	Fields            []bundleField `json:"fields"`
}

type bundleSummary struct {
	ID         string            `json:"id"`
	TemplateID string            `json:"template_id"`
	SubjectID  string            `json:"subject_id"`
	Title      string            `json:"title"`
	Pinned     bool              `json:"pinned"`
	Preview    string            `json:"preview"`
	MaxLevel   vault.Sensitivity `json:"max_level"`
}

type bundleRecord struct {
	bundleSummary
	Version uint64            `json:"version"`
	Subject vault.Subject     `json:"subject"`
	Level   vault.Sensitivity `json:"level"`
	Fields  []bundleField     `json:"fields"`
	Presets []bundlePreset    `json:"presets"`
}

type bundleField struct {
	Key       string            `json:"key"`
	Label     string            `json:"label"`
	Level     vault.Sensitivity `json:"level"`
	Display   string            `json:"display"`
	Copyable  bool              `json:"copyable"`
	Sensitive bool              `json:"sensitive"`
}

type bundlePreset struct {
	ID        string   `json:"id"`
	Label     string   `json:"label"`
	Fields    []string `json:"fields"`
	Sensitive bool     `json:"sensitive"`
}

type bundleTemplate struct {
	Custom      bool              `json:"custom,omitempty"`
	Description string            `json:"description,omitempty"`
	Icon        string            `json:"icon,omitempty"`
	ID          string            `json:"id"`
	Label       string            `json:"label"`
	Fields      []bundleFieldSpec `json:"fields"`
}

type bundleFieldSpec struct {
	Widget       string            `json:"widget"`
	Options      []string          `json:"options,omitempty"`
	ExpiryAlert  bool              `json:"expiry_alert"`
	Key          string            `json:"key"`
	Label        string            `json:"label"`
	Type         vault.FieldType   `json:"type"`
	DefaultLevel vault.Sensitivity `json:"default_level"`
}

type recordID struct {
	ID string `json:"id"`
}

func bundleParams(raw []byte, target any) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	return raw[0] == '{' && json.Unmarshal(raw, target, json.RejectUnknownMembers(true)) == nil
}

func bundleError(err error) error {
	switch {
	case isConflictError(err):
		return &ext.Error{Code: "conflict", Message: "The vault changed. Refresh before saving."}
	case errors.Is(err, vault.ErrNotFound):
		return &ext.Error{Code: "not_found", Message: "Item not found."}
	case errors.Is(err, vault.ErrInUse):
		return &ext.Error{Code: "in_use", Message: "This item is still referenced."}
	case errors.Is(err, vault.ErrConfirmationRequired):
		return &ext.Error{Code: "confirmation_required", Message: "Confirm disclosure in chat first."}
	case errors.Is(err, vault.ErrForbidden):
		return &ext.Error{Code: "forbidden", Message: "Action not permitted."}
	case errors.Is(err, store.ErrLocked):
		return &ext.Error{Code: "locked", Message: "Unlock Personal Profile first."}
	case errors.Is(err, store.ErrDirSync):
		return &ext.Error{Code: "uncertain", Message: "Vault replaced but directory sync failed. Reload before retrying."}
	case errors.Is(err, store.ErrInvalidKey):
		return &ext.Error{Code: "invalid_key", Message: "Could not unlock the vault."}
	case errors.Is(err, errVaultKeyNotConfigured):
		return &ext.Error{Code: "needs_key", Message: "Configure vault_key first."}
	case errors.Is(err, vault.ErrInvalid), errors.Is(err, store.ErrInvalidPassphrase), errors.Is(err, store.ErrKeyMode):
		return &ext.Error{Code: "invalid", Message: "Invalid operation or parameters."}
	default:
		return &ext.Error{Code: "unavailable", Message: "Could not access Personal Profile."}
	}
}

func (app *vaultApp) bundleQuery(_ context.Context, r *ext.QueryRequest) (*wire.UIQueryResult, error) {
	open, locale := app.snapshot()
	rawLocale := cmp.Or(r.Locale, locale, "zh-Hans")
	l := langFor(rawLocale)
	var result any
	switch r.Query {
	case "overview":
		if !bundleParams(r.Params, &struct{}{}) {
			return nil, bundleError(vault.ErrInvalid)
		}
		o, err := app.bundleOverview(open, l, rawLocale)
		if err != nil {
			return nil, bundleError(err)
		}
		result = o
	case "record":
		var params recordID
		if !bundleParams(r.Params, &params) || params.ID == "" {
			return nil, bundleError(vault.ErrInvalid)
		}
		if open.status != vaultReady {
			return nil, bundleError(store.ErrLocked)
		}
		owner, err := open.service.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
		if err != nil {
			return nil, bundleError(err)
		}
		record, ok := findRecord(owner.Records, params.ID)
		if !ok {
			return nil, bundleError(vault.ErrNotFound)
		}
		result = projectRecord(owner, record, l)
	default:
		return nil, bundleError(vault.ErrInvalid)
	}
	data, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	// Background queries must not extend the idle unlock window.
	if current, _ := app.snapshot(); current.service != open.service {
		return nil, bundleError(store.ErrLocked)
	}
	return &wire.UIQueryResult{Data: data}, nil
}

func bundleLocale(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.HasPrefix(lower, "zh"):
		return "zh-Hans"
	case strings.HasPrefix(lower, "ja"):
		return "ja"
	default:
		return "en"
	}
}

func (app *vaultApp) bundleOverview(open openResult, l uiLang, rawLocale string) (bundleOverview, error) {
	o := bundleOverview{Status: "needs_key", KeyMode: "manual_key", Locale: bundleLocale(rawLocale), Counts: map[string]int{}}
	if open.status == vaultLockedPassphrase {
		o.Status = "locked_passphrase"
		o.KeyMode = "passphrase"
	}
	if open.status != vaultReady {
		return o, nil
	}
	o.Status = "ready"
	app.mu.Lock()
	if open.store.KeyMode() == store.KeyModePassphrase {
		o.KeyMode = "passphrase"
	} else if checkKey(app.vaultKey) != keyReady {
		o.KeyMode = "host_secret"
	}
	app.mu.Unlock()
	data, err := open.service.Overview(vault.ActorOwnerUI, app.currentTime(), expiryAlertWindowDays)
	if err != nil {
		return o, err
	}
	o.Version, o.Subjects, o.ExpiryAlerts = data.Version, data.Subjects, data.Alerts
	o.CopyPreferences = data.CopyPreferences
	o.CustomTypes = data.CustomTypes
	for _, t := range vault.BuiltinTemplates() {
		o.Templates = append(o.Templates, projectTemplate(t, builtinName(l, t.ID), false, l))
		o.Counts[t.ID] = 0
	}
	for _, ct := range data.CustomTypes {
		t := projectTemplate(ct.Template(), ct.Name, true, l)
		t.Description, t.Icon = ct.Description, ct.Icon
		o.Templates = append(o.Templates, t)
		o.Counts[ct.ID] = 0
	}
	for _, r := range data.Records {
		o.Counts[r.TemplateID]++
		o.Records = append(o.Records, recordSummary(r))
	}
	card := data.Card
	o.MyCard = &bundleCard{PublicSummary: card.PublicSummary, IdentityID: card.IdentityID, ContactID: card.ContactID, AddressID: card.AddressID}
	if card.AddressID != "" {
		address, _ := findRecord(data.Records, card.AddressID)
		o.MyCard.AddressCopyFields, o.MyCard.AddressSensitive = projectAddressCopy(address, data.CopyPreferences["address"])
	}
	for _, key := range []string{"name", "gender", "display_name", "phone", "email"} {
		if f, ok := cardField(data.OwnerState, card, key); ok {
			o.MyCard.Fields = append(o.MyCard.Fields, projectField(f, l, ""))
		}
	}
	return o, nil
}

func builtinName(l uiLang, id string) string {
	switch id {
	case "vehicle":
		return l.t("车辆信息", "Vehicle")
	case "insurance":
		return l.t("保险保单", "Insurance Policy")
	case "membership":
		return l.t("会员与常旅客", "Membership & Loyalty")
	}
	return l.templateName(id)
}

var fieldNamesEN = map[string]string{
	"plate_number": "License Plate", "model": "Model", "vin": "VIN", "engine_number": "Engine Number",
	"insurer": "Insurer", "inspection_expiry": "Inspection Expiry", "insurance_expiry": "Insurance Expiry",
	"policy_type": "Policy Type", "insured_person": "Insured Person", "policy_number": "Policy Number",
	"claim_phone": "Claims / Customer Service", "effective_date": "Effective Date",
	"program": "Program", "member_number": "Member Number", "tier": "Tier", "bound_phone": "Linked Phone",
}

func bundleFieldLabel(l uiLang, templateID, key, label string) string {
	if strings.HasPrefix(templateID, "ct_") {
		return label
	}
	if en, ok := fieldNamesEN[key]; ok {
		return l.t(label, en)
	}
	if key == "expiry_date" && templateID == "insurance" {
		return l.t(label, "Expiry / Renewal Date")
	}
	if key == "expiry_date" && templateID == "membership" {
		return l.t(label, "Expiry Date")
	}
	return l.fieldLabel(key, label)
}

func projectTemplate(t vault.Template, name string, custom bool, l uiLang) bundleTemplate {
	out := bundleTemplate{ID: t.ID, Label: name, Custom: custom}
	for _, f := range t.Fields {
		out.Fields = append(out.Fields, bundleFieldSpec{
			Key: f.Key, Label: bundleFieldLabel(l, t.ID, f.Key, f.Label), Type: f.Type, DefaultLevel: f.DefaultSensitivity,
			Widget: string(f.Widget), Options: f.Options, ExpiryAlert: f.ExpiryAlert,
		})
	}
	return out
}

func recordSummary(r vault.RecordInfo) bundleSummary {
	var preview []string
	add := func(val string) {
		if val == "" || val == "****" || (r.Title != "" && strings.Contains(r.Title, val)) || slices.Contains(preview, val) {
			return
		}
		preview = append(preview, val)
	}
	for _, f := range r.Fields {
		if f.MaskedValue != "****" {
			add(f.MaskedValue)
		} else if f.PublicValue != "" {
			add(f.PublicValue)
		}
		if len(preview) == 2 {
			break
		}
	}
	return bundleSummary{ID: r.ID, TemplateID: r.TemplateID, SubjectID: r.SubjectID, Title: r.Title, Pinned: r.Pinned, Preview: strings.Join(preview, " · "), MaxLevel: r.MaxSensitivity}
}

func requiresProtectedCopy(level vault.Sensitivity) bool {
	return level == vault.L3
}

func projectAddressCopy(address vault.RecordInfo, preference []string) ([]string, bool) {
	byKey := make(map[string]vault.FieldInfo)
	bySemantic := make(map[string]vault.FieldInfo)
	for _, f := range address.Fields {
		byKey[f.Key] = f
		bySemantic[f.Semantic] = f
	}
	if fields, sensitive := projectCopyFields(preference, byKey); len(fields) > 0 {
		return fields, sensitive
	}
	// Keep the populated parts of delivery_full even on incomplete addresses.
	for _, recipe := range vault.Recipes() {
		if recipe.ID == "delivery_full" {
			return projectCopyFields(recipe.Fields, bySemantic)
		}
	}
	return nil, false
}

func projectCopyFields(keys []string, available map[string]vault.FieldInfo) ([]string, bool) {
	var fields []string
	var level vault.Sensitivity
	for _, key := range keys {
		if f, ok := available[key]; ok {
			fields = append(fields, f.Key)
			level = max(level, f.EffectiveSensitivity)
		}
	}
	return fields, requiresProtectedCopy(level)
}

func projectField(f vault.FieldInfo, l uiLang, templateID string) bundleField {
	sensitive := requiresProtectedCopy(f.EffectiveSensitivity)
	return bundleField{
		Key: f.Key, Label: bundleFieldLabel(l, templateID, f.Key, f.Label), Level: f.EffectiveSensitivity,
		Display:  cmp.Or(f.PublicValue, f.MaskedValue),
		Copyable: !sensitive, Sensitive: sensitive,
	}
}

func projectRecord(owner vault.OwnerState, r vault.RecordInfo, l uiLang) bundleRecord {
	subject, _ := findSubject(owner.Subjects, r.SubjectID)
	out := bundleRecord{bundleSummary: recordSummary(r), Version: owner.Version, Subject: subject, Level: r.Sensitivity}
	bySemantic := map[string]vault.FieldInfo{}
	for _, f := range r.Fields {
		out.Fields = append(out.Fields, projectField(f, l, r.TemplateID))
		bySemantic[f.Semantic] = f
	}
	for _, recipe := range r.AvailableRecipes {
		preset := bundlePreset{ID: recipe.ID, Label: l.recipeLabel(recipe.ID)}
		preset.Fields, preset.Sensitive = projectCopyFields(recipe.Fields, bySemantic)
		out.Presets = append(out.Presets, preset)
	}
	return out
}
