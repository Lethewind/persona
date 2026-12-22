package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type prefQuickOption struct {
	Rule collection.Rule
	Tag  string
	Icon string
}

var (
	globalDeviceLanguageOptions = []prefQuickOption{
		{Rule: collection.Like, Tag: "pc", Icon: wire.NavIconTv},
		{Rule: collection.Like, Tag: "steam deck", Icon: wire.NavIconCar},
		{Rule: collection.Like, Tag: "chinese", Icon: wire.NavIconDoc},
	}
	globalHardExcludePresets = []string{"horror", "forced pvp", "heavy grind", "gacha"}
	sceneQuickOptions        = []prefQuickOption{
		{Rule: collection.Like, Tag: "online co-op", Icon: wire.NavIconPerson},
		{Rule: collection.Like, Tag: "relaxed", Icon: wire.NavIconSofa},
		{Rule: collection.Like, Tag: "short session", Icon: wire.NavIconClock},
		{Rule: collection.Like, Tag: "budget friendly", Icon: wire.NavIconMoney},
	}
)

func encodeRuleActionPayload(rule collection.Rule, tag string) string {
	return string(rule) + "-" + hex.EncodeToString([]byte(tag))
}

func decodeRuleActionPayload(payload string) (collection.Rule, string, bool) {
	rawRule, hexTag, ok := strings.Cut(payload, "-")
	if !ok {
		return "", "", false
	}
	rule := collection.Rule(rawRule)
	switch rule {
	case collection.Like, collection.Avoid, collection.Exclude:
	default:
		return "", "", false
	}
	decoded, err := hex.DecodeString(hexTag)
	if err != nil || len(decoded) == 0 {
		return "", "", false
	}
	tag := string(decoded)
	if !utf8.ValidString(tag) || utf8.RuneCountInString(tag) > 48 {
		return "", "", false
	}
	return rule, tag, true
}

func hasPreferenceRule(prefs collection.Preferences, rule collection.Rule, tag string) bool {
	norm := strings.ToLower(strings.TrimSpace(tag))
	switch rule {
	case collection.Like:
		return slices.Contains(prefs.Likes, norm)
	case collection.Avoid:
		return slices.Contains(prefs.Avoid, norm)
	case collection.Exclude:
		return slices.Contains(prefs.HardExcludes, norm)
	default:
		return false
	}
}

