package main

import (
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func compactFormSections(sections []wire.Section) {
	for i := range sections {
		section := &sections[i]
		switch section.Key {
		case "mc-form-sec", "record-form-core", "subject-form-sec":
			section.Columns = 2
			for j := range section.Items {
				item := &section.Items[j]
				if item.Kind == wire.FieldKindMultiline {
					item.Span = wire.ComponentSpanFull
					continue
				}
				switch item.Name {
				case "", "display_name", "title", "f_detail", "f_entries", "f_company_address", "f_address", "f_note", "f_medical_notes", "f_allergies":
					item.Span = wire.ComponentSpanFull
				}
			}
		case "record-form-more", "sec-change", "sec-disable", "sens-record":
			section.Collapsible = wire.SectionFoldFlagTrue
			section.Collapsed = wire.SectionFoldFlagTrue
		}
	}
}

const clearSensitiveSeconds = 60

// A native copy action never submits a value to the extension. Only attach
// these actions to verified, non-cacheable views.
func copyAction(id, text string, level vault.Sensitivity, l uiLang) *wire.Action {
	if text == "" || utf8.RuneCountInString(text) > 4096 {
		return nil
	}
	copy := &wire.CopyAction{Text: text, Toast: l.t("已复制", "Copied")}
	if level == vault.L3 {
		copy.Sensitive = true
		copy.ClearAfterSeconds = new(clearSensitiveSeconds)
		copy.Toast = l.t("已复制（60 秒后自动清空剪贴板）", "Copied — clipboard clears in 60s")
	}
	return &wire.Action{ID: "copy:" + id, Copy: copy}
}

func addRowCopy(row *wire.Component, text string, level vault.Sensitivity, l uiLang) bool {
	if action := copyAction(row.Key, text, level, l); action != nil {
		row.Actions = []wire.RowAction{{Title: l.t("复制", "Copy"), Action: *action}}
		return true
	}
	return false
}

func nativeCopyEnabled(request *ext.UIRequest) bool {
	return request.UIVersion >= 18 && isTrustedDevice(string(request.ViewerDeviceID))
}

func revealButton(revealed bool, l uiLang) wire.Component {
	title, action := l.t("显示原文", "Reveal plaintext"), "reveal:on"
	if revealed {
		title, action = l.t("隐藏原文", "Hide plaintext"), "reveal:off"
	}
	return wire.Component{Type: wire.ComponentButton, Key: "toggle-reveal", Title: title, Action: &wire.Action{ID: action}}
}

func cardField(owner vault.OwnerState, card vault.MyCard, key string) (vault.FieldInfo, bool) {
	id := card.IdentityID
	if key == "phone" || key == "email" {
		id = card.ContactID
	}
	if record, ok := findRecord(owner.Records, id); ok {
		for _, f := range record.Fields {
			if f.Key == key {
				return f, true
			}
		}
	}
	return vault.FieldInfo{}, false
}
