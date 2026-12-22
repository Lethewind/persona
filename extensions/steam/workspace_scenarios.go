package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
)

func (a *app) projectCollectionScenario(view *workspaceView, binding workspaceBinding, list collection.Collection) error {
	if list.Scenario != collection.Sale && list.Scenario != collection.Backlog {
		return nil
	}
	account, target := binding.account, binding.target
	global, _, err := a.collections.preferences(target.Scope(), target)
	if err != nil {
		return err
	}
	text := textFor(a.locale)
	snapshot, err := a.collectionSnapshot(account, text.storeLanguage, list, global, list.Scenario == collection.Sale)
	if err != nil {
		return err
	}
	if list.Scenario == collection.Backlog {
		return a.projectBacklog(view, account, snapshot.byID, text)
	}
	country := a.collectionCountry(account)
	if list.Budget.Units == 0 || list.Budget.Currency != storeCurrency(country) {
		view.add("sale_plan", "Set a local budget in "+storeCurrency(country)+" before calculating a purchase plan.")
		return nil
	}
	plan := collectionSale(list, snapshot.byID, snapshot.histories, a.clock())
	var summary strings.Builder
	fmt.Fprintf(&summary, "Local only · %s budget_minor=%d total_minor=%d picks=%d missing=%d foreign=%d free=%d", list.Budget.Currency, list.Budget.Units, plan.Total, len(plan.Picks), plan.Missing, plan.Foreign, plan.Free)
	for _, pick := range plan.Picks[:min(8, len(plan.Picks))] {
		fmt.Fprintf(&summary, " · game_%d=%d target_met=%t", pick.Item.AppID, pick.Item.Price.Final, pick.Met)
	}
	view.add("sale_plan", summary.String())
	return nil
}

func (a *app) workspaceProfile(account string) bool {
	profile := a.profile.Peek(account, profileTTL)
	return a.keyReadIssue() == "" && profile != nil && profile.Public && profile.SteamID == account
}

func (a *app) projectAchievementRoute(view *workspaceView, account string, appID uint32) error {
	entry, _, err := a.backlog.Get(account, appID)
	if err != nil || len(entry.PinnedAchievements) == 0 {
		return err
	}
	var states map[string]achievementState
	if a.workspaceProfile(account) {
		history := a.hunter.Peek(account+"/"+appIDText(appID), achievementsTTL)
		states = achievementPersonalRead{legacy: history}.states()
	}
	if len(states) == 0 {
		view.add("achievement_route", "Pinned targets · Steam progress unknown")
		return nil
	}
	pins := entry.PinnedAchievements
	active := pendingAchievementPins(pins, states)
	unknown := 0
	for _, id := range pins {
		if _, found := states[id]; !found {
			unknown++
		}
	}
	schema := a.publicData.schemas.Peek(appIDText(appID)+"/"+textFor(a.locale).storeLanguage, profileTTL)
	summary := fmt.Sprintf("Steam unlocked=%d/%d · pinned=%d active=%d unknown=%d", unlockedCount(states), len(states), len(pins), len(active), unknown)
	for _, id := range active {
		if item := a.client.rankedAchievement(id, nil, 0, schema); item.Name != "" {
			summary += " · " + item.Name
		}
	}
	view.add("achievement_route", summary)
	return nil
}

func (a *app) projectBacklog(view *workspaceView, account string, byID map[uint32]candidateEvaluation, text *text) error {
	if !a.workspaceProfile(account) {
		view.add("tonight", "Steam play data unavailable")
		return nil
	}
	owned := a.library.Peek(account, libraryTTL)
	if owned != nil {
		entries, err := a.backlog.List(account)
		if err != nil {
			return err
		}
		recent := reading[gameList]{Data: a.recent.Peek(account, recentTTL)}
		pool := newTonightPool(backlogGames(owned, recent, entries), entries)
		pool.games = slices.DeleteFunc(pool.games, func(game backlogGame) bool {
			item, found := byID[game.AppID]
			return !found || item.Excluded || item.State == collection.Played
		})
		picks, _, _, _ := pool.batchPicks(tonightBudget2h, tonightMoodBacklog, 0, &text.backlog)
		if len(picks) > 0 {
			var ranked []string
			for _, pick := range picks {
				ranked = append(ranked, fmt.Sprintf("game_%d (%s, %s)", pick.AppID, pick.Name, pick.Reason))
			}
			view.add("tonight", "first="+strings.Join(ranked, " · "))
		}
	}
	history, err := a.stores.playtime.RecapHistory(account)
	if err != nil {
		return err
	}
	delta := collectionRecap(history, byID, a.clock(), text)
	if delta == nil {
		view.add("recap", text.recap.noBaseline)
	} else {
		view.add("recap", fmt.Sprintf("Observed UTC %s to %s · compared_games=%d baseline_games=%d playtime_minutes=%d", delta.From.UTC().Format(time.DateOnly), delta.To.UTC().Format(time.DateOnly), delta.ComparedGames, delta.BaselineGames, delta.PlaytimeMinutes))
	}
	return nil
}

func collectionRecap(history []recapSnapshot, byID map[uint32]candidateEvaluation, now time.Time, text *text) *recapDelta {
	start := recapMonth.start(now)
	var scoped []recapSnapshot
	for _, snapshot := range history {
		if snapshot.At.Before(start) || snapshot.At.After(now) {
			continue
		}
		current := recapSnapshot{At: snapshot.At, Minutes: make(map[uint32]uint32)}
		for id, item := range byID {
			if minutes, found := snapshot.Minutes[id]; found && !item.Excluded {
				current.Minutes[id] = minutes
			}
		}
		scoped = append(scoped, current)
	}
	if len(scoped) < 2 {
		return nil
	}
	current := scoped[len(scoped)-1]
	games := make([]game, 0, len(current.Minutes))
	for id, minutes := range current.Minutes {
		games = append(games, game{AppID: id, PlaytimeForever: minutes})
	}
	return recapSince(scoped, start, current, games, text, 0)
}