func (a *app) collectionPreferencesPage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	meta := uiReqMetaFrom(ctx)
	ct := collectionTextFor(t)
	st.Collections = true
	st.CollectionView = colViewPrefs

	caller, _, err := d.collectionCaller(ctx, refresh)
	if err != nil {
		return &wire.View{
			Title: ct.prefsPageTitle,
			State: ext.EncodeState(st),
			Sections: []wire.Section{{
				Key:   "col-prefs-unavailable",
				Title: ct.prefsPageTitle,
				Icon:  wire.NavIconShield,
				Link:  &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}},
				Items: []wire.Component{emptyWithIcon(ct.toastUnavailable, wire.NavIconWarning)},
			}},
		}
	}

	profRef, err := collectionProfileTarget(caller)
	if err != nil {
		return a.collectionsListPage(ctx, d, t, st, false)
	}
	globalPrefs, _, _ := a.collectionStore().preferences(caller, profRef)

	var currentCol *collection.Collection
	if st.CollectionID != "" {
		if target, refErr := workspace.NewObjectRef(caller, "collection", workspace.ObjectID(st.CollectionID)); refErr == nil {
			if loaded, readErr := a.collectionStore().read(caller, target); readErr == nil {
				currentCol = &loaded
			}
		}
	}

	backAction := "back"
	if currentCol != nil {
		backAction = collectionBackToDetailAction
	}

	// LAYER 1: Global Preferences & Global Hard Exclusions (Main Pane)
	globalHeader := wire.Component{
		Type:     wire.ComponentHeader,
		Key:      "prefs-global-header",
		Title:    ct.prefsGlobalTitle,
		Subtitle: ct.prefsPageSubtitle,
		Badges: []wire.Badge{
			{Text: ct.prefsGlobalBadge, Color: wire.ColorAmber},
			{Text: ct.prefsHardGuardBadge, Tone: wire.ToneCaution},
		},
		Facts: []wire.Fact{
			{Icon: wire.NavIconShield, Label: ct.factHardExcludes, Value: strconv.Itoa(len(globalPrefs.HardExcludes))},
			{Icon: wire.NavIconHeart, Label: ct.prefsGlobalLikesTitle, Value: strconv.Itoa(len(globalPrefs.Likes))},
			{Icon: wire.NavIconMinus, Label: ct.prefsGlobalAvoidTitle, Value: strconv.Itoa(len(globalPrefs.Avoid))},
		},
	}

	guardRow := wire.Component{
		Type:      wire.ComponentRow,
		Key:       "prefs-hard-guard-banner",
		Title:     ct.prefsHardGuardTitle,
		Subtitle:  ct.prefsHardGuardDetail,
		Icon:      wire.NavIconShield,
		IconColor: wire.ColorAmber,
		Badge:     &wire.Badge{Text: ct.prefsHardGuardBadge, Tone: wire.ToneCaution},
	}

	globalOverviewSec := wire.Section{
		Key:       "prefs-global-overview",
		Title:     ct.prefsPageTitle,
		Icon:      wire.NavIconShield,
		IconColor: wire.ColorAmber,
		Link:      &wire.SectionLink{Title: t.back, Action: wire.Action{ID: backAction}},
		Items:     []wire.Component{globalHeader, guardRow},
	}

	// Devices & Language Quick Toggles
	deviceRows := make([]wire.Component, 0, len(globalDeviceLanguageOptions))
	for _, opt := range globalDeviceLanguageOptions {
		active := hasPreferenceRule(collection.Preferences(globalPrefs), opt.Rule, opt.Tag)
		row := wire.Component{
			Type:      wire.ComponentRow,
			Key:       "prefs-dev-" + encodeRuleActionPayload(opt.Rule, opt.Tag),
			Title:     ct.tagLabel(opt.Tag),
			Icon:      opt.Icon,
			IconColor: wire.ColorBlue,
			Action:    &wire.Action{ID: collectionGlobalTogglePrefix + encodeRuleActionPayload(opt.Rule, opt.Tag)},
		}
		if active {
			row.Badge = &wire.Badge{Text: ct.prefsEnabledBadge, Tone: wire.TonePositive}
		} else {
			row.Badge = &wire.Badge{Text: ct.prefsTapToEnable, Tone: wire.ToneNeutral}
		}
		deviceRows = append(deviceRows, row)
	}
	devicesSec := wire.Section{
		Key:       "prefs-global-devices",
		Title:     joinWithDot(ct.prefsDevicesTitle, ct.prefsLanguageTitle),
		Icon:      wire.NavIconSettings,
		IconColor: wire.ColorBlue,
		Columns:   2,
		Items:     deviceRows,
	}

	// Global Hard Excludes (Presets + Custom Active Rules, removal requires Confirm!)
	hardExcludeTags := slices.Clone(globalHardExcludePresets)
	for _, tag := range globalPrefs.HardExcludes {
		if !slices.Contains(hardExcludeTags, tag) {
			hardExcludeTags = append(hardExcludeTags, tag)
		}
	}
	hardRows := make([]wire.Component, 0, len(hardExcludeTags))
	for _, tag := range hardExcludeTags {
		active := slices.Contains(globalPrefs.HardExcludes, tag)
		payload := encodeRuleActionPayload(collection.Exclude, tag)
		act := &wire.Action{ID: collectionGlobalTogglePrefix + payload}
		if active {
			act.Confirm = fmt.Sprintf(ct.prefsRemoveHardConfirm, ct.tagLabel(tag))
		}
		row := wire.Component{
			Type:      wire.ComponentRow,
			Key:       "prefs-global-hard-" + payload,
			Title:     ct.tagLabel(tag),
			Icon:      wire.NavIconShield,
			IconColor: wire.ColorRed,
			Action:    act,
		}
		if active {
			row.Badge = &wire.Badge{Text: ct.prefsHardGuardBadge, Tone: wire.ToneDanger}
		} else {
			row.Badge = &wire.Badge{Text: ct.prefsTapToEnable, Tone: wire.ToneNeutral}
		}
		hardRows = append(hardRows, row)
	}
	hardSec := wire.Section{
		Key:       "prefs-global-hard-excludes",
		Title:     ct.prefsHardExcludesTitle,
		Icon:      wire.NavIconShield,
		IconColor: wire.ColorRed,
		Columns:   2,
		Footer:    ct.prefsHardGuardDetail,
		Items:     hardRows,
	}

	// Global Likes & Avoids + Add Custom Global Rule Form
	var softRows []wire.Component
	for _, tag := range globalPrefs.Likes {
		if tag == "pc" || tag == "steam deck" || tag == "chinese" {
			continue
		}
		payload := encodeRuleActionPayload(collection.Like, tag)
		softRows = append(softRows, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "prefs-global-like-" + payload,
			Title:     ct.tagLabel(tag),
			Subtitle:  ct.prefsRuleLike,
			Icon:      wire.NavIconHeart,
			IconColor: wire.ColorGreen,
			Badge:     &wire.Badge{Text: ct.prefsRemoveBtn, Tone: wire.TonePositive},
			Action:    &wire.Action{ID: collectionGlobalRemovePrefix + payload},
		})
	}
	for _, tag := range globalPrefs.Avoid {
		payload := encodeRuleActionPayload(collection.Avoid, tag)
		softRows = append(softRows, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "prefs-global-avoid-" + payload,
			Title:     ct.tagLabel(tag),
			Subtitle:  ct.prefsRuleAvoid,
			Icon:      wire.NavIconMinus,
			IconColor: wire.ColorAmber,
			Badge:     &wire.Badge{Text: ct.prefsRemoveBtn, Tone: wire.ToneCaution},
			Action:    &wire.Action{ID: collectionGlobalRemovePrefix + payload},
		})
	}
	if len(softRows) == 0 {
		softRows = append(softRows, wire.Component{
			Type:  wire.ComponentText,
			Key:   "prefs-global-soft-empty",
			Text:  ct.prefsEmptyRules,
			Style: "secondary",
		})
	}
	softRows = append(softRows,
		wire.Component{Type: wire.ComponentDivider, Key: "prefs-global-form-div"},
		wire.Component{
			Type:  wire.ComponentField,
			Key:   "prefs-global-rule-kind",
			Kind:  wire.FieldKindChoice,
			Label: ct.prefsRuleKindLabel,
			Name:  colFieldRuleKind,
			Value: string(collection.Like),
			Choices: []wire.Choice{
				{Value: string(collection.Like), Title: ct.prefsRuleLike},
				{Value: string(collection.Avoid), Title: ct.prefsRuleAvoid},
				{Value: string(collection.Exclude), Title: ct.prefsRuleHardExclude},
			},
		},
		wire.Component{
			Type:        wire.ComponentField,
			Key:         "prefs-global-rule-tag",
			Kind:        wire.FieldKindText,
			Label:       ct.prefsRuleTagLabel,
			Name:        colFieldRuleTag,
			Placeholder: ct.prefsRuleTagHint,
		},
		wire.Component{
			Type:   wire.ComponentButton,
			Key:    "prefs-global-rule-submit",
			Title:  ct.prefsAddRuleBtn,
			Action: &wire.Action{ID: collectionGlobalRuleAddAction, Submit: true},
		},
	)
	globalRulesSec := wire.Section{
		Key:       "prefs-global-rules",
		Title:     ct.prefsAddGlobalTitle,
		Icon:      wire.NavIconHeart,
		IconColor: wire.ColorGreen,
		Items:     softRows,
	}

	mainSections := []wire.Section{globalOverviewSec, devicesSec, hardSec, globalRulesSec}

	// LAYER 2 & LAYER 3 (Side Pane on Desktop, Distinct Sections on Mobile)
	var sideSections []wire.Section
	if currentCol != nil {
		sideSections = append(sideSections, buildScenePreferenceSections(ct, *currentCol, globalPrefs)...)
	} else {
		active, _, _ := a.loadCollections(caller)
		var listItems []wire.Component
		if len(active) == 0 {
			listItems = append(listItems, emptyWithIcon(ct.prefsSceneNoLists, wire.NavIconFolder))
		} else {
			for _, col := range active {
				icon, color := scenarioVisual(col.Scenario)
				sub := ct.prefsSceneSub
				if tags := ct.formatTags(col.Preferences.Likes, 3); tags != "" {
					sub = joinWithDot(ct.scenarioLabel(col.Scenario), tags)
				}
				listItems = append(listItems, wire.Component{
					Type:      wire.ComponentRow,
					Key:       "prefs-pick-col-" + string(col.ID),
					Title:     truncateRunes(col.Name, 80),
					Subtitle:  truncateRunes(sub, 160),
					Icon:      icon,
					IconColor: color,
					Badge:     &wire.Badge{Text: ct.prefsSceneBadge, Color: wire.ColorBlue},
					Action:    &wire.Action{ID: collectionOpenPrefsPrefix + string(col.ID)},
				})
			}
		}
		sideSections = append(sideSections, wire.Section{
			Key:       "prefs-scene-picker",
			Title:     ct.prefsSceneCollections,
			Icon:      wire.NavIconList,
			IconColor: wire.ColorBlue,
			Items:     listItems,
		})
	}

	// Layer 3 Explanation Card
	sideSections = append(sideSections, wire.Section{
		Key:       "prefs-session-layer",
		Title:     ct.prefsSessionTitle,
		Icon:      wire.NavIconInfo,
		IconColor: wire.ColorIndigo,
		Items: []wire.Component{{
			Type:  wire.ComponentText,
			Key:   "prefs-session-detail",
			Text:  ct.prefsSessionDetail,
			Style: "secondary",
		}},
	})

	useSplit := meta.prefersSplit()
	if useSplit {
		for i := range sideSections {
			sideSections[i].Pane = wire.PaneSide
		}
	}

	view := &wire.View{
		Title:    ct.prefsPageTitle,
		State:    ext.EncodeState(st),
		Sections: append(mainSections, sideSections...),
	}
	if useSplit {
		view.Layout = wire.LayoutSplit
	}
	return view
}

