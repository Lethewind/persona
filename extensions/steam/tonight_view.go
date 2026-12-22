package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	tonightSection       = "tonight"
	tonightAction        = "tonight"
	tonightBudgetAction  = "tonight-budget"
	tonightBudgetField   = "budget"
	tonightMoodAction    = "tonight-mood"
	tonightMoodField     = "mood"
	tonightShuffleAction = "tonight-shuffle"

	tonightBudget30m = "30"
	tonightBudget2h  = "90"
	tonightBudget3h  = "180"

	tonightMoodContinue = "continue"
	tonightMoodBacklog  = "backlog"
	tonightMoodShort    = "short"
	tonightMoodFresh    = "fresh"

	tonightViewLimit = 3
	tonightPoolLimit = 12
)

var (
	tonightBudgets = [...]string{tonightBudget30m, tonightBudget2h, tonightBudget3h}
	tonightMoods   = [...]string{tonightMoodContinue, tonightMoodBacklog, tonightMoodShort, tonightMoodFresh}
)

func validTonightBudget(v string) bool {
	switch v {
	case tonightBudget30m, tonightBudget2h, tonightBudget3h:
		return true
	default:
		return false
	}
}

func validTonightMood(v string) bool {
	switch v {
	case tonightMoodContinue, tonightMoodBacklog, tonightMoodShort, tonightMoodFresh:
		return true
	default:
		return false
	}
}

func tonightMinutesForBudget(budget string) int {
	switch budget {
	case tonightBudget30m:
		return 30
	case tonightBudget3h:
		return 180
	default:
		return 90
	}
}

func tonightMoodArg(mood string) string {
	switch mood {
	case tonightMoodBacklog:
		return moodBacklog
	case tonightMoodShort:
		return moodQuick
	case tonightMoodFresh:
		return moodHidden
	default:
		return moodContinue
	}
}

func (library tonightPool) batchPicks(budget, mood string, batch int, t *backlogText) (picks []tonightPick, rankOffset, batchIndex, batchCount int) {
	pool := library.picks(tonightArgs{
		AvailableMinutes: tonightMinutesForBudget(budget),
		Mood:             tonightMoodArg(mood),
		Limit:            tonightPoolLimit,
	}, t)
	if len(pool) == 0 {
		return nil, 0, 0, 0
	}
	batchCount = (len(pool) + tonightViewLimit - 1) / tonightViewLimit
	if batchCount < 1 {
		batchCount = 1
	}
	batchIndex = ((batch % batchCount) + batchCount) % batchCount
	start := batchIndex * tonightViewLimit
	end := min(start+tonightViewLimit, len(pool))
	return pool[start:end], start, batchIndex, batchCount
}

func tonightValueBindings() wire.ExprBindings {
	budgetBind, _ := json.Marshal(map[string][]string{"$expr": {wire.ExprOpGet, tonightBudgetField}})
	moodBind, _ := json.Marshal(map[string][]string{"$expr": {wire.ExprOpGet, tonightMoodField}})
	return wire.ExprBindings{
		tonightBudgetField: budgetBind,
		tonightMoodField:   moodBind,
	}
}

func tonightPickRow(text *text, pick tonightPick, keyPrefix string, rank int) wire.Component {
	id := appIDText(pick.AppID)
	row := wire.Component{
		Type: wire.ComponentRow, Key: keyPrefix + "-" + id,
		Title: text.gameName(pick.AppID, pick.Name), Subtitle: pick.Reason,
		Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(pick.AppID), Aspect: wire.ThumbnailAspectWide},
		Action:    &wire.Action{ID: tonightSection + "-game-" + id},
		Badge:     backlogBadge(text, pick.Status),
	}
	if rank > 0 {
		row.Title = fmt.Sprintf("#%d · %s", rank, row.Title)
	}
	if row.Badge == nil {
		row.Badge = ratingBadge(pick.Rating)
	}
	if row.Badge == nil && pick.PlaytimeForever > 0 {
		row.Value = text.playtime(uint64(pick.PlaytimeForever))
	}
	return row
}

