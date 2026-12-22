package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func isDateSpec(spec vault.FieldSpec) bool {
	return spec.Widget == vault.WidgetDate || spec.Key == "issue_date" || spec.Key == "expiry_date" || spec.Key == "birthday"
}

func templateDisplayName(id string, customTypes []vault.CustomType, l uiLang) string {
	for _, ct := range customTypes {
		if ct.ID == id {
			return ct.Name
		}
	}
	return l.templateName(id)
}

func templateDisplayIcon(id string, customTypes []vault.CustomType, l uiLang) string {
	for _, ct := range customTypes {
		if ct.ID == id {
			return customTypeNavIcon(ct.Icon)
		}
	}
	return l.templateIcon(id)
}

const (
	autoSelfSubjectID = "__auto_self__"
	unsetChoice       = "__unset__"
)

func newID(prefix string) string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return prefix + "_" + hex.EncodeToString(buf[:])
}

func parseTags(raw string) []string {
	raw = strings.NewReplacer("，", ",", "、", ",", ";", ",", "；", ",").Replace(raw)
	parts := strings.Split(raw, ",")
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func joinKeywords(alias string, tags []string) string {
	var parts []string
	if a := strings.TrimSpace(alias); a != "" {
		parts = append(parts, a)
	}
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag != "" && !slices.Contains(parts, tag) {
			parts = append(parts, tag)
		}
	}
	return strings.Join(parts, ", ")
}

func splitKeywords(raw string) (alias string, tags []string) {
	tokens := parseTags(raw)
	if len(tokens) == 0 {
		return "", nil
	}
	alias = tokens[0]
	if len(tokens) > 1 {
		tags = tokens[1:]
	}
	return alias, tags
}

func isMyCardEmpty(card vault.MyCard) bool {
	return card.Name == "" && card.Gender == "" && card.DisplayName == "" && card.Phone == "" && card.Email == ""
}

var uiCompoundSurnames = strings.Fields("欧阳 司马 上官 诸葛 司徒 司空 皇甫 慕容 宇文 长孙 夏侯 令狐 东方 独孤 南宫 万俟 闻人 赫连 澹台 公羊 宗政 濮阳 淳于 单于 太叔 申屠 公孙 仲孙 轩辕 钟离 尉迟 公冶 拓跋 百里 呼延 端木 西门 东郭 南门 羊舌 微生")

// deriveGreetingPreview previews the automatic public greeting derived from name + gender
// without ever exposing the full given name.
func deriveGreetingPreview(name, gender string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	initial, _ := utf8.DecodeRuneInString(name)
	if unicode.Is(unicode.Latin, initial) {
		if tokens := strings.Fields(name); len(tokens) > 1 {
			return tokens[0]
		}
		return string(initial) + "*"
	}
	if !unicode.Is(unicode.Han, initial) {
		return ""
	}
	runes := []rune(name)
	surname := string(initial)
	if len(runes) > 2 && slices.Contains(uiCompoundSurnames, string(runes[:2])) {
		surname = string(runes[:2])
	}
	switch gender {
	case "male":
		return surname + "先生"
	case "female":
		return surname + "女士"
	default:
		return surname + "*"
	}
}