func buildScenePreferenceSections(ct collectionText, col collection.Collection, globalPrefs collection.GlobalPreferences) []wire.Section {
	sceneItems := []wire.Component{
		{
			Type:      wire.ComponentRow,
			Key:       "prefs-scene-scope-banner",
			Title:     ct.prefsSceneBannerTitle,
			Subtitle:  ct.prefsSceneSub,
			Icon:      wire.NavIconList,
			IconColor: wire.ColorBlue,
			Badge:     &wire.Badge{Text: ct.prefsSceneBadge, Color: wire.ColorBlue},
		},
	}

	// Quick scene rule toggles
	if !col.Archived {
		for _, opt := range sceneQuickOptions {
			active := hasPreferenceRule(collection.Preferences(col.Preferences), opt.Rule, opt.Tag)
			payload := encodeRuleActionPayload(opt.Rule, opt.Tag)
			row := wire.Component{
				Type:      wire.ComponentRow,
				Key:       "prefs-scene-quick-" + payload,
				Title:     ct.tagLabel(opt.Tag),
				Icon:      opt.Icon,
				IconColor: wire.ColorBlue,
				Action:    &wire.Action{ID: collectionSceneTogglePrefix + payload},
			}
			if active {
				row.Badge = &wire.Badge{Text: ct.prefsEnabledBadge, Tone: wire.TonePositive}
			} else {
				row.Badge = &wire.Badge{Text: ct.prefsTapToEnable, Tone: wire.ToneNeutral}
			}
			sceneItems = append(sceneItems, row)
		}
	}

	// Active scene rules (custom likes, avoids, scene hard excludes)
	quickTagSet := map[string]bool{"online co-op": true, "relaxed": true, "short session": true, "budget friendly": true}
	for _, tag := range col.Preferences.Likes {
		if quickTagSet[tag] {
			continue
		}
		payload := encodeRuleActionPayload(collection.Like, tag)
		row := wire.Component{
			Type:      wire.ComponentRow,
			Key:       "prefs-scene-like-" + payload,
			Title:     ct.tagLabel(tag),
			Subtitle:  joinWithDot(ct.prefsSceneBadge, ct.prefsRuleLike),
			Icon:      wire.NavIconHeart,
			IconColor: wire.ColorBlue,
			Badge:     &wire.Badge{Text: ct.prefsRemoveBtn, Color: wire.ColorBlue},
		}
		if !col.Archived {
			row.Action = &wire.Action{ID: collectionSceneRemovePrefix + payload}
		}
		sceneItems = append(sceneItems, row)
	}
	for _, tag := range col.Preferences.Avoid {
		payload := encodeRuleActionPayload(collection.Avoid, tag)
		row := wire.Component{
			Type:      wire.ComponentRow,
			Key:       "prefs-scene-avoid-" + payload,
			Title:     ct.tagLabel(tag),
			Subtitle:  joinWithDot(ct.prefsSceneBadge, ct.prefsRuleAvoid),
			Icon:      wire.NavIconMinus,
			IconColor: wire.ColorAmber,
			Badge:     &wire.Badge{Text: ct.prefsRemoveBtn, Tone: wire.ToneCaution},
		}
		if !col.Archived {
			row.Action = &wire.Action{ID: collectionSceneRemovePrefix + payload}
		}
		sceneItems = append(sceneItems, row)
	}
	for _, tag := range col.Preferences.HardExcludes {
		payload := encodeRuleActionPayload(collection.Exclude, tag)
		row := wire.Component{
			Type:      wire.ComponentRow,
			Key:       "prefs-scene-hard-" + payload,
			Title:     ct.tagLabel(tag),
			Subtitle:  joinWithDot(ct.prefsSceneBadge, ct.prefsRuleHardExclude),
			Icon:      wire.NavIconShield,
			IconColor: wire.ColorRed,
			Badge:     &wire.Badge{Text: ct.prefsRemoveBtn, Tone: wire.ToneDanger},
		}
		if !col.Archived {
			row.Action = &wire.Action{
				ID:      collectionSceneRemovePrefix + payload,
				Confirm: fmt.Sprintf(ct.prefsRemoveHardConfirm, ct.tagLabel(tag)),
			}
		}
		sceneItems = append(sceneItems, row)
	}

	if !col.Archived {
		sceneItems = append(sceneItems,
			wire.Component{Type: wire.ComponentDivider, Key: "prefs-scene-form-div"},
			wire.Component{
				Type:  wire.ComponentField,
				Key:   "prefs-scene-rule-kind",
				Kind:  wire.FieldKindChoice,
				Label: ct.prefsRuleKindLabel,
				Name:  colFieldSceneKind,
				Value: string(collection.Like),
				Choices: []wire.Choice{
					{Value: string(collection.Like), Title: ct.prefsRuleLike},
					{Value: string(collection.Avoid), Title: ct.prefsRuleAvoid},
					{Value: string(collection.Exclude), Title: ct.prefsRuleHardExclude},
				},
			},
			wire.Component{
				Type:        wire.ComponentField,
				Key:         "prefs-scene-rule-tag",
				Kind:        wire.FieldKindText,
				Label:       ct.prefsRuleTagLabel,
				Name:        colFieldSceneTag,
				Placeholder: ct.prefsRuleTagHint,
			},
			wire.Component{
				Type:   wire.ComponentButton,
				Key:    "prefs-scene-rule-submit",
				Title:  ct.prefsSceneAddTitle,
				Action: &wire.Action{ID: collectionSceneRuleAddAction, Submit: true},
			},
		)
	}

	// Resolved Effective Rules Preview
	resolved := collection.Resolve(globalPrefs, col.Preferences, collection.SessionConstraints{})
	var effectiveItems []wire.Component
	if len(resolved.HardExcludes) > 0 {
		for _, tag := range resolved.HardExcludes {
			origin := ct.prefsEffectiveScene
			badge := &wire.Badge{Text: ct.prefsSceneBadge, Color: wire.ColorBlue}
			if slices.Contains(globalPrefs.HardExcludes, tag) {
				origin = ct.prefsEffectiveGlobal
				badge = &wire.Badge{Text: ct.prefsGlobalBadge, Color: wire.ColorAmber}
			}
			effectiveItems = append(effectiveItems, wire.Component{
				Type:      wire.ComponentRow,
				Key:       "prefs-eff-hard-" + encodeRuleActionPayload(collection.Exclude, tag),
				Title:     ct.tagLabel(tag),
				Subtitle:  origin,
				Icon:      wire.NavIconShield,
				IconColor: wire.ColorRed,
				Badge:     badge,
			})
		}
	}
	if likes := ct.formatTags(resolved.Likes, 6); likes != "" {
		effectiveItems = append(effectiveItems, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "prefs-eff-likes",
			Title:     ct.prefsRuleLike,
			Subtitle:  likes,
			Value:     strconv.Itoa(len(resolved.Likes)),
			Icon:      wire.NavIconHeart,
			IconColor: wire.ColorGreen,
		})
	}
	if avoid := ct.formatTags(resolved.Avoid, 6); avoid != "" {
		effectiveItems = append(effectiveItems, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "prefs-eff-avoid",
			Title:     ct.prefsRuleAvoid,
			Subtitle:  avoid,
			Value:     strconv.Itoa(len(resolved.Avoid)),
			Icon:      wire.NavIconMinus,
			IconColor: wire.ColorAmber,
		})
	}
	if len(effectiveItems) == 0 {
		effectiveItems = append(effectiveItems, wire.Component{Type: wire.ComponentText, Text: ct.prefsEmptyRules, Style: "secondary"})
	}

	return []wire.Section{
		{
			Key:       "prefs-scene-rules",
			Title:     fmt.Sprintf(ct.prefsSceneTitleFmt, col.Name),
			Icon:      wire.NavIconList,
			IconColor: wire.ColorBlue,
			Items:     sceneItems,
		},
		{
			Key:       "prefs-effective-summary",
			Title:     ct.prefsEffectiveTitle,
			Icon:      wire.NavIconCheck,
			IconColor: wire.ColorGreen,
			Footer:    ct.prefsEffectiveSub,
			Items:     effectiveItems,
		},
	}
}

