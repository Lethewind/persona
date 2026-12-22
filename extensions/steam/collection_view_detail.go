package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (a *app) collectionDetailRouter(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	switch st.CollectionView {
	case colViewAdd:
		return a.collectionAddGamePage(ctx, d, t, st, refresh)
	case colViewItem:
		return a.collectionItemDetailPage(ctx, d, t, st, refresh)
	case colViewReject:
		return a.collectionRejectPage(ctx, d, t, st)
	case colViewTeam:
		return a.collectionTeamPage(ctx, d, t, st, refresh)
	default:
		return a.collectionDetailPage(ctx, d, t, st, refresh)
	}
}

func (a *app) loadCollectionAndPrefs(ctx context.Context, d *steamData, colID string, refresh bool) (workspace.Scope, string, workspace.ObjectRef, collection.Collection, collection.GlobalPreferences, workspace.Revision, error) {
	caller, account, err := d.collectionCaller(ctx, refresh)
	if err != nil {
		return workspace.Scope{}, "", workspace.ObjectRef{}, collection.Collection{}, collection.GlobalPreferences{}, 0, err
	}
	target, err := workspace.NewObjectRef(caller, "collection", workspace.ObjectID(colID))
	if err != nil {
		return caller, account, workspace.ObjectRef{}, collection.Collection{}, collection.GlobalPreferences{}, 0, err
	}
	col, err := a.collectionStore().read(caller, target)
	if err != nil {
		return caller, account, target, collection.Collection{}, collection.GlobalPreferences{}, 0, err
	}
	globalPrefs, prefRev, err := a.collectionStore().preferences(caller, target)
	if err != nil {
		return caller, account, target, col, collection.GlobalPreferences{}, 0, err
	}
	return caller, account, target, col, globalPrefs, prefRev, nil
}

func collectionPriceChanged(offer *collectionOffer, hist PriceHistory, updatedAt time.Time) (changed bool, prevUnits uint32, prevCurrency string) {
	if offer == nil || offer.Price == nil {
		return false, 0, ""
	}
	cur := offer.Price
	if !updatedAt.IsZero() && len(hist.Samples) > 0 {
		var baseline *PriceSample
		for i := range hist.Samples {
			s := &hist.Samples[i]
			if s.Currency != cur.Currency {
				continue
			}
			if !s.At.After(updatedAt) {
				baseline = s
			}
		}
		if baseline != nil && (baseline.Final != cur.Final || baseline.DiscountPercent != cur.DiscountPercent) {
			return true, baseline.Final, baseline.Currency
		}
	}
	if !hist.Latest.At.IsZero() && hist.Latest.Currency == cur.Currency &&
		(hist.Latest.Final != cur.Final || hist.Latest.DiscountPercent != cur.DiscountPercent) {
		return true, hist.Latest.Final, hist.Latest.Currency
	}
	return false, 0, ""
}

func formatOfferPrice(p *storePrice) string {
	if p == nil {
		return ""
	}
	if p.FinalFormatted != "" {
		return p.FinalFormatted
	}
	return formatCurrencyAmount(p.Currency, p.Final)
}

func inferReasonSource(ct collectionText, item collection.CandidateItem, eval candidateEvaluation) string {
	if item.Locked {
		return ct.sourcePlayerConfirmed
	}
	trimmed := strings.TrimSpace(item.Reason)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "ai:") || strings.HasPrefix(trimmed, "AI：") || strings.HasPrefix(lower, "[ai]") {
		return ct.sourceAISuggestion
	}
	if len(eval.Matches) > 0 && trimmed == "" {
		return ct.sourceRuleMatch
	}
	if trimmed != "" {
		return ct.sourcePlayerConfirmed
	}
	if len(eval.Matches) > 0 {
		return ct.sourceRuleMatch
	}
	return ct.sourceListRecord
}

func stripAISourcePrefix(reason string) string {
	trimmed := strings.TrimSpace(reason)
	for _, prefix := range []string{"AI:", "ai:", "AI：", "[AI]", "[ai]"} {
		if cut, ok := strings.CutPrefix(trimmed, prefix); ok {
			return strings.TrimSpace(cut)
		}
	}
	return trimmed
}