func renderMyCardForm(request *ext.UIRequest, card vault.MyCard, st *pageState, l uiLang) (string, []wire.Section) {
	emptyCard := isMyCardEmpty(card)
	if !emptyCard && !isTrustedDevice(string(request.ViewerDeviceID)) {
		return l.t("我的名片", "My Card"), []wire.Section{{
			Key:  "mc-edit-blocked",
			Pane: wire.PaneMain,
			Link: &wire.SectionLink{Title: l.t("返回名片", "Back"), Action: wire.Action{ID: "back:mycard"}},
			Items: []wire.Component{{
				Type:     wire.ComponentHeader,
				Key:      "mc-edit-blocked-head",
				Title:    l.t("无法确认当前设备", "Device not verified"),
				Subtitle: l.t("编辑名片需要加载原文，请在已配对的设备上重新打开。", "Editing loads plaintext fields; reopen this page on a paired device."),
				Badges:   []wire.Badge{{Text: l.t("已保护原文", "Protected"), Tone: wire.ToneDanger}},
			}},
		}}
	}

	nameVal := card.Name
	genderVal := card.Gender
	displayVal := card.DisplayName
	phoneVal := card.Phone
	emailVal := card.Email
	if request != nil && request.Action == "save_mycard" {
		nameVal = strings.TrimSpace(request.Values["name"])
		genderVal = strings.TrimSpace(request.Values["gender"])
		displayVal = strings.TrimSpace(request.Values["display_name"])
		phoneVal = strings.TrimSpace(request.Values["phone"])
		emailVal = strings.TrimSpace(request.Values["email"])
	}
	if genderVal != "male" && genderVal != "female" {
		genderVal = unsetChoice
	}

	displayPlaceholder := l.t("留空自动显示「张先生」等称呼", "Leave blank for automatic greeting")
	if derived := deriveGreetingPreview(nameVal, genderVal); derived != "" {
		displayPlaceholder = l.t(fmt.Sprintf("留空自动显示「%s」", derived), fmt.Sprintf("Leave blank to show %q", derived))
	}

	var sections []wire.Section
	if st.Notice != "" {
		sections = append(sections, noticeSection(st.Notice, st.NoticeTone, l))
	}

	headerTitle := l.t("编辑我的名片", "Edit My Card")
	headerSub := l.t("姓名、手机号与邮箱会在新建收货地址、银行卡和证件时自动预填", "Name and phone auto-prefill new addresses, bank cards, and documents")
	if emptyCard {
		headerTitle = l.t("设置我的名片", "Set up My Card")
		headerSub = l.t("先填好基本资料，后续新建收货地址与银行卡时自动预填，无需重复输入", "Fill in your basics once to auto-prefill new addresses and cards")
	}

	footer := l.t("保存后默认按推荐密级本地加密保护。", "Encrypted locally with recommended privacy defaults.")
	if displayVal != "" {
		footer = l.t("对话默认称呼："+displayVal, "Default chat greeting: "+displayVal)
	} else if derived := deriveGreetingPreview(nameVal, genderVal); derived != "" {
		footer = l.t("对话默认称呼："+derived, "Default chat greeting: "+derived)
	}

	sec := wire.Section{
		Key:    "mc-form-sec",
		Pane:   wire.PaneMain,
		Footer: footer,
		Items: []wire.Component{
			{
				Type:     wire.ComponentHeader,
				Key:      "mc-form-head",
				Title:    headerTitle,
				Subtitle: headerSub,
			},
			{
				Type:        wire.ComponentField,
				Key:         "mc-f-name",
				Name:        "name",
				Label:       l.t("姓名", "Name"),
				Kind:        wire.FieldKindText,
				Value:       nameVal,
				Placeholder: l.t("例如：张三", "e.g. Alex Chen"),
			},
			{
				Type:  wire.ComponentField,
				Key:   "mc-f-gender",
				Name:  "gender",
				Label: l.t("性别", "Gender"),
				Kind:  wire.FieldKindChoice,
				Value: genderVal,
				Choices: []wire.Choice{
					{Value: unsetChoice, Title: l.genderLabel("")},
					{Value: "male", Title: l.genderLabel("male")},
					{Value: "female", Title: l.genderLabel("female")},
				},
			},
			{
				Type:        wire.ComponentField,
				Key:         "mc-f-display",
				Name:        "display_name",
				Label:       l.t("对外称呼（选填）", "Display Name (optional)"),
				Kind:        wire.FieldKindText,
				Value:       displayVal,
				Placeholder: displayPlaceholder,
			},
			{
				Type:        wire.ComponentField,
				Key:         "mc-f-phone",
				Name:        "phone",
				Label:       l.t("常用手机号", "Mobile Phone"),
				Kind:        wire.FieldKindText,
				Value:       phoneVal,
				Placeholder: l.t("例如：13812345678", "e.g. 13812345678"),
			},
			{
				Type:        wire.ComponentField,
				Key:         "mc-f-email",
				Name:        "email",
				Label:       l.t("常用邮箱", "Email"),
				Kind:        wire.FieldKindText,
				Value:       emailVal,
				Placeholder: l.t("例如：name@example.com", "e.g. name@example.com"),
			},
			{
				Type:   wire.ComponentButton,
				Key:    "mc-f-save",
				Title:  l.t("保存名片", "Save My Card"),
				Action: &wire.Action{ID: "save_mycard", Submit: true},
			},
		},
	}
	if !emptyCard {
		sec.Link = &wire.SectionLink{Title: l.t("取消", "Cancel"), Action: wire.Action{ID: "back:mycard"}}
	}
	sections = append(sections, sec)
	return l.t("我的名片", "My Card"), sections
}

func (app *vaultApp) handleSaveMyCard(svc *vault.Service, request *ext.UIRequest, st *pageState, l uiLang) string {
	gender := strings.TrimSpace(request.Values["gender"])
	if gender == unsetChoice {
		gender = ""
	}
	if gender != "" && gender != "male" && gender != "female" {
		st.Notice = l.t("性别选项无效。", "Invalid gender choice.")
		st.NoticeTone = wire.ToneCaution
		return ""
	}
	card := vault.MyCard{
		Name:        strings.TrimSpace(request.Values["name"]),
		Gender:      gender,
		DisplayName: strings.TrimSpace(request.Values["display_name"]),
		Phone:       strings.TrimSpace(request.Values["phone"]),
		Email:       strings.TrimSpace(request.Values["email"]),
	}
	if existing, err := svc.MyCard(); err == nil && isMyCardEmpty(existing) && isMyCardEmpty(card) {
		st.Notice = l.t("请至少填写一项名片信息。", "Please fill in at least one field.")
		st.NoticeTone = wire.ToneCaution
		return ""
	}
	newVer, err := svc.SaveMyCard(vault.ActorOwnerUI, st.Version, card)
	if err != nil {
		applyWriteError(err, st, l)
		return ""
	}
	st.Screen = screenMyCard
	st.ID = ""
	st.Reveal = false
	st.Version = newVer
	return l.t("名片已保存", "My Card saved")
}

