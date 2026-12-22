package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (st pageState) coopSelection() []string {
	if st.FriendCoopID == "" {
		return nil
	}
	return append([]string{st.FriendCoopID}, st.CoopPeers...)
}

func validCoopMode(mode string) bool {
	return mode == coopModeAll || mode == coopModeOnlineCoop || mode == coopModeMultiplayer || mode == coopModePvP
}

func sharedGameModes(categories []string) []string {
	modes := []string{coopModeAll}
	if len(categories) > 0 {
		modes = append(modes, coopModeMultiplayer)
	}
	for _, category := range categories {
		if strings.Contains(category, "Co-op") && !slices.Contains(modes, coopModeOnlineCoop) {
			modes = append(modes, coopModeOnlineCoop)
		}
		if strings.Contains(category, "PvP") && !slices.Contains(modes, coopModePvP) {
			modes = append(modes, coopModePvP)
		}
	}
	return modes
}

func storeCategoryIDs(categories []discoveryCategory) []uint32 {
	var ids []uint32
	for _, category := range categories {
		ids = append(ids, category.ID)
	}
	return ids
}

func (t *text) groupCategoryLabel(categories []string) string {
	var labels []string
	for _, category := range categories {
		label := category
		switch category {
		case "Online Co-op":
			label = t.coopUI.modeOnlineCoop
		case "Shared/Split Screen Co-op":
			label = t.coopUI.localCoop
		case "LAN Co-op":
			label = t.coopUI.lanCoop
		case "Shared/Split Screen":
			label = t.coopUI.modeLocal
		case "Co-op":
			label = t.coopUI.coop
		case "Multi-player", "Cross-Platform Multiplayer":
			label = t.coopUI.multiplayer
		case "PvP", "Online PvP", "Shared/Split Screen PvP", "LAN PvP":
			label = t.coopUI.modePvP
		}
		if !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	return strings.Join(labels, " · ")
}

func (d *steamData) groupGames(ctx context.Context, shared []sharedGame, country, language string) []sharedGame {
	ctx, cancel := context.WithTimeout(ctx, detailSupplementBudget)
	defer cancel()
	games, _, _ := d.coopPage(ctx, shared, coopOverlapArgs{CoopOnly: new(false)}, country, language)
	var missing []int
	for index, game := range games {
		key := country + "/" + language + "/" + appIDText(game.AppID)
		if cached := d.publicStore.richDetails.Peek(key, publicStoreDetailTTL); cached != nil && len(cached.Categories) > 0 {
			info := classifyPlayerCategories(storeCategoryIDs(cached.Categories))
			if info.status != coopUnknown {
				games[index].CoopSupport, games[index].Categories = info.status, info.categories
			}
		}
		if games[index].CoopSupport == coopUnknown {
			missing = append(missing, index)
		}
	}
	reads := runBatches(ctx, missing, 1, detailSupplementBudget, func(ctx context.Context, batch []int) (storeCoopSupport, problem) {
		detail := d.publicStore.fetchGameDetail(ctx, games[batch[0]].AppID, country, language, false)
		if detail.Data == nil || detail.Stale {
			return storeCoopSupport{}, detail.Issue
		}
		return classifyPlayerCategories(detail.Data.CategoryIDs), ""
	})
	for index, read := range reads {
		if read.Value.status != "" {
			games[missing[index]].CoopSupport, games[missing[index]].Categories = read.Value.status, read.Value.categories
		}
	}
	return games
}

func friendPicker(t *text, st pageState, activity friendActivity) *wire.View {
	selected := st.coopSelection()
	section := wire.Section{Key: "coop-picker", Title: fmt.Sprintf("%s · %d/4", t.coopUI.choose, len(selected)), Icon: wire.NavIconPerson, Link: &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}}, Footer: t.message(activity.issue, activity.stale)}
	if len(selected) > 0 {
		section.Items = append(section.Items, button(t.coopUI.compare, coopCompareAction))
	}
	if len(activity.players) == 0 {
		section.Items = append(section.Items, emptyWithIcon(t.coopUI.noActiveFriends, wire.NavIconPerson))
	}
	start, end := window(len(activity.players), &st.CoopPage)
	for _, friend := range activity.players[start:end] {
		name := cmp.Or(friend.Name, t.unknownFriend)
		row := wire.Component{Type: wire.ComponentRow, Key: "pick-" + friend.SteamID, Title: name, Avatar: playerAvatar(&friend, name), Subtitle: t.states[friend.State]}
		chosen := slices.Contains(selected, friend.SteamID)
		if chosen || len(selected) < maxGroupFriends {
			row.Action = &wire.Action{ID: coopTogglePrefix + friend.SteamID}
		}
		if chosen {
			row.Badge = &wire.Badge{Text: t.coopUI.selected, Tone: wire.TonePositive}
		}
		section.Items = append(section.Items, row)
	}
	addPager(t, &section, "coop", start, end, len(activity.players))
	return &wire.View{Title: t.coopUI.pick, State: ext.EncodeState(st), Sections: []wire.Section{section}}
}