func (a *app) handleGlobalRuleForm(ctx context.Context, r *ext.UIRequest, t *text, ct collectionText, st *pageState) (*wire.ActionResult, bool, error) {
	rule := collection.Rule(strings.TrimSpace(r.Values[colFieldRuleKind]))
	tag := strings.ToLower(strings.TrimSpace(r.Values[colFieldRuleTag]))
	if tag == "" || utf8.RuneCountInString(tag) > 48 {
		return nil, true, invalid(ct.prefsTagRequired)
	}
	return a.applyGlobalRule(ctx, t, ct, st, collection.RuleChange{Rule: rule, Tag: tag})
}

func (a *app) handleSceneRuleForm(ctx context.Context, r *ext.UIRequest, t *text, ct collectionText, st *pageState) (*wire.ActionResult, bool, error) {
	rule := collection.Rule(strings.TrimSpace(r.Values[colFieldSceneKind]))
	tag := strings.ToLower(strings.TrimSpace(r.Values[colFieldSceneTag]))
	if tag == "" || utf8.RuneCountInString(tag) > 48 {
		return nil, true, invalid(ct.prefsTagRequired)
	}
	return a.mutateCollection(ctx, t, ct, st, []collection.Operation{{
		Kind:   collection.UpdatePreferences,
		Change: collection.RuleChange{Rule: rule, Tag: tag},
	}}, ct.toastRuleUpdated)
}