func (a *app) collectionDetailPage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	meta := uiReqMetaFrom(ctx)
	ct := collectionTextFor(t)
	st.Collections = true
	st.CollectionView = colViewDetail
	if st.CollectionState == "" || !validCollectionStateFilter(st.CollectionState) {
		st.CollectionState = colStateAll
	}

	_, account, _, col, globalPrefs, _, err := a.loadCollectionAndPrefs(ctx, d, st.CollectionID, refresh)
	if err != nil {
		return a.collectionsListPage(ctx, d, t, st, false)
	}

	counts := countCollectionStates(col.Items)
	snapshot, _ := d.collectionSnapshot(account, t.storeLanguage, col, globalPrefs, true)
	appIDs, evalByApp, histories := snapshot.ids, snapshot.byID, snapshot.histories

	var coverage *collectionCoverage
	var coverageErr error
	coopByApp := make(map[uint32]groupCandidate)
	if col.Scenario == collection.Coop && len(col.Members) > 0 && d.config.FriendsRadarEnabled && d.friendList != nil && validSteamID(account) {
		limit := max(1, min(len(appIDs), defaultToolLimit))
		coverage, coverageErr = d.collectionGroup(ctx, account, col, appIDs, listArgs{Limit: new(limit)}, t.storeLanguage, nil)
		if coverage != nil {
			for _, g := range coverage.Games {
				coopByApp[g.AppID] = g
			}
		}
	}

	if a.images != nil && len(appIDs) > 0 {
		a.images.prewarmArtwork(appIDs, d.cache.disk.Generation())
	}

	// Build Header Identity
	icon, color := scenarioVisual(col.Scenario)
	teamLabel := ct.soloLabel
	if col.Scenario == collection.Coop || col.Players > 1 {
		if len(col.Members) > 0 {
			teamLabel = fmt.Sprintf(ct.playersWithPeersFmt, col.Players, len(col.Members))
		} else {
			teamLabel = fmt.Sprintf(ct.playersCountFmt, col.Players)
		}
	}

	badges := []wire.Badge{{Text: ct.scenarioLabel(col.Scenario), Color: color}}
	if col.Archived {
		badges = append(badges, wire.Badge{Text: ct.archivedBadge, Tone: wire.ToneCaution})
	} else if len(globalPrefs.HardExcludes) > 0 {
		badges = append(badges, wire.Badge{Text: fmt.Sprintf(ct.libraryHardExclFmt, len(globalPrefs.HardExcludes)), Color: wire.ColorAmber})
	}

	facts := []wire.Fact{
		{Icon: wire.NavIconPerson, Label: ct.createPlayersLabel, Value: teamLabel},
		{Icon: wire.NavIconStar, Label: ct.stateShortlisted, Value: fmt.Sprintf(ct.shortlistCountFmt, counts.Shortlisted)},
		{Icon: wire.NavIconShield, Label: ct.factHardExcludes, Value: strconv.Itoa(len(globalPrefs.HardExcludes))},
	}
	if !col.UpdatedAt.IsZero() {
		facts = append(facts, wire.Fact{Icon: wire.NavIconClock, Label: ct.updatedLabel, Value: col.UpdatedAt.UTC().Format(time.DateOnly)})
	}

	headerSubtitle := joinWithDot(teamLabel, ct.formatTags(col.Preferences.Likes, 4))
	if avoid := ct.formatTags(col.Preferences.Avoid, 2); avoid != "" {
		headerSubtitle = joinWithDot(headerSubtitle, ct.prefsRuleAvoid+": "+avoid)
	}

	overviewItems := []wire.Component{
		{
			Type:     wire.ComponentHeader,
			Key:      "col-detail-header-" + string(col.ID),
			Title:    truncateRunes(col.Name, 120),
			Subtitle: truncateRunes(headerSubtitle, 240),
			Badges:   badges,
			Facts:    facts,
		},
		{
			Type: wire.ComponentStatGrid,
			Key:  "col-detail-stats",
			Stats: []wire.Stat{
				{Label: ct.stateCandidate, Value: strconv.Itoa(counts.Candidate)},
				{Label: ct.stateShortlisted, Value: strconv.Itoa(counts.Shortlisted)},
				{Label: ct.statePlayed, Value: strconv.Itoa(counts.Played)},
				{Label: ct.stateRejected, Value: strconv.Itoa(counts.Rejected)},
			},
		},
	}

	if col.Archived {
		overviewItems = append(overviewItems,
			wire.Component{
				Type:      wire.ComponentRow,
				Key:       "col-archived-banner",
				Title:     ct.archivedBadge,
				Subtitle:  ct.archivedNotice,
				Icon:      wire.NavIconLock,
				IconColor: wire.ColorAmber,
				Badge:     &wire.Badge{Text: ct.unarchiveBtn, Tone: wire.ToneCaution},
				Action:    &wire.Action{ID: collectionUnarchiveCurrent},
			},
		)
	}

	if len(globalPrefs.HardExcludes) > 0 {
		overviewItems = append(overviewItems, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "col-inherited-hard-excludes",
			Title:     ct.detailInheritedTitle,
			Subtitle:  truncateRunes(fmt.Sprintf(ct.detailInheritedSubFmt, ct.formatTags(globalPrefs.HardExcludes, 5)), 240),
			Icon:      wire.NavIconShield,
			IconColor: wire.ColorAmber,
			Badge:     &wire.Badge{Text: ct.detailInheritedBadge, Color: wire.ColorAmber},
			Action:    &wire.Action{ID: collectionPrefsFromDetail},
		})
	}

	// Group items by four states
	byState := map[collection.State][]collection.CandidateItem{
		collection.Shortlisted: nil,
		collection.Candidate:   nil,
		collection.Played:      nil,
		collection.Rejected:    nil,
	}
	for _, item := range col.Items {
		byState[item.State] = append(byState[item.State], item)
	}

	stateOrder := []struct {
		state collection.State
		key   string
		title string
		icon  string
		color string
	}{
		{collection.Shortlisted, colStateShortlisted, ct.stateShortlisted, wire.NavIconStar, wire.ColorGreen},
		{collection.Candidate, colStateCandidate, ct.stateCandidate, wire.NavIconList, wire.ColorBlue},
		{collection.Played, colStatePlayed, ct.statePlayed, wire.NavIconCheck, wire.ColorIndigo},
		{collection.Rejected, colStateRejected, ct.stateRejected, wire.NavIconMinus, wire.ColorRed},
	}

	buildStateSection := func(spec struct {
		state collection.State
		key   string
		title string
		icon  string
		color string
	}, visible *wire.BindableBoolean, bindings wire.ExprBindings) wire.Section {
		groupItems := byState[spec.state]
		sec := wire.Section{
			Key:       "col-group-" + spec.key,
			Title:     fmt.Sprintf("%s · %d", spec.title, len(groupItems)),
			Icon:      spec.icon,
			IconColor: spec.color,
			Visible:   visible,
		}
		if len(groupItems) == 0 {
			emptyComp := emptyWithIcon(ct.stateEmptyGroup, spec.icon)
			emptyComp.Key = "col-empty-" + spec.key
			sec.Items = []wire.Component{emptyComp}
			return sec
		}
		rows := make([]wire.Component, 0, len(groupItems))
		for _, item := range groupItems {
			ev := evalByApp[item.AppID]
			coop, hasCoop := coopByApp[item.AppID]
			rows = append(rows, collectionItemRow(t, ct, col, item, ev, histories[item.AppID], coverage, coop, hasCoop, bindings))
		}
		sec.Items = rows
		return sec
	}

	// Side Pane Sections (Actions + S19 Co-op Coverage + S17 Price Watch Summary)
	var sideSections []wire.Section
	useSplit := meta.prefersSplit()

	// Build v15 local filter vs server fallback
	var model *wire.DataModel
	var bindings wire.ExprBindings
	var mainStateSections []wire.Section

	stateChoices := []wire.Choice{
		{Value: colStateAll, Title: fmt.Sprintf("%s (%d)", ct.stateAll, counts.Total)},
		{Value: colStateCandidate, Title: fmt.Sprintf("%s (%d)", ct.stateCandidate, counts.Candidate)},
		{Value: colStateShortlisted, Title: fmt.Sprintf("%s (%d)", ct.stateShortlisted, counts.Shortlisted)},
		{Value: colStatePlayed, Title: fmt.Sprintf("%s (%d)", ct.statePlayed, counts.Played)},
		{Value: colStateRejected, Title: fmt.Sprintf("%s (%d)", ct.stateRejected, counts.Rejected)},
	}
	segmentedChoices := []wire.Choice{
		{Value: colStateAll, Title: truncateRunes(ct.stateAll, 12)},
		{Value: colStateCandidate, Title: truncateRunes(ct.stateCandidate, 12)},
		{Value: colStateShortlisted, Title: truncateRunes(ct.stateShortlisted, 12)},
		{Value: colStatePlayed, Title: truncateRunes(ct.statePlayed, 12)},
		{Value: colStateRejected, Title: truncateRunes(ct.stateRejected, 12)},
	}

	useLocalFilter := false
	if meta.supportsLocalVisible() {
		candidateModel := stringDataModel(map[string]string{colStateModelKey: st.CollectionState})
		candidateBindings := collectionStateValueBindings(candidateModel)
		var localSecs []wire.Section
		if counts.Total == 0 {
			emptyAll := emptyWithIcon(ct.stateEmptyAll, wire.NavIconFolder)
			emptyAll.Key = "col-empty-all"
			localSecs = append(localSecs, wire.Section{
				Key:     "col-group-all-empty",
				Title:   ct.stateAll,
				Icon:    wire.NavIconFolder,
				Visible: modelEqExpr(colStateModelKey, colStateAll),
				Items:   []wire.Component{emptyAll},
			})
		}
		for _, spec := range stateOrder {
			var vis *wire.BindableBoolean
			if len(byState[spec.state]) > 0 {
				vis = modelInExpr(colStateModelKey, colStateAll, spec.key)
			} else {
				vis = modelEqExpr(colStateModelKey, spec.key)
			}
			localSecs = append(localSecs, buildStateSection(spec, vis, candidateBindings))
		}
		if len(overviewItems)+countWireSectionItems(localSecs)+20 <= v15LocalMultiTabItemBudget {
			useLocalFilter = true
			model = candidateModel
			bindings = candidateBindings
			var pillOpts []wire.ControlBarOption
			for _, ch := range stateChoices {
				pillOpts = append(pillOpts, pillOption(ch.Title, ch.Value))
			}
			overviewItems = append(overviewItems, pillsControlBar("collection-state-bar", colStateModelKey, ct.stateFilterLabel, pillOpts))
			mainStateSections = localSecs
		}
	}

	if !useLocalFilter {
		overviewItems = append(overviewItems, wire.Component{
			Type:    wire.ComponentSegmented,
			Key:     "collection-state-bar",
			Name:    colStateModelKey,
			Value:   st.CollectionState,
			Choices: segmentedChoices,
			Action:  &wire.Action{ID: collectionStateFilterAction},
		})
		if st.CollectionState == colStateAll {
			if counts.Total == 0 {
				emptyAll := emptyWithIcon(ct.stateEmptyAll, wire.NavIconFolder)
				emptyAll.Key = "col-empty-all"
				mainStateSections = append(mainStateSections, wire.Section{
					Key:   "col-group-all-empty",
					Title: ct.stateAll,
					Icon:  wire.NavIconFolder,
					Items: []wire.Component{emptyAll},
				})
			} else {
				for _, spec := range stateOrder {
					if len(byState[spec.state]) == 0 {
						continue
					}
					mainStateSections = append(mainStateSections, buildStateSection(spec, nil, nil))
				}
			}
		} else {
			for _, spec := range stateOrder {
				if spec.key == st.CollectionState {
					mainStateSections = append(mainStateSections, buildStateSection(spec, nil, nil))
					break
				}
			}
		}
	}

	// Build Side Pane: Actions, S19 Co-op Coverage, S17 Price Watch Summary
	actionRows := make([]wire.Component, 0, 4)
	if !col.Archived {
		actionRows = append(actionRows, workspaceRow(t, collectionDiscussAction))
		actionRows = append(actionRows, detailActionRow(
			"col-side-add-game", ct.detailAddGameBtn, "", wire.NavIconPlus, wire.ColorBlue, collectionAddOpenAction,
		))
	}
	actionRows = append(actionRows, detailActionRow(
		"col-side-prefs", ct.detailEditPrefsBtn, ct.prefsSceneSub, wire.NavIconSettings, wire.ColorIndigo, collectionPrefsFromDetail,
	))
	if col.Scenario == collection.Coop && !col.Archived {
		actionRows = append(actionRows, detailActionRow(
			"col-side-team", ct.detailEditTeamBtn, teamLabel, wire.NavIconPerson, wire.ColorTeal, collectionTeamOpenAction,
		))
	}
	if !col.Archived {
		actionRows = append(actionRows, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "col-side-archive",
			Title:     ct.archiveBtn,
			Icon:      wire.NavIconFolder,
			IconColor: wire.ColorGray,
			Action:    &wire.Action{ID: collectionArchiveCurrentAction, Confirm: ct.archiveConfirm},
		})
	} else {
		actionRows = append(actionRows, detailActionRow(
			"col-side-unarchive", ct.unarchiveBtn, "", wire.NavIconRefresh, wire.ColorGreen, collectionUnarchiveCurrent,
		))
	}

	actionsSec := wire.Section{
		Key:   "collection-side-actions",
		Title: ct.detailActionsTitle,
		Icon:  wire.NavIconBolt,
		Link:  &wire.SectionLink{Title: t.refresh, Action: wire.Action{ID: "refresh", ValueBindings: bindings}},
		Items: actionRows,
	}
	sideSections = append(sideSections, actionsSec)

	var scenarioSections []wire.Section
	if col.Scenario == collection.Sale && !col.Archived {
		st.SaleCurrency = storeCurrency(d.collectionCountry(account))
		plan := collectionSale(col, evalByApp, histories, a.clock())
		scenarioSections = append(scenarioSections, collectionBudgetSection(t, st.SaleCurrency, col.Budget, plan))
	}
	if col.Scenario == collection.Backlog {
		scenarioSections = append(scenarioSections, a.collectionBacklogSection(d, t, ct, account, evalByApp))
	}

	if col.Scenario == collection.Coop {
		sideSections = append(sideSections, collectionCoopCoverageSection(d, ct, col, coverage, coverageErr))
	}
	if priceSec := collectionPriceSummarySection(ct, col, evalByApp, histories); priceSec != nil {
		sideSections = append(sideSections, *priceSec)
	}

	if useSplit {
		for i := range sideSections {
			sideSections[i].Pane = wire.PaneSide
		}
	}

	overviewSec := wire.Section{
		Key:       "collection-overview",
		Title:     ct.detailOverviewTitle,
		Icon:      icon,
		IconColor: color,
		Link:      &wire.SectionLink{Title: t.back, Action: wire.Action{ID: collectionBackToListAction}},
		Items:     overviewItems,
	}

	sections := make([]wire.Section, 0, 1+len(mainStateSections)+len(scenarioSections)+len(sideSections))
	sections = append(sections, overviewSec)
	sections = append(sections, mainStateSections...)
	sections = append(sections, scenarioSections...)
	sections = append(sections, sideSections...)

	view := &wire.View{
		Title:    truncateRunes(col.Name, 120),
		State:    ext.EncodeState(st),
		Sections: sections,
		Model:    model,
	}
	if useSplit {
		view.Layout = wire.LayoutSplit
	}
	return view
}

