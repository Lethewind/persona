package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

type collectionEvidence string

const (
	confirmedEvidence collectionEvidence = "confirmed"
	rejectedEvidence  collectionEvidence = "rejected"
	unknownEvidence   collectionEvidence = "unknown"
)

type candidateEvaluation struct {
	AppID           uint32             `json:"appid"`
	Name            string             `json:"name,omitempty"`
	Ownership       collectionEvidence `json:"ownership"`
	State           collection.State   `json:"state,omitempty"`
	Excluded        bool               `json:"excluded"`
	Matches         []string           `json:"matches,omitempty"`
	Warnings        []string           `json:"warnings,omitempty"`
	Rating          int                `json:"rating,omitempty"`
	PlaytimeMinutes uint32             `json:"playtime_minutes,omitempty"`
	Offer           *collectionOffer   `json:"offer,omitempty"`
}

func evaluateCandidate(summary GameSummary, item collection.CandidateItem, history BacklogEntry, genres []string, prefs collection.Preferences) candidateEvaluation {
	result := candidateEvaluation{AppID: summary.AppID, Name: summary.Name, State: item.State, Ownership: unknownEvidence, Rating: history.Rating}
	if summary.Owned == nil {
		result.Warnings = append(result.Warnings, "Ownership unverified")
	} else if *summary.Owned {
		result.Ownership = confirmedEvidence
	} else {
		result.Ownership = rejectedEvidence
	}
	if summary.Playtime != nil {
		result.PlaytimeMinutes = summary.Playtime.PlaytimeForever
	}
	if item.State == collection.Rejected {
		result.Excluded = true
		result.Warnings = append(result.Warnings, "Rejected: "+item.RejectionReason)
	}
	tags := make(map[string]bool)
	for _, tag := range slices.Concat(history.Tags, genres) {
		tags[strings.ToLower(strings.TrimSpace(tag))] = true
	}
	for _, tag := range prefs.Likes {
		if tags[tag] {
			result.Matches = append(result.Matches, tag)
		}
	}
	for _, tag := range prefs.Avoid {
		if tags[tag] {
			result.Warnings = append(result.Warnings, "Disliked: "+tag)
		}
	}
	for _, tag := range prefs.HardExcludes {
		if tags[tag] {
			result.Excluded = true
			result.Warnings = append(result.Warnings, "Excluded: "+tag)
		}
	}
	if len(prefs.HardExcludes) != 0 && len(genres) == 0 && !result.Excluded {
		result.Warnings = append(result.Warnings, "Missing genre evidence; verify exclusions")
	}
	return result
}

type collectionOffer struct {
	Price            *storePrice  `json:"price,omitempty"`
	Free             bool         `json:"free,omitempty"`
	Watched          bool         `json:"watched"`
	WatchCurrency    string       `json:"watch_currency,omitempty"`
	TargetUnits      uint32       `json:"target_units,omitempty"`
	TargetCurrency   string       `json:"target_currency,omitempty"`
	TargetMet        bool         `json:"target_met"`
	CurrencyMismatch bool         `json:"currency_mismatch"`
	Monitored        bool         `json:"monitored"`
	RecordedLow      *PriceSample `json:"recorded_low,omitempty"`
	NewLow           bool         `json:"new_low"`
	TiedLow          bool         `json:"tied_low"`
}

type collectionSources struct {
	Library bool
	Prices  bool
	Friends bool
}

func (data *steamData) collectionCountry(account string) string {
	if data.config.CountryCode == "" && validSteamID(account) {
		if profile := data.profile.Peek(account, profileTTL); profile != nil && profile.Public && profile.ProfileCountry != nil && validCountryCode(*profile.ProfileCountry) {
			return *profile.ProfileCountry
		}
	}
	return data.publicStoreCountry()
}

type collectionSnapshot struct {
	ids       []uint32
	byID      map[uint32]candidateEvaluation
	histories map[uint32]PriceHistory
}

