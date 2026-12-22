package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/guide"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

var guideWikiKindOrder = []guide.Kind{
	guide.Mechanic,
	guide.Boss,
	guide.Item,
	guide.Character,
	guide.Quest,
	guide.General,
}

func indexVisibleEntries(entries []guide.Entry) map[string]guide.Entry {
	out := make(map[string]guide.Entry, len(entries))
	for _, entry := range entries {
		out[entry.ID] = entry
	}
	return out
}

func indexVisibleSources(sources []guide.Source) map[string]guide.Source {
	out := make(map[string]guide.Source, len(sources))
	for _, src := range sources {
		out[src.ID] = src
	}
	return out
}

func guideKindMeta(kind guide.Kind) (icon, color string) {
	switch kind {
	case guide.Boss:
		return wire.NavIconShield, "red"
	case guide.Mechanic:
		return wire.NavIconBolt, "blue"
	case guide.Item:
		return wire.NavIconTag, "green"
	case guide.Character:
		return wire.NavIconPerson, "indigo"
	case guide.Quest:
		return wire.NavIconStar, "amber"
	default:
		return wire.NavIconDoc, "gray"
	}
}

func guideKindTitle(gt guideUIText, kind string) string {
	if kind == "build" {
		return gt.wikiBuildKind
	}
	if label, ok := gt.wikiKinds[guide.Kind(kind)]; ok && label != "" {
		return label
	}
	return kind
}

func guideEntryRow(gt guideUIText, entry guide.Entry, favorites []string, patchState guidePatchBadgeKind, keyPrefix string) wire.Component {
	icon, color := guideKindMeta(entry.Kind)
	subParts := []string{guideKindTitle(gt, string(entry.Kind))}
	if entry.Summary != "" {
		subParts = append(subParts, entry.Summary)
	}
	row := wire.Component{
		Type:      wire.ComponentRow,
		Key:       keyPrefix + entry.ID,
		Title:     truncateRunes(entry.Title, 100),
		Subtitle:  truncateRunes(strings.Join(subParts, " · "), 180),
		Icon:      icon,
		IconColor: color,
		Action:    &wire.Action{ID: guideEntryOpenPrefix + entry.ID},
	}
	if badge := guideItemPatchBadge(gt, patchState, entry.VerifiedVersion); badge != nil {
		row.Badge = badge
	} else if slices.Contains(favorites, entry.ID) {
		row.Badge = &wire.Badge{Text: gt.wikiFavoritedBadge, Tone: wire.TonePositive}
	} else if entry.VerifiedVersion != "" {
		row.Value = entry.VerifiedVersion
	}
	return row
}