func (a *app) collectionBacklogSection(d *steamData, t *text, ct collectionText, account string, byID map[uint32]candidateEvaluation) wire.Section {
	sec := wire.Section{
		Key:       "col-backlog-plan",
		Title:     ct.backlogSectionTitle,
		Icon:      wire.NavIconClock,
		IconColor: wire.ColorAmber,
	}
	if !a.workspaceProfile(account) {
		sec.Items = []wire.Component{{
			Type:  wire.ComponentText,
			Key:   "col-backlog-unavailable",
			Text:  ct.backlogNoSteamHint,
			Style: "secondary",
		}}
		return sec
	}

	var items []wire.Component
	if owned := d.library.Peek(account, libraryTTL); owned != nil {
		if entries, err := d.backlog.List(account); err == nil {
			recent := reading[gameList]{Data: d.recent.Peek(account, recentTTL)}
			pool := newTonightPool(backlogGames(owned, recent, entries), entries)
			pool.games = slices.DeleteFunc(pool.games, func(g backlogGame) bool {
				item, found := byID[g.AppID]
				return !found || item.Excluded || item.State == collection.Played
			})
			picks, _, _, _ := pool.batchPicks(tonightBudget2h, tonightMoodBacklog, 0, &t.backlog)
			if len(picks) > 0 {
				items = append(items, wire.Component{
					Type:  wire.ComponentText,
					Key:   "col-backlog-tonight-heading",
					Text:  ct.backlogTonightHeading,
					Style: "headline",
				})
				for i, pick := range picks {
					row := tonightPickRow(t, pick, "col-backlog-pick", i+1)
					row.Action = &wire.Action{ID: collectionItemOpenPrefix + appIDText(pick.AppID)}
					items = append(items, row)
				}
			}
		}
	}

	if history, err := d.stores.playtime.RecapHistory(account); err == nil {
		if delta := collectionRecap(history, byID, a.clock(), t); delta != nil {
			sub := fmt.Sprintf(
				ct.backlogRecapDeltaFmt,
				delta.From.UTC().Format("01-02"),
				delta.To.UTC().Format("01-02"),
				delta.ComparedGames,
				t.playtime(delta.PlaytimeMinutes),
			)
			items = append(items, wire.Component{
				Type:      wire.ComponentRow,
				Key:       "col-backlog-recap-row",
				Title:     ct.backlogRecapHeading,
				Subtitle:  sub,
				Value:     "+" + t.playtime(delta.PlaytimeMinutes),
				Icon:      wire.NavIconGauge,
				IconColor: wire.ColorGreen,
				Action:    &wire.Action{ID: recapAction},
			})
		} else {
			items = append(items, wire.Component{
				Type:  wire.ComponentText,
				Key:   "col-backlog-recap-baseline",
				Text:  t.recap.noBaseline,
				Style: "secondary",
			})
		}
	}

	items = append(items,
		detailActionRow("col-backlog-open-tonight", ct.backlogOpenTonightBtn, "", wire.NavIconStar, wire.ColorAmber, tonightAction),
		detailActionRow("col-backlog-open-recap", ct.backlogOpenRecapBtn, "", wire.NavIconChart, wire.ColorBlue, recapAction),
	)
	sec.Items = items
	return sec
}

func collectionCoopCoverageSection(d *steamData, ct collectionText, col collection.Collection, cov *collectionCoverage, covErr error) wire.Section {
	sec := wire.Section{
		Key:       "collection-coop-coverage",
		Title:     ct.coopSectionTitle,
		Icon:      wire.NavIconPerson,
		IconColor: wire.ColorBlue,
	}
	if len(col.Members) == 0 {
		items := []wire.Component{{
			Type:  wire.ComponentText,
			Key:   "col-coop-no-members",
			Text:  fmt.Sprintf(ct.coopNoMembersHint, col.Players),
			Style: "secondary",
		}}
		if d.config.FriendsRadarEnabled && d.hasKey() && !col.Archived {
			items = append(items, wire.Component{
				Type:   wire.ComponentButton,
				Key:    "col-coop-link-friends",
				Title:  ct.coopLinkFriendsBtn,
				Action: &wire.Action{ID: collectionTeamOpenAction},
			})
		}
		sec.Items = items
		return sec
	}
	if !d.config.FriendsRadarEnabled || d.friendList == nil {
		sec.Items = []wire.Component{{
			Type:  wire.ComponentText,
			Key:   "col-coop-radar-off",
			Text:  ct.coopRadarOffHint,
			Style: "secondary",
		}}
		return sec
	}
	if covErr != nil || cov == nil {
		sec.Items = []wire.Component{{
			Type:  wire.ComponentText,
			Key:   "col-coop-unavailable",
			Text:  ct.coopRosterUnavailable,
			Style: "secondary",
		}}
		return sec
	}

	scopeDesc := formatCoopScopeSummary(ct, cov)
	covered := 1 + cov.IncludedFriends
	sec.Items = []wire.Component{
		{
			Type:  wire.ComponentText,
			Key:   "col-coop-scope-desc",
			Text:  scopeDesc,
			Style: "secondary",
		},
		{
			Type: wire.ComponentStatGrid,
			Key:  "col-coop-stats",
			Stats: []wire.Stat{
				{Label: ct.coopStatChecked, Value: fmt.Sprintf("%d/%d", covered, cov.Players)},
				{Label: ct.coopStatMatched, Value: strconv.Itoa(cov.Matched)},
				{Label: ct.coopStatPending, Value: strconv.Itoa(cov.Pending)},
				{Label: ct.coopStatRejected, Value: strconv.Itoa(cov.Rejected)},
			},
		},
	}
	return sec
}

func formatCoopScopeSummary(ct collectionText, cov *collectionCoverage) string {
	unlinked := max(0, cov.Players-1-cov.IncludedFriends-cov.SkippedFriends)
	switch {
	case cov.PrivateFriends > 0:
		return fmt.Sprintf(ct.coopScopePrivateFmt, cov.IncludedFriends, cov.SkippedFriends+unlinked, cov.PrivateFriends)
	case cov.SkippedFriends > 0:
		return fmt.Sprintf(ct.coopScopePartialFmt, cov.IncludedFriends, cov.SkippedFriends+unlinked)
	case cov.Truncated:
		return fmt.Sprintf(ct.coopScopeTruncatedFmt, cov.IncludedFriends)
	case unlinked > 0:
		return fmt.Sprintf(ct.coopScopeUnlinkedFmt, cov.IncludedFriends, unlinked)
	default:
		return fmt.Sprintf(ct.coopScopeFullFmt, cov.IncludedFriends, 1+cov.IncludedFriends, cov.Players)
	}
}