func (data *steamData) collectionSnapshot(account, language string, list collection.Collection, global collection.GlobalPreferences, prices bool) (collectionSnapshot, error) {
	snapshot := collectionSnapshot{ids: make([]uint32, 0, len(list.Items)), byID: make(map[uint32]candidateEvaluation, len(list.Items))}
	for _, item := range list.Items {
		snapshot.ids = append(snapshot.ids, item.AppID)
	}
	if len(snapshot.ids) == 0 {
		return snapshot, nil
	}
	prefs := collection.Resolve(global, list.Preferences, collection.SessionConstraints{})
	results, histories, err := data.collectionCandidates(account, language, list, snapshot.ids, prefs, collectionSources{Library: validSteamID(account), Prices: prices})
	for _, result := range results {
		snapshot.byID[result.AppID] = result
	}
	snapshot.histories = histories
	return snapshot, err
}

func (data *steamData) collectionCandidates(account, language string, list collection.Collection, ids []uint32, prefs collection.Preferences, sources collectionSources) ([]candidateEvaluation, map[uint32]PriceHistory, error) {
	var library *gameList
	var wishes *wishList
	var backlog map[uint32]BacklogEntry
	var targets map[uint32]WishlistTarget
	var histories map[uint32]PriceHistory
	quotes := make(map[uint32]wishItem)
	var err error
	country := data.collectionCountry(account)
	if sources.Library && validSteamID(account) {
		library = data.library.Peek(account, libraryTTL)
		backlog, err = data.backlog.List(account)
		if err != nil {
			return nil, nil, err
		}
	}
	if sources.Prices {
		targets, err = data.stores.targets.List(account)
		if err != nil {
			return nil, nil, err
		}
		if validSteamID(account) {
			wishes = data.wishes.Peek(account+"/"+country+"/"+language, wishlistTTL)
			histories, err = data.stores.prices.Histories(account, country, ids...)
			if err != nil {
				return nil, nil, err
			}
		}
		watchWishes := wishes
		if watchWishes == nil && validSteamID(account) {
			watchWishes = data.wishes.Peek(account+"/"+country+"/"+language, maxStaleAge)
		}
		watchLibrary := library
		if watchLibrary == nil && data.hasKey() && validSteamID(account) {
			watchLibrary = data.library.Peek(account, libraryTTL)
		}
		if watched := activeWatchIDs(targets, watchWishes, false, watchLibrary, watchLibrary != nil, nil); len(watched) > 0 {
			cached := data.storeBrowse.Peek(watchCacheKey(account, country, language, watched), wishlistTTL)
			if cached != nil {
				for _, item := range data.watchQuotes(watched, country, reading[map[uint32]storeBrowseItem]{Data: cached}).Data.Items {
					quotes[item.AppID] = item
				}
			}
		}
		if wishes != nil {
			for _, item := range wishes.Items {
				quotes[item.AppID] = item
			}
		}
	}
	results := make([]candidateEvaluation, 0, len(ids))
	at := data.wishlistNow()
	for _, id := range ids {
		var name string
		var genres []string
		var price *storePrice
		var free bool
		key := country + "/" + language + "/" + appIDText(id)
		if rich := data.publicStore.richDetails.Peek(key, publicStoreDetailTTL); rich != nil {
			name, genres, price, free = rich.Name, rich.Genres, rich.Price, rich.IsFree
		} else if detail := data.publicStore.details.Peek(key, publicStoreDetailTTL); detail != nil {
			name, price, free = detail.Name, detail.Price, detail.IsFree
		}
		if quote := quotes[id]; quote.PriceChecked {
			price, free = quote.Price, quote.IsFree
		}
		summary := summarizeGame(id, name, library, wishes, nil, nil)
		item, _ := list.Item(id)
		result := evaluateCandidate(summary, item, backlog[id], genres, prefs)
		if sources.Prices {
			local := targets[id]
			target := local
			if target.MaxUnits == 0 && validSteamID(account) {
				if legacy, ok := data.legacyWishlistTarget(id, wishlistTargetCurrency(price, country)); ok {
					legacy.Watched = local.Watched && local.Currency == legacy.Currency
					target = legacy
				}
			}
			offer := candidateOffer(summary, price, target, histories[id], at, country, data.setup == "" && data.config.AllowsInboxEvents())
			offer.Free = free
			if local.Watched && !target.Watched {
				offer.setWatch(local.Currency, wishlistTargetCurrency(price, country))
			}
			result.Offer = &offer
		}
		results = append(results, result)
	}
	return results, histories, nil
}