func (a *app) applyGlobalRule(ctx context.Context, t *text, ct collectionText, st *pageState, change collection.RuleChange) (*wire.ActionResult, bool, error) {
	caller, _, err := a.steamData.collectionCaller(ctx, true)
	if err != nil {
		return nil, true, &ext.Error{Code: "unavailable", Message: ct.toastUnavailable}
	}
	profRef, err := collectionProfileTarget(caller)
	if err != nil {
		return nil, true, &ext.Error{Code: "internal", Message: ct.toastUnavailable}
	}
	_, rev, err := a.collectionStore().preferences(caller, profRef)
	if err != nil {
		return nil, true, &ext.Error{Code: "unavailable", Message: ct.toastUnavailable}
	}
	edit := workspace.Edit[collection.RuleChange]{
		ExpectedRevision: rev,
		RequestID:        newCollectionReqID(a.clock().UTC()),
		Operation:        change,
	}
	if _, _, err := a.collectionStore().applyGlobal(caller, profRef, edit, collectionUserAuthority); err != nil {
		var conflict *workspace.ErrRevisionConflict
		if errors.As(err, &conflict) {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: ct.toastConflict}, true, nil
		}
		return nil, true, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: ct.toastRuleUpdated}, true, nil
}

func (a *app) handleCollectionPrefsPrefixAction(ctx context.Context, r *ext.UIRequest, t *text, ct collectionText, st *pageState) (*wire.ActionResult, bool, error) {
	action := r.Action

	if payload, ok := strings.CutPrefix(action, collectionGlobalTogglePrefix); ok {
		rule, tag, valid := decodeRuleActionPayload(payload)
		if !st.Collections || st.CollectionView != colViewPrefs || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		caller, _, err := a.steamData.collectionCaller(ctx, true)
		if err != nil {
			return nil, true, &ext.Error{Code: "unavailable", Message: ct.toastUnavailable}
		}
		profRef, err := collectionProfileTarget(caller)
		if err != nil {
			return nil, true, &ext.Error{Code: "internal", Message: ct.toastUnavailable}
		}
		prefs, _, _ := a.collectionStore().preferences(caller, profRef)
		remove := hasPreferenceRule(collection.Preferences(prefs), rule, tag)
		return a.applyGlobalRule(ctx, t, ct, st, collection.RuleChange{Rule: rule, Tag: tag, Remove: remove})
	}
	if payload, ok := strings.CutPrefix(action, collectionGlobalRemovePrefix); ok {
		rule, tag, valid := decodeRuleActionPayload(payload)
		if !st.Collections || st.CollectionView != colViewPrefs || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		return a.applyGlobalRule(ctx, t, ct, st, collection.RuleChange{Rule: rule, Tag: tag, Remove: true})
	}
	if payload, ok := strings.CutPrefix(action, collectionSceneTogglePrefix); ok {
		rule, tag, valid := decodeRuleActionPayload(payload)
		if !st.Collections || st.CollectionView != colViewPrefs || st.CollectionID == "" || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		_, _, _, col, _, _, err := a.loadCollectionAndPrefs(ctx, a.steamData, st.CollectionID, true)
		if err != nil {
			return nil, true, &ext.Error{Code: "unavailable", Message: ct.toastUnavailable}
		}
		remove := hasPreferenceRule(collection.Preferences(col.Preferences), rule, tag)
		return a.mutateCollection(ctx, t, ct, st, []collection.Operation{{
			Kind:   collection.UpdatePreferences,
			Change: collection.RuleChange{Rule: rule, Tag: tag, Remove: remove},
		}}, ct.toastRuleUpdated)
	}
	if payload, ok := strings.CutPrefix(action, collectionSceneRemovePrefix); ok {
		rule, tag, valid := decodeRuleActionPayload(payload)
		if !st.Collections || st.CollectionView != colViewPrefs || st.CollectionID == "" || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		return a.mutateCollection(ctx, t, ct, st, []collection.Operation{{
			Kind:   collection.UpdatePreferences,
			Change: collection.RuleChange{Rule: rule, Tag: tag, Remove: true},
		}}, ct.toastRuleUpdated)
	}

	return nil, false, nil
}