func (a *app) guideWikiSections(
	t *text,
	gt guideUIText,
	queries guideQueries,
	book guide.Guide,
	st pageState,
	entryPatchState map[string]guidePatchBadgeKind,
	_ bool,
) []wire.Section {
	viewData := queries.view
	entryMap := indexVisibleEntries(viewData.Entries)

	// Search & category filter form
	kindChoices := make([]wire.Choice, 0, 1+len(guideWikiKindOrder))
	kindChoices = append(kindChoices, wire.Choice{Value: "", Title: gt.wikiAllKinds})
	for _, k := range guideWikiKindOrder {
		kindChoices = append(kindChoices, wire.Choice{Value: string(k), Title: guideKindTitle(gt, string(k))})
	}
	searchItems := []wire.Component{
		{
			Type:        wire.ComponentField,
			Key:         "guide-wiki-query",
			Kind:        wire.FieldKindText,
			Name:        guideWikiQueryField,
			Label:       gt.wikiQueryLabel,
			Value:       st.GuideWikiQuery,
			Placeholder: gt.wikiQueryHint,
		},
		{
			Type:    wire.ComponentField,
			Key:     "guide-wiki-kind",
			Kind:    wire.FieldKindChoice,
			Name:    guideWikiKindField,
			Label:   gt.wikiKindLabel,
			Value:   st.GuideWikiKind,
			Choices: kindChoices,
		},
		{
			Type:   wire.ComponentButton,
			Key:    "guide-wiki-search-btn",
			Title:  gt.wikiSearchBtn,
			Action: &wire.Action{ID: guideWikiSearchAction, Submit: true},
		},
	}
	if st.GuideWikiQuery != "" || st.GuideWikiKind != "" {
		searchItems = append(searchItems, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "guide-wiki-clear-btn",
			Title:  gt.wikiClearBtn,
			Action: &wire.Action{ID: guideWikiClearAction},
		})
	}

	out := []wire.Section{{
		Key:   "guide-wiki-search",
		Title: gt.wikiSearchTitle,
		Icon:  wire.NavIconSearch,
		Items: searchItems,
	}}

	// Execute strictly spoiler-safe search via guide_queries.go
	offset := max(0, st.GuideWikiOffset)
	page := queries.Search(guide.Query{
		Keyword: st.GuideWikiQuery,
		Kind:    guide.Kind(st.GuideWikiKind),
		Offset:  offset,
		Limit:   guideWikiPageSize,
	})
	if page.Total > 0 && offset >= page.Total {
		offset = ((page.Total - 1) / guideWikiPageSize) * guideWikiPageSize
		page = queries.Search(guide.Query{
			Keyword: st.GuideWikiQuery,
			Kind:    guide.Kind(st.GuideWikiKind),
			Offset:  offset,
			Limit:   guideWikiPageSize,
		})
	}

	if page.Total == 0 {
		msg := gt.wikiEmpty
		if st.GuideWikiQuery != "" {
			msg = fmt.Sprintf(gt.wikiNoMatchesFmt, truncateRunes(st.GuideWikiQuery, 40))
		} else if st.GuideWikiKind != "" {
			msg = fmt.Sprintf(gt.wikiNoMatchesFmt, guideKindTitle(gt, st.GuideWikiKind))
		}
		out = append(out, wire.Section{
			Key:   "guide-wiki-empty",
			Title: gt.tabWiki,
			Icon:  wire.NavIconFile,
			Items: []wire.Component{emptyWithIcon(msg, wire.NavIconSearch)},
		})
		return out
	}

	resultItems := make([]wire.Component, 0, len(page.Items)+2)
	for _, hit := range page.Items {
		if entry, ok := entryMap[hit.ID]; ok {
			resultItems = append(resultItems, guideEntryRow(gt, entry, book.ReaderState.FavoriteIDs, entryPatchState[entry.ID], "wiki-hit-"))
			continue
		}
		icon, color := guideKindMeta(guide.Kind(hit.Kind))
		resultItems = append(resultItems, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "wiki-hit-" + hit.ID,
			Title:     truncateRunes(hit.Title, 100),
			Subtitle:  truncateRunes(hit.Summary, 160),
			Icon:      icon,
			IconColor: color,
			Action:    &wire.Action{ID: guideEntryOpenPrefix + hit.ID},
		})
	}
	if offset > 0 {
		resultItems = append(resultItems, button(t.previous, guideWikiPrevAction))
	}
	if offset+len(page.Items) < page.Total {
		resultItems = append(resultItems, button(t.next, guideWikiNextAction))
	}

	footer := fmt.Sprintf(gt.wikiResultsFmt, page.Total, offset+1, offset+len(page.Items))
	out = append(out, wire.Section{
		Key:     "guide-wiki-results",
		Title:   gt.tabWiki,
		Icon:    wire.NavIconFile,
		Footer:  footer,
		Columns: 2,
		Items:   resultItems,
	})
	return out
}