func collectionPriceSummarySection(ct collectionText, col collection.Collection, evalByApp map[uint32]candidateEvaluation, histories map[uint32]PriceHistory) *wire.Section {
	watched, met, changed, mismatch := 0, 0, 0, 0
	for _, item := range col.Items {
		ev, ok := evalByApp[item.AppID]
		if !ok || ev.Offer == nil {
			continue
		}
		if ev.Offer.Watched {
			watched++
		}
		if ev.Offer.TargetMet {
			met++
		}
		if ev.Offer.CurrencyMismatch {
			mismatch++
		}
		if isChanged, _, _ := collectionPriceChanged(ev.Offer, histories[item.AppID], item.UpdatedAt); isChanged {
			changed++
		}
	}
	if watched == 0 && met == 0 && changed == 0 && mismatch == 0 && col.Scenario != collection.Sale {
		return nil
	}

	items := []wire.Component{
		{
			Type: wire.ComponentStatGrid,
			Key:  "col-price-stats",
			Stats: []wire.Stat{
				{Label: ct.priceWatchedLabel, Value: strconv.Itoa(watched)},
				{Label: ct.priceTargetMetLabel, Value: strconv.Itoa(met)},
				{Label: ct.priceChangedBadge, Value: strconv.Itoa(changed)},
			},
		},
	}
	if mismatch > 0 {
		items = append(items, wire.Component{
			Type:  wire.ComponentText,
			Key:   "col-price-mismatch-note",
			Text:  ct.priceMismatchNote,
			Style: "secondary",
		})
	}
	items = append(items, detailActionRow(
		"col-price-open-wishlist", ct.priceOpenWishlistBtn, "", wire.NavIconTag, wire.ColorGreen, openWishlistAction,
	))

	return &wire.Section{
		Key:       "collection-side-prices",
		Title:     ct.priceSectionTitle,
		Icon:      wire.NavIconMoney,
		IconColor: wire.ColorGreen,
		Items:     items,
	}
}

func collectionItemRow(
	t *text,
	ct collectionText,
	col collection.Collection,
	item collection.CandidateItem,
	eval candidateEvaluation,
	hist PriceHistory,
	cov *collectionCoverage,
	coop groupCandidate,
	hasCoop bool,
	bindings wire.ExprBindings,
) wire.Component {
	id := appIDText(item.AppID)
	title := t.gameName(item.AppID, eval.Name)

	priceChanged, prevUnits, prevCurrency := collectionPriceChanged(eval.Offer, hist, item.UpdatedAt)
	fullOwnershipConfirmed := hasCoop && cov != nil &&
		coop.Ownership == confirmedEvidence &&
		!cov.Truncated &&
		cov.SkippedFriends == 0 &&
		cov.PrivateFriends == 0 &&
		1+cov.IncludedFriends == cov.Players

	var subParts []string

	// 1. Rejection reason (prominent on rejected items) or decision reason + source
	if item.State == collection.Rejected {
		if item.RejectionReason != "" {
			subParts = append(subParts, fmt.Sprintf("%s：%s", ct.detailRejectPrefix, truncateRunes(item.RejectionReason, 80)))
		}
	} else {
		sourceLabel := inferReasonSource(ct, item, eval)
		cleanReason := stripAISourcePrefix(item.Reason)
		if cleanReason != "" {
			subParts = append(subParts, fmt.Sprintf("[%s] %s", sourceLabel, truncateRunes(cleanReason, 80)))
		} else if len(eval.Matches) > 0 {
			subParts = append(subParts, fmt.Sprintf("[%s] %s: %s", sourceLabel, ct.detailMatchPrefix, ct.formatTags(eval.Matches, 3)))
		} else if item.Locked {
			subParts = append(subParts, "["+ct.sourcePlayerConfirmed+"]")
		}
	}

	// 2. Personal note preview
	if note := strings.Join(strings.Fields(item.UserNote), " "); note != "" {
		subParts = append(subParts, fmt.Sprintf("%s: %s", ct.detailNotePrefix, truncateRunes(note, 32)))
	}

	// 3. S19 Multi-friend Co-op Evidence (strictly honest!)
	if hasCoop && cov != nil {
		var ownText string
		switch {
		case fullOwnershipConfirmed:
			ownText = fmt.Sprintf(ct.coopOwnConfirmedFmt, coop.Owners, cov.Players)
		case coop.Ownership == rejectedEvidence:
			ownText = fmt.Sprintf(ct.coopOwnRejectedFmt, coop.Owners, cov.Players)
		default:
			unknownCount := max(1, cov.Players-coop.Owners)
			ownText = fmt.Sprintf(ct.coopOwnUnknownFmt, coop.Owners, cov.Players, unknownCount)
			if cov.PrivateFriends > 0 {
				ownText = joinWithDot(ownText, ct.coopOwnPrivateSuffix)
			}
		}

		var onlineText string
		switch coop.OnlineCoop {
		case confirmedEvidence:
			onlineText = ct.coopOnlineConfirmed
		case rejectedEvidence:
			onlineText = ct.coopOnlineRejected
		default:
			onlineText = ct.coopOnlineUnknown
		}

		var capText string
		switch coop.PlayerCapacity {
		case confirmedEvidence:
			capText = fmt.Sprintf(ct.coopCapConfirmedFmt, cov.Players)
		case rejectedEvidence:
			capText = ct.coopCapRejectedFmt
		default:
			capText = ct.coopCapUnknown
		}
		subParts = append(subParts, joinWithDot(ownText, onlineText, capText))
	}

	// 4. S17 Local Price & Watch projection
	var valueText string
	if eval.Offer != nil {
		offer := eval.Offer
		curPrice := formatOfferPrice(offer.Price)
		if curPrice != "" {
			if offer.Price.DiscountPercent > 0 {
				valueText = fmt.Sprintf("%s · -%d%%", curPrice, offer.Price.DiscountPercent)
			} else {
				valueText = curPrice
			}
		}
		var priceParts []string
		if priceChanged && curPrice != "" {
			if prevUnits > 0 && prevCurrency != "" {
				priceParts = append(priceParts, fmt.Sprintf("%s (%s→%s)", ct.priceChangedBadge, formatCurrencyAmount(prevCurrency, prevUnits), curPrice))
			} else {
				priceParts = append(priceParts, ct.priceChangedBadge)
			}
		} else if curPrice != "" && valueText == "" && (offer.Watched || offer.TargetUnits > 0 || col.Scenario == collection.Sale) {
			priceParts = append(priceParts, fmt.Sprintf(ct.priceCurrentFmt, curPrice))
		}
		if offer.TargetMet {
			priceParts = append(priceParts, ct.priceTargetMetLabel)
		} else if offer.CurrencyMismatch {
			priceParts = append(priceParts, ct.priceCurrencyMismatch)
		} else if offer.TargetUnits > 0 {
			priceParts = append(priceParts, fmt.Sprintf(ct.priceTargetLabelFmt, formatCurrencyAmount(offer.TargetCurrency, offer.TargetUnits)))
		}
		if offer.NewLow {
			priceParts = append(priceParts, ct.priceNewLowLabel)
		} else if offer.TiedLow {
			priceParts = append(priceParts, ct.priceTiedLowLabel)
		}
		if offer.Watched {
			priceParts = append(priceParts, ct.priceWatchedLabel)
		}
		if len(priceParts) > 0 {
			subParts = append(subParts, joinWithDot(priceParts...))
		}
	}

	// 5. Fallback value when no price shown
	if valueText == "" {
		if hasCoop && cov != nil {
			if fullOwnershipConfirmed {
				valueText = fmt.Sprintf("%d/%d", coop.Owners, cov.Players)
			} else {
				valueText = fmt.Sprintf("%d/%d · ?", coop.Owners, cov.Players)
			}
		} else if eval.PlaytimeMinutes > 0 {
			valueText = t.playtime(uint64(eval.PlaytimeMinutes))
		} else if eval.Rating > 0 {
			valueText = formatRatingStars(eval.Rating)
		}
	}

	// 6. Deterministic exclusion warning if active item hits a hard exclude rule
	if item.State != collection.Rejected && eval.Excluded {
		for _, w := range eval.Warnings {
			if strings.HasPrefix(w, "Excluded: ") {
				subParts = append(subParts, ct.detailRuleExcluded+": "+ct.tagLabel(strings.TrimPrefix(w, "Excluded: ")))
				break
			}
		}
	}

	// Primary Badge (strictly one Tone OR Color, never both!)
	var badge *wire.Badge
	switch item.State {
	case collection.Rejected:
		badge = &wire.Badge{Text: ct.stateRejected, Tone: wire.ToneDanger}
	case collection.Shortlisted:
		switch {
		case priceChanged:
			badge = &wire.Badge{Text: ct.priceChangedBadge, Tone: wire.ToneCaution}
		case eval.Offer != nil && eval.Offer.TargetMet:
			badge = &wire.Badge{Text: ct.priceTargetMetLabel, Tone: wire.TonePositive}
		default:
			badge = &wire.Badge{Text: ct.stateShortlisted, Tone: wire.TonePositive}
		}
	case collection.Played:
		badge = &wire.Badge{Text: ct.statePlayed, Color: wire.ColorBlue}
	default:
		switch {
		case eval.Excluded:
			badge = &wire.Badge{Text: ct.detailRuleExcluded, Tone: wire.ToneDanger}
		case priceChanged:
			badge = &wire.Badge{Text: ct.priceChangedBadge, Tone: wire.ToneCaution}
		case eval.Offer != nil && eval.Offer.TargetMet:
			badge = &wire.Badge{Text: ct.priceTargetMetLabel, Tone: wire.TonePositive}
		case fullOwnershipConfirmed && coop.OnlineCoop == confirmedEvidence && coop.PlayerCapacity == confirmedEvidence:
			badge = &wire.Badge{Text: ct.detailCoopReady, Tone: wire.TonePositive}
		case item.Locked:
			badge = &wire.Badge{Text: ct.detailLockedBadge, Color: wire.ColorIndigo}
		default:
			badge = &wire.Badge{Text: ct.stateCandidate, Tone: wire.ToneNeutral}
		}
	}

	row := wire.Component{
		Type:      wire.ComponentRow,
		Key:       "col-item-row-" + id,
		Title:     truncateRunes(title, 120),
		Subtitle:  truncateRunes(joinWithDot(subParts...), 240),
		Value:     truncateRunes(valueText, 60),
		Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(item.AppID), Aspect: wire.ThumbnailAspectWide},
		Badge:     badge,
		Action:    &wire.Action{ID: collectionItemOpenPrefix + id, ValueBindings: bindings},
	}

	if !col.Archived {
		switch item.State {
		case collection.Candidate:
			row.Actions = []wire.RowAction{
				{Title: ct.actionShortlist, Icon: wire.NavIconStar, Swipe: true, Action: wire.Action{ID: collectionMoveShortlistPrefix + id, ValueBindings: bindings}},
				{Title: ct.actionPlayed, Icon: wire.NavIconCheck, Action: wire.Action{ID: collectionMovePlayedPrefix + id, ValueBindings: bindings}},
				{Title: ct.actionReject, Icon: wire.NavIconMinus, Action: wire.Action{ID: collectionRejectOpenPrefix + id, ValueBindings: bindings}},
				{Title: ct.actionInspect, Icon: wire.NavIconEdit, Action: wire.Action{ID: collectionItemOpenPrefix + id, ValueBindings: bindings}},
			}
		case collection.Shortlisted:
			row.Actions = []wire.RowAction{
				{Title: ct.actionPlayed, Icon: wire.NavIconCheck, Swipe: true, Action: wire.Action{ID: collectionMovePlayedPrefix + id, ValueBindings: bindings}},
				{Title: ct.actionBackCandidate, Icon: wire.NavIconList, Action: wire.Action{ID: collectionMoveCandidatePrefix + id, ValueBindings: bindings}},
				{Title: ct.actionReject, Icon: wire.NavIconMinus, Action: wire.Action{ID: collectionRejectOpenPrefix + id, ValueBindings: bindings}},
				{Title: ct.actionInspect, Icon: wire.NavIconEdit, Action: wire.Action{ID: collectionItemOpenPrefix + id, ValueBindings: bindings}},
			}
		case collection.Played:
			row.Actions = []wire.RowAction{
				{Title: ct.actionShortlist, Icon: wire.NavIconStar, Action: wire.Action{ID: collectionMoveShortlistPrefix + id, ValueBindings: bindings}},
				{Title: ct.actionBackCandidate, Icon: wire.NavIconList, Action: wire.Action{ID: collectionMoveCandidatePrefix + id, ValueBindings: bindings}},
				{Title: ct.actionReject, Icon: wire.NavIconMinus, Action: wire.Action{ID: collectionRejectOpenPrefix + id, ValueBindings: bindings}},
				{Title: ct.actionInspect, Icon: wire.NavIconEdit, Action: wire.Action{ID: collectionItemOpenPrefix + id, ValueBindings: bindings}},
			}
		case collection.Rejected:
			row.Actions = []wire.RowAction{
				{Title: ct.actionRestore, Icon: wire.NavIconRefresh, Swipe: true, Action: wire.Action{ID: collectionRestorePrefix + id, Confirm: ct.actionRestoreConfirm, ValueBindings: bindings}},
				{Title: ct.actionInspect, Icon: wire.NavIconInfo, Action: wire.Action{ID: collectionItemOpenPrefix + id, ValueBindings: bindings}},
			}
		}
	}

	return row
}

