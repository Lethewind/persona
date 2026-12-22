package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	achievementPinAction   = "achievement-pin"
	achievementUnpinAction = "achievement-unpin"
)

func achievementToken(name string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(name)))
}

func (a *app) changeAchievementPin(ctx context.Context, request *ext.UIRequest, text *text, state pageState) (*wire.ActionResult, error) {
	if !validSteamID(state.BacklogAccount) || state.From == storeSection || state.From == wishSection {
		return nil, invalid(text.invalidAction)
	}
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	account, issue := a.backlogMarkID(ctx)
	if issue != "" {
		return nil, &ext.Error{Code: string(issue), Message: text.message(issue, false)}
	}
	if account != state.BacklogAccount {
		return nil, invalid(text.backlog.accountChanged)
	}
	history := a.hunter.Peek(account+"/"+appIDText(state.AppID), maxStaleAge)
	states := achievementPersonalRead{legacy: history}.states()
	var name string
	for id, item := range states {
		if !item.unlocked && achievementToken(id) == request.Values["target"] {
			name = id
			break
		}
	}
	if name == "" {
		return nil, invalid(text.invalidAction)
	}
	err := a.backlog.edit(account, state.AppID, func(entry BacklogEntry) (*BacklogEntry, error) {
		index := slices.Index(entry.PinnedAchievements, name)
		if request.Action == achievementPinAction && index < 0 {
			entry.PinnedAchievements = append(entry.PinnedAchievements, name)
		} else if request.Action == achievementUnpinAction && index >= 0 {
			entry.PinnedAchievements = slices.Delete(entry.PinnedAchievements, index, index+1)
		}
		return &entry, nil
	})
	if errors.Is(err, errAchievementPinLimit) {
		return nil, invalid(fmt.Sprintf(text.achDetail.pinLimit, maxAchievementPins))
	}
	if err != nil {
		return nil, &ext.Error{Code: string(problemBacklogStore), Message: text.message(problemBacklogStore, false)}
	}
	return &wire.ActionResult{View: a.accountPage(ctx, a.steamData, text, state, false)}, nil
}

func pendingAchievementPins(pins []string, states map[string]achievementState) []string {
	var active []string
	for _, name := range pins {
		if state, found := states[name]; found && !state.unlocked {
			active = append(active, name)
		}
	}
	return active
}

func (store *BacklogStore) activePins(account string, appID uint32, pins []string, states map[string]achievementState) []string {
	active := pendingAchievementPins(pins, states)
	unlocked := func(name string) bool { return states[name].unlocked }
	if slices.ContainsFunc(pins, unlocked) {
		_ = store.edit(account, appID, func(entry BacklogEntry) (*BacklogEntry, error) {
			entry.PinnedAchievements = slices.DeleteFunc(entry.PinnedAchievements, unlocked)
			return &entry, nil
		})
	}
	return active
}
