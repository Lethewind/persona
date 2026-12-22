package main

import (
	"context"
	"errors"
	"slices"
	"strings"

	op "github.com/1password/onepassword-sdk-go"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The desktop proxy intentionally lacks these methods. Only the token recipient calls them.
type storeAPI interface {
	opAPI
	createItem(context.Context, op.ItemCreateParams) (op.Item, error)
	putItem(context.Context, op.Item) (op.Item, error)
}

var _ storeAPI = sdkAPI{}

func (s sdkAPI) createItem(ctx context.Context, p op.ItemCreateParams) (op.Item, error) {
	return s.c.Items().Create(ctx, p)
}

func (s sdkAPI) putItem(ctx context.Context, it op.Item) (op.Item, error) {
	return s.c.Items().Put(ctx, it)
}

// The SDK exposes most failures as free text. Classify locally and discard the entire
// diagnostic, including any structured data, before updating status or answering the manager.
func (a *app) serviceStoreError(err error) error {
	var rate *op.RateLimitExceededError
	var clean error
	switch {
	case errors.As(err, &rate), hasAny(err, "rate limit", "too many requests", "status 429", "http 429"):
		clean = storeError(&ext.Error{Code: codeRateLimited})
	case kindOf(err) == errAuth, hasAny(err, "status 401", "http 401"):
		clean = &ext.Error{Code: codeNotSignedIn, Message: "1Password refused the service account token"}
	case hasAny(err, "permission", "read-only", "read only", "forbidden", "access denied", "not authorized", "insufficient access", "not allowed", "status 403", "http 403"):
		clean = &ext.Error{Code: codeRefused, Message: "The service account needs Read & Write access to the target vault"}
	case notFound(err), hasAny(err, "status 404", "http 404", "no vault", "no item"):
		clean = storeError(&ext.Error{Code: codeNotFound})
	case hasAny(err, "conflict", "version mismatch", "status 409", "http 409"):
		clean = errItemChanged
	default:
		clean = storeFailure()
	}
	a.record(clean)
	return clean
}

// Keep conflicts distinct from other refusals without matching user-facing text.
var errItemChanged = &ext.Error{Code: codeRefused, Message: "The item changed before commit"}

func (a *app) storeClient(ctx context.Context) (storeAPI, error) {
	if limited, _ := a.limited(); limited {
		return nil, storeError(&ext.Error{Code: codeRateLimited})
	}
	api, err := a.openClient(ctx, a.serviceStoreError)
	if err != nil {
		return nil, err
	}
	writer, ok := api.(storeAPI)
	if !ok {
		return nil, storeFailure()
	}
	return writer, nil
}

// Use live vault and item identities for the card, even when a metadata snapshot is warm.
func (a *app) describeStore(ctx context.Context, t wire.SecretStoreTarget) (wire.SecretStoreTarget, string, error) {
	api, err := a.storeClient(ctx)
	if err != nil {
		return t, "", err
	}
	vs, err := api.listVaults(ctx)
	if err != nil {
		return t, "", a.serviceStoreError(err)
	}
	v, ok := pick(vs, t.Vault, func(v op.VaultOverview) (string, string) { return v.ID, v.Title })
	if !ok || !opID.MatchString(v.ID) {
		return t, "", &ext.Error{Code: codeNotFound, Message: "No unique accessible vault was found. Check the vault ID and service account access."}
	}
	a.mu.Lock()
	token := a.token
	a.mu.Unlock()
	t.Vault = v.ID
	if t.Operation == "edit" {
		if !opID.MatchString(t.Item) {
			return t, "", storeFailure()
		}
		it, err := api.getItem(ctx, t.Vault, t.Item)
		defer dropStoreItem(&it)
		if err != nil {
			return t, "", a.serviceStoreError(err)
		}
		if it.ID != t.Item || it.VaultID != t.Vault || it.Title == "" || itemFromSDK(it).Title != it.Title || redact(it.Title, token) != it.Title {
			return t, "", &ext.Error{Code: codeRefused, Message: "The item cannot be safely identified on the approval card"}
		}
		if err := checkEditable(it); err != nil {
			return t, "", err
		}
		t.Title = it.Title
	}
	a.record(nil)
	return t, redact(v.Title, token), nil
}

// SDK values are strings. Drop references immediately after use. The SDK and Go runtime
// control the lifetime of their internal copies. The envelope owns and clears its byte buffers.
func dropStoreItem(it *op.Item) {
	clear(it.Fields)
	*it = op.Item{}
}

func (a *app) writeStore(ctx context.Context, t wire.SecretStoreTarget, vals []storeValue) (any, error) {
	if err := a.waitMeta(ctx); err != nil {
		return nil, storeFailure()
	}
	api, err := a.storeClient(ctx)
	if err != nil {
		return nil, err
	}
	it := op.Item{Title: t.Title, Category: cliCategory(t.Category), VaultID: t.Vault}
	defer dropStoreItem(&it)
	if t.Operation == "edit" {
		it, err = api.getItem(ctx, t.Vault, t.Item)
		if err != nil {
			return nil, a.serviceStoreError(err)
		}
		if it.ID != t.Item || it.VaultID != t.Vault || it.Title != t.Title || t.Title == "" {
			_ = a.forgetMeta()
			return nil, errItemChanged
		}
		if err := checkEditable(it); err != nil {
			return nil, err
		}
	}
	plan, err := applyStoreFields(&it, t, vals)
	if err != nil {
		return nil, err
	}
	for _, v := range vals {
		clear(v.Value)
	}
	refs, detail, err := a.saveServiceItem(ctx, api, it, plan)
	dropStoreItem(&it)
	if err != nil {
		// A conflict proves the snapshot is stale. An uncertain reply or a
		// failed readback may also follow a committed change. Never retry.
		if errors.Is(err, errItemChanged) || opCode(err) == codeFailed || plan.otp {
			_ = a.forgetMeta()
		}
		return nil, err
	}
	a.record(nil)
	if err := a.storeMetadata(detail); err != nil {
		return nil, storeFailure()
	}
	return wire.SecretStoreResult{Target: t, References: refs}, nil
}

func (a *app) saveServiceItem(ctx context.Context, api storeAPI, it op.Item, plan fieldPlan) (map[string]string, itemDetail, error) {
	var saved op.Item
	var err error
	defer dropStoreItem(&saved)
	if it.ID == "" {
		p := op.ItemCreateParams{VaultID: it.VaultID, Title: it.Title, Category: it.Category,
			Fields: it.Fields, Sections: it.Sections, Tags: it.Tags}
		if it.Notes != "" {
			p.Notes = &it.Notes
		}
		saved, err = api.createItem(ctx, p)
	} else {
		// Put the live item with its original version so a concurrent update fails closed.
		saved, err = api.putItem(ctx, it)
	}
	if err != nil {
		return nil, itemDetail{}, a.serviceStoreError(err)
	}
	if !opID.MatchString(saved.ID) || saved.VaultID != it.VaultID || (it.ID != "" && saved.ID != it.ID) {
		return nil, itemDetail{}, storeFailure()
	}
	if plan.otp {
		// Get computes live OTP details even when the mutation response omits them.
		id, version := saved.ID, saved.Version
		dropStoreItem(&saved)
		saved, err = api.getItem(ctx, it.VaultID, id)
		if err != nil {
			return nil, itemDetail{}, a.serviceStoreError(err)
		}
		if saved.ID != id || saved.Version != version {
			return nil, itemDetail{}, storeOTPFailure()
		}
	}
	refs, err := plan.verify(it, saved)
	if err != nil {
		return nil, itemDetail{}, err
	}
	return refs, itemMetadata(saved, a.metaNameKey), nil
}

func checkEditable(it op.Item) error {
	if it.Version == 0 {
		return &ext.Error{Code: codeRefused, Message: "Cannot safely edit an item without its current version"}
	}
	if len(it.Files) != 0 || it.Document != nil || it.Category == "" || it.Category == op.ItemCategoryDocument || it.Category == op.ItemCategoryUnsupported {
		return &ext.Error{Code: codeRefused, Message: "Cannot safely edit documents, attachments or unsupported items"}
	}
	for _, f := range it.Fields {
		if f.FieldType == "" || f.FieldType == op.ItemFieldTypeUnsupported || strings.EqualFold(string(f.FieldType), "passkey") {
			return &ext.Error{Code: codeRefused, Message: "Cannot safely edit passkeys or unsupported fields"}
		}
	}
	return nil
}

type fieldPlan struct {
	written    map[string]int // positions in the request item, after all deletions
	removed    []string
	notes, otp bool
}

// Built-ins take precedence over custom fields with the same title. Otherwise a name
// must identify one field by title or ID. Never guess which section a caller meant.
func storeFieldIndex(it op.Item, name, builtin string) (int, error) {
	match := -1
	if builtin != "" {
		for i, f := range it.Fields {
			if f.ID == builtin {
				if match >= 0 {
					return -1, storeFailure()
				}
				match = i
			}
		}
	}
	if match < 0 {
		for i, f := range it.Fields {
			if f.Title == name || f.ID == name {
				if match >= 0 {
					return -1, storeFailure()
				}
				match = i
			}
		}
	}
	if match >= 0 {
		sid := it.Fields[match].SectionID
		if sid != nil && *sid != "" && !slices.ContainsFunc(it.Sections, func(s op.ItemSection) bool {
			return s.ID == *sid && strings.TrimSpace(s.Title) == ""
		}) {
			return -1, &ext.Error{Code: codeRefused, Message: "Named or unknown sections are not supported for storage yet"}
		}
	}
	return match, nil
}

const noteFieldID = "notesPlain"

func applyStoreFields(it *op.Item, t wire.SecretStoreTarget, vals []storeValue) (fieldPlan, error) {
	p := fieldPlan{written: make(map[string]int)}
	for _, f := range t.Fields {
		if !f.Delete {
			continue
		}
		i, err := storeFieldIndex(*it, f.Name, "")
		if err != nil {
			return p, err
		}
		if f.Name == noteFieldID && it.Notes != "" {
			if i >= 0 {
				return p, storeFailure()
			}
			it.Notes = ""
			p.notes = true
			continue
		}
		if i < 0 || it.Fields[i].ID == "" {
			return p, storeFailure()
		}
		p.removed = append(p.removed, it.Fields[i].ID)
		it.Fields = slices.Delete(it.Fields, i, i+1)
	}

	category := ""
	switch it.Category {
	case op.ItemCategoryLogin:
		category = "LOGIN"
	case op.ItemCategoryPassword:
		category = "PASSWORD"
	}
	for _, f := range t.Fields {
		if f.Delete {
			continue
		}
		bid, label, _, typ, builtin := builtinFieldSpec(category, f.Name, f.Type)
		i, err := storeFieldIndex(*it, f.Name, bid)
		if err != nil {
			return p, err
		}
		var value string
		if !f.KeepValue {
			if len(vals) == 0 || vals[0].Name != f.Name {
				return p, storeFailure()
			}
			value, vals = string(vals[0].Value), vals[1:]
		}
		if f.Name == noteFieldID && i >= 0 && it.Notes != "" {
			return p, storeFailure()
		}
		if f.Name == noteFieldID && i < 0 {
			if f.Type != "STRING" || (f.KeepValue && it.Notes == "") {
				return p, storeFailure()
			}
			if !f.KeepValue {
				it.Notes = value
			}
			p.notes = true
			continue
		}
		if i < 0 {
			if f.KeepValue {
				return p, storeFailure()
			}
			if !builtin {
				label = f.Name
			}
			i = len(it.Fields)
			it.Fields = append(it.Fields, op.ItemField{ID: bid, Title: label})
		}
		for _, previous := range p.written {
			if previous == i {
				return p, storeFailure()
			}
		}
		field := &it.Fields[i]
		if f.KeepValue {
			value = field.Value
			if value == "" {
				return p, storeFailure()
			}
		}
		if !builtin || bid != field.ID || f.KeepValue {
			typ = f.Type
		}
		if typ == "OTP" {
			value, err = normalizeOTPValue(value, it.Title, f.Name)
			if err != nil {
				return p, err
			}
			p.otp = true
		}
		id := storeFieldID(typ, field.ID)
		if !refSafe(id) || strings.TrimSpace(id) != id {
			return p, storeFailure()
		}
		if id != field.ID && field.ID != "" {
			p.removed = append(p.removed, field.ID)
		}
		field.ID, field.FieldType, field.Value, field.Details = id, cliFieldType(typ), value, nil
		p.written[f.Name] = i
		// The wire has no tags array. Only an explicit, public field name on the
		// approved create card can contribute a tag. Its file remains a private field.
		if tag, ok := strings.CutPrefix(f.Name, "add_tag."); ok && t.Operation == "create" && f.Type == "STRING" {
			if tag == "" || strings.TrimSpace(tag) != tag {
				return p, storeFailure()
			}
			it.Tags = append(it.Tags, tag)
		}
	}
	return p, nil
}

func (p fieldPlan) verify(sent, saved op.Item) (map[string]string, error) {
	if saved.VaultID != sent.VaultID || saved.Title != sent.Title || saved.Category != sent.Category ||
		saved.Version <= sent.Version || saved.Notes != sent.Notes {
		return nil, storeFailure()
	}
	for _, tag := range sent.Tags {
		if !slices.Contains(saved.Tags, tag) {
			return nil, storeFailure()
		}
	}
	for _, f := range saved.Fields {
		if slices.Contains(p.removed, f.ID) {
			return nil, storeFailure()
		}
	}
	prefix := "op://" + saved.VaultID + "/" + saved.ID + "/"
	refs := make(map[string]string)
	if p.notes && sent.Notes != "" {
		refs[noteFieldID] = prefix + noteFieldID
	}
	for name, i := range p.written {
		want := sent.Fields[i]
		j, err := storeFieldIndex(saved, want.Title, want.ID)
		if err != nil || j < 0 || !refSafe(saved.Fields[j].ID) {
			return nil, storeFailure()
		}
		got := saved.Fields[j]
		// A provider-assigned ID must have the shape of a generated ID. Never
		// promote arbitrary diagnostic or field text to a reference by label.
		if got.ID != want.ID && !opID.MatchString(strings.TrimPrefix(got.ID, "TOTP_")) {
			return nil, storeFailure()
		}
		if want.FieldType == op.ItemFieldTypeTOTP {
			if got.Value != want.Value || got.FieldType != op.ItemFieldTypeTOTP || !hasNativeOTPPrefix(got.ID) || got.Details == nil {
				return nil, storeOTPFailure()
			}
			otp := got.Details.OTP()
			if otp == nil || otp.ErrorMessage != nil || otp.Code == nil || strings.TrimSpace(*otp.Code) == "" {
				return nil, storeOTPFailure()
			}
		} else if got.FieldType != want.FieldType || got.Value != want.Value {
			return nil, storeFailure()
		}
		refs[name] = prefix + got.ID
	}
	return refs, nil
}