func (a *app) guideEntryDetailPage(
	ctx context.Context,
	d *steamData,
	t *text,
	gt guideUIText,
	queries guideQueries,
	book guide.Guide,
	st pageState,
) *wire.View {
	meta := uiReqMetaFrom(ctx)
	viewData := queries.view
	entry, err := queries.Entry(st.GuideEntryID)
	if err != nil {
		return &wire.View{
			Title: gt.tabWiki,
			State: ext.EncodeState(st),
			Sections: []wire.Section{{
				Key:   "guide-entry-missing",
				Link:  &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}},
				Items: []wire.Component{emptyWithIcon(gt.guideNotFound, wire.NavIconLock)},
			}},
		}
	}

	id := appIDText(viewData.AppID)
	entryPatchState := guideEntryPatchStates(queries, viewData)
	patchState := entryPatchState[entry.ID]
	isFav := slices.Contains(book.ReaderState.FavoriteIDs, entry.ID)
	stageTitle := stageTitleInView(viewData, entry.Stage)

	badges := []wire.Badge{
		{Text: guideKindTitle(gt, string(entry.Kind)), Color: "blue"},
		{Text: stageTitle, Tone: wire.ToneNeutral},
	}
	if isFav {
		badges = append(badges, wire.Badge{Text: gt.wikiFavoritedBadge, Tone: wire.TonePositive})
	}
	if badge := guideItemPatchBadge(gt, patchState, entry.VerifiedVersion); badge != nil {
		badges = append(badges, *badge)
	}

	var facts []wire.Fact
	if entry.VerifiedVersion != "" {
		facts = append(facts, wire.Fact{
			Icon:  wire.NavIconCheck,
			Label: gt.buildVersionLabel,
			Value: entry.VerifiedVersion,
		})
	}
	if len(entry.Aliases) > 0 {
		facts = append(facts, wire.Fact{
			Icon:  wire.NavIconTag,
			Label: gt.wikiAliasesLabel,
			Value: truncateRunes(strings.Join(entry.Aliases, " / "), 80),
		})
	}

	favLabel := gt.wikiFavoriteBtn
	if isFav {
		favLabel = gt.wikiUnfavoriteBtn
	}
	headerExtras := []wire.Component{
		workspaceRow(t, guideDiscussAction),
		{
			Type:   wire.ComponentButton,
			Key:    "guide-entry-fav-" + entry.ID,
			Title:  favLabel,
			Action: &wire.Action{ID: guideFavTogglePrefix + entry.ID},
		},
	}
	if patchState == guidePatchBadgePending {
		headerExtras = append(headerExtras, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "guide-entry-review-" + entry.ID,
			Title:  gt.patchMarkReviewedBtn,
			Action: &wire.Action{ID: guideReviewEntryPrefix + entry.ID},
		})
	}

	var mainSections []wire.Section
	if entry.Summary != "" {
		mainSections = append(mainSections, wire.Section{
			Key:       "guide-entry-summary",
			Title:     gt.wikiSummaryTitle,
			Icon:      wire.NavIconInfo,
			IconColor: "blue",
			Items: []wire.Component{{
				Type:  wire.ComponentText,
				Key:   "guide-entry-summary-text-" + entry.ID,
				Text:  entry.Summary,
				Style: "headline",
			}},
		})
	}

	if strings.TrimSpace(entry.Body) != "" {
		mainSections = append(mainSections, wire.Section{
			Key:   "guide-entry-body",
			Title: gt.wikiRulesTitle,
			Icon:  wire.NavIconDoc,
			Items: []wire.Component{safeStoreMarkdown("guide-entry-md-"+entry.ID, entry.Body)},
		})
	}

	// Related entries & builds via queries.Encounter (for Boss/Mechanic) or queries.Related
	var related []guide.Hit
	if entry.Kind == guide.Boss || entry.Kind == guide.Mechanic {
		if enc, encErr := queries.Encounter(entry.ID); encErr == nil {
			related = enc.Related
		}
	} else {
		related = queries.Related(entry.ID, guide.MaxPage)
	}

	if len(related) > 0 {
		relItems := make([]wire.Component, 0, len(related))
		for _, hit := range related {
			actionID := guideEntryOpenPrefix + hit.ID
			icon, color := guideKindMeta(guide.Kind(hit.Kind))
			if hit.Kind == "build" {
				actionID = guideBuildOpenPrefix + hit.ID
				icon, color = wire.NavIconExtension, "indigo"
			}
			relItems = append(relItems, wire.Component{
				Type:      wire.ComponentRow,
				Key:       "guide-rel-" + hit.ID,
				Title:     truncateRunes(hit.Title, 100),
				Subtitle:  truncateRunes(joinWithDot(guideKindTitle(gt, hit.Kind), hit.Summary), 160),
				Icon:      icon,
				IconColor: color,
				Action:    &wire.Action{ID: actionID},
			})
		}
		mainSections = append(mainSections, wire.Section{
			Key:     "guide-entry-related",
			Title:   gt.wikiRelatedTitle,
			Icon:    wire.NavIconBolt,
			Columns: 2,
			Items:   relItems,
		})
	}

	// Sources referenced by this entry (filtered strictly through queries.view.Sources)
	if len(entry.SourceRefs) > 0 {
		sourceMap := indexVisibleSources(viewData.Sources)
		var srcItems []wire.Component
		for _, sid := range entry.SourceRefs {
			if src, ok := sourceMap[sid]; ok {
				srcItems = append(srcItems, guideSourceComponents(gt, src, "entry-src-")...)
			}
		}
		if len(srcItems) > 0 {
			mainSections = append(mainSections, wire.Section{
				Key:   "guide-entry-sources",
				Title: gt.sourcesSectionTitle,
				Icon:  wire.NavIconLink,
				Items: srcItems,
			})
		}
	}

	// Attached personal notes + inline note composer for this entry
	entryNotes := notesForEntry(book.PersonalNotes, entry.ID)
	mainSections = append(mainSections, a.guideEntryNotesSection(gt, entry, entryNotes, st))

	sideFacts := []wire.Component{
		detailMetaRow("guide-entry-game-"+id, gt.workspaceTitle, a.resolveTopicGameTitle(t, viewData.AppID, viewData.GameName), wire.NavIconDoc),
		detailMetaRow("guide-entry-stage-"+entry.ID, gt.metaStage, stageTitle, wire.NavIconGauge),
		detailMetaRow("guide-entry-rev-"+entry.ID, gt.metaRevision, fmt.Sprintf("r%d", entry.Revision), wire.NavIconInfo),
	}
	sideSpec := gameDetailSideSpec{
		Key:      "guide-entry-side",
		Title:    gt.sideSummaryTitle,
		Icon:     wire.NavIconInfo,
		AppID:    viewData.AppID,
		CoverKey: "guide-entry-cover-" + id,
		CoverAlt: viewData.GameName,
		Facts:    sideFacts,
	}
	identity := gameDetailIdentity{
		AppID:        viewData.AppID,
		Title:        entry.Title,
		Subtitle:     joinWithDot(a.resolveTopicGameTitle(t, viewData.AppID, viewData.GameName), guideKindTitle(gt, string(entry.Kind))),
		Badges:       badges,
		Facts:        facts,
		BackTitle:    t.back,
		SectionKey:   "guide-entry-overview",
		SectionTitle: gt.tabWiki,
		SectionIcon:  wire.NavIconFile,
		HeaderKey:    "guide-entry-header-" + entry.ID,
		ExtraItems:   headerExtras,
	}

	if a.images != nil {
		a.images.prewarmArtwork([]uint32{viewData.AppID}, d.cache.disk.Generation())
	}
	return buildGameDetailView(t, meta, identity, mainSections, sideSpec, ext.EncodeState(st), nil)
}

