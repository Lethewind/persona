package main

import (
	"cmp"
	"context"
	json "encoding/json/v2"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type cardParams struct {
	Version     uint64  `json:"version"`
	Name        *string `json:"name"`
	Gender      *string `json:"gender"`
	DisplayName *string `json:"display_name"`
	Phone       *string `json:"phone"`
	Email       *string `json:"email"`
}

type recordParams struct {
	Version uint64 `json:"version"`
	vault.RecordEdit
}

type subjectParams struct {
	Version uint64 `json:"version"`
	vault.Subject
}

type deleteParams struct {
	Version uint64 `json:"version"`
	ID      string `json:"id"`
}

type sensitivityParams struct {
	Version   uint64             `json:"version"`
	ID        string             `json:"id"`
	Field     string             `json:"field"`
	Level     *vault.Sensitivity `json:"level"`
	Confirmed bool               `json:"confirmed"`
}

type copyParams struct {
	ID     string   `json:"id"`
	Field  string   `json:"field"`
	Fields []string `json:"fields"`
	Recipe string   `json:"recipe"`
}

type securityParams struct {
	Operation string `json:"operation"`
	Current   string `json:"current_passphrase"`
	New       string `json:"new_passphrase"`
	Confirm   string `json:"confirm_passphrase"`
	Confirmed bool   `json:"confirmed"`
}

type bundleReceipt struct {
	ID         string   `json:"id,omitempty"`
	Version    uint64   `json:"version"`
	Invalidate []string `json:"invalidate,omitempty"`
}

type revealParams struct {
	ID    string `json:"id"`
	Scope string `json:"scope"`
}

type revealResult struct {
	ID            string            `json:"id,omitempty"`
	Scope         string            `json:"scope,omitempty"`
	Version       uint64            `json:"version"`
	Fields        map[string]string `json:"fields"`
	SensitiveKeys []string          `json:"sensitive_keys,omitempty"`
}

func actionData(data any, toast string) (*wire.UIBundleActionResult, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return &wire.UIBundleActionResult{Data: raw, Toast: toast}, nil
}

// Register only with a privileged bundle declaring biometric_or_confirm
// for copy_sensitive and reveal_sensitive. The host owns the challenge.
func (app *vaultApp) bundleAction(ctx context.Context, r *ext.UIRequest) (*wire.UIBundleActionResult, error) {
	open, locale := app.snapshot()
	l := langFor(cmp.Or(r.Locale, locale, "zh-Hans"))
	switch r.Action {
	case "unlock":
		var p struct {
			Passphrase string `json:"passphrase"`
		}
		if !bundleParams(r.Params, &p) || p.Passphrase == "" {
			return nil, bundleError(vault.ErrInvalid)
		}
		if _, err := app.unlock(p.Passphrase); err != nil {
			return nil, bundleError(err)
		}
		return &wire.UIBundleActionResult{Toast: l.t("已解锁", "Unlocked")}, nil
	case "lock":
		if !bundleParams(r.Params, &struct{}{}) || !app.lockNow() {
			return nil, bundleError(vault.ErrInvalid)
		}
		return &wire.UIBundleActionResult{Toast: l.t("已锁定", "Locked")}, nil
	}
	if open.status != vaultReady {
		return nil, bundleError(store.ErrLocked)
	}
	var result *wire.UIBundleActionResult
	var err error
	switch r.Action {
	case "security_action":
		var p securityParams
		if !bundleParams(r.Params, &p) {
			return nil, bundleError(vault.ErrInvalid)
		}
		if err := app.bundleSecurity(ctx, p); err != nil {
			return nil, bundleError(err)
		}
		result = &wire.UIBundleActionResult{Toast: l.t("安全设置已更新", "Security settings updated")}
	case "copy_field", "copy_bundle", "copy_sensitive":
		result, err = bundleCopy(open.service, r, l)
	case "reveal_ordinary":
		result, err = bundleReveal(open.service, r, false)
	case "reveal_sensitive":
		result, err = bundleReveal(open.service, r, true)
	default:
		var receipt bundleReceipt
		receipt, err = bundleWrite(open.service, r)
		if err != nil {
			return nil, bundleError(err)
		}
		result, err = actionData(receipt, l.t("更改已保存", "Changes saved"))
	}
	if err != nil {
		return nil, err
	}
	if !app.touchActivity(open) {
		return nil, bundleError(store.ErrLocked)
	}
	return result, nil
}

func (app *vaultApp) bundleSecurity(ctx context.Context, p securityParams) error {
	if !p.Confirmed {
		return vault.ErrInvalid
	}
	switch p.Operation {
	case "enable_passphrase", "change_passphrase":
		if !validPassphraseInput(p.New) || p.New != p.Confirm {
			return vault.ErrInvalid
		}
		if p.Operation == "enable_passphrase" {
			return app.enablePassphrase(p.New)
		}
		return app.changePassphrase(p.Current, p.New)
	case "disable_passphrase":
		if p.Current != "" {
			return app.disablePassphrase(ctx, p.Current)
		}
	}
	return vault.ErrInvalid
}

func bundleWrite(svc *vault.Service, r *ext.UIRequest) (bundleReceipt, error) {
	var result bundleReceipt
	var err error
	switch r.Action {
	case "save_custom_type":
		var p struct {
			Version uint64 `json:"version"`
			vault.CustomType
		}
		if !bundleParams(r.Params, &p) {
			return result, vault.ErrInvalid
		}
		if p.ID == "" {
			p.ID = newID("ct")
		}
		result.ID = p.ID
		result.Version, err = svc.SaveCustomType(vault.ActorOwnerUI, p.Version, p.CustomType)
		result.Invalidate = []string{"overview", "record"}
	case "delete_custom_type":
		var p deleteParams
		if !bundleParams(r.Params, &p) || p.ID == "" {
			return result, vault.ErrInvalid
		}
		result.ID = p.ID
		result.Version, err = svc.DeleteCustomType(vault.ActorOwnerUI, p.Version, p.ID)
		result.Invalidate = []string{"overview"}
	case "save_copy_preference":
		var p struct {
			Version    uint64   `json:"version"`
			TemplateID string   `json:"template_id"`
			Fields     []string `json:"fields"`
		}
		if !bundleParams(r.Params, &p) || p.Fields == nil {
			return result, vault.ErrInvalid
		}
		result.Version, err = svc.SetCopyPreference(vault.ActorOwnerUI, p.Version, p.TemplateID, p.Fields)
		result.Invalidate = []string{"overview"}
	case "save_mycard":
		var p cardParams
		if !bundleParams(r.Params, &p) {
			return result, vault.ErrInvalid
		}
		card, err := svc.MyCard()
		if err != nil {
			return result, err
		}
		if card.Version != p.Version {
			return result, vault.ErrConflict
		}
		if p.Name == nil && p.Gender == nil && p.DisplayName == nil && p.Phone == nil && p.Email == nil {
			return result, vault.ErrInvalid
		}
		empty := isMyCardEmpty(card)
		apply := func(field *string, value *string) {
			if value != nil {
				*field = strings.TrimSpace(*value)
			}
		}
		apply(&card.Name, p.Name)
		apply(&card.Gender, p.Gender)
		apply(&card.DisplayName, p.DisplayName)
		apply(&card.Phone, p.Phone)
		apply(&card.Email, p.Email)
		if empty && isMyCardEmpty(card) {
			return result, vault.ErrInvalid
		}
		result.Version, err = svc.SaveMyCard(vault.ActorOwnerUI, p.Version, card)
		return result, err
	case "save_record":
		var p recordParams
		if !bundleParams(r.Params, &p) {
			return result, vault.ErrInvalid
		}
		result.ID, result.Version, err = svc.EditRecord(vault.ActorOwnerUI, p.Version, p.RecordEdit)
	case "save_subject":
		var p subjectParams
		if !bundleParams(r.Params, &p) {
			return result, vault.ErrInvalid
		}
		if p.ID == "" {
			p.ID = newID("subj")
		} else {
			owner, e := svc.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
			if e != nil {
				return result, e
			}
			if _, ok := findSubject(owner.Subjects, p.ID); !ok {
				return result, vault.ErrNotFound
			}
		}
		result.ID = p.ID
		result.Version, err = svc.Save(vault.ActorOwnerUI, p.Version, vault.Change{Subject: &p.Subject})
	case "delete_record", "delete_subject":
		var p deleteParams
		if !bundleParams(r.Params, &p) || p.ID == "" {
			return result, vault.ErrInvalid
		}
		var target vault.DeleteTarget
		if r.Action == "delete_record" {
			target.RecordID = p.ID
		} else {
			target.SubjectID = p.ID
		}
		result.ID = p.ID
		result.Version, err = svc.Delete(vault.ActorOwnerUI, p.Version, target)
	case "update_sensitivity":
		var p sensitivityParams
		if !bundleParams(r.Params, &p) || p.Level == nil || p.ID == "" {
			return result, vault.ErrInvalid
		}
		result.ID = p.ID
		result.Version, err = svc.SetSensitivity(vault.ActorOwnerUI, p.Version, vault.SensitivityChange{RecordID: p.ID, FieldKey: p.Field, Level: *p.Level, ConfirmedChatDisclosure: p.Confirmed})
	default:
		return result, vault.ErrInvalid
	}
	return result, err
}

func bundleCopy(svc *vault.Service, r *ext.UIRequest, l uiLang) (*wire.UIBundleActionResult, error) {
	var p copyParams
	if !bundleParams(r.Params, &p) || p.ID == "" || r.Action == "copy_field" && p.Field == "" || r.Action == "copy_bundle" && p.Field != "" {
		return nil, bundleError(vault.ErrInvalid)
	}
	if p.Field != "" {
		if len(p.Fields) > 0 || p.Recipe != "" {
			return nil, bundleError(vault.ErrInvalid)
		}
		p.Fields = []string{p.Field}
	}
	// Project resolves the selection and its maximum level together. Never
	// authorize by inspecting a different revision, or by trusting a client flag.
	proj, err := svc.Project(vault.Selection{RecordID: p.ID, Fields: p.Fields, RecipeID: p.Recipe}, vault.View{Channel: vault.ChannelOwnerUI, Reveal: true, ViewerDeviceID: string(r.ViewerDeviceID)})
	if err != nil {
		return nil, bundleError(err)
	}
	if requiresProtectedCopy(proj.Sensitivity) {
		if r.Action != "copy_sensitive" {
			return nil, &ext.Error{Code: "sensitive", Message: l.t("含高敏字段，请使用 copy_sensitive", "Use copy_sensitive for selections containing L3 fields.")}
		}
		if len(proj.Text) > 4096 {
			return nil, &ext.Error{Code: "too_large", Message: l.t("请减少复制的字段", "Select fewer fields to copy.")}
		}
		return &wire.UIBundleActionResult{ProtectedCopy: &wire.ProtectedCopy{Value: proj.Text, ClearAfterSeconds: clearSensitiveSeconds, Label: l.appTitle(), Toast: l.t("已复制（60 秒后自动清空剪贴板）", "Copied — clipboard clears in 60s")}}, nil
	}
	if r.Action == "copy_sensitive" {
		return nil, bundleError(vault.ErrInvalid)
	}
	return actionData(struct {
		Text string `json:"text"`
	}{proj.Text}, l.t("已复制", "Copied"))
}

func bundleReveal(svc *vault.Service, r *ext.UIRequest, allowSensitive bool) (*wire.UIBundleActionResult, error) {
	var p revealParams
	if !bundleParams(r.Params, &p) {
		return nil, bundleError(vault.ErrInvalid)
	}
	switch {
	case p.ID != "" && p.Scope == "":
	case p.ID == "" && p.Scope == "my_card":
	default:
		return nil, bundleError(vault.ErrInvalid)
	}
	owner, err := svc.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI, Reveal: true, ViewerDeviceID: string(r.ViewerDeviceID)})
	if err != nil {
		return nil, bundleError(err)
	}
	out := revealResult{ID: p.ID, Scope: p.Scope, Version: owner.Version, Fields: map[string]string{}}
	include := func(f vault.FieldInfo) {
		if !allowSensitive && f.EffectiveSensitivity > vault.L2 {
			out.SensitiveKeys = append(out.SensitiveKeys, f.Key)
			return
		}
		out.Fields[f.Key] = f.PlainValue
	}
	if p.Scope == "my_card" {
		identityID, contactID := owner.PrimaryCardIDs()
		card := vault.MyCard{IdentityID: identityID, ContactID: contactID}
		for _, key := range []string{"name", "gender", "display_name", "phone", "email"} {
			if f, ok := cardField(owner, card, key); ok {
				include(f)
			}
		}
		return actionData(out, "")
	}
	record, ok := findRecord(owner.Records, p.ID)
	if !ok {
		return nil, bundleError(vault.ErrNotFound)
	}
	for _, f := range record.Fields {
		include(f)
	}
	return actionData(out, "")
}