func renderSubjectsView(owner vault.OwnerState, st *pageState, l uiLang) (string, []wire.Section) {
	var sections []wire.Section
	if st.Notice != "" {
		sections = append(sections, noticeSection(st.Notice, st.NoticeTone, l))
	}

	recCounts := map[string]int{}
	for _, r := range owner.Records {
		recCounts[r.SubjectID]++
	}

	var items []wire.Component
	for _, s := range owner.Subjects {
		icon := wire.NavIconPerson
		if s.Kind == vault.Organization {
			icon = wire.NavIconHome
		}
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "subj-" + s.ID,
			Icon:     icon,
			Title:    s.Title,
			Subtitle: l.subjectKindLabel(s.Kind),
			Value:    l.t(fmt.Sprintf("%d 条", recCounts[s.ID]), fmt.Sprintf("%d", recCounts[s.ID])),
			Action:   &wire.Action{ID: "nav:subject_edit:" + s.ID},
			Actions: []wire.RowAction{{
				Title: l.t("删除", "Delete"),
				Icon:  wire.NavIconTrash,
				Role:  wire.ButtonRoleDestructive,
				Swipe: true,
				Action: wire.Action{
					ID: "delete_subject:" + s.ID,
					Confirm: l.t(
						fmt.Sprintf("确定删除归属人「%s」？若仍有记录归属于它，需先移除相关记录。", s.Title),
						fmt.Sprintf("Delete subject %q? Records referencing it must be removed first.", s.Title),
					),
				},
			}},
		})
	}
	if len(items) == 0 {
		items = []wire.Component{{
			Type:   wire.ComponentEmpty,
			Key:    "subj-empty",
			Icon:   wire.NavIconPerson,
			Title:  l.t("还没有归属人", "No subjects yet"),
			Detail: l.t("添加家人或所在公司后，可在新建记录时选择资料归属。", "Add family members or organizations to assign records by owner."),
			Button: &wire.EmptyButton{Title: l.t("添加归属人", "Add subject"), Action: wire.Action{ID: "nav:subject_new"}},
		}}
	} else {
		items = append(items, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "subj-new-btn",
			Title:  l.t("添加归属人", "Add subject"),
			Action: &wire.Action{ID: "nav:subject_new"},
		})
	}

	sections = append(sections, wire.Section{
		Key:   "subjects-list",
		Pane:  wire.PaneMain,
		Title: l.t("归属人管理", "Subjects"),
		Icon:  wire.NavIconPerson,
		Link:  &wire.SectionLink{Title: l.t("返回设置", "Back"), Action: wire.Action{ID: "nav:security"}},
		Items: items,
	})
	return l.t("归属人管理", "Subjects"), sections
}

func renderSubjectForm(owner vault.OwnerState, st *pageState, l uiLang) (string, []wire.Section) {
	editing := st.ID != ""
	var existing vault.Subject
	if editing {
		var ok bool
		existing, ok = findSubject(owner.Subjects, st.ID)
		if !ok {
			st.ID = ""
			editing = false
		}
	}
	title := l.t("添加归属人", "New subject")
	if editing {
		title = l.t("编辑归属人", "Edit subject")
	}
	kindVal := string(vault.Person)
	if existing.Kind == vault.Organization {
		kindVal = string(vault.Organization)
	}

	var sections []wire.Section
	if st.Notice != "" {
		sections = append(sections, noticeSection(st.Notice, st.NoticeTone, l))
	}

	items := []wire.Component{
		{
			Type:        wire.ComponentField,
			Key:         "sf-title",
			Name:        "title",
			Label:       l.t("名称", "Name"),
			Kind:        wire.FieldKindText,
			Value:       existing.Title,
			Placeholder: l.t("例如：家人 / 所在公司", "e.g. Family / Company"),
		},
		{
			Type:  wire.ComponentField,
			Key:   "sf-kind",
			Name:  "kind",
			Label: l.t("类型", "Kind"),
			Kind:  wire.FieldKindChoice,
			Value: kindVal,
			Choices: []wire.Choice{
				{Value: string(vault.Person), Title: l.subjectKindLabel(vault.Person)},
				{Value: string(vault.Organization), Title: l.subjectKindLabel(vault.Organization)},
			},
		},
		{
			Type:   wire.ComponentButton,
			Key:    "sf-save",
			Title:  l.t("保存", "Save"),
			Action: &wire.Action{ID: "save_subject", Submit: true},
		},
	}
	if editing {
		items = append(items, wire.Component{
			Type:  wire.ComponentButton,
			Key:   "sf-delete",
			Title: l.t("删除归属人", "Delete subject"),
			Role:  wire.ButtonRoleDestructive,
			Action: &wire.Action{
				ID: "delete_subject:" + existing.ID,
				Confirm: l.t(
					fmt.Sprintf("确定删除归属人「%s」？若仍有记录归属于它，需先移除相关记录。", existing.Title),
					fmt.Sprintf("Delete subject %q? Remove any records under it first.", existing.Title),
				),
			},
		})
	}
	sections = append(sections, wire.Section{
		Key:   "subject-form-sec",
		Pane:  wire.PaneMain,
		Title: title,
		Link:  &wire.SectionLink{Title: l.t("取消", "Cancel"), Action: wire.Action{ID: "back:subjects"}},
		Items: items,
	})
	return title, sections
}

