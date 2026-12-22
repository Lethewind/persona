package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func lastPlayedStat(t *text, g game) wire.Stat {
	if g.RtimeLastPlayed > 0 {
		return wire.Stat{
			Label:  t.lastPlayedLabel,
			Value:  g.lastPlayedAt().Format(time.DateOnly),
			Detail: t.lastPlayedSteamDetail,
		}
	}
	if g.PlaytimeForever == 0 {
		return wire.Stat{Label: t.lastPlayedLabel, Value: t.lastPlayedNever}
	}
	return wire.Stat{Label: t.lastPlayedLabel, Value: t.lastPlayedUnknown}
}

func achievementRowTitle(t *text, item rankedAchievement) string {
	if item.Name != "" {
		return item.Name
	}
	if item.Hidden != nil && *item.Hidden && item.UnlockTime == 0 {
		return t.achDetail.hiddenTitle
	}
	if item.APIName != "" {
		return item.APIName
	}
	if item.id != "" {
		return item.id
	}
	return t.achDetail.hiddenTitle
}

func (a *app) gameDetail(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	reqMeta := uiReqMetaFrom(ctx)
	view := &wire.View{Title: t.details, State: ext.EncodeState(st)}
	p := d.account(ctx, profileTTL, refresh)
	var games reading[gameList]
	if st.From == recentSection {
		games = d.recentGames(ctx, p, refresh)
	} else {
		games = d.ownedGames(ctx, p, refresh)
	}
	if games.Data == nil {
		if games.Issue == problemGameDetails {
			items := append([]wire.Component{button(t.back, "back")}, privacyChecklistItems(t, "detail-privacy")...)
			items = append(items, button(t.refresh, "refresh"))
			view.Sections = []wire.Section{{
				Title:     t.guide.privacySectionTitle,
				Icon:      wire.NavIconLock,
				IconColor: "amber",
				Footer:    t.message(games.Issue, games.Stale),
				Items:     items,
			}}
			return view
		}
		section := wire.Section{Link: detailRefreshLink(t, nil), Items: []wire.Component{button(t.back, "back"), empty(t.message(games.Issue, games.Stale))}}
		view.Sections = []wire.Section{section}
		return view
	}
	i := slices.IndexFunc(games.Data.Games, func(g game) bool { return g.AppID == st.AppID })
	if i < 0 {
		section := wire.Section{Link: detailRefreshLink(t, nil), Items: []wire.Component{button(t.back, "back"), empty(t.missingGame)}}
		view.Sections = []wire.Section{section}
		return view
	}
	item := games.Data.Games[i]
	if st.From == recentSection && item.RtimeLastPlayed == 0 {
		if owned, _, ok := d.cachedOwnedGame(item.AppID); ok {
			item.RtimeLastPlayed = owned.RtimeLastPlayed
		}
	}

	steamID, _ := d.readID(p)
	entry, _, backlogErr := a.backlog.Get(steamID, item.AppID)
	marked := entry.hasAnnotation()
	var highlights achievementHighlights
	newsRes := newGameNewsResult(d.config.TokenConfig.AllowsPatchNotesSummary())
	var reads sync.WaitGroup
	reads.Go(func() {
		highlights = a.readAchievementHighlights(ctx, p, item.AppID, t.storeLanguage, refresh, entry.PinnedAchievements)
	})
	reads.Go(func() {
		if a.publicData == nil {
			return
		}
		newsCtx, cancel := context.WithTimeout(ctx, detailSupplementBudget)
		defer cancel()
		a.publicData.collectGameNews(newsCtx, []game{item}, gameNewsOptions{
			refresh:      refresh,
			limit:        detailNewsLimit,
			gamesLimit:   1,
			officialOnly: true,
			summary:      newsRes.SummaryEnabled,
		}, d, steamID, t, &newsRes)
	})
	var savedTopic *GameTopic
	if d.stores.topics != nil {
		savedTopic, _ = d.stores.topics.Get(item.AppID, "")
	}
	reads.Wait()
	summary := summarizeGame(item.AppID, item.Name, games.Data, nil, highlights.progress.Data, savedTopic)
	id := appIDText(item.AppID)
	title := t.gameName(item.AppID, summary.Name)

	badges := []wire.Badge{{Text: t.storeUI.inLibraryBadge, Color: "blue"}}
	if backlogErr == nil && marked {
		if b := backlogBadge(t, entry.Status); b != nil {
			badges = append(badges, *b)
		}
		if b := ratingBadge(entry.Rating); b != nil {
			badges = append(badges, *b)
		}
	}

	lastStat := lastPlayedStat(t, item)
	headerFacts := []wire.Fact{
		{Icon: wire.NavIconClock, Label: t.totalTime, Value: t.playtime(uint64(item.PlaytimeForever))},
	}
	if st.From == recentSection || item.Playtime2Weeks > 0 {
		headerFacts = append(headerFacts, wire.Fact{
			Icon:  wire.NavIconClock,
			Label: t.recentTime,
			Value: t.playtime(uint64(item.Playtime2Weeks)),
		})
	}
	headerFacts = append(headerFacts, wire.Fact{
		Icon:  wire.NavIconCalendar,
		Label: lastStat.Label,
		Value: lastStat.Value,
	})
	if summary.Achievements != nil && summary.Achievements.Total > 0 {
		headerFacts = append(headerFacts, wire.Fact{
			Icon:  wire.NavIconStar,
			Label: t.achievements,
			Value: fmt.Sprintf("%d / %d", summary.Achievements.Unlocked, summary.Achievements.Total),
		})
	}

	progress := highlights.progress
	achievement := wire.Section{Key: "game-achievements", Title: t.achievements, Icon: wire.NavIconStar}
	if progress.Data != nil {
		achievement.Footer = t.message(progress.Issue, progress.Stale)
	}
	switch {
	case progress.Data == nil:
		achievement.Items = []wire.Component{emptyWithIcon(t.message(progress.Issue, false), wire.NavIconStar)}
	case progress.Data.Total == 0:
		achievement.Items = []wire.Component{emptyWithIcon(t.noAchievements, wire.NavIconStar)}
	default:
		ratio := float64(progress.Data.Unlocked) / float64(progress.Data.Total)
		gaugeColor := wire.ColorAmber
		if ratio >= 0.75 {
			gaugeColor = wire.ColorGreen
		} else if ratio >= 0.25 {
			gaugeColor = wire.ColorBlue
		}
		unlockedText := fmt.Sprintf(t.unlocked, progress.Data.Unlocked, progress.Data.Total)
		remaining := progress.Data.Total - progress.Data.Unlocked

		var focusTile wire.Tile
		switch {
		case remaining <= 0:
			focusTile = wire.Tile{
				Key:      "game-ach-focus-" + id,
				Title:    truncateRunes(t.achDetail.perfected, 40),
				Subtitle: truncateRunes(unlockedText, 80),
				Value:    "100%",
				Icon:     wire.NavIconCheck,
				Color:    wire.ColorGreen,
			}
		case len(highlights.easiestLocked) > 0:
			next := highlights.easiestLocked[0]
			focusTitle := t.achDetail.nextSprint
			if len(highlights.pins) > 0 {
				focusTitle = t.achDetail.pinned
			}
			val := fmt.Sprintf(t.achDetail.remainingFmt, remaining)
			if next.GlobalPercent != nil {
				val = fmt.Sprintf("%.1f%%", *next.GlobalPercent)
			}
			focusTile = wire.Tile{
				Key:      "game-ach-focus-" + id,
				Title:    truncateRunes(focusTitle, 40),
				Subtitle: truncateRunes(achievementRowTitle(t, next), 80),
				Value:    truncateRunes(val, 40),
				Icon:     wire.NavIconStar,
				Color:    wire.ColorAmber,
			}
		default:
			focusTile = wire.Tile{
				Key:      "game-ach-focus-" + id,
				Title:    truncateRunes(t.achievements, 40),
				Subtitle: truncateRunes(unlockedText, 80),
				Value:    truncateRunes(fmt.Sprintf(t.achDetail.remainingFmt, remaining), 40),
				Icon:     wire.NavIconStar,
				Color:    wire.ColorBlue,
			}
		}

		achievement.Items = append(achievement.Items, wire.Component{
			Type:       wire.ComponentGrid,
			Key:        "game-ach-summary-" + id,
			MaxColumns: 2,
			Tiles: []wire.Tile{
				gaugeTile("game-ach-gauge-"+id, t.achievements, unlockedText, "", "", gaugeColor, ratio),
				focusTile,
			},
		})
		if len(highlights.easiestLocked) == 0 && len(highlights.recentUnlocked) == 0 {
			achievement.Items = append(achievement.Items, wire.Component{
				Type:   wire.ComponentProgress,
				Key:    "game-ach-progress-" + id,
				Label:  t.achievements,
				Ratio:  pluginkit.Ratio(ratio),
				Detail: unlockedText,
			})
		}
		if len(highlights.easiestLocked) > 0 {
			heading := t.achDetail.easiestLocked
			if len(highlights.pins) > 0 {
				heading = t.achDetail.sprintTargets
			}
			achievement.Items = append(achievement.Items, wire.Component{
				Type:  wire.ComponentText,
				Key:   "ach-easiest-heading",
				Text:  heading,
				Style: "headline",
			})
			for idx, ach := range highlights.easiestLocked {
				isHidden := ach.Hidden != nil && *ach.Hidden
				row := wire.Component{
					Type:      wire.ComponentRow,
					Key:       fmt.Sprintf("ach-locked-%d", idx),
					Title:     truncateRunes(achievementRowTitle(t, ach), 120),
					Icon:      wire.NavIconStar,
					IconColor: "amber",
				}
				if isHidden {
					row.Icon = wire.NavIconLock
					row.IconColor = "gray"
					row.Subtitle = t.achDetail.hiddenDetail
				} else if ach.Description != "" {
					row.Subtitle = truncateRunes(ach.Description, 160)
				}
				if ach.GlobalPercent != nil {
					row.Value = fmt.Sprintf("%.1f%%", *ach.GlobalPercent)
				}
				if backlogErr == nil {
					label, action := t.achDetail.pin, achievementPinAction
					if slices.Contains(highlights.pins, ach.id) {
						row.Badge = &wire.Badge{Text: t.achDetail.pinned, Tone: wire.TonePositive}
						label, action = t.achDetail.unpin, achievementUnpinAction
					}
					row.Actions = []wire.RowAction{{Title: label, Action: wire.Action{ID: action, Values: map[string]string{"target": achievementToken(ach.id)}}}}
				}
				achievement.Items = append(achievement.Items, row)
			}
		}
		if len(highlights.recentUnlocked) > 0 {
			achievement.Items = append(achievement.Items, wire.Component{
				Type:  wire.ComponentText,
				Key:   "ach-recent-heading",
				Text:  t.achDetail.recentUnlocked,
				Style: "headline",
			})
			for idx, ach := range highlights.recentUnlocked {
				date := time.Unix(ach.UnlockTime, 0).UTC().Format(time.DateOnly)
				subtitle := fmt.Sprintf(t.achDetail.unlockedOn, date)
				if ach.Description != "" {
					subtitle += " · " + truncateRunes(ach.Description, 140)
				}
				row := wire.Component{
					Type:      wire.ComponentRow,
					Key:       fmt.Sprintf("ach-unlocked-%d", idx),
					Title:     truncateRunes(achievementRowTitle(t, ach), 120),
					Subtitle:  subtitle,
					Icon:      wire.NavIconCheck,
					IconColor: "green",
				}
				if ach.GlobalPercent != nil {
					row.Value = fmt.Sprintf("%.1f%%", *ach.GlobalPercent)
				}
				achievement.Items = append(achievement.Items, row)
			}
		}
	}

	newsSection := wire.Section{Key: "game-news", Title: t.recentNews, Icon: wire.NavIconDoc}
	if len(newsRes.Updates) > 0 {
		for _, post := range newsRes.Updates {
			date := time.Unix(post.Date, 0).UTC().Format(time.DateOnly)
			if post.URL != "" {
				newsSection.Items = append(newsSection.Items, wire.Component{
					Type:  wire.ComponentLink,
					Key:   "detail-news-" + post.GID,
					Title: post.Title + " · " + date,
					URL:   post.URL,
				})
			} else {
				newsSection.Items = append(newsSection.Items, wire.Component{
					Type:     wire.ComponentRow,
					Key:      "detail-news-" + post.GID,
					Title:    post.Title,
					Subtitle: date,
					Icon:     wire.NavIconDoc,
				})
			}
			if newsRes.SummaryEnabled && post.Excerpt != "" {
				newsSection.Items = append(newsSection.Items, wire.Component{
					Type:  wire.ComponentText,
					Key:   "detail-news-excerpt-" + post.GID,
					Text:  truncateRunes(post.Excerpt, 280),
					Style: "secondary",
				})
			}
		}
	} else {
		newsSection.Items = []wire.Component{emptyWithIcon(t.noRecentNews, wire.NavIconDoc)}
		for _, w := range newsRes.Warnings {
			if w.Message != "" {
				newsSection.Footer = joinText(newsSection.Footer, w.Message)
				break
			}
		}
	}

	sideFacts := []wire.Component{
		detailMetaRow("game-side-playtime-"+id, t.totalTime, t.playtime(uint64(item.PlaytimeForever)), wire.NavIconClock),
	}
	if item.Playtime2Weeks > 0 {
		sideFacts = append(sideFacts, detailMetaRow("game-side-recent-"+id, t.recentTime, t.playtime(uint64(item.Playtime2Weeks)), wire.NavIconClock))
	}
	lastRow := detailMetaRow("game-side-last-"+id, lastStat.Label, lastStat.Value, wire.NavIconCalendar)
	if lastStat.Detail != "" {
		lastRow.Subtitle = lastStat.Detail
	}
	sideFacts = append(sideFacts, lastRow)

	topicTitle := t.topics.openGameHubBtn
	topicSub := ""
	if summary.Topic != nil {
		topicTitle = t.topics.openTopicBtn
		topicSub = fmt.Sprintf(t.topics.countsFmt, summary.Topic.Sections, summary.Topic.Tables, summary.Topic.Drills)
		if summary.Topic.LastSectionTitle != "" {
			topicSub = truncateRunes(fmt.Sprintf(t.topics.resumeFmt, summary.Topic.LastSectionTitle), 80)
		}
	} else if item.AppID == mahjongSoulAppID {
		topicTitle = t.topics.openMahjongHubBtn
	}
	gt := guideTextFor(t)
	guideSub := ""
	if len(highlights.pins) > 0 {
		guideSub = fmt.Sprintf(gt.achRoutePinnedFmt, len(highlights.pins))
	}
	sideLinks := []wire.Component{
		detailActionRow(guideOpenPrefix+id, gt.entryButton, guideSub, wire.NavIconDoc, "blue", guideOpenPrefix+id),
		detailActionRow(openTopicPrefix+id, topicTitle, topicSub, wire.NavIconList, "indigo", openTopicPrefix+id),
		detailActionRow("open-store-page-"+id, t.storeUI.openStorePageBtn, "", wire.NavIconTag, "green", openStorePagePrefix+id),
		{Type: wire.ComponentLink, Key: "game-store-link-" + id, Title: t.store, URL: storeLink(item.AppID)},
		{Type: wire.ComponentLink, Key: "game-community-link-" + id, Title: t.communityHub, URL: communityLink(item.AppID)},
	}

	identity := gameDetailIdentity{
		AppID:        item.AppID,
		Title:        title,
		Subtitle:     t.storeUI.ownershipOwnedNote,
		Badges:       badges,
		Facts:        headerFacts,
		BackTitle:    t.back,
		SectionKey:   "game-overview",
		SectionTitle: t.details,
		SectionIcon:  wire.NavIconDoc,
		Footer:       t.message(games.Issue, games.Stale),
		HeaderKey:    "game-header-" + id,
	}
	if note := truncateRunes(entry.Note, 100); note != "" && !st.EditBacklog {
		identity.ExtraItems = []wire.Component{{Type: wire.ComponentText, Key: "backlog-summary-note", Text: t.backlog.note + " · " + note, Style: "secondary"}}
	}
	sideSpec := gameDetailSideSpec{
		Key:      "game-side-info",
		Title:    t.topics.gameInfoTitle,
		Icon:     wire.NavIconInfo,
		AppID:    item.AppID,
		CoverKey: "hero-" + id,
		CoverAlt: title,
		Facts:    sideFacts,
		Links:    sideLinks,
	}

	st.BacklogAccount = steamID
	mainSections := []wire.Section{
		achievement,
		newsSection,
		backlogDetailSection(t, entry, marked, backlogErr, st.EditBacklog),
	}
	return buildGameDetailView(t, reqMeta, identity, mainSections, sideSpec, ext.EncodeState(st), nil)
}