func (a *app) guideBuildsAndTablesSections(
	gt guideUIText,
	queries guideQueries,
	meta uiReqMeta,
	entryPatchState map[string]guidePatchBadgeKind,
) []wire.Section {
	viewData := queries.view
	entryMap := indexVisibleEntries(viewData.Entries)
	var out []wire.Section

	// 1. Structured Build Cards
	if len(viewData.Builds) == 0 {
		out = append(out, wire.Section{
			Key:   "guide-builds-empty",
			Title: gt.buildsSectionTitle,
			Icon:  wire.NavIconExtension,
			Items: []wire.Component{emptyWithIcon(gt.buildsEmpty, wire.NavIconExtension)},
		})
	} else {
		for _, b := range viewData.Builds {
			out = append(out, buildCardSection(gt, viewData, b, entryMap, entryPatchState, true))
		}
	}

	// 2. Boss & Core Mechanic Encounters Quick Index (via queries.Encounter)
	var encounterRows []wire.Component
	for _, entry := range viewData.Entries {
		if entry.Kind != guide.Boss && entry.Kind != guide.Mechanic {
			continue
		}
		enc, err := queries.Encounter(entry.ID)
		if err != nil {
			continue
		}
		icon, color := guideKindMeta(entry.Kind)
		sub := joinWithDot(guideKindTitle(gt, string(entry.Kind)), stageTitleInView(viewData, entry.Stage))
		if entry.Summary != "" {
			sub = joinWithDot(sub, entry.Summary)
		}
		row := wire.Component{
			Type:      wire.ComponentRow,
			Key:       "guide-enc-" + entry.ID,
			Title:     truncateRunes(entry.Title, 100),
			Subtitle:  truncateRunes(sub, 180),
			Icon:      icon,
			IconColor: color,
			Action:    &wire.Action{ID: guideEntryOpenPrefix + entry.ID},
		}
		if badge := guideItemPatchBadge(gt, entryPatchState[entry.ID], entry.VerifiedVersion); badge != nil {
			row.Badge = badge
		} else if len(enc.Related) > 0 {
			row.Value = fmt.Sprintf(gt.encounterRelatedFmt, len(enc.Related))
		}
		encounterRows = append(encounterRows, row)
	}
	if len(encounterRows) > 0 {
		out = append(out, wire.Section{
			Key:     "guide-encounters",
			Title:   gt.encountersTitle,
			Icon:    wire.NavIconShield,
			Columns: 2,
			Items:   encounterRows,
		})
	}

	// 3. Structured Reference Comparison Tables (Desktop table vs Mobile/Compact card list)
	if len(viewData.Tables) == 0 {
		out = append(out, wire.Section{
			Key:   "guide-tables-empty",
			Title: gt.tablesSectionTitle,
			Icon:  wire.NavIconList,
			Items: []wire.Component{emptyWithIcon(gt.tablesEmpty, wire.NavIconList)},
		})
	} else {
		for _, tbl := range viewData.Tables {
			out = append(out, guideReferenceTableSection(gt, viewData, tbl, entryMap, meta))
		}
	}

	return out
}

