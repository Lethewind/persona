package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// LabCatalog binds Labs rules to the assistant's profile and its settings approval path.
type LabCatalog[P, C any] struct {
	read, saved func(context.Context) (P, bool)
	autoApprove func(context.Context, P) bool
	prepare     prepareLab[P, C]
	unread      error
}

type prepareLab[P, C any] func(LabChange[P]) (C, error)

// NewLabCatalog builds a Labs catalog using the profile reader, writer and approval setting.
func NewLabCatalog[P, C any](read, saved func(context.Context) (P, bool), autoApprove func(context.Context, P) bool, prepare prepareLab[P, C], unread error) LabCatalog[P, C] {
	return LabCatalog[P, C]{read: read, saved: saved, autoApprove: autoApprove, prepare: prepare, unread: unread}
}

// Lab exposes one experiment's settings entry and the operations that back it.
type Lab[P, C any] struct {
	spec         assistantwire.Setting
	title        func(i18n.Lang) string
	catalogValue func(P) string
	get          func(context.Context) (string, error)
	set          func(context.Context, json.RawMessage) (C, error)
}

// Bind returns the catalog entry adapted to the manager's setting type.
func BindLab[P, C, T any](lab Lab[P, C], bind func(assistantwire.Setting, func(i18n.Lang) string,
	func(P) string, func(context.Context) (string, error), func(context.Context, json.RawMessage) (C, error)) T) T {
	return bind(lab.spec, lab.title, lab.catalogValue, lab.get, lab.set)
}

// UI builds the settings entries for the shared Web Labs.
func (c LabCatalog[P, C]) UI(field func(*P) *assistantwire.UILabs) []Lab[P, C] {
	entries := make([]Lab[P, C], 0, len(uiLabFields))
	for _, lab := range uiLabFields {
		entries = append(entries, labEntry(c, "labs."+lab.id,
			func(v *P) *assistantwire.LabChoice { return lab.field(field(v)) },
			lab.effective, lab.effective(assistantwire.LabUnset), "true, false or null", nil, lab.menuIntent))
	}
	return entries
}

// Unlike a profile patch, an MCP set always supplies a value. A null
// restores the unset choice, including when the saved value is explicit off.
func (lab *uiLabField) menuIntent(before, next assistantwire.LabChoice) *MenuIntent {
	if lab != mainContextMenu {
		return nil
	}
	return new(menuPatchIntent(next, true, &before))
}

func (lab *uiLabField) effective(choice assistantwire.LabChoice) bool {
	if lab == mainContextMenu {
		return ResolveMenu(choice).Effective()
	}
	return choice == assistantwire.LabOn || lab.id == "sidebar_derived_click_popover" && choice == assistantwire.LabUnset
}

// Density builds the visual answers density entry, including its unset restore value.
func (c LabCatalog[P, C]) Density(field func(*P) *string) Lab[P, C] {
	return labEntry(c, "labs.visual_answers_density", field, VisualAnswersDensityMode, VisualAnswersDensityAuto,
		`"auto", "compact" or "text_only"`, validateDensityLab, nil)
}

// SettingJSON returns the JSON for an allowlisted setting's raw or effective value.
func SettingJSON(value any) json.RawMessage {
	raw, _ := json.Marshal(value)
	return raw
}

// Bool builds a Labs entry for a persisted optional boolean.
func (c LabCatalog[P, C]) Bool(id string, field func(*P) **bool, fallback bool) Lab[P, C] {
	key := "labs." + id
	input := "true or false"
	if ReversibleSettingAutoApproved(key) {
		input = "true, false or null"
	}
	return labEntry(c, key, field, func(v *bool) bool {
		if v == nil {
			return fallback
		}
		return *v
	}, fallback, input, nil, nil)
}

func validateDensityLab(raw json.RawMessage, density string) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || !ValidVisualAnswersDensity(density) {
		return errors.New("value must be auto, compact or text_only (an empty string restores the unset value)")
	}
	return nil
}

func labEntry[P, C, T any, V comparable](c LabCatalog[P, C], key string, field func(*P) *T, effective func(T) V, defaultValue V,
	input string, validate func(json.RawMessage, T) error, menu func(T, T) *MenuIntent) Lab[P, C] {
	reversible := ReversibleSettingAutoApproved(key)
	tier := 2
	if reversible {
		tier = 1
	}
	title := labSettingTitle(key)
	valueInfo := func(v V) string {
		return fmt.Sprintf("Current: %s. Default: %s. Tier: %d. Reversible: %t.",
			SettingJSON(v), SettingJSON(defaultValue), tier, reversible)
	}
	return Lab[P, C]{
		spec:         assistantwire.Setting{Key: key, Category: "labs", Title: title(i18n.Default), About: "Set with " + input, Actions: []string{"get", "set"}},
		catalogValue: func(v P) string { return valueInfo(effective(*field(&v))) },
		title:        title,
		get: func(ctx context.Context) (string, error) {
			v, ok := c.read(ctx)
			if !ok {
				return "", c.unread
			}
			return valueInfo(effective(*field(&v))), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (C, error) {
			var next T
			if err := json.Unmarshal(raw, &next); err != nil {
				var zero C
				return zero, fmt.Errorf("value must be %s", input)
			}
			if !reversible && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				var zero C
				return zero, fmt.Errorf("value must be %s", input)
			}
			if validate != nil {
				if err := validate(raw, next); err != nil {
					var zero C
					return zero, err
				}
			}
			v, ok := c.saved(ctx)
			if !ok {
				var zero C
				return zero, c.unread
			}
			before := *field(&v)
			change := newLabChange(key, fieldValue(field), v, next, func(v *P) { *field(v) = next },
				effective(before), effective(next), reversible, title)
			if menu != nil {
				change.menu = menu(before, next)
			}
			return c.prepare(change)
		},
	}
}