func backlogSection(t *text, owned *gameList, recent reading[gameList], entries map[uint32]BacklogEntry, issue problem) wire.Section {
	section := wire.Section{Title: t.backlog.title, Icon: wire.NavIconTag}
	if issue != "" {
		section.Items = []wire.Component{empty(t.message(issue, false))}
		return section
	}
	counts := backlogCounts(backlogGames(owned, recent, entries))
	for _, buckets := range [][]string{backlogBuckets[:4], backlogBuckets[4:]} {
		stats := make([]wire.Stat, 0, len(buckets))
		for _, bucket := range buckets {
			stats = append(stats, wire.Stat{Label: t.backlog.bucketTitle(bucket), Value: strconv.Itoa(counts[bucket])})
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentStatGrid, Stats: stats})
	}
	section.Footer = t.backlog.overlap
	if owned.Truncated {
		section.Footer = joinText(section.Footer, fmt.Sprintf(t.capped, len(owned.Games), owned.Total))
	}
	return section
}

func backlogDetailSection(t *text, entry BacklogEntry, marked bool, loadErr error, editing bool) wire.Section {
	section := wire.Section{Key: "game-backlog", Title: t.backlog.annotation, Icon: wire.NavIconTag}
	if loadErr != nil {
		section.Items = []wire.Component{emptyWithIcon(t.message(problemBacklogStore, false), wire.NavIconWarning)}
		return section
	}
	status := entry.Status
	if t.backlog.statuses[status] == "" {
		status = ""
	}
	updatedText := ""
	if marked {
		updatedText = t.backlog.updatedAtUnknown
		if !entry.UpdatedAt.IsZero() {
			updatedText = fmt.Sprintf(t.backlog.updatedAt, entry.UpdatedAt.UTC().Format(time.DateOnly))
		}
	}

	if !editing {
		if !marked {
			section.Items = []wire.Component{
				{Type: wire.ComponentText, Key: "backlog-unmarked", Text: t.backlog.unmarked, Style: "secondary"},
				{
					Type:   wire.ComponentButton,
					Key:    "backlog-edit-open",
					Title:  t.backlog.addBtn,
					Action: &wire.Action{ID: backlogEditToggleAction},
				},
			}
			return section
		}

		statusVal := t.backlog.statusUnset
		if status != "" {
			statusVal = t.backlog.statuses[status]
		}
		summaryRow := wire.Component{
			Type:     wire.ComponentRow,
			Key:      "backlog-summary-status",
			Title:    t.backlog.status,
			Value:    statusVal,
			Subtitle: updatedText,
			Icon:     wire.NavIconTag,
		}
		if b := backlogBadge(t, status); b != nil {
			summaryRow.Badge = b
			summaryRow.Value = ""
		}
		if stars := formatRatingStars(entry.Rating); stars != "" {
			summaryRow.Value = stars
		}
		section.Items = append(section.Items, summaryRow)

		if len(entry.Tags) > 0 {
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      "backlog-summary-tags",
				Title:    t.backlog.tags,
				Subtitle: strings.Join(entry.Tags, ", "),
				Icon:     wire.NavIconList,
			})
		}
		section.Items = append(section.Items, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "backlog-edit-open",
			Title:  t.backlog.editBtn,
			Action: &wire.Action{ID: backlogEditToggleAction},
		})
		return section
	}

	if !marked {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Key: "backlog-unmarked", Text: t.backlog.unmarked, Style: "secondary"})
	} else {
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentText, Key: "backlog-updated-at", Text: updatedText, Style: "secondary",
		})
	}
	choices := make([]wire.Choice, 0, len(backlogStatuses)+1)
	choices = append(choices, wire.Choice{Value: "", Title: t.backlog.statusUnset})
	for _, value := range backlogStatuses {
		choices = append(choices, wire.Choice{Value: string(value), Title: t.backlog.statuses[value]})
	}
	ratingChoices := []wire.Choice{
		{Value: "0", Title: t.backlog.unrated},
		{Value: "5", Title: "5 ★"},
		{Value: "4", Title: "4 ★"},
		{Value: "3", Title: "3 ★"},
		{Value: "2", Title: "2 ★"},
		{Value: "1", Title: "1 ★"},
	}
	ratingValue := "0"
	if entry.Rating >= 1 && entry.Rating <= maxBacklogRating {
		ratingValue = strconv.Itoa(entry.Rating)
	}
	section.Items = append(section.Items,
		wire.Component{
			Type: wire.ComponentField, Key: "backlog-field-status", Kind: wire.FieldKindChoice, Label: t.backlog.status, Name: backlogStatusField,
			Value: string(status), Choices: choices,
		},
		wire.Component{
			Type: wire.ComponentField, Key: "backlog-field-rating", Kind: wire.FieldKindChoice, Label: t.backlog.rating, Name: backlogRatingField,
			Value: ratingValue, Choices: ratingChoices,
		},
		wire.Component{
			Type: wire.ComponentField, Key: "backlog-field-note", Kind: wire.FieldKindMultiline, Label: t.backlog.note, Name: backlogNoteField,
			Value: entry.Note, Placeholder: t.backlog.notePlaceholder, Detail: t.backlog.noteDetail,
		},
		wire.Component{
			Type: wire.ComponentField, Key: "backlog-field-tags", Kind: wire.FieldKindText, Label: t.backlog.tags, Name: backlogTagsField,
			Value: strings.Join(entry.Tags, ", "), Placeholder: t.backlog.tagsPlaceholder, Detail: t.backlog.tagsDetail,
		},
		wire.Component{
			Type: wire.ComponentButton, Key: "backlog-save-btn", Title: t.backlog.save, Action: &wire.Action{ID: "backlog-save", Submit: true},
		},
		wire.Component{
			Type: wire.ComponentButton, Key: "backlog-edit-cancel", Title: t.backlog.cancelEdit, Action: &wire.Action{ID: backlogEditToggleAction},
		},
	)
	if marked {
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentButton, Key: "backlog-clear-btn", Title: t.backlog.clear, Role: "destructive",
			Action: &wire.Action{ID: "backlog-clear", Confirm: t.backlog.confirmClear},
		})
	}
	return section
}