func buildCardSection(
	gt guideUIText,
	viewData guide.View,
	b guide.Build,
	entryMap map[string]guide.Entry,
	entryPatchState map[string]guidePatchBadgeKind,
	compactLink bool,
) wire.Section {
	stageTitle := stageTitleInView(viewData, b.Stage)
	items := make([]wire.Component, 0, 10+len(b.EntryIDs))

	// Build summary header row with stage / patch / pending badge
	buildBadge := &wire.Badge{Text: stageTitle, Color: "blue"}
	for _, eid := range b.EntryIDs {
		if entryPatchState[eid] == guidePatchBadgePending {
			buildBadge = &wire.Badge{Text: gt.patchBadgePending, Tone: wire.ToneCaution}
			break
		}
	}
	metaSub := b.Idea
	if b.Version != "" {
		metaSub = joinWithDot(gt.buildVersionLabel+" "+b.Version, b.Idea)
	}
	headRow := wire.Component{
		Type:      wire.ComponentRow,
		Key:       "build-head-" + b.ID,
		Title:     gt.buildIdeaLabel,
		Subtitle:  truncateRunes(metaSub, 240),
		Icon:      wire.NavIconExtension,
		IconColor: "indigo",
		Badge:     buildBadge,
	}
	if compactLink {
		headRow.Action = &wire.Action{ID: guideBuildOpenPrefix + b.ID}
	}
	items = append(items, headRow)

	if len(b.Requirements) > 0 {
		items = append(items, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "build-req-" + b.ID,
			Title:     gt.buildRequiredLabel,
			Subtitle:  truncateRunes(strings.Join(b.Requirements, " · "), 220),
			Icon:      wire.NavIconCheck,
			IconColor: "green",
		})
	}
	if len(b.Alternatives) > 0 {
		items = append(items, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "build-alt-" + b.ID,
			Title:     gt.buildAlternatives,
			Subtitle:  truncateRunes(strings.Join(b.Alternatives, " · "), 220),
			Icon:      wire.NavIconBolt,
			IconColor: "blue",
		})
	}
	if b.Priority != "" {
		items = append(items, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "build-prio-" + b.ID,
			Title:     gt.buildPriorityLabel,
			Subtitle:  truncateRunes(b.Priority, 200),
			Icon:      wire.NavIconStar,
			IconColor: "amber",
		})
	}
	if b.Rotation != "" {
		items = append(items, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "build-rot-" + b.ID,
			Title:     gt.buildRotationLabel,
			Subtitle:  truncateRunes(b.Rotation, 240),
			Icon:      wire.NavIconClock,
			IconColor: "indigo",
		})
	}
	if len(b.Weaknesses) > 0 {
		items = append(items, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "build-weak-" + b.ID,
			Title:     gt.buildWeaknesses,
			Subtitle:  truncateRunes(strings.Join(b.Weaknesses, " · "), 220),
			Icon:      wire.NavIconWarning,
			IconColor: "amber",
		})
	}
	if b.AvoidWhen != "" {
		items = append(items, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "build-avoid-" + b.ID,
			Title:     gt.buildAvoidWhen,
			Subtitle:  truncateRunes(b.AvoidWhen, 220),
			Icon:      wire.NavIconLock,
			IconColor: "red",
		})
	}
	for _, eid := range b.EntryIDs {
		entry, ok := entryMap[eid]
		if !ok {
			continue
		}
		icon, color := guideKindMeta(entry.Kind)
		row := wire.Component{
			Type:      wire.ComponentRow,
			Key:       "build-link-" + b.ID + "-" + entry.ID,
			Title:     gt.buildLinkedEntries + " · " + truncateRunes(entry.Title, 80),
			Subtitle:  truncateRunes(entry.Summary, 140),
			Icon:      icon,
			IconColor: color,
			Action:    &wire.Action{ID: guideEntryOpenPrefix + entry.ID},
		}
		if badge := guideItemPatchBadge(gt, entryPatchState[entry.ID], entry.VerifiedVersion); badge != nil {
			row.Badge = badge
		}
		items = append(items, row)
	}

	footer := stageTitle
	if b.Version != "" {
		footer = joinWithDot(stageTitle, fmt.Sprintf(gt.wikiVerifiedFmt, b.Version))
	}
	return wire.Section{
		Key:     "guide-build-" + b.ID,
		Title:   truncateRunes(b.Name, 120),
		Icon:    wire.NavIconExtension,
		Columns: 2,
		Footer:  footer,
		Items:   items,
	}
}