func tonightPicksSection(
	t *text,
	key, keyPrefix string,
	picks []tonightPick,
	rankOffset, batchIndex, batchCount int,
	baseFooter string,
	visible *wire.BindableBoolean,
) (wire.Section, []uint32) {
	footer := baseFooter
	if batchCount > 1 {
		footer = joinText(fmt.Sprintf(t.tonight.batchFooterFmt, batchIndex+1, batchCount), footer)
	}
	sec := wire.Section{
		Key:     key,
		Title:   t.tonight.picksSection,
		Icon:    wire.NavIconStar,
		Footer:  footer,
		Visible: visible,
	}
	if len(picks) == 0 {
		emptyItem := emptyWithIcon(t.tonight.noPicks, wire.NavIconStar)
		emptyItem.Key = keyPrefix + "-empty"
		sec.Items = []wire.Component{emptyItem}
		return sec, nil
	}
	artworkIDs := make([]uint32, 0, len(picks))
	for i, pick := range picks {
		artworkIDs = append(artworkIDs, pick.AppID)
		sec.Items = append(sec.Items, tonightPickRow(t, pick, keyPrefix, rankOffset+i+1))
	}
	return sec, artworkIDs
}

func (a *app) tonightPage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	meta := uiReqMetaFrom(ctx)
	epoch := d.cache.disk.Generation()
	budget := st.TonightBudget
	if !validTonightBudget(budget) {
		budget = tonightBudget2h
		st.TonightBudget = budget
	}
	mood := st.TonightMood
	if !validTonightMood(mood) {
		mood = tonightMoodContinue
		st.TonightMood = mood
	}

	view := &wire.View{Title: t.tonight.title, State: ext.EncodeState(st)}

	serverControls := wire.Section{
		Key: "tonight-controls",
		Items: []wire.Component{
			button(t.back, "back"),
			{
				Type:     wire.ComponentHeader,
				Key:      "tonight-header",
				Title:    t.tonight.title,
				Subtitle: t.tonight.subtitle,
			},
			{
				Type:   wire.ComponentSegmented,
				Key:    "tonight-budget",
				Name:   tonightBudgetField,
				Value:  budget,
				Action: &wire.Action{ID: tonightBudgetAction},
				Choices: []wire.Choice{
					{Value: tonightBudget30m, Title: t.tonight.budget30m},
					{Value: tonightBudget2h, Title: t.tonight.budget2h},
					{Value: tonightBudget3h, Title: t.tonight.budget3h},
				},
			},
			{
				Type:   wire.ComponentSegmented,
				Key:    "tonight-mood",
				Name:   tonightMoodField,
				Value:  mood,
				Action: &wire.Action{ID: tonightMoodAction},
				Choices: []wire.Choice{
					{Value: tonightMoodContinue, Title: t.tonight.moodContinue},
					{Value: tonightMoodBacklog, Title: t.tonight.moodBacklog},
					{Value: tonightMoodShort, Title: t.tonight.moodShort},
					{Value: tonightMoodFresh, Title: t.tonight.moodFresh},
				},
			},
		},
	}

	p := d.account(ctx, profileTTL, refresh)
	var owned, recent reading[gameList]
	var reads sync.WaitGroup
	reads.Go(func() { owned = d.ownedGames(ctx, p, refresh) })
	reads.Go(func() { recent = d.recentGames(ctx, p, refresh) })
	reads.Wait()

	baseFooter := t.message(owned.Issue, owned.Stale)
	if owned.Data == nil {
		picksSection := wire.Section{
			Key:    "tonight-picks",
			Title:  t.tonight.picksSection,
			Icon:   wire.NavIconStar,
			Footer: baseFooter,
		}
		if owned.Issue == problemGameDetails {
			picksSection.Items = privacyChecklistItems(t, "tonight-privacy")
		} else {
			picksSection.Items, picksSection.Footer = []wire.Component{emptyWithIcon(picksSection.Footer, wire.NavIconInfo)}, ""
		}
		view.Sections = []wire.Section{serverControls, picksSection}
		return view
	}

	entries, backlogIssue := a.backlogEntries(d, p)
	if backlogIssue != "" {
		baseFooter = joinText(baseFooter, t.message(backlogIssue, false))
	}

	games := backlogGames(owned.Data, recent, entries)
	pool := newTonightPool(games, entries)

	// Build bottom actions section (shuffle + backlog collection bridge + AI library picker when library is non-empty).
	buildActionsSection := func(useLocalBindings bool) *wire.Section {
		if len(owned.Data.Games) == 0 {
			return nil
		}
		items := make([]wire.Component, 0, 3)
		if len(games) > tonightViewLimit {
			shuffleAction := &wire.Action{ID: tonightShuffleAction}
			if useLocalBindings {
				shuffleAction.ValueBindings = tonightValueBindings()
			}
			items = append(items, wire.Component{
				Type:   wire.ComponentButton,
				Key:    "tonight-shuffle",
				Title:  t.tonight.shuffleBtn,
				Action: shuffleAction,
			})
		}
		items = append(items,
			a.backlogCollectionRow(d, t, "tonight-backlog-collection"),
			aiComposeRow(t, t.tonight.recommend, libraryRecommendAction),
		)
		return &wire.Section{
			Key:   "tonight-actions",
			Title: t.tonight.actionsSection,
			Icon:  wire.NavIconBolt,
			Items: items,
		}
	}

	// UI v15: true zero-roundtrip local filtering across bounded (budget × mood) candidates.
	if meta.supportsLocalVisible() {
		localControls := wire.Section{
			Key:  "tonight-controls",
			Link: &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}},
			Items: []wire.Component{
				{
					Type:     wire.ComponentHeader,
					Key:      "tonight-header",
					Title:    t.tonight.title,
					Subtitle: t.tonight.subtitle,
				},
				pillsControlBar("tonight-budget-bar", tonightBudgetField, t.tonight.budgetLabel, []wire.ControlBarOption{
					pillOption(t.tonight.budget30m, tonightBudget30m),
					pillOption(t.tonight.budget2h, tonightBudget2h),
					pillOption(t.tonight.budget3h, tonightBudget3h),
				}),
				pillsControlBar("tonight-mood-bar", tonightMoodField, t.tonight.moodLabel, []wire.ControlBarOption{
					pillOption(t.tonight.moodContinue, tonightMoodContinue),
					pillOption(t.tonight.moodBacklog, tonightMoodBacklog),
					pillOption(t.tonight.moodShort, tonightMoodShort),
					pillOption(t.tonight.moodFresh, tonightMoodFresh),
				}),
			},
		}

		localSections := make([]wire.Section, 0, 1+len(tonightBudgets)*len(tonightMoods)+1)
		localSections = append(localSections, localControls)
		var artworkIDs []uint32
		seenArtwork := make(map[uint32]bool)
		for _, b := range tonightBudgets {
			for _, m := range tonightMoods {
				picks, rankOffset, batchIndex, batchCount := pool.batchPicks(b, m, st.TonightBatch, &t.backlog)
				secKey := "tonight-picks-" + b + "-" + m
				keyPrefix := "tonight-pick-" + b + "-" + m
				vis := modelAndEqExpr(tonightBudgetField, b, tonightMoodField, m)
				sec, ids := tonightPicksSection(t, secKey, keyPrefix, picks, rankOffset, batchIndex, batchCount, baseFooter, vis)
				localSections = append(localSections, sec)
				for _, id := range ids {
					if !seenArtwork[id] {
						seenArtwork[id] = true
						artworkIDs = append(artworkIDs, id)
					}
				}
			}
		}
		if actionsSec := buildActionsSection(true); actionsSec != nil {
			localSections = append(localSections, *actionsSec)
		}

		if countWireSectionItems(localSections) <= v15LocalMultiTabItemBudget {
			view.Model = stringDataModel(map[string]string{
				tonightBudgetField: budget,
				tonightMoodField:   mood,
			})
			view.Sections = localSections
			if a.images != nil && len(artworkIDs) > 0 {
				a.images.prewarmArtwork(artworkIDs, epoch)
			}
			return view
		}
	}

	// <v15 fallback (or item budget guard): single active candidate group, server-backed segmented switchers.
	picks, rankOffset, batchIndex, batchCount := pool.batchPicks(budget, mood, st.TonightBatch, &t.backlog)
	picksSection, artworkIDs := tonightPicksSection(t, "tonight-picks", "tonight-pick", picks, rankOffset, batchIndex, batchCount, baseFooter, nil)
	if a.images != nil && len(artworkIDs) > 0 {
		a.images.prewarmArtwork(artworkIDs, epoch)
	}

	view.Sections = []wire.Section{serverControls, picksSection}
	if actionsSec := buildActionsSection(false); actionsSec != nil {
		view.Sections = append(view.Sections, *actionsSec)
	}
	return view
}