func renderRecordPicker(owner vault.OwnerState, st *pageState, l uiLang) (string, []wire.Section) {
	var sections []wire.Section
	if st.Notice != "" {
		sections = append(sections, noticeSection(st.Notice, st.NoticeTone, l))
	}

	makeRows := func(ids []string) []wire.Component {
		rows := make([]wire.Component, 0, len(ids))
		for _, id := range ids {
			rows = append(rows, wire.Component{
				Type:     wire.ComponentRow,
				Key:      "tmpl-" + id,
				Icon:     l.templateIcon(id),
				Title:    l.templatePickerName(id),
				Subtitle: l.templatePickerSubtitle(id),
				Action:   &wire.Action{ID: "pick_template:" + id},
			})
		}
		return rows
	}

	sections = append(sections,
		wire.Section{
			Key:   "picker-everyday",
			Pane:  wire.PaneMain,
			Title: l.t("常用填表", "Everyday Forms"),
			Link:  &wire.SectionLink{Title: l.t("取消", "Cancel"), Action: wire.Action{ID: "back:home"}},
			Items: makeRows([]string{"address", "invoice", "contact"}),
		},
		wire.Section{
			Key:   "picker-other",
			Pane:  wire.PaneMain,
			Title: l.t("证件、资产与亲友", "Documents, Finance & People"),
			Items: makeRows([]string{"document", "bank_card", "vehicle", "insurance", "membership", "utility_account", "key_contact", "emergency_health", "custom"}),
		},
	)
	if len(owner.CustomTypes) > 0 {
		ctRows := make([]wire.Component, 0, len(owner.CustomTypes))
		for _, ct := range owner.CustomTypes {
			sub := ct.Description
			if sub == "" {
				sub = l.t(fmt.Sprintf("%d 个自定义字段", len(ct.Fields)), fmt.Sprintf("%d custom fields", len(ct.Fields)))
			}
			ctRows = append(ctRows, wire.Component{
				Type:     wire.ComponentRow,
				Key:      "tmpl-" + ct.ID,
				Icon:     customTypeNavIcon(ct.Icon),
				Title:    ct.Name,
				Subtitle: sub,
				Action:   &wire.Action{ID: "pick_template:" + ct.ID},
			})
		}
		sections = append(sections, wire.Section{
			Key:   "picker-custom-types",
			Pane:  wire.PaneMain,
			Title: l.t("自定义类型", "Custom Types"),
			Items: ctRows,
		})
	}
	return l.t("添加资料", "Add record"), sections
}

func legacyCustomEntries(fields map[string]string) string {
	var lines []string
	if existing := strings.TrimSpace(fields["entries"]); existing != "" {
		lines = append(lines, existing)
	}
	for i := 1; i <= 3; i++ {
		lbl := strings.TrimSpace(fields[fmt.Sprintf("label_%d", i)])
		val := strings.TrimSpace(fields[fmt.Sprintf("value_%d", i)])
		if lbl != "" && val != "" {
			lines = append(lines, lbl+"："+val)
		} else if val != "" {
			lines = append(lines, fmt.Sprintf("项目%d：%s", i, val))
		}
	}
	return strings.Join(lines, "\n")
}