func (a *app) collectionAddGamePage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	ct := collectionTextFor(t)
	st.Collections = true
	st.CollectionView = colViewAdd

	_, account, _, col, _, _, err := a.loadCollectionAndPrefs(ctx, d, st.CollectionID, refresh)
	if err != nil {
		return a.collectionsListPage(ctx, d, t, st, false)
	}

	sections := []wire.Section{{
		Key:  "col-add-form",
		Link: &wire.SectionLink{Title: t.back, Action: wire.Action{ID: collectionBackToDetailAction}},
		Items: []wire.Component{
			{
				Type:     wire.ComponentHeader,
				Key:      "col-add-header",
				Title:    ct.addGameTitle,
				Subtitle: joinWithDot(col.Name, ct.addGameSubtitle),
			},
			{
				Type:        wire.ComponentField,
				Key:         "col-add-appid",
				Kind:        wire.FieldKindText,
				Label:       ct.addGameAppIDLabel,
				Name:        colFieldAppID,
				Placeholder: "e.g. 646570",
			},
			{
				Type:        wire.ComponentField,
				Key:         "col-add-reason",
				Kind:        wire.FieldKindText,
				Label:       ct.addGameReasonLabel,
				Name:        colFieldReason,
				Placeholder: ct.addGameReasonHint,
			},
			{
				Type:   wire.ComponentButton,
				Key:    "col-add-submit",
				Title:  ct.addGameSubmitBtn,
				Action: &wire.Action{ID: collectionAddSubmitAction, Submit: true},
			},
		},
	}}

	if validSteamID(account) {
		if lib := d.library.Peek(account, libraryTTL); lib != nil && len(lib.Games) > 0 {
			var libRows []wire.Component
			for _, g := range lib.Games {
				if len(libRows) >= 8 {
					break
				}
				id := appIDText(g.AppID)
				row := wire.Component{
					Type:      wire.ComponentRow,
					Key:       "col-add-lib-" + id,
					Title:     t.gameName(g.AppID, g.Name),
					Subtitle:  t.playtime(uint64(g.PlaytimeForever)),
					Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(g.AppID), Aspect: wire.ThumbnailAspectWide},
				}
				if _, exists := col.Item(g.AppID); exists {
					row.Badge = &wire.Badge{Text: ct.addGameAlreadyIn, Tone: wire.ToneNeutral}
				} else {
					row.Badge = &wire.Badge{Text: ct.addGameSubmitBtn, Color: wire.ColorBlue}
					row.Action = &wire.Action{ID: collectionAddQuickPrefix + id}
				}
				libRows = append(libRows, row)
			}
			if len(libRows) > 0 {
				sections = append(sections, wire.Section{
					Key:     "col-add-from-lib",
					Title:   ct.addGameFromLibTitle,
					Icon:    wire.NavIconList,
					Columns: 2,
					Items:   libRows,
				})
			}
		}
		country := d.publicStoreCountry()
		if wishes := d.wishes.Peek(account+"/"+country+"/"+t.storeLanguage, wishlistTTL); wishes != nil && len(wishes.Items) > 0 {
			var wishRows []wire.Component
			for _, w := range wishes.Items {
				if len(wishRows) >= 8 {
					break
				}
				id := appIDText(w.AppID)
				row := wire.Component{
					Type:      wire.ComponentRow,
					Key:       "col-add-wish-" + id,
					Title:     t.gameName(w.AppID, w.Name),
					Value:     formatOfferPrice(w.Price),
					Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(w.AppID), Aspect: wire.ThumbnailAspectWide},
				}
				if _, exists := col.Item(w.AppID); exists {
					row.Badge = &wire.Badge{Text: ct.addGameAlreadyIn, Tone: wire.ToneNeutral}
				} else {
					row.Badge = &wire.Badge{Text: ct.addGameSubmitBtn, Color: wire.ColorPurple}
					row.Action = &wire.Action{ID: collectionAddQuickPrefix + id}
				}
				wishRows = append(wishRows, row)
			}
			if len(wishRows) > 0 {
				sections = append(sections, wire.Section{
					Key:     "col-add-from-wish",
					Title:   ct.addGameFromWishTitle,
					Icon:    wire.NavIconStar,
					Columns: 2,
					Items:   wishRows,
				})
			}
		}
	}

	return &wire.View{
		Title:    ct.addGameTitle,
		State:    ext.EncodeState(st),
		Sections: sections,
	}
}