func (offer *collectionOffer) setWatch(currency, quote string) {
	offer.Watched, offer.WatchCurrency = true, currency
	offer.CurrencyMismatch = offer.CurrencyMismatch || currency != quote
}

func candidateOffer(summary GameSummary, price *storePrice, target WishlistTarget, history PriceHistory, at time.Time, country string, inbox bool) collectionOffer {
	if price != nil && !market.ValidCurrency(price.Currency) {
		price = nil
	}
	offer := summary.evaluateOffer(price, &target, history, at, country, inbox)
	result := collectionOffer{Price: offer.Price, TargetMet: offer.TargetMet, Monitored: offer.Monitored, CurrencyMismatch: offer.CurrencyMismatch, RecordedLow: offer.RecordedLow, NewLow: offer.NewLow, TiedLow: offer.TiedLow}
	if target.AppID == summary.AppID {
		if target.MaxUnits > 0 {
			result.TargetCurrency, result.TargetUnits = target.Currency, target.MaxUnits
		}
		if target.Watched {
			result.setWatch(target.Currency, offer.Currency)
		}
	}
	return result
}

func (store *collectionStore) setWatch(ctx context.Context, data *steamData, target workspace.ObjectRef, appID uint32, currency string, enabled bool) error {
	caller, account, err := data.collectionCaller(ctx, true)
	if err != nil {
		return err
	}
	current, err := store.read(caller, target)
	if err != nil {
		return err
	}
	if _, ok := current.Item(appID); !ok {
		return errors.New("watch requires a collection item")
	}
	if !enabled {
		return data.setPriceWatch(account, appID, "", false)
	}
	if !market.ValidCurrency(currency) {
		return errors.New("confirm the quote currency first")
	}
	return data.stores.targets.edit(account, appID, func(saved WishlistTarget) (*WishlistTarget, error) {
		if saved.Currency != "" && saved.Currency != currency {
			return nil, errors.New("confirm the changed currency in price settings")
		}
		saved.Currency, saved.Watched, saved.UpdatedAt = currency, true, data.wishlistNow()
		return &saved, nil
	})
}

type verifiedCapacity struct{ Min, Max int }

func (capacity verifiedCapacity) supports(players int) collectionEvidence {
	if capacity.Min < 1 || capacity.Max < capacity.Min || players < 1 {
		return unknownEvidence
	}
	if players < capacity.Min || players > capacity.Max {
		return rejectedEvidence
	}
	return confirmedEvidence
}

func onlineCoopEvidence(game sharedGame) collectionEvidence {
	if slices.Contains(game.Categories, multiplayerCategories[38]) {
		return confirmedEvidence
	}
	if game.CoopSupport == coopNotListed {
		return rejectedEvidence
	}
	return unknownEvidence
}

func groupOwnership(appID uint32, players int, libraries []*gameList) (collectionEvidence, int) {
	owners := 0
	missing := false
	for _, library := range libraries {
		if library.playtimeFor(appID) != nil {
			owners++
		} else if library != nil && !library.Truncated {
			missing = true
		}
	}
	if missing {
		return rejectedEvidence, owners
	}
	if owners == players {
		return confirmedEvidence, owners
	}
	return unknownEvidence, owners
}

type groupCandidate struct {
	AppID          uint32             `json:"appid"`
	Owners         int                `json:"confirmed_owners"`
	Ownership      collectionEvidence `json:"ownership"`
	OnlineCoop     collectionEvidence `json:"online_coop"`
	PlayerCapacity collectionEvidence `json:"player_capacity"`
}