func renderRecordForm(svc *vault.Service, request *ext.UIRequest, owner vault.OwnerState, card vault.MyCard, st *pageState, l uiLang) (string, []wire.Section) {
	editing := st.ID != ""
	var existing vault.RecordInfo
	if editing {
		// Fail-closed: editing an existing record pre-fills plaintext values, which requires a trusted device.
		if !isTrustedDevice(string(request.ViewerDeviceID)) {
			return l.t("编辑记录", "Edit record"), []wire.Section{{
				Key:  "edit-blocked",
				Pane: wire.PaneMain,
				Link: &wire.SectionLink{Title: l.t("返回记录", "Back"), Action: wire.Action{ID: "back:record:" + st.ID}},
				Items: []wire.Component{{
					Type:     wire.ComponentHeader,
					Key:      "edit-blocked-head",
					Title:    l.t("无法确认当前设备", "Device not verified"),
					Subtitle: l.t("编辑记录需要加载原文，请在已配对的设备上重新打开。", "Editing loads plaintext fields; reopen this page on a paired device."),
					Badges:   []wire.Badge{{Text: l.t("已保护原文", "Protected"), Tone: wire.ToneDanger}},
				}},
			}}
		}
		revOwner, err := svc.InspectOwner(vault.ActorOwnerUI, vault.View{
			Channel:        vault.ChannelOwnerUI,
			Reveal:         true,
			ViewerDeviceID: string(request.ViewerDeviceID),
		})
		if err != nil {
			st.ID = ""
			editing = false
		} else if r, ok := findRecord(revOwner.Records, st.ID); ok {
			existing = r
			st.TemplateID = r.TemplateID
		} else {
			st.ID = ""
			editing = false
		}
	}

	// Step 1 on create: pick a template if none chosen yet.
	if !editing && st.TemplateID == "" {
		return renderRecordPicker(owner, st, l)
	}

	tmpl, ok := findTemplate(st.TemplateID, owner.CustomTypes)
	if !ok {
		st.TemplateID = ""
		return renderRecordPicker(owner, st, l)
	}

	tmplTitle := templateDisplayName(tmpl.ID, owner.CustomTypes, l)
	title := l.t("添加"+tmplTitle, "New "+tmplTitle)
	if editing {
		title = l.t("编辑", "Edit") + " · " + existing.Title
	}
	var sections []wire.Section
	if st.Notice != "" {
		sections = append(sections, noticeSection(st.Notice, st.NoticeTone, l))
	}

	fieldValues := make(map[string]string, len(existing.Fields))
	for _, f := range existing.Fields {
		fieldValues[f.Key] = f.PlainValue
	}

	titleVal := existing.Title
	keywordsVal := joinKeywords(existing.Alias, existing.Tags)
	pinnedVal := existing.Pinned
	subjectVal := existing.SubjectID
	if subjectVal == "" && len(owner.Subjects) > 0 {
		subjectVal = owner.Subjects[0].ID
		for _, s := range owner.Subjects {
			if s.ID == "subj_self" {
				subjectVal = s.ID
				break
			}
		}
	}

	isRetry := request != nil && request.Action == "save_record"
	if isRetry {
		titleVal = strings.TrimSpace(request.Values["title"])
		if rawKw, hasKw := request.Values["keywords"]; hasKw {
			keywordsVal = strings.TrimSpace(rawKw)
		} else {
			keywordsVal = joinKeywords(request.Values["alias"], parseTags(request.Values["tags"]))
		}
		pinnedVal = request.Values["pinned"] == "true"
		if s := strings.TrimSpace(request.Values["subject_id"]); s != "" {
			subjectVal = s
		}
		for _, spec := range tmpl.Fields {
			val := strings.TrimSpace(request.Values["f_"+spec.Key])
			if spec.Widget == vault.WidgetSelect && val == unsetChoice {
				val = ""
			}
			if isDateSpec(spec) && val != "" {
				if parsed, err := time.Parse(time.DateOnly, val); err != nil || parsed.Format(time.DateOnly) != val {
					val = ""
				}
			}
			fieldValues[spec.Key] = val
		}
	} else if !editing && isTrustedDevice(string(request.ViewerDeviceID)) {
		// Smart prefills from My Card on create (never overwriting existing or user-entered values).
		switch tmpl.ID {
		case "address":
			if fieldValues["recipient"] == "" && card.Name != "" {
				fieldValues["recipient"] = card.Name
			}
			if fieldValues["phone"] == "" && card.Phone != "" {
				fieldValues["phone"] = card.Phone
			}
		case "bank_card", "document":
			if fieldValues["holder_name"] == "" && card.Name != "" {
				fieldValues["holder_name"] = card.Name
			}
		case "insurance":
			if fieldValues["insured_person"] == "" && card.Name != "" {
				fieldValues["insured_person"] = card.Name
			}
		}
	}

	// Section 1: Core business fields FIRST, followed by optional auto-derived title.
	var coreItems []wire.Component
	if tmpl.ID == "custom" {
		entriesVal := fieldValues["entries"]
		if !isRetry && editing {
			entriesVal = legacyCustomEntries(fieldValues)
		}
		coreItems = append(coreItems,
			wire.Component{
				Type:        wire.ComponentField,
				Key:         "rf-f-category",
				Name:        "f_category",
				Label:       l.t("分类（选填）", "Category (optional)"),
				Kind:        wire.FieldKindText,
				Value:       fieldValues["category"],
				Placeholder: l.fieldPlaceholder("category"),
			},
			wire.Component{
				Type:        wire.ComponentField,
				Key:         "rf-f-entries",
				Name:        "f_entries",
				Label:       l.t("记录内容", "Entries"),
				Kind:        wire.FieldKindMultiline,
				Value:       entriesVal,
				Placeholder: l.fieldPlaceholder("entries"),
				Detail:      l.t("每行一条「字段名：内容」，不限行数。", "One \"Field: Value\" pair per line, any number of lines."),
			},
		)
	} else {
		for _, spec := range tmpl.Fields {
			if spec.Key == "gender" && !strings.HasPrefix(tmpl.ID, "ct_") {
				gv := fieldValues[spec.Key]
				if gv != "male" && gv != "female" {
					gv = unsetChoice
				}
				coreItems = append(coreItems, wire.Component{
					Type:  wire.ComponentField,
					Key:   "rf-f-gender",
					Name:  "f_gender",
					Label: l.fieldLabelFor(tmpl.ID, spec.Key, spec.Label),
					Kind:  wire.FieldKindChoice,
					Value: gv,
					Choices: []wire.Choice{
						{Value: unsetChoice, Title: l.genderLabel("")},
						{Value: "male", Title: l.genderLabel("male")},
						{Value: "female", Title: l.genderLabel("female")},
					},
				})
				continue
			}
			if spec.Widget == vault.WidgetSelect && len(spec.Options) > 0 {
				sv := fieldValues[spec.Key]
				if sv == "" || !slices.Contains(spec.Options, sv) {
					sv = unsetChoice
				}
				choices := make([]wire.Choice, 0, len(spec.Options)+1)
				choices = append(choices, wire.Choice{Value: unsetChoice, Title: l.t("未选择", "Not selected")})
				for _, opt := range spec.Options {
					choices = append(choices, wire.Choice{Value: opt, Title: opt})
				}
				coreItems = append(coreItems, wire.Component{
					Type:    wire.ComponentField,
					Key:     "rf-f-" + spec.Key,
					Name:    "f_" + spec.Key,
					Label:   l.fieldLabelFor(tmpl.ID, spec.Key, spec.Label),
					Kind:    wire.FieldKindChoice,
					Value:   sv,
					Choices: choices,
				})
				continue
			}
			kind := wire.FieldKindText
			placeholder := l.fieldPlaceholder(spec.Key)
			switch {
			case isDateSpec(spec):
				kind = wire.FieldKindDate
				placeholder = "YYYY-MM-DD"
			case spec.Widget == vault.WidgetTextarea:
				kind = wire.FieldKindMultiline
			case spec.Type == vault.Number:
				kind = wire.FieldKindText // keep leading zeros intact
			}
			if strings.HasPrefix(tmpl.ID, "ct_") && !isDateSpec(spec) {
				placeholder = ""
			}
			coreItems = append(coreItems, wire.Component{
				Type:        wire.ComponentField,
				Key:         "rf-f-" + spec.Key,
				Name:        "f_" + spec.Key,
				Label:       l.fieldLabelFor(tmpl.ID, spec.Key, spec.Label),
				Kind:        kind,
				Value:       fieldValues[spec.Key],
				Placeholder: placeholder,
				Detail:      l.fieldDetail(spec),
			})
		}
	}

	coreItems = append(coreItems, wire.Component{
		Type:        wire.ComponentField,
		Key:         "rf-title",
		Name:        "title",
		Label:       l.t("名称 / 简称（选填）", "Name / Label (optional)"),
		Kind:        wire.FieldKindText,
		Value:       titleVal,
		Placeholder: l.templateTitlePlaceholder(tmpl.ID),
	})

	sections = append(sections, wire.Section{
		Key:   "record-form-core",
		Pane:  wire.PaneMain,
		Title: tmplTitle,
		Icon:  templateDisplayIcon(tmpl.ID, owner.CustomTypes, l),
		Link:  &wire.SectionLink{Title: l.t("取消", "Cancel"), Action: wire.Action{ID: "back:record_cancel"}},
		Items: coreItems,
	})

	// Section 2: Bottom optional metadata (keywords, pin, subject only if >1 subjects).
	moreItems := []wire.Component{
		{
			Type:        wire.ComponentField,
			Key:         "rf-keywords",
			Name:        "keywords",
			Label:       l.t("快捷词（选填）", "Keywords (optional)"),
			Kind:        wire.FieldKindText,
			Value:       keywordsVal,
			Placeholder: l.t("例如：公司, 美团（逗号分隔，方便搜索）", "e.g. office, shipping (comma-separated)"),
		},
		{
			Type:  wire.ComponentField,
			Key:   "rf-pinned",
			Name:  "pinned",
			Label: l.t("置顶", "Pin"),
			Kind:  wire.FieldKindToggle,
			Value: strconv.FormatBool(pinnedVal),
		},
	}
	if len(owner.Subjects) > 1 {
		subjectChoices := make([]wire.Choice, 0, len(owner.Subjects))
		for _, s := range owner.Subjects {
			subjectChoices = append(subjectChoices, wire.Choice{Value: s.ID, Title: s.Title})
		}
		moreItems = append(moreItems, wire.Component{
			Type:    wire.ComponentField,
			Key:     "rf-subject",
			Name:    "subject_id",
			Label:   l.t("归属主体", "Subject"),
			Kind:    wire.FieldKindChoice,
			Value:   subjectVal,
			Choices: subjectChoices,
		})
	}
	save := wire.Component{
		Type:   wire.ComponentButton,
		Key:    "rf-save",
		Title:  l.t("保存", "Save"),
		Action: &wire.Action{ID: "save_record", Submit: true},
	}

	hasExpiryField := slices.ContainsFunc(tmpl.Fields, func(s vault.FieldSpec) bool { return s.ExpiryAlert })
	footer := l.t("默认按推荐密级保护，保存后可在详情页按字段调整。", "Protected with recommended sensitivity by default; adjust per field after saving.")
	switch {
	case tmpl.ID == "custom":
		footer = l.t("请勿存放密码、验证码、PIN、CVV 或门禁口令等凭据。默认按推荐密级保护，保存后可在详情页按字段调整。", "Do not store passwords, OTP, PIN, CVV, or door codes here. Protected with recommended sensitivity by default; adjust per field after saving.")
	case hasExpiryField:
		footer = l.t("日期请按 YYYY-MM-DD 填写；到期前 90 天自动提醒。默认按推荐密级保护，保存后可在详情页按字段调整。", "Use YYYY-MM-DD for dates (enables 90-day reminders). Protected with recommended sensitivity by default; adjust per field after saving.")
	}

	sections = append(sections, wire.Section{
		Key:   "record-form-more",
		Pane:  wire.PaneMain,
		Title: l.t("更多选项（选填）", "Optional"),
		Items: moreItems,
	}, wire.Section{Key: "record-form-save", Pane: wire.PaneMain, Items: []wire.Component{save}, Footer: footer})
	return title, sections
}