func (a *app) collectionItemDetailPage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	ct := collectionTextFor(t)
	st.Collections = true
	st.CollectionView = colViewItem

	_, account, _, col, globalPrefs, _, err := a.loadCollectionAndPrefs(ctx, d, st.CollectionID, refresh)
	if err != nil {
		return a.collectionsListPage(ctx, d, t, st, false)
	}
	item, ok := col.Item(st.CollectionItemAppID)
	if !ok {
		st.CollectionView = colViewDetail
		return a.collectionDetailPage(ctx, d, t, st, false)
	}

	effectivePrefs := collection.Resolve(globalPrefs, col.Preferences, collection.SessionConstraints{})
	var eval candidateEvaluation
	evals, histories, _ := d.collectionCandidates(account, t.storeLanguage, col, []uint32{item.AppID}, effectivePrefs, collectionSources{
		Library: validSteamID(account),
		Prices:  true,
	})
	if len(evals) > 0 {
		eval = evals[0]
	}
	hist := histories[item.AppID]

	id := appIDText(item.AppID)
	title := t.gameName(item.AppID, eval.Name)
	sourceLabel := inferReasonSource(ct, item, eval)

	badges := []wire.Badge{}
	switch item.State {
	case collection.Shortlisted:
		badges = append(badges, wire.Badge{Text: ct.stateShortlisted, Tone: wire.TonePositive})
	case collection.Played:
		badges = append(badges, wire.Badge{Text: ct.statePlayed, Color: wire.ColorBlue})
	case collection.Rejected:
		badges = append(badges, wire.Badge{Text: ct.stateRejected, Tone: wire.ToneDanger})
	default:
		badges = append(badges, wire.Badge{Text: ct.stateCandidate, Tone: wire.ToneNeutral})
	}
	if item.Locked {
		badges = append(badges, wire.Badge{Text: ct.detailLockedBadge, Color: wire.ColorIndigo})
	}

	sub := col.Name
	if item.State == collection.Rejected && item.RejectionReason != "" {
		sub = joinWithDot(sub, fmt.Sprintf("%s：%s", ct.detailRejectPrefix, item.RejectionReason))
	} else if clean := stripAISourcePrefix(item.Reason); clean != "" {
		sub = joinWithDot(sub, fmt.Sprintf("[%s] %s", sourceLabel, clean))
	}

	sections := []wire.Section{{
		Key:  "col-item-header-sec",
		Link: &wire.SectionLink{Title: t.back, Action: wire.Action{ID: collectionBackToDetailAction}},
		Items: []wire.Component{{
			Type:     wire.ComponentHeader,
			Key:      "col-item-header-" + id,
			Title:    truncateRunes(title, 120),
			Subtitle: truncateRunes(sub, 240),
			Badges:   badges,
		}},
	}}

	// State transitions
	if !col.Archived {
		sections[0].Items = append(sections[0].Items, workspaceRow(t, collectionDiscussAction))
		var stateBtns []wire.Component
		if item.State == collection.Rejected {
			stateBtns = append(stateBtns, wire.Component{
				Type:   wire.ComponentButton,
				Key:    "col-item-restore-btn",
				Title:  ct.actionRestore,
				Action: &wire.Action{ID: collectionRestorePrefix + id, Confirm: ct.actionRestoreConfirm},
			})
		} else {
			if item.State != collection.Shortlisted {
				stateBtns = append(stateBtns, button(ct.actionShortlist, collectionMoveShortlistPrefix+id))
			}
			if item.State != collection.Candidate {
				stateBtns = append(stateBtns, button(ct.actionBackCandidate, collectionMoveCandidatePrefix+id))
			}
			if item.State != collection.Played {
				stateBtns = append(stateBtns, button(ct.actionPlayed, collectionMovePlayedPrefix+id))
			}
			stateBtns = append(stateBtns, wire.Component{
				Type:   wire.ComponentButton,
				Key:    "col-item-reject-btn",
				Title:  ct.actionReject,
				Action: &wire.Action{ID: collectionRejectOpenPrefix + id},
			})
			lockTitle := ct.actionLock
			if item.Locked {
				lockTitle = ct.actionUnlock
			}
			stateBtns = append(stateBtns, button(lockTitle, collectionItemLockToggleAction))
		}
		sections = append(sections, wire.Section{
			Key:   "col-item-states",
			Title: ct.itemStateSection,
			Icon:  wire.NavIconList,
			Items: stateBtns,
		})

		// Personal Note Editor
		sections = append(sections, wire.Section{
			Key:   "col-item-note-sec",
			Title: ct.itemNoteSection,
			Icon:  wire.NavIconEdit,
			Items: []wire.Component{
				{
					Type:        wire.ComponentField,
					Key:         "col-item-note-field",
					Kind:        wire.FieldKindMultiline,
					Label:       ct.itemNoteLabel,
					Name:        colFieldNote,
					Value:       item.UserNote,
					Placeholder: ct.itemNoteHint,
				},
				{
					Type:   wire.ComponentButton,
					Key:    "col-item-note-save",
					Title:  ct.itemSaveNoteBtn,
					Action: &wire.Action{ID: collectionItemNoteSaveAction, Submit: true},
				},
			},
		})
	}

	// S17 Local Price Watch Linkage
	if eval.Offer != nil {
		offer := eval.Offer
		priceChanged, prevUnits, prevCurrency := collectionPriceChanged(offer, hist, item.UpdatedAt)
		curPrice := formatOfferPrice(offer.Price)
		if curPrice == "" {
			curPrice = ct.priceUnavailable
		}
		var priceSubParts []string
		if priceChanged {
			if prevUnits > 0 && prevCurrency != "" {
				priceSubParts = append(priceSubParts, fmt.Sprintf(ct.priceChangedFromFmt, formatCurrencyAmount(prevCurrency, prevUnits), curPrice))
			} else {
				priceSubParts = append(priceSubParts, fmt.Sprintf(ct.priceChangedFmt, curPrice))
			}
		}
		if offer.TargetMet {
			priceSubParts = append(priceSubParts, ct.priceTargetMetLabel)
		} else if offer.CurrencyMismatch {
			priceSubParts = append(priceSubParts, ct.priceCurrencyMismatch)
		} else if offer.TargetUnits > 0 {
			priceSubParts = append(priceSubParts, fmt.Sprintf(ct.priceTargetLabelFmt, formatCurrencyAmount(offer.TargetCurrency, offer.TargetUnits)))
		}
		if offer.Watched {
			priceSubParts = append(priceSubParts, ct.priceWatchedLabel)
		} else {
			priceSubParts = append(priceSubParts, ct.priceUnwatchedLabel)
		}

		priceItems := []wire.Component{{
			Type:      wire.ComponentRow,
			Key:       "col-item-price-summary",
			Title:     curPrice,
			Subtitle:  joinWithDot(priceSubParts...),
			Icon:      wire.NavIconMoney,
			IconColor: wire.ColorGreen,
		}}
		if priceChanged {
			priceItems[0].Badge = &wire.Badge{Text: ct.priceChangedBadge, Tone: wire.ToneCaution}
		} else if offer.TargetMet {
			priceItems[0].Badge = &wire.Badge{Text: ct.priceTargetMetLabel, Tone: wire.TonePositive}
		}
		if !col.Archived {
			if offer.Watched {
				priceItems = append(priceItems, button(ct.actionWatchRemove, collectionWatchRemovePrefix+id))
			} else if offer.Price != nil && offer.Price.Currency != "" {
				priceItems = append(priceItems, button(ct.actionWatchAdd, collectionWatchAddPrefix+id+"-"+offer.Price.Currency))
			}
		}
		priceItems = append(priceItems, detailActionRow(
			"col-item-edit-target", ct.actionEditTarget, ct.actionOpenStore, wire.NavIconTag, wire.ColorPurple, collectionWatchTargetPrefix+id,
		))
		sections = append(sections, wire.Section{
			Key:       "col-item-price-sec",
			Title:     ct.itemPriceSection,
			Icon:      wire.NavIconBell,
			IconColor: wire.ColorGreen,
			Items:     priceItems,
		})
	}

	// Related Game Page Jumps
	linkItems := []wire.Component{
		detailActionRow("col-item-store-jump", ct.actionOpenStore, "", wire.NavIconTag, wire.ColorBlue, openStorePagePrefix+id),
	}
	if eval.Ownership == confirmedEvidence {
		linkItems = append(linkItems, detailActionRow("col-item-lib-jump", ct.actionOpenLibrary, "", wire.NavIconList, wire.ColorIndigo, librarySection+"-game-"+id))
	}
	sections = append(sections, wire.Section{
		Key:   "col-item-links",
		Title: ct.itemLinksSection,
		Icon:  wire.NavIconLink,
		Items: linkItems,
	})

	return &wire.View{
		Title:    truncateRunes(title, 120),
		State:    ext.EncodeState(st),
		Sections: sections,
	}
}