type collectionCoverage struct {
	Players         int              `json:"players"`
	IncludedFriends int              `json:"included_friends"`
	SkippedFriends  int              `json:"skipped_friends"`
	PrivateFriends  int              `json:"private_or_unavailable_friends"`
	Truncated       bool             `json:"truncated"`
	Partial         bool             `json:"partial"`
	SharedCount     int              `json:"shared_count"`
	Total           int              `json:"total"`
	Offset          int              `json:"offset"`
	NextOffset      int              `json:"next_offset,omitempty"`
	Scanned         int              `json:"scanned"`
	Checked         int              `json:"checked"`
	Matched         int              `json:"matched"`
	Rejected        int              `json:"rejected"`
	Pending         int              `json:"pending"`
	Games           []groupCandidate `json:"games"`
}

func (data *steamData) collectionGroup(ctx context.Context, account string, list collection.Collection, appIDs []uint32, page listArgs, language string, capacities map[uint32]verifiedCapacity) (*collectionCoverage, error) {
	if !data.config.FriendsRadarEnabled || data.friendList == nil {
		return nil, errors.New("friends radar disabled")
	}
	if !page.valid() || list.Scenario != collection.Coop || len(list.Members) == 0 || len(list.Members) > maxGroupFriends || len(list.Members) >= list.Players {
		return nil, errors.New("invalid co-op selection")
	}
	result := &collectionCoverage{Players: list.Players, Offset: page.Offset}
	owner, roster := data.readFriendRoster(ctx, false, false)
	if owner != account || roster.Data == nil {
		return nil, errors.New("team roster unavailable")
	}
	result.Truncated = roster.Data.Truncated
	friends := make([]overlapFriend, 0, len(list.Members))
	for _, id := range list.Members {
		if slices.Contains(roster.Data.IDs, id) {
			friends = append(friends, overlapFriend{SteamID: id, Visibility: libraryUnavailable})
		}
	}
	own, peers := data.client.overlapLibraries(ctx, account, friends)
	libraries := []*gameList{own.Data}
	for _, peer := range peers {
		if peer.Data != nil {
			libraries = append(libraries, peer.Data)
		}
		if peer.Issue == problemFriendLibrary {
			result.PrivateFriends++
		}
	}
	for _, library := range libraries {
		if library != nil && library.Truncated {
			result.Truncated = true
		}
	}
	result.IncludedFriends = len(libraries) - 1
	result.SkippedFriends = len(list.Members) - result.IncludedFriends
	result.Partial = own.Data == nil || len(libraries) < list.Players || result.Truncated
	var games []sharedGame
	if own.Data != nil && result.IncludedFriends > 0 {
		games = sharedGames(own.Data, libraries[1:])
	}
	result.SharedCount = len(games)
	if len(appIDs) > 0 {
		games = make([]sharedGame, len(appIDs))
		for index, id := range appIDs {
			games[index].AppID = id
		}
	}
	result.Total = len(games)
	start := min(len(games), page.Offset)
	end := min(len(games), start+min(page.limit(), defaultToolLimit))
	if end < len(games) {
		result.NextOffset = end
	}
	if start < end {
		games = data.groupGames(ctx, games[start:end], data.storeCountry(ctx, account), language)
	} else {
		games = nil
	}
	for _, game := range games {
		ownership, owners := groupOwnership(game.AppID, list.Players, libraries)
		row := groupCandidate{AppID: game.AppID, Owners: owners, Ownership: ownership, OnlineCoop: onlineCoopEvidence(game), PlayerCapacity: capacities[game.AppID].supports(list.Players)}
		result.Games = append(result.Games, row)
		if game.CoopSupport != coopUnknown {
			result.Checked++
		}
		switch {
		case row.Ownership == rejectedEvidence || row.OnlineCoop == rejectedEvidence || row.PlayerCapacity == rejectedEvidence:
			result.Rejected++
		case row.Ownership == confirmedEvidence && row.OnlineCoop == confirmedEvidence && row.PlayerCapacity == confirmedEvidence:
			result.Matched++
		}
	}
	result.Scanned = len(result.Games)
	result.Partial = result.Partial || result.Checked < result.Total
	result.Pending = result.Total - result.Matched - result.Rejected
	return result, nil
}