func (a *app) backlogAction(ctx context.Context, r *ext.UIRequest, t *text, st pageState) (*wire.ActionResult, error) {
	if !validSteamID(st.BacklogAccount) {
		return nil, invalid(t.invalidAction)
	}
	args := backlogMarkArgs{AppID: st.AppID, Clear: r.Action == "backlog-clear"}
	if !args.Clear {
		if rawStatus, ok := r.Values[backlogStatusField]; ok {
			status := BacklogStatus(rawStatus)
			args.Status = &status
			if status == "" {
				args.allowEmptyStatus = true
			}
		}
		if rawRating, ok := r.Values[backlogRatingField]; ok {
			rating, err := parseBacklogRatingInput(rawRating)
			if err != nil {
				return nil, invalid(t.backlog.invalidRating)
			}
			args.Rating = &rating
		}
		if rawNote, ok := r.Values[backlogNoteField]; ok {
			note, err := cleanBacklogNoteInput(rawNote)
			if err != nil {
				return nil, invalid(t.backlog.invalidNote)
			}
			args.Note = &note
		}
		if rawTags, ok := r.Values[backlogTagsField]; ok {
			tags, err := parseBacklogTagsInput(rawTags)
			if err != nil {
				return nil, invalid(t.backlog.invalidTags)
			}
			args.Tags = &tags
		}
	}
	if args.validate() != nil {
		return nil, invalid(t.invalidAction)
	}
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	d := a.steamData
	id, issue := d.backlogMarkID(ctx)
	var saved *BacklogEntry
	if issue == "" {
		if id != st.BacklogAccount {
			return nil, invalid(t.backlog.accountChanged)
		}
		saved, issue = a.markBacklog(ctx, id, args)
	}
	if issue != "" {
		return nil, &ext.Error{Code: string(issue), Message: t.message(issue, false)}
	}
	toast := t.backlog.saved
	if args.Clear || saved == nil {
		toast = t.backlog.cleared
	}
	st.EditBacklog = false
	return &wire.ActionResult{View: a.accountPage(ctx, d, t, st, false), Toast: toast}, nil
}