func (a *app) friendCoopPage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	view := &wire.View{Title: t.coopUI.title, Layout: wire.LayoutColumns, State: ext.EncodeState(st)}
	summary := wire.Section{Key: "coop-summary", Title: t.coopUI.title, Icon: wire.NavIconPerson, Span: wire.SectionSpanFull, Link: &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}}}
	if !d.config.FriendsRadarEnabled || !d.hasKey() {
		summary.Items = []wire.Component{emptyWithIcon(t.message(problemFriendsDisabled, false), wire.NavIconPerson)}
		view.Sections = []wire.Section{summary}
		return view
	}
	activity := d.readFriendActivity(ctx, true, refresh)
	if st.CoopPicking {
		return friendPicker(t, st, activity)
	}
	players := map[string]player{}
	for _, friend := range activity.players {
		players[friend.SteamID] = friend
	}
	selected := st.coopSelection()
	var names []string
	for _, id := range selected {
		names = append(names, cmp.Or(players[id].Name, t.unknownFriend))
	}
	header := wire.Component{Type: wire.ComponentHeader, Key: "coop-friend-header", Title: truncateRunes(strings.Join(names, " · "), 120), Subtitle: t.coopUI.subtitle}
	if len(selected) == 1 {
		friend := players[selected[0]]
		view.Title = fmt.Sprintf(t.coopUI.titleWithFriend, names[0])
		header.Avatar = playerAvatar(&friend, names[0])
		if isPlaying(friend) {
			header.Badges = []wire.Badge{{Text: t.inGameBadge, Tone: wire.TonePositive}}
		}
	}
	out := make(map[string]any)
	account, shared := d.sharedLibraries(ctx, out, t, coopOverlapArgs{FriendIDs: selected})
	included, _ := out["included_friend_count"].(int)
	if len(selected) > 1 {
		header.Subtitle = fmt.Sprintf(t.coopUI.included, included, len(selected))
	}
	summary.Items = []wire.Component{header, button(t.coopUI.pick, coopPickAction)}
	friends, _ := out["friends"].([]overlapFriend)
	for index, friend := range friends {
		if friend.Visibility == libraryVisible {
			continue
		}
		reason := t.coopUI.unavailable
		if friend.Visibility == libraryHidden {
			reason = t.coopUI.privateLibrary
		}
		if friend.Visibility == libraryUnverified {
			reason = t.message(problemFriendUnverified, false)
		}
		summary.Footer = joinText(summary.Footer, fmt.Sprintf(t.coopUI.skipped, names[index], reason))
	}
	warnings, _ := out["warnings"].([]toolWarning)
	for _, warning := range warnings {
		if warning.Dataset != "friend_selection" && warning.Dataset != "friend_library" {
			summary.Footer = joinText(summary.Footer, warning.Message)
		}
	}
	list := wire.Section{Key: "coop-games", Title: t.coopUI.listSection, Icon: wire.NavIconList, Span: wire.SectionSpanFull, Columns: 2}
	start, end := window(len(shared), &st.CoopPage)
	if account == "" {
		list.Items = []wire.Component{emptyWithIcon(t.coopUI.unavailable, wire.NavIconLock)}
	} else if len(shared) == 0 {
		list.Items = []wire.Component{emptyWithIcon(t.coopUI.noSharedGames, wire.NavIconList)}
	} else {
		games := d.groupGames(ctx, shared[start:end], d.storeCountry(ctx, account), t.storeLanguage)
		var supported int
		var artwork []uint32
		for _, game := range games {
			if game.CoopSupport == coopSupported {
				supported++
			}
			artwork = append(artwork, game.AppID)
		}
		summary.Items = append(summary.Items, wire.Component{Type: wire.ComponentStatGrid, Key: "coop-stats", Stats: []wire.Stat{{Label: t.coopUI.sharedCount, Value: fmt.Sprint(len(shared))}, {Label: t.coopUI.coopCount, Value: fmt.Sprint(supported)}}})
		list.Items = groupGameRows(t, view, games, st.CoopMode, uiReqMetaFrom(ctx).supportsLocalVisible(), included)
		list.Link = detailRefreshLink(t, view.Model)
		pagerStart := len(list.Items)
		addPager(t, &list, "coop", start, end, len(shared))
		for _, item := range list.Items[pagerStart:] {
			item.Action.ValueBindings = list.Link.Action.ValueBindings
		}
		if a.images != nil {
			a.images.prewarmArtwork(artwork, d.cache.disk.Generation())
		}
	}
	view.Sections = []wire.Section{summary, list}
	view.State = ext.EncodeState(st)
	return view
}