func (a *app) collectionRejectPage(ctx context.Context, d *steamData, t *text, st pageState) *wire.View {
	ct := collectionTextFor(t)
	st.Collections = true
	st.CollectionView = colViewReject

	_, _, _, col, _, _, err := a.loadCollectionAndPrefs(ctx, d, st.CollectionID, false)
	if err != nil {
		return a.collectionsListPage(ctx, d, t, st, false)
	}
	id := appIDText(st.CollectionItemAppID)

	quickItems := make([]wire.Component, 0, len(ct.rejectQuickReasons))
	for i, reason := range ct.rejectQuickReasons {
		quickItems = append(quickItems, wire.Component{
			Type:      wire.ComponentRow,
			Key:       fmt.Sprintf("col-reject-quick-%d", i),
			Title:     reason,
			Icon:      wire.NavIconMinus,
			IconColor: wire.ColorRed,
			Action:    &wire.Action{ID: fmt.Sprintf("%s%s-%d", collectionRejectQuickPrefix, id, i)},
		})
	}

	return &wire.View{
		Title: ct.rejectTitle,
		State: ext.EncodeState(st),
		Sections: []wire.Section{
			{
				Key:  "col-reject-header-sec",
				Link: &wire.SectionLink{Title: t.back, Action: wire.Action{ID: collectionBackToDetailAction}},
				Items: []wire.Component{
					{
						Type:     wire.ComponentHeader,
						Key:      "col-reject-header",
						Title:    ct.rejectTitle,
						Subtitle: joinWithDot(col.Name, ct.rejectSubtitle),
					},
					{
						Type:        wire.ComponentField,
						Key:         "col-reject-reason-field",
						Kind:        wire.FieldKindText,
						Label:       ct.rejectReasonLabel,
						Name:        colFieldReason,
						Placeholder: ct.rejectReasonHint,
					},
					{
						Type:   wire.ComponentButton,
						Key:    "col-reject-submit-btn",
						Title:  ct.rejectSubmitBtn,
						Action: &wire.Action{ID: collectionRejectSubmitAction, Submit: true},
					},
				},
			},
			{
				Key:       "col-reject-quick-sec",
				Title:     ct.rejectQuickTitle,
				Icon:      wire.NavIconMinus,
				IconColor: wire.ColorRed,
				Items:     quickItems,
			},
		},
	}
}

func (a *app) collectionTeamPage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	ct := collectionTextFor(t)
	st.Collections = true
	st.CollectionView = colViewTeam

	_, _, _, col, _, _, err := a.loadCollectionAndPrefs(ctx, d, st.CollectionID, refresh)
	if err != nil {
		return a.collectionsListPage(ctx, d, t, st, false)
	}
	playersVal := max(col.Players, len(st.CollectionPeers)+1)

	sections := []wire.Section{{
		Key:  "col-team-form",
		Link: &wire.SectionLink{Title: t.back, Action: wire.Action{ID: collectionBackToDetailAction}},
		Items: []wire.Component{
			{
				Type:     wire.ComponentHeader,
				Key:      "col-team-header",
				Title:    ct.teamTitle,
				Subtitle: joinWithDot(col.Name, ct.teamSubtitle),
			},
			{
				Type:  wire.ComponentField,
				Key:   "col-team-players",
				Kind:  wire.FieldKindChoice,
				Label: ct.teamPlayersLabel,
				Name:  colFieldPlayers,
				Value: strconv.Itoa(min(5, playersVal)),
				Choices: []wire.Choice{
					{Value: "2", Title: "2"},
					{Value: "3", Title: "3"},
					{Value: "4", Title: "4"},
					{Value: "5", Title: "5"},
				},
			},
			{
				Type:   wire.ComponentButton,
				Key:    "col-team-save-btn",
				Title:  ct.teamSaveBtn,
				Action: &wire.Action{ID: collectionTeamSaveAction, Submit: true},
			},
		},
	}}

	if !d.config.FriendsRadarEnabled || !d.hasKey() {
		sections = append(sections, wire.Section{
			Key:   "col-team-radar-off",
			Title: ct.createFriendsTitle,
			Icon:  wire.NavIconPerson,
			Items: []wire.Component{{Type: wire.ComponentText, Text: ct.teamRadarOff, Style: "secondary"}},
		})
	} else {
		activity := d.readFriendActivity(ctx, true, refresh)
		if len(activity.players) == 0 {
			sections = append(sections, wire.Section{
				Key:   "col-team-no-friends",
				Title: ct.createFriendsTitle,
				Icon:  wire.NavIconPerson,
				Items: []wire.Component{emptyWithIcon(ct.teamNoFriends, wire.NavIconPerson)},
			})
		} else {
			var rows []wire.Component
			for _, friend := range activity.players[:min(len(activity.players), 12)] {
				name := cmp.Or(friend.Name, t.unknownFriend)
				chosen := slices.Contains(st.CollectionPeers, friend.SteamID)
				row := wire.Component{
					Type:     wire.ComponentRow,
					Key:      "col-team-peer-" + friend.SteamID,
					Title:    name,
					Subtitle: t.states[friend.State],
					Avatar:   playerAvatar(&friend, name),
				}
				if chosen || len(st.CollectionPeers) < collection.MaxMembers {
					row.Action = &wire.Action{ID: collectionCreatePeerTogglePrefix + friend.SteamID}
				}
				if chosen {
					row.Badge = &wire.Badge{Text: t.coopUI.selected, Tone: wire.TonePositive}
				}
				rows = append(rows, row)
			}
			sections = append(sections, wire.Section{
				Key:       "col-team-friends",
				Title:     joinWithDot(ct.createFriendsTitle, fmt.Sprintf(ct.teamSelectedFmt, len(st.CollectionPeers))),
				Icon:      wire.NavIconPerson,
				IconColor: wire.ColorBlue,
				Items:     rows,
			})
		}
	}

	return &wire.View{
		Title:    ct.teamTitle,
		State:    ext.EncodeState(st),
		Sections: sections,
	}
}

func parseAppIDAction(raw string) (uint32, bool) {
	id, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 32)
	return uint32(id), err == nil && id > 0
}

func preserveLocalStateFromReq(r *ext.UIRequest, st *pageState) {
	if cs := r.Values[colStateModelKey]; validCollectionStateFilter(cs) && cs != "" {
		st.CollectionState = cs
	}
}