func (a *app) guideBuildDetailPage(
	ctx context.Context,
	d *steamData,
	t *text,
	gt guideUIText,
	queries guideQueries,
	_ guide.Guide,
	st pageState,
) *wire.View {
	meta := uiReqMetaFrom(ctx)
	viewData := queries.view
	b, err := queries.Build(st.GuideBuildID)
	if err != nil {
		return &wire.View{
			Title: gt.buildDetailTitle,
			State: ext.EncodeState(st),
			Sections: []wire.Section{{
				Key:   "guide-build-missing",
				Link:  &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}},
				Items: []wire.Component{emptyWithIcon(gt.guideNotFound, wire.NavIconLock)},
			}},
		}
	}

	id := appIDText(viewData.AppID)
	entryMap := indexVisibleEntries(viewData.Entries)
	entryPatchState := guideEntryPatchStates(queries, viewData)
	stageTitle := stageTitleInView(viewData, b.Stage)

	badges := []wire.Badge{
		{Text: gt.wikiBuildKind, Color: "indigo"},
		{Text: stageTitle, Color: "blue"},
	}
	if b.Version != "" {
		badges = append(badges, wire.Badge{Text: fmt.Sprintf(gt.wikiVerifiedFmt, b.Version), Tone: wire.TonePositive})
	}

	card := buildCardSection(gt, viewData, b, entryMap, entryPatchState, false)
	sideSpec := gameDetailSideSpec{
		Key:      "guide-build-side",
		Title:    gt.sideSummaryTitle,
		Icon:     wire.NavIconInfo,
		AppID:    viewData.AppID,
		CoverKey: "guide-build-cover-" + id,
		CoverAlt: viewData.GameName,
		Facts: []wire.Component{
			detailMetaRow("guide-build-game-"+id, gt.workspaceTitle, a.resolveTopicGameTitle(t, viewData.AppID, viewData.GameName), wire.NavIconDoc),
			detailMetaRow("guide-build-stage-"+b.ID, gt.metaStage, stageTitle, wire.NavIconGauge),
		},
	}
	identity := gameDetailIdentity{
		AppID:        viewData.AppID,
		Title:        b.Name,
		Subtitle:     b.Idea,
		Badges:       badges,
		BackTitle:    t.back,
		SectionKey:   "guide-build-overview",
		SectionTitle: gt.buildDetailTitle,
		SectionIcon:  wire.NavIconExtension,
		HeaderKey:    "guide-build-header-" + b.ID,
	}

	if a.images != nil {
		a.images.prewarmArtwork([]uint32{viewData.AppID}, d.cache.disk.Generation())
	}
	return buildGameDetailView(t, meta, identity, []wire.Section{card}, sideSpec, ext.EncodeState(st), nil)
}