func (app *vaultApp) handleSaveSubject(svc *vault.Service, request *ext.UIRequest, st *pageState, l uiLang) string {
	title := strings.TrimSpace(request.Values["title"])
	if title == "" {
		st.Notice = l.t("请填写名称。", "Please enter a name.")
		st.NoticeTone = wire.ToneCaution
		return ""
	}
	kind := vault.SubjectKind(strings.TrimSpace(request.Values["kind"]))
	if kind != vault.Person && kind != vault.Organization {
		kind = vault.Person
	}
	id := st.ID
	if id == "" {
		id = newID("subj")
	}
	newVer, err := svc.Save(vault.ActorOwnerUI, st.Version, vault.Change{
		Subject: &vault.Subject{ID: id, Kind: kind, Title: title},
	})
	if err != nil {
		applyWriteError(err, st, l)
		return ""
	}
	st.Screen = screenSubjects
	st.ID = ""
	st.Version = newVer
	return l.t("归属人已保存", "Subject saved")
}

func (app *vaultApp) handleDeleteSubject(svc *vault.Service, st *pageState, id string, l uiLang) string {
	newVer, err := svc.Delete(vault.ActorOwnerUI, st.Version, vault.DeleteTarget{SubjectID: id})
	if err != nil {
		if errors.Is(err, vault.ErrInUse) {
			st.Notice = l.t("该归属人下仍有资料记录，请先删除或改绑相关记录后再删除。", "This subject still owns records. Remove or reassign them before deleting.")
			st.NoticeTone = wire.ToneCaution
		} else {
			applyWriteError(err, st, l)
		}
		return ""
	}
	st.Screen = screenSubjects
	st.ID = ""
	st.Version = newVer
	return l.t("归属人已删除", "Subject deleted")
}