func (a *app) handleCollectionDetailAndPrefsPrefixAction(ctx context.Context, r *ext.UIRequest, t *text, ct collectionText, st *pageState) (*wire.ActionResult, bool, error) {
	action := r.Action
	preserveLocalStateFromReq(r, st)

	if rawID, ok := strings.CutPrefix(action, collectionItemOpenPrefix); ok {
		id, valid := parseAppIDAction(rawID)
		if !st.Collections || st.CollectionID == "" || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		st.CollectionView = colViewItem
		st.CollectionItemAppID = id
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	}
	if rawID, ok := strings.CutPrefix(action, collectionMoveShortlistPrefix); ok {
		id, valid := parseAppIDAction(rawID)
		if !st.Collections || st.CollectionID == "" || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionMoveItem(ctx, t, ct, st, id, collection.Shortlisted, ct.toastShortlisted)
	}
	if rawID, ok := strings.CutPrefix(action, collectionMovePlayedPrefix); ok {
		id, valid := parseAppIDAction(rawID)
		if !st.Collections || st.CollectionID == "" || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionMoveItem(ctx, t, ct, st, id, collection.Played, ct.toastPlayed)
	}
	if rawID, ok := strings.CutPrefix(action, collectionMoveCandidatePrefix); ok {
		id, valid := parseAppIDAction(rawID)
		if !st.Collections || st.CollectionID == "" || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionMoveItem(ctx, t, ct, st, id, collection.Candidate, ct.toastCandidate)
	}
	if rawID, ok := strings.CutPrefix(action, collectionRejectOpenPrefix); ok {
		id, valid := parseAppIDAction(rawID)
		if !st.Collections || st.CollectionID == "" || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		st.CollectionView = colViewReject
		st.CollectionItemAppID = id
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	}
	if rest, ok := strings.CutPrefix(action, collectionRejectQuickPrefix); ok {
		rawID, rawIdx, cutOK := strings.Cut(rest, "-")
		id, valid := parseAppIDAction(rawID)
		idx, idxErr := strconv.Atoi(rawIdx)
		if !st.Collections || st.CollectionID == "" || !cutOK || !valid || idxErr != nil || idx < 0 || idx >= len(ct.rejectQuickReasons) {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionReject(ctx, t, ct, st, id, ct.rejectQuickReasons[idx])
	}
	if rawID, ok := strings.CutPrefix(action, collectionRestorePrefix); ok {
		id, valid := parseAppIDAction(rawID)
		if !st.Collections || st.CollectionID == "" || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionRestore(ctx, t, ct, st, id)
	}
	if rawID, ok := strings.CutPrefix(action, collectionAddQuickPrefix); ok {
		id, valid := parseAppIDAction(rawID)
		if !st.Collections || st.CollectionID == "" || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionAddItem(ctx, t, ct, st, id, "")
	}
	if rest, ok := strings.CutPrefix(action, collectionWatchAddPrefix); ok {
		rawID, currency, cutOK := strings.Cut(rest, "-")
		id, valid := parseAppIDAction(rawID)
		if !st.Collections || st.CollectionID == "" || !cutOK || !valid || currency == "" {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionWatchToggle(ctx, t, ct, st, id, currency, true)
	}
	if rawID, ok := strings.CutPrefix(action, collectionWatchRemovePrefix); ok {
		id, valid := parseAppIDAction(rawID)
		if !st.Collections || st.CollectionID == "" || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		return a.handleCollectionWatchToggle(ctx, t, ct, st, id, "", false)
	}
	if rawID, ok := strings.CutPrefix(action, collectionWatchTargetPrefix); ok {
		id, valid := parseAppIDAction(rawID)
		if !st.Collections || !valid {
			return nil, true, invalid(t.invalidAction)
		}
		return pushPage(pageState{From: storeSection, AppID: id, EditTarget: true}), true, nil
	}

	return a.handleCollectionPrefsPrefixAction(ctx, r, t, ct, st)
}

func (a *app) mutateCollection(ctx context.Context, t *text, ct collectionText, st *pageState, ops []collection.Operation, toast string) (*wire.ActionResult, bool, error) {
	caller, account, target, col, _, _, err := a.loadCollectionAndPrefs(ctx, a.steamData, st.CollectionID, true)
	if err != nil {
		return nil, true, &ext.Error{Code: "unavailable", Message: ct.toastUnavailable}
	}
	for _, op := range ops {
		if op.Kind == collection.SetBudget && op.Budget.Currency != storeCurrency(a.collectionCountry(account)) {
			return nil, true, invalid(t.sale.changed)
		}
	}
	edit := workspace.Edit[[]collection.Operation]{
		ExpectedRevision: col.Revision,
		RequestID:        newCollectionReqID(a.clock().UTC()),
		Operation:        ops,
	}
	if _, _, err := a.collectionStore().apply(caller, target, edit, collectionUserAuthority); err != nil {
		var conflict *workspace.ErrRevisionConflict
		if errors.As(err, &conflict) {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: ct.toastConflict}, true, nil
		}
		return nil, true, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: toast}, true, nil
}

func (a *app) handleCollectionMoveItem(ctx context.Context, t *text, ct collectionText, st *pageState, appID uint32, nextState collection.State, toast string) (*wire.ActionResult, bool, error) {
	return a.mutateCollection(ctx, t, ct, st, []collection.Operation{{
		Kind:  collection.Move,
		AppID: appID,
		State: nextState,
	}}, toast)
}

func (a *app) handleCollectionReject(ctx context.Context, t *text, ct collectionText, st *pageState, appID uint32, reason string) (*wire.ActionResult, bool, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > 400 {
		return nil, true, invalid(ct.rejectRequired)
	}
	st.CollectionView = colViewDetail
	st.CollectionItemAppID = 0
	return a.mutateCollection(ctx, t, ct, st, []collection.Operation{{
		Kind:   collection.Reject,
		AppID:  appID,
		Reason: reason,
	}}, ct.toastRejected)
}

func (a *app) handleCollectionRestore(ctx context.Context, t *text, ct collectionText, st *pageState, appID uint32) (*wire.ActionResult, bool, error) {
	return a.mutateCollection(ctx, t, ct, st, []collection.Operation{{
		Kind:  collection.Restore,
		AppID: appID,
	}}, ct.toastRestored)
}

func (a *app) handleCollectionAddSubmit(ctx context.Context, r *ext.UIRequest, t *text, ct collectionText, st *pageState) (*wire.ActionResult, bool, error) {
	id, ok := parseAppIDAction(r.Values[colFieldAppID])
	if !ok {
		return nil, true, invalid(ct.addGameInvalidAppID)
	}
	reason := strings.TrimSpace(r.Values[colFieldReason])
	if utf8.RuneCountInString(reason) > 400 {
		reason = truncateRunes(reason, 400)
	}
	return a.handleCollectionAddItem(ctx, t, ct, st, id, reason)
}

func (a *app) handleCollectionAddItem(ctx context.Context, t *text, ct collectionText, st *pageState, appID uint32, reason string) (*wire.ActionResult, bool, error) {
	caller, _, target, col, _, _, err := a.loadCollectionAndPrefs(ctx, a.steamData, st.CollectionID, true)
	if err != nil {
		return nil, true, &ext.Error{Code: "unavailable", Message: ct.toastUnavailable}
	}
	if _, exists := col.Item(appID); exists {
		return nil, true, invalid(ct.addGameDuplicate)
	}
	edit := workspace.Edit[[]collection.Operation]{
		ExpectedRevision: col.Revision,
		RequestID:        newCollectionReqID(a.clock().UTC()),
		Operation: []collection.Operation{{
			Kind:   collection.Add,
			AppID:  appID,
			Reason: reason,
		}},
	}
	if _, _, err := a.collectionStore().apply(caller, target, edit, collectionUserAuthority); err != nil {
		var conflict *workspace.ErrRevisionConflict
		if errors.As(err, &conflict) {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: ct.toastConflict}, true, nil
		}
		return nil, true, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	st.CollectionView = colViewDetail
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: ct.toastAddedGame}, true, nil
}

func (a *app) handleCollectionNoteSave(ctx context.Context, r *ext.UIRequest, t *text, ct collectionText, st *pageState) (*wire.ActionResult, bool, error) {
	caller, _, target, col, _, _, err := a.loadCollectionAndPrefs(ctx, a.steamData, st.CollectionID, true)
	if err != nil {
		return nil, true, &ext.Error{Code: "unavailable", Message: ct.toastUnavailable}
	}
	note := strings.TrimSpace(r.Values[colFieldNote])
	if utf8.RuneCountInString(note) > 2000 {
		note = truncateRunes(note, 2000)
	}
	edit := workspace.Edit[collection.PersonalEdit]{
		ExpectedRevision: col.Revision,
		RequestID:        newCollectionReqID(a.clock().UTC()),
		Operation: collection.PersonalEdit{
			AppID: st.CollectionItemAppID,
			Note:  &note,
		},
	}
	if _, _, err := a.collectionStore().annotate(caller, target, edit); err != nil {
		var conflict *workspace.ErrRevisionConflict
		if errors.As(err, &conflict) {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: ct.toastConflict}, true, nil
		}
		return nil, true, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: ct.toastNoteSaved}, true, nil
}

func (a *app) handleCollectionLockToggle(ctx context.Context, t *text, ct collectionText, st *pageState) (*wire.ActionResult, bool, error) {
	caller, _, target, col, _, _, err := a.loadCollectionAndPrefs(ctx, a.steamData, st.CollectionID, true)
	if err != nil {
		return nil, true, &ext.Error{Code: "unavailable", Message: ct.toastUnavailable}
	}
	item, ok := col.Item(st.CollectionItemAppID)
	if !ok {
		return nil, true, invalid(t.invalidAction)
	}
	nextLocked := !item.Locked
	edit := workspace.Edit[collection.PersonalEdit]{
		ExpectedRevision: col.Revision,
		RequestID:        newCollectionReqID(a.clock().UTC()),
		Operation: collection.PersonalEdit{
			AppID:  st.CollectionItemAppID,
			Locked: &nextLocked,
		},
	}
	if _, _, err := a.collectionStore().annotate(caller, target, edit); err != nil {
		var conflict *workspace.ErrRevisionConflict
		if errors.As(err, &conflict) {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: ct.toastConflict}, true, nil
		}
		return nil, true, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	toast := ct.toastLocked
	if !nextLocked {
		toast = ct.toastUnlocked
	}
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: toast}, true, nil
}

func (a *app) handleCollectionTeamSave(ctx context.Context, r *ext.UIRequest, t *text, ct collectionText, st *pageState) (*wire.ActionResult, bool, error) {
	players, err := strconv.Atoi(strings.TrimSpace(r.Values[colFieldPlayers]))
	if err != nil || players < 1 || players > 16 {
		players = max(2, len(st.CollectionPeers)+1)
	}
	if len(st.CollectionPeers) >= players {
		return nil, true, invalid(ct.createTeamTooBig)
	}
	st.CollectionView = colViewDetail
	peers := slices.Clone(st.CollectionPeers)
	st.CollectionPeers = nil
	return a.mutateCollection(ctx, t, ct, st, []collection.Operation{{
		Kind:    collection.SetTeam,
		Players: players,
		Members: peers,
	}}, ct.toastTeamUpdated)
}

func (a *app) handleCollectionWatchToggle(ctx context.Context, t *text, ct collectionText, st *pageState, appID uint32, currency string, enabled bool) (*wire.ActionResult, bool, error) {
	caller, _, err := a.steamData.collectionCaller(ctx, true)
	if err != nil {
		return nil, true, &ext.Error{Code: "unavailable", Message: ct.toastUnavailable}
	}
	target, err := workspace.NewObjectRef(caller, "collection", workspace.ObjectID(st.CollectionID))
	if err != nil {
		return nil, true, invalid(t.invalidAction)
	}
	if err := a.collectionStore().setWatch(ctx, a.steamData, target, appID, currency, enabled); err != nil {
		return nil, true, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	toast := ct.toastWatchAdded
	if !enabled {
		toast = ct.toastWatchRemoved
	}
	return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: toast}, true, nil
}