func guideReferenceTableSection(
	gt guideUIText,
	viewData guide.View,
	tbl guide.ReferenceTable,
	entryMap map[string]guide.Entry,
	meta uiReqMeta,
) wire.Section {
	compactCards := meta.isMobileNative() || meta.Size == wire.SizeCompact || len(tbl.Columns) > 5
	stageTitle := stageTitleInView(viewData, tbl.Stage)
	footer := joinWithDot(stageTitle, fmt.Sprintf(gt.tableCaptionFmt, len(tbl.Rows)))

	if compactCards {
		items := make([]wire.Component, 0, len(tbl.Rows))
		for _, row := range tbl.Rows {
			primary := ""
			if len(row.Cells) > 0 {
				primary = row.Cells[0]
			}
			val := ""
			startDetail := 1
			if len(row.Cells) >= 2 && len([]rune(row.Cells[1])) <= 28 {
				val = row.Cells[1]
				startDetail = 2
			}
			var details []string
			for c := startDetail; c < len(row.Cells) && c < len(tbl.Columns); c++ {
				cell := strings.TrimSpace(row.Cells[c])
				if cell == "" {
					continue
				}
				details = append(details, tbl.Columns[c]+": "+cell)
			}
			item := wire.Component{
				Type:      wire.ComponentRow,
				Key:       "tbl-" + tbl.ID + "-row-" + row.ID,
				Title:     truncateRunes(primary, 100),
				Subtitle:  truncateRunes(strings.Join(details, " · "), 220),
				Value:     truncateRunes(val, 40),
				Icon:      wire.NavIconList,
				IconColor: "blue",
			}
			if row.EntryRef != "" {
				if _, ok := entryMap[row.EntryRef]; ok {
					item.Action = &wire.Action{ID: guideEntryOpenPrefix + row.EntryRef}
					item.Icon = wire.NavIconFile
				}
			}
			items = append(items, item)
		}
		if meta.isMobileNative() || meta.Size == wire.SizeCompact {
			footer = joinWithDot(footer, gt.tableMobileHint)
		}
		return wire.Section{
			Key:    "guide-table-" + tbl.ID,
			Title:  truncateRunes(tbl.Title, 120),
			Icon:   wire.NavIconList,
			Footer: footer,
			Items:  items,
		}
	}

	// Desktop clean sortable ComponentTable (<= 5 columns, never wide-squished)
	colCount := min(len(tbl.Columns), maxWireTableCols)
	rowCount := min(len(tbl.Rows), maxWireTableRows)
	rawRows := make([][]string, 0, rowCount)
	var linkedRows []wire.Component
	for _, r := range tbl.Rows[:rowCount] {
		cells := make([]string, colCount)
		for c := range colCount {
			if c < len(r.Cells) {
				cells[c] = truncateRunes(r.Cells[c], 140)
			}
		}
		rawRows = append(rawRows, cells)
		if r.EntryRef != "" {
			if entry, ok := entryMap[r.EntryRef]; ok {
				linkedRows = append(linkedRows, wire.Component{
					Type:      wire.ComponentRow,
					Key:       "tbl-link-" + tbl.ID + "-" + r.ID,
					Title:     gt.tableLinkedJump + " · " + truncateRunes(entry.Title, 80),
					Subtitle:  truncateRunes(entry.Summary, 140),
					Icon:      wire.NavIconFile,
					IconColor: "blue",
					Action:    &wire.Action{ID: guideEntryOpenPrefix + entry.ID},
				})
			}
		}
	}
	cols := make([]wire.TableColumn, colCount)
	for c := range colCount {
		align := wire.TableAlignStart
		if c > 0 && columnLooksNumeric(rawRows, c) {
			align = wire.TableAlignEnd
		}
		cols[c] = wire.TableColumn{
			Title: truncateRunes(tbl.Columns[c], 48),
			Align: align,
		}
	}
	items := []wire.Component{{
		Type:     wire.ComponentTable,
		Key:      "guide-table-grid-" + tbl.ID,
		Columns:  cols,
		Rows:     rawRows,
		Caption:  fmt.Sprintf(gt.tableCaptionFmt, len(tbl.Rows)),
		Sortable: meta.supportsLocalVisible(),
	}}
	items = append(items, linkedRows...)
	return wire.Section{
		Key:    "guide-table-" + tbl.ID,
		Title:  truncateRunes(tbl.Title, 120),
		Icon:   wire.NavIconList,
		Footer: footer,
		Items:  items,
	}
}