func (app *vaultApp) handleSaveRecord(svc *vault.Service, request *ext.UIRequest, st *pageState, l uiLang) string {
	var owner vault.OwnerState
	ownerLoaded := false
	loadOwner := func() error {
		if ownerLoaded {
			return nil
		}
		var err error
		owner, err = svc.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
		if err == nil {
			ownerLoaded = true
		}
		return err
	}
	if strings.HasPrefix(st.TemplateID, "ct_") {
		if err := loadOwner(); err != nil {
			applyWriteError(err, st, l)
			return ""
		}
	}
	tmpl, ok := findTemplate(st.TemplateID, owner.CustomTypes)
	if !ok {
		st.Notice = l.t("记录类型无效，请重新选择。", "Invalid record type.")
		st.NoticeTone = wire.ToneDanger
		return ""
	}
	title := strings.TrimSpace(request.Values["title"])

	fields := make(map[string]string)
	if tmpl.ID == "custom" {
		if cat := strings.TrimSpace(request.Values["f_category"]); cat != "" {
			fields["category"] = cat
		}
		if entries := strings.TrimSpace(request.Values["f_entries"]); entries != "" {
			if err := validateCustomEntriesFormat(entries); err != nil {
				st.Notice = l.t(
					"记录内容请按「字段名：内容」格式每行填写一条（使用中文或英文冒号分隔）。",
					"Each line in Entries must use \"Field: Value\" format.",
				)
				st.NoticeTone = wire.ToneCaution
				return ""
			}
			fields["entries"] = entries
		} else {
			// Backward-compatible fallback if legacy label_i/value_i were submitted directly.
			for i := 1; i <= 3; i++ {
				lk := fmt.Sprintf("label_%d", i)
				vk := fmt.Sprintf("value_%d", i)
				if lv := strings.TrimSpace(request.Values["f_"+lk]); lv != "" {
					fields[lk] = lv
				}
				if vv := strings.TrimSpace(request.Values["f_"+vk]); vv != "" {
					fields[vk] = vv
				}
			}
		}
	} else {
		for _, spec := range tmpl.Fields {
			val := strings.TrimSpace(request.Values["f_"+spec.Key])
			if (spec.Key == "gender" || spec.Widget == vault.WidgetSelect) && val == unsetChoice {
				val = ""
			}
			if val == "" {
				continue
			}
			if isDateSpec(spec) {
				if parsed, err := time.Parse(time.DateOnly, val); err != nil || parsed.Format(time.DateOnly) != val {
					st.Notice = l.t(
						fmt.Sprintf("「%s」日期格式无效，请使用 YYYY-MM-DD（例如 2030-05-01）。", l.fieldLabelFor(tmpl.ID, spec.Key, spec.Label)),
						fmt.Sprintf("%s must use YYYY-MM-DD format (e.g. 2030-05-01).", l.fieldLabelFor(tmpl.ID, spec.Key, spec.Label)),
					)
					st.NoticeTone = wire.ToneCaution
					return ""
				}
			}
			fields[spec.Key] = val
		}
	}

	// Auto-fill city postal code on address save ONLY when postal_code is blank.
	if tmpl.ID == "address" && fields["postal_code"] == "" {
		if code := vault.LookupCityPostalCode(fields["province"], fields["city"]); code != "" {
			fields["postal_code"] = code
		}
	}

	if len(fields) == 0 {
		st.Notice = l.t("请至少填写一项有效内容。", "Please fill in at least one field.")
		st.NoticeTone = wire.ToneCaution
		return ""
	}

	version := st.Version
	subjectID := strings.TrimSpace(request.Values["subject_id"])
	if subjectID == "" || subjectID == autoSelfSubjectID {
		if err := loadOwner(); err != nil {
			applyWriteError(err, st, l)
			return ""
		}
		if len(owner.Subjects) > 0 {
			subjectID = owner.Subjects[0].ID
			for _, s := range owner.Subjects {
				if s.ID == "subj_self" {
					subjectID = s.ID
					break
				}
			}
		} else {
			subjectID = "subj_self"
			var err error
			version, err = svc.Save(vault.ActorOwnerUI, version, vault.Change{
				Subject: &vault.Subject{
					ID:    subjectID,
					Kind:  vault.Person,
					Title: l.t("本人", "Myself"),
				},
			})
			if err != nil {
				applyWriteError(err, st, l)
				return ""
			}
		}
	}

	var alias string
	var tags []string
	if rawKw, hasKw := request.Values["keywords"]; hasKw {
		alias, tags = splitKeywords(rawKw)
	} else {
		alias = strings.TrimSpace(request.Values["alias"])
		tags = parseTags(request.Values["tags"])
	}

	id := st.ID
	if id == "" {
		id = newID("rec")
	}
	rec := vault.Record{
		ID:         id,
		TemplateID: tmpl.ID,
		SubjectID:  subjectID,
		Title:      title,
		Alias:      alias,
		Tags:       tags,
		Pinned:     request.Values["pinned"] == "true",
		Fields:     fields,
	}
	newVer, err := svc.Save(vault.ActorOwnerUI, version, vault.Change{Record: &rec})
	if err != nil {
		applyWriteError(err, st, l)
		return ""
	}
	st.Screen = screenRecord
	st.ID = id
	st.TemplateID = ""
	st.Reveal = false
	st.Recipe = ""
	st.SelectedFields = nil
	st.Version = newVer
	return l.t("已保存", "Record saved")
}