func fieldValue[P, T any](field func(*P) *T) func(P) json.RawMessage {
	return func(v P) json.RawMessage { return SettingJSON(*field(&v)) }
}

func labSettingTitle(key string) func(i18n.Lang) string {
	return func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool."+key)
	}
}

// Approval builds the opt-in setting, which always requires owner confirmation.
func (c LabCatalog[P, C]) Approval(field func(*P) **bool) Lab[P, C] {
	const key = AutoApproveReversibleSettingsKey
	title := labSettingTitle(key)
	return Lab[P, C]{
		spec:  assistantwire.Setting{Key: key, Title: title(i18n.Default), About: "Defaults to false. Every change requires explicit owner approval", Value: "true or false", Actions: []string{"get", "set"}},
		title: title,
		get: func(ctx context.Context) (string, error) {
			v, ok := c.read(ctx)
			if !ok {
				return "", c.unread
			}
			return fmt.Sprint(c.autoApprove(ctx, v)), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (C, error) {
			var next *bool
			if err := json.Unmarshal(raw, &next); err != nil || next == nil {
				var zero C
				return zero, errors.New("value must be true or false")
			}
			v, ok := c.saved(ctx)
			if !ok {
				var zero C
				return zero, c.unread
			}
			return c.prepare(newLabChange(key, fieldValue(field), v, next,
				func(v *P) { *field(v) = next }, c.autoApprove(ctx, v), *next, false, title))
		},
	}
}

func labValueLabel(l i18n.Lang, value any) string {
	switch value {
	case true:
		return i18n.T(l, "assistant-settings_tool.on")
	case false:
		return i18n.T(l, "assistant-settings_tool.off")
	case VisualAnswersDensityAuto, VisualAnswersDensityCompact, VisualAnswersDensityTextOnly:
		return i18n.T(l, "assistant-settings_tool.labs_density_"+fmt.Sprint(value))
	default:
		return fmt.Sprint(value)
	}
}

// LabChange holds the exact saved value and the effective values shown to the owner.
type LabChange[P any] struct {
	key                             string
	before, after                   json.RawMessage
	beforeEffective, afterEffective any
	reversible                      bool
	title                           func(i18n.Lang) string
	current                         func(P) json.RawMessage
	assign                          func(*P)
	menu                            *MenuIntent
}

func newLabChange[P any](key string, current func(P) json.RawMessage, profile P, next any, assign func(*P),
	beforeEffective, afterEffective any, reversible bool, title func(i18n.Lang) string) LabChange[P] {
	return LabChange[P]{key: key, before: current(profile), after: SettingJSON(next), current: current, assign: assign,
		beforeEffective: beforeEffective, afterEffective: afterEffective, reversible: reversible, title: title}
}

// Unchanged returns the tool result when the saved value already matches.
func (c LabChange[P]) Unchanged() (string, bool) {
	return c.key + " is unchanged", bytes.Equal(c.before, c.after)
}

// Applied reports the effective value after a successful save.
func (c LabChange[P]) Applied() string {
	return fmt.Sprintf("Saved %s = %s.", c.key, SettingJSON(c.afterEffective))
}

// Preview shows the effective before and after values.
func (c LabChange[P]) Preview() (string, string) {
	return string(SettingJSON(c.beforeEffective)), string(SettingJSON(c.afterEffective))
}

// Digest binds the confirmation to the original persisted value.
func (c LabChange[P]) Digest() string {
	return ProposalDigest(c.key, "set", string(c.before), string(c.after))
}

// CardText localizes the setting name and the before and after values.
func (c LabChange[P]) CardText(l i18n.Lang) string {
	return fmt.Sprintf("%s: %s → %s", c.title(l), labValueLabel(l, c.beforeEffective), labValueLabel(l, c.afterEffective))
}

// Check refuses a stale confirmation under the owner's settings lock.
func (c LabChange[P]) Check(profile P) error {
	if !bytes.Equal(c.current(profile), c.before) {
		return fmt.Errorf("%w: %s changed concurrently", approval.ErrStale, c.key)
	}
	return nil
}

// Apply binds the approved values without taking the profile lock while the
// card is pending. Only ordinary Labs rely on the caller for notification.
func (c LabChange[P]) Apply(update ApprovedUpdate[P], broadcast, changed func(context.Context)) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		if err := update(ctx, c.Assign, c.Check, c.menu); err != nil {
			return "", err
		}
		if c.menu == nil {
			broadcast(ctx)
			changed(ctx)
		}
		return c.Applied(), nil
	}
}

// Menu selects the conditional menu writer in place of the general assignment.
func (c LabChange[P]) Menu() *MenuIntent { return c.menu }

// Assign applies a non-menu choice inside the owner's settings transaction.
func (c LabChange[P]) Assign(profile *P) error {
	c.assign(profile)
	return nil
}

// Reversible provides the exact restore values and a fresh read for the audited path.
func (c LabChange[P]) Reversible() (before, after json.RawMessage, current func(P) json.RawMessage, allowed bool) {
	return c.before, c.after, c.current, c.reversible
}