func groupGameRows(t *text, view *wire.View, games []sharedGame, mode string, local bool, included int) []wire.Component {
	if !validCoopMode(mode) {
		mode = coopModeAll
	}
	choices := []wire.Choice{{Value: coopModeAll, Title: t.coopUI.modeAll}, {Value: coopModeOnlineCoop, Title: t.coopUI.coop}, {Value: coopModeMultiplayer, Title: t.coopUI.multiplayer}, {Value: coopModePvP, Title: t.coopUI.modePvP}}
	control := wire.Component{Type: wire.ComponentSegmented, Key: "coop-mode-bar", Name: coopModeModelKey, Value: mode, Choices: choices, Action: &wire.Action{ID: coopModeAction}}
	if local {
		var options []wire.ControlBarOption
		for _, choice := range choices {
			options = append(options, pillOption(choice.Title, choice.Value))
		}
		control = pillsControlBar("coop-mode-bar", coopModeModelKey, t.coopUI.modeLabel, options)
		view.Model = stringDataModel(map[string]string{coopModeModelKey: mode})
	}
	rows := []wire.Component{control}
	seen := map[string]bool{}
	for _, game := range games {
		modes := sharedGameModes(game.Categories)
		for _, match := range modes {
			seen[match] = true
		}
		if !local && !slices.Contains(modes, mode) {
			continue
		}
		id := appIDText(game.AppID)
		label := t.coopUI.coopUnknown
		if game.CoopSupport == coopNotListed {
			label = t.coopUI.solo
		}
		if len(game.Categories) > 0 {
			label = t.groupCategoryLabel(game.Categories)
		}
		row := wire.Component{Type: wire.ComponentRow, Key: "coop-game-" + id, Title: t.gameName(game.AppID, game.Name), Subtitle: joinWithDot(label, fmt.Sprintf(t.coopUI.combinedTime, t.playtime(game.TotalPlaytime))), Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(game.AppID), Aspect: wire.ThumbnailAspectWide}, Action: &wire.Action{ID: librarySection + "-game-" + id}}
		if local {
			row.Visible = modelInExpr(coopModeModelKey, modes...)
		}
		if game.EveryonePlayed {
			label := t.coopUI.everyonePlayed
			if included > 1 {
				label = t.coopUI.groupPlayed
			}
			row.Badge = &wire.Badge{Text: label, Tone: wire.TonePositive}
		}
		rows = append(rows, row)
	}
	var empty []string
	for _, choice := range choices {
		if !seen[choice.Value] && (local || choice.Value == mode) {
			empty = append(empty, choice.Value)
		}
	}
	if len(empty) > 0 {
		message := emptyWithIcon(t.coopUI.emptyMode, wire.NavIconList)
		if local {
			message.Visible = modelInExpr(coopModeModelKey, empty...)
		}
		rows = append(rows, message)
	}
	return rows
}