func validateCustomEntriesFormat(text string) error {
	count := 0
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idx := strings.IndexAny(line, ":：")
		if idx < 0 {
			return vault.ErrInvalid
		}
		_, width := utf8.DecodeRuneInString(line[idx:])
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+width:])
		if k == "" || v == "" {
			return vault.ErrInvalid
		}
		count++
	}
	if count == 0 {
		return vault.ErrInvalid
	}
	return nil
}

func (app *vaultApp) handleDeleteRecord(svc *vault.Service, st *pageState, id string, l uiLang) string {
	newVer, err := svc.Delete(vault.ActorOwnerUI, st.Version, vault.DeleteTarget{RecordID: id})
	if err != nil {
		if errors.Is(err, vault.ErrInUse) {
			st.Notice = l.t("仍有旧版组合引用此记录，请先删除对应旧版组合后再删除记录。", "This record is still referenced by a legacy profile. Delete that legacy profile first.")
			st.NoticeTone = wire.ToneCaution
		} else {
			applyWriteError(err, st, l)
		}
		return ""
	}
	st.Screen = screenHome
	st.ID = ""
	st.Reveal = false
	st.Version = newVer
	return l.t("记录已删除", "Record deleted")
}

func (app *vaultApp) handleDeleteProfile(svc *vault.Service, st *pageState, id string, l uiLang) string {
	newVer, err := svc.Delete(vault.ActorOwnerUI, st.Version, vault.DeleteTarget{ProfileID: id})
	if err != nil {
		applyWriteError(err, st, l)
		return ""
	}
	st.Screen = screenHome
	st.ID = ""
	st.Reveal = false
	st.Version = newVer
	return l.t("旧版组合已删除", "Legacy profile deleted")
}

func applyWriteError(err error, st *pageState, l uiLang) {
	switch {
	case isConflictError(err):
		st.Notice = l.t(
			"资料库已被其他操作更新，为防止覆盖已拒绝本次保存。请刷新查看最新内容后再提交。",
			"The vault changed in another request. Save was rejected to prevent overwriting; review the latest data and retry.",
		)
		st.NoticeTone = wire.ToneCaution
	case errors.Is(err, vault.ErrForbidden):
		st.Notice = l.t(
			"该模板不允许保存密码、验证码、PIN、CVV 或门禁口令等凭据，请交由专业密码管理器保存。",
			"Passwords, OTP, PIN, CVV, and door codes are not allowed here; use a dedicated password manager.",
		)
		st.NoticeTone = wire.ToneDanger
	case errors.Is(err, vault.ErrInvalid):
		st.Notice = l.t("提交内容不完整或格式有误，请检查后重试。", "Invalid or incomplete input. Check the fields and try again.")
		st.NoticeTone = wire.ToneCaution
	default:
		st.Notice = l.t("保存失败，请稍后重试。", "Save failed. Please try again.")
		st.NoticeTone = wire.ToneDanger
	}
}

func findTemplate(id string, customTypes []vault.CustomType) (vault.Template, bool) {
	for _, ct := range customTypes {
		if ct.ID == id {
			return ct.Template(), true
		}
	}
	for _, t := range vault.BuiltinTemplates() {
		if t.ID == id {
			return t, true
		}
	}
	return vault.Template{}, false
}
